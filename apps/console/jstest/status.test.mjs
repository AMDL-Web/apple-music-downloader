import test from 'node:test';
import assert from 'node:assert/strict';
import {
  jobCounts,
  isAlreadyInLibrary,
  isPausedRun,
  wroteNothing,
  jobStatusView,
  itemStatusView,
  jobProgress,
  runningFirst,
  stageSegments,
  STAGE_WEIGHTS,
  isTerminal,
  progressCells,
  progressLegend,
  CELL_MAX,
  activityView,
  alacDamageView,
  isCodecDowngrade,
  codecFallbackView,
  fallbackSummary,
} from '../static/js/lib/status.js';

const ROLES = new Set(['info', 'success', 'danger', 'warning', 'neutral', 'skipped']);

test('every job status has an icon, a role and a label', () => {
  for (const status of ['queued', 'running', 'completed', 'failed', 'cancelled', 'mystery']) {
    const v = jobStatusView({ status, total_items: 1 });
    assert.ok(v.icon, status);
    assert.ok(ROLES.has(v.role), status);
    assert.ok(v.label, status);
  }
});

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

test("a run its record's pause ended reads as paused, not cancelled", () => {
  const paused = { status: 'cancelled', error: 'paused', total_items: 16, completed_items: 7, cancelled_items: 9 };
  assert.equal(isPausedRun(paused), true);
  assert.equal(jobStatusView(paused).icon, 'pause');
  assert.notEqual(jobStatusView({ status: 'cancelled', error: 'cancelled' }).icon, 'pause');
  assert.equal(isPausedRun({ status: 'failed', error: 'paused' }), false);
});

test('jobCounts defaults missing counters to zero', () => {
  assert.deepEqual(jobCounts({ total_items: 3, completed_items: 1 }), { total: 3, completed: 1, skipped: 0, failed: 0, cancelled: 0, done: 1 });
});

test('a retried item carries a retry overlay until it finishes', () => {
  assert.equal(itemStatusView({ status: 'downloading', attempt: 2, max_attempts: 3 }).retry, 'Retry 2/3');
  assert.equal(itemStatusView({ status: 'downloading', attempt: 1, max_attempts: 3 }).retry, undefined);
  assert.equal(itemStatusView({ status: 'completed', attempt: 2, max_attempts: 3 }).retry, undefined);
});

test('jobProgress counts the tracks of a finished job', () => {
  const p = jobProgress({ status: 'failed', total_items: 14, completed_items: 11, skipped_items: 1, failed_items: 1 });
  assert.equal(p.text, '12 / 14');
  assert.equal(p.aria, '12 of 14 tracks, 1 already on disk, 1 failed');
  assert.equal(p.indeterminate, false);
  assert.ok(!p.text.includes('%'));
  const resolving = jobProgress({ status: 'running', total_items: 0 });
  assert.equal(resolving.indeterminate, true);
  assert.equal(resolving.text, 'Resolving');
  const waiting = jobProgress({ status: 'queued', total_items: 0 });
  assert.equal(waiting.indeterminate, false);
  assert.equal(waiting.text, '');
  assert.equal(waiting.aria, 'Not started');
});

test('a running job fills its bar by one measure from start to end', () => {
  // 40% overall while several tracks download, then the first one finishes:
  // a count (1 / 11, 9%) would move the bar back.
  const before = jobProgress({ status: 'running', total_items: 11, progress: 0.4 });
  const after = jobProgress({ status: 'running', total_items: 11, completed_items: 1, progress: 0.43 });
  assert.equal(before.text, '40%');
  assert.equal(after.text, '43%');
  assert.ok(after.fraction >= before.fraction);
  assert.equal(after.working, true);
  assert.equal(after.aria, '1 of 11 tracks, 43% done');
  // A snapshot without progress never reads below the tracks already finished.
  assert.equal(jobProgress({ status: 'running', total_items: 4, completed_items: 2 }).text, '50%');
});

