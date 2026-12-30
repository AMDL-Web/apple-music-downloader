import test from 'node:test';
import assert from 'node:assert/strict';
import { lyricsFileSwitch, lyricsExtrasMode, lyricsExtrasList } from '../static/js/lib/lyrics-settings.js';
import { FIELDS, FIELD_KEYS, FIELD_GROUP_LABELS, NOT_EDITED, BY_KEY, fieldByKey, fieldDisabled, alacRepairRemoteActive, localAccountMissing, valueLabel } from '../static/js/lib/settings.js';
import { SETTINGS_SECTIONS, SETTINGS_GROUPS, sectionById, groupById } from '../static/js/lib/settings-sections.js';
import { paletteItems } from '../static/js/lib/palette.js';
import {
  flattenConfig,
  sameValue,
  changedKeys,
  pruneCleanDraft,
  setDraftValue,
  buildPatch,
  draftAfterSave,
  parseLockedKey,
  keysInMessage,
  fieldErrors,
  validateDraft,
  parseNumberInput,
  fieldWarning,
  savedWarnings,
  crossFieldWarnings,
  crossFieldWarningAction,
  diffConfig,
  splitReloadError,
  portableImportSummary,
  firstErrorKey,
  rangeError,
  createCustomSelectState,
  reduceCustomSelect,
  viewCustomSelect,
  REMOTE_RATE_LIMIT_KEY,
  normalizeWrapperAddress,
  remoteRateLimitState,
  clearSuppressedRateLimit,
} from '../static/js/lib/settings-draft.js';
import { templateInvalidSpecs, templateUnknownVars, templateExample, templateKind, formatReleaseDate } from '../static/js/lib/settings-template.js';
import { wrapperUnreachable } from '../static/js/lib/settings-account.js';
import { ApiError } from '../static/js/api.js';
import { readFileSync } from 'node:fs';

// A trimmed GET /api/v1/config "config" as the preview server returned it.
const CONFIG = {
  catalog: { album_track_url_mode: 'song', motion_artwork_enabled: true },
  download: { max_attempts: 3, quality_priority: ['alac'], lyrics_extras: [], cover_size: '5000x5000', downloads_dir: '/data/downloads' },
  library_sync: { enabled: false, interval_minutes: 15 },
  logging: { access_log: false, level: 'info' },
  simulate: { enabled: true, max_speed_kbps: 4096, min_speed_kbps: 512 },
};

test('sections and fields: every field names a section, keys are unique dotted literals', () => {
  const ids = new Set(SETTINGS_SECTIONS.map((s) => s.id));
  for (const id of [...ids, ...SETTINGS_GROUPS.map((g) => g.id)]) assert.match(id, /^[a-z][a-z0-9_]*$/, 'settingsSection accepts the id');
  assert.equal(new Set(FIELD_KEYS).size, FIELD_KEYS.length);
  for (const f of FIELDS) {
    assert.ok(ids.has(f.section), `${f.key} names an unknown section`);
    assert.match(f.key, /^[a-z_]+\.[a-z0-9_]+$/);
    assert.ok(f.label, `${f.key} has a label`);
    if (f.group) {
      const navGroup = groupById(f.group);
      if (navGroup) {
        assert.equal(navGroup.section, f.section, `${f.key} names a group of another section`);
      } else {
        assert.ok(FIELD_GROUP_LABELS[f.group], `${f.key} names an unknown field group "${f.group}"`);
      }
    }
    if (f.type === 'select' || f.type === 'list' || f.type === 'set') assert.ok(f.options.length > 0, `${f.key} has options`);
  }
  for (const [k, reason] of Object.entries(NOT_EDITED)) {
    assert.match(k, /^[a-z_]+\.[a-z0-9_]+$/);
    assert.ok(typeof reason === 'string' && reason.length > 0, `${k} has a reason`);
    assert.ok(!BY_KEY.has(k), `${k} is not both edited and NOT_EDITED`);
  }
  assert.equal(sectionById('nope').id, 'account', 'the first section');
  assert.equal(sectionById('account').id, 'account');
});

test('retired section ids and fields open the section that holds them now', () => {
  for (const [old, now] of [
    ['advanced', 'jobs'],
    ['downloading', 'jobs'],
    ['apple_requests', 'lyrics_artwork'],
    ['simulate', 'server'],
    ['config_file', 'server'],
    ['library_sync', 'library_sync'],
    ['logging', 'logging'],
    ['downloads', 'quality'],
    ['artwork', 'lyrics_artwork'],
    ['lyrics', 'lyrics_artwork'],
    ['catalog', 'account'],
    ['files', 'files'],
  ]) {
    assert.equal(sectionById(old).id, now, old);
  }
  // A field wins over the section named next to it (old links and bookmarks).
  assert.equal(sectionById('catalog', 'catalog.default_storefront').id, 'account');
  assert.equal(sectionById('downloads', 'download.max_attempts').id, 'jobs');
  assert.equal(sectionById('advanced', 'download.temp_dir').id, 'files');
  assert.equal(sectionById('advanced', 'catalog.motion_artwork_enabled').id, 'lyrics_artwork');
  assert.equal(sectionById('catalog', 'catalog.album_track_url_mode').id, 'jobs');
  assert.equal(sectionById('quality', 'not.a_key').id, 'quality');
  const coverHits = paletteItems('cover');
  assert.ok(coverHits.some((it) => it.field === 'download.cover_size' && it.sub === 'Lyrics & artwork › Static covers'));
  const storefrontHits = paletteItems('storefront');
  assert.ok(storefrontHits.some((it) => it.field === 'catalog.default_storefront' && it.sub === 'Account › Catalog preferences'));
});

