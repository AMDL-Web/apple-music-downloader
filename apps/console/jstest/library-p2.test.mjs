import test from 'node:test';
import assert from 'node:assert/strict';

import {
  isCheckRunning,
  diskCheckView,
  appleBulkButtonLabel,
  appleBulkTitle,
  appleKindCount,
  appleBulkToast,
} from '../static/js/lib/library-actions.js';

test('diskCheckView reflects running, aborted, missing, and verified states', () => {
  const running = diskCheckView({ check: { id: 1, checked: 14 }, missingCount: 0 });
  assert.equal(isCheckRunning({ id: 1, checked: 14 }), true);
  assert.equal(running.running, true);
  assert.match(running.text, /14 files checked/);

  const aborted = diskCheckView({ check: { id: 1, finished_at: '2026-12-11T10:00:00Z', aborted_reason: 'too_many_missing' }, missingCount: 0 });
  assert.equal(aborted.aborted, true);
  assert.equal(aborted.role, 'warning');

  const missing = diskCheckView({ check: { id: 1, finished_at: '2026-12-11T10:00:00Z', checked: 20 }, missingCount: 3 });
  assert.equal(missing.role, 'warning');
  assert.match(missing.text, /3 records have files missing/);

  const ok = diskCheckView({ check: { id: 1, finished_at: '2026-12-11T10:00:00Z', checked: 20 }, missingCount: 0 });
  assert.equal(ok.role, 'success');
  assert.equal(ok.checked, 20);
});

test('Apple Music bulk download labels and toast summaries', () => {
  assert.equal(appleBulkButtonLabel('albums', ''), 'Download all albums');
  assert.equal(appleBulkButtonLabel('songs', ''), 'Download all songs');
  assert.equal(appleBulkButtonLabel('music-videos', ''), 'Download all music videos');
  assert.equal(appleBulkButtonLabel('playlists', 'reol'), 'Download filtered');
  assert.equal(appleBulkTitle('albums'), 'Download albums from Apple Music');
  assert.equal(appleBulkTitle('music-videos'), 'Download music videos from Apple Music');
  assert.equal(appleKindCount('songs', 1), '1 song');
  assert.equal(appleKindCount('albums', 5), '5 albums');
  assert.equal(appleKindCount('music-videos', 1), '1 music video');
  assert.equal(appleKindCount('music-videos', 3), '3 music videos');

  assert.deepEqual(appleBulkToast('albums', { queued: 3, failed: 0 }), { message: 'Queued 3 albums', role: 'success' });
  assert.deepEqual(appleBulkToast('music-videos', { queued: 2, failed: 0 }), { message: 'Queued 2 music videos', role: 'success' });
  assert.deepEqual(appleBulkToast('songs', { queued: 2, failed: 1 }), { message: 'Queued 2 songs · 1 could not be submitted', role: 'warning' });
  assert.deepEqual(appleBulkToast('albums', { queued: 0, failed: 0 }), { message: 'Nothing new to queue', role: 'info' });
});
