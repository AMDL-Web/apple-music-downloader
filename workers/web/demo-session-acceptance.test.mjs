import assert from "node:assert/strict";
import test from "node:test";
import { loadInstanceConfig, validateInstanceConfig } from "./config.mjs";
import { renderStaticPages } from "./page.mjs";
import { serveBuild } from "./router.mjs";
import { applyRuntimeEnvOverrides } from "./runtime-config.mjs";

test("turnstileSiteKey configures cleanly on demo/custom profiles, stays empty on self-hosted, and updates CSP dynamically", async () => {
  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });
  assert.equal(selfHosted.turnstileSiteKey, "");

  const withKey = validateInstanceConfig({
    schema: 1,
    mode: "demo",
    title: "AMDL Demo",
    bucket: "amdl-demo-builds",
    onboarding: "privacy",
    channels: ["main", "stable"],
    wrapperUrl: "https://demo.amdl.dev/wrapper",
    turnstileSiteKey: "0x4AAAAAAA_demo_test_sitekey",
  });
  assert.equal(withKey.turnstileSiteKey, "0x4AAAAAAA_demo_test_sitekey");

  assert.throws(
    () => validateInstanceConfig({ ...withKey, turnstileSiteKey: "bad key with spaces<script>" }),
    /turnstileSiteKey/i,
  );

  const overridden = applyRuntimeEnvOverrides(selfHosted, {
    AMDL_TURNSTILE_SITE_KEY: "0x4AAAAAAA_env_override_key",
  });
  assert.equal(overridden.instance.turnstileSiteKey, "0x4AAAAAAA_env_override_key");
  assert.match(overridden.overrideRev, /^[a-f0-9]{8}$/);

  const bucket = {
    async get() {
      return { httpEtag: '"idx-ts"', json: async () => ({ schema: 1, builds: [] }) };
    },
  };
  const cache = new Map();
  const makeReq = (instance, rev) =>
    serveBuild(
      new Request("https://demo.amdl.dev/", { headers: { "Accept-Language": "en-US" } }),
      bucket,
      {
        match: k => cache.get(k)?.clone(),
        put: async (k, v) => cache.set(k, v),
      },
      { waitUntil() {} },
      { instance, templateRev: rev },
    );

  // Without Turnstile: CSP must NOT grant challenges.cloudflare.com and privacy copy keeps "Zero cookies".
  const noTsRes = await makeReq({ ...withKey, turnstileSiteKey: "" }, "no-ts-1");
  const noTsCsp = noTsRes.headers.get("Content-Security-Policy") || "";
  assert.doesNotMatch(noTsCsp, /challenges\.cloudflare\.com/);
  const noTsHtml = await noTsRes.text();
  assert.match(noTsHtml, /"turnstileSiteKey":""/);
  assert.match(noTsHtml, /Zero cookies/);

  // With Turnstile: CSP adds challenges.cloudflare.com to BOTH script-src and frame-src, state includes sitekey,
  // and 4-locale privacy copy accurately notes the anti-abuse session cookie rather than claiming zero cookies.
  cache.clear();
  const tsRes = await makeReq(withKey, "ts-1");
  const tsCsp = tsRes.headers.get("Content-Security-Policy") || "";
  assert.match(tsCsp, /script-src[^;]*https:\/\/challenges\.cloudflare\.com/);
  assert.match(tsCsp, /frame-src[^;]*https:\/\/challenges\.cloudflare\.com/);
  const tsHtml = await tsRes.text();
  assert.match(tsHtml, /"turnstileSiteKey":"0x4AAAAAAA_demo_test_sitekey"/);
  assert.doesNotMatch(tsHtml, /Zero cookies/);

  const pages = renderStaticPages([], withKey);
  assert.doesNotMatch(pages.get("zh-Hans"), /零 Cookie/);
  assert.doesNotMatch(pages.get("zh-Hant"), /零 Cookie/);
  assert.doesNotMatch(pages.get("ja"), /Cookie なし/);
});