test('a running job with nothing finished shows its overall progress', () => {
  const song = jobProgress({ status: 'running', total_items: 1, progress: 0.426 });
  assert.equal(song.working, true);
  assert.equal(song.fraction, 0.426);
  assert.equal(song.aria, '0 of 1 tracks, 42% done');
  assert.equal(song.text, '42%', 'a lone track would read 0 / 1 for the whole run');
  assert.equal(jobProgress({ status: 'running', total_items: 12, progress: 0.05 }).text, '5%');
  assert.equal(jobProgress({ status: 'running', total_items: 12 }).text, '0%', 'a snapshot without progress has not moved');
  assert.equal(jobProgress({ status: 'running', total_items: 12, completed_items: 1, progress: 0.2 }).text, '20%');
  assert.equal(jobProgress({ status: 'completed', total_items: 1, completed_items: 1 }).text, '1 / 1');
  assert.equal(jobProgress({ status: 'failed', total_items: 1 }).text, '0 / 1');
  assert.equal(jobProgress({ status: 'running', total_items: 5, completed_items: 1 }).working, true);
  assert.equal(jobProgress({ status: 'running', total_items: 0 }).working, false);
  assert.equal(jobProgress({ status: 'queued', total_items: 3 }).working, false);
  assert.equal(jobProgress({ status: 'failed', total_items: 3 }).working, false);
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
  for (const [k, w] of Object.entries(STAGE_WEIGHTS)) {
    if (k !== 'download') assert.ok(STAGE_WEIGHTS.download > w, `download outweighs ${k}`);
    if (!['download', 'resolve'].includes(k)) {
      assert.ok(STAGE_WEIGHTS.resolve > w, `resolve outweighs ${k}`);
      assert.equal(w, STAGE_WEIGHTS.decrypt, `the five post-download stages are equally wide, ${k} too`);
    }
  }
  assert.ok(Object.isFrozen(STAGE_WEIGHTS));
});

test('isTerminal', () => {
  assert.equal(isTerminal('completed'), true);
  assert.equal(isTerminal('failed'), true);
  assert.equal(isTerminal('cancelled'), true);
  assert.equal(isTerminal('running'), false);
});

test('progressCells gives one cell per track in ordered runs', () => {
  const cells = progressCells({ total_items: 6, completed_items: 2, skipped_items: 1, failed_items: 1, cancelled_items: 0 });
  assert.deepEqual(
    cells.map((c) => c.state),
    ['completed', 'completed', 'skipped', 'failed', 'remaining', 'remaining'],
  );
  assert.deepEqual(
    cells.map((c) => c.role),
    ['success', 'success', 'skipped', 'danger', '', ''],
  );
  assert.equal(progressCells({ total_items: CELL_MAX, completed_items: 1 }).length, CELL_MAX);
  assert.equal(progressCells({ total_items: CELL_MAX + 1 }), null);
  assert.equal(progressCells({ total_items: 0, status: 'running' }), null);
  // Counters that overrun the total never add cells.
  assert.equal(progressCells({ total_items: 2, completed_items: 5 }).length, 2);
});

test('progressLegend counts every cell state in cell order, zeros included', () => {
  const legend = progressLegend({ total_items: 6, completed_items: 2, skipped_items: 1, failed_items: 1 });
  assert.deepEqual(
    legend.map((k) => [k.state, k.n]),
    [['completed', 2], ['skipped', 1], ['failed', 1], ['cancelled', 0], ['remaining', 2]],
  );
  assert.equal(legend.find((k) => k.state === 'failed').role, 'danger');
  assert.equal(progressLegend({ total_items: 0, status: 'running' }), null);
  // Counters that overrun the total are clamped, like the cells.
  assert.deepEqual(
    progressLegend({ total_items: 2, completed_items: 5, failed_items: 1 }).map((k) => k.n),
    [2, 0, 0, 0, 0],
  );
});