test('dependent fields are disabled, never hidden, while what they need is off', () => {
  const at = (values) => (k) => values[k];
  assert.equal(fieldDisabled('wrapper.enabled', at({ 'wrapper.address': '' })), true);
  assert.equal(fieldDisabled('wrapper.enabled', at({ 'wrapper.address': 'https://wrapper.example.com' })), false);
  assert.equal(fieldDisabled('wrapper.max_requests_per_second', at({ 'wrapper.address': '', 'wrapper.enabled': true })), true);
  assert.equal(fieldDisabled('wrapper.max_requests_per_second', at({ 'wrapper.address': 'https://wrapper.example.com', 'wrapper.enabled': false })), true);
  assert.equal(fieldDisabled('wrapper.max_requests_per_second', at({ 'wrapper.address': 'https://wrapper.example.com', 'wrapper.enabled': true })), false);
  assert.equal(fieldDisabled('download.alac_max_bit_depth', at({ 'download.quality_priority': ['ec3', 'aac'] })), true);
  assert.equal(fieldDisabled('download.alac_max_bit_depth', at({ 'download.quality_priority': ['ec3', 'alac'] })), false);
  assert.equal(fieldDisabled('download.alac_escape_repair', at({ 'download.check_integrity': false })), true);
  assert.equal(fieldDisabled('download.alac_escape_repair', at({ 'download.check_integrity': true })), false);
  assert.equal(fieldDisabled('download.alac_repair_remote_enabled', at({ 'download.check_integrity': false })), true);
  assert.equal(fieldDisabled('download.alac_repair_remote_enabled', at({ 'download.check_integrity': true })), false);
  assert.equal(fieldDisabled('download.alac_repair_remote_url', at({ 'download.check_integrity': true, 'download.alac_repair_remote_enabled': false })), true);
  assert.equal(fieldDisabled('download.alac_repair_remote_url', at({ 'download.check_integrity': true, 'download.alac_repair_remote_enabled': true })), false);
  assert.equal(fieldDisabled('download.alac_repair_remote_token', at({ 'download.check_integrity': false, 'download.alac_repair_remote_enabled': true })), true);
  assert.equal(fieldDisabled('download.alac_repair_remote_mark', at({ 'download.check_integrity': true, 'download.alac_repair_remote_enabled': false })), true);
  assert.equal(fieldDisabled('download.alac_repair_remote_mark', at({ 'download.check_integrity': true, 'download.alac_repair_remote_enabled': true })), false);
  assert.equal(alacRepairRemoteActive({ download: { check_integrity: true, alac_repair_remote_enabled: true, alac_repair_remote_url: 'https://repair.example.com' } }), true);
  assert.equal(alacRepairRemoteActive({ download: { check_integrity: true, alac_repair_remote_enabled: false, alac_repair_remote_url: 'https://repair.example.com' } }), false);
  assert.equal(alacRepairRemoteActive({ download: { check_integrity: false, alac_repair_remote_enabled: true, alac_repair_remote_url: 'https://repair.example.com' } }), false);
  assert.equal(alacRepairRemoteActive({ download: { check_integrity: true, alac_repair_remote_enabled: true, alac_repair_remote_url: '' } }), false);
  assert.equal(fieldDisabled('library_sync.interval_minutes', at({ 'library_sync.enabled': false })), true);
  assert.equal(fieldDisabled('library_sync.interval_minutes', at({ 'library_sync.enabled': true })), false);
  assert.equal(fieldDisabled('download.embed_cover_size', at({ 'download.embed_cover': false })), true);
  assert.equal(fieldDisabled('download.embed_cover_format', at({ 'download.embed_cover': false })), true);
  assert.equal(fieldDisabled('download.embed_cover_size', at({ 'download.embed_cover': true })), false);
  assert.equal(fieldDisabled('download.motion_cover_quality', at({ 'download.motion_cover_files': [] })), true);
  assert.equal(fieldDisabled('download.motion_cover_quality', at({ 'download.motion_cover_files': ['square'] })), false);
  assert.equal(fieldDisabled('download.lyrics_timing', at({ 'download.embed_lyrics': false, 'download.lyrics_files': ['ttml'] })), true);
  assert.equal(fieldDisabled('download.lyrics_timing', at({ 'download.embed_lyrics': false, 'download.lyrics_files': ['lrc'] })), false);
  assert.equal(fieldDisabled('download.lyrics_extras', at({ 'download.embed_lyrics': true, 'download.lyrics_files': [] })), false);
  assert.equal(fieldDisabled('download.cover_size', at({})), false, 'a field without a rule is never disabled');
});

test('LRC file overrides follow independently and reset without changing the tag', () => {
  const base = flattenConfig({ download: {
    embed_lyrics: false, lyrics_files: ['lrc'], lyrics_timing: 'line', lyrics_extras: ['translation'],
    lyrics_file_timing: 'word', lyrics_file_extras: '',
  } });
  const values = { ...base };
  const off = (key) => fieldDisabled('download.' + key, (k) => values[k]);
  assert.equal(off('lyrics_timing'), true);
  assert.equal(off('lyrics_extras'), false);
  assert.equal(off('lyrics_file_timing'), false);
  assert.equal(off('lyrics_file_extras'), false);
  values['download.lyrics_file_timing'] = '';
  values['download.lyrics_file_extras'] = 'none';
  assert.equal(off('lyrics_timing'), false);
  assert.equal(off('lyrics_extras'), true);
  assert.deepEqual(buildPatch(base, values), { download: { lyrics_file_timing: '', lyrics_file_extras: 'none' } });
  values['download.lyrics_files'] = ['ttml'];
  assert.equal(off('lyrics_file_timing'), true);
  assert.equal(off('lyrics_file_extras'), true);
});

test('changing lyrics choices back restores the original list order and clears the draft', () => {
  const files = ['ttml', 'lrc'];
  const extras = ['pronunciation', 'translation'];
  const base = flattenConfig({ download: { lyrics_files: files, lyrics_extras: extras } });
  const justLRC = lyricsFileSwitch('ttml', files, files).update(false);
  assert.deepEqual(justLRC, ['lrc']);
  assert.equal(lyricsExtrasMode(extras), 'both');
  const draft = {
    'download.lyrics_files': lyricsFileSwitch('ttml', files, justLRC).undo(),
    'download.lyrics_extras': lyricsExtrasList('both', extras),
  };
  assert.deepEqual(buildPatch(base, draft), {});
  assert.deepEqual(lyricsExtrasList('none', extras), []);
});

test('flattenConfig and changedKeys', () => {
  const flat = flattenConfig(CONFIG);
  assert.equal(flat['download.max_attempts'], 3);
  assert.deepEqual(flat['download.quality_priority'], ['alac']);
  assert.equal(flat['logging.level'], 'info');
  assert.deepEqual(flattenConfig(null), {});
  assert.ok(sameValue(['a', 'b'], ['a', 'b']));
  assert.ok(!sameValue(['a', 'b'], ['b', 'a']), 'order matters');
  assert.ok(!sameValue(['a'], 'a'));
  const draft = { 'download.max_attempts': 3, 'logging.level': 'debug', 'download.quality_priority': ['alac'] };
  assert.deepEqual(changedKeys(flat, draft), ['logging.level'], 'a draft equal to the base is no change');
});

test('buildPatch sends only changed leaves and lists whole', () => {
  const base = flattenConfig(CONFIG);
  const draft = {
    'download.max_attempts': 4,
    'download.quality_priority': ['ec3', 'alac'],
    'download.lyrics_extras': [],
    'logging.level': 'info',
    'catalog.max_parallel_requests': 12,
    'download.downloads_dir': '/elsewhere',
  };
  const body = buildPatch(base, draft);
  assert.deepEqual(body, {
    download: { max_attempts: 4, quality_priority: ['ec3', 'alac'], downloads_dir: '/elsewhere' },
    catalog: { max_parallel_requests: 12 },
  });
  assert.notEqual(body.download.quality_priority, draft['download.quality_priority'], 'lists are copied');
  // A shorter list replaces the old one on the server, so it is sent as is.
  assert.deepEqual(buildPatch({ 'download.quality_priority': ['ec3', 'alac'] }, { 'download.quality_priority': ['aac'] }), {
    download: { quality_priority: ['aac'] },
  });
  assert.deepEqual(buildPatch(base, {}), {});
});

test('parseLockedKey', () => {
  assert.equal(parseLockedKey('download.max_running_jobs'), 'download.max_running_jobs');
  assert.equal(parseLockedKey('not a key'), null);
});

// The messages below are what the preview server answered to these PUTs.
test('fieldErrors maps 422 and 400 answers onto fields', () => {
  const locked = fieldErrors(new ApiError(422, 'config_key_not_mutable', 'fields can only be changed in the config file and require a restart: download.max_running_jobs', { keys: ['download.max_running_jobs'] }));
  assert.deepEqual(Object.keys(locked.fields), ['download.max_running_jobs']);

  const range = fieldErrors(new ApiError(422, 'invalid_config', 'download.max_attempts must be at most 10'));
  assert.deepEqual(Object.keys(range.fields), ['download.max_attempts']);

  const codec = fieldErrors(new ApiError(422, 'invalid_config', 'unsupported codec "flac" in download.quality_priority'));
  assert.deepEqual(Object.keys(codec.fields), ['download.quality_priority'], 'the key may come last');

  const speeds = fieldErrors(new ApiError(422, 'invalid_config', 'download.max_attempts and download.give_up_after_runs are out of range'));
  assert.deepEqual(Object.keys(speeds.fields), ['download.max_attempts', 'download.give_up_after_runs'], 'both keys named get it');

  const type = fieldErrors(new ApiError(400, 'invalid_request', 'json: cannot unmarshal string into Go struct field DownloadConfig.download.max_attempts of type int'));
  assert.deepEqual(Object.keys(type.fields), ['download.max_attempts']);

  const unknown = fieldErrors(new ApiError(400, 'invalid_request', 'json: unknown field "bogus"'));
  assert.deepEqual(unknown.fields, {});

  const network = fieldErrors(new ApiError(0, 'network_error', 'Cannot reach the server.'));
  assert.deepEqual(network.fields, {});
});

