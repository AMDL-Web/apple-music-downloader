import assert from "node:assert/strict";
import test from "node:test";
import { applyRuntimeEnvOverrides } from "./runtime-config.mjs";
import { validateInstanceConfig, loadInstanceConfig } from "./config.mjs";
import { attachDemoSessionProperties, createDemoSessionManager } from "./public/demo-session.js";

const origin = "https://demo.amdl.dev";
const siteKey = "0x4AAAAAAA_demo_test_sitekey";
const wrapperUrl = origin + "/wrapper/";
const options = { origin, siteKey, wrapperUrl, container: {} };

test("invalid sitekeys cannot enable Turnstile and an empty override turns it off", () => {
  const demo = loadInstanceConfig({ profile: "demo" });
  const baseDisabled = { ...demo, turnstileSiteKey: "" };
  for (const key of ["short", " " + siteKey, siteKey + "\n", "a".repeat(129), null, 12345678]) {
    assert.throws(() => validateInstanceConfig({ ...demo, turnstileSiteKey: key }), /turnstileSiteKey/);
    const { instance } = applyRuntimeEnvOverrides(baseDisabled, { AMDL_TURNSTILE_SITE_KEY: key });
    assert.equal(instance.turnstileSiteKey, "");
  }
  const enabled = applyRuntimeEnvOverrides(baseDisabled, { AMDL_TURNSTILE_SITE_KEY: siteKey });
  const disabled = applyRuntimeEnvOverrides(enabled.instance, { AMDL_TURNSTILE_SITE_KEY: "" });
  assert.equal(disabled.instance.turnstileSiteKey, "");
  assert.notEqual(disabled.overrideRev, enabled.overrideRev);
});

test("a redundant Turnstile override leaves the cache revision unchanged", () => {
  const demo = loadInstanceConfig({ profile: "demo" });
  for (const turnstileSiteKey of ["", siteKey]) {
    const base = { ...demo, turnstileSiteKey };
    for (const env of [{}, { AMDL_TITLE: "Custom demo" }]) {
      const unchanged = applyRuntimeEnvOverrides(base, env);
      const repeated = applyRuntimeEnvOverrides(base, { ...env, AMDL_TURNSTILE_SITE_KEY: turnstileSiteKey });
      assert.equal(repeated.overrideRev, unchanged.overrideRev);
    }
  }
});

test("disabled sessions never load a widget or allocate a key", async () => {
  let loads = 0;
  for (const override of [
    { siteKey: "" }, { siteKey: "  " }, { wrapperUrl: "" }, { wrapperUrl: "/wrapper" },
    { wrapperUrl: "https://demo.amdl.dev:444/wrapper" }, { wrapperUrl: "http://demo.amdl.dev/wrapper" },
    { wrapperUrl: "https://hm.amdl.dev/" }, { wrapperUrl: "blob:" + wrapperUrl },
    { wrapperUrl: "https://user@demo.amdl.dev/wrapper" },
  ]) {
    const mgr = createDemoSessionManager({ ...options, ...override, loadTurnstile() { loads++; } });
    assert.equal(mgr.enabled, false);
    mgr.startLifecycle();
    assert.equal((await mgr.ensureSession()).ok, false);
    assert.equal((await mgr.refreshSession()).ok, false);
    assert.equal(await mgr.getDpopPrivateKey(), null);
    mgr.dispose();
  }
  assert.equal(loads, 0);
});

function widget(execute) {
  let callbacks;
  return {
    render(_, opts) { callbacks = opts; return "widget"; },
    execute() { execute(callbacks); },
    remove() {},
  };
}

