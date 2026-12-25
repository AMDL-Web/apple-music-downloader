import assert from "node:assert/strict";
import test from "node:test";
import { DEFAULT_ALLOWED_HOSTS, handleWisp, isHostAllowed, isOriginAllowed, resolveWispConfig } from "./wisp.mjs";

test("isHostAllowed enforces TCP 443 and configurable exact or wildcard rules", () => {
  const defaults = ["*.apple.com", "s.mzstatic.com"];
  assert.equal(isHostAllowed("amp-api.music.apple.com", 443, defaults), true);
  assert.equal(isHostAllowed("s.mzstatic.com", 443, defaults), true);
  assert.equal(isHostAllowed("apple.com", 443, defaults), false);
  assert.equal(isHostAllowed("a1.mzstatic.com", 443, defaults), false);
  assert.equal(isHostAllowed("amp-api.music.apple.com", 80, defaults), false);
  assert.equal(isHostAllowed("wm.example.com", 443, defaults), false);

  assert.equal(isHostAllowed("amp.shazam.com", 443, DEFAULT_ALLOWED_HOSTS), true);
  assert.equal(isHostAllowed("www.shazam.com", 443, DEFAULT_ALLOWED_HOSTS), false);
  assert.equal(isHostAllowed("amp.shazam.com", 80, DEFAULT_ALLOWED_HOSTS), false);

  const custom = ["*.apple.com", "s.mzstatic.com", "wm.example.com"];
  assert.equal(isHostAllowed("wm.example.com", 443, custom), true);
  assert.equal(isHostAllowed("evil.example.com", 443, custom), false);
});

test("isOriginAllowed defaults to same-origin and supports explicit origins or wildcard", () => {
  assert.equal(isOriginAllowed("https://demo.amdl.dev", "https://demo.amdl.dev", ["same-origin"]), true);
  assert.equal(isOriginAllowed("https://evil.example", "https://demo.amdl.dev", ["same-origin"]), false);
  assert.equal(isOriginAllowed("", "https://demo.amdl.dev", ["same-origin"]), false);
  assert.equal(isOriginAllowed("https://other.example", "https://demo.amdl.dev", ["same-origin", "https://other.example"]), true);
  assert.equal(isOriginAllowed("", "https://demo.amdl.dev", ["*"]), true);
});

test("handleWisp enforces enabled flag, health probe, and Origin check on WebSocket upgrade", async () => {
  const disabled = await handleWisp(new Request("https://demo.amdl.dev/wisp/"), { WISP_ENABLED: "false" });
  assert.equal(disabled.status, 404);

  const probe = await handleWisp(new Request("https://demo.amdl.dev/wisp/"), {});
  assert.equal(probe.status, 200);
  assert.match(await probe.text(), /Wisp v1/);

  const badOrigin = await handleWisp(new Request("https://demo.amdl.dev/wisp/", {
    headers: { Upgrade: "websocket", Origin: "https://evil.example" },
  }), {});
  assert.equal(badOrigin.status, 403);

  const cfg = resolveWispConfig({
    WISP_ALLOWED_HOSTS: "*.apple.com, s.mzstatic.com, wm.example.com",
    WISP_ALLOWED_ORIGINS: "same-origin, https://app.example.com",
  });
  assert.deepEqual(cfg.allowedHosts, ["*.apple.com", "s.mzstatic.com", "wm.example.com"]);
  assert.deepEqual(cfg.allowedOrigins, ["same-origin", "https://app.example.com"]);
});

