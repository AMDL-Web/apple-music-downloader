import test from 'node:test';
import assert from 'node:assert/strict';
import {
  isAlreadyInLibrary,
  wroteNothing,
  jobStatusView,
  jobProgress,
  itemStatusView,
  jobWaitSummary,
  stageSegments,
  STAGE_WEIGHTS,
  OVERALL_WEIGHTS,
  activityView,
  alacDamageView,
  isCodecDowngrade,
} from '../static/js/lib/status.js';
import { albumProgress } from '../static/js/lib/album-progress.js';

test('a completed job whose tracks were all on disk is skipped role, not completed', () => {
  const job = { status: 'completed', total_items: 12, completed_items: 0, skipped_items: 12, failed_items: 0 };
  const onDisk = Array.from({ length: 12 }, () => ({ status: 'skipped_existing' }));
  assert.equal(isAlreadyInLibrary(job, onDisk), true);
  assert.equal(jobStatusView(job, onDisk).role, 'skipped');

  const partial = { status: 'completed', total_items: 12, completed_items: 10, skipped_items: 2 };
  assert.equal(isAlreadyInLibrary(partial), false);
  assert.equal(jobStatusView(partial).role, 'success');
  assert.equal(isAlreadyInLibrary({ status: 'completed', total_items: 0, skipped_items: 0 }), false);
});

test('a run that wrote nothing is not "Already in library" unless its tracks say so', () => {
  // skipped_items counts tracks on disk and tracks that do not offer the quality alike.
  const job = { status: 'completed', total_items: 9, completed_items: 0, skipped_items: 9 };
  assert.equal(wroteNothing(job), true);
  assert.equal(isAlreadyInLibrary(job), false, 'a list row has no tracks to tell');
  const notOffered = Array.from({ length: 9 }, () => ({ status: 'unavailable' }));
  assert.equal(jobStatusView(job, notOffered).role, 'warning');
  assert.equal(isAlreadyInLibrary(job, [...notOffered.slice(1), { status: 'skipped_existing' }]), false);
});

test('stage segments follow ItemProgress', () => {
  const states = (item) => stageSegments(item).map((s) => s.state);
  assert.deepEqual(states({ status: 'queued', progress: {} }), ['empty', 'empty', 'empty', 'empty', 'empty', 'empty', 'empty']);

  const unknownSize = stageSegments({ status: 'downloading', progress: { resolved: true, download: 0 } });
  assert.equal(unknownSize[1].state, 'indeterminate');

  const half = stageSegments({ status: 'downloading', progress: { resolved: true, download: 0.45 } });
  assert.equal(half[0].state, 'done');
  assert.equal(half[1].state, 'partial');
  assert.equal(half[1].fraction, 0.45);

  const unverified = stageSegments({
    status: 'completed',
    progress: { resolved: true, download: 1, decrypt: 1, remuxed: true, verified: false, tagged: true, saved: true },
  });
  assert.equal(unverified[4].state, 'unverified');
  assert.deepEqual(unverified.filter((s) => s.key !== 'verify').map((s) => s.state), ['done', 'done', 'done', 'done', 'done', 'done']);

  const skipped = stageSegments({ status: 'skipped_existing', progress: { resolved: true } });
  assert.deepEqual(skipped.map((s) => s.state), Array(7).fill('skipped'), 'a track already on disk is finished, not stuck after resolve');
  assert.ok(skipped.every((s) => s.fraction === 1));
  assert.deepEqual(skipped.map((s) => s.weight), stageSegments({ status: 'queued' }).map((s) => s.weight));
});

