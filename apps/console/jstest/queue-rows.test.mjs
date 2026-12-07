import test from 'node:test';
import assert from 'node:assert/strict';
import {
  appendItems,
  patchStream,
  dropFromStream,
  mergeStreams,
  liveRow,
  liveMatches,
  withoutLive,
  recordRow,
  stationRow,
} from '../static/js/lib/queue-rows.js';

const at = (m) => `2026-11-01T10:${String(m).padStart(2, '0')}:00Z`;
const rec = (id, m, extra = {}) => ({ id, name: id, activity_at: at(m), updated_at: at(m), state: 'complete', tracks_done: 3, url: `https://x/${id}`, ...extra });
const st = (id, m, status = 'completed') => ({ id, type: 'station', status, updated_at: at(m), input: `https://x/${id}` });
const ids = (rows) => rows.map((r) => r.id);

test('merge: newest activity first, cut where another stream may still hold newer rows', () => {
  const albums = { items: [rec('a1', 50), rec('a2', 40), rec('a3', 30)], total: 10 };
  const playlists = { items: [rec('p1', 45), rec('p2', 10)], total: 2 };
  const stations = { items: [st('s1', 35)], total: 5 };
  const m = mergeStreams({ albums, playlists, stations });
  // Albums read down to :30, stations to :35: below :35 the stations may hold more.
  assert.deepEqual(ids(m.rows), ['albums:a1', 'playlists:p1', 'albums:a2', 'station:s1']);
  assert.equal(m.next, 'stations', 'the stream whose last row holds the cut reads on');
  assert.equal(m.hidden, 2);
  const done = mergeStreams({ albums: { ...albums, total: 3 }, playlists, stations: { ...stations, total: 1 } });
  assert.deepEqual(ids(done.rows), ['albums:a1', 'playlists:p1', 'albums:a2', 'station:s1', 'albums:a3', 'playlists:p2']);
  assert.equal(done.next, null);
  const unread = mergeStreams({ albums: { items: [], total: 4 }, playlists });
  assert.deepEqual(unread.rows, [], 'a stream not read yet holds everything back');
});

test('pages append without repeats; the feed moves a record to its new activity', () => {
  assert.deepEqual(ids(appendItems([rec('a', 3), rec('b', 2)], [rec('b', 2), rec('c', 1)])), ['a', 'b', 'c']);
  const s = { items: [rec('a', 30), rec('b', 20)], total: 5 };
  const moved = patchStream('albums', s, rec('b', 40), true);
  assert.deepEqual(ids(moved.items), ['b', 'a']);
  assert.equal(moved.total, 5);
  const added = patchStream('albums', s, rec('n', 50), true);
  assert.deepEqual(ids(added.items), ['n', 'a', 'b']);
  assert.equal(added.total, 6);
  const gone = patchStream('albums', s, rec('a', 31, { state: 'partial' }), false);
  assert.deepEqual(ids(gone.items), ['b']);
  assert.equal(gone.total, 4);
  assert.equal(patchStream('albums', s, rec('a', 10), true), s, 'an older snapshot is ignored');
  assert.equal(patchStream('albums', s, rec('z', 10), false), s);
  assert.deepEqual(ids(dropFromStream(s, 'a').items), ['b']);
});

test('a live run is its record row once, in the live part', () => {
  const job = { id: 'j1', status: 'running', title: 'IGOR', input: 'https://x', resource: { kind: 'album', id: 'a2' } };
  const rows = [recordRow('albums', rec('a1', 5)), recordRow('albums', rec('a2', 4)), stationRow(st('s1', 3))];
  assert.deepEqual(ids(withoutLive(rows, [job])), ['albums:a1', 'station:s1']);
  const known = new Map([['albums:a2', rec('a2', 4)]]);
  const row = liveRow(job, known);
  assert.equal(row.id, 'albums:a2');
  assert.equal(row.record.url, 'https://x/a2', 'a record already read lends its fields');
  assert.equal(liveRow(job).record.active_job_id, 'j1');
  assert.equal(liveRow({ id: 's9', status: 'queued', type: 'station' }).id, 'station:s9');
  assert.ok(liveMatches(job, { type: 'album', q: 'igor' }));
  assert.ok(!liveMatches(job, { type: 'station', q: '' }));
});