test("isHostAllowed and resolveWispConfig reject leading-dot, non-DNS chars, and invalid host rules", () => {
  for (const badHost of [
    ".apple.com",
    "..apple.com",
    "a..apple.com",
    "apple.com.",
    "127.0.0.1?.apple.com",
    "foo#bar.apple.com",
    "foo\\bar.apple.com",
    "foo\x00.apple.com",
    "-bad.apple.com",
    "bad-.apple.com",
    `${"a".repeat(64)}.apple.com`,
  ]) {
    assert.equal(isHostAllowed(badHost, 443, DEFAULT_ALLOWED_HOSTS), false, JSON.stringify(badHost));
  }

  // Invalid WISP_ALLOWED_HOSTS rules (including underscore hostnames) must fail
  // explicitly instead of silently falling back to defaults.
  for (const badEnv of [
    "*.",
    "*.com",
    "*",
    ".apple.com",
    "localhost",
    "bad_host.example.com",
    "*.bad_host.example.com",
    "127.0.0.1?.apple.com",
    "a..apple.com",
    "*.apple.com, *.",
    "*.apple.com, bad_host.example.com",
  ]) {
    assert.throws(() => resolveWispConfig({ WISP_ALLOWED_HOSTS: badEnv }), /Invalid Wisp host rule/, `env=${badEnv}`);
  }
});

test("handleWisp fails closed with 500 when WISP_ALLOWED_HOSTS contains an invalid host", async () => {
  const res = await handleWisp(
    new Request("https://demo.amdl.dev/wisp/", {
      headers: { Upgrade: "websocket", Origin: "https://demo.amdl.dev" },
    }),
    { WISP_ALLOWED_HOSTS: "*.apple.com, bad_host.example.com" },
  );
  assert.equal(res.status, 500);
  assert.match(await res.text(), /Invalid Wisp configuration/);
});

test("handleWisp enforces flow-control credits, prevents HOL blocking, and bounds hostsSeen", async () => {
  const makeConnectFrame = (streamId, host) => {
    const hostBytes = new TextEncoder().encode(host);
    const buf = new Uint8Array(5 + 3 + hostBytes.byteLength);
    const dv = new DataView(buf.buffer);
    dv.setUint8(0, 0x01);
    dv.setUint32(1, streamId, true);
    dv.setUint8(5, 0x01);
    dv.setUint16(6, 443, true);
    buf.set(hostBytes, 8);
    return buf;
  };
  const makeDataFrame = (streamId, bytes) => {
    const buf = new Uint8Array(5 + bytes.byteLength);
    const dv = new DataView(buf.buffer);
    dv.setUint8(0, 0x02);
    dv.setUint32(1, streamId, true);
    buf.set(bytes, 5);
    return buf;
  };
  const makeCloseFrame = (streamId, reason = 0x02) => {
    const buf = new Uint8Array(6);
    const dv = new DataView(buf.buffer);
    dv.setUint8(0, 0x04);
    dv.setUint32(1, streamId, true);
    dv.setUint8(5, reason);
    return buf;
  };
  const parseFrame = raw => {
    const bytes = raw instanceof Uint8Array ? raw : new Uint8Array(raw);
    const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    return { type: dv.getUint8(0), streamId: dv.getUint32(1, true), payload: bytes.subarray(5) };
  };

  const sent = [];
  const listeners = new Map();
  let wsClosed = false;
  const fakeServer = {
    binaryType: "",
    accept() {},
    send(data) {
      sent.push(parseFrame(data));
    },
    close() {
      wsClosed = true;
    },
    addEventListener(type, fn) {
      listeners.set(type, fn);
    },
  };
  function FakePair() {
    this[0] = {};
    this[1] = fakeServer;
  }

  const sockets = new Map();
  const fakeConnect = ({ hostname }) => {
    let finishRead;
    const st = { hostname, closed: false, writes: 0 };
    sockets.set(hostname, st);
    return {
      writable: {
        getWriter() {
          return {
            write() {
              st.writes += 1;
              if (hostname === "slow.apple.com") {
                return new Promise(() => {});
              }
              return Promise.resolve();
            },
          };
        },
      },
      readable: {
        getReader() {
          return {
            read() {
              return new Promise(resolve => {
                finishRead = () => resolve({ done: true, value: undefined });
              });
            },
          };
        },
      },
      close() {
        st.closed = true;
        if (finishRead) finishRead();
      },
    };
  };

  const origResponse = globalThis.Response;
  class WebSocketResponse {
    constructor(_body, init) {
      this.status = init.status;
      this.webSocket = init.webSocket;
    }
  }
  globalThis.Response = WebSocketResponse;
  try {
    const res = await handleWisp(
      new Request("https://demo.amdl.dev/wisp/", {
        headers: { Upgrade: "websocket", Origin: "https://demo.amdl.dev" },
      }),
      {},
      { connect: fakeConnect, WebSocketPair: FakePair },
    );
    assert.equal(res.status, 101);
  } finally {
    globalThis.Response = origResponse;
  }

  try {
    const emitMessage = data => listeners.get("message")({ data });
    emitMessage(makeConnectFrame(1, "slow.apple.com"));
    emitMessage(makeConnectFrame(2, "fast.apple.com"));
    await new Promise(r => setTimeout(r, 10));

    // Blast past INITIAL_BUFFER_SIZE (128) on stalled stream 1.
    const payload = new Uint8Array(64);
    for (let i = 0; i < 128 + 50; i++) {
      emitMessage(makeDataFrame(1, payload));
    }
    // Close stream 2 while stream 1 write is still stalled -> must not be HOL blocked.
    emitMessage(makeCloseFrame(2));
    await new Promise(r => setTimeout(r, 20));

    const stream1Close = sent.find(f => f.type === 0x04 && f.streamId === 1);
    assert.ok(stream1Close, "expected server to close stream 1 after exceeding credits");
    assert.equal(sockets.get("slow.apple.com").closed, true);
    assert.equal(sockets.get("fast.apple.com").closed, true);

    // Legitimate streaming upload on stream 3 (> 128 frames with draining TCP) succeeds and receives CONTINUE.
    emitMessage(makeConnectFrame(3, "upload.apple.com"));
    for (let i = 0; i < 200; i++) {
      emitMessage(makeDataFrame(3, new Uint8Array(16)));
      if (i % 64 === 63) await new Promise(r => setTimeout(r, 5));
    }
    await new Promise(r => setTimeout(r, 20));
    assert.equal(sockets.get("upload.apple.com").writes, 200);
    assert.ok(sent.some(f => f.type === 0x03 && f.streamId === 3), "expected CONTINUE packet for draining stream 3");

    // Oversized WS frame must terminate the session.
    emitMessage(makeDataFrame(3, new Uint8Array(128 * 1024)));
    assert.equal(wsClosed, true, "expected oversized WS frame to close session");
  } finally {
    listeners.get("close")({ code: 1000 });
  }
});

