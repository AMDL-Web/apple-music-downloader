import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import test from "node:test";
import { brotliCompressSync } from "node:zlib";
import { loadInstanceConfig } from "./config.mjs";
import { publishBadges, publishRelease, run } from "./publish.mjs";

const key = "v1/index.json";
const day = 86400000;
const start = Date.parse("2026-01-01T00:00:00Z");
const at = days => new Date(start + days * day);
const sha = data => createHash("sha256").update(data).digest("hex");

function fixture(t, { version = "main", revision = 1, patch = "", wasm = Buffer.from("0061736d01000000", "hex") } = {}) {
  const dir = mkdtempSync(join(tmpdir(), "demo-test-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const write = (name, bytes) => writeFileSync(join(dir, name), bytes);
  const raw = `amdl-app.${sha(wasm).slice(0, 12)}.wasm`;
  const m = {
    schema_version: 1, version, commit: sha(String(revision)).slice(0, 40), build_date: at(revision).toISOString(),
    wasm_file: raw, wasm_brotli_file: `${raw}.br`, wasm_sha256: sha(wasm), wasm_raw_bytes: wasm.length,
  };
  write(raw, wasm);
  write(m.wasm_brotli_file, brotliCompressSync(wasm));
  const names = [raw];
  for (const field of ["loader", "boot_js", "boot_css", "browser_fs", "artwork_worker", "worklet_js", "icon"]) {
    const ext = field === "icon" ? "png" : field === "boot_css" ? "css" : "js";
    const name = `${field}.${sha(field).slice(0, 12)}.${ext}`;
    write(name, field);
    m[`${field}_file`] = name;
    names.push(name);
  }
  write("index.html", `${names.join(" ")} ${version} ${revision} ${patch}`);
  write("manifest.json", JSON.stringify(m));
  return { dir, m, write };
}

// Exercise actual cf argument handling, file staging, index serialization, and cache purge without network access.
function archive() {
  const objects = new Map();
  const calls = [];
  const purges = [];
  function spawn(bin, args) {
    assert.equal(bin, "cf");
    if (args[0] === "cache" && args[1] === "purge") {
      const bodyIdx = args.indexOf("--body");
      assert.ok(bodyIdx > 0 && args[bodyIdx + 1]);
      const payload = JSON.parse(args[bodyIdx + 1]);
      assert.ok(Array.isArray(payload.files) && payload.files.length > 0 && payload.files.length <= 30);
      calls.push(["purge", payload.files]);
      purges.push(...payload.files);
      return { status: 0, stdout: '{"id":"zone"}' };
    }
    const [, , action, path, , , flag, file] = args;
    assert.deepEqual(args.slice(0, 2), ["r2", "objects"]);
    assert.deepEqual(args.slice(4, 6), ["--bucket-name", "amdl-demo-builds"]);
    calls.push([action, path]);
    if (action === "get") {
      if (!objects.has(path)) return { status: 1, stderr: "[10007] The specified key does not exist.\n404 Not Found" };
      return { status: 0, stdout: objects.get(path).toString() };
    }
    if (action === "put") {
      assert.equal(flag, "--file");
      objects.set(path, readFileSync(file));
    } else {
      assert.equal(action, "delete");
      assert.equal(flag, "--force");
      if (!objects.delete(path)) {
        return {
          status: 1,
          stderr: JSON.stringify({
            error: {
              kind: "api",
              message: "The specified key does not exist.",
              status: 200,
              errors: [{ code: 10007, message: "The specified key does not exist." }],
              messages: [],
            },
          }),
        };
      }
    }
    return { status: 0 };
  }
  const builds = () => JSON.parse(objects.get(key)).builds;
  const cli = (args, when = at(20)) => run(args, spawn, when);
  return { objects, calls, purges, builds, cli, spawn };
}

test("check is offline; publication uploads validated assets and index (no R2 HTML pages), and purges page cache", t => {
  const { dir, m, write } = fixture(t);
  write("extra.js", "unrelated");
  write(`${m.wasm_file}.gz`, "not for demo");
  const { cli, objects, calls, purges } = archive();
  const build = cli(["check", "main", dir]);
  assert.equal(calls.length, 0);
  assert.match(build.id, /^[0-9a-f]{16,64}$/);
  assert.deepEqual(cli(["publish", "main", dir]), build);
  const putKeys = calls.filter(([a]) => a === "put").map(([, k]) => k);
  assert.equal(putKeys.indexOf(key), build.files.length);
  assert.equal(putKeys.length, build.files.length + 1);
  assert.ok(!putKeys.some(k => k.startsWith("v1/pages/")));
  assert.equal(calls.at(-1)[0], "purge");
  const purgeSet = new Set(purges);
  assert.ok(purgeSet.has("https://demo.amdl.dev/_pages/zh-Hans.html"));
  assert.ok(purgeSet.has("https://demo.amdl.dev/"));
  assert.deepEqual(JSON.parse(objects.get(key)), { schema: 1, builds: [build] });
  const expected = Object.values(m).filter(s => /\.(js|css|png|br)$/.test(s));
  assert.deepEqual(build.files, ["index.html", ...expected].sort());
  assert.equal(objects.size, build.files.length + 1);
  for (const file of build.files) assert.deepEqual(objects.get(`v1/${build.id}/${file}`), readFileSync(join(dir, file)));
  assert.equal(build.bytes, readFileSync(join(dir, m.wasm_brotli_file)).length);
  calls.length = 0;
  cli(["publish", "main", dir]);
  assert.deepEqual(calls, [["get", key]]);
  // Explicit purge clears edge-cached locale pages without touching R2.
  calls.length = 0;
  purges.length = 0;
  const purged = cli(["purge"]);
  assert.equal(purged.profile, "demo");
  assert.equal(calls.filter(([a]) => a === "put").length, 0);
  assert.ok(new Set(purges).has("https://demo.amdl.dev/_pages/en.html"));
});

test("bad metadata, path, hash, Wasm or Brotli fail before contacting R2", t => {
  const { dir, m, write } = fixture(t);
  const { calls, cli } = archive();
  for (const patch of [{ commit: "1234" }, { build_date: "yesterday" }, { version: "v1.0.0" },
    { wasm_file: "../other" }, { boot_js_file: "../other.js" }, { wasm_sha256: "0".repeat(64) }]) {
    write("manifest.json", JSON.stringify({ ...m, ...patch }));
    assert.throws(() => cli(["publish", "main", dir]));
  }
  write("manifest.json", JSON.stringify(m));
  const invalid = fixture(t, { wasm: Buffer.from("not wasm") });
  assert.throws(() => cli(["publish", "main", invalid.dir]), /Invalid WebAssembly/);
  write(m.boot_js_file, "altered");
  assert.throws(() => cli(["publish", "main", dir]), /SHA-256/);
  write(m.wasm_brotli_file, brotliCompressSync(Buffer.from("wrong")));
  assert.throws(() => cli(["publish", "main", dir]), /Brotli/);
  const linked = fixture(t);
  const icon = join(linked.dir, linked.m.icon_file);
  rmSync(icon);
  symlinkSync(join(dir, m.icon_file), icon);
  assert.throws(() => cli(["publish", "main", linked.dir]), /regular file/);
  assert.equal(calls.length, 0);
});

test("only the specific cf object-not-found error bootstraps; a failed upload never publishes the index", t => {
  const { dir } = fixture(t);
  const args = ["publish", "main", dir];
  const { spawn, objects } = archive();
  const missing = { kind: "api", status: 404, errors: [{ code: 10007 }] };
  for (const outcome of [
    { status: 1, stderr: "Network failure" }, { status: 1, stderr: "404 Not Found" },
    { status: 1, stderr: JSON.stringify({ error: { ...missing, status: 403 } }) },
    { status: 1, stderr: JSON.stringify({ error: { ...missing, errors: [{ code: 10006 }] } }) },
    { status: 0, stdout: "" }, { status: 0, stdout: '{"schema":2,"builds":[]}' },
  ]) {
    let calls = 0;
    assert.throws(() => run(args, () => { calls++; return outcome; }));
    assert.equal(calls, 1);
  }
  assert.throws(() => run(args, (bin, argv) => {
    if (argv[2] === "get") return { status: 1, stderr: JSON.stringify({ error: missing }) };
    if (argv[3].endsWith(".br")) return { status: 1, stderr: "upload failed" };
    return spawn(bin, argv);
  }), /upload failed/);
  assert.ok(objects.size > 0 && !objects.has(key));
});

test("out-of-order main keeps two by commit time; revoke deletes R2 objects, updates static pages, and purges cache", t => {
  const { cli, builds, objects, purges, spawn } = archive();
  const publish = (revision, patch = "") => cli(["publish", "main", fixture(t, { revision, patch }).dir]);
  const newest = publish(3);
  const older = publish(2);
  const late = publish(1);
  assert.equal(late.retiredAt, at(20).toISOString());
  const patch = publish(3, "new HTML");
  assert.notEqual(patch.id, newest.id);
  const active = () => builds().filter(b => !b.retiredAt).map(b => b.id);
  assert.deepEqual(active(), [patch.id, older.id]);
  publish(3);
  assert.deepEqual(active(), [patch.id, older.id]);
  assert.throws(() => cli(["restore", late.id]), /outside/);
  cli(["restore", newest.id], at(21));
  assert.deepEqual(active(), [newest.id, older.id]);

  purges.length = 0;
  cli(["revoke", newest.id], at(22));
  assert.deepEqual(active(), [older.id]);
  assert.ok(!builds().some(b => b.id === newest.id));
  assert.ok(![...objects.keys()].some(p => p.startsWith(`v1/${newest.id}/`)));
  assert.ok(purges.includes(`https://demo.amdl.dev/_objects/${newest.id}/index.html`));
  assert.ok(purges.includes(`https://demo.amdl.dev/build/${newest.id}/index.html`));
  assert.ok(new Set(purges).has("https://demo.amdl.dev/_pages/zh-Hans.html"));
  assert.throws(() => cli(["restore", newest.id]), /Unknown build ID/);

  // Cache purge failures must surface loudly, never be swallowed.
  assert.throws(() => run(["purge"], (bin, args) => {
    if (args[0] === "cache" && args[1] === "purge") return { status: 1, stderr: "403 Forbidden: missing cache_purge permission" };
    return spawn(bin, args);
  }), /cf cache purge failed.*403 Forbidden/);
});

test("stable and RC tags are unlimited and sorted numerically, independent of commit and arrival order", t => {
  const { cli, builds } = archive();
  for (const channel of ["rc", "stable"]) {
    const tags = Array.from({ length: 12 }, (_, i) => channel === "rc" ? `v2.0.0-rc.${i}` : `v2.${i}.0`);
    for (const version of tags) cli(["publish", channel, fixture(t, { version }).dir]);
    assert.deepEqual(builds().filter(b => b.channel === channel).map(b => b.version), tags.reverse());
  }
  assert.equal(builds().filter(b => !b.retiredAt).length, 24);
  assert.deepEqual(cli(["cleanup", "--apply"], at(90)).ids, []);
});

test("cleanup is explicit, preserves the full grace period, and retries after partial deletion", t => {
  const { cli, builds, calls, objects, spawn } = archive();
  const publish = (revision, time) => cli(["publish", "main", fixture(t, { revision }).dir], at(time));
  const old = publish(1, 18);
  publish(2, 19);
  publish(3, 20);
  publish(4, 21);
  calls.length = 0;
  assert.deepEqual(cli(["cleanup", "--apply"], new Date(+at(27) - 1)).ids, []);
  assert.deepEqual(cli(["cleanup"], at(27)).ids, [old.id]);
  assert.throws(() => cli(["restore", old.id], at(27)), /expired/);
  assert.ok(calls.every(([action]) => action === "get"));
  assert.throws(() => run(["cleanup", "--apply"], (bin, args) => {
    if (args[3].endsWith(".png")) return { status: 1, stderr: "delete failed" };
    return spawn(bin, args);
  }, at(27)), /delete failed/);
  assert.equal(builds().length, 4);
  assert.deepEqual(cli(["cleanup", "--apply"], at(27)).ids, [old.id]);
  assert.equal(builds().length, 3);
  assert.ok(![...objects.keys()].some(path => path.startsWith(`v1/${old.id}/`)));
  assert.equal(cli(["cleanup"], at(28)).ids.length, 1);
  const corrupted = builds();
  corrupted.at(-1).files.push("../index.json");
  objects.set(key, JSON.stringify({ schema: 1, builds: corrupted }));
  assert.throws(() => cli(["cleanup", "--apply"], at(28)), /Invalid web index/);
  assert.deepEqual(calls.at(-1), ["get", key]);
});

test("split UI + backend worker bundle validates both WASM modules and sums Brotli bytes", t => {
  const dir = mkdtempSync(join(tmpdir(), "demo-split-test-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const write = (name, bytes) => writeFileSync(join(dir, name), bytes);
  const uiWasm = Buffer.from("0061736d01000000", "hex");
  const backendWasm = Buffer.from("0061736d01000000000100", "hex");
  const uiRaw = `amdl-app.${sha(uiWasm).slice(0, 12)}.wasm`;
  const backendRaw = `amdl-backend.${sha(backendWasm).slice(0, 12)}.wasm`;
  const uiBr = brotliCompressSync(uiWasm);
  const backendBr = brotliCompressSync(backendWasm);
  write(uiRaw, uiWasm);
  write(`${uiRaw}.br`, uiBr);
  write(backendRaw, backendWasm);
  write(`${backendRaw}.br`, backendBr);

  const m = {
    schema_version: 1,
    version: "main",
    commit: sha("split").slice(0, 40),
    build_date: at(10).toISOString(),
    wasm_file: uiRaw,
    wasm_brotli_file: `${uiRaw}.br`,
    wasm_sha256: sha(uiWasm),
    wasm_raw_bytes: uiWasm.length,
    backend_wasm_file: backendRaw,
    backend_wasm_brotli_file: `${backendRaw}.br`,
    backend_wasm_sha256: sha(backendWasm),
    backend_wasm_raw_bytes: backendWasm.length,
  };
  const htmlRefs = [uiRaw];
  for (const field of ["loader", "boot_js", "boot_css", "browser_fs", "artwork_worker", "worklet_js", "icon"]) {
    const ext = field === "icon" ? "png" : field === "boot_css" ? "css" : "js";
    const name = `${field}.${sha(field).slice(0, 12)}.${ext}`;
    write(name, field);
    m[`${field}_file`] = name;
    if (field !== "browser_fs") htmlRefs.push(name);
  }
  const workerSrc = `importScripts("${m.browser_fs_file}", "${m.loader_file}"); fetch("${backendRaw}");`;
  const workerName = `backend-worker.${sha(workerSrc).slice(0, 12)}.js`;
  write(workerName, workerSrc);
  m.backend_worker_file = workerName;
  htmlRefs.push(workerName);

  write("index.html", htmlRefs.join(" "));
  write("manifest.json", JSON.stringify(m));

  const { cli, builds } = archive();
  const published = cli(["publish", "main", dir], at(10));
  assert.equal(published.bytes, uiBr.length + backendBr.length);
  assert.ok(published.files.includes(`${uiRaw}.br`));
  assert.ok(published.files.includes(`${backendRaw}.br`));
  assert.ok(published.files.includes(workerName));
  assert.ok(published.files.includes(m.browser_fs_file));
  assert.equal(builds().length, 1);
});

test("publishRelease verifies SHA256SUMS, extracts archive, and publishes to self-hosted profile without zone purge", async t => {
  const { dir } = fixture(t, { version: "v2.7.0", revision: 30 });
  const tarDir = mkdtempSync(join(tmpdir(), "web-rel-tar-"));
  t.after(() => rmSync(tarDir, { recursive: true, force: true }));
  const archiveName = "amdl-web-v2.7.0.tar.gz";
  const archivePath = join(tarDir, archiveName);
  const tarRes = spawnSync("tar", ["-czf", archivePath, "-C", dir, "."], { encoding: "utf8" });
  assert.equal(tarRes.status, 0);
  const archiveBytes = readFileSync(archivePath);
  const goodHash = sha(archiveBytes);

  const selfHosted = { ...loadInstanceConfig({ profile: "self-hosted" }), bucket: "amdl-web-builds", upstreamOrigin: "" };
  const objects = new Map();
  let purgeCalls = 0;
  function mockSpawn(bin, args, opts) {
    if (bin !== "cf") return spawnSync(bin, args, opts);
    if (args[0] === "cache") {
      purgeCalls++;
      return { status: 0, stdout: "{}" };
    }
    const [, , action, path, , bucketArg, , file] = args;
    assert.equal(bucketArg, "amdl-web-builds");
    if (action === "get") {
      if (!objects.has(path)) return { status: 1, stderr: "[10007] The specified key does not exist.\n404 Not Found" };
      return { status: 0, stdout: objects.get(path).toString() };
    }
    if (action === "put") objects.set(path, readFileSync(file));
    return { status: 0 };
  }

  const makeFetch = sumsText => async url => {
    if (url.endsWith("/releases/latest")) {
      return Response.json({
        tag_name: "v2.7.0",
        assets: [
          { name: archiveName, browser_download_url: "https://example.test/archive.tar.gz" },
          { name: "SHA256SUMS", browser_download_url: "https://example.test/SHA256SUMS" },
        ],
      });
    }
    if (url.endsWith("/SHA256SUMS")) return new Response(sumsText, { status: 200 });
    if (url.endsWith("/archive.tar.gz")) return new Response(archiveBytes, { status: 200 });
    return new Response("not found", { status: 404 });
  };

  await assert.rejects(
    publishRelease("latest", { instance: selfHosted, spawn: mockSpawn, fetchFn: makeFetch(`${"0".repeat(64)}  ${archiveName}\n`), now: at(30) }),
    /SHA-256 mismatch/,
  );

  const build = await publishRelease("latest", {
    instance: selfHosted,
    spawn: mockSpawn,
    fetchFn: makeFetch(`${goodHash}  ${archiveName}\n`),
    now: at(30),
  });
  assert.equal(build.channel, "stable");
  assert.equal(build.version, "v2.7.0");
  assert.equal(purgeCalls, 0, "self-hosted profile with empty zone skips zone purge cleanly");
  assert.ok(!objects.has("v1/pages/zh-Hans.html"), "publishRelease writes only build assets and v1/index.json");
});

test("lean Brotli-only release archive with 8-char commit SHA validates via Brotli decompression", t => {
  const { dir, m, write } = fixture(t, { version: "v2.7.1", revision: 31 });
  // Simulate lean amdl-web_<tag>.tar.gz (no raw .wasm on disk, 8-char commit from make dist).
  rmSync(join(dir, m.wasm_file));
  write("manifest.json", JSON.stringify({ ...m, commit: m.commit.slice(0, 8) }));
  const { cli } = archive();
  const build = cli(["check", "stable", dir]);
  assert.equal(build.version, "v2.7.1");
  assert.equal(build.commit, m.commit.slice(0, 8));
  assert.ok(build.files.includes(m.wasm_brotli_file));
});

test("publishBadges paginates GitHub releases, uploads 4 SVGs to R2, and purges amdl.dev badge cache", async t => {
  const dir = mkdtempSync(join(tmpdir(), "badge-go-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const goModPath = join(dir, "go.mod");
  writeFileSync(goModPath, "module amdl\n\ngo 1.27.5\n");

  const { objects, purges, spawn } = archive();
  const requestedUrls = [];
  const fetchFn = async url => {
    requestedUrls.push(url);
    if (url.endsWith("/releases/latest")) {
      return Response.json({ tag_name: "v2.8.1" });
    }
    if (url.endsWith("/releases?per_page=100")) {
      return new Response(JSON.stringify([
        { assets: [{ download_count: 10000 }, { download_count: 2000 }] },
      ]), {
        status: 200,
        headers: {
          "Content-Type": "application/json",
          Link: '<https://api.github.com/repos/AMDL-Web/apple-music-downloader/releases?per_page=100&page=2>; rel="next"',
        },
      });
    }
    if (url.endsWith("/releases?per_page=100&page=2")) {
      return Response.json([{ assets: [{ download_count: 1540 }] }]);
    }
    if (url.includes("/actions/workflows/main.yml/runs")) {
      return Response.json({ workflow_runs: [{ conclusion: "success" }] });
    }
    return new Response("not found", { status: 404 });
  };

  const out = await publishBadges({ goModPath, spawn, fetchFn });
  assert.deepEqual(out.published, ["release", "downloads", "go", "ci"]);
  assert.equal(out.metrics.release, "v2.8.1");
  assert.equal(out.metrics.downloads, 13540);
  assert.equal(out.metrics.downloadsFormatted, "14k");
  assert.equal(out.metrics.go, "1.27.5");
  assert.equal(out.metrics.ci, "passing");

  assert.ok(objects.get("v1/badges/release.svg").toString("utf8").includes(">v2.8.1</text>"));
  assert.ok(objects.get("v1/badges/downloads.svg").toString("utf8").includes(">14k</text>"));
  assert.ok(objects.get("v1/badges/go.svg").toString("utf8").includes(">1.27.5</text>"));
  assert.ok(objects.get("v1/badges/ci.svg").toString("utf8").includes(">passing</text>"));
  assert.equal(objects.has(key), false, "publishBadges must not touch v1/index.json");

  const purgeSet = new Set(purges);
  for (const name of ["release", "downloads", "go", "ci"]) {
    assert.ok(purgeSet.has(`https://amdl.dev/_badges/${name}.svg`));
    assert.ok(purgeSet.has(`https://amdl.dev/badge/${name}.svg`));
  }

  // Subset publish with explicit release avoids querying workflow runs or latest release.
  requestedUrls.length = 0;
  purges.length = 0;
  const subset = await publishBadges({
    only: "release,ci",
    releaseTag: "v2.9.0",
    ciStatus: "failure",
    spawn,
    fetchFn,
  });
  assert.deepEqual(subset.published, ["release", "ci"]);
  assert.equal(requestedUrls.length, 0);
  assert.ok(objects.get("v1/badges/release.svg").toString("utf8").includes(">v2.9.0</text>"));
  assert.ok(objects.get("v1/badges/ci.svg").toString("utf8").includes(">failing</text>"));
  assert.deepEqual(purges, [
    "https://amdl.dev/_badges/release.svg",
    "https://amdl.dev/badge/release.svg",
    "https://amdl.dev/_badges/ci.svg",
    "https://amdl.dev/badge/ci.svg",
  ]);
});
