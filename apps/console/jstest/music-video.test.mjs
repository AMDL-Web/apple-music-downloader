import test from 'node:test';
import assert from 'node:assert/strict';

import { hitView } from '../static/js/lib/search.js';
import { previewFacts, qualitySpecParts } from '../static/js/lib/lookup.js';
import { typeLabel, codecLabel, artworkUrl, artworkSrcset, jobFacts } from '../static/js/lib/format.js';
import { kindPath, applyResourceFeed, withLatest, resourceMark } from '../static/js/lib/marks.js';
import { parseHash, recordHash, queueFilters } from '../static/js/lib/route.js';
import { tabStreams, liveMatches, liveRow, recordLink, tabCounts } from '../static/js/lib/queue-rows.js';
import { clearCounts } from '../static/js/lib/queue-clear.js';
import { kindWord } from '../static/js/lib/records.js';
import { openRecordLabel } from '../static/js/lib/jobactions.js';
import { optionDefaults, buildOverrides, probedQuality, linkQuality } from '../static/js/lib/overrides.js';
import { isCodecDowngrade, codecFallbackView, jobProgress } from '../static/js/lib/status.js';
import { rowView } from '../static/js/lib/jobview.js';
import { videoState, videoStill, videoSpecs, videoSubtitle } from '../static/js/lib/music-video.js';
import { downloadAsks, againCall } from '../static/js/lib/download-ask.js';

test('video artwork stays wide at every density and never reuses the album fallback', () => {
  const url = 'https://example.org/{w}x{h}mv.jpg';
  assert.equal(artworkUrl(url, 96, 'webp', true), 'https://example.org/96x54mv.webp');
  assert.equal(artworkSrcset(url, [96, 192], true), 'https://example.org/96x54mv.webp 96w, https://example.org/192x108mv.webp 192w');
  assert.equal(artworkUrl(url, 96), 'https://example.org/96x96mv.webp');
  const signed = 'https://example.org/cover.jpg?expires=12345';
  assert.equal(artworkUrl(signed, 96, 'webp', true), signed);
  const video = { kind: 'music-video', artwork_url: url };
  assert.equal(videoStill(video, url), '');
  assert.equal(videoStill(video, signed), url);
  assert.equal(videoStill({ ...video, kind: 'song' }, signed), '');
});

test('live row and record share duration; one-file progress is never a track count', () => {
  const record = { artist_name: 'North', duration_ms: 198000 };
  const job = { type: 'music-video', artist_name: record.artist_name, title: 'Sky', total_items: 1, status: 'queued' };
  assert.equal(rowView(job, '', record).sub, videoSubtitle(record));
  assert.equal(jobProgress(job).text, '');
  assert.equal(jobProgress({ ...job, status: 'running', progress: 0.54 }).text, '54%');
  const done = { ...job, status: 'completed', completed_items: 1 };
  assert.doesNotMatch(jobProgress(done).aria, /track|1\s*\/\s*1/);
  assert.equal(jobFacts(done).tracks, '');
  assert.equal(rowView(done).sub, 'North · MV');
  assert.equal(rowView({ ...done, type: 'album' }).sub, 'North · 1 track');
});

test('file details are tied to the saved main slot, not an older attempt or requested quality', () => {
  const slot = { slot: 'main', audio_state: 'done', last_job_id: 'latest', quality_label: '1080p', codec: 'h264', file_size: 135500000 };
  const record = { file: slot, tracks: [{ files: [{ slot: 'other', quality_label: 'SD' }, slot] }] };
  const detail = {
    job: { id: 'old', status: 'completed' },
    items: [{ status: 'completed', codec: 'hevc', quality_label: '2160p', status_message: 'selected 4K', output_path: '/old.m4v' }],
  };
  assert.equal(videoSpecs(videoState(record, detail).file), '1080p · H.264 · 135.5 MB');
  assert.equal(videoSpecs(videoState(record, detail, true).file), '2160p · HEVC');
  assert.equal(videoState(record, detail, true).file.path, '/old.m4v');
  slot.audio_state = 'missing';
  assert.equal(videoState(record, detail).file, undefined);
  assert.ok(videoState(record, detail).error);
  const run = { job: { id: 'next', status: 'running' }, items: [{ status: 'downloading', status_message: '1080p' }] };
  assert.deepEqual(videoState({ ...record, active_job_id: 'next' }, run), { live: true });
  run.job.status = 'failed';
  run.job.error = 'failed';
  run.items[0] = { status: 'failed', error: 'disk full' };
  assert.deepEqual(videoState(record, run, true), { error: 'disk full' });
  assert.equal(videoSpecs(videoState(null, run, true).file), '');
});

