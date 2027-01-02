import test from 'node:test';
import assert from 'node:assert/strict';
import { jobProgress, progressCells } from '../static/js/lib/status.js';
import { resourceMark, markFields, markFraction } from '../static/js/lib/marks.js';
import { rowView } from '../static/js/lib/jobview.js';
import { recordView } from '../static/js/lib/records.js';
import { recordMenu, wholeAlbumLink } from '../static/js/lib/queue-rows.js';

const selection = { id: '10', wanted_all: false, tracks_wanted: 1, tracks_done: 0, release_track_count: 12, in_flight: 0.5 };
test('album bar advances across the run boundary and never claims completion for unknown releases', () => {
  const job = { type: 'album', title: 'Midnights', artist_name: 'Taylor Swift', total_items: 1, progress: 0.5, status: 'running', album_progress: selection };
  const liveProg = jobProgress(job);
  assert.equal(liveProg.fraction, 0.5 / 12);
  assert.equal(liveProg.aria, '0 of 12 tracks, 4% done');
  assert.equal(progressCells(job).length, 12);
  const settled = { ...job, status: 'completed', progress: 1, album_progress: { ...selection, tracks_done: 1, in_flight: 0 } };
  assert.equal(jobProgress(settled).fraction, 1 / 12);
  assert.equal(jobProgress(settled).aria, '1 of 12 tracks');
  assert.equal(rowView(settled).sub, 'Taylor Swift · Album');
  assert.ok(rowView(settled).progress);
  assert.match(rowView(settled).view.label, /1 of 12/);
  const unknown = { ...settled.album_progress, state: 'complete', release_track_count: 0 };
  assert.match(recordView(unknown).view.label, /1.*—/);
  assert.equal(progressCells({ ...settled, album_progress: unknown }), null);
  assert.equal(jobProgress({ ...job, album_progress: { ...selection, wanted_all: true, tracks_wanted: 10, withheld_count: 2 } }).total, 10);
});

test('remaining tracks uses the parent link and is absent on complete singles', () => {
  const r = { ...selection, state: 'complete', tracks_done: 1, url: 'https://music.apple.com/jp/album/m/10?i=21' };
  assert.equal(wholeAlbumLink(r), 'https://music.apple.com/jp/album/m/10');
  const offers = (record) => recordMenu(record).some((item) => item.id === 'remaining');
  assert.ok(offers(r) && offers({ ...r, release_track_count: 0 }));
  const widened = { ...r, wanted_all: true, tracks_wanted: 12 };
  assert.match(rowView({ type: 'album', status: 'completed', album_progress: widened }).view.label, /1 of 12/);
  assert.ok(!offers(widened));
  assert.ok(!offers({ ...r, release_track_count: 1 }) && !offers({ ...r, wanted_all: true }));
});

test('the album keeps its coverage when a live run precedes the library response', () => {
  const record = { ...selection, state: 'complete', tracks_done: 1 };
  assert.ok(recordMenu({ id: '10' }, { status: 'running', album_progress: selection }).some((item) => item.id === 'remaining'));
  const mark = markFields('album', '10', record);
  assert.equal(markFraction(resourceMark(mark, undefined, 1)), '1/12');
  const unknown = resourceMark({ ...mark, release_track_count: 0 });
  assert.equal(unknown.state, 'partial');
  assert.equal(markFraction(unknown), '1/—');
  assert.equal(resourceMark(mark, 'done').state, 'complete');
});
