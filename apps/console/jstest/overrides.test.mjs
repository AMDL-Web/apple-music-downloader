import test from 'node:test';
import assert from 'node:assert/strict';
import {
  AAC_LC,
  optionDefaults,
  buildOverrides,
  sanitizeOverrides,
  PRESETS,
  presetOverrides,
  probedQuality,
  linkQuality,
} from '../static/js/lib/overrides.js';

// The download section GET /api/v1/config answers in simulate mode (paths trimmed).
const SERVER = {
  alac_max_bit_depth: 24,
  alac_max_sample_rate: 192000,
  check_integrity: true,
  codec_alternative: true,
  cover_format: 'jpg',
  cover_size: '5000x5000',
  downloads_dir: '/data/downloads',
  embed_cover: true,
  embed_lyrics: true,
  lyrics_extras: [],
  lyrics_files: [],
  lyrics_timing: 'line',
  max_attempts: 3,
  quality_priority: ['alac', 'aac', 'aac-classic'],
  save_album_cover: true,
  save_artist_cover: true,
  save_playlist_cover: true,
};

test('the form at its defaults sends no overrides', () => {
  const d = optionDefaults(SERVER);
  assert.deepEqual(buildOverrides(d, { ...d }), {});
});

test('only changed options are sent, with their exact values', () => {
  const d = optionDefaults(SERVER);
  const v = {
    ...d,
    quality_priority: ['ec3', 'alac'],
    codec_alternative: false,
    alac_max_sample_rate: 48000,
  };
  assert.deepEqual(buildOverrides(d, v), {
    quality_priority: ['ec3', 'alac'],
    codec_alternative: false,
    alac_max_sample_rate: 48000,
  });
});

test('quality order matters and invalid form values are never sent', () => {
  const d = optionDefaults({ ...SERVER, quality_priority: ['alac', 'aac'] });
  assert.deepEqual(buildOverrides(d, { ...d, quality_priority: ['aac', 'alac'] }), { quality_priority: ['aac', 'alac'] });
  assert.deepEqual(buildOverrides(d, { ...d, quality_priority: [], alac_max_bit_depth: -1 }), {});
});

test('sanitizeOverrides keeps only the edited keys with valid values', () => {
  const raw = { quality_priority: ['aac'], media_user_token: 'secret', bogus: 1, embed_cover: false, hooks: ['a'], force_overwrite: true };
  assert.deepEqual(sanitizeOverrides(raw), { quality_priority: ['aac'] });
  assert.deepEqual(sanitizeOverrides([1, 2]), {});
  assert.deepEqual(sanitizeOverrides(null), {});
});

test('each preset maps to its overrides; following Settings sends none', () => {
  const d = optionDefaults(SERVER);
  assert.deepEqual(PRESETS.map((p) => p.id), ['follow', 'lossless', 'atmos', 'aac']);
  assert.deepEqual(presetOverrides(d, 'follow'), {});
  assert.deepEqual(presetOverrides(d, 'lossless'), {}, 'Settings already downloads ALAC with explicit AAC fallback');
  assert.deepEqual(presetOverrides(d, 'atmos'), { quality_priority: ['ec3', 'alac', 'aac', 'aac-classic'] });
  assert.deepEqual(presetOverrides(d, 'aac'), { quality_priority: ['aac', 'aac-classic', 'he'] });
  const strict = optionDefaults({ ...SERVER, quality_priority: ['ec3'], codec_alternative: false });
  assert.deepEqual(presetOverrides(strict, 'lossless'), { quality_priority: ['alac', 'aac', 'aac-classic'], codec_alternative: true });
  assert.deepEqual(presetOverrides(strict, 'follow'), {});
});

test('the custom preset sends its edited quality keys, never other keys', () => {
  const d = optionDefaults(SERVER);
  const custom = { quality_priority: ['ec3', 'aac'], codec_alternative: false, alac_max_sample_rate: 48000, alac_max_bit_depth: 16, force_overwrite: true, embed_cover: false };
  assert.deepEqual(presetOverrides(d, 'custom', custom), { quality_priority: ['ec3', 'aac'], codec_alternative: false, alac_max_sample_rate: 48000, alac_max_bit_depth: 16 });
  assert.deepEqual(presetOverrides(d, 'custom', { quality_priority: [] }), {}, 'an empty codec list is never sent');
  assert.deepEqual(presetOverrides(d, 'bogus'), {});
});

