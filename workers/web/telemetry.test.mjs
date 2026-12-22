import test from "node:test";
import assert from "node:assert/strict";
import { serveBuild } from "./router.mjs";
import { classifyBuildFileKind, classifyWispHostCategory } from "./telemetry.mjs";
import { handleWisp } from "./wisp.mjs";

function makeMemoryCache() {
  const store = new Map();
  return {
    async match(key) {
      const hit = store.get(typeof key === "string" ? key : key.url);
      return hit ? hit.clone() : undefined;
    },
    async put(key, res) {
      store.set(typeof key === "string" ? key : key.url, res.clone());
    },
  };
}

function makeFakeBucket(objects) {
  return {
    async get(key) {
      const item = objects[key];
      if (!item) return null;
      const bytes = typeof item === "string" ? new TextEncoder().encode(item) : item;
      return {
        body: bytes,
        size: bytes.byteLength,
        httpEtag: '"etag-1"',
        async json() {
          return JSON.parse(new TextDecoder().decode(bytes));
        },
      };
    },
  };
}

function makeCtx() {
  const pending = [];
  return {
    waitUntil(p) {
      pending.push(Promise.resolve(p));
    },
    async flush() {
      await Promise.all(pending);
    },
  };
}

test("classifyBuildFileKind and classifyWispHostCategory stay coarse and privacy-safe", () => {
  assert.equal(classifyBuildFileKind("amdl-app.1234.wasm"), "app_wasm");
  assert.equal(classifyBuildFileKind("amdl-backend.5678.wasm.br"), "backend_wasm");
  assert.equal(classifyBuildFileKind("legacy.wasm"), "single_wasm");
  assert.equal(classifyBuildFileKind("boot.js"), "js");

  assert.equal(classifyWispHostCategory(new Set()), "none");
  assert.equal(classifyWispHostCategory(new Set(["amp-api.music.apple.com"])), "apple");
  assert.equal(classifyWispHostCategory(new Set(["s.mzstatic.com"])), "mzstatic");
  assert.equal(classifyWispHostCategory(new Set(["play.itunes.apple.com", "s.mzstatic.com"])), "mixed");
});

test("serveBuild writes page, versions, and wasm cache HIT/MISS telemetry without PII", async () => {
  const buildId = "1eb0b2ff753b70655dec626021ebd9a71b3c614cd8c716487a6f3c139a3c12cf";
  const index = JSON.stringify({
    schema: 1,
    builds: [
      {
        id: buildId,
        channel: "stable",
        version: "v2.7.1",
        commit: "c189041b",
        date: "2026-12-22T20:15:28Z",
        bytes: 1234,
        split: true,
      },
    ],
  });
  const wasmBytes = new Uint8Array([1, 2, 3, 4, 5, 6]);
  const bucket = makeFakeBucket({
    "v1/index.json": index,
    [`v1/${buildId}/amdl-app.abc.wasm.br`]: wasmBytes,
  });
  const cache = makeMemoryCache();
  const ctx = makeCtx();
  const points = [];
  const env = {
    DEMO_AE: {
      writeDataPoint(p) {
        points.push(p);
      },
    },
  };
  const instance = {
    mode: "demo",
    title: "AMDL Demo",
    channels: ["stable"],
    onboarding: "privacy",
    wisp: { enabled: true, url: "same-origin" },
  };

  const pageReq = new Request("https://demo.amdl.dev/", {
    headers: { "Accept-Language": "zh-CN,zh;q=0.9" },
  });
  pageReq.cf = { colo: "NRT", country: "JP" };
  const pageRes = await serveBuild(pageReq, bucket, cache, ctx, { instance, env });
  assert.equal(pageRes.status, 200);
  await ctx.flush();

  const pageHitRes = await serveBuild(pageReq, bucket, cache, ctx, { instance, env });
  assert.equal(pageHitRes.status, 200);
  assert.equal(pageHitRes.headers.get("X-Demo-Cache"), "HIT");

  const wasmReq = new Request(`https://demo.amdl.dev/build/${buildId}/amdl-app.abc.wasm`);
  wasmReq.cf = { colo: "NRT", country: "JP" };
  const wasmMiss = await serveBuild(wasmReq, bucket, cache, ctx, { instance, env });
  assert.equal(wasmMiss.status, 200);
  await ctx.flush();
  const wasmHit = await serveBuild(wasmReq, bucket, cache, ctx, { instance, env });
  assert.equal(wasmHit.status, 200);

  assert.equal(points.length, 4);
  assert.deepEqual(points[0].indexes, ["page"]);
  assert.equal(points[0].blobs[1], "zh-Hans");
  assert.equal(points[0].blobs[2], "MISS");
  assert.equal(points[0].blobs[4], "NRT");
  assert.equal(points[0].blobs[5], "JP");
  assert.equal(points[1].blobs[2], "HIT");

  assert.deepEqual(points[2].indexes, ["wasm"]);
  assert.equal(points[2].blobs[1], "app_wasm");
  assert.equal(points[2].blobs[2], "MISS");
  assert.equal(points[2].blobs[3], buildId.slice(0, 12));
  assert.equal(points[2].doubles[2], 6);
  assert.equal(points[3].blobs[2], "HIT");
  assert.equal(points[3].doubles[2], 6);
});

