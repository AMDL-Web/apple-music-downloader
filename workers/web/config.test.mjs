import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { loadInstanceConfig, validateHostRule, validateInstanceConfig, validateOriginRule, validateSeedConfig } from "./config.mjs";
import { selectDeployTool } from "./deploy.mjs";
import { applyRuntimeEnvOverrides } from "./runtime-config.mjs";

test("built-in self-hosted and demo profiles load with expected defaults", () => {
  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });
  assert.equal(selfHosted.mode, "self-hosted");
  assert.equal(selfHosted.title, "AMDL");
  assert.equal(selfHosted.bucket, "");
  assert.equal(selfHosted.upstreamOrigin, "https://demo.amdl.dev");
  assert.equal(selfHosted.repoUrl, "");
  assert.equal(selfHosted.onboarding, "none");
  assert.deepEqual(selfHosted.channels, ["stable"]);
  assert.equal(selfHosted.wisp.enabled, true);
  assert.equal(selfHosted.wisp.url, "same-origin");
  assert.equal(selfHosted.wrapperUrl, "");
  assert.equal(selfHosted.wrapperRateLimit, null);
  assert.equal(selfHosted.defaultTheme, "album-glass");
  assert.equal(selfHosted.defaultAtmos, "");
  assert.deepEqual(selfHosted.wisp.allowedHosts, ["*.apple.com", "s.mzstatic.com", "amp.shazam.com"]);
  assert.deepEqual(selfHosted.wisp.allowedOrigins, ["same-origin"]);

  const demo = loadInstanceConfig({ profile: "demo" });
  assert.equal(demo.mode, "demo");
  assert.equal(demo.onboarding, "privacy");
  assert.equal(demo.origin, "https://demo.amdl.dev");
  assert.equal(demo.zone, "amdl.dev");
  assert.equal(demo.bucket, "amdl-demo-builds");
  assert.equal(demo.upstreamOrigin, "");
  assert.deepEqual(demo.channels, ["main", "stable", "rc"]);
  assert.equal(demo.wisp.url, "same-origin");
  assert.deepEqual(demo.wisp.allowedHosts, ["*.apple.com", "s.mzstatic.com", "amp.shazam.com"]);
  assert.equal(demo.wrapperUrl, "https://demo.amdl.dev/wrapper");
  assert.equal(demo.wrapperRateLimit, 5);
  assert.equal(demo.defaultTheme, "album-glass");
  assert.equal(demo.defaultAtmos, "ec3");
  assert.equal(demo.seedConfig?.config?.catalog?.default_storefront, "jp");
  assert.equal(demo.seedConfig?.config?.download?.max_parallel_downloads, 3);
});

