import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import vm from "node:vm";

const origin = "https://demo.amdl.dev";
const wrapperUrl = origin + "/demo/wrapper";
const worker = readFileSync(new URL("./page/backend-worker.js", import.meta.url), "utf8");

// Stop the bootstrap at the WASM fetch. Only the real command port and fetch
// adapter are needed to exercise a request while the backend is loading.
function connect(fetchFn, onRefresh, cfg = {}) {
  const self = { location: { origin, href: origin + "/build/hash/worker.js" }, fetch: fetchFn, crypto };
  const port = {
    start() {},
    postMessage(msg) {
      if (msg.type !== "demo-session-refresh") return;
      onRefresh(msg, ok => port.onmessage({ data: { type: "demo-session-refreshed", seq: msg.seq, ok } }));
    },
  };
  vm.runInNewContext(worker, {
    self, crypto, btoa, URL, Request, Headers, TextEncoder, setTimeout, clearTimeout,
    importScripts() {}, Go: class {}, fetch: () => new Promise(() => {}),
  });
  self.onmessage({ data: { type: "connect", port, wrapperUrl: wrapperUrl + "/", demoSession: true, ...cfg } });
  return self.fetch;
}

function unauthorized(reason = "refresh", headers = {}) {
  return new Response("original error", { status: 401, headers: { "x-demo-auth": reason, ...headers } });
}

test("wrapper retry preserves POST bytes, method and caller headers with or without a signing key", async () => {
  const { privateKey } = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign", "verify"]);
  for (const [input, init, key] of [
    [new Request(wrapperUrl, { method: "POST", body: Uint8Array.of(0, 255, 128) }), undefined, privateKey],
    ["/demo/wrapper/data", { method: "POST", body: "日本語" }, privateKey],
    [wrapperUrl + "/data", { method: "POST", body: Uint8Array.of(1, 2, 255) }, null],
  ]) {
    const headers = input instanceof Request ? input.headers : (init.headers = new Headers());
    headers.set("x-test", "preserve");
    const expected = new Request(input instanceof Request ? input.clone() : new URL(input, origin), init);
    const bodies = [], proofs = [];
    const wrapped = connect(async (input, init) => {
      const req = new Request(input, init);
      assert.equal(req.method, "POST");
      assert.equal(req.headers.get("x-test"), "preserve");
      bodies.push(await req.bytes());
      proofs.push(req.headers.get("X-Demo-Proof"));
      return bodies.length === 1 ? unauthorized() : new Response();
    }, (msg, reply) => reply(true), { dpopPrivateKey: key });
    assert.equal((await wrapped(input, init)).status, 200);
    assert.deepEqual(bodies[0], await expected.bytes());
    assert.deepEqual(bodies[1], bodies[0]);
    assert.equal(headers.has("X-Demo-Proof"), false);
    if (key) assert.notEqual(proofs[0], proofs[1]);
    else assert.deepEqual(proofs, [null, null]);
  }
});

test("only the configured same-origin wrapper subtree participates in refresh", async () => {
  const seen = [];
  const raw = async (input, init) => { seen.push([input, init]); return unauthorized(); };
  const wrapped = connect(raw, () => assert.fail("unexpected refresh"));
  for (const [input, init] of [
    [wrapperUrl + "-other"], [wrapperUrl + "/_session"], [wrapperUrl + "/admin"],
    [wrapperUrl + "/admin/users"], [wrapperUrl + "/_admin/status"], ["/build/hash/worker.js"],
    ["https://hm.amdl.dev/demo/wrapper"], [new Request(wrapperUrl, { headers: { Authorization: "Bearer user" } })],
    [wrapperUrl, { headers: { Authorization: "" } }],
  ]) {
    await wrapped(input, init);
    const [rawInput, rawInit] = seen.pop();
    assert.equal(rawInput, input);
    assert.equal(rawInit, init);
  }
  assert.equal(connect(raw, null, { wrapperUrl: "https://hm.amdl.dev/wrapper" }), raw);
  assert.equal(connect(raw, null, { demoSession: false }), raw);
});

test("malformed clock hints, rejected refreshes and lost replies leave the original 401 readable", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let attempts = 0, refreshes = 0;
  const { privateKey } = await crypto.subtle.generateKey({ name: "ECDSA", namedCurve: "P-256" }, false, ["sign", "verify"]);
  for (const time of [undefined, "", "120.1", "NaN", "2e9", "99999999999999999"]) {
    const wrapped = connect(async () => {
      attempts++;
      return unauthorized("dpop-clock-skew", time === undefined ? {} : { "x-server-time": time });
    }, () => assert.fail("unexpected refresh"), { dpopPrivateKey: privateKey });
    assert.equal(await (await wrapped(wrapperUrl)).text(), "original error");
  }
  assert.equal(attempts, 6);
  const wrapped = connect(async () => unauthorized(), (msg, reply) => {
    if (++refreshes === 1) reply(false);
    else queueMicrotask(() => t.mock.timers.tick(180000));
  });
  for (let i = 0; i < 2; i++) assert.equal(await (await wrapped(wrapperUrl)).text(), "original error");
  assert.equal(refreshes, 2);
});

test("backend-worker emits throttled demo-session-activity only for same-origin wrapper requests", async () => {
  const activities = [];
  const self = { location: { origin, href: origin + "/build/hash/worker.js" }, fetch: async () => new Response("ok"), crypto };
  const port = {
    start() {},
    postMessage(msg) {
      if (msg.type === "demo-session-activity") activities.push(msg);
    },
  };
  vm.runInNewContext(worker, {
    self, crypto, btoa, URL, Request, Headers, TextEncoder, setTimeout, clearTimeout,
    importScripts() {}, Go: class {}, fetch: () => new Promise(() => {}),
  });
  self.onmessage({ data: { type: "connect", port, wrapperUrl: wrapperUrl + "/", demoSession: true } });

  // External host or Authorization-authenticated calls must NOT signal Demo wrapper activity.
  await self.fetch("https://hm.amdl.dev/status");
  await self.fetch(wrapperUrl + "/status", { headers: { Authorization: "Bearer my-key" } });
  assert.equal(activities.length, 0);

  // First same-origin wrapper request emits activity once; rapid follow-ups are throttled.
  await self.fetch(wrapperUrl + "/status");
  await self.fetch(wrapperUrl + "/m3u8?adamId=1");
  assert.equal(activities.length, 1);
});