test("handleWisp bounds async Blob ingress queue and preserves bounded hostsSeen category", async () => {
  const makeConnectFrame = (streamId, host) => {
    const hostBytes = new TextEncoder().encode(host);
    const buf = new Uint8Array(5 + 3 + hostBytes.byteLength);
    const dv = new DataView(buf.buffer);
    dv.setUint8(0, 0x01);
    dv.setUint32(1, streamId, true);
    dv.setUint8(5, 0x01);
    dv.setUint16(6, 443, true);
    buf.set(hostBytes, 8);
    return buf;
  };
  const makeCloseFrame = streamId => {
    const buf = new Uint8Array(6);
    const dv = new DataView(buf.buffer);
    dv.setUint8(0, 0x04);
    dv.setUint32(1, streamId, true);
    dv.setUint8(5, 0x02);
    return buf;
  };

  const points = [];
  const listeners = new Map();
  let wsCloseCode = 0;
  const fakeServer = {
    binaryType: "",
    accept() {},
    send() {},
    close(code) {
      wsCloseCode = code;
    },
    addEventListener(type, fn) {
      listeners.set(type, fn);
    },
  };
  function FakePair() {
    this[0] = {};
    this[1] = fakeServer;
  }
  const fakeConnect = () => {
    let finishRead;
    return {
      writable: { getWriter: () => ({ write: () => Promise.resolve() }) },
      readable: {
        getReader: () => ({
          read: () => new Promise(resolve => {
            finishRead = () => resolve({ done: true, value: undefined });
          }),
        }),
      },
      close() {
        if (finishRead) finishRead();
      },
    };
  };

  const origResponse = globalThis.Response;
  class WebSocketResponse {
    constructor(_body, init) {
      this.status = init.status;
      this.webSocket = init.webSocket;
    }
  }
  globalThis.Response = WebSocketResponse;
  try {
    const res = await handleWisp(
      new Request("https://demo.amdl.dev/wisp/", {
        headers: { Upgrade: "websocket", Origin: "https://demo.amdl.dev" },
      }),
      { DEMO_AE: { writeDataPoint: p => points.push(p) } },
      { connect: fakeConnect, WebSocketPair: FakePair },
    );
    assert.equal(res.status, 101);
  } finally {
    globalThis.Response = origResponse;
  }

  try {
    const emitMessage = data => listeners.get("message")({ data });
    // Open & close 20 distinct *.apple.com hosts + s.mzstatic.com, then flood async Blob frames.
    for (let i = 1; i <= 20; i++) {
      emitMessage(makeConnectFrame(i, `h${i}.apple.com`));
      emitMessage(makeCloseFrame(i));
    }
    emitMessage(makeConnectFrame(21, "s.mzstatic.com"));
    emitMessage(makeCloseFrame(21));

    const blob = new Blob([makeCloseFrame(999)]);
    for (let i = 0; i < 300; i++) {
      emitMessage(blob);
    }
    assert.equal(wsCloseCode, 1008, "expected Blob ingress queue overflow to close WS with 1008");
    assert.equal(points.length, 1);
    assert.equal(points[0].blobs[1], "queue_overflow");
    assert.equal(points[0].blobs[2], "mixed");
  } finally {
    listeners.get("close")({ code: 1000 });
  }
});

