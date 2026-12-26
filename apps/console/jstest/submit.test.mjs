import test from 'node:test';
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { scanLinks } from '../static/js/lib/links.js';
import { linkIssue, submittable } from '../static/js/lib/submit-check.js';
import { hitPreview } from '../static/js/lib/search.js';
import {
  pairResults,
  keptAfterSubmit,
  resultRows,
  applyFeedToResults,
  reconcilePendingRows,
  feedTouchesPendingCandidate,
  submitSummary,
  submitToastRole,
  storedResults,
  parseStoredResults,
} from '../static/js/lib/submit.js';

const IGOR = 'https://music.apple.com/us/album/igor/1463409338';
const FOLKLORE = 'https://music.apple.com/us/album/folklore/1524801260';
const STATION = 'https://music.apple.com/us/station/taylor-swift-similar-artists/ra.159260351';
const PRIVATE = 'https://music.apple.com/us/playlist/mine/pl.u-abc123';
const VIDEO = 'https://music.apple.com/us/music-video/earfquake/1468318460';
const JP = 'https://music.apple.com/jp/album/1635388716';

const entry = (url) => scanLinks(url)[0];

test('linkIssue flags what cannot be sent and what needs attention', () => {
  assert.equal(linkIssue(entry(IGOR)), null);
  const notApple = linkIssue(entry('https://open.spotify.com/album/x'));
  assert.deepEqual([notApple.code, notApple.role, notApple.blocking], ['not_apple', 'danger', true]);
  assert.equal(linkIssue(entry(VIDEO)), null);
  assert.equal(linkIssue(entry('https://music.apple.com/us/curator/apple-music/976439548')).code, 'unsupported');
  const st = linkIssue(entry(STATION));
  assert.deepEqual([st.code, st.role, st.blocking, st.href], ['needs_token', 'warning', false, '#/settings?section=account']);
  assert.equal(linkIssue(entry(STATION), null, { hasToken: true }), null);
  assert.equal(linkIssue(entry(PRIVATE)), null, 'a private playlist downloads without a token; the token only finds its cover');
  const live = { state: 'error', error: { status: 400, code: 'invalid_request', message: 'station "Apple Music 1" is a live radio stream' } };
  const liveIssue = linkIssue(entry(STATION), live, { hasToken: true });
  assert.deepEqual([liveIssue.code, liveIssue.role, liveIssue.blocking], ['refused', 'danger', true]);
  const upstream = { state: 'error', error: { status: 502, code: 'upstream_error', message: 'wrapper: dial failed: {"code":14}' } };
  const upIssue = linkIssue(entry(IGOR), upstream);
  assert.deepEqual([upIssue.code, upIssue.role, upIssue.blocking, upIssue.title], ['preview_failed', 'warning', false, upstream.error.message]);
  assert.equal(linkIssue(entry(IGOR), { state: 'error', error: { code: 'aborted' } }), null, 'a cancelled lookup is no issue');
  const missing = { state: 'error', error: { status: 404, code: 'catalog_not_found', message: 'read Apple Music catalog: Apple Music has no album 1463409338 in storefront us (404)' } };
  assert.deepEqual(
    [linkIssue(entry(IGOR), missing).code, linkIssue(entry(IGOR), missing).blocking],
    ['not_found', true],
    "Apple's 404 keeps the link out of the submit",
  );
  // The catalog read of a playlist never carries the token, so Apple's 404
  // for a private playlist means it is not there, with or without one.
  for (const hasToken of [false, true]) {
    const issue = linkIssue(entry(PRIVATE), missing, { hasToken });
    assert.deepEqual([issue.code, issue.blocking], ['not_found', true]);
  }
  assert.equal(linkIssue(entry(PRIVATE), upstream).code, 'preview_failed');
  const says = { state: 'ready', data: { needs_media_user_token: true } };
  assert.equal(linkIssue(entry(IGOR), says).code, 'needs_token', 'the preview can ask for the token');
  assert.equal(linkIssue(entry(IGOR), says, { hasToken: true }), null);
});

