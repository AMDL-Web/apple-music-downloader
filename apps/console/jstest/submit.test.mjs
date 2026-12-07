import test from 'node:test';
import assert from 'node:assert/strict';
import { scanLinks } from '../static/js/lib/links.js';
import { linkIssue, submittable } from '../static/js/lib/submit-check.js';
import {
  pairResults,
  keptAfterSubmit,
  resultRows,
  applyFeedToResults,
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
  assert.equal(linkIssue(entry(VIDEO)).code, 'music_video');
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
