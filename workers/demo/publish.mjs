// Serialize all writers to this bucket (including manual maintenance) with CI.
// Objects go first; replacing the single index + pre-generated static pages and
// actively purging Cloudflare edge cache completes publication or revocation.
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { lstatSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { pathToFileURL } from "node:url";
import { brotliDecompressSync } from "node:zlib";
import { renderStaticPages } from "./page.mjs";
import { locales } from "./public/strings.js";

const bucket = "amdl-demo-builds";
const indexKey = "v1/index.json";
const pagePrefix = "v1/pages/";
const defaultZone = process.env.AMDL_DEMO_ZONE || "amdl.dev";
const defaultOrigin = (process.env.AMDL_DEMO_ORIGIN || "https://demo.amdl.dev").replace(/\/+$/, "");
const purgeBatchSize = 30; // Cloudflare purge_cache files limit per request
const mainLimit = 2;
const grace = 7 * 24 * 60 * 60 * 1000;
const tag = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-rc\.(0|[1-9]\d*))?$/;
const idPattern = /^[a-f0-9]{16,64}$/;
const usage = `Usage: node workers/demo/publish.mjs
  check|publish <main|rc|stable> <bundle-dir>
  revoke|restore <id>
  render
  cleanup [--apply]`;

function requireValid(ok, message) {
  if (!ok) throw new Error(message);
}

function timestamp(value) {
  return typeof value === "string" && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(value)
    && Number.isFinite(Date.parse(value));
}

function validateMetadata({ channel, version, commit, date }) {
  const match = typeof version === "string" && tag.exec(version);
  const valid = channel === "main" ? version === "main" : match && channel === (match[4] ? "rc" : "stable");
  requireValid(valid, "Invalid channel/version");
  requireValid(typeof commit === "string" && /^[a-f0-9]{40}$/.test(commit), "Expected a full commit SHA");
  requireValid(timestamp(date), "Expected an ISO commit date with timezone");
}

const sha = data => createHash("sha256").update(data).digest("hex");

