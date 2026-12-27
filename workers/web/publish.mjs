// Serialize all writers to this bucket (including manual maintenance) with CI.
// Objects go first; replacing the single index and actively purging Cloudflare
// edge cache completes publication or revocation. Homepage HTML is rendered by
// the Worker directly from v1/index.json and cached at the edge.
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, lstatSync, mkdtempSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { brotliDecompressSync } from "node:zlib";
import {
  DYNAMIC_BADGE_NAMES,
  formatDownloads,
  normalizeCiStatus,
  parseGoVersion,
  renderDynamicBadge,
} from "./badges.mjs";
import { loadInstanceConfig } from "./config.mjs";
import { locales } from "./public/strings.js";

const here = dirname(fileURLToPath(import.meta.url));
const defaultGoModPath = resolve(here, "../../go.mod");

const indexKey = "v1/index.json";
const purgeBatchSize = 30; // Cloudflare purge_cache files limit per request
const mainLimit = 2;
const grace = 7 * 24 * 60 * 60 * 1000;
const tagPattern = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-rc\.(0|[1-9]\d*))?$/;
const idPattern = /^[a-f0-9]{16,64}$/;
const releaseAssetPattern = /^amdl-(?:web|browser-wasm).*\.(?:tar\.gz|tgz)$/i;
const defaultReleaseRepo = "AMDL-Web/apple-music-downloader";
const usage = `Usage: node workers/web/publish.mjs [--profile <self-hosted|demo> | --config <file>]
  check|publish <main|rc|stable> <bundle-dir>
  publish-release <latest|vX.Y.Z|vX.Y.Z-rc.N> [--repo <owner/repo>]
  publish-badges [--repo <owner/repo>] [--go-mod <path>] [--only <names>] [--release <vX.Y.Z>] [--downloads <n>] [--go-version <x.y.z>] [--ci <passing|failing|unknown>]
  revoke|restore <id>
  purge
  cleanup [--apply]`;

function requireValid(ok, message) {
  if (!ok) throw new Error(message);
}

function timestamp(value) {
  return typeof value === "string" && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(value)
    && Number.isFinite(Date.parse(value));
}