test("Wisp host and origin rules accept valid patterns and reject dangerous wildcards", () => {
  assert.equal(validateHostRule("*.Apple.COM"), "*.apple.com");
  assert.equal(validateHostRule("wm.example.com"), "wm.example.com");
  for (const bad of [
    "",
    "*",
    "*.",
    "*.com",
    "*apple.com",
    "a/b",
    "host:443",
    ".apple.com",
    "localhost",
    "bad_host.example.com",
    "*.bad_host.example.com",
    "127.0.0.1?.apple.com",
    "a..apple.com",
    "-bad.apple.com",
    "bad-.apple.com",
  ]) {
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

  const withWrapper = validateInstanceConfig({ ...base, wrapperRateLimit: 5, wrapperUrl: "https://wrapper-demo.amdl.dev/" });
  assert.equal(withWrapper.wrapperRateLimit, 5);
  assert.equal(withWrapper.wrapperUrl, "https://wrapper-demo.amdl.dev");
  assert.equal(validateInstanceConfig({ ...base, wrapperRateLimit: 0 }).wrapperRateLimit, 0);
  for (const bad of [-1, 1001, 2.5, "5", true]) {
    assert.throws(() => validateInstanceConfig({ ...base, wrapperRateLimit: bad }), /wrapperRateLimit/);
  }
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
  assert.equal(validateInstanceConfig({ ...base, defaultAtmos: "EC3" }).defaultAtmos, "ec3");
  assert.equal(validateInstanceConfig({ ...base, defaultAtmos: "" }).defaultAtmos, "");
  assert.throws(() => validateInstanceConfig({ ...base, defaultAtmos: "dolby" }), /Unknown defaultAtmos/);

  const withIntervals = validateInstanceConfig({ ...base, updateCheckIntervals: { main: 300, stable: 3600 } });
  assert.deepEqual(withIntervals.updateCheckIntervals, { stable: 3600, rc: 1800, main: 300 });
  assert.throws(() => validateInstanceConfig({ ...base, updateCheckIntervals: { main: 30 } }), />= 60 seconds/);
  assert.throws(() => validateInstanceConfig({ ...base, updateCheckIntervals: { beta: 300 } }), /Unknown updateCheckIntervals channel/);

  assert.throws(() => validateInstanceConfig({ ...base, bucket: "", upstreamOrigin: "" }), /requires bucket or upstreamOrigin/);
  assert.throws(() => validateInstanceConfig({ ...base, bucket: "", upstreamOrigin: "https://demo.amdl.dev/path" }), /origin without path/);
  const upstreamOnly = validateInstanceConfig({ ...base, bucket: "", upstreamOrigin: "https://demo.amdl.dev/" });
  assert.equal(upstreamOnly.bucket, "");
  assert.equal(upstreamOnly.upstreamOrigin, "https://demo.amdl.dev");
});

test("runtime env overrides adjust channels, branding, theme, upstream, and Wisp safely", () => {
  const base = loadInstanceConfig({ profile: "self-hosted" });
  const unchanged = applyRuntimeEnvOverrides(base, {});
  assert.equal(unchanged.overrideRev, "");
  assert.deepEqual(unchanged.instance.channels, ["stable"]);

  const overridden = applyRuntimeEnvOverrides(base, {
    AMDL_TITLE: "My Music",
    AMDL_CHANNELS: "stable, rc, invalid, rc",
    AMDL_DEFAULT_THEME: "oled",
    AMDL_DEFAULT_ATMOS: "ec3",
    AMDL_UPSTREAM_ORIGIN: "https://mirror.example.com/",
    AMDL_WRAPPER_URL: "https://wrapper.example.com/",
    AMDL_WRAPPER_RATE_LIMIT: "12",
    WISP_ENABLED: "false",
    WISP_ALLOWED_HOSTS: "*.apple.com, wrapper.example.com",
  });
  assert.match(overridden.overrideRev, /^[a-f0-9]{8}$/);
  assert.equal(overridden.instance.title, "My Music");
  assert.deepEqual(overridden.instance.channels, ["stable", "rc"]);
  assert.equal(overridden.instance.defaultTheme, "oled");
  assert.equal(overridden.instance.defaultAtmos, "ec3");
  assert.equal(overridden.instance.upstreamOrigin, "https://mirror.example.com");
  assert.equal(overridden.instance.wrapperUrl, "https://wrapper.example.com");
  assert.equal(overridden.instance.wrapperRateLimit, 12);
  assert.equal(overridden.instance.wisp.enabled, false);
  assert.equal(overridden.instance.wisp.url, "disabled");
  assert.deepEqual(overridden.instance.wisp.allowedHosts, ["*.apple.com", "wrapper.example.com"]);

  // Invalid cosmetic dashboard overrides are ignored rather than crashing requests.
  const bad = applyRuntimeEnvOverrides(base, {
    AMDL_DEFAULT_THEME: "nonexistent",
    AMDL_DEFAULT_ATMOS: "bogus",
    AMDL_UPSTREAM_ORIGIN: "ftp://bad.example.com",
    AMDL_WRAPPER_URL: "https://user:pass@wrapper.example.com",
    AMDL_WRAPPER_RATE_LIMIT: "9999",
    WISP_URL: "https://not-ws.example.com",
  });
  assert.equal(bad.overrideRev, "");
  assert.equal(bad.instance.defaultTheme, "album-glass");
  assert.equal(bad.instance.defaultAtmos, "");
  assert.equal(bad.instance.upstreamOrigin, "https://demo.amdl.dev");
  assert.equal(bad.instance.wrapperUrl, "");
  assert.equal(bad.instance.wisp.url, "same-origin");
  assert.deepEqual(bad.instance.wisp.allowedHosts, ["*.apple.com", "s.mzstatic.com", "amp.shazam.com"]);

  // Invalid WISP_ALLOWED_HOSTS (build config, runtime env, or base instance)
  // must fail explicitly via the shared strict host-list parser instead of
  // silently falling back while the page displays a divergent custom list.
  for (const badHosts of [
    "bad_host.example.com",
    "*.apple.com, bad_host.example.com",
    "127.0.0.1?.apple.com, a..apple.com",
    "*.",
  ]) {
    assert.throws(
      () => applyRuntimeEnvOverrides(base, { WISP_ALLOWED_HOSTS: badHosts }),
      /Invalid Wisp host rule/,
      `expected runtime override to fail on ${badHosts}`,
    );
  }
  assert.throws(
    () =>
      applyRuntimeEnvOverrides(
        { ...base, wisp: { ...base.wisp, allowedHosts: ["*.apple.com", "bad_host.example.com"] } },
        {},
      ),
    /Invalid Wisp host rule/,
  );
  assert.throws(
    () =>
      validateInstanceConfig({
        schema: 1,
        mode: "self-hosted",
        title: "My AMDL",
        bucket: "my-bucket",
        onboarding: "none",
        channels: ["stable"],
        wisp: { enabled: true, url: "same-origin", allowedHosts: ["*.apple.com", "bad_host.example.com"] },
      }),
    /Invalid Wisp host rule/,
  );
});

test("wrangler.jsonc and package.json stay valid for Deploy to Cloudflare and coexist with cf deploy", () => {
  const wrangler = JSON.parse(readFileSync(new URL("./wrangler.jsonc", import.meta.url), "utf8"));
  const pkg = JSON.parse(readFileSync(new URL("./package.json", import.meta.url), "utf8"));
  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });

  assert.equal(wrangler.name, "amdl-web");
  assert.equal(wrangler.main, "worker.mjs");
  assert.equal(wrangler.assets?.directory, "./public");
  assert.equal(wrangler.vars.AMDL_TITLE, selfHosted.title);
  assert.equal(wrangler.vars.AMDL_CHANNELS, selfHosted.channels.join(","));
  assert.equal(wrangler.vars.AMDL_DEFAULT_THEME, selfHosted.defaultTheme);
  assert.equal(wrangler.vars.AMDL_UPSTREAM_ORIGIN, selfHosted.upstreamOrigin);
  assert.equal(wrangler.vars.WISP_ENABLED, String(selfHosted.wisp.enabled));
  assert.equal(wrangler.vars.WISP_ALLOWED_HOSTS, selfHosted.wisp.allowedHosts.join(","));
  assert.equal(wrangler.vars.WISP_ALLOWED_ORIGINS, selfHosted.wisp.allowedOrigins.join(","));
  assert.equal(wrangler.vars.PAGE_CACHE_TTL, "60");

  // Every documented binding must match a wrangler.jsonc var and keep a non-empty description
  // (empty metadata fields break Cloudflare's Deploy-to-Workers parser).
  const bindingDocs = pkg.cloudflare?.bindings || {};
  assert.deepEqual(Object.keys(bindingDocs).sort(), Object.keys(wrangler.vars).sort());
  for (const [key, meta] of Object.entries(bindingDocs)) {
    assert.equal(typeof meta.description, "string", `${key} description must be a string`);
    assert.ok(meta.description.trim().length > 0, `${key} description must be non-empty`);
  }
  assert.equal(pkg.scripts?.build, undefined);
  assert.equal(pkg.scripts?.deploy, "node deploy.mjs");

  // Pure Wrangler deploys omit INSTANCE_CONFIG and must still default to self-hosted (never demo).
  const fromWrangler = applyRuntimeEnvOverrides(undefined, wrangler.vars);
  assert.equal(fromWrangler.instance.mode, "self-hosted");
  assert.equal(fromWrangler.instance.onboarding, "none");
  assert.equal(fromWrangler.instance.repoUrl, "");
  assert.equal(fromWrangler.instance.title, "AMDL");
  assert.deepEqual(fromWrangler.instance.channels, ["stable"]);
  assert.equal(fromWrangler.instance.defaultTheme, "album-glass");
  assert.equal(fromWrangler.instance.upstreamOrigin, "https://demo.amdl.dev");
  assert.equal(fromWrangler.instance.wisp.enabled, true);
  assert.equal(fromWrangler.instance.wisp.url, "same-origin");

  // Deploy wrapper routes one-click deploys to Wrangler and profile/config deploys to cf.
  assert.equal(selectDeployTool({}), "wrangler");
  assert.equal(selectDeployTool({ AMDL_WEB_PROFILE: "demo" }), "cf");
  assert.equal(selectDeployTool({ AMDL_WEB_CONFIG: "./my-instance.json" }), "cf");
});
