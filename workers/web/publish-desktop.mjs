// Publishes AMDL Desktop `main` channel updates to the official Cloudflare R2
// bucket under the isolated `desktop/` prefix without touching Web (`v1/`)
// objects or routes.
//
// Normal main builds validate both staged platform archives + MyGo signature
// fields, generate concise git commit notes since the previous build, upload
// immutable archives first, then atomically switch `desktop/main/index.json`
// in a single R2 PUT, purge desktop manifest edge cache, and prune retired
// builds older than 7 days (never deleting active builds).
//
// Release promotion (`RELEASE=true`) fetches already-published GitHub Release
// manifests (`vX.Y.Z` / `vX.Y.Z-rc.N`), enforces strict same-origin trusted
// GitHub Release paths, uploads zero archives, and atomically switches the
// `desktop/main/index.json` pointer.
import { spawnSync } from "node:child_process";
import { createHash, createPublicKey, verify as cryptoVerify } from "node:crypto";
import { appendFileSync, existsSync, lstatSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { injectNotesIntoManifestObject, loadReleaseHistory } from "../../.github/scripts/inject-manifest-notes.mjs";
import { RELEASE_TAG_RE } from "../../.github/scripts/desktop-release-matrix.mjs";
import { mainVersion } from "../../.github/scripts/main-version.mjs";
import { r2, purgeCache } from "./r2.mjs";
import { loadInstanceConfig } from "./config.mjs";

export const DESKTOP_INDEX_KEY = "desktop/main/index.json";
export const DESKTOP_ORIGIN = "https://amdl.dev";
export const DESKTOP_TARGETS = Object.freeze([
  Object.freeze({ target: "darwin-arm64", stageDir: "main-desktop-macOS-arm64" }),
  Object.freeze({ target: "linux-amd64", stageDir: "main-desktop-Linux-amd64" }),
]);

const DEFAULT_REPO = "AMDL-Web/apple-music-downloader";
const APP_IDENTIFIER = "me.lyjw.amdl";
const RETENTION_MS = 7 * 24 * 60 * 60 * 1000;
const MAX_MANIFEST_BYTES = 1 << 20; // 1 MiB (mygo internal/update.MaxManifestSize)
const MAX_ARCHIVE_BYTES = 1 << 30; // 1 GiB (mygo internal/update.MaxArchiveSize)
const MAX_NOTE_COMMITS = 20;

const SHA40_RE = /^[a-f0-9]{40}$/;
const REPO_RE = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const MAIN_VERSION_RE = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)-(?:rc\.(0|[1-9]\d*)\.)?main\.(0|[1-9]\d*)\.g([a-f0-9]{8})$/;
const DESKTOP_ARCHIVE_KEY_RE = /^desktop\/builds\/([a-f0-9]{40})\/amdl-desktop-[A-Za-z0-9._-]+-(?:darwin-arm64|linux-amd64)\.tar\.gz$/;
const SAFE_FILENAME_RE = /^[A-Za-z0-9._-]+$/;
const SEMVER_NO_V_RE = /^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-[0-9A-Za-z.-]+)?$/;
const ED25519_SPKI_PREFIX = Buffer.from("302a300506032b6570032100", "hex");

const USAGE = `Usage: node workers/web/publish-desktop.mjs [--profile <name> | --config <file>]
  (default)        Publish desktop main channel from env (VERSION, GITHUB_SHA, ...)
  cleanup          List expired builds (only the serialized publisher may prune them)`;

function requireValid(ok, message) {
  if (!ok) throw new Error(message);
}

function isPlainObject(value) {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function isTimestamp(value) {
  return typeof value === "string"
    && /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:\d\d)$/.test(value)
    && Number.isFinite(Date.parse(value));
}