test("visible refresh timer, hidden deferral and online catch-up share one key and stop on disposal", async t => {
  t.mock.timers.enable({ apis: ["setTimeout", "Date"], now: 100000 });
  const documentObj = new EventTarget();
  const windowObj = new EventTarget();
  function visibility(state) {
    documentObj.visibilityState = state;
    documentObj.dispatchEvent(new Event("visibilitychange"));
  }
  visibility("hidden");
  const keys = [];
  let executions = 0;
  const mgr = createDemoSessionManager({
    ...options, documentObj, windowObj,
    loadTurnstile: () => widget(opts => opts.callback("token-" + ++executions)),
    fetchFn: async (url, init) => {
      assert.equal(url, origin + "/wrapper/_session");
      keys.push(JSON.parse(init.body).dpopJwk);
      return Response.json({ ok: true, refreshAfterMs: 1000 });
    },
  });
  t.after(() => mgr.dispose());
  const key = await mgr.getDpopPrivateKey();
  mgr.startLifecycle();
  await mgr.ensureSession({ reason: "proactive" });
  assert.equal(executions, 0);
  visibility("visible");
  await Promise.resolve();
  assert.equal((await mgr.ensureSession()).ok, true);
  assert.equal(executions, 1);
  t.mock.timers.tick(999);
  windowObj.dispatchEvent(new Event("online"));
  assert.equal(executions, 1);
  t.mock.timers.tick(1);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(executions, 2);
  visibility("hidden");
  t.mock.timers.tick(2000);
  windowObj.dispatchEvent(new Event("online"));
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(executions, 2);
  visibility("visible");
  windowObj.dispatchEvent(new Event("online"));
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(executions, 3);
  assert.equal(await mgr.getDpopPrivateKey(), key);
  assert.deepEqual(keys, [keys[0], keys[0], keys[0]]);
  // A backgrounded browser can suspend its timers without a visibility event.
  t.mock.timers.setTime(Date.now() + 2000);
  windowObj.dispatchEvent(new Event("online"));
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(executions, 4);
  mgr.dispose();
  t.mock.timers.tick(2000);
  visibility("visible");
  windowObj.dispatchEvent(new Event("online"));
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(executions, 4);
});

test("hidden tabs defer proactive checks but can start a session and recover concurrent 401s", async t => {
  const documentObj = { visibilityState: "hidden" };
  let now = 1000, loads = 0, posts = 0;
  const mgr = createDemoSessionManager({
    ...options, documentObj, now: () => now,
    loadTurnstile() {
      loads++;
      return widget(opts => opts.callback("token"));
    },
    fetchFn: async () => { posts++; return Response.json({ ok: true, refreshAfterMs: 1000 }); },
  });
  t.after(() => mgr.dispose());
  assert.equal((await mgr.ensureSession({ reason: "proactive" })).ok, false);
  assert.equal(loads, 0);
  const startedAt = ++now;
  const replies = await Promise.all([
    mgr.refreshSession({ startedAt, reason: "401" }),
    mgr.refreshSession({ startedAt, reason: "401-ip-change" }),
  ]);
  assert.deepEqual(replies, [{ ok: true }, { ok: true }]);
  assert.equal(posts, 1);
  assert.equal((await mgr.ensureSession({ reason: "boot" })).ok, true);
  assert.equal(loads, 2);
  assert.equal(posts, 2);
});

test("a proactive load that becomes hidden only proceeds if a 401 joins it", async t => {
  const documentObj = { visibilityState: "visible" };
  let loading = Promise.withResolvers();
  let posts = 0;
  const mgr = createDemoSessionManager({
    ...options, documentObj,
    loadTurnstile: () => loading.promise,
    fetchFn: async () => { posts++; return Response.json({ ok: true }); },
  });
  t.after(() => mgr.dispose());
  const deferred = mgr.ensureSession({ reason: "proactive" });
  documentObj.visibilityState = "hidden";
  loading.resolve(widget(opts => opts.callback("token")));
  assert.equal((await deferred).ok, false);
  assert.equal(posts, 0);

  loading = Promise.withResolvers();
  documentObj.visibilityState = "visible";
  const scheduled = mgr.ensureSession({ reason: "proactive" });
  documentObj.visibilityState = "hidden";
  const recovery = mgr.refreshSession({ reason: "401", startedAt: Date.now() });
  loading.resolve(widget(opts => opts.callback("token")));
  assert.equal((await recovery).ok, true);
  assert.equal((await scheduled).ok, true);
  assert.equal(posts, 1);
});