test('re-downloading a video confirms replacement but never offers unsupported audio slots', () => {
  const input = { type: 'music-video', traits: ['lossless', 'atmos'], priority: ['alac', 'ec3'] };
  assert.deepEqual(downloadAsks(input).codecs, []);
  const asks = downloadAsks({ ...input, again: 1 });
  assert.equal(asks.again, 1);
  assert.deepEqual(asks.slots, []);
  assert.equal(againCall({ slot: asks.slots[0] }).call, 'reset');
  assert.deepEqual(downloadAsks({ ...input, type: 'album' }).codecs, input.priority);
});

test('catalog marks follow file replacements and never infer video quality from audio traits', () => {
  const resource = { kind: 'music-video', id: '1', state: 'complete', tracks_done: 1, file: { codec: 'h264', quality_label: '720p' } };
  const news = (file) => applyResourceFeed(new Map(), [{
    type: 'resource_updated', resource_kind: resource.kind, resource_id: resource.id, resource: { ...resource, file },
  }]);
  const specs = (fresh) => videoSpecs(resourceMark(withLatest(resource, fresh)).resource.file);
  assert.equal(specs(null), '720p · H.264');
  assert.equal(specs(news({ codec: 'hevc', quality_label: '1080p' })), '1080p · HEVC');
  assert.equal(specs(news(undefined)), '');
  assert.equal(linkQuality({ quality_priority: ['aac-lc'] }, null, { type: 'music-video', audio_traits: ['stereo'] }), null);
});

test('music-video search hit and lookup preview render artist, album, and duration without track count', () => {
  const hv = hitView({
    id: '159000111',
    type: 'music-video',
    name: 'Hero',
    artist_name: 'YOASOBI',
    album_name: 'THE BOOK 3',
    duration_ms: 195000,
  });
  assert.deepEqual(
    hv.facts.map((f) => [f.key, f.text]),
    [
      ['artist', 'YOASOBI'],
      ['album', 'THE BOOK 3'],
      ['length', '3:15'],
    ],
  );

  const pf = previewFacts({
    type: 'music-video',
    title: 'Hero',
    artist_name: 'YOASOBI',
    album_name: 'THE BOOK 3',
    track_count: 1,
    duration_ms: 195000,
    release_date: '2023-09-29',
  });
  assert.equal(pf.album, 'THE BOOK 3');
  assert.equal(pf.facts.some((f) => f.key === 'tracks'), false);
  assert.deepEqual(
    pf.facts.find((f) => f.key === 'length'),
    { key: 'length', text: '3:15' },
  );
});

