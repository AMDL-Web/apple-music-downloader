import test from 'node:test';
import assert from 'node:assert/strict';
import { lyricsFileSwitch, lyricsExtrasMode, lyricsExtrasList } from '../static/js/lib/lyrics-settings.js';
import { FIELDS, FIELD_KEYS, FIELD_GROUP_LABELS, NOT_EDITED, BY_KEY, fieldDisabled, valueLabel } from '../static/js/lib/settings.js';
import { SETTINGS_SECTIONS, SETTINGS_GROUPS, sectionById, groupById } from '../static/js/lib/settings-sections.js';
import { paletteItems } from '../static/js/lib/palette.js';
import {
  flattenConfig,
  sameValue,
  changedKeys,
  pruneCleanDraft,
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
  firstErrorKey,
  rangeError,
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
  assert.equal(fieldDisabled('download.alac_max_bit_depth', at({ 'download.quality_priority': ['ec3', 'aac'] })), true);
  assert.equal(fieldDisabled('download.alac_max_bit_depth', at({ 'download.quality_priority': ['ec3', 'alac'] })), false);
  assert.equal(fieldDisabled('download.alac_escape_repair', at({ 'download.check_integrity': false })), true);
  assert.equal(fieldDisabled('download.alac_escape_repair', at({ 'download.check_integrity': true })), false);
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
  for (const [v, warned] of [['0x0', true], ['05000x5000', true], ['5000x0', true], ['5000x5000', false], ['1400x1400', false]]) {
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
const EXAMPLE = readFileSync(new URL('../../../configs/config.example.yaml', import.meta.url), 'utf8');
const exampleValue = (name) => new RegExp(`^  ${name}: "(.*)"$`, 'm').exec(EXAMPLE)?.[1];

// The value under `name:` in the `section:` block of config.example.yaml, parsed
// (every default there is written as JSON: quoted strings, numbers, booleans,
// flow lists).
const exampleDefault = (key) => {
  const [section, name] = key.split('.');
  const block = new RegExp(`^${section}:\\n([\\s\\S]*?)(?=^[a-z_]+:|(?![\\s\\S]))`, 'm').exec(EXAMPLE)?.[1] || '';
  const raw = new RegExp(`^  ${name}: (.*)$`, 'm').exec(block)?.[1];
  return raw === undefined ? undefined : JSON.parse(raw);
};

test('every field states its default, and every default matches config.example.yaml', () => {
  for (const f of FIELDS) {
    assert.ok(f.defaultValue !== undefined, `${f.key} states no default`);
    assert.deepEqual(f.defaultValue, exampleDefault(f.key), `${f.key} drifted from config.example.yaml`);
  }
  const templates = FIELDS.filter((f) => (f.type === 'template' || f.type === 'path') && f.key.startsWith('download.'));
  assert.equal(templates.length, 5);
  for (const f of templates) {
    assert.ok(f.defaultValue, `${f.key} has no defaultValue`);
    assert.equal(f.defaultValue, exampleValue(f.key.split('.')[1]), `${f.key} drifted from config.example.yaml`);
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
