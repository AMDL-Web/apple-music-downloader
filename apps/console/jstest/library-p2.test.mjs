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

test('an aborted disk check stops polling and only the missing-file guard offers force', () => {
  for (const check of [
    { id: 1, aborted_reason: 'interrupted' },
    { id: 2, aborted_reason: 'interrupted', finished_at: '2026-12-11T10:00:00Z' },
    { id: 3, aborted_reason: 'failed', finished_at: '2026-12-11T11:00:00Z' },
  ]) {
    assert.equal(isCheckRunning(check), false);
    for (const missingCount of [0, 3]) {
      const view = diskCheckView({ check, missingCount });
      assert.equal(view.running, false);
      assert.equal(view.aborted, true);
      assert.equal(view.role, 'warning');
      assert.equal(view.force, null);
    }
  }
});

test('a forced disk check repeats the original scope or stays unavailable', () => {
  const retry = (scope) => diskCheckView({ check: { id: 1, scope, aborted_reason: 'too_many_missing' } }).force;
  assert.deepEqual(retry('all').body, { force: true });
  assert.deepEqual(retry('album:42').body, { kind: 'albums', id: '42', force: true });
  assert.deepEqual(retry('playlist:pl.x').body, { kind: 'playlists', id: 'pl.x', force: true });
  assert.deepEqual(retry('music-video:55').body, { kind: 'music-videos', id: '55', force: true });
  for (const scope of [undefined, '', 'album:', 'album:  ', 'artist:42', 'all:42', ['album:42']]) {
    assert.equal(retry(scope), null);
  }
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