test('keysInMessage matches whole keys only', () => {
  assert.deepEqual(keysInMessage('download.lyrics_files_x is odd'), []);
  assert.deepEqual(keysInMessage('logging.level must be debug, info, warn, or error'), ['logging.level']);
  assert.deepEqual(keysInMessage('library_sync.interval_minutes must be between 1 and 1440'), ['library_sync.interval_minutes']);
});

test('validateDraft blocks unsendable numbers and warns on odd values', () => {
  const { errors, warnings } = validateDraft({
    'download.max_attempts': '',
    'download.give_up_after_runs': 'fast',
    'library_sync.interval_minutes': 2000,
    'download.cover_size': 'big',
    'download.library_path_format': 'library/{AlbumName}/{Track}. {SongName}',
    'download.playlist_path_format': 'lists/{TrackNumber:02d}. {SongName}',
    'download.quality_priority': [],
  });
  assert.deepEqual(Object.keys(errors).sort(), ['download.give_up_after_runs', 'download.max_attempts', 'download.quality_priority', 'library_sync.interval_minutes']);
  assert.ok('download.cover_size' in warnings);
  for (const [v, warned] of [
    ['0', true],
    ['05000', true],
    ['0x0', true],
    ['05000x5000', true],
    ['5000x0', true],
    ['original', false],
    ['Original', false],
    ['0x0ss', false],
    ['5000x5000', false],
    ['1400x1400', false],
    ['2000', false],
    ['2000×2000', false],
    ['2000X2000', false],
    ['2000 x 2000', false],
    ['1200x800', false],
  ]) {
    assert.equal('download.cover_size' in validateDraft({ 'download.cover_size': v }).warnings, warned, v);
  }
  assert.match(warnings['download.library_path_format'], /\{Track\}/);
  assert.ok(!('download.playlist_path_format' in warnings));
});

test('parseNumberInput', () => {
  assert.equal(parseNumberInput('12'), 12);
  assert.equal(parseNumberInput(' -3 '), -3);
  assert.equal(parseNumberInput(''), '');
  assert.equal(parseNumberInput('1.5'), '1.5');
});

test('templateUnknownVars', () => {
  assert.deepEqual(templateUnknownVars('library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}'), []);
  assert.deepEqual(templateUnknownVars('library/{PrimaryAlbumArtist}/{AlbumName}/{SongNumber:02d}. {ArtistName} - {SongName}'), []);
  assert.deepEqual(templateUnknownVars('library/{AlbumArtist}/{ReleaseDate:YYYY.MM.DD} - {AlbumName}/{SongNumber:02d}. {SongName}'), []);
  assert.deepEqual(templateUnknownVars('library/{AlbumArtist}/{ReleaseDate:YYMMDD}/{ReleaseDate:YYYY_MM_DD}/{ReleaseDate:YYYY.MM}/{SongNumber:02d}. {SongName}'), []);
  assert.deepEqual(templateUnknownVars('library/{AlbumArtist}/{AlbumName} {Tag}/{SongNumber:02d}. {SongName} {Tag}'), []);
  assert.deepEqual(templateUnknownVars('{UrlArtistName}/{SongName}'), ['{UrlArtistName}']);
  assert.deepEqual(templateUnknownVars('{Foo}/{SongName:02d}/{TrackNumber:2}/{Foo}'), ['{Foo}', '{SongName:02d}', '{TrackNumber:2}']);
  assert.deepEqual(templateUnknownVars('{TrackNumber:03d}'), ['{TrackNumber:03d}'], 'the backend pads only with :02d');
  assert.deepEqual(
    templateUnknownVars('{ReleaseDate:02d}/{ReleaseDate:}/{ReleaseDate:YYYY:MM:DD}/{ReleaseDate:YYYY.MM.DD.}/{ReleaseDate:YYYYYY}/{SongName:YYYY.MM.DD}'),
    ['{ReleaseDate:02d}', '{ReleaseDate:}', '{ReleaseDate:YYYY:MM:DD}', '{ReleaseDate:YYYY.MM.DD.}', '{ReleaseDate:YYYYYY}', '{SongName:YYYY.MM.DD}'],
  );
  assert.deepEqual(templateInvalidSpecs('{ReleaseDate:{ReleaseDate:YYYY}}'), ['{ReleaseDate:{ReleaseDate:YYYY}']);
  assert.deepEqual(templateUnknownVars('{ReleaseDate:{ReleaseDate:YYYY}}'), ['{ReleaseDate:{ReleaseDate:YYYY}']);
  assert.deepEqual(templateUnknownVars(''), []);
});

test('formatReleaseDate mirrors backend date layout formatting and partial-date degradation', () => {
  assert.equal(formatReleaseDate('2024-05-17', 'YYYY.MM.DD'), '2024.05.17');
  assert.equal(formatReleaseDate('2024-05-17T00:00:00Z', 'YYYY.MM.DD'), '2024.05.17');
  assert.equal(formatReleaseDate('2024-05-17', 'YYYYMMDD'), '20240517');
  assert.equal(formatReleaseDate('2024-05-17', 'YYMMDD'), '240517');
  assert.equal(formatReleaseDate('2024-05', 'YYYY.MM.DD'), '2024.05');
  assert.equal(formatReleaseDate('2024', 'YYYY.MM.DD'), '2024');
  assert.equal(formatReleaseDate('2024', 'DD.MM.YYYY'), '2024');
  assert.equal(formatReleaseDate('2024-05', 'DD.MM.YYYY'), '05.2024');
  assert.equal(formatReleaseDate('', 'YYYY.MM.DD'), '');
  assert.equal(formatReleaseDate('2024-05-17', '02d'), null);
  assert.equal(formatReleaseDate('2024-05-17', 'YYYY/MM/DD'), null);
  assert.equal(formatReleaseDate('2024-05-17', 'YYYYYY'), null);
});

test('templateExample builds the sample track path the way the backend does', () => {
  const ex = (key) => templateExample(BY_KEY.get(key).defaultValue, templateKind(key));
  assert.equal(ex('download.library_path_format'), 'library/Frank Ocean/Blonde/01. Nikes.m4a');
  assert.equal(templateExample('library/{PrimaryAlbumArtist}/{AlbumName}/{SongNumber:02d}. {ArtistName} - {SongName}'), 'library/Frank Ocean/Blonde/01. Frank Ocean - Nikes.m4a');
  assert.equal(
    templateExample('library/{AlbumArtist}/{ReleaseDate:YYYY.MM.DD} - {AlbumName}/{SongNumber:02d}. {SongName}'),
    'library/Frank Ocean/2016.08.20 - Blonde/01. Nikes.m4a',
  );
  assert.equal(
    templateExample('library/{AlbumArtist}/{ReleaseDate:YYMMDD} {AlbumName}/{SongNumber:02d}. {SongName}'),
    'library/Frank Ocean/160820 Blonde/01. Nikes.m4a',
  );
  assert.equal(ex('download.playlist_path_format'), 'playlists/Summer Mix/01. Nikes.m4a');
  assert.equal(ex('download.station_path_format'), 'stations/Frank Ocean Radio/01. Nikes.m4a');
  assert.equal(ex('download.music_video_path_format'), 'music-videos/Frank Ocean/Nikes.m4v');
  assert.equal(
    templateExample('library/{AlbumArtist}/{AlbumName} {Tag}/{SongNumber:02d}. {SongName} {Tag}'),
    'library/Frank Ocean/Blonde [M] [E]/01. Nikes [M] [E].m4a',
  );
  assert.equal(templateExample('{UrlArtistName}/{SongName}'), '{UrlArtistName}/Nikes.m4a');
  // Unknown variables stay; reserved characters become "_" per segment; an
  // empty segment is "_"; Codec is upper case; invalid specs stay literal.
  assert.equal(templateExample('a/{Foo}/{Quality}/{AlbumName} [{Codec}]/{TrackNumber:03d} {SongName}'), 'a/{Foo}/16-bit_44 kHz/Blonde [ALAC]/{TrackNumber_03d} Nikes.m4a');
  assert.equal(templateExample('{ReleaseDate:02d}/{SongName}'), '{ReleaseDate_02d}/Nikes.m4a');
  assert.equal(templateExample('{PlaylistName}/.{SongName}.'), '_/Nikes.m4a', 'no playlist name on an album; dots trimmed');
  assert.equal(templateExample('{SongName:02d}'), '00.m4a');
});