test("handleWisp emits reject telemetry and aggregated session summary without raw hostnames", async () => {
  const points = [];
  const env = {
    WISP_ENABLED: "true",
    WISP_ALLOWED_HOSTS: "*.apple.com,s.mzstatic.com",
    WISP_ALLOWED_ORIGINS: "same-origin",
    DEMO_AE: {
      writeDataPoint(p) {
        points.push(p);
      },
    },
  };

  // 1. Forbidden origin -> wisp_reject
  const badReq = new Request("https://demo.amdl.dev/wisp/", {
    headers: { Upgrade: "websocket", Origin: "https://evil.example" },
  });
  badReq.cf = { colo: "FRA", country: "DE" };
  const badRes = await handleWisp(badReq, env, {});
  assert.equal(badRes.status, 403);
  assert.equal(points.length, 1);
  assert.deepEqual(points[0].indexes, ["wisp_reject"]);
  assert.equal(points[0].blobs[1], "origin_denied");

  // 2. Active session -> open 1 allowed stream + 1 blocked stream, send/recv data, close
  const listeners = new Map();
  const fakeServer = {
    binaryType: "",
    accept() {},
    send() {},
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
      writable: {
        getWriter() {
          return { async write() {} };
        },
      },
      readable: {
        getReader() {
          let sent = false;
          return {
            async read() {
              if (!sent) {
                sent = true;
                return { done: false, value: new Uint8Array([9, 8, 7, 6]) };
              }
              return new Promise(resolve => {
                finishRead = () => resolve({ done: true, value: undefined });
              });
            },
          };
        },
      },
      close() {
        if (finishRead) finishRead();
      },
    };
  };

  const okReq = new Request("https://demo.amdl.dev/wisp/", {
    headers: { Upgrade: "websocket", Origin: "https://demo.amdl.dev" },
  });
  okReq.cf = { colo: "NRT", country: "JP" };
  const origResponse = globalThis.Response;
  class WebSocketResponse {
    constructor(body, init) {
      this.status = init.status;
      this.webSocket = init.webSocket;
    }
  }
  globalThis.Response = WebSocketResponse;
  try {
    const res = await handleWisp(okReq, env, { connect: fakeConnect, WebSocketPair: FakePair });
    assert.equal(res.status, 101);
  } finally {
    globalThis.Response = origResponse;
  }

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

  listeners.get("message")({ data: makeConnectFrame(1, "amp-api.music.apple.com") });
  listeners.get("message")({ data: makeDataFrame(1, new Uint8Array([1, 2, 3])) });
  listeners.get("message")({ data: makeConnectFrame(2, "blocked.example.com") });
  await new Promise(r => setTimeout(r, 20));
  listeners.get("close")({ code: 1000 });
  // Duplicate close/error must not double-emit
  listeners.get("error")({});

  assert.equal(points.length, 2);
  const summary = points[1];
  assert.deepEqual(summary.indexes, ["wisp_session"]);
  assert.equal(summary.blobs[1], "normal");
  assert.equal(summary.blobs[2], "apple");
  assert.equal(summary.blobs[3], "1000");
  assert.equal(summary.blobs.join("|").includes("music.apple.com"), false);
  assert.equal(summary.doubles[1], 1); // streamsOpened
  assert.equal(summary.doubles[2], 1); // streamsBlocked
  assert.equal(summary.doubles[5], 3); // bytesUp
  assert.equal(summary.doubles[6], 4); // bytesDown
  assert.equal(summary.doubles[7], 1); // maxConcurrentStreams
});
