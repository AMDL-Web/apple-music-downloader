// Finds the newest successful release.yml run on main of AMDL-Web/native-lite
// (internal/wrapperhost#NativeLiteRepo) whose published runtime-<commit12>
// release declares protocol_version 2 in its manifest.json asset, verifies
// that manifest.json and all three platform archives (darwin-arm64,
// linux-amd64, windows-amd64) match GitHub's sha256 digests and sizes,
// downloads and hashes each archive, and writes native-lite-runtime-v2.json
// (internal/wrapperhost#NativePin plus protocol_version). When no release with
// the required protocol_version exists yet, it logs a note, leaves the output
// file untouched, and exits 0.
//
//   node .github/scripts/native-pin.mjs <out.json>
import { createHash } from 'node:crypto';
import { writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { sha256Of } from './wrapper-pin.mjs';

const repo = 'AMDL-Web/native-lite';
const branch = 'main';
const api = `https://api.github.com/repos/${repo}`;
const runsPerPage = 15;
export const PLATFORMS = ['darwin-arm64', 'linux-amd64', 'windows-amd64'];
export const REQUIRED_PROTOCOL_VERSION = 2;

// nativeTagOf is the release tag published for a native-lite commit.
export const nativeTagOf = (run) => `runtime-${run.head_sha.slice(0, 12)}`;

// pickNative extracts a protocol-checked NativePin from a successful main run,
// its release, and its parsed manifest.json asset.
export function pickNative(run, release, manifest, requiredProtocolVersion = REQUIRED_PROTOCOL_VERSION) {
  if (run?.head_branch !== branch || run?.conclusion !== 'success' || !/^[0-9a-f]{40}$/.test(run?.head_sha ?? '')) {
    throw new Error(`expected a successful release run on ${branch} with a commit`);
  }
  const tag = nativeTagOf(run);
  if (release?.tag_name !== tag) {
    throw new Error(`run ${run.id} has no ${tag} release`);
  }
  if (!release.assets?.find((x) => x.name === 'manifest.json')) {
    throw new Error(`release ${tag} has no manifest.json`);
  }
  if (!manifest || typeof manifest !== 'object') {
    throw new Error(`release ${tag} has no valid manifest.json`);
  }
  if (manifest.protocol_version !== requiredProtocolVersion) {
    throw new Error(
      `manifest of ${tag} has protocol_version ${manifest.protocol_version}, want ${requiredProtocolVersion}`,
    );
  }
  if (manifest.repo !== undefined && manifest.repo !== repo) {
    throw new Error(`manifest repo ${manifest.repo} does not match ${repo}`);
  }
  if (manifest.tag !== tag) {
    throw new Error(`manifest tag ${manifest.tag} does not match release ${tag}`);
  }
  if (manifest.commit !== run.head_sha) {
    throw new Error(`manifest commit ${manifest.commit} does not match run ${run.head_sha}`);
  }
  if (!manifest.platforms || typeof manifest.platforms !== 'object') {
    throw new Error(`manifest of ${tag} has no platforms`);
  }

  const platforms = {};
  for (const key of PLATFORMS) {
    const assetName = `native-runtime-${key}.zip`;
    const url = `https://github.com/${repo}/releases/download/${tag}/${assetName}`;
    const a = release.assets?.find((x) => x.name === assetName);
    if (!a) throw new Error(`release ${tag} has no ${assetName}`);
    const digest = /^sha256:([0-9a-f]{64})$/.exec(a.digest ?? '');
    if (!digest) throw new Error(`asset ${assetName} of ${tag} has no sha256 digest`);
    if (!(a.size > 0)) throw new Error(`asset ${assetName} of ${tag} has invalid size`);

    const mp = manifest.platforms[key];
    if (!mp || typeof mp !== 'object') {
      throw new Error(`manifest of ${tag} has no platform ${key}`);
    }
    if (mp.sha256 !== digest[1]) {
      throw new Error(`manifest ${key} sha256 ${mp.sha256} does not match release asset ${digest[1]}`);
    }
    if (mp.size !== a.size) {
      throw new Error(`manifest ${key} size ${mp.size} does not match release asset ${a.size}`);
    }
    if (mp.asset !== undefined && mp.asset !== assetName) {
      throw new Error(`manifest ${key} asset ${mp.asset} does not match ${assetName}`);
    }
    if (mp.url !== undefined && mp.url !== url) {
      throw new Error(`manifest ${key} url ${mp.url} does not match ${url}`);
    }
    platforms[key] = {
      asset: assetName,
      url,
      sha256: digest[1],
      size: a.size,
    };
  }
  return {
    repo,
    protocol_version: requiredProtocolVersion,
    tag,
    commit: run.head_sha,
    built_at: release.published_at || release.created_at || manifest.built_at || '',
    platforms,
  };
}

function apiHeaders() {
  const headers = { Accept: 'application/vnd.github+json' };
  if (process.env.GH_TOKEN) headers.Authorization = `Bearer ${process.env.GH_TOKEN}`;
  return headers;
}

async function json(url) {
  const r = await fetch(url, { headers: apiHeaders(), signal: AbortSignal.timeout(60_000) });
  if (!r.ok) throw new Error(`${url}: ${r.status}`);
  return r.json();
}

async function defaultListRuns() {
  const runs = await json(
    `${api}/actions/workflows/release.yml/runs?branch=${branch}&event=push&status=success&per_page=${runsPerPage}`,
  );
  return runs.workflow_runs ?? [];
}

async function defaultGetRelease(tag) {
  const url = `${api}/releases/tags/${tag}`;
  const r = await fetch(url, { headers: apiHeaders(), signal: AbortSignal.timeout(60_000) });
  if (r.status === 404) return null;
  if (!r.ok) throw new Error(`${url}: ${r.status}`);
  return r.json();
}

async function defaultGetManifest(tag, manifestAsset) {
  const url = `https://github.com/${repo}/releases/download/${tag}/manifest.json`;
  const r = await fetch(url, { signal: AbortSignal.timeout(60_000) });
  if (!r.ok) throw new Error(`${url}: ${r.status}`);
  const buf = Buffer.from(await r.arrayBuffer());
  const digest = /^sha256:([0-9a-f]{64})$/.exec(manifestAsset?.digest ?? '');
  if (digest) {
    const gotHash = createHash('sha256').update(buf).digest('hex');
    if (gotHash !== digest[1] || (manifestAsset.size > 0 && buf.length !== manifestAsset.size)) {
      throw new Error(
        `manifest.json of ${tag}: downloaded ${buf.length} bytes with sha256 ${gotHash}, GitHub says ${manifestAsset.size} with ${digest[1]}`,
      );
    }
  }
  return JSON.parse(buf.toString('utf8'));
}

// findNativeRelease scans recent successful release.yml runs on main and
// returns the newest published release whose manifest.json declares
// requiredProtocolVersion, or null when no matching release exists yet.
export async function findNativeRelease({
  requiredProtocolVersion = REQUIRED_PROTOCOL_VERSION,
  listRuns = defaultListRuns,
  getRelease = defaultGetRelease,
  getManifest = defaultGetManifest,
} = {}) {
  const runs = await listRuns();
  for (const run of runs) {
    if (run?.head_branch !== branch || run?.conclusion !== 'success' || !/^[0-9a-f]{40}$/.test(run?.head_sha ?? '')) {
      continue;
    }
    const tag = nativeTagOf(run);
    const release = await getRelease(tag);
    if (!release || release.draft || release.prerelease) continue;
    const manifestAsset = release.assets?.find((x) => x.name === 'manifest.json');
    if (!manifestAsset) continue;
    const manifest = await getManifest(tag, manifestAsset);
    if (manifest?.protocol_version !== requiredProtocolVersion) continue;
    return { run, release, manifest };
  }
  return null;
}

// writeNativePin resolves, verifies, and writes the native-lite pin to out.
// When no release matches requiredProtocolVersion, it logs a note and returns
// null without writing out.
export async function writeNativePin(
  out,
  {
    requiredProtocolVersion = REQUIRED_PROTOCOL_VERSION,
    findRelease = () => findNativeRelease({ requiredProtocolVersion }),
    hashUrl = sha256Of,
    writeFile = writeFileSync,
    log = console.log,
  } = {},
) {
  const found = await findRelease();
  if (!found) {
    log(`no native-lite release with protocol_version ${requiredProtocolVersion} found on ${branch}; skipping ${out}`);
    return null;
  }
  const pin = pickNative(found.run, found.release, found.manifest, requiredProtocolVersion);
  for (const [key, plat] of Object.entries(pin.platforms)) {
    const got = await hashUrl(plat.url);
    if (got.sha256 !== plat.sha256 || got.size !== plat.size) {
      throw new Error(
        `native-lite ${key}: downloaded ${got.size} bytes with sha256 ${got.sha256}, GitHub says ${plat.size} with ${plat.sha256}`,
      );
    }
  }
  writeFile(out, JSON.stringify(pin, null, 2) + '\n');
  log(`pinned native-lite ${pin.tag} (protocol v${pin.protocol_version}: ${Object.keys(pin.platforms).join(', ')})`);
  return pin;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const out = process.argv[2];
  if (!out) {
    console.error('usage: node .github/scripts/native-pin.mjs <out.json>');
    process.exit(2);
  }
  await writeNativePin(out);
}
