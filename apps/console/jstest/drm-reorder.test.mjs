import test from 'node:test';
import assert from 'node:assert/strict';
import { createDRMReorderQueue } from '../static/js/lib/drm-reorder.js';

function deferred() {
  let resolve;
  let reject;
  const promise = new Promise((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

test('createDRMReorderQueue serializes rapid reorders, coalesces intermediate edits, and ignores stale responses', async () => {
  const calls = [];
  const applied = [];
  const gates = [deferred(), deferred()];
  let active = 0;
  let maxActive = 0;

  const q = createDRMReorderQueue({
    reorder: async (ids) => {
      const idx = calls.length;
      calls.push(ids.slice());
      active++;
      maxActive = Math.max(maxActive, active);
      try {
        return await gates[idx].promise;
      } finally {
        active--;
      }
    },
    onSnapshot: (snap) => applied.push(snap),
    onError: (err) => {
      throw err;
    },
  });

  // 1st reorder starts immediately and waits on a slow response.
  const run1 = q.enqueue(['k2', 'k1']);
  // Two rapid edits arrive while the 1st request is still in flight.
  q.enqueue(['k3', 'k2']);
  q.enqueue(['k3', 'k1', 'k2']);

  assert.equal(calls.length, 1, 'must not issue overlapping reorder requests');
  assert.deepEqual(calls[0], ['k2', 'k1']);
  assert.equal(q.isBusy(), true);

  // Slow first response completes; stale snapshot must NOT be applied.
  gates[0].resolve({ order: ['k2', 'k1'] });
  await Promise.resolve();
  await Promise.resolve();
  assert.equal(applied.length, 0, 'stale intermediate snapshot must not clobber newer pending order');
  assert.equal(calls.length, 2, 'coalesced latest order must flush after first completes');
  assert.deepEqual(calls[1], ['k3', 'k1', 'k2']);

  gates[1].resolve({ order: ['k3', 'k1', 'k2'] });
  await run1;

  assert.equal(maxActive, 1, 'reorder calls must stay strictly serialized');
  assert.equal(q.isBusy(), false);
  assert.deepEqual(applied, [{ order: ['k3', 'k1', 'k2'] }]);
});

test('createDRMReorderQueue reloads authoritative snapshot on final reorder failure', async () => {
  let errSeen = null;
  let reloaded = 0;
  const q = createDRMReorderQueue({
    reorder: async () => {
      throw new Error('backend write failed');
    },
    onSnapshot: () => {
      assert.fail('must not apply snapshot on failure');
    },
    onError: (err) => {
      errSeen = err.message;
    },
    onReload: async () => {
      reloaded++;
    },
  });

  await q.enqueue(['k2', 'k1']);
  assert.equal(errSeen, 'backend write failed');
  assert.equal(reloaded, 1);
  assert.equal(q.isBusy(), false);
});