test('draftAfterSave keeps only what changed while the save ran', () => {
  const list = ['alac', 'aac'];
  const sent = { 'download.max_attempts': 4, 'download.quality_priority': list, 'logging.level': 'warn' };
  const now = { ...sent, 'logging.level': 'error', 'download.progress_event_interval_ms': 750 };
  assert.deepEqual(draftAfterSave(now, sent), { 'logging.level': 'error', 'download.progress_event_interval_ms': 750 });
  assert.deepEqual(draftAfterSave({ 'download.quality_priority': [...list] }, sent), { 'download.quality_priority': ['alac', 'aac'] }, 'a list edited again is a new value');
  assert.deepEqual(draftAfterSave(sent, sent), {});
});

// The upgrade-safe way to state defaults: the page shows them, and they must
// be the ones configs/config.example.yaml sets (a key missing from the file
// takes those).
const normalizeNewlines = (text) => text.replace(/\r\n?/g, '\n');
const EXAMPLE = normalizeNewlines(readFileSync(new URL('../../../configs/config.example.yaml', import.meta.url), 'utf8'));
const exampleValue = (name, src = EXAMPLE) => new RegExp(`^  ${name}: "(.*)"$`, 'm').exec(normalizeNewlines(src))?.[1];

// The value under `name:` in the `section:` block of config.example.yaml, parsed
// (every default there is written as JSON: quoted strings, numbers, booleans,
// flow lists).
const exampleDefault = (key, src = EXAMPLE) => {
  const [section, name] = key.split('.');
  const text = normalizeNewlines(src);
  const block = new RegExp(`^${section}:\\n([\\s\\S]*?)(?=^[a-z_]+:|(?![\\s\\S]))`, 'm').exec(text)?.[1] || '';
  const raw = new RegExp(`^  ${name}: (.*)$`, 'm').exec(block)?.[1];
  return raw === undefined ? undefined : JSON.parse(raw);
};

test('every field states its default, and every default matches config.example.yaml', () => {
  for (const f of FIELDS) {
    assert.ok(f.defaultValue !== undefined, `${f.key} states no default`);
    assert.deepEqual(f.defaultValue, exampleDefault(f.key), `${f.key} drifted from config.example.yaml`);
  }
  const templates = FIELDS.filter((f) => (f.type === 'template' || f.type === 'path') && f.key.startsWith('download.'));
  assert.equal(templates.length, 6);
  for (const f of templates) {
    assert.ok(f.defaultValue, `${f.key} has no defaultValue`);
    assert.equal(f.defaultValue, exampleValue(f.key.split('.')[1]), `${f.key} drifted from config.example.yaml`);
  }
});

test('config.example.yaml default parser handles Windows CRLF line endings', () => {
  const crlf = EXAMPLE.replace(/\n/g, '\r\n');
  assert.equal(exampleDefault('catalog.default_storefront', crlf), fieldByKey('catalog.default_storefront').defaultValue);
  for (const f of FIELDS) {
    assert.deepEqual(exampleDefault(f.key, crlf), f.defaultValue, `${f.key} failed under CRLF`);
  }
  const templates = FIELDS.filter((f) => (f.type === 'template' || f.type === 'path') && f.key.startsWith('download.'));
  for (const f of templates) {
    assert.equal(exampleValue(f.key.split('.')[1], crlf), f.defaultValue, `${f.key} template failed under CRLF`);
  }
});

test('fieldWarning and savedWarnings keep an unknown variable flagged after the save', () => {
  const library = FIELDS.find((f) => f.key === 'download.library_path_format');
  assert.equal(fieldWarning(library, 'library/{AlbumName}/{SongNumber}'), '');
  assert.equal(fieldWarning(library, 'library/{AlbumArtist}/{ReleaseDate:YYYY.MM.DD} - {AlbumName}/{SongNumber:02d}. {SongName}'), '');
  assert.match(fieldWarning(library, 'library/{Foo}/{SongNumber}'), /kept literally.*\{Foo\}/);
  assert.match(fieldWarning(library, 'library/{ReleaseDate:YYYY.MM.}/{AlbumName}/{SongNumber}'), /rejected on save.*\{ReleaseDate:YYYY\.MM\.\}/);
  assert.match(fieldWarning(library, 'library/{ReleaseDate:{ReleaseDate:YYYY}}/{AlbumName}/{SongNumber}'), /rejected on save/);
  const base = { 'download.library_path_format': 'library/{Foo}', 'download.playlist_path_format': 'a/{SongName}', 'download.cover_size': '5000x5000' };
  assert.deepEqual(Object.keys(savedWarnings(base)), ['download.library_path_format']);
  assert.deepEqual(savedWarnings(base, { 'download.library_path_format': 'library/{AlbumName}/{SongNumber}' }), {}, 'a field under edit has its own warning');
});

test('catalog.language defaults to following storefront without triggering pattern warnings', () => {
  const lang = BY_KEY.get('catalog.language');
  assert.equal(lang.defaultValue, '');
  assert.equal(valueLabel(lang, ''), 'Follow storefront');
  assert.equal(fieldWarning(lang, ''), '');
  assert.equal(fieldWarning(lang, 'ko-KR'), '');
  assert.equal(fieldWarning(lang, 'not a tag'), lang.patternHint);
  assert.deepEqual(savedWarnings({ 'catalog.language': '' }), {});
});

test('catalog.language normalizes zh-CN and zh-Hans-CN onto presets without opening Custom', () => {
  const lang = BY_KEY.get('catalog.language');
  for (const [raw, wantVal, wantLabel] of [
    ['zh-CN', 'zh-Hans_CN', 'Chinese, Simplified'],
    ['zh-Hans-CN', 'zh-Hans_CN', 'Chinese, Simplified'],
    ['zh-Hans_CN', 'zh-Hans_CN', 'Chinese, Simplified'],
    ['zh-TW', 'zh-Hant_TW', 'Chinese, Traditional'],
    ['zh-Hant-TW', 'zh-Hant_TW', 'Chinese, Traditional'],
    ['en-us', 'en-US', 'English (US)'],
    ['ja-jp', 'ja-JP', 'Japanese'],
  ]) {
    const view = viewCustomSelect(createCustomSelectState({ value: raw }), lang, raw);
    assert.equal(view.known, true, `${raw} must match a preset`);
    assert.equal(view.typing, false, `${raw} must not open Custom input`);
    assert.equal(view.selectValue, wantVal, `${raw} selectValue`);
    assert.equal(valueLabel(lang, raw), wantLabel, `${raw} valueLabel`);
  }
  const custom = viewCustomSelect(createCustomSelectState({ value: 'ko-KR' }), lang, 'ko-KR');
  assert.equal(custom.known, false);
  assert.equal(custom.typing, true);
  assert.deepEqual(changedKeys({ 'catalog.language': 'zh-CN' }, { 'catalog.language': 'zh-Hans_CN' }), []);
});

