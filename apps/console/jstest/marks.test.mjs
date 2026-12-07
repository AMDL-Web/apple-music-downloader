import assert from 'node:assert/strict';
import { test } from 'node:test';

import { resourceMark, applyResourceFeed, withLatest, submitMark, withSubmitted } from '../static/js/lib/marks.js';

const album = (fields = {}) => ({ kind: 'album', id: '1', state: 'none', tracks_done: 0, tracks_wanted: 9, withheld_count: 1, paused: false, ...fields });

test('the feed replaces a record mark; the newest fields win over an answer', () => {
  const latest = new Map();
  assert.equal(applyResourceFeed(latest, [{ type: 'download_upserted', job: { id: 'j' } }]), latest);
  const msg = { type: 'resource_updated', resource_kind: 'album', resource_id: '1', resource: { state: 'complete', tracks_done: 9, tracks_wanted: 9, withheld_count: 1, paused: false, name: 'x' } };
  const next = applyResourceFeed(latest, [msg]);
  assert.notEqual(next, latest);
  assert.deepEqual(next.get('album:1'), { kind: 'album', id: '1', state: 'complete', tracks_done: 9, tracks_wanted: 9, withheld_count: 1, wanted_all: true, paused: false });
  const songs = applyResourceFeed(latest, [{ ...msg, resource: { ...msg.resource, wanted_all: false } }]);
  assert.equal(songs.get('album:1').wanted_all, false, 'the feed carries a record of songs added one by one');
  const answer = album({ active_job_id: 'job_a', song_state: 'running' });
  const merged = withLatest(answer, next);
  assert.equal(merged.active_job_id, undefined, 'a run the feed says ended is gone');
  assert.equal(merged.song_state, 'running', "the answer's song state stays");
  assert.equal(resourceMark(merged).state, 'complete');
  assert.equal(withLatest(answer, new Map()), answer);
});

test('a record removed elsewhere marks nothing until it is added again', () => {
  const answer = album({ state: 'complete', tracks_done: 9 });
  const gone = applyResourceFeed(new Map(), [{ type: 'resource_deleted', resource_kind: 'album', resource_id: '1' }]);
  assert.equal(withLatest(answer, gone), null, "the answer's mark of a removed record is stale");
  const added = withSubmitted(gone, submitMark({ status: 'accepted', resource: { kind: 'album', id: '1' }, job: { id: 'j' } }));
  assert.equal(withLatest(answer, added).active_job_id, 'j', 'a new add brings it back with its run');
  const back = applyResourceFeed(gone, [{ type: 'resource_updated', resource_kind: 'album', resource_id: '1', resource: { state: 'none', tracks_wanted: 9 } }]);
  assert.equal(withLatest(answer, back).state, 'none');
});
