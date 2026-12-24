// Built-in zero-knowledge Wisp v1 TCP relay for Cloudflare Workers.
// Enforces configurable destination host allowlist (TCP 443 only) and Origin
// allowlist (same-origin by default) with zero persistent storage.

import { classifyWispHostCategory, recordWispTelemetry } from "./telemetry.mjs";

const INITIAL_BUFFER_SIZE = 128;
const MAX_CONCURRENT_STREAMS = 24;
const CONNECT_BURST = 30;
const CONNECT_REFILL_PER_SEC = 5;
const STREAM_IDLE_TIMEOUT_MS = 120_000;

const PACKET_CONNECT = 0x01;
const PACKET_DATA = 0x02;
const PACKET_CONTINUE = 0x03;
const PACKET_CLOSE = 0x04;

const STREAM_TYPE_TCP = 0x01;

const CLOSE_VOLUNTARY = 0x02;
const CLOSE_UNEXPECTED = 0x03;
const CLOSE_INVALID = 0x41;
const CLOSE_UNREACHABLE = 0x42;
const CLOSE_TIMEOUT = 0x43;
const CLOSE_BLOCKED = 0x47;

export const DEFAULT_ALLOWED_HOSTS = Object.freeze(["*.apple.com", "s.mzstatic.com", "amp.shazam.com"]);
export const DEFAULT_ALLOWED_ORIGINS = Object.freeze(["same-origin"]);
export const WISP_PATHS = new Set(["/wisp", "/wisp/"]);

export function parseListEnv(value, fallback) {
  if (typeof value !== "string") return [...fallback];
  const trimmed = value.trim();
  if (!trimmed) return [...fallback];
  return trimmed.split(",").map(s => s.trim()).filter(Boolean);
}

export function isHostAllowed(host, port, allowedHosts = DEFAULT_ALLOWED_HOSTS) {
  if (port !== 443) return false;
  if (typeof host !== "string") return false;
  const h = host.trim().toLowerCase();
  if (!h || h.length > 253 || /[\s/@:]/.test(h)) return false;
  for (const rawRule of allowedHosts) {
    const rule = String(rawRule || "").trim().toLowerCase();
    if (!rule) continue;
    if (rule.startsWith("*.")) {
      const suffix = rule.slice(1); // ".apple.com"
      if (h.length > suffix.length && h.endsWith(suffix)) return true;
    } else if (h === rule) {
      return true;
    }
  }
  return false;
}

export function isOriginAllowed(originHeader, requestOrigin, allowedOrigins = DEFAULT_ALLOWED_ORIGINS) {
  const origin = typeof originHeader === "string" ? originHeader.trim() : "";
  for (const rawRule of allowedOrigins) {
    const rule = String(rawRule || "").trim();
    if (!rule) continue;
    if (rule === "*") return true;
    if (rule === "same-origin") {
      if (origin && origin === requestOrigin) return true;
      continue;
    }
    if (origin && origin === rule) return true;
  }
  return false;
}

function packet(type, streamId, payload) {
  const out = new Uint8Array(5 + payload.byteLength);
  const dv = new DataView(out.buffer);
  dv.setUint8(0, type);
  dv.setUint32(1, streamId >>> 0, true);
  out.set(payload, 5);
  return out;
}

function continuePacket(streamId, credits) {
  const p = new Uint8Array(4);
  new DataView(p.buffer).setUint32(0, credits >>> 0, true);
  return packet(PACKET_CONTINUE, streamId, p);
}

async function toBytes(data) {
  if (data instanceof ArrayBuffer) return new Uint8Array(data);
  if (ArrayBuffer.isView(data)) {
    return new Uint8Array(data.buffer, data.byteOffset, data.byteLength);
  }
  if (typeof Blob !== "undefined" && data instanceof Blob) {
    return new Uint8Array(await data.arrayBuffer());
  }
  return null;
}