test('diffConfig returns changed keys in field order', () => {
  const a = { 'logging.level': 'info', 'download.max_attempts': 3, 'download.quality_priority': ['alac'] };
  assert.deepEqual(diffConfig(a, { ...a }), []);
  assert.deepEqual(diffConfig(a, { ...a, 'logging.level': 'warn', 'download.max_attempts': 7 }), ['download.max_attempts', 'logging.level'], 'field order');
  assert.deepEqual(diffConfig(a, { ...a, 'download.quality_priority': ['alac', 'aac'] }), ['download.quality_priority']);
});

test('fieldErrors marks only the keys of the PUT when the message names others', () => {
  const err = new ApiError(422, 'invalid_config', 'download.library_path_format must stay inside download.downloads_dir');
  assert.deepEqual(Object.keys(fieldErrors(err).fields), ['download.downloads_dir', 'download.library_path_format'], 'without the PUT keys, every named key');
  assert.deepEqual(Object.keys(fieldErrors(err, ['download.library_path_format']).fields), ['download.library_path_format']);
  assert.deepEqual(Object.keys(fieldErrors(err, ['logging.level']).fields), ['download.downloads_dir', 'download.library_path_format'], 'none of the PUT keys named: keep all');
});

test('wrapperUnreachable reads the address out of a dial error', () => {
  const raw = 'wrapper /status: Get "http://127.0.0.1:12340/status": dial tcp 127.0.0.1:12340: connect: connection refused';
  const status = wrapperUnreachable(new ApiError(503, 'wrapper_unavailable', raw));
  assert.equal(status.address, '127.0.0.1:12340');
  assert.equal(wrapperUnreachable(new ApiError(502, 'upstream_error', raw)).address, '127.0.0.1:12340');
  assert.equal(wrapperUnreachable(new ApiError(502, 'upstream_error', 'some other failure')), null);
  assert.equal(wrapperUnreachable(new ApiError(0, 'network_error', 'Cannot reach the server.')), null, 'the console server itself being down is not the wrapper');
});

test('a number outside its range is caught before any PUT and ordered by field order', () => {
  const attempts = BY_KEY.get('download.max_attempts');
  assert.ok(rangeError(attempts, 99));
  assert.ok(rangeError(attempts, 0));
  assert.equal(rangeError(attempts, 10), '');
  assert.ok(rangeError(BY_KEY.get('download.give_up_after_runs'), -1));
  assert.equal(rangeError(BY_KEY.get('download.give_up_after_runs'), 10), '');
  const { errors } = validateDraft({ 'download.max_attempts': 99, 'download.give_up_after_runs': 3 });
  assert.deepEqual(Object.keys(errors), ['download.max_attempts']);
  assert.equal(firstErrorKey({ 'logging.level': 'x', 'download.max_attempts': 'y' }), 'download.max_attempts', 'field order, not insertion order');
  assert.equal(firstErrorKey({}), '');
});

test('splitReloadError keeps the reason and moves the server path aside', () => {
  assert.deepEqual(splitReloadError('decode /srv/amdl/configs/config.yaml: yaml: line 6: did not find expected node content'), {
    reason: 'yaml: line 6: did not find expected node content',
    file: '/srv/amdl/configs/config.yaml',
  });
  assert.deepEqual(splitReloadError('decode /Users/me/My Configs/config.yml: yaml: line 2: mapping values are not allowed'), {
    reason: 'yaml: line 2: mapping values are not allowed',
    file: '/Users/me/My Configs/config.yml',
  });
  assert.deepEqual(splitReloadError('download.max_attempts must be at most 10'), { reason: 'download.max_attempts must be at most 10', file: '' });
  assert.deepEqual(splitReloadError(''), { reason: '', file: '' });
});

test('FLAC lossless format requires alac, warns on PNG cover, and previews .flac template', () => {
  const val = (map) => (k) => map[k];
  assert.equal(fieldDisabled('download.lossless_format', val({ 'download.quality_priority': ['aac'] })), true);
  assert.equal(fieldDisabled('download.lossless_format', val({ 'download.quality_priority': ['alac'] })), false);

  assert.equal(fieldDisabled('download.embed_cover_size', val({ 'download.embed_cover': false })), true);
  assert.equal(fieldDisabled('download.embed_cover_size', val({ 'download.embed_cover': true })), false);
  assert.equal(fieldDisabled('download.embed_cover_format', val({ 'download.embed_cover': false })), true);
  assert.equal(fieldDisabled('download.embed_cover_format', val({ 'download.embed_cover': true })), false);

  const warn = crossFieldWarnings(val({ 'download.lossless_format': 'flac', 'download.cover_format': 'png', 'download.embed_cover_format': '', 'download.embed_cover': true }));
  assert.ok(warn['download.lossless_format'] && warn['download.embed_cover_format']);
  assert.deepEqual(crossFieldWarnings(val({ 'download.lossless_format': 'flac', 'download.cover_format': 'png', 'download.embed_cover_format': 'jpg', 'download.embed_cover': true })), {});
  assert.ok(crossFieldWarnings(val({ 'download.lossless_format': 'flac', 'download.cover_format': 'jpg', 'download.embed_cover_format': 'png', 'download.embed_cover': true }))['download.embed_cover_format']);
  assert.ok(crossFieldWarnings(val({ 'download.lossless_format': 'flac', 'download.cover_format': 'jpg-100', 'download.embed_cover_format': '', 'download.embed_cover': true }))['download.embed_cover_format']);
  assert.ok(crossFieldWarnings(val({ 'download.lossless_format': 'flac', 'download.cover_format': 'jpg', 'download.embed_cover_format': 'jpg-100', 'download.embed_cover': true }))['download.embed_cover_format']);
  assert.deepEqual(crossFieldWarnings(val({ 'download.lossless_format': 'flac', 'download.cover_format': 'jpg', 'download.embed_cover': true })), {});
  assert.deepEqual(crossFieldWarnings(val({ 'download.lossless_format': 'flac', 'download.cover_format': 'png', 'download.embed_cover': false })), {});

  const flacPng = val({ 'download.lossless_format': 'flac', 'download.cover_format': 'png', 'download.embed_cover_format': '', 'download.embed_cover': true });
  assert.deepEqual(crossFieldWarningAction('download.lossless_format', flacPng, {}), { label: 'Use JPEG', key: 'download.embed_cover_format', value: 'jpg' });
  assert.deepEqual(crossFieldWarningAction('download.embed_cover_format', flacPng, {}), { label: 'Use JPEG', key: 'download.embed_cover_format', value: 'jpg' });
  assert.equal(crossFieldWarningAction('download.lossless_format', flacPng, { 'download.embed_cover_format': 'file' }), null);
  assert.deepEqual(crossFieldWarningAction('download.lossless_format', flacPng, { 'download.cover_format': 'file' }), { label: 'Use JPEG', key: 'download.embed_cover_format', value: 'jpg' });
  assert.equal(crossFieldWarningAction('download.lossless_format', val({ 'download.lossless_format': 'flac', 'download.cover_format': 'jpg', 'download.embed_cover_format': 'png', 'download.embed_cover': true }), { 'download.embed_cover_format': 'file' }), null);
  assert.equal(crossFieldWarningAction('download.lossless_format', val({ 'download.lossless_format': 'flac', 'download.cover_format': 'jpg', 'download.embed_cover': true }), {}), null);

  assert.equal(templateExample('library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName} [{Codec}]', 'library', 'flac'), 'library/Frank Ocean/Blonde/01. Nikes [FLAC].flac');
  assert.equal(templateExample('library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName} [{Codec}]', 'library', 'alac'), 'library/Frank Ocean/Blonde/01. Nikes [ALAC].m4a');
});