test('music-video quality spec, codec labels, and probedQuality handle video tiers', () => {
  assert.equal(typeLabel('music-video'), 'Music video');
  assert.equal(codecLabel({ codec: 'h264' }), 'H.264');
  assert.equal(codecLabel({ codec: 'hevc' }), 'HEVC');
  assert.deepEqual(qualitySpecParts({ resolution: '1080p', bitrate: 5400000 }), ['1080p', '5,400\u00a0kbps']);

  const defaults = optionDefaults({});
  assert.equal(defaults.music_video_quality, '2160p');
  assert.deepEqual(buildOverrides(defaults, { ...defaults, music_video_quality: '720p' }), { music_video_quality: '720p' });

  const slots = [
    { id: '1080p', label: '1080p HD', codec: 'h264', tracks: 1, total: 1, best: '5,400\u00a0kbps' },
    { id: '720p', label: '720p HD', codec: 'h264', tracks: 1, total: 1, best: '2,800\u00a0kbps' },
  ];
  assert.equal(probedQuality(defaults, slots).text, '1080p HD (H.264, 5,400\u00a0kbps)');
  assert.equal(probedQuality({ ...defaults, music_video_quality: '720p' }, slots).text, '720p HD (H.264, 2,800\u00a0kbps)');
  assert.equal(probedQuality({ ...defaults, music_video_quality: '480p' }, slots).warning, '480p not offered');

  // Matches classic.OrderClassicAssets preference order when asked tier is absent:
  // requesting 480p with only 1080p and SD offered picks SD, not 1080p.
  const sparseSlots = [
    { id: '1080p', label: '1080p HD', tracks: 1, total: 1 },
    { id: 'sd', label: 'SD', tracks: 1, total: 1 },
  ];
  const sparsePick = probedQuality({ ...defaults, music_video_quality: '480p' }, sparseSlots);
  assert.equal(sparsePick.text, 'SD');
  assert.equal(sparsePick.warning, '480p not offered');

  // Video quality tier downgrade detection matches Go domain.IsCodecDowngrade.
  assert.equal(isCodecDowngrade('1080p', '720p'), true);
  assert.equal(isCodecDowngrade('720p', '480p'), true);
  assert.equal(isCodecDowngrade('720p', '1080p'), false);
  const fb = codecFallbackView({ requested_codec: '1080p', actual_codec: '720p', reason: '404' });
  assert.equal(fb.isDowngrade, true);
  assert.equal(fb.role, 'warning');
  assert.equal(fb.badge, 'Downgraded · 720p');
});

test('music-video records integrate cleanly across routing, streams, counts, and labels', () => {
  assert.equal(kindPath('music-video'), 'music-videos');
  assert.equal(kindPath('music-videos'), 'music-videos');
  assert.equal(kindWord('music-videos', 1), 'music video');
  assert.equal(kindWord('music-videos', 2), 'music videos');
  assert.equal(openRecordLabel({ resource: { kind: 'music-video', id: '159' } }), 'Open music video');

  const h = recordHash('music-video', '159000111');
  assert.equal(h, '#/queue/music-videos/159000111');
  assert.deepEqual(parseHash(h).record, { kind: 'music-videos', id: '159000111' });
  assert.equal(queueFilters({ type: 'music-video' }).type, 'music-video');
  assert.deepEqual(tabStreams({ tab: 'all', type: '' }), ['albums', 'playlists', 'music-videos', 'stations']);
  assert.deepEqual(tabStreams({ tab: 'all', type: 'music-video' }), ['music-videos']);
  assert.equal(recordLink('music-videos', { id: '159', pinned_storefront: 'jp' }), 'https://music.apple.com/jp/music-video/159');

  const mvJob = { id: 'job_mv1', type: 'music-video', title: 'Hero', resource: { kind: 'music-video', id: '159' } };
  assert.equal(liveMatches(mvJob, { type: 'music-video', q: '' }), true);
  assert.equal(liveMatches(mvJob, { type: 'station', q: '' }), false);
  assert.equal(liveRow(mvJob).id, 'music-videos:159');

  const summary = {
    albums: { total: 2, states: { complete: 2 }, flags: {} },
    playlists: { total: 1, states: { complete: 1 }, flags: {} },
    music_videos: { total: 3, states: { complete: 2 }, flags: { failed: 1 } },
    pending: { pending: 0, failed: 0 },
  };
  const counts = tabCounts({
    summary,
    failedRecords: { albums: 0, playlists: 0, music_videos: 1 },
    stations: { total: 0, completed: 0, failed: 0 },
    pendingFailed: 0,
    feed: { queued: 0, running: 0 },
  });
  assert.equal(counts.all, 6);
  assert.equal(counts.done, 5);
  assert.equal(counts.failed, 1);
  assert.equal(clearCounts({ summary, counts, stations: {}, feed: { queued: 0, running: 0 } }).history, 6);
});