test("blocked loads, stalled widgets and callback errors release callers and dismiss the prompt", async t => {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const states = [];
  let posts = 0;
  let attempt = 0;
  const mgr = createDemoSessionManager({
    ...options,
    onInteractiveChange: visible => states.push(visible),
    loadTurnstile() {
      attempt++;
      if (attempt === 1) return new Promise(() => {});
      return widget(opts => {
        opts["before-interactive-callback"]();
        if (attempt === 3) opts["error-callback"]("110100");
        if (attempt === 4) opts.callback("token");
      });
    },
    fetchFn: async () => { posts++; return Response.json({ ok: true }); },
  });
  await mgr.getDpopPrivateKey();
  for (let i = 1; i <= 4; i++) {
    const pending = mgr.ensureSession();
    await new Promise(resolve => setImmediate(resolve));
    t.mock.timers.tick(300000);
    const result = await pending;
    assert.equal(result.ok, i === 4);
    if (!result.ok) assert.ok(result.error);
  }
  assert.deepEqual(states, [true, false, true, false, true, false]);
  assert.equal(posts, 1);
  mgr.dispose();
});

test("without Web Crypto the same-origin session still exchanges a token without a key", async t => {
  t.mock.getter(globalThis, "crypto", () => undefined);
  const payloads = [];
  const mgr = createDemoSessionManager({
    ...options,
    loadTurnstile: () => widget(opts => opts.callback("test-token")),
    fetchFn: async (_, init) => {
      payloads.push(JSON.parse(init.body));
      return Response.json({ ok: true, dpopBound: false });
    },
  });
  assert.equal(await mgr.getDpopPrivateKey(), null);
  assert.equal((await mgr.ensureSession()).ok, true);
  assert.deepEqual(payloads, [{ turnstileToken: "test-token" }]);
  mgr.dispose();
});

test("disposal releases an active challenge and late callbacks cannot reopen it or mint", async () => {
  const ready = Promise.withResolvers();
  const states = [];
  let posts = 0;
  const mgr = createDemoSessionManager({
    ...options,
    loadTurnstile: () => widget(opts => {
      opts["before-interactive-callback"]();
      ready.resolve(opts);
    }),
    fetchFn: async () => { posts++; return Response.json({ ok: true }); },
    onInteractiveChange: value => states.push(value),
  });
  const result = mgr.ensureSession();
  const callbacks = await ready.promise;
  mgr.dispose();
  assert.equal((await result).ok, false);
  callbacks["before-interactive-callback"]();
  callbacks.callback("late");
  await new Promise(resolve => setImmediate(resolve));
  assert.deepEqual(states, [true, false]);
  assert.equal(posts, 0);
});

function makeFakeIndexedDB() {
  const stores = new Map();
  return {
    open(name) {
      const req = {};
      queueMicrotask(() => {
        if (!stores.has(name)) stores.set(name, new Map());
        const dbStores = stores.get(name);
        req.result = {
          objectStoreNames: { contains: store => dbStores.has(store) },
          createObjectStore: store => { dbStores.set(store, new Map()); },
          transaction(store) {
            const tx = {};
            const map = dbStores.get(store) || new Map();
            return {
              objectStore() {
                return {
                  get(key) {
                    const r = {};
                    queueMicrotask(() => { r.result = map.get(key); r.onsuccess?.(); });
                    return r;
                  },
                  put(val, key) {
                    map.set(key, val);
                    queueMicrotask(() => { tx.oncomplete?.(); });
                  },
                };
              },
              set oncomplete(fn) { tx.oncomplete = fn; },
              set onabort(fn) { tx.onabort = fn; },
              set onerror(fn) { tx.onerror = fn; },
            };
          },
          close() {},
        };
        if (!dbStores.has("kv")) req.onupgradeneeded?.();
        req.onsuccess?.();
      });
      return req;
    },
  };
}

