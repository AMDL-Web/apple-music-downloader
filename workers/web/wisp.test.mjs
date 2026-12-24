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