test('linkIssue flags a station in a storefront the wrapper does not serve; other links read in the account storefront', () => {
  const ST = 'https://music.apple.com/jp/station/x/ra.1';
  const issue = linkIssue(entry(ST), null, { regions: ['cn'] });
  assert.deepEqual([issue.code, issue.role, issue.blocking], ['storefront_not_served', 'danger', true]);
  assert.equal(linkIssue(entry(JP), null, { regions: ['cn'] }), null, 'an album is read in the account storefront whatever the link says');
  assert.equal(linkIssue(entry(ST), null, { regions: ['cn', 'jp'], hasToken: true }), null, 'a served storefront is fine');
  assert.equal(linkIssue(entry('https://music.apple.com/JP/station/x/ra.1'), null, { regions: ['jp'], hasToken: true }), null, 'case does not matter');
  for (const regions of [null, undefined, []]) assert.equal(linkIssue(entry(ST), null, { regions, hasToken: true }), null, 'unknown regions flag nothing');
  const links = scanLinks(`${ST} ${IGOR}`);
  assert.deepEqual(submittable(links, (e) => linkIssue(e, null, { regions: ['us'] })), [IGOR], 'the unserved station leaves the submit set');
});

test('linkIssue blocks a storefront Apple does not have and a link without one', () => {
  const zz = { ...entry('https://music.apple.com/zz/album/igor/1463409338') };
  const bad = {
    state: 'error',
    error: { status: 502, code: 'upstream_error', message: 'read Apple Music catalog: catalog request failed: 400 Bad Request: {"errors":[{"title":"Unknown Storefront"}]}' },
  };
  const issue = linkIssue(zz, bad);
  assert.deepEqual([issue.code, issue.blocking], ['bad_storefront', true]);
  const entries = [entry(IGOR), zz];
  const issueOf = (e) => linkIssue(e, e === zz ? bad : null);
  assert.deepEqual(submittable(entries, issueOf), [IGOR], 'flagged, so never also counted to download');
  const reworded = { state: 'error', error: { status: 502, code: 'upstream_error', message: 'Apple Music does not know the storefront zz' } };
  assert.equal(linkIssue(zz, reworded).code, 'bad_storefront', 'a reworded server message still blocks');
  const current = { state: 'error', error: { status: 502, code: 'upstream_error', message: 'read Apple Music catalog: Apple Music request for album 1463409338 in storefront zz failed: 400 Bad Request' } };
  assert.equal(linkIssue(zz, current).code, 'bad_storefront');
  const us = entry(IGOR);
  const gone = { state: 'error', error: { status: 404, code: 'catalog_not_found', message: 'read Apple Music catalog: Apple Music has no album 1463409338 in storefront us (404)' } };
  assert.equal(linkIssue(us, gone).code, 'not_found');
  const stray = { state: 'error', error: { status: 502, code: 'upstream_error', message: 'read Apple Music catalog: request failed: 404 Not Found' } };
  assert.equal(linkIssue(us, stray).code, 'preview_failed', 'a 404 in the text of another error is not a missing id');
  const busy = { state: 'error', error: { status: 502, code: 'upstream_error', message: 'read Apple Music catalog: Apple Music request for album 1463409338 in storefront us failed: 503 Service Unavailable' } };
  assert.equal(linkIssue(us, busy).code, 'preview_failed', 'an outage in a real storefront is a warning, not a bad storefront');
  const bare = entry('https://music.apple.com/album/igor/1463409338');
  assert.deepEqual([linkIssue(bare).code, linkIssue(bare).blocking], ['no_storefront', true]);
});

const job = (id, status, updated) => ({ id, status, updated_at: updated, input: IGOR, type: 'album' });

const RESPONSE = {
  accepted: 1,
  rejected: 4,
  results: [
    { url: IGOR, status: 'accepted', job: job('job_1', 'queued', '2026-10-29T10:00:00Z') },
    { url: FOLKLORE, status: 'duplicate_active', existing_job_id: 'job_old', error: { code: 'duplicate_active', message: 'already queued or running' } },
    { url: STATION, status: 'queue_full', error: { code: 'queue_full', message: 'job queue is full' } },
    { url: 'https://music.apple.com/jp/album/x/1', status: 'invalid', error: { code: 'decryptor_unavailable', message: 'the wrapper does not serve cn', details: { storefront: 'cn', supported_storefronts: ['us', 'ca'] } } },
    { url: PRIVATE, status: 'error', error: { code: 'store_error', message: 'database is locked' } },
  ],
};
const SENT = [IGOR, FOLKLORE, STATION, 'https://music.apple.com/jp/album/x/1', PRIVATE];