test('codec labels and ALAC choices match the Settings fields', async () => {
  const { fieldByKey } = await import('../static/js/lib/settings.js');
  const { CODECS, SAMPLE_RATES, BIT_DEPTHS } = await import('../static/js/lib/overrides.js');
  assert.deepEqual(CODECS.map((c) => [c.value, c.label]), fieldByKey('download.quality_priority').options.map((o) => [o.value, o.label]));
  assert.deepEqual(SAMPLE_RATES, fieldByKey('download.alac_max_sample_rate').options.map((o) => o.value));
  assert.deepEqual(BIT_DEPTHS, [16, 24]);
  assert.ok(CODECS.every((c) => c.hint), 'every codec has a description');
});

test('all four music video override fields round-trip cleanly and reject invalid enums', async () => {
  const { applyOverrides } = await import('../static/js/lib/overrides.js');
  const d = optionDefaults({
    ...SERVER,
    music_video_quality: '2160p',
    music_video_codec: 'hevc',
    music_video_dynamic_range: 'hdr',
    music_video_audio: 'aac',
  });
  const wanted = {
    music_video_quality: '1080p',
    music_video_codec: 'h264',
    music_video_dynamic_range: 'sdr',
    music_video_audio: 'atmos',
  };
  const sanitized = sanitizeOverrides({ ...wanted, music_video_extra: 'drop' });
  assert.deepEqual(sanitized, wanted);

  const merged = applyOverrides(d, sanitized);
  assert.deepEqual(buildOverrides(d, merged), wanted);

  // Invalid MV enum values are rejected instead of forwarded.
  assert.deepEqual(
    sanitizeOverrides({
      music_video_quality: '8k',
      music_video_codec: 'vp9',
      music_video_dynamic_range: 'hlg',
      music_video_audio: 'flac',
    }),
    {},
  );
  // Case-insensitive + alias normalization stays lossless.
  assert.deepEqual(
    sanitizeOverrides({
      music_video_quality: ' 4K ',
      music_video_codec: ' HEVC ',
      music_video_dynamic_range: ' DV ',
      music_video_audio: ' AC3 ',
    }),
    {
      music_video_quality: '2160p',
      music_video_codec: 'hevc',
      music_video_dynamic_range: 'dv',
      music_video_audio: 'ac3',
    },
  );
});

test('retired aac-lc normalizes to aac, probedQuality drops fake fallback, and aac-classic shows bitrate', () => {
  assert.equal(AAC_LC, 'AAC-LC, 256 kbps');
  assert.deepEqual(sanitizeOverrides({ quality_priority: ['alac', 'aac-lc'] }), { quality_priority: ['alac', 'aac'] });
  assert.deepEqual(sanitizeOverrides({ quality_priority: ['aac-lc', 'aac'] }), { quality_priority: ['aac'] });
  assert.deepEqual(sanitizeOverrides({ quality_priority: ['aac', 'aac'] }), {});

  const d = optionDefaults({ ...SERVER, quality_priority: ['alac', 'aac-lc'] });
  assert.deepEqual(d.quality_priority, ['alac', 'aac']);
  assert.deepEqual(buildOverrides(d, { ...d, quality_priority: ['alac', 'aac-lc'] }), {});

  // Unoffered codecs return 'nothing' rather than fabricating AAC-LC.
  const emptySlots = [{ id: 'alac', tracks: 0, total: 1, best: '' }];
  assert.equal(probedQuality({ quality_priority: ['alac', 'aac'], codec_alternative: true }, emptySlots).text, 'nothing');

  // aac-classic selects bitrate instead of sample rate; codec_alternative=false checks only the first codec.
  const classicSlots = [
    { id: 'alac', tracks: 0, total: 1, best: '' },
    { id: 'aac-classic', tracks: 1, total: 1, best: '44.1\u00a0kHz · 256\u00a0kbps · 2\u00a0ch' },
  ];
  assert.equal(probedQuality({ quality_priority: ['alac', 'aac-classic'], codec_alternative: true }, classicSlots).text, 'AAC Classic, 256\u00a0kbps');
  assert.equal(probedQuality({ quality_priority: ['alac', 'aac-classic'], codec_alternative: false }, classicSlots).text, 'nothing');

  // linkQuality returns null until probed, even when preview audio_traits have no enhanced formats.
  assert.equal(linkQuality({ quality_priority: ['alac', 'aac-lc'], codec_alternative: true }, null, { type: 'album', audio_traits: ['digital-master'] }), null);
  const probe = { tracks: [{ qualities: [{ id: 'aac', available: true, sample_rate: 44100, bitrate: 256000, channels: 2 }] }] };
  assert.equal(linkQuality({ quality_priority: ['alac', 'aac-lc'], codec_alternative: true }, probe, { type: 'album' }).text, 'AAC, 256\u00a0kbps');
});