function escapeRegExp(text) {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

function isDecimal(s) {
  if (!s) return false;
  for (let i = 0; i < s.length; i++) {
    const c = s.charCodeAt(i);
    if (c < 48 || c > 57) return false;
  }
  return true;
}

function compareDecimal(a, b) {
  const aa = a.replace(/^0+/, "") || "0";
  const bb = b.replace(/^0+/, "") || "0";
  if (aa.length !== bb.length) return aa.length < bb.length ? -1 : 1;
  return aa === bb ? 0 : aa < bb ? -1 : 1;
}

function compareFields(a, b) {
  const af = a.split(".");
  const bf = b.split(".");
  const n = Math.max(af.length, bf.length);
  for (let i = 0; i < n; i++) {
    const x = i < af.length ? af[i] : "";
    const y = i < bf.length ? bf[i] : "";
    if (x === y) continue;
    if (x === "") return -1;
    if (y === "") return 1;
    const xNum = isDecimal(x);
    const yNum = isDecimal(y);
    if (xNum && yNum) {
      const c = compareDecimal(x, y);
      if (c !== 0) return c;
      continue;
    }
    if (xNum) return -1;
    if (yNum) return 1;
    return x < y ? -1 : 1;
  }
  return 0;
}

// Mirrors github.com/egoist/mygo/internal/update/version.Compare bit-for-bit.
export function compareSemver(aRaw, bRaw) {
  const a = String(aRaw || "").trim().replace(/^v/, "").split("+", 1)[0];
  const b = String(bRaw || "").trim().replace(/^v/, "").split("+", 1)[0];
  const aDash = a.indexOf("-");
  const bDash = b.indexOf("-");
  const aCore = aDash === -1 ? a : a.slice(0, aDash);
  const bCore = bDash === -1 ? b : b.slice(0, bDash);
  const aPre = aDash === -1 ? "" : a.slice(aDash + 1);
  const bPre = bDash === -1 ? "" : b.slice(bDash + 1);
  const coreCmp = compareFields(aCore, bCore);
  if (coreCmp !== 0) return coreCmp;
  if (aPre === bPre) return 0;
  if (aPre === "") return 1;
  if (bPre === "") return -1;
  return compareFields(aPre, bPre);
}

function decodeStrictBase64(value, label, expectedLength = null) {
  requireValid(typeof value === "string" && value.length > 0, `Missing ${label}`);
  requireValid(!/\s/.test(value), `Invalid whitespace in ${label}`);
  const buf = Buffer.from(value, "base64");
  requireValid(buf.length > 0 && buf.toString("base64") === value, `Invalid base64 in ${label}`);
  if (expectedLength !== null) {
    requireValid(buf.length === expectedLength, `Invalid ${label} length: got ${buf.length}, want ${expectedLength}`);
  }
  return buf;
}

function validatePostQuantumSignatures(signatures, label) {
  if (signatures === undefined) return;
  requireValid(Array.isArray(signatures), `${label} must be an array`);
  for (const sig of signatures) {
    requireValid(
      isPlainObject(sig) && typeof sig.algorithm === "string" && sig.algorithm.trim().length > 0,
      `Invalid algorithm in ${label}`,
    );
    decodeStrictBase64(sig.signature, `${label}.${sig.algorithm}`);
  }
}

function validateReleaseFlag(raw) {
  if (raw === undefined || raw === null || raw === "" || raw === "false" || raw === "0") return false;
  if (raw === "true" || raw === "1") return true;
  throw new Error(`RELEASE must be true or false (got ${JSON.stringify(raw)})`);
}

export function validateMainVersion(version, sha) {
  requireValid(typeof sha === "string" && SHA40_RE.test(sha), `Invalid GITHUB_SHA: ${String(sha)}`);
  const match = typeof version === "string" && MAIN_VERSION_RE.exec(version);
  requireValid(Boolean(match), `Invalid main desktop VERSION: ${String(version)}`);
  const shortSha = match[6];
  requireValid(shortSha === sha.slice(0, 8), `VERSION short SHA g${shortSha} does not match GITHUB_SHA ${sha}`);
  return { tag: version, versionNoV: version.slice(1), shortSha };
}

export function validateReleaseTag(version, sha) {
  requireValid(typeof sha === "string" && SHA40_RE.test(sha), `Invalid GITHUB_SHA: ${String(sha)}`);
  requireValid(typeof version === "string" && RELEASE_TAG_RE.test(version), `Invalid release VERSION: ${String(version)}`);
  return { tag: version, versionNoV: version.slice(1) };
}

function parsePublicKeyEnv(raw) {
  if (!raw || typeof raw !== "string" || !raw.trim()) return null;
  const rawBytes = decodeStrictBase64(raw.trim(), "MYGO_UPDATER_PUBLIC_KEY", 32);
  return createPublicKey({
    key: Buffer.concat([ED25519_SPKI_PREFIX, rawBytes]),
    format: "der",
    type: "spki",
  });
}

function readRegularFile(path, label, maxBytes) {
  requireValid(existsSync(path), `Missing ${label}: ${path}`);
  const st = lstatSync(path);
  requireValid(st.isFile(), `Not a regular file (${label}): ${path}`);
  requireValid(st.size > 0, `Empty file (${label}): ${path}`);
  requireValid(st.size <= maxBytes, `File too large (${label}): ${st.size} bytes`);
  return readFileSync(path);
}

function assertSafeFilename(name, label) {
  requireValid(
    typeof name === "string" && SAFE_FILENAME_RE.test(name) && !name.includes("..") && !name.startsWith("."),
    `Invalid filename in ${label}: ${String(name)}`,
  );
}

function validateTrustedGitHubURL(rawUrl, expectedPrefix, { exactName = "", suffix = "", label = "url" } = {}) {
  requireValid(typeof rawUrl === "string" && rawUrl.length > 0, `Missing ${label}`);
  let parsed;
  try {
    parsed = new URL(rawUrl);
  } catch {
    throw new Error(`Invalid URL in ${label}: ${rawUrl}`);
  }
  requireValid(parsed.protocol === "https:", `Untrusted scheme in ${label}: ${rawUrl}`);
  requireValid(parsed.origin === "https://github.com", `Untrusted origin in ${label}: ${rawUrl}`);
  requireValid(!parsed.username && !parsed.password && !parsed.search && !parsed.hash, `Disallowed URL parts in ${label}: ${rawUrl}`);
  requireValid(rawUrl === parsed.href, `Non-canonical URL in ${label}: ${rawUrl}`);
  requireValid(parsed.pathname.startsWith(expectedPrefix), `Untrusted path in ${label}: ${rawUrl}`);
  const filename = parsed.pathname.slice(expectedPrefix.length);
  requireValid(!filename.includes("/"), `Nested path in ${label}: ${rawUrl}`);
  assertSafeFilename(filename, label);
  if (exactName) {
    requireValid(filename === exactName, `Unexpected asset name in ${label}: got ${filename}, want ${exactName}`);
  }
  if (suffix) {
    requireValid(filename.endsWith(suffix), `Unexpected asset extension in ${label}: ${filename}`);
  }
}

function validateManifestNotesAndChangelog(manifest, repo, label) {
  if (manifest.notes !== undefined) {
    requireValid(typeof manifest.notes === "string", `Invalid notes in ${label}`);
  }
  if (manifest.date !== undefined) {
    requireValid(isTimestamp(manifest.date), `Invalid RFC3339 date in ${label}`);
  }
  if (manifest.changelog !== undefined) {
    if (typeof manifest.changelog === "string") {
      let parsed;
      try {
        parsed = new URL(manifest.changelog);
      } catch {
        throw new Error(`Invalid changelog URL in ${label}`);
      }
      requireValid(
        parsed.protocol === "https:" && parsed.origin === "https://github.com"
          && parsed.pathname.startsWith(`/${repo}/`) && !parsed.username && !parsed.password,
        `Untrusted changelog URL in ${label}: ${manifest.changelog}`,
      );
    } else if (Array.isArray(manifest.changelog)) {
      for (const entry of manifest.changelog) {
        requireValid(
          isPlainObject(entry) && typeof entry.version === "string" && typeof entry.notes === "string",
          `Invalid changelog entry in ${label}`,
        );
      }
    } else {
      throw new Error(`Invalid changelog field in ${label}`);
    }
  }
}

function validateReleaseManifest(rawManifest, { repo, tag, versionNoV, target }) {
  const label = `update-${target}.json`;
  requireValid(isPlainObject(rawManifest), `${label} must be a JSON object`);
  requireValid(rawManifest.version === versionNoV, `${label} version mismatch: got ${rawManifest.version}, want ${versionNoV}`);
  requireValid(
    Number.isSafeInteger(rawManifest.size) && rawManifest.size > 0 && rawManifest.size <= MAX_ARCHIVE_BYTES,
    `${label} size invalid`,
  );
  const expectedArchive = `amdl-desktop-${versionNoV}-${target}.tar.gz`;
  const tagPrefix = `/${repo}/releases/download/${tag}/`;
  validateTrustedGitHubURL(rawManifest.url, tagPrefix, { exactName: expectedArchive, label: `${label}.url` });
  decodeStrictBase64(rawManifest.signature, `${label}.signature`, 64);
  decodeStrictBase64(rawManifest.signature2, `${label}.signature2`, 64);
  validatePostQuantumSignatures(rawManifest.signatures, `${label}.signatures`);
  validateManifestNotesAndChangelog(rawManifest, repo, label);

  if (rawManifest.deltas !== undefined) {
    requireValid(Array.isArray(rawManifest.deltas), `${label}.deltas must be an array`);
    for (const d of rawManifest.deltas) {
      requireValid(isPlainObject(d), `Invalid delta entry in ${label}`);
      requireValid(typeof d.from === "string" && SEMVER_NO_V_RE.test(d.from), `Invalid delta.from in ${label}`);
      requireValid(Number.isSafeInteger(d.size) && d.size > 0 && d.size <= MAX_ARCHIVE_BYTES, `Invalid delta.size in ${label}`);
      validateTrustedGitHubURL(d.url, tagPrefix, { suffix: ".delta", label: `${label}.deltas.url` });
      decodeStrictBase64(d.signature, `${label}.deltas.signature`, 64);
      decodeStrictBase64(d.signature2, `${label}.deltas.signature2`, 64);
      validatePostQuantumSignatures(d.signatures, `${label}.deltas.signatures`);
    }
  }

  if (rawManifest.appImage !== undefined) {
    const img = rawManifest.appImage;
    requireValid(isPlainObject(img), `Invalid appImage in ${label}`);
    requireValid(Number.isSafeInteger(img.size) && img.size > 0 && img.size <= MAX_ARCHIVE_BYTES, `Invalid appImage.size in ${label}`);
    validateTrustedGitHubURL(img.url, tagPrefix, { label: `${label}.appImage.url` });
    decodeStrictBase64(img.signature, `${label}.appImage.signature`, 64);
    decodeStrictBase64(img.signature2, `${label}.appImage.signature2`, 64);
    validatePostQuantumSignatures(img.signatures, `${label}.appImage.signatures`);
  }

  if (rawManifest.previous !== undefined) {
    requireValid(Array.isArray(rawManifest.previous), `${label}.previous must be an array`);
    const prevPathRe = new RegExp(
      `^/${escapeRegExp(repo)}/releases/download/v(?:0|[1-9]\\d*)\\.(?:0|[1-9]\\d*)\\.(?:0|[1-9]\\d*)(?:-[0-9A-Za-z.-]+)?/([A-Za-z0-9._-]+\\.tar\\.gz)$`,
    );
    for (const prev of rawManifest.previous) {
      requireValid(isPlainObject(prev), `Invalid previous entry in ${label}`);
      requireValid(typeof prev.version === "string" && SEMVER_NO_V_RE.test(prev.version), `Invalid previous.version in ${label}`);
      requireValid(Number.isSafeInteger(prev.size) && prev.size > 0 && prev.size <= MAX_ARCHIVE_BYTES, `Invalid previous.size in ${label}`);
      let parsed;
      try {
        parsed = new URL(prev.url);
      } catch {
        throw new Error(`Invalid previous.url in ${label}`);
      }
      requireValid(
        parsed.protocol === "https:" && parsed.origin === "https://github.com"
          && !parsed.username && !parsed.password && !parsed.search && !parsed.hash
          && prev.url === parsed.href && prevPathRe.test(parsed.pathname) && !parsed.pathname.includes(".."),
        `Untrusted previous.url in ${label}: ${prev.url}`,
      );
      decodeStrictBase64(prev.signature, `${label}.previous.signature`, 64);
      if (prev.signature2 !== undefined) {
        decodeStrictBase64(prev.signature2, `${label}.previous.signature2`, 64);
      }
    }
  }

  const serialized = JSON.stringify(rawManifest);
  requireValid(Buffer.byteLength(serialized, "utf8") <= MAX_MANIFEST_BYTES, `${label} exceeds ${MAX_MANIFEST_BYTES} bytes`);
  return rawManifest;
}

function loadAndValidateStagedMain({ stagedDir, versionNoV, sha, publicKey }) {
  const artifacts = new Map();
  for (const { target, stageDir } of DESKTOP_TARGETS) {
    const archiveName = `amdl-desktop-${versionNoV}-${target}.tar.gz`;
    const archivePath = join(stagedDir, stageDir, "packages", archiveName);
    const manifestPath = join(stagedDir, stageDir, "manifests", `update-${target}.json`);

    const archiveBytes = readRegularFile(archivePath, `${target} archive`, MAX_ARCHIVE_BYTES);
    requireValid(
      archiveBytes.length >= 2 && archiveBytes[0] === 0x1f && archiveBytes[1] === 0x8b,
      `${target} archive is not a gzip file: ${archivePath}`,
    );

    const manifestRaw = readRegularFile(manifestPath, `${target} manifest`, MAX_MANIFEST_BYTES);
    let manifest;
    try {
      manifest = JSON.parse(manifestRaw.toString("utf8"));
    } catch (err) {
      throw new Error(`Invalid JSON in ${target} manifest: ${err.message}`);
    }
    requireValid(isPlainObject(manifest), `${target} manifest must be a JSON object`);
    requireValid(
      manifest.version === versionNoV,
      `${target} manifest version mismatch: got ${manifest.version}, want ${versionNoV}`,
    );
    requireValid(
      Number.isSafeInteger(manifest.size) && manifest.size === archiveBytes.length,
      `${target} manifest size mismatch: got ${manifest.size}, want ${archiveBytes.length}`,
    );

    // Ensure the manifest's original URL names this exact archive & target.
    requireValid(typeof manifest.url === "string" && manifest.url.length > 0, `${target} manifest missing url`);
    let origUrl;
    try {
      origUrl = new URL(manifest.url);
    } catch {
      throw new Error(`Invalid url in ${target} manifest: ${manifest.url}`);
    }
    requireValid(
      origUrl.protocol === "https:" && !origUrl.username && !origUrl.password && !origUrl.search && !origUrl.hash,
      `Invalid url in ${target} manifest: ${manifest.url}`,
    );
    const origFilename = origUrl.pathname.split("/").pop();
    requireValid(
      origFilename === archiveName,
      `${target} manifest url filename mismatch: got ${origFilename}, want ${archiveName}`,
    );

    const sig1 = decodeStrictBase64(manifest.signature, `${target} manifest.signature`, 64);
    const sig2 = decodeStrictBase64(manifest.signature2, `${target} manifest.signature2`, 64);
    validatePostQuantumSignatures(manifest.signatures, `${target} manifest.signatures`);
    if (manifest.date !== undefined) {
      requireValid(isTimestamp(manifest.date), `Invalid RFC3339 date in ${target} manifest`);
    }

    if (publicKey) {
      const digest = createHash("sha256").update(archiveBytes).digest();
      const statement = Buffer.from(
        `mygo-update-file-2\napp ${APP_IDENTIFIER}\nkind archive\ntarget ${target}\nversion ${versionNoV}\nfrom \nsha256 ${digest.toString("hex")}\n`,
      );
      requireValid(
        cryptoVerify(null, digest, publicKey, sig1),
        `${target} manifest Ed25519 signature verification failed`,
      );
      requireValid(
        cryptoVerify(null, statement, publicKey, sig2),
        `${target} manifest Ed25519 signature2 verification failed (target/version/digest mismatch)`,
      );
    }

    const r2Key = `desktop/builds/${sha}/${archiveName}`;
    const publicUrl = `${DESKTOP_ORIGIN}/updates/desktop/builds/${sha}/${archiveName}`;
    artifacts.set(target, {
      target,
      archiveName,
      archivePath,
      r2Key,
      publicUrl,
      manifest,
    });
  }
  return artifacts;
}

async function fetchReleaseManifests({ repo, tag, versionNoV, spawn, fetchFn }) {
  const temp = mkdtempSync(join(tmpdir(), "amdl-desktop-rel-"));
  try {
    const patterns = DESKTOP_TARGETS.flatMap(({ target }) => ["--pattern", `update-${target}.json`]);
    const ghRes = spawn(
      "gh",
      ["release", "download", tag, "--repo", repo, ...patterns, "--dir", temp, "--clobber"],
      { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], maxBuffer: 16 << 20 },
    );
    const manifests = {};
    if (ghRes.error && ghRes.error.code === "ENOENT") {
      // Fallback to direct public GitHub Release HTTPS fetch when gh is absent.
      for (const { target } of DESKTOP_TARGETS) {
        const url = `https://github.com/${repo}/releases/download/${encodeURIComponent(tag)}/update-${target}.json`;
        const res = await fetchFn(url, { headers: { Accept: "application/json", "User-Agent": "amdl-desktop-publish" } });
        requireValid(res.ok, `Failed to fetch ${url}: HTTP ${res.status}`);
        const text = await res.text();
        requireValid(Buffer.byteLength(text, "utf8") <= MAX_MANIFEST_BYTES, `update-${target}.json exceeds ${MAX_MANIFEST_BYTES} bytes`);
        let parsed;
        try {
          parsed = JSON.parse(text);
        } catch (err) {
          throw new Error(`Invalid JSON in update-${target}.json: ${err.message}`);
        }
        manifests[target] = validateReleaseManifest(parsed, { repo, tag, versionNoV, target });
      }
      return manifests;
    }
    if (ghRes.error) throw ghRes.error;
    requireValid(
      ghRes.status === 0,
      `gh release download ${tag} failed: ${ghRes.stderr || ghRes.signal || ghRes.status}`,
    );

    for (const { target } of DESKTOP_TARGETS) {
      const file = join(temp, `update-${target}.json`);
      const raw = readRegularFile(file, `release manifest update-${target}.json`, MAX_MANIFEST_BYTES);
      let parsed;
      try {
        parsed = JSON.parse(raw.toString("utf8"));
      } catch (err) {
        throw new Error(`Invalid JSON in update-${target}.json: ${err.message}`);
      }
      manifests[target] = validateReleaseManifest(parsed, { repo, tag, versionNoV, target });
    }
    return manifests;
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }
}

