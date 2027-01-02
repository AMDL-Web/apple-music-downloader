import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { brotliCompressSync, brotliDecompressSync } from "node:zlib";
import test from "node:test";
import { loadInstanceConfig } from "./config.mjs";
import { findChrome } from "./og.mjs";
import { renderStaticPages } from "./page.mjs";
import { serveBuild } from "./router.mjs";
import { locales } from "./public/strings.js";
import { channelHeads, channelOptions, checkIntervalMs, compareSemverTag, relay, resolveChannel, selectBuild } from "./public/versions.js";
import {
  forgetDatabase,
  formatDatabaseLabel,
  isValidProfileDatabase,
  listKnownDatabases,
  nextProfileDatabase,
  parseNewerSchemaError,
  profileDatabase,
  readSQLiteUserVersion,
  recordBuildSchema,
  rememberDatabase,
  schemaDatabase,
  selectDatabaseForBuild,
} from "./public/profile.js";

test("a new bundle reopens the last profile even after the old build retires", () => {
  const values = new Map();
  const storage = { getItem: k => values.get(k), setItem: (k, v) => values.set(k, v) };
  const old = "a".repeat(64);
  assert.equal(profileDatabase(storage, old), `amdl-demo-${old}`);
  assert.equal(profileDatabase(storage, "b".repeat(64)), `amdl-demo-${old}`);
  assert.equal(profileDatabase(storage), `amdl-demo-${old}`);
  values.clear();
  assert.equal(profileDatabase(storage), "amdl-demo-shared");
  assert.equal(profileDatabase(storage, old), "amdl-demo-shared");
});

test("older builds get a dedicated per-schema database when shared DB has a newer schema", () => {
  const values = new Map();
  const storage = { getItem: k => values.get(k) ?? null, setItem: (k, v) => values.set(k, v) };
  const olderBuild = "1".repeat(64);
  const newerBuild = "2".repeat(64);

  assert.deepEqual(
    parseNewerSchemaError("backend stopped: open database: database schema version 17 is newer than this build supports (15); run a release at least as new"),
    { dbVersion: 17, supportedVersion: 15 },
  );
  assert.equal(parseNewerSchemaError("sqlite3: disk I/O error"), null);
  assert.equal(schemaDatabase(15), "amdl-demo-v15");
  assert.equal(isValidProfileDatabase("amdl-demo-v15"), true);
  assert.equal(isValidProfileDatabase("amdl-demo-shared"), true);
  assert.equal(isValidProfileDatabase("amdl-demo-v0"), false);
  assert.equal(isValidProfileDatabase("other-db"), false);

  // Valid SQLite header with big-endian PRAGMA user_version = 17 at bytes 60..63.
  const header = new Uint8Array(64);
  const magic = "SQLite format 3\0";
  for (let i = 0; i < magic.length; i++) header[i] = magic.charCodeAt(i);
  new DataView(header.buffer).setUint32(60, 17, false);
  assert.equal(readSQLiteUserVersion(header), 17);
  assert.equal(readSQLiteUserVersion(new Uint8Array(64)), 0);

  // Before recording max schema, build tries shared DB so upgrades migrate in place.
  assert.deepEqual(selectDatabaseForBuild(storage, "", olderBuild, 17), {
    database: "amdl-demo-shared",
    isolated: false,
  });

  // Once build max schema (15) is known and shared DB is newer (17), route to amdl-demo-v15.
  recordBuildSchema(storage, olderBuild, 15);
  assert.deepEqual(selectDatabaseForBuild(storage, "", olderBuild, 17), {
    database: "amdl-demo-v15",
    isolated: true,
  });

  // Newer builds keep using the untouched shared DB.
  assert.deepEqual(selectDatabaseForBuild(storage, "", newerBuild, 17), {
    database: "amdl-demo-shared",
    isolated: false,
  });
  // If shared DB is at or below 15, olderBuild still shares it.
  assert.deepEqual(selectDatabaseForBuild(storage, "", olderBuild, 15), {
    database: "amdl-demo-shared",
    isolated: false,
  });

  // Named blank profiles and database list formatting.
  assert.equal(nextProfileDatabase(["amdl-demo-shared"]), "amdl-demo-p1");
  assert.equal(nextProfileDatabase(["amdl-demo-shared", "amdl-demo-p1", "amdl-demo-p3"]), "amdl-demo-p2");
  rememberDatabase(storage, "amdl-demo-p1");
  rememberDatabase(storage, "amdl-demo-v15");
  assert.deepEqual(
    listKnownDatabases(storage, ["amdl-demo-p2"], "amdl-demo-shared"),
    ["amdl-demo-shared", "amdl-demo-p1", "amdl-demo-v15", "amdl-demo-p2"],
  );
  forgetDatabase(storage, "amdl-demo-p1");
  assert.deepEqual(
    listKnownDatabases(storage, [], "amdl-demo-shared"),
    ["amdl-demo-shared", "amdl-demo-v15"],
  );
  const labels = { default: "Default database", profile: "Database" };
  assert.equal(formatDatabaseLabel("amdl-demo-shared", 17, labels), "Default database · v17");
  assert.equal(formatDatabaseLabel("amdl-demo-v15", 15, labels), "Schema v15");
  assert.equal(formatDatabaseLabel("amdl-demo-p1", 0, labels), "Database #1");
  assert.equal(formatDatabaseLabel("amdl-demo-p1", 17, labels), "Database #1 · v17");
  assert.deepEqual(selectDatabaseForBuild(storage, "", newerBuild, 17, "amdl-demo-p1"), {
    database: "amdl-demo-p1",
    isolated: false,
  });
});

