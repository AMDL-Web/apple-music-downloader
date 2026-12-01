import assert from 'node:assert/strict';
import { existsSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import {
  PLATFORMS,
  REQUIRED_PROTOCOL_VERSION,
  findNativeRelease,
  nativeTagOf,
  pickNative,
  writeNativePin,
} from './native-pin.mjs';

const run = {
  head_branch: 'main',
  conclusion: 'success',
  id: 50001,
  head_sha: '0ca02926760214f4a573fc68a25c1564b77dde63',
};

const makeAsset = (key, over = {}) => ({
  name: `native-runtime-${key}.zip`,
  size: 31_000_000,
  digest: `sha256:${'a'.repeat(64)}`,
  ...over,
});

const makeManifestAsset = (over = {}) => ({
  name: 'manifest.json',
  size: 1124,
  digest: `sha256:${'b'.repeat(64)}`,
  ...over,
});

const makeRelease = (
  assets = [makeManifestAsset(), ...PLATFORMS.map((k) => makeAsset(k))],
  tag = nativeTagOf(run),
  over = {},
) => ({
  tag_name: tag,
  draft: false,
  prerelease: false,
  published_at: '2026-12-01T18:00:00Z',
  assets,
  ...over,
});

const makeManifest = (over = {}, { tag = nativeTagOf(run), commit = run.head_sha } = {}) => ({
  repo: 'AMDL-Web/native-lite',
  protocol_version: REQUIRED_PROTOCOL_VERSION,
  tag,
  commit,
  built_at: '2026-12-01T18:00:00Z',
  platforms: Object.fromEntries(
    PLATFORMS.map((key) => [
      key,
      {
        asset: `native-runtime-${key}.zip`,
        url: `https://github.com/AMDL-Web/native-lite/releases/download/${tag}/native-runtime-${key}.zip`,
        sha256: 'a'.repeat(64),
        size: 31_000_000,
      },
    ]),
  ),
  ...over,
});

test('pickNative extracts a verified protocol v2 pin across all three platforms', () => {
  const pin = pickNative(run, makeRelease(), makeManifest());
  assert.equal(pin.repo, 'AMDL-Web/native-lite');
  assert.equal(pin.protocol_version, 2);
  assert.equal(pin.tag, 'runtime-0ca029267602');
  assert.equal(pin.commit, run.head_sha);
  assert.deepEqual(Object.keys(pin.platforms).sort(), [...PLATFORMS].sort());
  assert.equal(
    pin.platforms['darwin-arm64'].url,
    'https://github.com/AMDL-Web/native-lite/releases/download/runtime-0ca029267602/native-runtime-darwin-arm64.zip',
  );
  assert.equal(pin.platforms['windows-amd64'].sha256, 'a'.repeat(64));
  assert.equal(pin.platforms['linux-amd64'].size, 31_000_000);
});

test('pickNative refuses missing or non-2 protocol_version and missing manifest.json asset', () => {
  for (const pv of [undefined, null, 1, 3, '2']) {
    assert.throws(
      () => pickNative(run, makeRelease(), makeManifest({ protocol_version: pv })),
      /protocol_version/,
    );
  }
  assert.throws(
    () => pickNative(run, makeRelease(PLATFORMS.map((k) => makeAsset(k))), makeManifest()),
    /has no manifest\.json/,
  );
  assert.throws(() => pickNative(run, makeRelease(), null), /no valid manifest\.json/);
});

test('pickNative refuses manifest tag, commit, repo, platform, digest, or size mismatches', () => {
  assert.throws(
    () => pickNative(run, makeRelease(), makeManifest({ tag: 'runtime-ffffffffffff' })),
    /manifest tag .* does not match release/,
  );
  assert.throws(
    () => pickNative(run, makeRelease(), makeManifest({ commit: 'f'.repeat(40) })),
    /manifest commit .* does not match run/,
  );
  assert.throws(
    () => pickNative(run, makeRelease(), makeManifest({ repo: 'other/native-lite' })),
    /manifest repo .* does not match/,
  );

  const missingPlatform = makeManifest();
  delete missingPlatform.platforms['linux-amd64'];
  assert.throws(() => pickNative(run, makeRelease(), missingPlatform), /has no platform linux-amd64/);

  const badSha = makeManifest();
  badSha.platforms['darwin-arm64'].sha256 = 'c'.repeat(64);
  assert.throws(() => pickNative(run, makeRelease(), badSha), /manifest darwin-arm64 sha256 .* does not match/);

  const badSize = makeManifest();
  badSize.platforms['windows-amd64'].size = 12345;
  assert.throws(() => pickNative(run, makeRelease(), badSize), /manifest windows-amd64 size .* does not match/);

  const badAssetName = makeManifest();
  badAssetName.platforms['linux-amd64'].asset = 'wrong.zip';
  assert.throws(() => pickNative(run, makeRelease(), badAssetName), /manifest linux-amd64 asset .* does not match/);

  const badUrl = makeManifest();
  badUrl.platforms['linux-amd64'].url = 'https://example.invalid/wrong.zip';
  assert.throws(() => pickNative(run, makeRelease(), badUrl), /manifest linux-amd64 url .* does not match/);
});

test('pickNative refuses missing platforms, missing digests, or mismatched release tags', () => {
  assert.throws(
    () => pickNative(run, makeRelease([makeManifestAsset(), makeAsset('darwin-arm64'), makeAsset('linux-amd64')]), makeManifest()),
    /has no native-runtime-windows-amd64.zip/,
  );
  assert.throws(
    () =>
      pickNative(
        run,
        makeRelease([makeManifestAsset(), makeAsset('darwin-arm64', { digest: null }), makeAsset('linux-amd64'), makeAsset('windows-amd64')]),
        makeManifest(),
      ),
    /has no sha256 digest/,
  );
  assert.throws(
    () => pickNative(run, makeRelease(undefined, 'runtime-ffffffffffff'), makeManifest()),
    /no runtime-0ca029267602 release/,
  );
});

for (const over of [{ head_branch: 'feat' }, { conclusion: 'failure' }, { head_sha: 'short' }]) {
  test(`pickNative refuses a run with ${JSON.stringify(over)}`, () => {
    assert.throws(() => pickNative({ ...run, ...over }, makeRelease(), makeManifest()), /successful release run on main/);
  });
}

test('findNativeRelease skips missing releases, drafts, v1 releases, and picks the newest v2 release', async () => {
  const docRun = { ...run, id: 50004, head_sha: '4'.repeat(40) };
  const draftRun = { ...run, id: 50003, head_sha: '3'.repeat(40) };
  const v1Run = { ...run, id: 50002, head_sha: '2'.repeat(40) };
  const v2Run = { ...run, id: 50001, head_sha: '1'.repeat(40) };

  const releases = new Map([
    [nativeTagOf(draftRun), makeRelease(undefined, nativeTagOf(draftRun), { draft: true })],
    [nativeTagOf(v1Run), makeRelease(undefined, nativeTagOf(v1Run))],
    [nativeTagOf(v2Run), makeRelease(undefined, nativeTagOf(v2Run))],
  ]);
  const manifests = new Map([
    [nativeTagOf(v1Run), makeManifest({ protocol_version: undefined }, { tag: nativeTagOf(v1Run), commit: v1Run.head_sha })],
    [nativeTagOf(v2Run), makeManifest({}, { tag: nativeTagOf(v2Run), commit: v2Run.head_sha })],
  ]);

  const found = await findNativeRelease({
    listRuns: async () => [docRun, draftRun, v1Run, v2Run],
    getRelease: async (tag) => releases.get(tag) ?? null,
    getManifest: async (tag) => manifests.get(tag),
  });
  assert.ok(found);
  assert.equal(found.run.id, v2Run.id);
  assert.equal(found.manifest.protocol_version, 2);
});

test('writeNativePin skips writing output file cleanly when no protocol v2 release exists', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'native-pin-test-'));
  try {
    const out = join(dir, 'native-lite-runtime-v2.json');
    const logs = [];
    const v1Run = { ...run, id: 50002, head_sha: '2'.repeat(40) };
    const pin = await writeNativePin(out, {
      findRelease: () =>
        findNativeRelease({
          listRuns: async () => [v1Run],
          getRelease: async (tag) => makeRelease(undefined, tag),
          getManifest: async (tag) => makeManifest({ protocol_version: 1 }, { tag, commit: v1Run.head_sha }),
        }),
      hashUrl: async () => {
        throw new Error('should not download archives when no v2 release exists');
      },
      log: (msg) => logs.push(msg),
    });
    assert.equal(pin, null);
    assert.equal(existsSync(out), false);
    assert.match(logs[0], /no native-lite release with protocol_version 2/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('writeNativePin verifies downloaded archives and writes protocol v2 pin JSON', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'native-pin-test-'));
  try {
    const out = join(dir, 'native-lite-runtime-v2.json');
    const logs = [];
    const pin = await writeNativePin(out, {
      findRelease: async () => ({ run, release: makeRelease(), manifest: makeManifest() }),
      hashUrl: async () => ({ sha256: 'a'.repeat(64), size: 31_000_000 }),
      log: (msg) => logs.push(msg),
    });
    assert.equal(pin.protocol_version, 2);
    assert.equal(existsSync(out), true);
    const written = JSON.parse(readFileSync(out, 'utf8'));
    assert.deepEqual(written, pin);
    assert.match(logs[0], /pinned native-lite runtime-0ca029267602 \(protocol v2:/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