function execGit(spawn, cwd, args) {
  const res = spawn("git", args, { cwd, encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], maxBuffer: 8 << 20 });
  if (res.error) throw res.error;
  return res;
}

function readGitCommitDate(spawn, cwd, sha, fallbackDate) {
  const res = execGit(spawn, cwd, ["show", "-s", "--format=%cI", sha]);
  if (res.status === 0) {
    const text = (res.stdout || "").trim();
    if (isTimestamp(text)) return text;
  }
  return fallbackDate.toISOString();
}

function readGitFirstParentRevision(spawn, cwd, sha) {
  const res = execGit(spawn, cwd, ["rev-list", "--count", "--first-parent", sha]);
  if (res.status === 0) {
    const n = Number.parseInt((res.stdout || "").trim(), 10);
    if (Number.isSafeInteger(n) && n > 0) return n;
  }
  return 0;
}

function parseMainSequence(version) {
  const v = version.startsWith("v") ? version : `v${version}`;
  const match = MAIN_VERSION_RE.exec(v);
  if (!match) return 0;
  const seq = Number.parseInt(match[5], 10);
  return Number.isSafeInteger(seq) && seq > 0 ? seq : 0;
}

function generateCommitNotes({ spawn, cwd, sha, prevSha, repo }) {
  // The publisher has already checked that prevSha is an ancestor.
  const hasRange = prevSha && prevSha !== sha;
  let lines = [];
  if (hasRange) {
    const range = `${prevSha}..${sha}`;
    let log = execGit(spawn, cwd, ["log", "--no-merges", "--format=%h\t%s", range]);
    lines = log.status === 0 ? log.stdout.split(/\r?\n/).filter(Boolean) : [];
    if (lines.length === 0) {
      log = execGit(spawn, cwd, ["log", "--first-parent", "--format=%h\t%s", range]);
      lines = log.status === 0 ? log.stdout.split(/\r?\n/).filter(Boolean) : [];
    }
  } else {
    let log = execGit(spawn, cwd, ["log", "--no-merges", "-n", "1", "--format=%h\t%s", sha]);
    lines = log.status === 0 ? log.stdout.split(/\r?\n/).filter(Boolean) : [];
    if (lines.length === 0) {
      log = execGit(spawn, cwd, ["log", "-n", "1", "--format=%h\t%s", sha]);
      lines = log.status === 0 ? log.stdout.split(/\r?\n/).filter(Boolean) : [];
    }
  }

  const shown = lines.slice(0, MAX_NOTE_COMMITS).map(line => {
    const tab = line.indexOf("\t");
    if (tab === -1) return `- ${line.trim()}`;
    const short = line.slice(0, tab).trim();
    const subject = line.slice(tab + 1).trim();
    return `- \`${short}\` ${subject}`;
  });
  if (lines.length > MAX_NOTE_COMMITS) {
    shown.push(`- ... and ${lines.length - MAX_NOTE_COMMITS} more commits`);
  }
  if (hasRange && repo) {
    if (shown.length > 0) shown.push("");
    shown.push(`[Full Changelog](https://github.com/${repo}/compare/${prevSha.slice(0, 8)}...${sha.slice(0, 8)})`);
  }
  return shown.join("\n").trim();
}

