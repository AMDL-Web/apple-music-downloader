import assert from "node:assert/strict";
import test from "node:test";
import { loadInstanceConfig, validateHostRule, validateInstanceConfig, validateOriginRule, validateSeedConfig } from "./config.mjs";

test("built-in self-hosted and demo profiles load with expected defaults", () => {
  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });
  assert.equal(selfHosted.mode, "self-hosted");
  assert.equal(selfHosted.onboarding, "none");
  assert.deepEqual(selfHosted.channels, ["stable"]);
  assert.equal(selfHosted.wisp.enabled, true);
  assert.equal(selfHosted.wisp.url, "same-origin");
  assert.equal(selfHosted.lowPressure, false);
  assert.equal(selfHosted.wrapperUrl, "");
  assert.equal(selfHosted.defaultTheme, "album-glass");
  assert.deepEqual(selfHosted.wisp.allowedHosts, ["*.apple.com", "s.mzstatic.com"]);
  assert.deepEqual(selfHosted.wisp.allowedOrigins, ["same-origin"]);

  const demo = loadInstanceConfig({ profile: "demo" });
  assert.equal(demo.mode, "demo");
  assert.equal(demo.onboarding, "privacy");
  assert.equal(demo.origin, "https://demo.amdl.dev");
  assert.equal(demo.zone, "amdl.dev");
  assert.equal(demo.bucket, "amdl-demo-builds");
  assert.deepEqual(demo.channels, ["stable", "rc", "main"]);
  assert.equal(demo.wisp.url, "same-origin");
  assert.equal(demo.lowPressure, false);
  assert.equal(demo.wrapperUrl, "https://wrapper-demo.amdl.dev");
  assert.equal(demo.defaultTheme, "album-glass");
  assert.equal(demo.seedConfig?.config?.download?.max_parallel_downloads, 3);
});

test("Wisp host and origin rules accept valid patterns and reject dangerous wildcards", () => {
  assert.equal(validateHostRule("*.Apple.COM"), "*.apple.com");
  assert.equal(validateHostRule("wm.example.com"), "wm.example.com");
  for (const bad of ["", "*", "*.", "*.com", "*apple.com", "a/b", "host:443", ".apple.com"]) {
    assert.throws(() => validateHostRule(bad), `expected ${bad} to fail`);
  }

  assert.equal(validateOriginRule("same-origin"), "same-origin");
  assert.equal(validateOriginRule("*"), "*");
  assert.equal(validateOriginRule("https://amdl.example.com"), "https://amdl.example.com");
  for (const bad of ["", "wss://example.com", "https://example.com/path", "not-a-url"]) {
    assert.throws(() => validateOriginRule(bad), `expected ${bad} to fail`);
  }
});

test("seedConfig accepts portable preferences and rejects secrets or host-bound keys", () => {
  const ok = validateSeedConfig({
    schema: 1,
    config: {
      catalog: { default_storefront: "jp", motion_artwork_enabled: true },
      download: { quality_priority: ["alac", "aac"], cover_format: "jpg" },
    },
  });
  assert.deepEqual(ok.config.catalog, { default_storefront: "jp", motion_artwork_enabled: true });

  for (const bad of [
    { schema: 2, config: {} },
    { schema: 1, config: { wrapper: { token: "secret" } } },
    { schema: 1, config: { server: { listen: ":8080" } } },
    { schema: 1, config: { database: { path: "/tmp/db" } } },
    { schema: 1, config: { catalog: { proxy: "socks5://127.0.0.1:1080" } } },
    { schema: 1, config: { download: { downloads_dir: "/music" } } },
    { schema: 1, config: { download: { temp_dir: "/tmp" } } },
    { schema: 1, config: { download: { media_cdn_ip: "1.2.3.4" } } },
    { schema: 1, config: { download: { artist_separator: ", " } } },
    { schema: 1, config: { logging: { level: "debug" } } },
  ]) {
    assert.throws(() => validateSeedConfig(bad));
  }

  const custom = validateInstanceConfig({
    schema: 1,
    mode: "self-hosted",
    title: "My AMDL",
    bucket: "my-bucket",
    onboarding: "none",
    channels: ["stable"],
    wisp: { enabled: true, url: "same-origin", allowedHosts: ["*.apple.com", "s.mzstatic.com", "wm.example.com"], allowedOrigins: ["same-origin"] },
    seedConfig: ok,
  });
  assert.deepEqual(custom.wisp.allowedHosts, ["*.apple.com", "s.mzstatic.com", "wm.example.com"]);
  assert.equal(custom.seedConfig.config.catalog.default_storefront, "jp");
});

test("origin and zone must be paired; disabled Wisp normalizes to explicit disabled sentinel", () => {
  const base = {
    schema: 1,
    mode: "self-hosted",
    title: "My AMDL",
    bucket: "my-bucket",
    onboarding: "none",
    channels: ["stable"],
  };
  assert.throws(() => validateInstanceConfig({ ...base, origin: "https://amdl.example.com" }), /both origin and zone/);
  assert.throws(() => validateInstanceConfig({ ...base, zone: "example.com" }), /both origin and zone/);

  const paired = validateInstanceConfig({ ...base, origin: "https://amdl.example.com/", zone: "example.com" });
  assert.equal(paired.origin, "https://amdl.example.com");
  assert.equal(paired.zone, "example.com");

  const wispOff = validateInstanceConfig({ ...base, wisp: { enabled: false } });
  assert.equal(wispOff.wisp.enabled, false);
  assert.equal(wispOff.wisp.url, "disabled");

  const wispOffEmpty = validateInstanceConfig({ ...base, wisp: { enabled: false, url: "" } });
  assert.equal(wispOffEmpty.wisp.url, "disabled");

  const wispExternal = validateInstanceConfig({ ...base, wisp: { enabled: false, url: "wss://relay.example.com/wisp/" } });
  assert.equal(wispExternal.wisp.enabled, false);
  assert.equal(wispExternal.wisp.url, "wss://relay.example.com/wisp/");

  assert.throws(() => validateInstanceConfig({ ...base, wisp: { enabled: false, url: "same-origin" } }), /cannot be "same-origin"/);

  const withWrapper = validateInstanceConfig({ ...base, lowPressure: true, wrapperUrl: "https://wrapper-demo.amdl.dev/" });
  assert.equal(withWrapper.lowPressure, true);
  assert.equal(withWrapper.wrapperUrl, "https://wrapper-demo.amdl.dev");
  for (const bad of [
    "https://secret@wrapper.example.com",
    "https://user:pass@wrapper.example.com",
    "wss://wrapper.example.com",
    "https://wrapper.example.com/?token=abc",
    "https://wrapper.example.com/#frag",
  ]) {
    assert.throws(() => validateInstanceConfig({ ...base, wrapperUrl: bad }), /credential-free http\(s\) URL/);
  }
  assert.equal(validateInstanceConfig({ ...base, defaultTheme: "oled" }).defaultTheme, "oled");
  assert.throws(() => validateInstanceConfig({ ...base, defaultTheme: "nonexistent" }), /Unknown defaultTheme/);

  const withIntervals = validateInstanceConfig({ ...base, updateCheckIntervals: { main: 300, stable: 3600 } });
  assert.deepEqual(withIntervals.updateCheckIntervals, { stable: 3600, rc: 1800, main: 300 });
  assert.throws(() => validateInstanceConfig({ ...base, updateCheckIntervals: { main: 30 } }), />= 60 seconds/);
  assert.throws(() => validateInstanceConfig({ ...base, updateCheckIntervals: { beta: 300 } }), /Unknown updateCheckIntervals channel/);
});