test("on-demand activity skips Turnstile while paused, persists P-256 key in IndexedDB, and reuses active cookie across reloads", async () => {
  const idb = makeFakeIndexedDB();
  let loads = 0, probes = 0, posts = 0, activeJkt = "";
  let firstMintDone = Promise.withResolvers();
  let reloadProbeDone = Promise.withResolvers();
  const fetchFn = async (url, init = {}) => {
    const u = new URL(url);
    if ((init.method || "GET") === "GET") {
      probes++;
      const jkt = u.searchParams.get("jkt") || "";
      const active = Boolean(activeJkt && jkt === activeJkt);
      if (probes === 2) queueMicrotask(() => reloadProbeDone.resolve());
      return Response.json({ ok: true, active, refreshAfterMs: active ? 2_400_000 : 0 });
    }
    posts++;
    const body = JSON.parse(init.body);
    const { crv, kty, x, y } = body.dpopJwk;
    const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(JSON.stringify({ crv, kty, x, y })));
    activeJkt = Buffer.from(digest).toString("base64url");
    queueMicrotask(() => firstMintDone.resolve());
    return Response.json({ ok: true, refreshAfterMs: 2_400_000 });
  };

  // 1) Page load without wrapper activity (e.g. remote decryption paused) must NEVER probe or load Turnstile.
  const first = createDemoSessionManager({
    ...options,
    indexedDBObj: idb,
    requireActivity: true,
    loadTurnstile: () => { loads++; return widget(opts => opts.callback("tok-1")); },
    fetchFn,
  });
  first.startLifecycle();
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(probes, 0);
  assert.equal(loads, 0);
  assert.equal(posts, 0);

  // 2) First real /wrapper/* activity probes GET /_session (active: false), then mints once.
  first.noteActivity();
  await firstMintDone.promise;
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(probes, 1);
  assert.equal(loads, 1);
  assert.equal(posts, 1);
  const firstKey = await first.getDpopPrivateKey();
  first.dispose();

  // 3) Page reload: second manager restores the SAME non-extractable key from IndexedDB,
  // probes GET /_session?jkt=... -> active: true, and NEVER loads Turnstile or pops up!
  const reloaded = createDemoSessionManager({
    ...options,
    indexedDBObj: idb,
    requireActivity: true,
    loadTurnstile: () => { loads++; return widget(opts => opts.callback("unexpected")); },
    fetchFn,
  });
  reloaded.startLifecycle();
  assert.equal(await reloaded.getDpopPrivateKey(), firstKey);
  reloaded.noteActivity();
  await reloadProbeDone.promise;
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(probes, 2);
  assert.equal(loads, 1);
  assert.equal(posts, 1);
  reloaded.dispose();
});

test("requireActivity skips proactive Turnstile refresh after the user pauses or stops using the Demo wrapper", async t => {
  t.mock.timers.enable({ apis: ["setTimeout", "Date"], now: 100000 });
  const documentObj = new EventTarget();
  documentObj.visibilityState = "visible";
  let loads = 0, posts = 0;
  const minted = Promise.withResolvers();
  const mgr = createDemoSessionManager({
    ...options,
    documentObj,
    indexedDBObj: null,
    requireActivity: true,
    loadTurnstile: () => { loads++; return widget(opts => opts.callback("tok")); },
    fetchFn: async (_url, init = {}) => {
      if ((init.method || "GET") === "GET") return Response.json({ ok: true, active: false });
      posts++;
      queueMicrotask(() => minted.resolve());
      return Response.json({ ok: true, refreshAfterMs: 1000 });
    },
  });
  t.after(() => mgr.dispose());
  await mgr.getDpopPrivateKey();
  mgr.startLifecycle();
  mgr.noteActivity();
  await minted.promise;
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(posts, 1);
  assert.equal(loads, 1);

  // No further wrapper activity (user paused remote decryption): advancing past refreshAt must NOT fire Turnstile.
  t.mock.timers.tick(5000);
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(posts, 1);
  assert.equal(loads, 1);
});

