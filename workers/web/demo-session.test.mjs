import assert from "node:assert/strict";
import test from "node:test";
import { applyRuntimeEnvOverrides } from "./runtime-config.mjs";
import { validateInstanceConfig, loadInstanceConfig } from "./config.mjs";
import { createDemoSessionManager } from "./public/demo-session.js";

const origin = "https://demo.amdl.dev";
const siteKey = "0x4AAAAAAA_demo_test_sitekey";
const wrapperUrl = origin + "/wrapper/";
const options = { origin, siteKey, wrapperUrl, container: {} };

test("invalid sitekeys cannot enable Turnstile and an empty override turns it off", () => {
  const demo = loadInstanceConfig({ profile: "demo" });
  for (const key of ["short", " " + siteKey, siteKey + "\n", "a".repeat(129), null, 12345678]) {
    assert.throws(() => validateInstanceConfig({ ...demo, turnstileSiteKey: key }), /turnstileSiteKey/);
    const { instance } = applyRuntimeEnvOverrides(demo, { AMDL_TURNSTILE_SITE_KEY: key });
    assert.equal(instance.turnstileSiteKey, "");
  }
  const enabled = applyRuntimeEnvOverrides(demo, { AMDL_TURNSTILE_SITE_KEY: siteKey });
  const disabled = applyRuntimeEnvOverrides(enabled.instance, { AMDL_TURNSTILE_SITE_KEY: "" });
  assert.equal(disabled.instance.turnstileSiteKey, "");
  assert.notEqual(disabled.overrideRev, enabled.overrideRev);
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
  await mgr.ensureSession({ reason: "boot" });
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
  assert.deepEqual(payloads, [{ turnstileToken: "test-token", dpopJwk: null }]);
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
