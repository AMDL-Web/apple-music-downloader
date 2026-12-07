import test from 'node:test';
import assert from 'node:assert/strict';
import {
  OPTION_DEFAULTS,
  OPTION_KEYS,
  optionDefaults,
  buildOverrides,
  sanitizeOverrides,
  applyOverrides,
  choices,
  PRESETS,
  presetValues,
  presetOverrides,
  qualityText,
  customLabel,
  probeWarning,
  probedQuality,
  dockQuality,
  linkQuality,
  AAC_LC,
  rateLabel,
  SAMPLE_RATES,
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
  quality_priority: ['alac', 'aac-lc'],
  save_album_cover: true,
  save_artist_cover: true,
  save_playlist_cover: true,
};

test('the form edits quality only', () => {
  assert.deepEqual(OPTION_KEYS, ['quality_priority', 'codec_alternative', 'alac_max_sample_rate', 'alac_max_bit_depth']);
});

test('optionDefaults reads the edited keys from the server and nothing else', () => {
  const d = optionDefaults(SERVER);
  assert.deepEqual(Object.keys(d), OPTION_KEYS);
  assert.deepEqual(d, { ...OPTION_DEFAULTS, quality_priority: ['alac', 'aac-lc'] });
  for (const key of ['downloads_dir', 'max_attempts', 'embed_lyrics', 'cover_size']) assert.equal(key in d, false, key);
});

test('optionDefaults falls back per key', () => {
  const d = optionDefaults({ quality_priority: ['aac', 'bogus'], alac_max_sample_rate: 0 });
  assert.deepEqual(d.quality_priority, ['alac', 'aac-lc'], 'an unknown codec voids the list');
  assert.equal(d.alac_max_sample_rate, 192000);
  assert.deepEqual(optionDefaults(null), { ...OPTION_DEFAULTS, quality_priority: ['alac', 'aac-lc'] });
});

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

test('quality order matters', () => {
  const d = optionDefaults({ ...SERVER, quality_priority: ['alac', 'aac'] });
  assert.deepEqual(buildOverrides(d, { ...d, quality_priority: ['aac', 'alac'] }), { quality_priority: ['aac', 'alac'] });
});

test('invalid form values are never sent', () => {
  const d = optionDefaults(SERVER);
  assert.deepEqual(buildOverrides(d, { ...d, quality_priority: [], alac_max_bit_depth: -1 }), {});
});

test('sanitizeOverrides keeps only the edited keys with valid values', () => {
  const raw = { quality_priority: ['aac'], media_user_token: 'secret', bogus: 1, embed_cover: false, hooks: ['a'], force_overwrite: true };
  assert.deepEqual(sanitizeOverrides(raw), { quality_priority: ['aac'] });
  assert.deepEqual(sanitizeOverrides([1, 2]), {});
  assert.deepEqual(sanitizeOverrides(null), {});
});

test('applyOverrides lays overrides over the defaults', () => {
  const d = optionDefaults(SERVER);
  const form = applyOverrides(d, { quality_priority: ['aac'], force_overwrite: true, embed_cover: false });
  assert.deepEqual(form, { ...d, quality_priority: ['aac'] }, 'force_overwrite is gone since 2.0: a reset downloads again');
});

test('choices adds a server value outside the usual list', () => {
  assert.deepEqual(choices(SAMPLE_RATES, 32000), [...SAMPLE_RATES, 32000]);
  assert.equal(choices(SAMPLE_RATES, SAMPLE_RATES[0]), SAMPLE_RATES);
  assert.equal(rateLabel(44100), '44.1 kHz');
  assert.equal(rateLabel(192000), '192 kHz');
});

test('each preset maps to its overrides; following Settings sends none', () => {
  const d = optionDefaults(SERVER);
  assert.deepEqual(PRESETS.map((p) => p.id), ['follow', 'lossless', 'atmos', 'aac']);
  assert.deepEqual(presetOverrides(d, 'follow'), {});
  assert.deepEqual(presetOverrides(d, 'lossless'), {}, 'Settings already downloads ALAC with explicit AAC-LC fallback');
  assert.deepEqual(presetOverrides(d, 'atmos'), { quality_priority: ['ec3', 'alac', 'aac-lc'] });
  assert.deepEqual(presetOverrides(d, 'aac'), { quality_priority: ['aac', 'aac-lc'] });
  const strict = optionDefaults({ ...SERVER, quality_priority: ['ec3'], codec_alternative: false });
  assert.deepEqual(presetOverrides(strict, 'lossless'), { quality_priority: ['alac', 'aac-lc'], codec_alternative: true });
  assert.deepEqual(presetOverrides(strict, 'follow'), {});
});

test('the custom preset sends its edited quality keys, never other keys', () => {
  const d = optionDefaults(SERVER);
  const custom = { quality_priority: ['ec3', 'aac'], codec_alternative: false, alac_max_sample_rate: 48000, alac_max_bit_depth: 16, force_overwrite: true, embed_cover: false };
  assert.deepEqual(presetOverrides(d, 'custom', custom), { quality_priority: ['ec3', 'aac'], codec_alternative: false, alac_max_sample_rate: 48000, alac_max_bit_depth: 16 });
  assert.deepEqual(presetOverrides(d, 'custom', { quality_priority: [] }), {}, 'an empty codec list is never sent');
  assert.deepEqual(presetOverrides(d, 'bogus'), {});
});