test('results pair by position, else by normalized URL; only the unfinished stay', () => {
  const pairs = pairResults(SENT, RESPONSE.results);
  assert.equal(pairs[2].result.status, 'queue_full');
  assert.deepEqual(keptAfterSubmit(pairs), [STATION, 'https://music.apple.com/jp/album/x/1', PRIVATE]);
  // The server normalizes differently and drops one result: match by URL.
  const shuffled = pairResults([FOLKLORE, IGOR, VIDEO], [{ url: `${IGOR}?l=en`, status: 'accepted' }, { url: FOLKLORE, status: 'duplicate_active' }]);
  assert.deepEqual(shuffled.map((p) => p.result && p.result.status), ['duplicate_active', 'accepted', null]);
  assert.deepEqual(keptAfterSubmit(shuffled), [VIDEO]);
  const r = (url, status) => ({ url, status, resource: { kind: 'album', id: url } });
  assert.deepEqual(keptAfterSubmit(pairResults([IGOR, FOLKLORE], [r(IGOR, 'pending'), r(FOLKLORE, 'already_downloaded')])), [], 'pending and already_downloaded leave the text box');
});

test('feed updates reach only the jobs the results hold', () => {
  const rows = resultRows(pairResults(SENT, RESPONSE.results));
  assert.equal(rows[0].job.id, 'job_1');
  assert.equal(rows[1].job, null);
  const other = applyFeedToResults(rows, [{ type: 'download_upserted', job: job('job_other', 'running', '2026-10-29T10:00:05Z') }]);
  assert.equal(other, rows, 'a job the page did not submit is ignored');
  const running = applyFeedToResults(rows, [{ type: 'download_upserted', job: job('job_1', 'running', '2026-10-29T10:00:05Z') }]);
  assert.equal(running[0].job.status, 'running');
  const stale = applyFeedToResults(running, [{ type: 'download_upserted', job: job('job_1', 'queued', '2026-10-29T10:00:00Z') }]);
  assert.equal(stale[0].job.status, 'running', 'an older snapshot does not undo a newer one');
  const gone = applyFeedToResults(running, [{ type: 'download_deleted', job_id: 'job_1' }]);
  assert.equal(gone[0].deleted, true);
});

test('stored results round-trip with only the known overrides', () => {
  const rows = resultRows([{ url: IGOR, result: { url: IGOR, status: 'accepted', job: job('a', 'queued', '2026-10-29T00:00:00Z') } }]);
  const text = storedResults({ rows, overrides: { quality_priority: ['aac'], force_overwrite: true, media_user_token: 'secret' } });
  assert.ok(!text.includes('secret'));
  assert.deepEqual(parseStoredResults(text), { rows, overrides: { quality_priority: ['aac'] } });
  assert.equal(storedResults({ rows: [], overrides: {} }), '');
  for (const bad of [null, '', '{', '{"rows":[{"url":1}]}', '[]']) assert.equal(parseStoredResults(bad), null);
});