function validateMetadata({ channel, version, commit, date }) {
  const match = typeof version === "string" && tagPattern.exec(version);
  const valid = channel === "main" ? version === "main" : match && channel === (match[4] ? "rc" : "stable");
  requireValid(valid, "Invalid channel/version");
  requireValid(typeof commit === "string" && /^[a-f0-9]{7,40}$/.test(commit), "Expected a 7-40 hex commit SHA");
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

  function verifyWasmPair(rawName, brName, expectedBytes, expectedSha, label) {
    const br = read(brName);
    requireValid(Number.isSafeInteger(expectedBytes) && expectedBytes > 0, `${label} raw size invalid`);
    const wasm = brotliDecompressSync(br, { maxOutputLength: expectedBytes });
    const digest = sha(wasm);
    requireValid(wasm.length === expectedBytes && digest === expectedSha
      && rawName.includes(`.${digest.slice(0, 12)}.`), `${label} size, Brotli, or SHA-256 mismatch`);
    requireValid(WebAssembly.validate(wasm), `Invalid ${label}`);
    if (existsSync(join(dir, rawName))) {
      requireValid(read(rawName).equals(wasm), `${label} raw/Brotli mismatch`);
    }
    return br;
  }

  const m = JSON.parse(read("manifest.json"));
  const meta = { channel, version: m.version, commit: m.commit, date: m.build_date };
  validateMetadata(meta);
  requireValid(m.schema_version === 1 && typeof m.wasm_file === "string"
    && /^amdl-app\.[a-f0-9]{12}\.wasm$/.test(m.wasm_file)
    && m.wasm_brotli_file === `${m.wasm_file}.br`, "Expected a -mode app -brotli bundle");
  const br = verifyWasmPair(m.wasm_file, m.wasm_brotli_file, m.wasm_raw_bytes, m.wasm_sha256, "WebAssembly");

  const html = read("index.html");
  const assets = new Map([["index.html", html], [m.wasm_brotli_file, br]]);
  requireValid(html.includes(m.wasm_file), "Missing Wasm reference in index.html");

  let backendWorker = null;
  let backendBr = null;
  if (m.backend_worker_file !== undefined || m.backend_wasm_file !== undefined) {
    requireValid(typeof m.backend_wasm_file === "string"
      && /^amdl-backend\.[a-f0-9]{12}\.wasm$/.test(m.backend_wasm_file)
      && m.backend_wasm_brotli_file === `${m.backend_wasm_file}.br`, "Invalid backend Wasm manifest fields");
    backendBr = verifyWasmPair(
      m.backend_wasm_file, m.backend_wasm_brotli_file,
      m.backend_wasm_raw_bytes, m.backend_wasm_sha256, "backend WebAssembly",
    );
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
  requireValid(index?.schema === 1 && Array.isArray(index.builds), "Invalid web index");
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
      && new Set(b.files).size === b.files.length, "Invalid web index entry");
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

function r2(spawn, bucket, action, key, file) {
  const args = ["r2", "objects", action, key, "--bucket-name", bucket];
  if (action === "put") args.push("--file", file);
  if (action === "delete") args.push("--force");
  const result = execCF(spawn, args);
  if (result.status === 0) return result.stdout;
  if (action !== "put" && result.status === 1 && missingObject(result.stderr || "")) return null;
  throw new Error(`cf ${action} ${key} failed: ${result.stderr || result.signal || result.status}`);
}

export function pagePurgeURLs(origin) {
  if (!origin) return [];
  const base = origin.replace(/\/+$/, "");
  return [
    ...locales.map(lang => `${base}/_pages/${lang}.html`),
    `${base}/`,
    `${base}/index.html`,
  ];
}

export function buildPurgeURLs(build, origin) {
  if (!origin) return [];
  const base = origin.replace(/\/+$/, "");
  const urls = [];
  for (const stored of build.files) {
    urls.push(`${base}/_objects/${build.id}/${stored}`);
    const publicName = stored.endsWith(".wasm.br") ? stored.slice(0, -3) : stored;
    urls.push(`${base}/build/${build.id}/${publicName}`);
    if (stored.endsWith(".wasm.br")) {
      urls.push(`${base}/build/${build.id}/${stored}`);
    }
  }
  return urls;
}

export function badgePurgeURLs(zone, names = DYNAMIC_BADGE_NAMES) {
  if (!zone) return [];
  const base = `https://${zone}`;
  const urls = [];
  for (const name of names) {
    urls.push(`${base}/_badges/${name}.svg`);
    urls.push(`${base}/badge/${name}.svg`);
  }
  return urls;
}

function purgeCache(spawn, urls, zone) {
  if (!zone) return;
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

export function parseCLIOptions(rawArgs) {
  let profile = "";
  let configPath = "";
  let repo = defaultReleaseRepo;
  let goModPath = "";
  let only = "";
  let releaseTag = "";
  let downloads = "";
  let goVersion = "";
  let ciStatus = "";
  const positionals = [];
  for (let i = 0; i < rawArgs.length; i++) {
    const arg = rawArgs[i];
    if (arg === "--profile") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --profile");
      profile = rawArgs[++i];
    } else if (arg === "--config") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --config");
      configPath = rawArgs[++i];
    } else if (arg === "--repo") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --repo");
      repo = rawArgs[++i];
    } else if (arg === "--go-mod") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --go-mod");
      goModPath = rawArgs[++i];
    } else if (arg === "--only") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --only");
      only = rawArgs[++i];
    } else if (arg === "--release") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --release");
      releaseTag = rawArgs[++i];
    } else if (arg === "--downloads") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --downloads");
      downloads = rawArgs[++i];
    } else if (arg === "--go-version") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --go-version");
      goVersion = rawArgs[++i];
    } else if (arg === "--ci") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --ci");
      ciStatus = rawArgs[++i];
    } else {
      positionals.push(arg);
    }
  }
  return { profile, configPath, repo, goModPath, only, releaseTag, downloads, goVersion, ciStatus, positionals };
}

export function parseSHA256Sums(text) {
  const map = new Map();
  for (const line of String(text || "").split(/\r?\n/)) {
    const m = /^([a-f0-9]{64})\s+\*?(.+)$/i.exec(line.trim());
    if (m) map.set(m[2].trim(), m[1].toLowerCase());
  }
  return map;
}

function locateManifestDir(rootDir) {
  const entries = readdirSync(rootDir);
  if (entries.includes("manifest.json")) return rootDir;
  for (const name of entries) {
    const full = join(rootDir, name);
    if (statSync(full).isDirectory() && readdirSync(full).includes("manifest.json")) {
      return full;
    }
  }
  throw new Error("Extracted release archive does not contain manifest.json");
}