test("handleWisp supports compliant 16 KiB client with TCP backpressure and delayed CONTINUE across full windows", async () => {
  const makeConnectFrame = (streamId, host) => {
    const hostBytes = new TextEncoder().encode(host);
    const buf = new Uint8Array(5 + 3 + hostBytes.byteLength);
    const dv = new DataView(buf.buffer);
    dv.setUint8(0, 0x01);
    dv.setUint32(1, streamId, true);
    dv.setUint8(5, 0x01);
    dv.setUint16(6, 443, true);
    buf.set(hostBytes, 8);
    return buf;
  };
  const makeDataFrame = (streamId, bytes) => {
    const buf = new Uint8Array(5 + bytes.byteLength);
    const dv = new DataView(buf.buffer);
    dv.setUint8(0, 0x02);
    dv.setUint32(1, streamId, true);
    buf.set(bytes, 5);
    return buf;
  };
  const parseFrame = raw => {
    const bytes = raw instanceof Uint8Array ? raw : new Uint8Array(raw);
    const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    return { type: dv.getUint8(0), streamId: dv.getUint32(1, true), payload: bytes.subarray(5) };
  };

  const sent = [];
  const listeners = new Map();
  const fakeServer = {
    binaryType: "",
    accept() {},
    send(data) { sent.push(parseFrame(data)); },
    close() {},
    addEventListener(type, fn) { listeners.set(type, fn); },
  };
  function FakePair() {
    this[0] = {};
    this[1] = fakeServer;
  }

  const writeResolvers = [];
  let writeMode = "fast";
  let writesCompleted = 0;
  let socketClosed = false;
  const fakeConnect = () => {
    let finishRead;
    return {
      writable: {
        getWriter() {
          return {
            write() {
              if (writeMode === "stall") {
                return new Promise(resolve => {
                  writeResolvers.push(() => {
                    writesCompleted += 1;
                    resolve();
                  });
                });
              }
              writesCompleted += 1;
              return Promise.resolve();
            },
          };
        },
      },
      readable: {
        getReader() {
          return {
            read() {
              return new Promise(resolve => {
                finishRead = () => resolve({ done: true, value: undefined });
              });
            },
          };
        },
      },
      close() {
        socketClosed = true;
        if (finishRead) finishRead();
      },
    };
  };

  const origResponse = globalThis.Response;
  class WebSocketResponse {
    constructor(_body, init) {
      this.status = init.status;
      this.webSocket = init.webSocket;
    }
  }
  globalThis.Response = WebSocketResponse;
  try {
    const res = await handleWisp(
      new Request("https://demo.amdl.dev/wisp/", {
        headers: { Upgrade: "websocket", Origin: "https://demo.amdl.dev" },
      }),
      {},
      { connect: fakeConnect, WebSocketPair: FakePair },
    );
    assert.equal(res.status, 101);
  } finally {
    globalThis.Response = origResponse;
  }

  const flushWrites = async () => {
    writeMode = "fast";
    while (writeResolvers.length > 0) {
      writeResolvers.shift()();
      await new Promise(r => setTimeout(r, 0));
    }
    await new Promise(r => setTimeout(r, 5));
  };

  try {
    const emitMessage = data => listeners.get("message")({ data });
    const initCont = sent.find(f => f.type === 0x03 && f.streamId === 0);
    let clientCredits = new DataView(
      initCont.payload.buffer,
      initCont.payload.byteOffset,
      initCont.payload.byteLength,
    ).getUint32(0, true);
    let contIdx = 0;
    const deliverOneContinue = () => {
      while (contIdx < sent.length) {
        const f = sent[contIdx++];
        if (f.type === 0x03 && f.streamId === 1) {
          clientCredits = new DataView(
            f.payload.buffer,
            f.payload.byteOffset,
            f.payload.byteLength,
          ).getUint32(0, true);
          return true;
        }
      }
      return false;
    };

    const chunk16k = new Uint8Array(16 * 1024);
    let framesSent = 0;
    const sendFrames = n => {
      for (let i = 0; i < n; i++) {
        assert.ok(clientCredits > 0);
        clientCredits -= 1;
        framesSent += 1;
        emitMessage(makeDataFrame(1, chunk16k));
      }
    };

    emitMessage(makeConnectFrame(1, "upload.apple.com"));
    sendFrames(64);
    await new Promise(r => setTimeout(r, 10));

    writeMode = "stall";
    sendFrames(64);
    assert.equal(deliverOneContinue(), true);
    sendFrames(clientCredits);
    await new Promise(r => setTimeout(r, 5));
    assert.equal(sent.some(f => f.type === 0x04 && f.streamId === 1), false);
    assert.equal(socketClosed, false);

    for (let round = 0; round < 4; round++) {
      await flushWrites();
      writeMode = "stall";
      while (deliverOneContinue()) {
        sendFrames(clientCredits);
      }
      await new Promise(r => setTimeout(r, 5));
      assert.equal(sent.some(f => f.type === 0x04 && f.streamId === 1), false, `spurious CLOSE in round ${round}`);
    }
    await flushWrites();
    assert.equal(writesCompleted, framesSent);
    assert.ok(framesSent >= 384);
  } finally {
    listeners.get("close")({ code: 1000 });
  }
});

