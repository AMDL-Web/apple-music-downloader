// Built-in zero-knowledge Wisp v1 TCP relay for Cloudflare Workers.
// Enforces configurable destination host allowlist (TCP 443 only) and Origin
// allowlist (same-origin by default) with zero persistent storage.

import { classifyWispHostCategory, recordWispTelemetry } from "./telemetry.mjs";

const INITIAL_BUFFER_SIZE = 128;
const CONTINUE_THRESHOLD = INITIAL_BUFFER_SIZE / 2;
const MAX_CONCURRENT_STREAMS = 24;
const CONNECT_BURST = 30;
const CONNECT_REFILL_PER_SEC = 5;
const STREAM_IDLE_TIMEOUT_MS = 120_000;
const MAX_FRAME_PAYLOAD_BYTES = 64 * 1024;
const MAX_FRAME_BYTES = 5 + MAX_FRAME_PAYLOAD_BYTES;
const MAX_INGRESS_FRAMES = 256;
const MAX_INGRESS_BYTES = 4 * 1024 * 1024;
const MAX_STREAM_QUEUED_BYTES = 2 * 1024 * 1024;
const MAX_SESSION_QUEUED_BYTES = 4 * 1024 * 1024;
const MAX_HOSTS_SEEN = 64;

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

const DNS_HOSTNAME_RE =
  /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?(?:\.[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?)+$/;

export const DEFAULT_ALLOWED_HOSTS = Object.freeze(["*.apple.com", "s.mzstatic.com", "amp.shazam.com"]);
export const DEFAULT_ALLOWED_ORIGINS = Object.freeze(["same-origin"]);
export const WISP_PATHS = new Set(["/wisp", "/wisp/"]);

export function isValidDnsHostname(host) {
  return typeof host === "string" && host.length > 0 && host.length <= 253 && DNS_HOSTNAME_RE.test(host);
}

export function parseHostRule(raw) {
  if (typeof raw !== "string") return null;
  const rule = raw.trim().toLowerCase();
  if (!rule || rule.length > 253) return null;
  if (rule.startsWith("*.")) {
    const base = rule.slice(2);
    if (!base.includes(".") || !isValidDnsHostname(base)) return null;
    return rule;
  }
  if (!isValidDnsHostname(rule)) return null;
  return rule;
}

export function validateAllowedHostsList(raw) {
  let items;
  if (typeof raw === "string") {
    items = raw.split(",").map(s => s.trim()).filter(Boolean);
  } else if (Array.isArray(raw)) {
    items = raw;
  } else {
    throw new Error(`Invalid Wisp allowedHosts list: ${String(raw)}`);
  }
  if (!items.length) {
    throw new Error("Wisp allowedHosts must not be empty");
  }
  const valid = [];
  for (const item of items) {
    const rule = parseHostRule(item);
    if (!rule) {
      throw new Error(`Invalid Wisp host rule: ${String(item)}`);
    }
    if (!valid.includes(rule)) valid.push(rule);
  }
  return valid;
}

export function parseAllowedHostsList(raw) {
  try {
    return validateAllowedHostsList(raw);
  } catch {
    return null;
  }
}

export function parseListEnv(value, fallback) {
  if (typeof value !== "string") return [...fallback];
  const trimmed = value.trim();
  if (!trimmed) return [...fallback];
  return trimmed.split(",").map(s => s.trim()).filter(Boolean);
}

export function isHostAllowed(host, port, allowedHosts = DEFAULT_ALLOWED_HOSTS) {
  if (port !== 443) return false;
  if (typeof host !== "string") return false;
  const h = host.toLowerCase();
  if (!isValidDnsHostname(h)) return false;
  for (const rawRule of allowedHosts) {
    const rule = parseHostRule(rawRule);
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

function rawFrameByteLength(data) {
  if (data instanceof ArrayBuffer) return data.byteLength;
  if (ArrayBuffer.isView(data)) return data.byteLength;
  if (typeof Blob !== "undefined" && data instanceof Blob) return data.size;
  return -1;
}

function syncBytes(data) {
  if (data instanceof ArrayBuffer) return new Uint8Array(data);
  if (ArrayBuffer.isView(data)) {
    return new Uint8Array(data.buffer, data.byteOffset, data.byteLength);
  }
  return null;
}

async function toBytes(data) {
  const direct = syncBytes(data);
  if (direct) return direct;
  if (typeof Blob !== "undefined" && data instanceof Blob) {
    return new Uint8Array(await data.arrayBuffer());
  }
  return null;
}

export function resolveWispConfig(env = {}) {
  const enabled = String(env.WISP_ENABLED ?? "true").trim().toLowerCase() !== "false";
  let allowedHosts;
  if (
    env.WISP_ALLOWED_HOSTS === undefined ||
    env.WISP_ALLOWED_HOSTS === null ||
    (typeof env.WISP_ALLOWED_HOSTS === "string" && !env.WISP_ALLOWED_HOSTS.trim())
  ) {
    allowedHosts = [...DEFAULT_ALLOWED_HOSTS];
  } else {
    allowedHosts = validateAllowedHostsList(env.WISP_ALLOWED_HOSTS);
  }
  const allowedOrigins = parseListEnv(env.WISP_ALLOWED_ORIGINS, DEFAULT_ALLOWED_ORIGINS);
  return { enabled, allowedHosts, allowedOrigins };
}

export async function handleWisp(request, env = {}, runtime = {}) {
  if (String(env.WISP_ENABLED ?? "true").trim().toLowerCase() === "false") {
    recordWispTelemetry(env, request, { eventType: "wisp_reject", reason: "disabled" });
    return new Response("Not Found\n", { status: 404, headers: { "Cache-Control": "no-store" } });
  }
  let cfg;
  try {
    cfg = resolveWispConfig(env);
  } catch (err) {
    console.error("Invalid Wisp configuration", err?.message || err);
    recordWispTelemetry(env, request, { eventType: "wisp_reject", reason: "invalid_config" });
    return new Response("Invalid Wisp configuration\n", { status: 500, headers: { "Cache-Control": "no-store" } });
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
  let sessionClosed = false;
  let totalQueuedBytes = 0;

  const ingressQueue = [];
  let ingressHead = 0;
  let ingressBytes = 0;
  let drainingIngress = false;

  const recordHostSeen = host => {
    if (hostsSeen.has(host)) return;
    if (hostsSeen.size < MAX_HOSTS_SEEN) {
      hostsSeen.add(host);
      return;
    }
    if (host === "s.mzstatic.com" || host.endsWith(".mzstatic.com")) {
      hostsSeen.add("s.mzstatic.com");
    } else if (host === "apple.com" || host.endsWith(".apple.com")) {
      hostsSeen.add("apple.com");
    } else {
      hostsSeen.add("__other__");
    }
  };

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

  const releaseStreamBuffers = st => {
    totalQueuedBytes = Math.max(0, totalQueuedBytes - st.queuedBytes);
    st.queuedBytes = 0;
    st.writeQueue.length = 0;
    st.writeHead = 0;
  };

  const terminateStream = (streamId, st, closeReason) => {
    const isCurrent = streams.get(streamId) === st;
    if (isCurrent) {
      streams.delete(streamId);
    }
    const wasClosed = st.closed;
    st.closed = true;
    releaseStreamBuffers(st);
    st.close();
    if (isCurrent && !wasClosed && closeReason !== undefined) {
      safeSend(packet(PACKET_CLOSE, streamId, new Uint8Array([closeReason])));
    }
    return isCurrent && !wasClosed;
  };

  const finishSession = (reason, closeCode = "") => {
    sessionClosed = true;
    ingressQueue.length = 0;
    ingressHead = 0;
    ingressBytes = 0;
    for (const st of streams.values()) {
      st.closed = true;
      releaseStreamBuffers(st);
      st.close();
    }
    streams.clear();
    totalQueuedBytes = 0;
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

  const abortSession = (code, reason) => {
    finishSession(reason, String(code));
    try {
      server.close(code, reason);
    } catch {
      // ignore close errors
    }
  };

  const drainStream = async (streamId, st) => {
    st.draining = true;
    try {
      while (!st.closed && !sessionClosed && streams.get(streamId) === st && st.writeHead < st.writeQueue.length) {
        const chunk = st.writeQueue[st.writeHead];
        st.writeQueue[st.writeHead] = undefined;
        st.writeHead += 1;
        if (st.writeHead === st.writeQueue.length) {
          st.writeQueue.length = 0;
          st.writeHead = 0;
        } else if (st.writeHead >= 32 && st.writeHead * 2 >= st.writeQueue.length) {
          st.writeQueue = st.writeQueue.slice(st.writeHead);
          st.writeHead = 0;
        }
        st.queuedBytes = Math.max(0, st.queuedBytes - chunk.byteLength);
        totalQueuedBytes = Math.max(0, totalQueuedBytes - chunk.byteLength);

        try {
          await st.writer.write(chunk);
          bytesUp += chunk.byteLength;
        } catch {
          if (terminateStream(streamId, st, CLOSE_UNEXPECTED)) {
            streamsFailed += 1;
          }
          return;
        }
        if (st.closed || sessionClosed || streams.get(streamId) !== st) return;
        st.touch();
        st.drained += 1;
        // Wisp v1 CONTINUE resets the client's credit counter to the
        // advertised value (non-additive). Advertising exactly the
        // drained frame count (>= CONTINUE_THRESHOLD) preserves
        // credits + queued + inFlight + drained === INITIAL_BUFFER_SIZE
        // so a compliant 16 KiB client with delayed CONTINUE + in-flight
        // frames can always spend its full advertised window.
        if (st.drained >= CONTINUE_THRESHOLD) {
          const grant = st.drained;
          st.drained = 0;
          st.credits += grant;
          safeSend(continuePacket(streamId, grant));
        }
      }
    } finally {
      st.draining = false;
    }
  };

  const handleFrameBytes = bytes => {
    if (sessionClosed || bytes.byteLength < 5) return;
    if (bytes.byteLength > MAX_FRAME_BYTES) {
      abortSession(1009, "frame_too_large");
      return;
    }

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
      const host = new TextDecoder().decode(payload.subarray(3)).toLowerCase();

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

        const active = {
          writer,
          touch: () => {},
          close: closeSocket,
          credits: INITIAL_BUFFER_SIZE,
          drained: 0,
          writeQueue: [],
          writeHead: 0,
          queuedBytes: 0,
          draining: false,
          closed: false,
        };

        active.touch = () => {
          if (active.closed || sessionClosed || streams.get(streamId) !== active) return;
          if (idleTimer !== undefined) clearTimeout(idleTimer);
          idleTimer = setTimeout(() => {
            if (terminateStream(streamId, active, CLOSE_TIMEOUT)) {
              streamsTimeout += 1;
            }
          }, STREAM_IDLE_TIMEOUT_MS);
        };

        streams.set(streamId, active);
        streamsOpened += 1;
        recordHostSeen(host);
        if (streams.size > maxConcurrentStreams) maxConcurrentStreams = streams.size;
        active.touch();

        void (async () => {
          const reader = sock.readable.getReader();
          try {
            for (;;) {
              const { value, done } = await reader.read();
              if (done || active.closed || sessionClosed || streams.get(streamId) !== active) break;
              if (value && value.byteLength > 0) {
                bytesDown += value.byteLength;
                active.touch();
                if (!safeSend(packet(PACKET_DATA, streamId, value))) break;
              }
            }
          } catch {
            // ignore read errors
          } finally {
            terminateStream(streamId, active, CLOSE_VOLUNTARY);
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
      if (!st || st.closed) return;
      if (payload.byteLength > MAX_FRAME_PAYLOAD_BYTES) {
        streamsBlocked += 1;
        terminateStream(streamId, st, CLOSE_INVALID);
        return;
      }
      if (
        st.credits <= 0 ||
        st.queuedBytes + payload.byteLength > MAX_STREAM_QUEUED_BYTES ||
        totalQueuedBytes + payload.byteLength > MAX_SESSION_QUEUED_BYTES
      ) {
        streamsBlocked += 1;
        terminateStream(streamId, st, CLOSE_BLOCKED);
        return;
      }
      st.credits -= 1;
      st.touch();
      st.writeQueue.push(payload);
      st.queuedBytes += payload.byteLength;
      totalQueuedBytes += payload.byteLength;
      if (!st.draining) {
        void drainStream(streamId, st);
      }
      return;
    }

    if (type === PACKET_CLOSE) {
      const st = streams.get(streamId);
      if (st) {
        terminateStream(streamId, st);
      }
    }
  };

  const drainIngress = async () => {
    drainingIngress = true;
    try {
      while (!sessionClosed && ingressHead < ingressQueue.length) {
        const item = ingressQueue[ingressHead];
        ingressQueue[ingressHead] = undefined;
        ingressHead += 1;
        if (ingressHead === ingressQueue.length) {
          ingressQueue.length = 0;
          ingressHead = 0;
        } else if (ingressHead >= 32 && ingressHead * 2 >= ingressQueue.length) {
          ingressQueue.splice(0, ingressHead);
          ingressHead = 0;
        }
        ingressBytes = Math.max(0, ingressBytes - item.size);
        const bytes = await toBytes(item.data);
        if (bytes && !sessionClosed) {
          handleFrameBytes(bytes);
        }
      }
    } catch {
      // ignore malformed frame conversion errors
    } finally {
      drainingIngress = false;
    }
  };

  server.addEventListener("message", ev => {
    if (sessionClosed) return;
    const size = rawFrameByteLength(ev.data);
    if (size < 0) return;
    if (size > MAX_FRAME_BYTES) {
      abortSession(1009, "frame_too_large");
      return;
    }
    if (!drainingIngress && ingressHead === ingressQueue.length) {
      const direct = syncBytes(ev.data);
      if (direct) {
        handleFrameBytes(direct);
        return;
      }
    }
    const pendingFrames = ingressQueue.length - ingressHead;
    if (pendingFrames >= MAX_INGRESS_FRAMES || ingressBytes + size > MAX_INGRESS_BYTES) {
      abortSession(1008, "queue_overflow");
      return;
    }
    ingressQueue.push({ data: ev.data, size });
    ingressBytes += size;
    if (!drainingIngress) {
      void drainIngress();
    }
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