export function desktopManifestPurgeURLs() {
  const urls = [];
  for (const { target } of DESKTOP_TARGETS) {
    urls.push(`${DESKTOP_ORIGIN}/updates/desktop/main/update-${target}.json`);
    urls.push(`${DESKTOP_ORIGIN}/_desktop/main/update-${target}.json`);
  }
  return urls;
}

export function desktopArchivePurgeURLs(files) {
  const urls = [];
  for (const key of files) {
    const match = DESKTOP_ARCHIVE_KEY_RE.exec(key);
    if (!match) continue;
    const rel = key.slice("desktop/".length);
    urls.push(`${DESKTOP_ORIGIN}/updates/desktop/${rel}`);
    urls.push(`${DESKTOP_ORIGIN}/_desktop/${rel}`);
  }
  return urls;
}

function validateDesktopIndex(index) {
  requireValid(isPlainObject(index) && index.schema === 1 && Array.isArray(index.builds), "Invalid desktop index");
  if (index.current !== null && index.current !== undefined) {
    const cur = index.current;
    requireValid(isPlainObject(cur), "Invalid desktop index current entry");
    requireValid(typeof cur.version === "string" && SEMVER_NO_V_RE.test(cur.version), "Invalid current.version");
    requireValid(typeof cur.sha === "string" && SHA40_RE.test(cur.sha), "Invalid current.sha");
    requireValid(cur.kind === "main" || cur.kind === "release", "Invalid current.kind");
    requireValid(isTimestamp(cur.publishedAt), "Invalid current.publishedAt");
    requireValid(isPlainObject(cur.manifests), "Invalid current.manifests");
    for (const { target } of DESKTOP_TARGETS) {
      const m = cur.manifests[target];
      requireValid(
        isPlainObject(m) && typeof m.version === "string" && typeof m.url === "string"
          && Number.isSafeInteger(m.size) && m.size > 0
          && typeof m.signature === "string" && typeof m.signature2 === "string",
        `Invalid current.manifests.${target}`,
      );
    }
  }
  for (const b of index.builds) {
    requireValid(
      isPlainObject(b)
        && typeof b.version === "string" && SEMVER_NO_V_RE.test(b.version)
        && typeof b.sha === "string" && SHA40_RE.test(b.sha)
        && isTimestamp(b.publishedAt)
        && (b.retiredAt === undefined || isTimestamp(b.retiredAt))
        && Array.isArray(b.files) && b.files.length > 0
        && b.files.every(f => typeof f === "string" && DESKTOP_ARCHIVE_KEY_RE.test(f)),
      "Invalid desktop index build entry",
    );
  }
  return index;
}