test('explanatory setting help and option hints stay concise for single-line desktop layout', () => {
  for (const f of FIELDS) {
    const budget = f.type === 'template' || f.type === 'path' || f.type === 'text' ? 110 : 88;
    const base = f.help || '';
    if (base) {
      assert.ok(base.length <= budget, `${f.key} help (${base.length} chars > ${budget}): ${base}`);
    }
    if (f.type === 'select' && Array.isArray(f.options)) {
      for (const o of f.options) {
        if (!o.hint) continue;
        const combined = base ? `${base} ${o.hint}` : o.hint;
        assert.ok(combined.length <= budget, `${f.key}[${o.value}] combined help+hint (${combined.length} chars > ${budget}): ${combined}`);
      }
    }
  }
});

test('pruneCleanDraft drops reverted edits so external SSE config updates are not overwritten', () => {
  const base1 = flattenConfig({ download: { check_integrity: true, max_attempts: 3 } });
  let draft = pruneCleanDraft(base1, { 'download.check_integrity': false });
  assert.deepEqual(changedKeys(base1, draft), ['download.check_integrity']);
  // User toggles check_integrity back to true (matching base1).
  draft = pruneCleanDraft(base1, { ...draft, 'download.check_integrity': true });
  assert.deepEqual(draft, {});
  // Another client turns check_integrity off via SSE; editing max_attempts must not resend check_integrity: true.
  const base2 = flattenConfig({ download: { check_integrity: false, max_attempts: 3 } });
  draft = pruneCleanDraft(base2, { ...draft, 'download.max_attempts': 5 });
  assert.deepEqual(buildPatch(base2, draft), { download: { max_attempts: 5 } });
});

test('cover_size presets use N px labels and normalize shorthand in draft and patch', () => {
  const cover = fieldByKey('download.cover_size');
  assert.deepEqual(
    cover.options.map((o) => o.label),
    ['Original', '5000 px', '3000 px', '1400 px', '600 px', '300 px'],
  );
  const embed = fieldByKey('download.embed_cover_size');
  assert.deepEqual(
    embed.options.map((o) => o.label),
    ['Use default', 'Original', '5000 px', '3000 px', '1400 px', '600 px', '300 px'],
  );
  const fmt = fieldByKey('download.cover_format');
  assert.deepEqual(
    fmt.options.map((o) => o.value),
    ['jpg', 'jpg-100', 'jpeg', 'png'],
  );

  const base = flattenConfig({ download: { cover_size: '2000x2000', embed_cover_size: '' } });
  assert.deepEqual(changedKeys(base, { 'download.cover_size': '2000' }), []);
  assert.deepEqual(pruneCleanDraft(base, { 'download.cover_size': '2000' }), {});
  assert.deepEqual(changedKeys(base, { 'download.cover_size': '3000' }), ['download.cover_size']);
  assert.deepEqual(
    buildPatch(base, { 'download.cover_size': '0x0ss', 'download.embed_cover_size': '1400 × 1400' }),
    { download: { cover_size: 'original', embed_cover_size: '1400x1400' } },
  );
});

test('custom select keeps input mounted across keystrokes matching saved or preset values and collapses on external updates', () => {
  const drive = (key, initialBase) => {
    const field = fieldByKey(key);
    let base = { [key]: initialBase };
    let draft = {};
    const curProps = () => ({
      value: Object.hasOwn(draft, key) ? draft[key] : base[key],
      changed: changedKeys(base, draft).includes(key),
    });
    let cs = createCustomSelectState(curProps());
    const sync = () => {
      const p = curProps();
      if (cs.fromInput || cs.prevValue !== p.value || cs.prevChanged !== p.changed) {
        cs = reduceCustomSelect(cs, { type: 'sync', value: p.value, changed: p.changed });
      }
      return { ...p, ...viewCustomSelect(cs, field, p.value) };
    };
    return {
      view: () => {
        const p = curProps();
        return { ...p, ...viewCustomSelect(cs, field, p.value) };
      },
      selectCustom: () => {
        cs = reduceCustomSelect(cs, { type: 'select_custom' });
        return sync();
      },
      selectPreset: (val) => {
        cs = reduceCustomSelect(cs, { type: 'select_preset' });
        draft = pruneCleanDraft(base, { ...draft, [key]: val });
        return sync();
      },
      input: (raw) => {
        if (!(cs.custom && cs.draftText === raw)) {
          cs = reduceCustomSelect(cs, { type: 'input', raw });
          draft = pruneCleanDraft(base, { ...draft, [key]: raw });
        }
        return sync();
      },
      external: (nextBase, nextDraft = {}) => {
        base = { [key]: nextBase };
        draft = nextDraft;
        return sync();
      },
      patch: () => buildPatch(base, draft),
    };
  };

  // Regression: saved 300 px -> Custom -> type "3001" key by key must not unmount at "300".
  const c300 = drive('download.cover_size', '300x300');
  assert.equal(c300.view().typing, false);
  assert.equal(c300.selectCustom().displayValue, '300');
  for (const step of ['', '3', '30', '300', '3001']) {
    const v = c300.input(step);
    assert.equal(v.typing, true, `custom box stayed open at "${step}"`);
    assert.equal(v.displayValue, step, `custom box preserved raw text "${step}"`);
  }
  assert.deepEqual(c300.patch(), { download: { cover_size: '3001x3001' } });
  // Undo collapses back to 300 px preset.
  assert.equal(c300.external('300x300', {}).typing, false);

  // Regression: saved 5000 px -> Custom -> type "5000x4200" and "5000 × 4200" (including trailing space).
  const c5000 = drive('download.cover_size', '5000x5000');
  c5000.selectCustom();
  for (const step of ['', '5', '50', '500', '5000', '5000 ', '5000 ×', '5000 × 4200']) {
    const v = c5000.input(step);
    assert.equal(v.typing, true, `custom box stayed open at "${step}"`);
    assert.equal(v.displayValue, step, `custom box preserved "${step}"`);
  }
  assert.deepEqual(c5000.patch(), { download: { cover_size: '5000x4200' } });

  // External Save to preset ("3000" or "3000x3000") collapses back to preset dropdown.
  c5000.input('3000');
  assert.equal(c5000.external('3000x3000', {}).typing, false);
  c5000.selectCustom();
  const typedPreset = c5000.input('3000x3000');
  assert.equal(typedPreset.typing, true, 'typing a listed preset value keeps the input mounted');
  assert.equal(c5000.external('1400x1400', {}).typing, false, 'SSE update to listed preset collapses custom');

  // Saved non-preset 2000x2000: typing through a preset value stays open; Save non-preset keeps formatted box; Reset collapses.
  const cCustom = drive('download.cover_size', '2000x2000');
  assert.equal(cCustom.view().typing, true);
  assert.equal(cCustom.view().displayValue, '2000');
  assert.equal(cCustom.input('3000x3000').typing, true);
  assert.equal(cCustom.input('3000x3001').displayValue, '3000x3001');
  const savedNonPreset = cCustom.external('3000x3001', {});
  assert.equal(savedNonPreset.typing, true);
  assert.equal(savedNonPreset.displayValue, '3000x3001');
  const afterReset = cCustom.external('3000x3001', { 'download.cover_size': '5000x5000' });
  assert.equal(afterReset.typing, false);

  // Other custom selects (disc_folder_format) also survive typing through a preset option.
  const disc = drive('download.disc_folder_format', '');
  disc.selectCustom();
  assert.equal(disc.input('CD{DiscNumber}').typing, true);
  assert.equal(disc.input('CD{DiscNumber} - Bonus').displayValue, 'CD{DiscNumber} - Bonus');
  assert.deepEqual(disc.patch(), { download: { disc_folder_format: 'CD{DiscNumber} - Bonus' } });
});

