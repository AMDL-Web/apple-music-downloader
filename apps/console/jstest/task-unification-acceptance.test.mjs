import test from 'node:test';
import assert from 'node:assert/strict';

import { recordView, trackCountText } from '../static/js/lib/records.js';
import { HOOK_TYPES, hookWrite } from '../static/js/lib/hook-presets.js';
import { previewSeed, seedJob } from '../static/js/lib/submit.js';

test('Option B: partial album shows whole-album partial coverage while 1-track single shows Downloaded', () => {
  const partial12 = {
    id: 'alb-12',
    name: 'Midnights',
    state: 'complete',
    resolved_at: '2026-11-01T00:00:00Z',
    wanted_all: false,
    tracks_wanted: 1,
    tracks_done: 1,
    release_track_count: 12,
    withheld_count: 0,
  };
  const v12 = recordView(partial12);
  assert.notEqual(v12.view.label, 'Downloaded', '1 of 12 partial album must not show Downloaded');
  assert.match(v12.view.label, /1\s*(of|\/)\s*12/i, `expected 1/12 partial label, got ${v12.view.label}`);
  assert.match(trackCountText(partial12), /12/, `trackCountText should reflect album total 12, got ${trackCountText(partial12)}`);

  const withheld = {
    ...partial12,
    release_track_count: 12,
    withheld_count: 2,
  };
  const vw = recordView(withheld);
  assert.match(vw.view.label, /1\s*(of|\/)\s*10/i, `expected 1/10 with 2 withheld, got ${vw.view.label}`);

  const singleRelease = {
    ...partial12,
    id: 'alb-1',
    release_track_count: 1,
  };
  assert.equal(recordView(singleRelease).view.label, 'Downloaded', '1-track single release must show Downloaded');
});

test('HOOK_TYPES removes song/artist while hookWrite preserves existing legacy filters', () => {
  const ids = HOOK_TYPES.map((t) => t.id);
  assert.ok(!ids.includes('song'), `HOOK_TYPES must not include song: ${ids}`);
  assert.ok(!ids.includes('artist'), `HOOK_TYPES must not include artist: ${ids}`);
  assert.ok(ids.includes('album') && ids.includes('playlist') && ids.includes('music-video'));

  for (const legacy of [['song'], ['artist'], ['album', 'song']]) {
    const res = hookWrite(
      {
        editing: 'legacy-hook',
        events: ['job_finished'],
        types: legacy,
        skipEmpty: false,
      },
      [{ name: 'legacy-hook' }],
    );
    assert.equal(res.error, undefined);
    for (const item of legacy) {
      assert.ok(res.body.job_types.includes(item), `hookWrite dropped legacy type ${item}: ${JSON.stringify(res.body.job_types)}`);
    }
  }
});

test('seedJob does not overwrite an album job title with a song preview title', () => {
  const songPreview = previewSeed({
    type: 'song',
    title: 'One Last Kiss',
    album_name: 'SCIENCE FICTION',
    artist_name: 'Hikaru Utada',
    artwork_url: 'https://example.com/art.jpg',
  });
  const untitledAlbumJob = {
    id: 'job-1',
    type: 'album',
    title: '',
    resource: { kind: 'album', id: '1736889999' },
  };
  const seeded = seedJob(untitledAlbumJob, songPreview);
  assert.notEqual(seeded.title, 'One Last Kiss', 'song preview title must not masquerade as album job title');
});