test('pending song rows promote via SSE, settle on complete resource, and use neutral toast role', () => {
  const SONG_URL = 'https://music.apple.com/us/song/patient-zero/6814997425';
  const submittedMs = Date.parse('2026-12-26T10:00:00Z');
  const preview = hitPreview({
    type: 'song',
    id: '6814997425',
    name: 'Patient Zero',
    artist_name: 'Artist',
    album_id: '6814997249',
  });
  assert.equal(preview.album_id, '6814997249');

  const rows = resultRows(
    [{ url: SONG_URL, result: { url: SONG_URL, status: 'pending' } }],
    () => preview,
    '',
    submittedMs,
  );
  assert.equal(rows[0].view.status, 'pending');
  assert.equal(rows[0].view.role, 'neutral', 'pending row must not highlight in danger/accent red');
  assert.equal(rows[0].pending.albumId, '6814997249');
  assert.equal(rows[0].pending.songId, '6814997425');
  assert.equal(submitToastRole(rows), 'neutral', 'clean pending submit must not show warning icon toast');
  assert.equal(submitToastRole([{ view: { status: 'already_downloaded' }, job: null }]), 'neutral');
  assert.equal(submitToastRole([{ view: { status: 'error' }, job: null }]), 'warning');
  assert.equal(submitToastRole([{ view: { status: 'accepted' }, job: job('j1', 'queued', '2026-12-26T10:00:01Z') }]), 'success');

  // Pending metadata survives sessionStorage round-trip while minting a fresh
  // per-session token on restore so reloaded rows cannot collide with new submits (B1).
  const roundTripped = parseStoredResults(storedResults({ rows, overrides: {} }));
  const { token: origTok, ...origMeta } = rows[0].pending;
  const { token: restoredTok, ...restoredMeta } = roundTripped.rows[0].pending;
  assert.deepEqual(restoredMeta, origMeta);
  assert.ok(origTok && restoredTok && restoredTok !== origTok, 'B1: restored row must receive a fresh instance token');

  // Ancient finished album job from hours earlier must not falsely match.
  const staleJob = {
    id: 'job_old',
    type: 'album',
    status: 'completed',
    created_at: '2026-12-26T08:00:00Z',
    updated_at: '2026-12-26T08:01:00Z',
    resource: { kind: 'album', id: '6814997249' },
  };
  assert.equal(applyFeedToResults(rows, [{ type: 'download_upserted', job: staleJob }]), rows);

  // Same-album job WITHOUT song-level proof must NOT falsely match song 6814997425.
  const otherSongSameAlbumJob = {
    id: 'job_other_song',
    type: 'album',
    status: 'running',
    created_at: '2026-12-26T10:00:01Z',
    updated_at: '2026-12-26T10:00:02Z',
    resource: { kind: 'album', id: '6814997249' },
    items: [{ song_id: '6814997499' }],
  };
  assert.equal(applyFeedToResults(rows, [{ type: 'download_upserted', job: otherSongSameAlbumJob }]), rows);

  // Partial album resource_updated (wanted_all: false) must NOT settle a single song as already_downloaded.
  assert.equal(
    applyFeedToResults(rows, [
      { type: 'resource_updated', resource: { kind: 'album', id: '6814997249', state: 'complete', wanted_all: false } },
    ]),
    rows,
  );

  // Live album job with direct song evidence promotes the row and tracks subsequent SSE updates.
  const liveJob = {
    id: 'job_live',
    type: 'album',
    status: 'running',
    input: SONG_URL,
    created_at: '2026-12-26T10:00:01Z',
    updated_at: '2026-12-26T10:00:02Z',
    resource: { kind: 'album', id: '6814997249' },
  };
  const promoted = applyFeedToResults(rows, [{ type: 'download_upserted', job: liveJob }]);
  assert.equal(promoted[0].job.id, 'job_live');
  assert.equal(promoted[0].view.status, 'accepted');
  assert.equal('pending' in promoted[0], false);
  const finished = applyFeedToResults(promoted, [{ type: 'download_upserted', job: { ...liveJob, status: 'completed', updated_at: '2026-12-26T10:00:10Z' } }]);
  assert.equal(finished[0].job.status, 'completed');

  // #5: Summary album resource_updated (even with wanted_all: true or withheld_count > 0)
  // cannot prove a single song was downloaded; keep pending and trigger detail reconciliation.
  const withheldEvent = [
    { type: 'resource_updated', resource: { kind: 'album', id: '6814997249', state: 'complete', wanted_all: true, withheld_count: 1 } },
  ];
  assert.equal(applyFeedToResults(rows, withheldEvent), rows, '#5: summary resource_updated with withheld_count must not settle single song');
  assert.equal(feedTouchesPendingCandidate(rows, withheldEvent), true, '#5: summary resource_updated triggers detail reconciliation');

  // Whole-album pending row still settles on complete resource_updated without active job.
  const albumPending = resultRows(
    [{ url: IGOR, result: { url: IGOR, status: 'pending' } }],
    () => null,
    '',
    submittedMs,
  );
  const albumSettled = applyFeedToResults(albumPending, [
    { type: 'resource_updated', resource: { kind: 'album', id: '1463409338', state: 'complete', wanted_all: true } },
  ]);
  assert.equal(albumSettled[0].view.status, 'already_downloaded');
  assert.equal('pending' in albumSettled[0], false);
});