test('runningFirst lifts running jobs and keeps each group in order', () => {
  const jobs = [{ id: 'a', status: 'queued' }, { id: 'b', status: 'running' }, { id: 'c', status: 'queued' }, { id: 'd', status: 'running' }];
  assert.deepEqual(runningFirst(jobs).map((j) => j.id), ['b', 'd', 'a', 'c']);
  const queuedOnly = jobs.filter((j) => j.status === 'queued');
  assert.equal(runningFirst(queuedOnly), queuedOnly, 'nothing to move returns the same list');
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
  assert.equal(patchedOnly.badge, '2 packets patched');
  assert.match(patchedOnly.detail, /source escape-frame damage unconfirmed/);
  assert.doesNotMatch(patchedOnly.detail, /not bit-perfect lossless|tail samples lost/);
});

test('codecFallbackView and fallbackSummary distinguish lossy downgrades from lateral fallbacks', () => {
  assert.equal(codecFallbackView(null), null);
  assert.equal(codecFallbackView({ requested_codec: 'alac', actual_codec: 'alac' }), null);
  assert.equal(isCodecDowngrade('alac', 'aac-lc'), true);
  assert.equal(isCodecDowngrade('ec3', 'aac'), true);
  assert.equal(isCodecDowngrade('aac', 'aac-lc'), true);
  assert.equal(isCodecDowngrade('ec3', 'alac'), false);

  const down = codecFallbackView({
    requested_codec: 'alac',
    actual_codec: 'aac-lc',
    reason: 'no enhanced hls manifest',
    is_downgrade: true,
  });
  assert.equal(down.isDowngrade, true);
  assert.equal(down.role, 'warning');
  assert.equal(down.badge, 'Downgraded · AAC-LC');
  assert.equal(down.detail, 'Downgraded from ALAC to AAC-LC: no enhanced hls manifest');

  const lateral = codecFallbackView({
    requested_codec: 'ec3',
    actual_codec: 'alac',
    reason: 'codec ec3 not found in manifest',
    is_downgrade: false,
  });
  assert.equal(lateral.isDowngrade, false);
  assert.equal(lateral.role, 'info');
  assert.equal(lateral.badge, 'Fallback · ALAC');
  assert.equal(lateral.detail, 'Fell back from Dolby Atmos to ALAC: codec ec3 not found in manifest');

  const downSum = fallbackSummary([
    { requested_codec: 'alac', actual_codec: 'aac-lc', is_downgrade: true },
    { requested_codec: 'ec3', actual_codec: 'alac', is_downgrade: false },
  ]);
  assert.equal(downSum.isDowngrade, true);
  assert.equal(downSum.role, 'warning');
  assert.equal(downSum.badge, 'Downgraded · AAC-LC');
  assert.match(downSum.banner, /1 track downgraded to AAC-LC/);

  const latSum = fallbackSummary([{ requested_codec: 'ec3', actual_codec: 'alac', is_downgrade: false }]);
  assert.equal(latSum.isDowngrade, false);
  assert.equal(latSum.role, 'info');
  assert.equal(latSum.badge, 'Fallback · ALAC');
  assert.equal(latSum.banner, '');

  const downEvent = activityView({
    type: 'codec_fallback',
    phase: 'aac-lc',
    message: 'Codec ALAC failed; falling back to AAC-LC',
    payload: { requested_codec: 'alac', to_codec: 'aac-lc', reason: 'no enhanced hls manifest', is_downgrade: true },
  });
  assert.equal(downEvent.label, 'Codec downgraded');
  assert.equal(downEvent.role, 'warning');
  assert.match(downEvent.text, /ALAC → AAC-LC/);

  const latEvent = activityView({
    type: 'codec_fallback',
    phase: 'alac',
    message: 'Codec EC3 failed; falling back to ALAC',
    payload: { requested_codec: 'ec3', to_codec: 'alac', reason: 'codec ec3 not found', is_downgrade: false },
  });
  assert.equal(latEvent.label, 'Codec fallback');
  assert.equal(latEvent.role, 'info');
  assert.match(latEvent.text, /Dolby Atmos → ALAC/);
});