export async function publishRelease(tagArg, { repo = defaultReleaseRepo, instance, spawn = spawnSync, fetchFn = fetch, now } = {}) {
  requireValid(typeof tagArg === "string" && (tagArg === "latest" || tagPattern.test(tagArg)), `Invalid release tag: ${tagArg}`);
  requireValid(/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(repo), `Invalid GitHub repo: ${repo}`);

  const apiURL = tagArg === "latest"
    ? `https://api.github.com/repos/${repo}/releases/latest`
    : `https://api.github.com/repos/${repo}/releases/tags/${encodeURIComponent(tagArg)}`;
  const headers = { Accept: "application/vnd.github+json", "User-Agent": "amdl-web-publish" };
  if (process.env.GITHUB_TOKEN) headers.Authorization = `Bearer ${process.env.GITHUB_TOKEN}`;

  const relRes = await fetchFn(apiURL, { headers });
  requireValid(relRes.ok, `GitHub Release fetch failed: HTTP ${relRes.status}`);
  const rel = await relRes.json();
  const relTag = String(rel.tag_name || "");
  const match = tagPattern.exec(relTag);
  requireValid(Boolean(match), `Unsupported release tag: ${relTag}`);
  const channel = match[4] ? "rc" : "stable";

  const assets = Array.isArray(rel.assets) ? rel.assets : [];
  const bundleAsset = assets.find(a => typeof a.name === "string" && releaseAssetPattern.test(a.name));
  requireValid(Boolean(bundleAsset?.browser_download_url), `Release ${relTag} has no pre-built browser WASM archive asset`);

  const sumsAsset = assets.find(a => a.name === "SHA256SUMS" && a.browser_download_url);
  let expectedHash = "";
  if (sumsAsset) {
    const sumsRes = await fetchFn(sumsAsset.browser_download_url, { headers });
    requireValid(sumsRes.ok, `Failed to download SHA256SUMS: HTTP ${sumsRes.status}`);
    const sums = parseSHA256Sums(await sumsRes.text());
    expectedHash = sums.get(bundleAsset.name) || "";
    requireValid(Boolean(expectedHash), `SHA256SUMS missing entry for ${bundleAsset.name}`);
  }

  const archiveRes = await fetchFn(bundleAsset.browser_download_url, { headers });
  requireValid(archiveRes.ok, `Failed to download ${bundleAsset.name}: HTTP ${archiveRes.status}`);
  const archiveBytes = Buffer.from(await archiveRes.arrayBuffer());
  if (expectedHash) {
    const gotHash = sha(archiveBytes);
    requireValid(gotHash === expectedHash, `SHA-256 mismatch for ${bundleAsset.name}: got ${gotHash}, want ${expectedHash}`);
  }

  const temp = mkdtempSync(join(tmpdir(), "amdl-web-rel-"));
  try {
    const archivePath = join(temp, bundleAsset.name);
    const extractDir = join(temp, "bundle");
    writeFileSync(archivePath, archiveBytes);
    const mkdirRes = spawn("mkdir", ["-p", extractDir], { encoding: "utf8" });
    requireValid(mkdirRes.status === 0, "Failed to prepare extraction directory");
    const tarRes = spawn("tar", ["-xzf", archivePath, "-C", extractDir], { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
    requireValid(tarRes.status === 0, `Failed to extract ${bundleAsset.name}: ${tarRes.stderr || tarRes.status}`);
    const bundleDir = locateManifestDir(extractDir);
    return run(["publish", channel, bundleDir], spawn, now, instance);
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }
}

function parseNextLink(linkHeader) {
  if (typeof linkHeader !== "string" || !linkHeader) return "";
  for (const part of linkHeader.split(",")) {
    const m = /<([^>]+)>\s*;\s*rel="next"/i.exec(part.trim());
    if (m) return m[1];
  }
  return "";
}

function githubApiHeaders() {
  const headers = { Accept: "application/vnd.github+json", "User-Agent": "amdl-web-publish" };
  const token = process.env.GITHUB_TOKEN || process.env.GH_TOKEN || "";
  if (token) headers.Authorization = `Bearer ${token}`;
  return headers;
}

export async function fetchBadgeMetrics({
  repo = defaultReleaseRepo,
  names = DYNAMIC_BADGE_NAMES,
  goModPath = defaultGoModPath,
  releaseTag = "",
  downloads = "",
  goVersion = "",
  ciStatus = "",
  fetchFn = fetch,
} = {}) {
  requireValid(/^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/.test(repo), `Invalid GitHub repo: ${repo}`);
  const wanted = new Set(names);
  const headers = githubApiHeaders();
  const metrics = {};

  if (wanted.has("release")) {
    if (releaseTag) {
      metrics.release = releaseTag.trim();
    } else {
      const res = await fetchFn(`https://api.github.com/repos/${repo}/releases/latest`, { headers });
      requireValid(res.ok, `GitHub latest release fetch failed: HTTP ${res.status}`);
      const rel = await res.json();
      metrics.release = String(rel?.tag_name || "").trim();
    }
  }

  if (wanted.has("downloads")) {
    if (downloads !== "" && downloads !== undefined && downloads !== null) {
      const parsed = Number(downloads);
      requireValid(Number.isFinite(parsed) && parsed >= 0, `Invalid downloads count: ${downloads}`);
      metrics.downloads = Math.floor(parsed);
    } else {
      let total = 0;
      let nextUrl = `https://api.github.com/repos/${repo}/releases?per_page=100`;
      for (let page = 0; page < 50 && nextUrl; page++) {
        const res = await fetchFn(nextUrl, { headers });
        requireValid(res.ok, `GitHub releases list fetch failed: HTTP ${res.status}`);
        const batch = await res.json();
        requireValid(Array.isArray(batch), "GitHub releases response must be an array");
        for (const rel of batch) {
          if (!Array.isArray(rel?.assets)) continue;
          for (const asset of rel.assets) {
            if (Number.isFinite(asset?.download_count) && asset.download_count > 0) {
              total += asset.download_count;
            }
          }
        }
        nextUrl = parseNextLink(res.headers?.get?.("link") || "");
      }
      metrics.downloads = total;
    }
  }

  if (wanted.has("go")) {
    if (goVersion) {
      metrics.go = goVersion.trim();
    } else {
      metrics.go = parseGoVersion(readFileSync(goModPath, "utf8"));
    }
  }

  if (wanted.has("ci")) {
    if (ciStatus) {
      metrics.ci = normalizeCiStatus(ciStatus);
    } else {
      const res = await fetchFn(
        `https://api.github.com/repos/${repo}/actions/workflows/main.yml/runs?branch=main&status=completed&per_page=1`,
        { headers },
      );
      requireValid(res.ok, `GitHub workflow runs fetch failed: HTTP ${res.status}`);
      const data = await res.json();
      const conclusion = data?.workflow_runs?.[0]?.conclusion || "";
      metrics.ci = normalizeCiStatus(conclusion);
    }
  }

  return metrics;
}

export async function publishBadges({
  repo = defaultReleaseRepo,
  only = "",
  goModPath = defaultGoModPath,
  releaseTag = "",
  downloads = "",
  goVersion = "",
  ciStatus = "",
  instance,
  spawn = spawnSync,
  fetchFn = fetch,
} = {}) {
  const targetInstance = instance || loadInstanceConfig({ profile: "demo" });
  requireValid(Boolean(targetInstance.bucket), "Instance config requires bucket for R2 publishing; set bucket in your config or AMDL_WEB_BUCKET");
  const names = only
    ? only.split(",").map(s => s.trim()).filter(Boolean)
    : [...DYNAMIC_BADGE_NAMES];
  requireValid(names.length > 0 && names.every(n => DYNAMIC_BADGE_NAMES.includes(n)), `Invalid badge names: ${only}`);

  const metrics = await fetchBadgeMetrics({
    repo,
    names,
    goModPath: goModPath || defaultGoModPath,
    releaseTag,
    downloads,
    goVersion,
    ciStatus,
    fetchFn,
  });

  const svgs = new Map();
  for (const name of names) {
    svgs.set(name, renderDynamicBadge(name, metrics[name]));
  }

  const temp = mkdtempSync(join(tmpdir(), "amdl-badges-"));
  try {
    for (const [name, svg] of svgs) {
      const file = join(temp, `${name}.svg`);
      writeFileSync(file, svg, "utf8");
      r2(spawn, targetInstance.bucket, "put", `v1/badges/${name}.svg`, file);
    }
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }

  const purgeTargets = badgePurgeURLs(targetInstance.zone, names);
  purgeCache(spawn, purgeTargets, targetInstance.zone);
  return {
    published: names,
    metrics: {
      ...metrics,
      ...(metrics.downloads !== undefined ? { downloadsFormatted: formatDownloads(metrics.downloads) } : {}),
    },
    purged: purgeTargets,
  };
}

export function run(rawArgs, spawn = spawnSync, now, instanceOverride) {
  const { profile, configPath, positionals: args } = parseCLIOptions(rawArgs);
  const instance = instanceOverride || loadInstanceConfig({ profile: profile || "demo", configPath });
  const [command, target, dir] = args;
  const publishing = ["check", "publish"].includes(command);
  const cleanup = command === "cleanup";
  const purging = command === "purge";
  if (publishing) requireValid(args.length === 3, usage);
  else if (cleanup) requireValid(args.length === 1 || (args.length === 2 && target === "--apply"), usage);
  else if (purging) requireValid(args.length === 1, usage);
  else requireValid(["revoke", "restore"].includes(command) && args.length === 2 && idPattern.test(target), usage);

  if (purging) {
    const urls = pagePurgeURLs(instance.origin);
    purgeCache(spawn, urls, instance.zone);
    return { purged: urls, profile: instance.mode };
  }

  const local = publishing && bundle(target, dir);
  if (command === "check") return local.build;
  requireValid(Boolean(instance.bucket), "Instance config requires bucket for R2 publishing; set bucket in your config or AMDL_WEB_BUCKET");
  const raw = r2(spawn, instance.bucket, "get", indexKey);
  const index = raw === null ? { schema: 1, builds: [] } : validateIndex(JSON.parse(raw));
  const { builds } = index;
  const existing = builds.find(b => b.id === (publishing ? local.build.id : target));
  const date = now ?? new Date();
  const expired = b => b.retiredAt && date - Date.parse(b.retiredAt) >= grace;
  let result;
  let purgeTargets = [];

  if (cleanup) {
    const stale = builds.filter(expired);
    result = { apply: target === "--apply", ids: stale.map(b => b.id) };
    if (!result.apply || !stale.length) return result;
    for (const b of stale) {
      for (const name of b.files) r2(spawn, instance.bucket, "delete", `v1/${b.id}/${name}`);
    }
    index.builds = builds.filter(b => !expired(b));
    purgeTargets = stale.flatMap(b => buildPurgeURLs(b, instance.origin));
  } else if (command === "publish") {
    if (existing) {
      const same = existing.channel === target && existing.version === local.build.version
        && existing.commit === local.build.commit && Date.parse(existing.date) === Date.parse(local.build.date);
      requireValid(same, "Build ID already exists with different metadata");
      return existing;
    }
    result = local.build;
    purgeTargets = pagePurgeURLs(instance.origin);
  } else if (command === "revoke") {
    requireValid(existing, "Unknown build ID");
    result = existing;
    for (const name of existing.files) r2(spawn, instance.bucket, "delete", `v1/${existing.id}/${name}`);
    index.builds = builds.filter(b => b.id !== existing.id);
    purgeTargets = [...buildPurgeURLs(existing, instance.origin), ...pagePurgeURLs(instance.origin)];
  } else {
    requireValid(existing, "Unknown build ID");
    result = existing;
    requireValid(!expired(existing), "Cannot restore expired build");
    if (!existing.retiredAt) return existing;
    delete existing.retiredAt;
    index.builds = activate(builds, existing, date.toISOString());
    requireValid(!existing.retiredAt, "Build is outside the active window");
    purgeTargets = pagePurgeURLs(instance.origin);
  }

  const temp = mkdtempSync(join(tmpdir(), "amdl-web-"));
  try {
    const file = join(temp, "object");
    if (publishing) {
      for (const [name, data] of local.assets) {
        writeFileSync(file, data);
        r2(spawn, instance.bucket, "put", `v1/${result.id}/${name}`, file);
      }
      index.builds = activate(builds, result, (now ?? new Date()).toISOString());
    }
    writeFileSync(file, JSON.stringify(index));
    r2(spawn, instance.bucket, "put", indexKey, file);
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }

  purgeCache(spawn, purgeTargets, instance.zone);
  return result;
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  (async () => {
    const rawArgs = process.argv.slice(2);
    const {
      profile, configPath, repo, goModPath, only, releaseTag, downloads, goVersion, ciStatus, positionals,
    } = parseCLIOptions(rawArgs);
    if (positionals[0] === "publish-release") {
      requireValid(positionals.length === 2, usage);
      const instance = loadInstanceConfig({ profile: profile || "self-hosted", configPath });
      console.log(JSON.stringify(await publishRelease(positionals[1], { repo, instance })));
      return;
    }
    if (positionals[0] === "publish-badges") {
      requireValid(positionals.length === 1, usage);
      const instance = loadInstanceConfig({ profile: profile || "demo", configPath });
      console.log(JSON.stringify(await publishBadges({
        repo, goModPath, only, releaseTag, downloads, goVersion, ciStatus, instance,
      })));
      return;
    }
    console.log(JSON.stringify(run(rawArgs)));
  })().catch(err => {
    console.error(err.message);
    process.exitCode = 1;
  });
}