test('reconcilePendingRows clears or promotes resolved pending rows across live polling and reload', () => {
  const SONG_URL = 'https://music.apple.com/us/song/track/6814997425';
  const submittedMs = Date.parse('2026-12-26T10:00:00Z');
  const bareRows = resultRows([{ url: SONG_URL, result: { url: SONG_URL, status: 'pending' } }], () => null, '', submittedMs);

  // 1. Still pending on server -> kept unchanged.
  assert.equal(
    reconcilePendingRows(bareRows, {
      pendingAdds: [{ kind: 'song', catalog_id: '6814997425', state: 'pending' }],
      downloads: [],
    }),
    bareRows,
  );

  // 2. Failed in resolver -> retryable error.
  const failed = reconcilePendingRows(bareRows, {
    pendingAdds: [{ kind: 'song', catalog_id: '6814997425', state: 'failed', last_error: 'catalog timeout' }],
    downloads: [],
  });
  assert.equal(failed[0].view.status, 'error');
  assert.equal(failed[0].view.retry, true);
  assert.match(failed[0].view.message, /Catalog timeout/);

  // 3. Resolved without albumId -> matched via GET /downloads/:id items.song_id.
  const resolvedJob = { id: 'job_99', type: 'album', status: 'completed', created_at: '2026-12-26T10:00:01Z', updated_at: '2026-12-26T10:00:05Z' };
  const promoted = reconcilePendingRows(bareRows, {
    pendingAdds: [],
    downloads: [resolvedJob],
    itemsByJobId: new Map([['job_99', [{ song_id: '6814997425' }]]]),
    pruneUnmatched: true,
  });
  assert.equal(promoted[0].job.id, 'job_99');
  assert.equal(promoted[0].view.status, 'accepted');

  // 4. Disappeared legacy pending row with no job or record proof must NOT be
  // dropped on reload and must NOT fabricate Added / Started 1 download.
  const legacyDisappeared = reconcilePendingRows(bareRows, { pendingAdds: [], downloads: [] });
  assert.equal(legacyDisappeared.length, 1);
  assert.equal(legacyDisappeared[0].view.status, 'unresolved');
  assert.equal(legacyDisappeared[0].view.label, 'Status unknown');
  assert.equal(legacyDisappeared[0].view.retry, true);
  assert.equal(submitSummary(legacyDisappeared), 'Status unknown');
});