test('stage segments are weighted by their share of a track run', () => {
  const segs = stageSegments({ status: 'decrypting', progress: { resolved: true, download: 1, decrypt: 0.3 } });
  assert.deepEqual(
    segs.map((s) => [s.key, s.weight]),
    [['resolve', 0.13], ['download', 0.8], ['decrypt', 0.014], ['remux', 0.014], ['verify', 0.014], ['tag', 0.014], ['save', 0.014]],
  );
  const total = Object.values(STAGE_WEIGHTS).reduce((a, w) => a + w, 0);
  assert.ok(Math.abs(total - 1) < 1e-9, `weights add up to ${total}`);
  assert.deepEqual(Object.keys(STAGE_WEIGHTS), segs.map((s) => s.key), 'one weight per stage, in pipeline order');
  assert.ok(Object.isFrozen(STAGE_WEIGHTS));

  const overallTotal = Object.values(OVERALL_WEIGHTS).reduce((a, w) => a + w, 0);
  assert.ok(Math.abs(overallTotal - 1) < 1e-9, `overall weights add up to ${overallTotal}`);
  assert.equal(OVERALL_WEIGHTS.resolve, 0);
  const waiting = Array.from({ length: 8 }, (_, i) => ({ index: i + 1, status: 'waiting_download', progress: { resolved: true } }));
  const al = albumProgress('running', waiting);
  assert.equal(al.percent, 0);
  assert.equal(al.live, 0);
  // Queue row jobProgress rounds to match albumProgress and stays <= 99 while running.
  assert.equal(jobProgress({ status: 'running', total_items: 10, progress: 0.126 }).text, '13%');
  assert.equal(jobProgress({ status: 'running', total_items: 10, progress: 0.999 }).text, '99%');
});

test('alac_repaired activity renders as warning and alacDamageView formats timestamps', () => {
  const act = activityView({
    type: 'alac_repaired',
    phase: 'alac',
    message: '3 ALAC escape frames damaged upstream at 2:36.2, 2:38.5, 2:48.7',
  });
  assert.equal(act.role, 'warning');
  assert.equal(act.label, 'ALAC source damaged');
  assert.match(act.text, /2:36\.2/);

  const attempt = activityView({
    type: 'alac_repaired',
    phase: 'alac',
    payload: { remote_stage: 'attempting', damaged_escape_frames: 2 },
  });
  assert.equal(attempt.role, 'info');
  assert.equal(attempt.label, 'Repairing ALAC');

  const failed = activityView({
    type: 'alac_repaired',
    phase: 'alac',
    payload: { remote_stage: 'failed', error: 'alacrepair: remote HTTP 502: upstream 401' },
  });
  assert.equal(failed.role, 'danger');
  assert.equal(failed.label, 'ALAC repair failed');
  assert.match(failed.text, /502/);

  const noMatch = activityView({
    type: 'alac_repaired',
    phase: 'alac',
    payload: { remote_stage: 'no_match', status: 'not_found' },
  });
  assert.equal(noMatch.role, 'warning');
  assert.equal(noMatch.label, 'ALAC no match');

  assert.equal(alacDamageView(null, 48000), null);
  assert.equal(alacDamageView({ patched_packets: 0, damaged_escape_frames: 0 }, 48000), null);

  const dmg = alacDamageView(
    {
      patched_packets: 3,
      damaged_escape_frames: 3,
      invisible_damaged_frames: 1,
      frame_indices: [1831, 1858, 1977],
      samples_per_frame: 4096,
    },
    48000,
  );
  assert.equal(dmg.count, 3);
  assert.equal(dmg.confirmedEscape, true);
  assert.equal(dmg.badge, '3 frames damaged');
  assert.match(dmg.detail, /1 invisible to FFmpeg/);
  assert.match(dmg.detail, /2:36\.2, 2:38\.5, 2:48\.7/);
  assert.match(dmg.detail, /not bit-perfect lossless/);

  const patchedOnly = alacDamageView({ patched_packets: 2, damaged_escape_frames: 0 }, 48000);
  assert.equal(patchedOnly.count, 2);
  assert.equal(patchedOnly.confirmedEscape, false);
  assert.equal(patchedOnly.concealed, false);
  assert.equal(patchedOnly.badge, '2 packets patched');
  assert.match(patchedOnly.detail, /source escape-frame damage unconfirmed/);
  assert.doesNotMatch(patchedOnly.detail, /not bit-perfect lossless|tail samples lost/);

  const concealed = alacDamageView(
    {
      patched_packets: 1,
      damaged_escape_frames: 1,
      concealed: true,
      frame_indices: [1292],
      samples_per_frame: 4096,
    },
    48000,
  );
  assert.equal(concealed.confirmedEscape, true);
  assert.equal(concealed.concealed, true);
  assert.equal(concealed.badge, '1 frame damaged · concealed');
  assert.match(concealed.detail, /AR24 interpolation/);
  assert.match(concealed.detail, /not bit-perfect lossless/);

  const untouched = alacDamageView(
    {
      patched_packets: 0,
      damaged_escape_frames: 4,
      frame_indices: [997, 1252, 1253, 1879],
      samples_per_frame: 4096,
    },
    44100,
  );
  assert.equal(untouched.confirmedEscape, true);
  assert.equal(untouched.concealed, false);
  assert.equal(untouched.untouched, true);
  assert.equal(untouched.badge, '4 frames damaged · untouched');
  assert.match(untouched.detail, /kept untouched/);
  assert.match(untouched.detail, /not bit-perfect lossless/);
  assert.doesNotMatch(untouched.detail, /END tags patched|AR24 interpolation/);
});

