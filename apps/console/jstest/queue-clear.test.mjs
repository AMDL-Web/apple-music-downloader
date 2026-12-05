import test from 'node:test';
import assert from 'node:assert/strict';

import { clearCounts, clearMenuItems, clearConfirmCopy, clearResultToast } from '../static/js/lib/queue-clear.js';

test('clearCounts derives queue and history totals without double-counting active items', () => {
  const c = clearCounts({
    summary: { albums: { total: 5 }, playlists: { total: 2 }, pending: { pending: 1, failed: 1 } },
    counts: { done: 3, failed: 2 },
    stations: { completed: 1, failed: 0, cancelled: 1 },
    feed: { queued: 2, running: 1 },
  });
  assert.deepEqual(c, { queued: 2, running: 1, pending: 1, done: 3, failed: 2, history: 7 });
});

test('clearMenuItems shows only non-zero entries and separates Clear all history', () => {
  assert.deepEqual(clearMenuItems({ queued: 0, running: 0, pending: 0, done: 0, failed: 0, history: 0 }), []);

  const items = clearMenuItems({ queued: 2, running: 1, pending: 1, done: 4, failed: 1, history: 6 });
  assert.deepEqual(items, [
    { id: 'completed', label: 'Clear completed (4)' },
    { id: 'failed', label: 'Clear failed (1)' },
    { id: 'queue', label: 'Clear queue (3)' },
    { separator: true },
    { id: 'all', label: 'Clear all history (6)' },
  ]);

  const stopOnly = clearMenuItems({ queued: 0, running: 2, pending: 0, done: 0, failed: 0, history: 0 });
  assert.deepEqual(stopOnly, [{ id: 'stop', label: 'Stop active downloads (2)' }]);
});

test('clearConfirmCopy states files stay on disk', () => {
  for (const kind of ['queue', 'stop', 'completed', 'failed', 'all']) {
    const copy = clearConfirmCopy(kind, 3);
    assert.match(copy.body, /on disk stay|stay on disk/i);
    assert.ok(copy.title.length > 0);
    assert.ok(copy.confirmLabel.length > 0);
  }
});

test('clearResultToast formats queue and history outcomes', () => {
  assert.deepEqual(clearResultToast('queue', { cancelled_runs: 3, removed_pending: 1 }), {
    message: 'Cleared 4 from the queue',
    role: 'success',
  });
  assert.deepEqual(clearResultToast('completed', { removed_records: 2, removed_runs: 1, removed_pending: 0, skipped_active: 0 }), {
    message: 'Cleared 3 records',
    role: 'success',
  });
  assert.deepEqual(clearResultToast('all', { removed_records: 1, removed_runs: 0, removed_pending: 0, skipped_active: 2 }), {
    message: 'Cleared 1 record (2 active skipped)',
    role: 'success',
  });
  assert.deepEqual(clearResultToast('failed', { removed_records: 0, removed_runs: 0, removed_pending: 0, skipped_active: 0 }), {
    message: 'Nothing to clear',
    role: 'neutral',
  });
});