test('R1/R2/R3: reconcilePendingRows scopes targets, keeps rows when secondary reads fail, and reads OpenAPI RecordDetail accurately', () => {
  const SONG_A = 'https://music.apple.com/us/album/rec/6814997249?i=6814997425';
  const SONG_B = 'https://music.apple.com/us/album/rec/6814997249?i=6814997499';
  const submittedMs = Date.parse('2026-12-26T10:00:00Z');
  const [rowA1] = resultRows([{ url: SONG_A, result: { url: SONG_A, status: 'pending' } }], () => null, '', submittedMs);
  const [rowB] = resultRows([{ url: SONG_B, result: { url: SONG_B, status: 'pending' } }], () => null, '', submittedMs + 500);
  const [rowA2] = resultRows([{ url: SONG_A, result: { url: SONG_A, status: 'pending' } }], () => null, '', submittedMs + 1000);

  // R1: Snapshot targeted only rowA1 -> stale empty server snapshot must NOT settle rowB or resubmitted rowA2.
  const targets = new Set([rowA1, rowA1.pending.token]);
  const afterStaleMount = reconcilePendingRows([rowA1, rowB, rowA2], {
    pendingAdds: [],
    downloads: [],
    targets,
  });
  assert.equal(afterStaleMount.length, 3);
  assert.equal(afterStaleMount[0].view.status, 'unresolved');
  assert.equal(afterStaleMount[1], rowB);
  assert.equal(afterStaleMount[2], rowA2);
  assert.equal(afterStaleMount[1].view.status, 'pending');
  assert.equal(afterStaleMount[2].view.status, 'pending');

  // R2: Incomplete secondary fetch (allowSettleUnmatched: false) keeps unmatched pending row instead of pruning/settling.
  const keptOnIncomplete = reconcilePendingRows([rowA1], {
    pendingAdds: [],
    downloads: [],
    pruneUnmatched: true,
    allowSettleUnmatched: false,
  });
  assert.equal(keptOnIncomplete, keptOnIncomplete);
  assert.equal(keptOnIncomplete.length, 1);
  assert.equal(keptOnIncomplete[0].view.status, 'pending');

  // R3: Same-album job for SONG_B must NOT bind SONG_A; uninspected candidate keeps SONG_A pending.
  const jobOtherSong = {
    id: 'job_b',
    type: 'album',
    status: 'running',
    created_at: '2026-12-26T10:00:01Z',
    updated_at: '2026-12-26T10:00:02Z',
    resource: { kind: 'album', id: '6814997249' },
  };
  const uninspected = reconcilePendingRows([rowA1], {
    pendingAdds: [],
    downloads: [jobOtherSong],
    pruneUnmatched: false,
  });
  assert.equal(uninspected[0].view.status, 'pending', 'uninspected same-album job must keep song pending');

  // Even when job_b items only list SONG_B and RecordDetail has SONG_B done & SONG_A wanted/pending, SONG_A stays pending.
  const partialRecordPendingA = {
    kind: 'album',
    id: '6814997249',
    state: 'partial',
    wanted_all: false,
    tracks: [
      { song_id: '6814997499', wanted: true, availability: 'available', files: [{ slot: 'main', audio_state: 'done' }] },
      { song_id: '6814997425', wanted: true, availability: 'available', files: [{ slot: 'main', audio_state: 'pending' }] },
    ],
  };
  const stillPendingA = reconcilePendingRows([rowA1], {
    pendingAdds: [],
    downloads: [jobOtherSong],
    itemsByJobId: new Map([['job_b', [{ song_id: '6814997499' }]]]),
    recordsByAlbumId: new Map([['6814997249', partialRecordPendingA]]),
    pruneUnmatched: false,
  });
  assert.equal(stillPendingA[0].view.status, 'pending');
  assert.equal(stillPendingA[0].job, null);

  // Standard OpenAPI RecordDetail with SONG_A main audio_state === 'done' settles SONG_A as already_downloaded.
  const recordDoneA = {
    kind: 'album',
    id: '6814997249',
    state: 'partial',
    wanted_all: false,
    tracks: [
      { song_id: '6814997425', wanted: true, availability: 'available', files: [{ slot: 'main', audio_state: 'done' }] },
    ],
  };
  const doneA = reconcilePendingRows([rowA1], {
    pendingAdds: [],
    downloads: [],
    recordsByAlbumId: new Map([['6814997249', recordDoneA]]),
    pruneUnmatched: false,
  });
  assert.equal(doneA[0].view.status, 'already_downloaded');

  // Whole-album pending row reads top-level RecordDetail.state === 'complete' (not rec.record.state).
  const [albumRow] = resultRows([{ url: IGOR, result: { url: IGOR, status: 'pending' } }], () => null, '', submittedMs);
  const doneAlbum = reconcilePendingRows([albumRow], {
    pendingAdds: [],
    downloads: [],
    recordsByAlbumId: new Map([['1463409338', { kind: 'album', id: '1463409338', state: 'complete', wanted_all: true, tracks: [] }]]),
    pruneUnmatched: false,
  });
  assert.equal(doneAlbum[0].view.status, 'already_downloaded');

  // B1: Persisted row carrying legacy token "p_1" across reload must get a fresh
  // unique token and never collide with a new submit in the same session.
  const persistedLegacy = JSON.stringify({
    rows: [{
      url: SONG_A,
      view: { status: 'pending', code: '', role: 'neutral', icon: 'clock', label: 'Adding', message: '', detail: '', retry: false },
      job: null,
      deleted: false,
      preview: null,
      pending: { token: 'p_1', kind: 'song', catalogId: '6814997425', albumId: '6814997249', songId: '6814997425', submittedAt: '2026-12-26T10:00:00Z' },
    }],
    overrides: {},
  });
  const restored = parseStoredResults(persistedLegacy);
  const restoredRow = restored.rows[0];
  assert.notEqual(restoredRow.pending.token, 'p_1', 'B1: persisted p_1 must be re-minted on restore');
  const [freshSubmit] = resultRows([{ url: SONG_A, result: { url: SONG_A, status: 'pending' } }], () => null, '', submittedMs + 2000);
  assert.notEqual(restoredRow.pending.token, freshSubmit.pending.token, 'B1: restored and fresh tokens must never collide');
  const staleTargets = new Set([restoredRow, restoredRow.pending.token]);
  const afterReloadReconcile = reconcilePendingRows([restoredRow, freshSubmit], {
    pendingAdds: [],
    downloads: [],
    targets: staleTargets,
  });
  assert.equal(afterReloadReconcile.length, 2, 'B1: restored row is preserved as unresolved rather than dropped');
  assert.equal(afterReloadReconcile[0].view.status, 'unresolved');
  assert.equal(afterReloadReconcile[1], freshSubmit, 'B1: stale mount reconcile must leave fresh submit intact');

  // #5: Single-song row must NOT settle as already_downloaded when RecordDetail omits tracks
  // or marks the album complete with withheld tracks where the song is unavailable.
  const withheldRecord = {
    kind: 'album',
    id: '6814997249',
    state: 'complete',
    wanted_all: true,
    withheld_count: 1,
    tracks: [
      { song_id: '6814997425', wanted: true, availability: 'unavailable', files: [] },
    ],
  };
  const notDoneWithheld = reconcilePendingRows([rowA1], {
    pendingAdds: [],
    downloads: [],
    recordsByAlbumId: new Map([['6814997249', withheldRecord]]),
    allowSettleUnmatched: false,
  });
  assert.equal(notDoneWithheld[0].view.status, 'pending', '#5: unavailable/withheld track must not falsely settle as already_downloaded');
});