test("legacy builds that read wrapperUrl without refreshWrapperSession warm an L1 session, while modern builds stay demand-driven", async () => {
  const idb = makeFakeIndexedDB();
  let probes = 0, loads = 0, posts = 0, activeJkt = "";
  let legacyMinted = Promise.withResolvers();
  let reloadProbed = Promise.withResolvers();

  const fetchFn = async (url, init = {}) => {
    const u = new URL(url);
    if ((init.method || "GET") === "GET") {
      probes++;
      const jkt = u.searchParams.get("jkt") || "";
      const active = Boolean(activeJkt && jkt === activeJkt);
      if (probes === 2) queueMicrotask(() => reloadProbed.resolve());
      return Response.json({ ok: true, active, refreshAfterMs: active ? 2_400_000 : 0 });
    }
    posts++;
    const body = JSON.parse(init.body);
    const { crv, kty, x, y } = body.dpopJwk;
    const digest = await crypto.subtle.digest("SHA-256", new TextEncoder().encode(JSON.stringify({ crv, kty, x, y })));
    activeJkt = Buffer.from(digest).toString("base64url");
    queueMicrotask(() => legacyMinted.resolve());
    return Response.json({ ok: true, refreshAfterMs: 2_400_000 });
  };

  // 1) Modern build (>= PR #880): reads wrapperUrl + refreshWrapperSession in the same boot turn -> stays strictly on-demand.
  const modernMgr = createDemoSessionManager({
    ...options,
    indexedDBObj: idb,
    requireActivity: true,
    loadTurnstile: () => { loads++; return widget(opts => opts.callback("unexpected-modern")); },
    fetchFn,
  });
  modernMgr.startLifecycle();
  const modernDemo = attachDemoSessionProperties({}, modernMgr, {
    wrapperUrl,
    dpopPrivateKey: await modernMgr.getDpopPrivateKey(),
  });
  assert.equal(modernDemo.wrapperUrl, wrapperUrl);
  assert.equal(typeof modernDemo.refreshWrapperSession, "function");
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(probes, 0);
  assert.equal(loads, 0);
  assert.equal(posts, 0);
  modernMgr.dispose();

  // 2) Legacy build (<= v2.8.3): reads wrapperUrl but NEVER reads refreshWrapperSession -> probes and mints L1 session.
  const legacyMgr = createDemoSessionManager({
    ...options,
    indexedDBObj: idb,
    requireActivity: true,
    loadTurnstile: () => { loads++; return widget(opts => opts.callback("legacy-tok")); },
    fetchFn,
  });
  legacyMgr.startLifecycle();
  const legacyDemo = attachDemoSessionProperties({}, legacyMgr, {
    wrapperUrl,
    dpopPrivateKey: await legacyMgr.getDpopPrivateKey(),
  });
  assert.equal(legacyDemo.wrapperUrl, wrapperUrl);
  await legacyMinted.promise;
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(probes, 1);
  assert.equal(loads, 1);
  assert.equal(posts, 1);
  legacyMgr.dispose();

  // 3) Reload on legacy build reuses the active cookie via GET /_session?jkt=... without loading Turnstile again.
  const reloadedLegacy = createDemoSessionManager({
    ...options,
    indexedDBObj: idb,
    requireActivity: true,
    loadTurnstile: () => { loads++; return widget(opts => opts.callback("unexpected-reload")); },
    fetchFn,
  });
  reloadedLegacy.startLifecycle();
  const reloadedDemo = attachDemoSessionProperties({}, reloadedLegacy, {
    wrapperUrl,
    dpopPrivateKey: await reloadedLegacy.getDpopPrivateKey(),
  });
  assert.equal(reloadedDemo.wrapperUrl, wrapperUrl);
  await reloadProbed.promise;
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(probes, 2);
  assert.equal(loads, 1);
  assert.equal(posts, 1);
  reloadedLegacy.dispose();
});