test('in-flight save preserves new keystrokes equal to the stale base and keeps custom input open', () => {
  const key = 'download.cover_size';
  const field = fieldByKey(key);
  let base = { [key]: '5000x5000' };
  let draft = {};
  const curProps = () => ({
    value: Object.hasOwn(draft, key) ? draft[key] : base[key],
    changed: changedKeys(base, draft).includes(key),
  });
  let cs = createCustomSelectState(curProps());
  const sync = () => {
    const p = curProps();
    if (cs.fromInput || cs.prevValue !== p.value || cs.prevChanged !== p.changed) {
      cs = reduceCustomSelect(cs, { type: 'sync', value: p.value, changed: p.changed });
    }
    return { ...p, ...viewCustomSelect(cs, field, p.value) };
  };

  // Start saving 3000x3000 while base is still 5000x5000.
  cs = reduceCustomSelect(cs, { type: 'select_custom' });
  sync();
  cs = reduceCustomSelect(cs, { type: 'input', raw: '3000x3000' });
  draft = setDraftValue(base, draft, key, '3000x3000');
  sync();
  const sent = draft;

  // While PUT is in flight, clear and re-type "5000" (normalizes to stale base 5000x5000).
  for (const raw of ['', '5', '50', '500', '5000']) {
    cs = reduceCustomSelect(cs, { type: 'input', raw });
    draft = setDraftValue(base, draft, key, raw, { saving: true });
    const v = sync();
    assert.equal(v.typing, true, `stayed open in-flight at "${raw}"`);
    assert.equal(v.displayValue, raw);
  }
  assert.equal(draft[key], '5000', 'in-flight edit equal to stale base must not be pruned');

  // PUT resolves with 3000x3000: draftAfterSave keeps "5000", custom input stays open and focused.
  base = { [key]: '3000x3000' };
  draft = draftAfterSave(draft, sent);
  const afterPut = sync();
  assert.equal(afterPut.typing, true);
  assert.equal(afterPut.displayValue, '5000');
  assert.equal(afterPut.changed, true);

  // Also survives if the in-flight edit literally matched a preset option ("5000x5000") before editing further.
  const sent2 = { [key]: '3000x3000' };
  base = { [key]: '5000x5000' };
  draft = setDraftValue(base, sent2, key, '5000x5000', { saving: true });
  cs = reduceCustomSelect(cs, { type: 'input', raw: '5000x5000' });
  sync();
  base = { [key]: '3000x3000' };
  draft = draftAfterSave(draft, sent2);
  const afterPutLiteral = sync();
  assert.equal(afterPutLiteral.typing, true, 'literal preset typed in-flight must not collapse when PUT resolves');
  assert.equal(afterPutLiteral.displayValue, '5000x5000');

  // User continues typing "5000x4200".
  cs = reduceCustomSelect(cs, { type: 'input', raw: '5000x4200' });
  draft = setDraftValue(base, draft, key, '5000x4200');
  const finalView = sync();
  assert.equal(finalView.typing, true);
  assert.equal(finalView.displayValue, '5000x4200');
  assert.deepEqual(buildPatch(base, draft), { download: { cover_size: '5000x4200' } });

  // Regression: saving "300" while user refocuses and re-types "300" before PUT resolves.
  // When PUT returns 300x300 and clears `changed` (draftAfterSave drops identical "300"),
  // a focused input must stay mounted so the trailing "1" lands as "3001".
  base = { [key]: '5000x5000' };
  draft = {};
  cs = createCustomSelectState(curProps());
  const syncFocused = (focused) => {
    const p = curProps();
    if (cs.fromInput || cs.prevValue !== p.value || cs.prevChanged !== p.changed) {
      cs = reduceCustomSelect(cs, { type: 'sync', value: p.value, changed: p.changed, focused });
    }
    return { ...p, ...viewCustomSelect(cs, field, p.value) };
  };
  cs = reduceCustomSelect(cs, { type: 'select_custom' });
  syncFocused(true);
  cs = reduceCustomSelect(cs, { type: 'input', raw: '300' });
  draft = setDraftValue(base, draft, key, '300');
  syncFocused(true);
  const sent300 = draft;

  // Refocus and re-type "300" while PUT is in flight.
  for (const raw of ['', '3', '30', '300']) {
    cs = reduceCustomSelect(cs, { type: 'input', raw });
    draft = setDraftValue(base, draft, key, raw, { saving: true });
    syncFocused(true);
  }
  // PUT resolves to 300x300 while input is focused: must NOT unmount.
  base = { [key]: '300x300' };
  draft = draftAfterSave(draft, sent300);
  const mid300 = syncFocused(true);
  assert.equal(mid300.typing, true, 'focused custom input must stay mounted when PUT resolves');
  assert.equal(mid300.displayValue, '300');

  // Typing trailing "1" produces 3001 -> 3001x3001.
  cs = reduceCustomSelect(cs, { type: 'input', raw: '3001' });
  draft = setDraftValue(base, draft, key, '3001');
  const end3001 = syncFocused(true);
  assert.equal(end3001.typing, true);
  assert.equal(end3001.displayValue, '3001');
  assert.deepEqual(buildPatch(base, draft), { download: { cover_size: '3001x3001' } });

  // Regression: external update while input is clean & focused defers collapse until blur.
  base = { [key]: '5000x5000' };
  draft = {};
  cs = createCustomSelectState(curProps());
  cs = reduceCustomSelect(cs, { type: 'select_custom' });
  syncFocused(true);
  cs = reduceCustomSelect(cs, { type: 'input', raw: '501' });
  draft = setDraftValue(base, draft, key, '501');
  syncFocused(true);
  cs = reduceCustomSelect(cs, { type: 'input', raw: '5000' });
  draft = setDraftValue(base, draft, key, '5000');
  syncFocused(true);

  // Another client updates cover_size to 1400x1400 while input stays focused: keep focus for now.
  base = { [key]: '1400x1400' };
  const duringFocus = syncFocused(true);
  assert.equal(duringFocus.typing, true, 'must not steal focus mid-edit');
  assert.equal(duringFocus.displayValue, '5000');

  // Once the user blurs (e.g. Tab), the deferred external update applies cleanly.
  cs = reduceCustomSelect(cs, { type: 'blur' });
  const afterBlur = syncFocused(false);
  assert.equal(afterBlur.typing, false, 'blur must flush deferred external update to listed preset');
  assert.equal(afterBlur.value, '1400x1400');

  // Conversely, if the user keeps typing instead of blurring, new input supersedes the deferred sync.
  base = { [key]: '5000x5000' };
  draft = {};
  cs = createCustomSelectState(curProps());
  cs = reduceCustomSelect(cs, { type: 'select_custom' });
  cs = reduceCustomSelect(cs, { type: 'input', raw: '5000' });
  draft = setDraftValue(base, draft, key, '5000');
  syncFocused(true);
  base = { [key]: '1400x1400' };
  syncFocused(true);
  cs = reduceCustomSelect(cs, { type: 'input', raw: '50001' });
  draft = setDraftValue(base, draft, key, '50001');
  syncFocused(true);
  cs = reduceCustomSelect(cs, { type: 'blur' });
  const typedAfterExternal = syncFocused(false);
  assert.equal(typedAfterExternal.typing, true, 'fresh input after external update must survive blur');
  assert.equal(typedAfterExternal.displayValue, '50001');
});