function bundle(channel, dir) {
  function read(name) {
    const path = join(dir, name);
    requireValid(lstatSync(path).isFile(), `Not a regular file: ${name}`);
    const data = readFileSync(path);
    requireValid(data.length, `Empty file: ${name}`);
    return data;
  }

  const m = JSON.parse(read("manifest.json"));
  const meta = { channel, version: m.version, commit: m.commit, date: m.build_date };
  validateMetadata(meta);
  requireValid(m.schema_version === 1 && typeof m.wasm_file === "string"
    && /^amdl-app\.[a-f0-9]{12}\.wasm$/.test(m.wasm_file)
    && m.wasm_brotli_file === `${m.wasm_file}.br`, "Expected a -mode app -brotli bundle");
  const wasm = read(m.wasm_file);
  const digest = sha(wasm);
  requireValid(wasm.length === m.wasm_raw_bytes && digest === m.wasm_sha256
    && m.wasm_file.includes(`.${digest.slice(0, 12)}.`), "Wasm size or SHA-256 mismatch");
  requireValid(WebAssembly.validate(wasm), "Invalid WebAssembly");
  const br = read(m.wasm_brotli_file);
  requireValid(brotliDecompressSync(br, { maxOutputLength: wasm.length }).equals(wasm), "Brotli mismatch");

  const html = read("index.html");
  const assets = new Map([["index.html", html], [m.wasm_brotli_file, br]]);
  requireValid(html.includes(m.wasm_file), "Missing Wasm reference in index.html");

  let backendWorker = null;
  let backendBr = null;
  if (m.backend_worker_file !== undefined || m.backend_wasm_file !== undefined) {
    requireValid(typeof m.backend_wasm_file === "string"
      && /^amdl-backend\.[a-f0-9]{12}\.wasm$/.test(m.backend_wasm_file)
      && m.backend_wasm_brotli_file === `${m.backend_wasm_file}.br`, "Invalid backend Wasm manifest fields");
    const bwasm = read(m.backend_wasm_file);
    const bdigest = sha(bwasm);
    requireValid(bwasm.length === m.backend_wasm_raw_bytes && bdigest === m.backend_wasm_sha256
      && m.backend_wasm_file.includes(`.${bdigest.slice(0, 12)}.`), "Backend Wasm size or SHA-256 mismatch");
    requireValid(WebAssembly.validate(bwasm), "Invalid backend WebAssembly");
    backendBr = read(m.backend_wasm_brotli_file);
    requireValid(brotliDecompressSync(backendBr, { maxOutputLength: bwasm.length }).equals(bwasm), "Backend Brotli mismatch");
    assets.set(m.backend_wasm_brotli_file, backendBr);

    const wmatch = typeof m.backend_worker_file === "string"
      && /^backend-worker\.([a-f0-9]{12})\.js$/.exec(m.backend_worker_file);
    requireValid(wmatch && !assets.has(m.backend_worker_file), "Invalid backend_worker_file");
    backendWorker = read(m.backend_worker_file);
    requireValid(sha(backendWorker).startsWith(wmatch[1]), `SHA-256 mismatch: ${m.backend_worker_file}`);
    requireValid(html.includes(m.backend_worker_file), `Missing ${m.backend_worker_file} in index.html`);
    requireValid(backendWorker.includes(m.backend_wasm_file), `Missing ${m.backend_wasm_file} in backend worker`);
    assets.set(m.backend_worker_file, backendWorker);
  }

  for (const [field, ext] of Object.entries({
    loader_file: "js", boot_js_file: "js", boot_css_file: "css", browser_fs_file: "js",
    artwork_worker_file: "js", worklet_js_file: "js", icon_file: "png",
  })) {
    const name = m[field];
    // The first app bundles (v2.6.1) predate the artwork worker.
    if (field === "artwork_worker_file" && name === undefined && !html.includes("amdl-artwork-worker")) continue;
    const match = typeof name === "string" && /^[\w-]+\.([a-f0-9]{12})\.(js|css|png)$/.exec(name);
    requireValid(match && match[2] === ext && !assets.has(name), `Invalid ${field}`);
    const data = read(name);
    requireValid(sha(data).startsWith(match[1]), `SHA-256 mismatch: ${name}`);
    const referenced = html.includes(name) || (field === "browser_fs_file" && backendWorker && backendWorker.includes(name));
    requireValid(referenced, `Missing ${name} in bundle entry`);
    assets.set(name, data);
  }
  const files = [...assets.keys()].sort();
  const id = sha(JSON.stringify(files.map(name => [name, sha(assets.get(name))])));
  return { build: { id, ...meta, bytes: br.length + (backendBr ? backendBr.length : 0), files }, assets };
}

function validateIndex(index) {
  requireValid(index?.schema === 1 && Array.isArray(index.builds), "Invalid demo index");
  const ids = new Set();
  for (const b of index.builds) {
    validateMetadata(b);
    const wasmCount = Array.isArray(b.files) ? b.files.filter(f => f.endsWith(".wasm.br")).length : 0;
    requireValid(typeof b.id === "string" && idPattern.test(b.id) && !ids.has(b.id)
      && Number.isSafeInteger(b.bytes) && b.bytes > 0
      && (b.retiredAt === undefined || timestamp(b.retiredAt))
      && Array.isArray(b.files) && b.files.includes("index.html")
      && b.files.every(f => typeof f === "string" && /^(?:index\.html|[\w.-]+\.(?:js|css|png|wasm\.br))$/.test(f))
      && wasmCount >= 1 && wasmCount <= 2
      && new Set(b.files).size === b.files.length, "Invalid demo index entry");
    ids.add(b.id);
  }
  return index;
}