test('qualityText, customLabel and probeWarning say what a download gets', () => {
  const d = optionDefaults(SERVER);
  assert.equal(qualityText(d), 'ALAC (lossless) up to 24-bit / 192 kHz, then AAC-LC (Web 256k)');
  assert.equal(qualityText(presetValues(d, 'atmos')), 'Dolby Atmos, then ALAC (lossless) up to 24-bit / 192 kHz, then AAC-LC (Web 256k)');
  assert.equal(qualityText({ ...d, quality_priority: ['aac', 'alac'], codec_alternative: false }), 'AAC only');
  assert.equal(customLabel({ quality_priority: ['ec3', 'alac', 'aac-lc'] }), 'Custom: Dolby Atmos, ALAC, AAC-LC');
  const slots = [
    { id: 'alac', tracks: 12, total: 12 },
    { id: 'ec3', tracks: 0, total: 12 },
    { id: 'aac-binaural', tracks: 3, total: 12 },
  ];
  assert.equal(probeWarning(presetValues(d, 'atmos'), slots), 'Dolby Atmos not offered');
  assert.equal(probeWarning(presetValues(d, 'lossless'), slots), '');
  assert.equal(probeWarning({ quality_priority: ['aac-binaural'] }, slots), 'AAC binaural on 3 of 12 tracks');
  assert.equal(probeWarning(d, []), '');
  const probed = [
    { id: 'alac', tracks: 12, total: 12, best: '24-bit / 44.1\u00a0kHz · 1,580\u00a0kbps · 2\u00a0ch' },
    { id: 'ec3', tracks: 0, total: 12, best: '' },
  ];
  assert.deepEqual(probedQuality(presetValues(d, 'atmos'), probed), { text: 'ALAC (lossless), 24-bit / 44.1\u00a0kHz', warning: 'Dolby Atmos not offered' });
  assert.equal(probedQuality({ ...presetValues(d, 'atmos'), codec_alternative: false }, probed).text, 'nothing', 'no fallback when disabled');
  assert.equal(probedQuality({ ...presetValues(d, 'atmos'), quality_priority: ['ec3'] }, probed).text, 'nothing', 'no implicit AAC-LC fallback when unlisted');
  assert.equal(probedQuality({ ...presetValues(d, 'atmos'), quality_priority: ['ec3', 'aac-lc'] }, probed).text, 'AAC-LC, 256 kbps', 'explicit AAC-LC fallback works');
});

test('the dock says what the links will download once read, else what the choice asks for', () => {
  const d = optionDefaults(SERVER);
  const cd = { text: 'ALAC (lossless), 16-bit / 44.1\u00a0kHz', warning: '' };
  const hires = { text: 'ALAC (lossless), 24-bit / 96\u00a0kHz', warning: '' };
  assert.equal(dockQuality(d, [cd]), 'Will download: ALAC (lossless), 16-bit / 44.1\u00a0kHz', 'as the row says it');
  assert.equal(dockQuality(d, [cd, cd]), 'Will download: ALAC (lossless), 16-bit / 44.1\u00a0kHz');
  assert.equal(dockQuality(d, [cd, null]), 'Asks for ALAC (lossless) up to 24-bit / 192 kHz, then AAC-LC (Web 256k)', 'a link not read yet: the ceiling, said as one');
  assert.equal(dockQuality(d, [cd, hires]), 'Asks for ALAC (lossless) up to 24-bit / 192 kHz, then AAC-LC (Web 256k)', 'links that differ');
  assert.equal(dockQuality(d, []), 'Asks for ALAC (lossless) up to 24-bit / 192 kHz, then AAC-LC (Web 256k)');
  assert.equal(dockQuality(null, [cd]), '');
});

test('linkQuality: the probe once read, else AAC-LC where the traits rule out enhanced formats and aac-lc is configured', () => {
  const d = optionDefaults(SERVER);
  const lossy = { audio_traits: ['lossy-stereo'] };
  assert.deepEqual(linkQuality(d, null, lossy), { text: AAC_LC, warning: '' });
  assert.equal(linkQuality({ ...d, quality_priority: ['alac'] }, null, lossy), null, 'without aac-lc in priority, no AAC-LC claim');
  assert.equal(linkQuality(d, null, { audio_traits: ['lossless', 'lossy-stereo'] }), null, 'lossless: what it gets needs the probe');
  assert.equal(linkQuality(d, null, { audio_traits: ['atmos', 'lossy-stereo'] }), null);
  assert.equal(linkQuality(d, null, {}), null, 'no traits, no claim');
  assert.equal(linkQuality(d, null, undefined), null);
  assert.equal(linkQuality({ ...d, codec_alternative: false }, null, lossy), null, 'without the fallback it could fail, so no claim');
  assert.equal(linkQuality(null, null, lossy), null);
  const none = { tracks: [{ song: { id: '1', name: 'One' }, qualities: [{ id: 'alac', available: false }] }] };
  assert.equal(linkQuality(d, none, { audio_traits: ['lossless'] }).text, AAC_LC, 'the probe wins over the traits');
  assert.equal(linkQuality({ ...d, quality_priority: ['alac'] }, none, { audio_traits: ['lossless'] }).text, 'nothing');
  assert.equal(dockQuality(d, [linkQuality(d, null, lossy)]), `Will download: ${AAC_LC}`);
});

test('codec labels and ALAC choices match the Settings fields', async () => {
  const { fieldByKey } = await import('../static/js/lib/settings.js');
  const { CODECS, SAMPLE_RATES, BIT_DEPTHS } = await import('../static/js/lib/overrides.js');
  assert.deepEqual(CODECS.map((c) => [c.value, c.label]), fieldByKey('download.quality_priority').options.map((o) => [o.value, o.label]));
  assert.deepEqual(SAMPLE_RATES, fieldByKey('download.alac_max_sample_rate').options.map((o) => o.value));
  assert.deepEqual(BIT_DEPTHS, [16, 24]);
  assert.ok(CODECS.every((c) => c.hint), 'every codec has a description');
});
