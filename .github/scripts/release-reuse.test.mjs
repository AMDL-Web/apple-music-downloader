import assert from 'node:assert/strict';
import test from 'node:test';
import { planRelease, requireRelease } from './resolve-release-gates.mjs';

test('a manual release waits for the full push gate on the same revision instead of duplicating it', () => {
  const opts = { sha: 'a'.repeat(40), prerelease: true, mode: 'auto' };
  assert.equal(planRelease({ state: 'pending' }, opts), false);
  assert.throws(() => requireRelease({ state: 'pending' }, opts));
  assert.doesNotThrow(() => requireRelease({ state: 'full' }, opts));
  assert.equal(planRelease({ state: 'light' }, opts), true);
  assert.throws(() => requireRelease({ state: 'failed' }, opts));
});