// Compare only canonical vX.Y.Z and vX.Y.Z-rc.N tags within the same channel.
const numeric = new Intl.Collator("en", { numeric: true });
function activate(builds, build, now) {
  const group = [build, ...builds.filter(b => b.channel === build.channel && b.id !== build.id)];
  group.sort((a, b) => build.channel === "main" ? Date.parse(b.date) - Date.parse(a.date)
    : numeric.compare(b.version, a.version));
  let active = 0;
  for (const b of group) {
    if (b.retiredAt) continue; // Never reset a grace period or resurrect an old patch implicitly.
    const replaced = b !== build && (b.channel === "main" ? b.commit === build.commit : b.version === build.version);
    if (replaced || (b.channel === "main" && ++active > mainLimit)) b.retiredAt = now;
  }
  return [...group, ...builds.filter(b => b.channel !== build.channel)];
}

function missingObject(stderr) {
  // cf 1.2 emits a JSON error when piped; 1.0 beta uses a text diagnostic.
  if (stderr.trimStart().startsWith("{")) {
    const { error } = JSON.parse(stderr);
    return error?.kind === "api" && error.status === 404 && error.errors?.[0]?.code === 10007;
  }
  return stderr.includes("[10007] The specified key does not exist") && stderr.includes("404 Not Found");
}

function execCF(spawn, args) {
  let result;
  for (let attempt = 0; attempt < 3; attempt++) {
    result = spawn("cf", args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], maxBuffer: 16 << 20 });
    if (result.status === 0 || !/fetch failed|ECONNRESET|ETIMEDOUT/.test(result.stderr || "") || attempt === 2) break;
    Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 1000 * (attempt + 1));
  }
  if (result.error) throw result.error;
  return result;
}

function r2(spawn, action, key, file) {
  const args = ["r2", "objects", action, key, "--bucket-name", bucket];
  if (action === "put") args.push("--file", file);
  if (action === "delete") args.push("--force");
  const result = execCF(spawn, args);
  if (result.status === 0) return result.stdout;
  // cf reports missing objects on stderr. A generic 404 (e.g. missing bucket)
  // or unreadable index must never bootstrap an empty archive.
  if (action !== "put" && result.status === 1 && missingObject(result.stderr || "")) return null;
  throw new Error(`cf ${action} ${key} failed: ${result.stderr || result.signal || result.status}`);
}

export function pagePurgeURLs(origin = defaultOrigin) {
  return [
    ...locales.map(lang => `${origin}/_pages/${lang}.html`),
    `${origin}/`,
    `${origin}/index.html`,
  ];
}

export function buildPurgeURLs(build, origin = defaultOrigin) {
  const urls = [];
  for (const stored of build.files) {
    urls.push(`${origin}/_objects/${build.id}/${stored}`);
    const publicName = stored.endsWith(".wasm.br") ? stored.slice(0, -3) : stored;
    urls.push(`${origin}/build/${build.id}/${publicName}`);
  }
  return urls;
}

function purgeCache(spawn, urls, zone = defaultZone) {
  const unique = [...new Set(urls)];
  if (!unique.length) return;
  for (let i = 0; i < unique.length; i += purgeBatchSize) {
    const files = unique.slice(i, i + purgeBatchSize);
    const result = execCF(spawn, ["cache", "purge", "-z", zone, "-f", "--body", JSON.stringify({ files })]);
    if (result.status !== 0) {
      throw new Error(`cf cache purge failed: ${result.stderr || result.signal || result.status}`);
    }
  }
}

