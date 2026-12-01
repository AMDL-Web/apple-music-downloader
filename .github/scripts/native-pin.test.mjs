import assert from 'node:assert/strict';
import { test } from 'node:test';
import { PLATFORMS, nativeTagOf, pickNative } from './native-pin.mjs';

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

const makeRelease = (assets = PLATFORMS.map((k) => makeAsset(k)), tag = nativeTagOf(run)) => ({
  tag_name: tag,
  published_at: '2026-12-01T18:00:00Z',
  assets,
});

test('pickNative extracts all three platform assets with URLs and sha256 digests', () => {
  const pin = pickNative(run, makeRelease());
  assert.equal(pin.repo, 'AMDL-Web/native-lite');
  assert.equal(pin.tag, 'runtime-0ca029267602');
  assert.equal(pin.commit, run.head_sha);
  assert.deepEqual(Object.keys(pin.platforms).sort(), [...PLATFORMS].sort());
  assert.equal(
    pin.platforms['darwin-arm64'].url,
    'https://github.com/AMDL-Web/native-lite/releases/download/runtime-0ca029267602/native-runtime-darwin-arm64.zip',
  );
  assert.equal(pin.platforms['windows-amd64'].sha256, 'a'.repeat(64));
});

test('pickNative refuses missing platforms, missing digests, or mismatched release tags', () => {
  assert.throws(
    () => pickNative(run, makeRelease([makeAsset('darwin-arm64'), makeAsset('linux-amd64')])),
    /has no native-runtime-windows-amd64.zip/,
  );
  assert.throws(
    () => pickNative(run, makeRelease([makeAsset('darwin-arm64', { digest: null }), makeAsset('linux-amd64'), makeAsset('windows-amd64')])),
    /has no sha256 digest/,
  );
  assert.throws(() => pickNative(run, makeRelease(undefined, 'runtime-ffffffffffff')), /no runtime-0ca029267602 release/);
});

for (const over of [{ head_branch: 'feat' }, { conclusion: 'failure' }, { head_sha: 'short' }]) {
  test(`pickNative refuses a run with ${JSON.stringify(over)}`, () => {
    assert.throws(() => pickNative({ ...run, ...over }, makeRelease()), /successful release run on main/);
  });
}