function readDesktopIndex(spawn, bucket) {
  const raw = r2(spawn, bucket, "get", DESKTOP_INDEX_KEY);
  if (raw === null) return { schema: 1, current: null, builds: [] };
  let parsed;
  try {
    parsed = JSON.parse(raw);
  } catch {
    throw new Error("Invalid desktop index JSON");
  }
  return validateDesktopIndex(parsed);
}

function writeDesktopIndex(spawn, bucket, index) {
  const temp = mkdtempSync(join(tmpdir(), "amdl-desktop-idx-"));
  try {
    const file = join(temp, "index.json");
    writeFileSync(file, JSON.stringify(index));
    r2(spawn, bucket, "put", DESKTOP_INDEX_KEY, file);
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }
}

function samePublishedArtifacts(existingManifests, incomingManifests) {
  for (const { target } of DESKTOP_TARGETS) {
    const a = existingManifests?.[target];
    const b = incomingManifests?.[target];
    if (!a || !b) return false;
    if (a.version !== b.version || a.url !== b.url || a.size !== b.size
      || a.signature !== b.signature || a.signature2 !== b.signature2) {
      return false;
    }
  }
  return true;
}

function collectActiveProtectedKeys(index) {
  const protectedKeys = new Set();
  const cur = index.current;
  if (cur && isPlainObject(cur.manifests)) {
    for (const { target } of DESKTOP_TARGETS) {
      const m = cur.manifests[target];
      const prefix = `${DESKTOP_ORIGIN}/updates/desktop/`;
      if (typeof m?.url === "string" && m.url.startsWith(prefix)) {
        protectedKeys.add(`desktop/${m.url.slice(prefix.length)}`);
      }
    }
  }
  return protectedKeys;
}

