// Finds the newest successful release.yml run on main of AMDL-Web/native-lite
// (internal/wrapperhost#NativeLiteRepo), checks its runtime-<commit12> release
// has all three platform archives (darwin-arm64, linux-amd64, windows-amd64)
// with matching GitHub sha256 digests, downloads and hashes each archive, and
// writes native-lite-runtime.json (internal/wrapperhost#NativePin).
//
//   node .github/scripts/native-pin.mjs <out.json>
import { writeFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { sha256Of } from './wrapper-pin.mjs';

const repo = 'AMDL-Web/native-lite';
const branch = 'main';
const api = `https://api.github.com/repos/${repo}`;
export const PLATFORMS = ['darwin-arm64', 'linux-amd64', 'windows-amd64'];

// nativeTagOf is the release tag published for a native-lite commit.
export const nativeTagOf = (run) => `runtime-${run.head_sha.slice(0, 12)}`;

// pickNative extracts a NativePin from a successful main run and its release.
export function pickNative(run, release) {
  if (run?.head_branch !== branch || run?.conclusion !== 'success' || !/^[0-9a-f]{40}$/.test(run?.head_sha ?? '')) {
    throw new Error(`expected a successful release run on ${branch} with a commit`);
  }
  const tag = nativeTagOf(run);
  if (release?.tag_name !== tag) {
    throw new Error(`run ${run.id} has no ${tag} release`);
  }
  const platforms = {};
  for (const key of PLATFORMS) {
    const assetName = `native-runtime-${key}.zip`;
    const a = release.assets?.find((x) => x.name === assetName);
    if (!a) throw new Error(`release ${tag} has no ${assetName}`);
    const digest = /^sha256:([0-9a-f]{64})$/.exec(a.digest ?? '');
    if (!digest) throw new Error(`asset ${assetName} of ${tag} has no sha256 digest`);
    if (!(a.size > 0)) throw new Error(`asset ${assetName} of ${tag} has invalid size`);
    platforms[key] = {
      asset: assetName,
      url: `https://github.com/${repo}/releases/download/${tag}/${assetName}`,
      sha256: digest[1],
      size: a.size,
    };
  }
  return {
    repo,
    tag,
    commit: run.head_sha,
    built_at: release.published_at || release.created_at || '',
    platforms,
  };
}

async function json(url) {
  const headers = { Accept: 'application/vnd.github+json' };
  if (process.env.GH_TOKEN) headers.Authorization = `Bearer ${process.env.GH_TOKEN}`;
  const r = await fetch(url, { headers, signal: AbortSignal.timeout(60_000) });
  if (!r.ok) throw new Error(`${url}: ${r.status}`);
  return r.json();
}

async function newestNativeRelease() {
  const runs = await json(`${api}/actions/workflows/release.yml/runs?branch=${branch}&event=push&status=success&per_page=5`);
  for (const run of runs.workflow_runs ?? []) {
    const tag = nativeTagOf(run);
    try {
      const release = await json(`${api}/releases/tags/${tag}`);
      return { run, release };
    } catch {
      // Skip doc-only pushes that had no release published.
    }
  }
  throw new Error(`no successful release.yml run on ${branch} with a published runtime-* release`);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const out = process.argv[2];
  if (!out) {
    console.error('usage: node .github/scripts/native-pin.mjs <out.json>');
    process.exit(2);
  }
  const { run, release } = await newestNativeRelease();
  const pin = pickNative(run, release);
  for (const [key, plat] of Object.entries(pin.platforms)) {
    const got = await sha256Of(plat.url);
    if (got.sha256 !== plat.sha256 || got.size !== plat.size) {
      throw new Error(`native-lite ${key}: downloaded ${got.size} bytes with sha256 ${got.sha256}, GitHub says ${plat.size} with ${plat.sha256}`);
    }
  }
  writeFileSync(out, JSON.stringify(pin, null, 2) + '\n');
  console.log(`pinned native-lite ${pin.tag} (${Object.keys(pin.platforms).join(', ')})`);
}