test('R2: API request rejects HTTP 200 interrupted body or malformed JSON instead of returning null', async (t) => {
  const { listPendingAdds } = await import('../static/js/api.js');
  t.mock.method(globalThis, 'fetch', async () => ({
    ok: true,
    status: 200,
    text: async () => {
      throw new TypeError('network stream aborted');
    },
  }));
  await assert.rejects(() => listPendingAdds(), (err) => err.status === 0 && err.code === 'network_error');

  t.mock.method(globalThis, 'fetch', async () => new Response('{"items":[', { status: 200, headers: { 'Content-Type': 'application/json' } }));
  await assert.rejects(() => listPendingAdds(), (err) => err.status === 200 && err.code === 'invalid_response');
});

test('Custom quality sheet fits centered viewport and page-new does not trap modals below topbar', () => {
  const drawerCss = readFileSync(new URL('../static/css/drawer.css', import.meta.url), 'utf8');
  const downloadCss = readFileSync(new URL('../static/css/download.css', import.meta.url), 'utf8');
  const musicCss = readFileSync(new URL('../static/css/skins/music.css', import.meta.url), 'utf8');

  assert.match(drawerCss, /\.overlay-host\[data-placement="center"\]\s*>\s*\[data-dialog\]\s*\{[^}]*max-height:\s*100%/);
  assert.match(downloadCss, /\.overlay-host:has\(>\s*\.sheet-custom\)\[data-placement="center"\]\s*\{[^}]*align-items:\s*center/);
  assert.match(downloadCss, /\.overlay-host\[data-placement="center"\]\s*>\s*\.sheet-custom\s*\{[^}]*max-height:\s*100%/);
  const newMainBlock = /:root\[data-skin="music"\]\s*\.main\[data-page="new"\]\s*\{[^}]*\}/.exec(musicCss);
  assert.ok(newMainBlock, 'music.css defines .main[data-page="new"]');
  assert.doesNotMatch(newMainBlock[0], /isolation\s*:\s*isolate/, '.main[data-page="new"] must not trap fixed overlays under .topbar');
});

test('feed hints cannot resolve a different submission of the same link', () => {
  const SONG_URL = 'https://music.apple.com/us/song/track/6814997425';
  const rows = resultRows([SONG_URL, IGOR].map((url, i) => ({
    url, result: { url, status: 'pending', pending_id: 71 + i },
  })));
  const feed = [
    { type: 'download_upserted', job: { id: 'another-job', input: SONG_URL, status: 'running' } },
    { type: 'resource_updated', resource: { kind: 'album', id: '1463409338', state: 'complete' } },
  ];
  const live = applyFeedToResults(rows, feed);
  assert.equal(live, rows);
  const settled = reconcilePendingRows(live, {
    pendingStatusesById: new Map([
      [71, { status: { pending_id: 71, status: 'failed' } }],
      [72, { status: { pending_id: 72, status: 'removed' } }],
    ]),
  });
  assert.deepEqual(settled.map((r) => r.view.code), ['pending_failed', 'pending_removed']);
});