test('itemStatusView and jobWaitSummary surface active wait_notice and drop it on terminal items', () => {
  const now = Date.parse('2026-12-08T10:00:12Z');
  const since = '2026-12-08T10:00:04Z';
  const active = {
    status: 'saving',
    wait_notice: { code: 'cover_timeout', stage: 'enrich', since, detail: '5000x5000 slow on edge' },
  };
  const v = itemStatusView(active, now);
  assert.equal(v.role, 'warning');
  assert.equal(v.label, 'Cover slow');
  assert.match(v.wait.text, /Cover CDN slow, switching edge \(8s\)/);
  assert.match(v.wait.detail, /5000x5000 slow on edge/);

  const done = { ...active, status: 'completed' };
  const vd = itemStatusView(done, now);
  assert.equal(vd.role, 'success');
  assert.equal(vd.wait, undefined);

  const summary = jobWaitSummary([active, { ...active }, done], now);
  assert.equal(summary.count, 2);
  assert.match(summary.text, /^2 tracks · Cover CDN slow, switching edge \(8s\)$/);
});

test('activityView distinguishes artist photo failures from album cover failures', () => {
  const artist = activityView({
    type: 'standalone_cover_failed',
    phase: 'artist_cover',
    message: 'save artist cover: Apple Music request failed: 500 Internal Server Error',
  });
  assert.equal(artist.role, 'warning');
  assert.equal(artist.label, 'Artist photo failed');

  const album = activityView({
    type: 'standalone_cover_failed',
    phase: 'album_cover',
    message: 'save album cover: transfer stalled',
  });
  assert.equal(album.role, 'warning');
  assert.equal(album.label, 'Cover failed');
});

test('isCodecDowngrade handles aac-classic parity with Go domain logic', () => {
  assert.equal(isCodecDowngrade('alac', 'aac-classic'), true);
  assert.equal(isCodecDowngrade('ec3', 'aac-classic'), true);
  assert.equal(isCodecDowngrade('ac3', 'aac-classic'), true);
  assert.equal(isCodecDowngrade('aac', 'aac-classic'), false);
  assert.equal(isCodecDowngrade('aac-classic', 'aac'), false);
  assert.equal(isCodecDowngrade('aac-classic', 'he'), true);
});

test('rights-restricted unavailable items and activity render as neutral skipped status', () => {
  const view = itemStatusView({
    status: 'unavailable',
    status_message: 'Unavailable for streaming (rights or regional restriction)',
  });
  assert.equal(view.label, 'Rights restricted');
  assert.equal(view.role, 'skipped');
  assert.equal(view.icon, 'lock');

  const act = activityView({
    type: 'item_unavailable',
    phase: 'rights_unavailable',
    message: 'Unavailable for streaming (rights or regional restriction)',
  });
  assert.equal(act.label, 'Rights restricted');
  assert.equal(act.role, 'neutral');
  assert.equal(act.text, 'Rights or regional restriction');
});