const request = (path, headers = {}) => new Request("https://demo.amdl.dev" + path, { headers });

const releases = "https://github.com/AMDL-Web/apple-music-downloader/releases";
const downloadRequest = (slug, method = "GET") => new Request(`https://amdl.dev/dl/${slug}`, { method });

test("both READMEs link to the correct stable desktop packages without proxying the binaries", async () => {
  const expected = new Map([
    ["win-x64", "amdl-desktop-setup-2.10.3-amd64.exe"],
    ["win-x64-portable", "amdl-desktop-2.10.3-windows-amd64.tar.gz"],
    ["win-arm64", "amdl-desktop-setup-2.10.3-arm64.exe"],
    ["win-arm64-portable", "amdl-desktop-2.10.3-windows-arm64.tar.gz"],
    ["mac-arm64", "amdl-desktop-2.10.3-arm64.dmg"],
    ["mac-intel", "amdl-desktop-2.10.3-amd64.dmg"],
    ["linux-x64", "amdl-desktop-2.10.3-linux-amd64.tar.gz"],
    ["linux-arm64", "amdl-desktop-2.10.3-linux-arm64.tar.gz"],
    ["deb-x64", "amdl-desktop_2.10.3_amd64.deb"],
    ["deb-arm64", "amdl-desktop_2.10.3_arm64.deb"],
  ]);
  for (const file of ["README.md", "README.zh-CN.md"]) {
    const readme = readFileSync(new URL("../../" + file, import.meta.url), "utf8");
    const links = readme.matchAll(/https:\/\/amdl\.dev\/dl\/([^"\s)]+)/g);
    assert.deepEqual(new Set(Array.from(links, m => m[1])), new Set(expected.keys()), file);
  }
  const instance = loadInstanceConfig({ profile: "demo" });
  const fetchFn = async (url, init) => {
    assert.equal(url, releases + "/latest");
    assert.equal(init.method, "HEAD");
    assert.equal(init.redirect, "manual");
    return Response.redirect(releases + "/tag/v2.10.3", 302);
  };
  for (const [slug, filename] of expected) {
    const res = await serveBuild(downloadRequest(slug), null, null, null, { instance, fetchFn });
    assert.equal(res.status, 302);
    assert.equal(res.headers.get("Location"), releases + "/download/v2.10.3/" + filename);
    assert.equal(res.headers.get("Cache-Control"), "no-store");
    assert.equal(res.body, null);
  }
});

test("desktop downloads fall back to the release page when the stable tag is unavailable", async () => {
  const instance = loadInstanceConfig({ profile: "demo" });
  for (const fetchFn of [
    async () => Response.redirect(releases + "/tag/v3.0.0-rc.1", 302),
    async () => Response.redirect("https://example.org/tag/v3.0.0", 302),
    async () => new Response(null, { status: 503 }),
    async () => { throw new Error("offline"); },
  ]) {
    const res = await serveBuild(downloadRequest("win-x64", "HEAD"), null, null, null, { instance, fetchFn });
    assert.equal(res.status, 302);
    assert.equal(res.headers.get("Location"), releases + "/latest");
  }
});

test("unknown shortcuts, the demo host and self-hosted deployments never look up a release", async () => {
  let calls = 0;
  const fetchFn = async () => { calls++; };
  for (const [req, mode] of [
    [downloadRequest("unknown"), "demo"],
    [downloadRequest("win-x64/extra"), "demo"],
    [request("/dl/mac-arm64"), "demo"],
    [downloadRequest("mac-arm64"), "self-hosted"],
  ]) {
    const res = await serveBuild(req, null, null, null, { instance: { mode }, fetchFn });
    assert.equal(res.status, 404);
  }
  assert.equal(calls, 0);
});

test("non-asset routes never access the bucket or the edge cache", async () => {
  for (const path of ["/catalog/v1/storefronts", "/wisp/", "/v1/index.json", "/api/v1/"]) {
    assert.equal((await serveBuild(request(path))).status, 404);
  }
});

test("build assets serve directly from R2 + edge cache without reading v1/index.json, and 404 once deleted and purged", async () => {
  const id = "a".repeat(64);
  const raw = Buffer.from("wasm payload");
  const cache = new Map();
  let exists = true;
  let reads = 0;
  const bucket = {
    async get(key) {
      assert.notEqual(key, "v1/index.json", "build asset requests must not read v1/index.json");
      assert.equal(key, `v1/${id}/app.wasm.br`);
      reads++;
      if (!exists) return null;
      return { body: brotliCompressSync(raw), httpEtag: '"one"' };
    },
  };
  const get = path => serveBuild(request(path), bucket, {
    match: key => cache.get(key)?.clone(),
    put: async (key, res) => cache.set(key, res),
  }, { waitUntil() {} });
  const path = `/build/${id}/app.wasm`;
  const rawBr = await get(path + ".br");
  assert.equal(rawBr.status, 200);
  assert.equal(rawBr.headers.get("Content-Type"), "application/octet-stream");
  assert.equal(rawBr.headers.get("Content-Encoding"), null);
  assert.deepEqual(brotliDecompressSync(await rawBr.arrayBuffer()), raw);
  for (const suffix of ["", "?again"]) {
    const res = await get(path + suffix);
    assert.equal(res.headers.get("Content-Encoding"), "br");
    assert.equal(res.headers.get("Content-Type"), "application/wasm");
    assert.deepEqual(brotliDecompressSync(await res.arrayBuffer()), raw);
  }
  assert.equal(reads, 1);

  // Simulate revoke: delete R2 object + purge edge cache key.
  exists = false;
  cache.delete(`https://demo.amdl.dev/_objects/${id}/app.wasm.br`);
  assert.equal((await get(path)).status, 404);
});

test("Worker renders 4-locale HTML from v1/index.json, caches without Vary, and auto-busts on templateRev change", async () => {
  const latestId = "a".repeat(64);
  const prevId = "b".repeat(64);
  const stableId = "c".repeat(64);
  const builds = [
    { id: latestId, channel: "main", version: "main", commit: "12345678" + "0".repeat(32), date: "2026-12-20T02:00:00Z", bytes: 21770000, files: ["index.html", "amdl-app.111111111111.wasm.br", "amdl-backend.222222222222.wasm.br"] },
    { id: prevId, channel: "main", version: "main", commit: "abcdef12" + "0".repeat(32), date: "2026-12-19T02:00:00Z", bytes: 19000000, files: ["index.html", "amdl-app.333333333333.wasm.br"] },
    { id: stableId, channel: "stable", version: "v2.6.4", commit: "99999999" + "0".repeat(32), date: "2026-12-10T02:00:00Z", bytes: 19010000, files: ["index.html", "amdl-app.444444444444.wasm.br"] },
  ];
  const demoInstance = loadInstanceConfig({ profile: "demo" });
  const cache = new Map();
  let indexReads = 0;
  const bucket = {
    async get(key) {
      assert.equal(key, "v1/index.json", "Worker SSR must read only v1/index.json, never v1/pages/*");
      indexReads++;
      return { httpEtag: '"idx-1"', json: async () => ({ schema: 1, builds }) };
    },
  };
  const get = (path, headers, options = { pageCacheTTL: 31536000, instance: demoInstance, templateRev: "rev1" }) =>
    serveBuild(request(path, headers), bucket, {
      match: key => cache.get(key)?.clone(),
      put: async (key, res) => cache.set(key, res),
    }, { waitUntil() {} }, options);

  // 1) zh-CN renders zh-Hans page from v1/index.json; edge entry has long TTL, X-Template-Rev, and no Vary.
  const first = await get("/", { "Accept-Language": "zh-CN,zh;q=0.9" });
  assert.equal(first.status, 200);
  assert.equal(first.headers.get("Cache-Control"), "public, max-age=0, must-revalidate");
  assert.equal(first.headers.get("Vary"), "Accept-Language");
  assert.equal(first.headers.get("X-Demo-Cache"), "MISS");
  assert.equal(first.headers.get("ETag"), '"idx-1-rev1-zh-Hans"');
  assert.match(first.headers.get("Content-Security-Policy"), /worker-src 'self' blob:/);
  const stored = cache.get("https://demo.amdl.dev/_pages/zh-Hans.html");
  assert.equal(stored.headers.get("Cache-Control"), "public, max-age=31536000");
  assert.equal(stored.headers.get("X-Template-Rev"), "rev1");
  assert.equal(stored.headers.get("Vary"), null);
  const firstHTML = await first.text();
  assert.match(firstHTML, /<html lang="zh-Hans">/);
  assert.match(firstHTML, /<script src="\/preboot\.js"><\/script>/);
  assert.match(firstHTML, /步骤 1 \/ 4 · 概览/);
  assert.match(firstHTML, /id="github-link" class="btn-ghost" href="https:\/\/github\.com\/AMDL-Web\/apple-music-downloader"/);
  assert.match(firstHTML, /前往 GitHub/);
  assert.match(firstHTML, /12345678/);
  assert.match(firstHTML, /v2\.6\.4/);
  assert.match(firstHTML, /21\.77 MB/);
  assert.match(firstHTML, new RegExp(`<input type="radio" name="build" value="${latestId}" data-channel="main" checked>`));
  assert.match(firstHTML, /无跟踪 Cookie/);
  assert.match(firstHTML, /"turnstileSiteKey":"0x4AAAAAAHNl6YKcltmQQrAi"/);
  assert.match(firstHTML, /demo\.amdl\.dev\/wrapper/);
  assert.match(firstHTML, /"wrapperUrl":"https:\/\/demo\.amdl\.dev\/wrapper"/);
  assert.match(firstHTML, /"wrapperRateLimit":5/);
  assert.match(firstHTML, /"defaultTheme":"album-glass"/);
  assert.match(firstHTML, /"defaultAtmos":"ec3"/);
  assert.match(firstHTML, /"channels":\["main","stable","rc"\]/);
  assert.match(firstHTML, /"default_storefront":"jp"/);
  assert.match(firstHTML, /"max_parallel_downloads":3/);
  assert.match(firstHTML, /免登录即刻体验/);
  assert.match(firstHTML, /共享演示解密后端/);
  assert.equal((firstHTML.match(/<section class="slide/g) || []).length, 4);
  assert.match(firstHTML, /id="start" class="btn-primary" hidden disabled>/);
  assert.equal((firstHTML.match(/disabled aria-disabled="true"/g) || []).length, 3);

  // Self-hosted profile renders single-step launch without 4-step walkthrough dots or demo branding.
  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });
  const shPages = renderStaticPages(builds, selfHosted);
  const shHTML = shPages.get("zh-Hans");
  assert.equal((shHTML.match(/<section class="slide/g) || []).length, 1);
  assert.match(shHTML, /<title>AMDL<\/title>/);
  assert.match(shHTML, /"defaultAtmos":""/);
  assert.doesNotMatch(shHTML, /id="github-link"/);
  assert.doesNotMatch(shHTML, /demo\.amdl\.dev/);
  assert.match(shHTML, /v2\.6\.4/);
  assert.doesNotMatch(shHTML, /12345678/);

  // Anti-banding SVG feTurbulence dithering overlay exists in stylesheet.
  const css = readFileSync(new URL("./public/demo.css", import.meta.url), "utf8");
  assert.match(css, /#welcome::before/);
  assert.match(css, /feTurbulence/);

  // 2) Second hit for zh-CN hits edge cache with 0 extra R2 reads.
  const second = await get("/?welcome", { "Accept-Language": "zh-CN", Cookie: "unrelated=1" });
  assert.equal(second.status, 200);
  assert.equal(second.headers.get("X-Demo-Cache"), "HIT");
  assert.equal(indexReads, 1);

  // 3) Changing templateRev (simulating a Workers Builds redeploy) immediately re-renders and refreshes cache.
  const updated = await get("/", { "Accept-Language": "zh-CN" }, {
    pageCacheTTL: 31536000,
    instance: { ...demoInstance, title: "AMDL Demo v2" },
    templateRev: "rev2",
  });
  assert.equal(updated.status, 200);
  assert.equal(updated.headers.get("X-Demo-Cache"), "MISS");
  assert.equal(updated.headers.get("ETag"), '"idx-1-rev2-zh-Hans"');
  assert.match(await updated.text(), /<title>AMDL Demo v2<\/title>/);
  assert.equal(cache.get("https://demo.amdl.dev/_pages/zh-Hans.html").headers.get("X-Template-Rev"), "rev2");
  assert.equal(indexReads, 2);

  // 4) en-US renders English page from v1/index.json.
  const en = await get("/", { "Accept-Language": "en-US" });
  const enHTML = await en.text();
  assert.match(enHTML, /<html lang="en">/);
  assert.match(enHTML, /No tracking cookies/);
  assert.equal(indexReads, 3);

  // 5) /versions.json respects instance channel order (demo: main > stable > rc), marks split bundles, and filters self-hosted.
  const list = await (await get("/versions.json")).json();
  assert.equal(list.length, 3);
  assert.equal(list[0].id, latestId);
  assert.equal(list[0].split, true);
  assert.equal(list[1].id, stableId);
  assert.equal(list[2].id, prevId);
  assert.equal(list[2].split, false);

  const shList = await (await get("/versions.json", {}, { instance: selfHosted })).json();
  assert.deepEqual(shList.map(b => b.id), [stableId]);

  // 6) Without explicit pageCacheTTL (self-hosted without zone purge), homepage edge cache defaults to 60s.
  const shCache = new Map();
  const shRes = await serveBuild(request("/", { "Accept-Language": "en-US" }), bucket, {
    match: key => shCache.get(key)?.clone(),
    put: async (key, res) => shCache.set(key, res),
  }, { waitUntil() {} }, { instance: selfHosted, templateRev: "sh1" });
  assert.equal(shRes.status, 200);
  assert.equal(shCache.get("https://demo.amdl.dev/_pages/en.html").headers.get("Cache-Control"), "public, max-age=60");
});

test("explicit version links do not silently start another build", () => {
  const main1 = { channel: "main", version: "main", id: "main1", commit: "aaaabbbb" };
  const main2 = { channel: "main", version: "main", id: "main2", commit: "aaaabbbc" };
  const pick = q => selectBuild([main1, main2], new URLSearchParams(q), main2.id);
  assert.equal(pick("channel=main"), main1);
  assert.equal(pick("commit=aaaabbbc"), main2);
  for (const q of ["version=v2.6.1", "commit=aaaabbb", "channel=stable&channel=main"]) {
    assert.ok(!pick(q));
  }
});

test("empty relay selects the built-in Wisp, custom overrides require secure WebSockets", () => {
  assert.equal(relay("  "), "");
  assert.equal(relay("wss://example.org/wisp/"), "wss://example.org/wisp/");
  for (const value of ["ws://example.org", "https://example.org", "wss://user@example.org/", "wss://example.org/#hash"]) {
    assert.throws(() => relay(value));
  }
});

test("RC channel is shown in primary choices only when strictly ahead of latest stable", () => {
  assert.ok(compareSemverTag("v2.6.5-rc.1", "v2.6.4") > 0);
  assert.ok(compareSemverTag("v2.6.4", "v2.6.4-rc.3") > 0);
  assert.ok(compareSemverTag("v2.6.4-rc.3", "v2.6.4-rc.2") > 0);

  const mk = (id, channel, version, date) => ({
    id, channel, version, commit: "12345678" + "0".repeat(32), date,
    bytes: 20_000_000, files: ["index.html", "amdl-app.111111111111.wasm.br"],
  });
  const stable = mk("a".repeat(64), "stable", "v2.6.4", "2026-12-10T00:00:00Z");
  const oldRC = mk("b".repeat(64), "rc", "v2.6.4-rc.3", "2026-12-09T00:00:00Z");
  const aheadRC = mk("c".repeat(64), "rc", "v2.6.5-rc.1", "2026-12-15T00:00:00Z");
  const mainBuild = mk("d".repeat(64), "main", "main", "2026-12-20T00:00:00Z");

  // 1) RC behind stable (v2.6.4-rc.3 < v2.6.4): omitted from top-level choices, kept in history.
  assert.deepEqual(channelHeads([stable, oldRC, mainBuild]).map(b => b.channel), ["stable", "main"]);
  const demo = loadInstanceConfig({ profile: "demo" });
  const htmlBehind = renderStaticPages([stable, oldRC, mainBuild], demo).get("zh-Hans");
  const choicesBehind = htmlBehind.match(/<fieldset id="choices">[\s\S]*?<\/fieldset>/)[0];
  const olderBehind = htmlBehind.match(/<div id="older">[\s\S]*?<\/div>/)[0];
  assert.match(choicesBehind, /v2\.6\.4/);
  assert.doesNotMatch(choicesBehind, /v2\.6\.4-rc\.3/);
  assert.match(olderBehind, /v2\.6\.4-rc\.3/);

  // 2) RC ahead of stable (v2.6.5-rc.1 > v2.6.4): promoted to top-level choices.
  assert.deepEqual(channelHeads([stable, oldRC, aheadRC, mainBuild]).map(b => b.version), ["v2.6.4", "v2.6.5-rc.1", "main"]);
  const htmlAhead = renderStaticPages([stable, oldRC, aheadRC, mainBuild], demo).get("zh-Hans");
  const choicesAhead = htmlAhead.match(/<fieldset id="choices">[\s\S]*?<\/fieldset>/)[0];
  assert.match(choicesAhead, /v2\.6\.5-rc\.1/);

  // 3) No stable published yet: RC is promoted to top-level choices.
  assert.deepEqual(channelHeads([oldRC, mainBuild]).map(b => b.channel), ["rc", "main"]);

  // 4) Update channels: RC channel tracks max semver across stable and rc (follows newer stable).
  assert.equal(resolveChannel([stable, oldRC, mainBuild], "stable").id, stable.id);
  assert.equal(resolveChannel([stable, oldRC, mainBuild], "rc").id, stable.id);
  assert.equal(resolveChannel([stable, oldRC, mainBuild], "main").id, mainBuild.id);
  assert.equal(selectBuild([stable, oldRC, mainBuild], new URLSearchParams("channel=rc")).id, stable.id);

  assert.equal(resolveChannel([stable, oldRC, aheadRC, mainBuild], "rc").id, aheadRC.id);
  assert.equal(selectBuild([stable, oldRC, aheadRC, mainBuild], new URLSearchParams("channel=rc")).id, aheadRC.id);

  const newerStable = mk("e".repeat(64), "stable", "v2.6.5", "2026-12-20T12:00:00Z");
  assert.equal(resolveChannel([stable, oldRC, aheadRC, newerStable, mainBuild], "rc").id, newerStable.id);

  assert.deepEqual(
    channelOptions([stable, oldRC, mainBuild], ["stable", "rc", "main"]).map(o => [o.channel, o.build.version]),
    [["stable", "v2.6.4"], ["rc", "v2.6.4"], ["main", "main"]],
  );
  assert.deepEqual(
    channelOptions([stable, oldRC, mainBuild], ["stable"]).map(o => [o.channel, o.build.version]),
    [["stable", "v2.6.4"]],
  );

  // 5) Per-channel background update check intervals.
  assert.equal(checkIntervalMs("main"), 900_000);
  assert.equal(checkIntervalMs("rc"), 1_800_000);
  assert.equal(checkIntervalMs("stable"), 7_200_000);
  assert.equal(checkIntervalMs(""), 0);
  assert.equal(checkIntervalMs("main", { main: 300 }), 300_000);
});

test("upstream pull-through mode works without R2, caches pre-compressed wasm.br, and follows selected channels", async () => {
  const stableId = "a".repeat(64);
  const mainId = "b".repeat(64);
  const rawWasm = Buffer.from("0061736d01000000", "hex");
  const brWasm = brotliCompressSync(rawWasm);
  const upstreamBuilds = [
    { id: stableId, channel: "stable", version: "v2.6.5", commit: "12345678", date: "2026-12-20T12:00:00Z", bytes: brWasm.length, split: true },
    { id: mainId, channel: "main", version: "main", commit: "abcdef12", date: "2026-12-20T18:00:00Z", bytes: brWasm.length, split: true },
  ];
  const calls = [];
  const fetchFn = async url => {
    calls.push(url);
    if (url === "https://demo.amdl.dev/versions.json") {
      return Response.json(upstreamBuilds);
    }
    if (url === `https://demo.amdl.dev/build/${stableId}/amdl-app.111111111111.wasm.br`) {
      return new Response(brWasm, {
        status: 200,
        headers: { "Content-Type": "application/octet-stream", ETag: '"wasm-br-1"' },
      });
    }
    if (url === `https://demo.amdl.dev/build/${mainId}/amdl-app.222222222222.wasm.br`) {
      return new Response(null, { status: 404 });
    }
    if (url === `https://demo.amdl.dev/build/${mainId}/amdl-app.222222222222.wasm`) {
      return new Response(rawWasm, {
        status: 200,
        headers: { "Content-Type": "application/wasm" },
      });
    }
    return new Response(null, { status: 404 });
  };

  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });
  const cache = new Map();
  const req = (path, headers = {}) => new Request("https://my-amdl.workers.dev" + path, { headers });
  const get = (path, headers = {}) => serveBuild(req(path, headers), undefined, {
    match: key => cache.get(key)?.clone(),
    put: async (key, res) => cache.set(key, res),
  }, { waitUntil() {} }, { instance: selfHosted, templateRev: "sh-up-1", fetchFn });

  // 1) Homepage renders only stable channel with zero R2 and never leaks upstreamOrigin.
  const home = await get("/", { "Accept-Language": "en-US" });
  assert.equal(home.status, 200);
  const html = await home.text();
  assert.match(html, /<title>AMDL<\/title>/);
  assert.match(html, /v2\.6\.5/);
  assert.doesNotMatch(html, /abcdef12/);
  assert.doesNotMatch(html, /demo\.amdl\.dev/);

  // 2) /versions.json reuses cached upstream index and filters to stable.
  const versions = await (await get("/versions.json")).json();
  assert.equal(versions.length, 1);
  assert.equal(versions[0].id, stableId);
  assert.equal(versions[0].split, true);
  assert.equal(calls.filter(u => u.endsWith("/versions.json")).length, 1);

  // 3) WASM pull-through fetches raw .wasm.br, caches at edge, and serves Content-Encoding: br.
  const wasm1 = await get(`/build/${stableId}/amdl-app.111111111111.wasm`);
  assert.equal(wasm1.status, 200);
  assert.equal(wasm1.headers.get("Content-Type"), "application/wasm");
  assert.equal(wasm1.headers.get("Content-Encoding"), "br");
  assert.deepEqual(brotliDecompressSync(await wasm1.arrayBuffer()), rawWasm);
  const wasm2 = await get(`/build/${stableId}/amdl-app.111111111111.wasm`);
  assert.equal(wasm2.headers.get("X-Demo-Cache"), "HIT");
  assert.equal(calls.filter(u => u.includes("111111111111")).length, 1);

  // 4) Fallback when an older upstream returns 404 for .wasm.br.
  const fallback = await get(`/build/${mainId}/amdl-app.222222222222.wasm`);
  assert.equal(fallback.status, 200);
  assert.equal(fallback.headers.get("Content-Type"), "application/wasm");
  assert.equal(fallback.headers.get("Content-Encoding"), null);
  assert.deepEqual(Buffer.from(await fallback.arrayBuffer()), rawWasm);
});

test("SSR homepage emits localized Open Graph & Twitter card metadata and ships 1200x630 og.png", async () => {
  const demo = loadInstanceConfig({ profile: "demo" });
  const pages = renderStaticPages([], demo);

  const enHtml = pages.get("en");
  assert.match(enHtml, /<meta property="og:title" content="AMDL Demo — Try AMDL in your browser">/);
  assert.match(enHtml, /<meta property="og:description" content="[^"]*WebAssembly[^"]*">/);
  assert.match(enHtml, /<meta property="og:url" content="https:\/\/demo\.amdl\.dev\/">/);
  assert.match(enHtml, /<meta property="og:image" content="https:\/\/demo\.amdl\.dev\/og\.png">/);
  assert.match(enHtml, /<meta property="og:image:width" content="1200">/);
  assert.match(enHtml, /<meta property="og:image:height" content="630">/);
  assert.match(enHtml, /<meta property="og:locale" content="en_US">/);
  assert.match(enHtml, /<meta name="twitter:card" content="summary_large_image">/);
  assert.match(enHtml, /<meta name="twitter:image" content="https:\/\/demo\.amdl\.dev\/og\.png">/);

  const zhHtml = pages.get("zh-Hans");
  assert.match(zhHtml, /<meta property="og:title" content="AMDL Demo — 在浏览器里体验 AMDL">/);
  assert.match(zhHtml, /<meta property="og:locale" content="zh_CN">/);

  // Self-hosted instances derive absolute og:image from request origin without leaking demo.amdl.dev.
  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });
  const cache = new Map();
  const res = await serveBuild(
    new Request("https://my-amdl.example.com/", { headers: { "Accept-Language": "en-US" } }),
    undefined,
    { match: k => cache.get(k)?.clone(), put: async (k, v) => cache.set(k, v) },
    { waitUntil() {} },
    {
      instance: selfHosted,
      templateRev: "og-sh-1",
      fetchFn: async () => Response.json([]),
    },
  );
  assert.equal(res.status, 200);
  const shHtml = await res.text();
  assert.match(shHtml, /<meta property="og:title" content="AMDL">/);
  assert.match(shHtml, /<meta property="og:url" content="https:\/\/my-amdl\.example\.com\/">/);
  assert.match(shHtml, /<meta property="og:image" content="https:\/\/my-amdl\.example\.com\/og\.png">/);
  assert.doesNotMatch(shHtml, /demo\.amdl\.dev/);

  // Committed static asset public/og.png is a valid 1200x630 PNG.
  const ogBuf = readFileSync(new URL("./public/og.png", import.meta.url));
  assert.equal(ogBuf.toString("ascii", 1, 4), "PNG");
  assert.equal(ogBuf.toString("ascii", 12, 16), "IHDR");
  assert.equal(ogBuf.readUInt32BE(16), 1200);
  assert.equal(ogBuf.readUInt32BE(20), 630);
});

test("amdl.dev/badge/*.svg serves R2 SVGs through edge cache and rejects unknown or non-official requests", async () => {
  const demo = loadInstanceConfig({ profile: "demo" });
  const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="90" height="20"></svg>\n';
  const cache = new Map();
  let reads = 0;
  const bucket = {
    async get(key) {
      reads++;
      if (key === "v1/badges/release.svg") {
        return { body: svg, size: Buffer.byteLength(svg), httpEtag: '"badge-rel-1"' };
      }
      return null;
    },
  };
  const edgeCache = {
    match: key => cache.get(key)?.clone(),
    put: async (key, value) => { cache.set(key, value); },
  };
  const ctx = { waitUntil(p) { return p; } };

  const first = await serveBuild(new Request("https://amdl.dev/badge/release.svg"), bucket, edgeCache, ctx, { instance: demo });
  assert.equal(first.status, 200);
  assert.equal(first.headers.get("Content-Type"), "image/svg+xml; charset=utf-8");
  assert.equal(first.headers.get("Cache-Control"), "public, max-age=300, s-maxage=300");
  assert.equal(first.headers.get("X-Demo-Cache"), "MISS");
  assert.equal(first.headers.get("ETag"), '"badge-rel-1"');
  assert.equal(await first.text(), svg);
  assert.equal(reads, 1);

  const second = await serveBuild(new Request("https://amdl.dev/badge/release.svg", { method: "HEAD" }), bucket, edgeCache, ctx, { instance: demo });
  assert.equal(second.status, 200);
  assert.equal(second.headers.get("X-Demo-Cache"), "HIT");
  assert.equal(second.body, null);
  assert.equal(reads, 1);

  const missing = await serveBuild(new Request("https://amdl.dev/badge/ci.svg"), bucket, edgeCache, ctx, { instance: demo });
  assert.equal(missing.status, 404);

  const noBucket = await serveBuild(new Request("https://amdl.dev/badge/ci.svg"), null, edgeCache, ctx, { instance: demo });
  assert.equal(noBucket.status, 503);

  const readsBeforeReject = reads;
  for (const [url, mode] of [
    ["https://amdl.dev/badge/unknown.svg", "demo"],
    ["https://amdl.dev/badge/release", "demo"],
    ["https://amdl.dev/badge/../index.json", "demo"],
    ["https://demo.amdl.dev/badge/release.svg", "demo"],
    ["https://amdl.dev/badge/release.svg", "self-hosted"],
  ]) {
    const res = await serveBuild(new Request(url), bucket, edgeCache, ctx, { instance: { mode } });
    assert.equal(res.status, 404, `${url} (${mode})`);
  }
  assert.equal(reads, readsBeforeReject);
});

test("landing pages render the official five-mark SVG and drop legacy 4-bar logo markup/colors", () => {
  const demo = loadInstanceConfig({ profile: "demo" });
  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });

  for (const [name, cfg, expectedMini] of [
    ["demo", demo, 3],
    ["self-hosted", selfHosted, 0],
  ]) {
    const html = renderStaticPages([], cfg).get("zh-Hans");
    assert.doesNotMatch(html, /<i><\/i><i><\/i><i><\/i><i><\/i>/, `${name} still contains legacy 4-bar markup`);
    assert.equal((html.match(/<svg class="app-mark"/g) || []).length, 1, `${name} app-mark count`);
    assert.equal((html.match(/<svg class="mini-mark"/g) || []).length, expectedMini, `${name} mini-mark count`);
    for (let i = 1; i <= 5; i++) {
      assert.match(html, new RegExp(`class="mark-b${i}"`), `${name} missing mark-b${i}`);
    }
  }

  const css = readFileSync(new URL("./public/demo.css", import.meta.url), "utf8");
  for (const legacy of ["#0a0a0a", "#ff4f79", "#ffaa33", "#32d583", "#7c8cff", ".app-mark i", ".mini-mark i"]) {
    assert.ok(!css.includes(legacy), `demo.css still contains legacy logo style: ${legacy}`);
  }
});

test("landing page explanatory copy stays single-line across all 4 locales at desktop width", (t) => {
  let chrome = "";
  try {
    chrome = findChrome();
  } catch {
    t.skip("no Chrome/Chromium binary available for layout check");
    return;
  }

  const demo = loadInstanceConfig({ profile: "demo" });
  const plain = { ...demo, turnstileSiteKey: "", wrapperUrl: "" };
  const selfHosted = loadInstanceConfig({ profile: "self-hosted" });
  const css = readFileSync(new URL("./public/demo.css", import.meta.url), "utf8");

  const blocks = [];
  for (const [profile, cfg] of [["demo", demo], ["plain", plain], ["self-hosted", selfHosted]]) {
    const pages = renderStaticPages([], cfg);
    for (const lang of locales) {
      const html = pages.get(lang);
      const inner = html.match(/<main id="welcome"[^>]*>([\s\S]*?)<\/main>/)?.[1];
      assert.ok(inner, `missing <main> for ${profile}/${lang}`);
      blocks.push(`<div class="case demo" data-profile="${profile}" data-lang="${lang}" lang="${lang}">${inner}</div>`);
    }
  }

  const doc = `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<style>
${css}
.case { width: 1280px; padding: 28px 32px; }
.case .stage { display: block; min-height: 0; }
.case .slide { opacity: 1 !important; visibility: visible !important; position: static !important; margin-bottom: 24px; }
</style>
</head>
<body>
${blocks.join("\n")}
<pre id="audit"></pre>
<script>
const wraps = [];
for (const box of document.querySelectorAll(".case")) {
  const profile = box.dataset.profile;
  const lang = box.dataset.lang;
  box.querySelectorAll(".slide").forEach((slide, idx) => {
    for (const el of slide.querySelectorAll(".lead, .fact-body, .fact-title, h1, .flow-badge, .flow-tag")) {
      const range = document.createRange();
      range.selectNodeContents(el);
      const rects = Array.from(range.getClientRects()).filter(r => r.width > 0 && r.height > 0);
      const lines = new Set(rects.map(r => Math.round(r.top))).size;
      if (lines > 1) {
        wraps.push({ profile, lang, slide: idx + 1, cls: el.className || el.tagName, lines, text: el.textContent.trim() });
      }
    }
  });
}
document.getElementById("audit").textContent = JSON.stringify(wraps);
</script>
</body>
</html>`;

  const dir = mkdtempSync(join(tmpdir(), "amdl-web-layout-"));
  try {
    const htmlPath = join(dir, "audit.html");
    writeFileSync(htmlPath, doc, "utf8");
    const run = spawnSync(
      chrome,
      [
        "--headless",
        "--no-sandbox",
        "--disable-gpu",
        "--hide-scrollbars",
        "--force-device-scale-factor=1",
        "--window-size=1280,900",
        `--user-data-dir=${join(dir, "profile")}`,
        "--dump-dom",
        pathToFileURL(htmlPath).href,
      ],
      { encoding: "utf8", timeout: 30_000 },
    );
    assert.equal(run.status, 0, `chromium failed: ${run.stderr}`);
    const match = run.stdout.match(/<pre id="audit">([\s\S]*?)<\/pre>/);
    assert.ok(match, "missing audit output in Chromium DOM dump");
    const wraps = JSON.parse(match[1].replace(/&quot;/g, '"').replace(/&amp;/g, "&").replace(/&lt;/g, "<").replace(/&gt;/g, ">"));
    assert.deepEqual(wraps, [], `unexpected wrapped landing copy:\n${JSON.stringify(wraps, null, 2)}`);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