test('authoritative pending_id status reports removed/failed/completed/job_created and never infers success from disappearance', () => {
  const ARTIST_URL = 'https://music.apple.com/us/artist/yoasobi/1490256993';
  const submittedMs = Date.parse('2026-12-26T10:00:00Z');
  const rows = resultRows(
    [{ url: ARTIST_URL, result: { url: ARTIST_URL, status: 'pending', pending_id: 42 } }],
    () => null,
    'all',
    submittedMs,
  );
  assert.equal(rows[0].pending.pendingId, 42, 'pending_id must be preserved on pending metadata');

  // Survives sessionStorage round-trip.
  const restored = parseStoredResults(storedResults({ rows, overrides: {} }));
  assert.equal(restored.rows[0].pending.pendingId, 42, 'pendingId survives reload');

  // 1. Authoritative removed -> Removed (retryable), NOT Started 1 download / Added, and NOT dropped on mount.
  const removed = reconcilePendingRows(rows, {
    pendingAdds: [],
    downloads: [],
    pendingStatusesById: new Map([[42, { status: { pending_id: 42, status: 'removed', error: 'removed by user' } }]]),
    pruneUnmatched: true,
  });
  assert.equal(removed.length, 1, 'removed artist result must not vanish on refresh');
  assert.equal(removed[0].view.status, 'removed');
  assert.equal(removed[0].view.label, 'Removed');
  assert.equal(removed[0].view.retry, true);
  assert.equal(submitSummary(removed), 'Removed');
  assert.doesNotMatch(submitSummary(removed), /Started 1 download|Added/i);

  // 2. Authoritative failed -> Failed to add (retryable), NOT Started 1 download / Added, preserved on refresh.
  const failed = reconcilePendingRows(rows, {
    pendingAdds: [],
    downloads: [],
    pendingStatusesById: new Map([[42, { status: { pending_id: 42, status: 'failed', error: 'artist shelf empty or paused' } }]]),
    pruneUnmatched: true,
  });
  assert.equal(failed.length, 1);
  assert.equal(failed[0].view.status, 'error');
  assert.equal(failed[0].view.label, 'Failed to add');
  assert.equal(failed[0].view.retry, true);
  assert.match(failed[0].view.message, /Artist shelf empty or paused/);
  assert.equal(submitSummary(failed), 'Failed to add');

  // 3. Authoritative queued_for_picker stays pending.
  const queued = reconcilePendingRows(rows, {
    pendingAdds: [],
    downloads: [],
    pendingStatusesById: new Map([[42, { status: { pending_id: 42, status: 'queued_for_picker' } }]]),
  });
  assert.equal(queued, rows);

  // 4. Authoritative completed (already_downloaded: false) -> Nothing to download, NOT Started 1 download.
  const emptyCompleted = reconcilePendingRows(rows, {
    pendingAdds: [],
    downloads: [],
    pendingStatusesById: new Map([[42, { status: { pending_id: 42, status: 'completed', already_downloaded: false } }]]),
    pruneUnmatched: true,
  });
  assert.equal(emptyCompleted.length, 1);
  assert.equal(emptyCompleted[0].view.status, 'no_downloads');
  assert.equal(submitSummary(emptyCompleted), 'Nothing to download');

  // 5. Authoritative completed (already_downloaded: true) -> Already downloaded.
  const alreadyDone = reconcilePendingRows(rows, {
    pendingAdds: [],
    downloads: [],
    pendingStatusesById: new Map([[42, { status: { pending_id: 42, status: 'completed', already_downloaded: true } }]]),
  });
  assert.equal(alreadyDone[0].view.status, 'already_downloaded');
  assert.equal(submitSummary(alreadyDone), 'Already downloaded');

  // 6. Authoritative job_created (single job) -> promotes to live job row; multi-job -> Queued N downloads.
  const singleJob = { id: 'job_art_1', type: 'album', status: 'queued', created_at: '2026-12-26T10:00:01Z', updated_at: '2026-12-26T10:00:01Z' };
  const promoted = reconcilePendingRows(rows, {
    pendingAdds: [],
    downloads: [singleJob],
    pendingStatusesById: new Map([[42, { status: { pending_id: 42, status: 'job_created', job_ids: ['job_art_1'] } }]]),
  });
  assert.equal(promoted[0].job.id, 'job_art_1');
  assert.equal(promoted[0].view.status, 'accepted');

  const multiJob = reconcilePendingRows(rows, {
    pendingAdds: [],
    downloads: [],
    pendingStatusesById: new Map([[42, { status: { pending_id: 42, status: 'job_created', job_ids: ['job_art_1', 'job_art_2'] } }]]),
  });
  assert.equal(multiJob[0].view.status, 'accepted');
  assert.match(multiJob[0].view.message, /2 downloads queued/i);

  // 7. Transient error on authoritative endpoint keeps row pending.
  const transient = reconcilePendingRows(rows, {
    pendingAdds: [],
    downloads: [],
    pendingStatusesById: new Map([[42, { error: new Error('500') }]]),
  });
  assert.equal(transient, rows);

  // 8. Legacy/old backend disappearance (no pending_id, or 404/405 fallback) NEVER infers Added / Started 1 download and preserves row.
  const legacyArtist = resultRows([{ url: ARTIST_URL, result: { url: ARTIST_URL, status: 'pending' } }], () => null, 'all', submittedMs);
  const legacyDisappeared = reconcilePendingRows(legacyArtist, { pendingAdds: [], downloads: [] });
  assert.equal(legacyDisappeared.length, 1);
  assert.notEqual(legacyDisappeared[0].view.status, 'accepted');
  assert.notEqual(legacyDisappeared[0].view.label, 'Added');
  assert.doesNotMatch(submitSummary(legacyDisappeared), /Started 1 download|Added/i);
  assert.equal(legacyDisappeared[0].view.retry, true);
});