function isBuildActive(build, current) {
  if (!build.retiredAt) return true;
  if (current && build.sha === current.sha && build.version === current.version) return true;
  return false;
}

function pruneExpiredBuilds(index, { spawn, instance, now, apply = true }) {
  const nowMs = now.getTime();
  const isExpired = b => !isBuildActive(b, index.current) && nowMs - Date.parse(b.retiredAt) >= RETENTION_MS;
  const expired = index.builds.filter(isExpired);
  if (!expired.length || !apply) {
    return {
      deletedVersions: expired.map(b => b.version),
      deletedFiles: expired.flatMap(b => b.files),
    };
  }

  const kept = index.builds.filter(b => !isExpired(b));
  const protectedKeys = collectActiveProtectedKeys(index);
  for (const b of kept) {
    for (const key of b.files) protectedKeys.add(key);
  }

  const deletedFiles = [];
  for (const b of expired) {
    for (const key of b.files) {
      requireValid(DESKTOP_ARCHIVE_KEY_RE.test(key), `Refusing to delete unexpected R2 key: ${key}`);
      if (protectedKeys.has(key)) continue;
      r2(spawn, instance.bucket, "delete", key);
      deletedFiles.push(key);
    }
  }

  // Leave the tombstones available for a retry until cache purging also succeeds.
  purgeCache(spawn, desktopArchivePurgeURLs(deletedFiles), instance.zone);
  index.builds = kept;
  writeDesktopIndex(spawn, instance.bucket, index);
  return {
    deletedVersions: expired.map(b => b.version),
    deletedFiles,
  };
}