test("handleWisp old-stream cleanup does not delete or corrupt a reused stream ID", async () => {
  const makeConnectFrame = (streamId, host) => {
    const hostBytes = new TextEncoder().encode(host);
    const buf = new Uint8Array(5 + 3 + hostBytes.byteLength);
    const dv = new DataView(buf.buffer);
    dv.setUint8(0, 0x01);
    dv.setUint32(1, streamId, true);
    dv.setUint8(5, 0x01);
    dv.setUint16(6, 443, true);
    buf.set(hostBytes, 8);
    return buf;
  };
  const makeDataFrame = (streamId, bytes) => {
    const buf = new Uint8Array(5 + bytes.byteLength);
    const dv = new DataView(buf.buffer);
    dv.setUint8(0, 0x02);
    dv.setUint32(1, streamId, true);
    buf.set(bytes, 5);
    return buf;
  };
  const makeCloseFrame = (streamId, reason = 0x02) => {
    const buf = new Uint8Array(6);
    const dv = new DataView(buf.buffer);
    dv.setUint8(0, 0x04);
    dv.setUint32(1, streamId, true);
    dv.setUint8(5, reason);
    return buf;
  };
  const parseFrame = raw => {
    const bytes = raw instanceof Uint8Array ? raw : new Uint8Array(raw);
    const dv = new DataView(bytes.buffer, bytes.byteOffset, bytes.byteLength);
    return { type: dv.getUint8(0), streamId: dv.getUint32(1, true), payload: bytes.subarray(5) };
  };

  const sent = [];
  const listeners = new Map();
  const fakeServer = {
    binaryType: "",
    accept() {},
    send(data) { sent.push(parseFrame(data)); },
    close() {},
    addEventListener(type, fn) { listeners.set(type, fn); },
  };
  function FakePair() {
    this[0] = {};
    this[1] = fakeServer;
  }

  const sockets = [];
  const fakeConnect = ({ hostname }) => {
    let resolveRead;
    let rejectWrite;
    const st = {
      hostname,
      closed: false,
      written: [],
      deliverRead(chunk) {
        if (resolveRead) {
          const r = resolveRead;
          resolveRead = null;
          r({ done: false, value: chunk });
        }
      },
      finishRead() {
        if (resolveRead) {
          const r = resolveRead;
          resolveRead = null;
          r({ done: true, value: undefined });
        }
      },
      failWrite(err) {
        if (rejectWrite) {
          const r = rejectWrite;
          rejectWrite = null;
          r(err);
        }
      },
    };
    sockets.push(st);
    return {
      writable: {
        getWriter() {
          return {
            write(chunk) {
              st.written.push(new Uint8Array(chunk));
              if (hostname === "old.apple.com") {
                return new Promise((_, reject) => { rejectWrite = reject; });
              }
              return Promise.resolve();
            },
          };
        },
      },
      readable: {
        getReader() {
          return {
            read() {
              return new Promise(resolve => { resolveRead = resolve; });
            },
          };
        },
      },
      close() {
        st.closed = true;
      },
    };
  };

  const origResponse = globalThis.Response;
  class WebSocketResponse {
    constructor(_body, init) {
      this.status = init.status;
      this.webSocket = init.webSocket;
    }
  }
  globalThis.Response = WebSocketResponse;
  try {
    const res = await handleWisp(
      new Request("https://demo.amdl.dev/wisp/", {
        headers: { Upgrade: "websocket", Origin: "https://demo.amdl.dev" },
      }),
      {},
      { connect: fakeConnect, WebSocketPair: FakePair },
    );
    assert.equal(res.status, 101);
  } finally {
    globalThis.Response = origResponse;
  }

  try {
    const emitMessage = data => listeners.get("message")({ data });
    emitMessage(makeConnectFrame(1, "old.apple.com"));
    emitMessage(makeDataFrame(1, new TextEncoder().encode("old-req")));
    emitMessage(makeCloseFrame(1));
    emitMessage(makeConnectFrame(1, "new.apple.com"));
    await new Promise(r => setTimeout(r, 10));

    const [oldSock, newSock] = sockets;
    oldSock.deliverRead(new TextEncoder().encode("stale-old-bytes"));
    oldSock.finishRead();
    oldSock.failWrite(new Error("old socket closed"));
    await new Promise(r => setTimeout(r, 20));

    assert.equal(
      sent.some(f => f.type === 0x02 && f.streamId === 1 && new TextDecoder().decode(f.payload) === "stale-old-bytes"),
      false,
    );
    assert.equal(sent.some(f => f.type === 0x04 && f.streamId === 1), false);
    assert.equal(newSock.closed, false);

    emitMessage(makeDataFrame(1, new TextEncoder().encode("fresh-req")));
    newSock.deliverRead(new TextEncoder().encode("fresh-resp"));
    await new Promise(r => setTimeout(r, 15));

    assert.equal(newSock.written.length, 1);
    assert.equal(new TextDecoder().decode(newSock.written[0]), "fresh-req");
    assert.equal(
      sent.some(f => f.type === 0x02 && f.streamId === 1 && new TextDecoder().decode(f.payload) === "fresh-resp"),
      true,
    );
  } finally {
    listeners.get("close")({ code: 1000 });
  }
});