export function run(args, spawn = spawnSync, now) {
  const [command, target, dir] = args;
  const publishing = ["check", "publish"].includes(command);
  const cleanup = command === "cleanup";
  const rendering = command === "render";
  if (publishing) requireValid(args.length === 3, usage);
  else if (cleanup) requireValid(args.length === 1 || (args.length === 2 && target === "--apply"), usage);
  else if (rendering) requireValid(args.length === 1, usage);
  else requireValid(["revoke", "restore"].includes(command) && args.length === 2 && idPattern.test(target), usage);

  const local = publishing && bundle(target, dir);
  if (command === "check") return local.build;
  const raw = r2(spawn, "get", indexKey);
  const index = raw === null ? { schema: 1, builds: [] } : validateIndex(JSON.parse(raw));
  const { builds } = index;
  const existing = builds.find(b => b.id === (publishing ? local.build.id : target));
  const date = now ?? new Date();
  const expired = b => b.retiredAt && date - Date.parse(b.retiredAt) >= grace;
  let result;
  let purgeTargets = [];

  if (rendering) {
    const live = builds.filter(b => !b.retiredAt);
    const pages = renderStaticPages(live);
    const temp = mkdtempSync(join(tmpdir(), "amdl-demo-"));
    try {
      const file = join(temp, "page.html");
      for (const [lang, html] of pages) {
        writeFileSync(file, html);
        r2(spawn, "put", `${pagePrefix}${lang}.html`, file);
      }
    } finally {
      rmSync(temp, { recursive: true, force: true });
    }
    purgeCache(spawn, pagePurgeURLs());
    return { rendered: [...pages.keys()] };
  }

  if (cleanup) {
    const stale = builds.filter(expired);
    result = { apply: target === "--apply", ids: stale.map(b => b.id) };
    if (!result.apply || !stale.length) return result;
    // Leave expired entries intact on failure so a retry knows exactly what to delete.
    for (const b of stale) {
      for (const name of b.files) r2(spawn, "delete", `v1/${b.id}/${name}`);
    }
    index.builds = builds.filter(b => !expired(b));
    purgeTargets = stale.flatMap(b => buildPurgeURLs(b));
  } else if (command === "publish") {
    if (existing) {
      const same = existing.channel === target && existing.version === local.build.version
        && existing.commit === local.build.commit && Date.parse(existing.date) === Date.parse(local.build.date);
      requireValid(same, "Build ID already exists with different metadata");
      return existing;
    }
    result = local.build;
    purgeTargets = pagePurgeURLs();
  } else if (command === "revoke") {
    requireValid(existing, "Unknown build ID");
    result = existing;
    // Delete R2 objects directly first; index update fails safely if deletion errors.
    for (const name of existing.files) r2(spawn, "delete", `v1/${existing.id}/${name}`);
    index.builds = builds.filter(b => b.id !== existing.id);
    purgeTargets = [...buildPurgeURLs(existing), ...pagePurgeURLs()];
  } else {
    requireValid(existing, "Unknown build ID");
    result = existing;
    requireValid(!expired(existing), "Cannot restore expired build");
    if (!existing.retiredAt) return existing;
    delete existing.retiredAt;
    index.builds = activate(builds, existing, date.toISOString());
    requireValid(!existing.retiredAt, "Build is outside the active window");
    purgeTargets = pagePurgeURLs();
  }

  // Upload the validated bytes, not paths that may have changed during the run.
  const temp = mkdtempSync(join(tmpdir(), "amdl-demo-"));
  try {
    const file = join(temp, "object");
    if (publishing) {
      for (const [name, data] of local.assets) {
        writeFileSync(file, data);
        r2(spawn, "put", `v1/${result.id}/${name}`, file);
      }
      // Start grace at the index switch, not before a potentially slow upload.
      index.builds = activate(builds, result, (now ?? new Date()).toISOString());
    }
    writeFileSync(file, JSON.stringify(index));
    r2(spawn, "put", indexKey, file);
    if (!cleanup) {
      const live = index.builds.filter(b => !b.retiredAt);
      for (const [lang, html] of renderStaticPages(live)) {
        writeFileSync(file, html);
        r2(spawn, "put", `${pagePrefix}${lang}.html`, file);
      }
    }
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }

  purgeCache(spawn, purgeTargets);
  return result;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try {
    console.log(JSON.stringify(run(process.argv.slice(2))));
  } catch (err) {
    console.error(err.message);
    process.exitCode = 1;
  }
}