export async function publishDesktop({
  env = process.env,
  cwd = process.cwd(),
  stagedDir,
  instance: instanceOverride,
  profile = "demo",
  configPath = "",
  spawn = spawnSync,
  fetchFn = fetch,
  now = new Date(),
} = {}) {
  const isRelease = validateReleaseFlag(env.RELEASE);
  const sha = typeof env.GITHUB_SHA === "string" ? env.GITHUB_SHA.trim() : "";
  const version = typeof env.VERSION === "string" ? env.VERSION.trim() : "";
  const repoRaw = typeof env.GITHUB_REPOSITORY === "string" && env.GITHUB_REPOSITORY.trim()
    ? env.GITHUB_REPOSITORY.trim()
    : (isRelease ? "" : DEFAULT_REPO);
  requireValid(REPO_RE.test(repoRaw), `Invalid GITHUB_REPOSITORY: ${String(repoRaw)}`);

  const parsedVersion = isRelease
    ? validateReleaseTag(version, sha)
    : validateMainVersion(version, sha);

  const instance = instanceOverride || loadInstanceConfig({ profile, configPath });
  requireValid(Boolean(instance.bucket), "Instance config requires bucket for desktop R2 publishing");

  const publicKey = isRelease ? null : parsePublicKeyEnv(env.MYGO_UPDATER_PUBLIC_KEY);
  let stagedArtifacts = null;
  let releaseManifests = null;

  // Validate all local or remote release inputs BEFORE touching R2.
  if (isRelease) {
    releaseManifests = await fetchReleaseManifests({
      repo: repoRaw,
      tag: parsedVersion.tag,
      versionNoV: parsedVersion.versionNoV,
      spawn,
      fetchFn,
    });
  } else {
    const resolvedStagedDir = stagedDir || resolve(cwd, "staged");
    stagedArtifacts = loadAndValidateStagedMain({
      stagedDir: resolvedStagedDir,
      versionNoV: parsedVersion.versionNoV,
      sha,
      publicKey,
    });
  }

  const index = readDesktopIndex(spawn, instance.bucket);
  const current = index.current;
  const kind = isRelease ? "release" : "main";
  const nowISO = now.toISOString();
  const commitDate = readGitCommitDate(spawn, cwd, sha, now);
  const commitRevision = readGitFirstParentRevision(spawn, cwd, sha);

  const buildManifestMap = notes => {
    if (isRelease) return releaseManifests;
    // MyGo merges these notes for upgrades spanning multiple versions. Retain
    // the same breaking-change and manual-install policy as the release feed.
    const history = loadReleaseHistory(version, join(cwd, ".github", "release-notes"));
    const out = {};
    for (const { target } of DESKTOP_TARGETS) {
      const art = stagedArtifacts.get(target);
      const next = { ...art.manifest };
      delete next.deltas;
      delete next.previous;
      delete next.appImage;
      next.url = art.publicUrl;
      if (!next.date) next.date = commitDate;
      out[target] = injectNotesIntoManifestObject(next, notes, history, {
        revision: commitRevision || parseMainSequence(parsedVersion.versionNoV),
        commit: sha,
      });
    }
    return out;
  };

  if (current) {
    const cmp = compareSemver(parsedVersion.versionNoV, current.version);
    // A delayed release can have a higher version than a newer snapshot
    // built before its tag was public. Advancing requires BOTH orders.
    let behind = cmp < 0;
    if ((cmp > 0 || (!isRelease && cmp < 0)) && current.sha !== sha) {
      const check = execGit(spawn, cwd, ["merge-base", "--is-ancestor", current.sha, sha]);
      requireValid(check.status === 0 || check.status === 1,
        `Cannot verify Main ancestry for ${current.sha}..${sha}. Check out the full history.`);
      if (check.status === 0 && cmp < 0) {
        // A release became public while this descendant was being signed.
        // Rebuild both packages against the observed floor. Never relabel a
        // signed archive or advance the index to a lower version.
        const seq = MAIN_VERSION_RE.exec(version)[5];
        const floor = "v" + current.version;
        const retry = current.kind === "release"
          ? mainVersion([floor], sha, Number(seq))
          : floor.replace(/main\.\d+\.g[a-f0-9]{8}$/, `main.${seq}.g${sha.slice(0, 8)}`);
        validateMainVersion(retry, sha);
        requireValid(compareSemver(retry, floor) > 0, "Cannot advance Main sequence on this revision");
        return { action: "rebuild", version: retry, sha };
      }
      behind = check.status === 1;
    }
    if (behind) {
      return {
        action: "skipped-stale",
        kind,
        version: parsedVersion.versionNoV,
        sha,
        currentVersion: current.version,
        currentSha: current.sha,
      };
    }
    if (cmp === 0) {
      const candidateManifests = buildManifestMap("");
      const exactSame = current.sha === sha && current.kind === kind
        && samePublishedArtifacts(current.manifests, candidateManifests);
      requireValid(
        exactSame,
        `Desktop version ${parsedVersion.versionNoV} (${sha}) is already published with different archive metadata`,
      );
      // A previous attempt may have committed the index and then failed.
      purgeCache(spawn, desktopManifestPurgeURLs(), instance.zone);
      pruneExpiredBuilds(index, { spawn, instance, now });
      return {
        action: "noop",
        kind,
        version: parsedVersion.versionNoV,
        sha,
      };
    }
  }

  const notes = isRelease
    ? ""
    : generateCommitNotes({ spawn, cwd, sha, prevSha: current?.sha || "", repo: repoRaw });
  const manifests = buildManifestMap(notes);

  // Upload immutable archives FIRST; desktop/main/index.json stays untouched if any upload fails.
  const uploadedKeys = [];
  if (!isRelease) {
    for (const { target } of DESKTOP_TARGETS) {
      const art = stagedArtifacts.get(target);
      r2(spawn, instance.bucket, "put", art.r2Key, art.archivePath);
      uploadedKeys.push(art.r2Key);
    }
  }

  // Retire previously active tracked builds without resetting existing grace windows.
  for (const b of index.builds) {
    if (!b.retiredAt && !(b.sha === sha && b.version === parsedVersion.versionNoV)) {
      b.retiredAt = nowISO;
    }
  }
  if (!isRelease) {
    const existingEntry = index.builds.find(b => b.sha === sha && b.version === parsedVersion.versionNoV);
    if (existingEntry) {
      delete existingEntry.retiredAt;
      existingEntry.files = uploadedKeys;
    } else {
      index.builds.push({
        version: parsedVersion.versionNoV,
        tag: parsedVersion.tag,
        sha,
        commitDate,
        publishedAt: nowISO,
        files: uploadedKeys,
      });
    }
  }

  index.current = {
    version: parsedVersion.versionNoV,
    tag: parsedVersion.tag,
    sha,
    ...(commitRevision > 0 ? { revision: commitRevision } : {}),
    kind,
    commitDate,
    publishedAt: nowISO,
    manifests,
  };

  // Single atomic index switch, followed by active edge cache purge for desktop manifests.
  writeDesktopIndex(spawn, instance.bucket, index);
  purgeCache(spawn, desktopManifestPurgeURLs(), instance.zone);

  // Prune retired builds older than 7 days strictly after the new current is live.
  const pruned = pruneExpiredBuilds(index, { spawn, instance, now, apply: true });

  return {
    action: "published",
    kind,
    version: parsedVersion.versionNoV,
    tag: parsedVersion.tag,
    sha,
    uploadedKeys,
    prunedVersions: pruned.deletedVersions,
  };
}

