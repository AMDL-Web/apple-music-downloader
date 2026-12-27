import assert from 'node:assert/strict';
import test from 'node:test';
import { compareSemver } from './inject-manifest-notes.mjs';
import { mainVersion } from './main-version.mjs';

test('Main advances between releases, including two-digit RC numbers and patch rollovers', () => {
  const sha = '560fe9bf3f716754e86d02e66f9d1f2c15f402c6';
  const tags = ['v2.8.1', 'v2.8.2-beta.3', 'v2.8.1-rc.1'];
  const first = mainVersion(tags, sha, 99);
  assert.equal(first, 'v2.8.2-main.99.g560fe9bf');
  assert.ok(compareSemver(first, mainVersion(tags, sha, 100)) < 0);
  assert.ok(compareSemver(first, 'v2.8.2-rc.1') < 0);
  tags.push('v2.8.2-rc.10', 'v2.8.2-rc.9');
  const next = mainVersion(tags, sha, 102);
  assert.ok(compareSemver('v2.8.2-rc.10', next) < 0);
  assert.ok(compareSemver(next, 'v2.8.2-rc.11') < 0);
  tags.push('v2.8.2');
  assert.equal(mainVersion(tags, sha, 104), 'v2.8.3-main.104.g560fe9bf');
  assert.throws(() => mainVersion([], sha, 100), /ancestor/);
});