export function resolveWispConfig(env = {}) {
  const enabled = String(env.WISP_ENABLED ?? "true").trim().toLowerCase() !== "false";
  const allowedHosts = parseListEnv(env.WISP_ALLOWED_HOSTS, DEFAULT_ALLOWED_HOSTS);
  const allowedOrigins = parseListEnv(env.WISP_ALLOWED_ORIGINS, DEFAULT_ALLOWED_ORIGINS);
  return { enabled, allowedHosts, allowedOrigins };
}

export async function handleWisp(request, env = {}, runtime = {}) {
  const cfg = resolveWispConfig(env);
  if (!cfg.enabled) {
    recordWispTelemetry(env, request, { eventType: "wisp_reject", reason: "disabled" });
    return new Response("Not Found\n", { status: 404, headers: { "Cache-Control": "no-store" } });
  }
  if (request.method !== "GET" && request.method !== "HEAD") {
    recordWispTelemetry(env, request, { eventType: "wisp_reject", reason: "method_denied" });
    return new Response("Method Not Allowed\n", { status: 405, headers: { "Cache-Control": "no-store" } });
  }

  const url = new URL(request.url);
  if (request.headers.get("Upgrade")?.toLowerCase() !== "websocket") {
    return new Response("Wisp v1 zero-knowledge TCP relay\n", {
      status: 200,
      headers: {
        "Content-Type": "text/plain; charset=utf-8",
        "Cache-Control": "no-store",
      },
    });
  }

  const originHeader = request.headers.get("Origin") || "";
  if (!isOriginAllowed(originHeader, url.origin, cfg.allowedOrigins)) {
    recordWispTelemetry(env, request, { eventType: "wisp_reject", reason: "origin_denied" });
    return new Response("Forbidden Origin\n", { status: 403, headers: { "Cache-Control": "no-store" } });
  }

  const connectFn = runtime.connect;
  const PairCtor = runtime.WebSocketPair || globalThis.WebSocketPair;
  if (typeof connectFn !== "function" || typeof PairCtor !== "function") {
    recordWispTelemetry(env, request, { eventType: "wisp_reject", reason: "runtime_unavailable" });
    return new Response("Wisp runtime unavailable\n", { status: 503, headers: { "Cache-Control": "no-store" } });
  }

  const pair = new PairCtor();
  const [client, server] = Object.values(pair);
  server.binaryType = "arraybuffer";
  server.accept();

  const sessionStartedAt = Date.now();
  const hostsSeen = new Set();
  let streamsOpened = 0;
  let streamsBlocked = 0;
  let streamsTimeout = 0;
  let streamsFailed = 0;
  let bytesUp = 0;
  let bytesDown = 0;
  let maxConcurrentStreams = 0;
  let sessionReported = false;

  const safeSend = data => {
    try {
      server.send(data);
      return true;
    } catch {
      return false;
    }
  };

  safeSend(continuePacket(0, INITIAL_BUFFER_SIZE));

  const streams = new Map();
  let connectTokens = CONNECT_BURST;
  let lastRefillMs = Date.now();

  const consumeConnectToken = () => {
    const now = Date.now();
    const elapsedSec = Math.max(0, (now - lastRefillMs) / 1000);
    connectTokens = Math.min(CONNECT_BURST, connectTokens + elapsedSec * CONNECT_REFILL_PER_SEC);
    lastRefillMs = now;
    if (connectTokens < 1) return false;
    connectTokens -= 1;
    return true;
  };

  const finishSession = (reason, closeCode = "") => {
    for (const st of streams.values()) st.close();
    streams.clear();
    if (sessionReported) return;
    sessionReported = true;
    recordWispTelemetry(env, request, {
      eventType: "wisp_session",
      reason,
      hostCategory: classifyWispHostCategory(hostsSeen),
      closeCode,
      durationMs: Date.now() - sessionStartedAt,
      streamsOpened,
      streamsBlocked,
      streamsTimeout,
      streamsFailed,
      bytesUp,
      bytesDown,
      maxConcurrentStreams,
    });
  };

  const handleFrame = async raw => {
    const bytes = await toBytes(raw);
    if (!bytes || bytes.byteLength < 5) return;

    const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    const type = dv.getUint8(0);
    const streamId = dv.getUint32(1, true);
    const payload = bytes.subarray(5);

    if (type === PACKET_CONNECT) {
      if (payload.byteLength < 4 || streams.has(streamId)) {
        safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_INVALID])));
        return;
      }
      const streamType = payload[0];
      const port = new DataView(payload.buffer, payload.byteOffset, payload.byteLength).getUint16(1, true);
      const host = new TextDecoder().decode(payload.subarray(3)).trim().toLowerCase();

      if (streamType !== STREAM_TYPE_TCP) {
        safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_INVALID])));
        return;
      }
      if (!isHostAllowed(host, port, cfg.allowedHosts) || streams.size >= MAX_CONCURRENT_STREAMS || !consumeConnectToken()) {
        streamsBlocked += 1;
        safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_BLOCKED])));
        return;
      }

      try {
        const sock = connectFn({ hostname: host, port });
        const writer = sock.writable.getWriter();
        let idleTimer;

        const closeSocket = () => {
          if (idleTimer !== undefined) {
            clearTimeout(idleTimer);
            idleTimer = undefined;
          }
          try { sock.close(); } catch { /* ignore */ }
        };

        const touch = () => {
          if (idleTimer !== undefined) clearTimeout(idleTimer);
          idleTimer = setTimeout(() => {
            if (streams.delete(streamId)) {
              streamsTimeout += 1;
              safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_TIMEOUT])));
              closeSocket();
            }
          }, STREAM_IDLE_TIMEOUT_MS);
        };

        const active = { writer, touch, close: closeSocket, credits: INITIAL_BUFFER_SIZE };
        streams.set(streamId, active);
        streamsOpened += 1;
        hostsSeen.add(host);
        if (streams.size > maxConcurrentStreams) maxConcurrentStreams = streams.size;
        touch();

        void (async () => {
          const reader = sock.readable.getReader();
          try {
            for (;;) {
              const { value, done } = await reader.read();
              if (done) break;
              if (value && value.byteLength > 0) {
                bytesDown += value.byteLength;
                touch();
                if (!safeSend(packet(PACKET_DATA, streamId, value))) break;
              }
            }
          } catch {
            // ignore read errors
          } finally {
            if (streams.delete(streamId)) {
              safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_VOLUNTARY])));
            }
            active.close();
          }
        })();
      } catch {
        streamsFailed += 1;
        safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_UNREACHABLE])));
      }
      return;
    }

    if (type === PACKET_DATA) {
      const st = streams.get(streamId);
      if (!st) return;
      st.touch();
      try {
        await st.writer.write(payload);
        bytesUp += payload.byteLength;
      } catch {
        streamsFailed += 1;
        if (streams.delete(streamId)) {
          st.close();
          safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([CLOSE_UNEXPECTED])));
        }
        return;
      }
      st.credits -= 1;
      if (st.credits <= INITIAL_BUFFER_SIZE / 2) {
        st.credits = INITIAL_BUFFER_SIZE;
        safeSend(continuePacket(streamId, st.credits));
      }
      return;
    }

    if (type === PACKET_CLOSE) {
      const st = streams.get(streamId);
      if (st) {
        streams.delete(streamId);
        st.close();
      }
    }
  };

  let queue = Promise.resolve();
  server.addEventListener("message", ev => {
    queue = queue.then(() => handleFrame(ev.data)).catch(() => {});
  });
  server.addEventListener("close", ev => {
    const code = ev && typeof ev.code === "number" ? String(ev.code) : "";
    finishSession("normal", code);
  });
  server.addEventListener("error", () => {
    finishSession("error");
  });

  return new Response(null, { status: 101, webSocket: client });
}