async function previewDesktopCleanup({
  instance: instanceOverride,
  profile = "demo",
  configPath = "",
  spawn = spawnSync,
  now = new Date(),
} = {}) {
  const instance = instanceOverride || loadInstanceConfig({ profile, configPath });
  requireValid(Boolean(instance.bucket), "Instance config requires bucket for desktop R2 cleanup");
  const index = readDesktopIndex(spawn, instance.bucket);
  const result = pruneExpiredBuilds(index, { spawn, instance, now, apply: false });
  return {
    action: "cleanup",
    apply: false,
    ...result,
  };
}

export async function runDesktopCLI(rawArgs = [], options = {}) {
  let profile = "demo";
  let configPath = "";
  const positionals = [];
  for (let i = 0; i < rawArgs.length; i++) {
    const arg = rawArgs[i];
    if (arg === "--profile") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --profile");
      profile = rawArgs[++i];
    } else if (arg === "--config") {
      requireValid(i + 1 < rawArgs.length, "Missing value for --config");
      configPath = rawArgs[++i];
    } else {
      positionals.push(arg);
    }
  }
  if (positionals.length === 0) {
    return publishDesktop({ ...options, profile, configPath });
  }
  if (positionals[0] === "cleanup" && positionals.length === 1) {
    return previewDesktopCleanup({ ...options, profile, configPath });
  }
  throw new Error(USAGE);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  runDesktopCLI(process.argv.slice(2))
    .then(result => {
      if (result.action === "rebuild") {
        if (!process.env.GITHUB_OUTPUT || process.env.ALLOW_MAIN_REBUILD !== "true") {
          throw new Error(`Release advanced during signing. Rebuild Main as ${result.version}.`);
        }
        appendFileSync(process.env.GITHUB_OUTPUT, `rebuild_version=${result.version}\n`);
      }
      console.log(JSON.stringify(result));
    })
    .catch(err => {
      console.error(err.message);
      process.exitCode = 1;
    });
}