test("demo-session manager mints Turnstile + non-extractable EC P-256 session, deduplicates parallel 401s, and handles interactive fallback cleanly", async () => {
  const mod = await import("./public/demo-session.js");
  assert.equal(typeof mod.createDemoSessionManager, "function");

  let nowMs = 1_767_330_000_000;
  let mintCalls = 0;
  let lastMintPayload = null;
  let turnstileExecs = 0;
  let renderedOpts = null;
  const interactiveStates = [];
  let releaseTurnstile = null;

  const fakeTurnstile = {
    render(_container, opts) {
      renderedOpts = opts;
      return "widget-1";
    },
    execute(_id) {
      turnstileExecs++;
      const currentExec = turnstileExecs;
      queueMicrotask(() => {
        if (currentExec === 1) {
          releaseTurnstile = () => renderedOpts.callback("ts-token-1");
        } else {
          renderedOpts["before-interactive-callback"]?.();
          renderedOpts.callback(`ts-token-${currentExec}`);
          renderedOpts["after-interactive-callback"]?.();
        }
      });
    },
    reset() {},
    remove() {},
  };

  const fetchCalls = [];
  const fetchFn = async (url, init) => {
    fetchCalls.push({ url, init });
    mintCalls++;
    lastMintPayload = JSON.parse(String(init?.body || "{}"));
    return new Response(
      JSON.stringify({
        ok: true,
        expiresAt: nowMs + 3_600_000,
        maxExpiresAt: nowMs + 21_600_000,
        refreshAfterMs: 2_400_000,
        dpopBound: Boolean(lastMintPayload?.dpopJwk),
        dpopRequired: false,
      }),
      { status: 200, headers: { "content-type": "application/json" } },
    );
  };

  const mgr = mod.createDemoSessionManager({
    siteKey: "0x4AAAAAAA_demo_test_sitekey",
    wrapperUrl: "https://demo.amdl.dev/wrapper",
    origin: "https://demo.amdl.dev",
    fetchFn,
    loadTurnstile: async () => fakeTurnstile,
    container: {},
    now: () => nowMs,
    onInteractiveChange: (visible) => interactiveStates.push(visible),
  });

  // 1) Concurrent initial refresh calls coalesce into ONE Turnstile execution and ONE POST /wrapper/_session.
  const reqStartedAt = nowMs;
  const p1 = mgr.ensureSession({ reason: "boot" });
  const p2 = mgr.refreshSession({ startedAt: reqStartedAt, reason: "401" });
  const p3 = mgr.refreshSession({ startedAt: reqStartedAt, reason: "401" });
  // Wait for Turnstile execute microtask then release.
  await new Promise((r) => setTimeout(r, 10));
  assert.equal(turnstileExecs, 1);
  assert.equal(renderedOpts.sitekey, "0x4AAAAAAA_demo_test_sitekey");
  assert.equal(renderedOpts.appearance, "interaction-only");
  assert.equal(renderedOpts.execution, "execute");
  assert.equal(renderedOpts.action, "demo-wrapper");
  releaseTurnstile();

  const [r1, r2, r3] = await Promise.all([p1, p2, p3]);
  assert.equal(r1.ok, true);
  assert.equal(r2.ok, true);
  assert.equal(r3.ok, true);
  assert.equal(mintCalls, 1);
  assert.equal(fetchCalls[0].url, "https://demo.amdl.dev/wrapper/_session");
  assert.equal(fetchCalls[0].init.method, "POST");
  assert.equal(fetchCalls[0].init.credentials, "same-origin");
  assert.equal(lastMintPayload.turnstileToken, "ts-token-1");
  assert.equal(lastMintPayload.dpopJwk?.kty, "EC");
  assert.equal(lastMintPayload.dpopJwk?.crv, "P-256");
  assert.equal(lastMintPayload.dpopJwk?.d, undefined);

  // Non-extractable private key exposed for worker transfer.
  const privKey = await mgr.getDpopPrivateKey();
  assert.ok(privKey);
  assert.equal(privKey.extractable, false);

  // 2) Late 401 whose request started BEFORE the completed mint reuses the fresh session without another Turnstile run.
  nowMs += 500;
  const late = await mgr.refreshSession({ startedAt: reqStartedAt, reason: "401-late" });
  assert.equal(late.ok, true);
  assert.equal(mintCalls, 1);
  assert.equal(turnstileExecs, 1);

  // 3) New 401 started AFTER the mint triggers a fresh Turnstile run and toggles interactive overlay callbacks cleanly.
  nowMs += 1000;
  const r4 = await mgr.refreshSession({ startedAt: nowMs, reason: "401-ip-change" });
  assert.equal(r4.ok, true);
  assert.equal(mintCalls, 2);
  assert.equal(turnstileExecs, 2);
  assert.deepEqual(interactiveStates, [true, false]);

  // 4) Turnstile unavailable/blocked degrades cleanly without throwing or hanging.
  const failingMgr = mod.createDemoSessionManager({
    siteKey: "0x4AAAAAAA_demo_test_sitekey",
    wrapperUrl: "https://demo.amdl.dev/wrapper",
    origin: "https://demo.amdl.dev",
    fetchFn,
    loadTurnstile: async () => {
      throw new Error("blocked by extension");
    },
    container: {},
    now: () => nowMs,
  });
  const failRes = await failingMgr.ensureSession({ reason: "boot" });
  assert.equal(failRes.ok, false);
});