test('music_video_dynamic_range stays enabled at 4K even if saved codec was h264, and disables at 1080p h264', async () => {
  const { fieldDisabled } = await import('../static/js/lib/settings.js');
  const val = (map) => (k) => map[k];
  assert.equal(
    fieldDisabled('download.music_video_dynamic_range', val({ 'download.music_video_quality': '2160p', 'download.music_video_codec': 'h264' })),
    false,
    '2160p forces HEVC so dynamic range remains active',
  );
  assert.equal(
    fieldDisabled('download.music_video_dynamic_range', val({ 'download.music_video_quality': '1080p', 'download.music_video_codec': 'h264' })),
    true,
    '1080p with H.264 disables dynamic range',
  );
  assert.equal(
    fieldDisabled('download.music_video_dynamic_range', val({ 'download.music_video_quality': '1080p', 'download.music_video_codec': 'hevc' })),
    false,
    '1080p with HEVC enables dynamic range',
  );
});

test('remoteRateLimitState suppresses stale RPS drafts only for the active matching backend', () => {
  assert.equal(normalizeWrapperAddress('https://user:pass@wrap.example:8080///'), 'https://wrap.example:8080');
  assert.equal(normalizeWrapperAddress('wrap.example:8080/'), 'http://wrap.example:8080');

  const base = { 'wrapper.enabled': true, 'wrapper.address': 'http://wrap.example:8080', [REMOTE_RATE_LIMIT_KEY]: 20 };
  const remote = { active: true, ready: true, address: 'http://wrap.example:8080/', limits: { max_requests_per_second: 5 } };
  const read = (d) => (k) => (Object.hasOwn(d, k) ? d[k] : base[k]);

  // Server-managed RPS suppresses stale/invalid draft without hiding the server limit.
  const managed = remoteRateLimitState(base, read({ [REMOTE_RATE_LIMIT_KEY]: 999, 'logging.level': 'debug' }), remote, {});
  assert.equal(managed.serverManagedRPS, 5);
  assert.equal(managed.disabled, true);
  assert.equal(managed.suppressed, true);
  assert.equal(managed.value, 5);
  assert.match(managed.help, /remote backend/i);

  // Changing wrapper.address drops stale server RPS so the new target stays editable.
  const changedAddr = remoteRateLimitState(base, read({ 'wrapper.address': 'http://other:8080', [REMOTE_RATE_LIMIT_KEY]: 12 }), remote, {});
  assert.equal(changedAddr.serverManagedRPS, 0);
  assert.equal(changedAddr.disabled, false);
  assert.equal(changedAddr.suppressed, false);
  assert.equal(changedAddr.value, 12);

  // Disabling wrapper.enabled drops server RPS and keeps the field suppressed so stale invalid RPS cannot block saving.
  const disabled = remoteRateLimitState(base, read({ 'wrapper.enabled': false, [REMOTE_RATE_LIMIT_KEY]: -5 }), remote, {});
  assert.equal(disabled.serverManagedRPS, 0);
  assert.equal(disabled.disabled, true);
  assert.equal(disabled.suppressed, true);
  assert.equal(disabled.value, 20);

  // Mismatched remote.address or non-positive server limit does not lock local editing.
  assert.equal(remoteRateLimitState(base, read({}), { ...remote, address: 'http://stale:8080' }, {}).serverManagedRPS, 0);
  assert.equal(remoteRateLimitState(base, read({}), { ...remote, limits: { max_requests_per_second: 0 } }, {}).disabled, false);

  // Saving while RPS is suppressed clears the pre-save RPS draft so it cannot resurrect on a later backend switch,
  // while preserving a newer RPS edit typed while the save was in flight.
  const preSave = { [REMOTE_RATE_LIMIT_KEY]: 12, 'wrapper.enabled': false };
  const active = clearSuppressedRateLimit(preSave, true);
  assert.deepEqual(buildPatch(base, active), { wrapper: { enabled: false } });
  const cleared = { ...active, [REMOTE_RATE_LIMIT_KEY]: preSave[REMOTE_RATE_LIMIT_KEY] };
  assert.deepEqual(draftAfterSave(preSave, cleared), {});
  const editedInFlight = { 'wrapper.address': 'http://other:8080', [REMOTE_RATE_LIMIT_KEY]: 25 };
  assert.deepEqual(draftAfterSave(editedInFlight, cleared), editedInFlight);
  assert.deepEqual(pruneCleanDraft({ ...base, 'wrapper.enabled': false }, clearSuppressedRateLimit({ [REMOTE_RATE_LIMIT_KEY]: 12 }, true)), {});
});

test('localAccountMissing and fieldDisabled gate local-account-only fields in remote-only mode', () => {
  assert.equal(localAccountMissing({}), false);
  assert.equal(
    localAccountMissing({
      wrapper: { data: { logged_in: true, remote: { active: true, ready: true } } },
      accounts: { data: { accounts: [] } },
    }),
    true,
  );
  assert.equal(
    localAccountMissing({
      wrapper: { data: { logged_in: true, remote: { active: true, ready: true } } },
      accounts: { data: { accounts: [{ id: 'jp-main' }] } },
    }),
    false,
  );
  const v = (k) => (k === 'library_sync.enabled' ? true : undefined);
  for (const key of [
    'library_sync.enabled',
    'library_sync.interval_minutes',
    'apple_library.sync_interval_minutes',
    'apple_library.full_sync_hours',
    'download.radio_duration_seconds',
    'download.music_video_quality',
    'download.music_video_codec',
    'download.music_video_dynamic_range',
    'download.music_video_audio',
    'download.music_video_embed_subtitles',
    'download.music_video_subtitle_files',
  ]) {
    assert.equal(fieldDisabled(key, v, { noLocalAccount: true }), true, key);
    assert.equal(fieldDisabled(key, v, { noLocalAccount: false }), false, key);
  }
  assert.equal(fieldDisabled('download.music_video_path_format', v, { noLocalAccount: true }), false);
  const mvPathField = FIELDS.find((f) => f.key === 'download.music_video_path_format');
  assert.equal(mvPathField.section, 'files');
  assert.equal(mvPathField.group, 'names');
  assert.equal(fieldDisabled('download.quality_priority', v, { noLocalAccount: true }), false);
});

test('portableImportSummary formats applied, skipped locked, and unchanged outcomes', () => {
  assert.deepEqual(portableImportSummary({ applied_keys: ['download.lossless_format'], skipped_locked_keys: [] }), {
    role: 'success',
    text: 'Imported 1 setting',
  });
  assert.deepEqual(portableImportSummary({ applied_keys: ['a', 'b'], skipped_locked_keys: [] }), {
    role: 'success',
    text: 'Imported 2 settings',
  });
  assert.deepEqual(portableImportSummary({ applied_keys: ['a', 'b'], skipped_locked_keys: ['c'] }), {
    role: 'warning',
    text: 'Imported 2, skipped 1 locked',
  });
  assert.deepEqual(portableImportSummary({ applied_keys: [], skipped_locked_keys: ['c'] }), {
    role: 'warning',
    text: 'Skipped 1 locked setting',
  });
  assert.deepEqual(portableImportSummary({ applied_keys: [], skipped_locked_keys: ['c', 'd'] }), {
    role: 'warning',
    text: 'Skipped 2 locked settings',
  });
  assert.deepEqual(portableImportSummary({ applied_keys: [], skipped_locked_keys: [] }), {
    role: 'success',
    text: 'Settings already match',
  });
});
