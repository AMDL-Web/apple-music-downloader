// The Settings page model: one field per runtime config key
// (GET /api/v1/config, the RuntimeConfig schema), the PUT body builder and the
// mapping of API errors onto fields. Pure: no DOM, so node --test covers it.
//
// Every field's key is one full dotted string literal, never built from parts:
// TestSettingsFieldsCoverRuntimeConfig in console_test.go reads them and
// fails when RuntimeConfig gains a leaf this list neither edits nor names in
// NOT_EDITED, or when a field names a key the API does not return. Help text
// condenses the key's comment in configs/config.example.yaml.

// The help of a key that applies when the server starts again (x-applies:
// restart in openapi.yaml); the page's save bar offers the restart.
const RESTART = 'Applies after a restart.';

/**
 * One field per editable key. type: switch | select | number | text | path |
 * template | token | list (ordered, from options) | set (unordered, from
 * options). A `custom` select also takes any other value through a text box. `help`, when there is one, is one short line with what the label and
 * control don't show (a range, a dependency, a behavior that isn't the obvious one); `defaultValue` is the
 * value a key missing from the file takes (configs/config.example.yaml), shown
 * with the key on demand and used by Reset. Fields under a
 * section's sub-heading name their `group`. select options may carry a hint, added to the help line while chosen.
 */
export const FIELDS = [
  // Account
  {
    key: 'catalog.default_storefront',
    section: 'account',
    type: 'select',
    label: 'Default storefront',
    defaultValue: 'cn',
    options: [
      { value: 'cn', label: 'China (CN)' },
      { value: 'us', label: 'United States (US)' },
      { value: 'jp', label: 'Japan (JP)' },
      { value: 'gb', label: 'United Kingdom (GB)' },
      { value: 'hk', label: 'Hong Kong (HK)' },
      { value: 'tw', label: 'Taiwan (TW)' },
    ],
    custom: true,
    customPlaceholder: 'Two letters, as de',
    pattern: '^[a-z]{2}$',
    patternHint: 'Write the two-letter storefront code in lowercase, for example de.',
  },
  {
    key: 'catalog.language',
    section: 'account',
    type: 'select',
    label: 'Catalog language',
    help: `Names in tags and folders, so a change downloads albums again. ${RESTART}`,
    defaultValue: '',
    restart: true,
    options: [
      { value: '', label: 'Follow storefront' },
      { value: 'zh-Hans_CN', label: 'Chinese, Simplified' },
      { value: 'zh-Hant_TW', label: 'Chinese, Traditional' },
      { value: 'en-US', label: 'English (US)' },
      { value: 'ja-JP', label: 'Japanese' },
    ],
    custom: true,
    customPlaceholder: 'A language tag, as ko-KR',
    pattern: '^[A-Za-z]{2,3}([-_][A-Za-z0-9]+)*$',
    patternHint: 'Write a language tag, for example ko-KR.',
  },
  {
    key: 'wrapper.address',
    section: 'account',
    type: 'text',
    label: 'Remote wrapper URL',
    help: 'Optional decrypt-only remote wrapper. Leave blank to use built-in decryption.',
    placeholder: 'https://wrapper.example.com',
    probeTarget: 'remote_wrapper',
    defaultValue: '',
  },
  {
    key: 'wrapper.token',
    section: 'account',
    type: 'token',
    label: 'Remote wrapper token',
    help: 'Optional Bearer token for the remote wrapper above.',
    defaultValue: '',
  },
  // Quality
  {
    key: 'download.quality_priority',
    section: 'quality',
    type: 'list',
    label: 'Codec priority',
    help: 'Tried top to bottom when fallback is on',
    defaultValue: ['alac', 'aac'],
    minItems: 1,
    addNoun: 'codec',
    options: [
      { value: 'alac', label: 'ALAC (lossless)', hint: 'Apple Lossless, up to the limits below' },
      { value: 'ec3', label: 'Dolby Atmos (E-AC-3)', hint: 'Dolby Atmos in Dolby Digital Plus' },
      { value: 'ac3', label: 'Dolby Digital (AC-3)', hint: 'Dolby Digital surround' },
      { value: 'aac', label: 'AAC (Enhanced HLS)', hint: 'The native Enhanced HLS AAC stream' },
      { value: 'he', label: 'HE-AAC (Efficient)', hint: 'High-Efficiency AAC (low bitrate)' },
      { value: 'xhe', label: 'xHE-AAC (USAC)', hint: 'Extended High-Efficiency AAC (adaptive low bitrate)' },
      { value: 'aac-binaural', label: 'AAC binaural', hint: 'Spatial audio rendered for headphones' },
      { value: 'aac-downmix', label: 'AAC downmix', hint: 'Dolby spatial audio downmixed to stereo' },
      { value: 'he-binaural', label: 'HE-AAC binaural', hint: 'Low-bitrate spatial audio rendered for headphones' },
      { value: 'he-downmix', label: 'HE-AAC downmix', hint: 'Low-bitrate Dolby spatial audio downmixed to stereo' },
    ],
  },
  {
    key: 'download.codec_alternative',
    section: 'quality',
    type: 'switch',
    label: 'Fall back to the next codec',
    defaultValue: true,
  },
  {
    key: 'download.alac_max_sample_rate',
    section: 'quality',
    type: 'select',
    label: 'Highest ALAC sample rate',
    help: 'Higher-rate ALAC versions are skipped.',
    defaultValue: 192000,
    options: [
      { value: 44100, label: '44.1 kHz' },
      { value: 48000, label: '48 kHz' },
      { value: 88200, label: '88.2 kHz' },
      { value: 96000, label: '96 kHz' },
      { value: 176400, label: '176.4 kHz' },
      { value: 192000, label: '192 kHz' },
    ],
  },
  {
    key: 'download.alac_max_bit_depth',
    section: 'quality',
    type: 'select',
    label: 'Highest ALAC bit depth',
    help: 'Deeper ALAC versions are skipped.',
    defaultValue: 24,
    options: [
      { value: 16, label: '16-bit' },
      { value: 24, label: '24-bit' },
    ],
  },
  {
    key: 'download.lossless_format',
    section: 'quality',
    type: 'select',
    label: 'Lossless output format',
    help: 'Applies only to ALAC streams; AAC and Dolby Atmos stay .m4a.',
    defaultValue: 'alac',
    options: [
      { value: 'alac', label: 'ALAC (.m4a)', hint: 'Apple native container with zero re-encoding.' },
      { value: 'flac', label: 'FLAC (.flac)', hint: 'Pure-Go lossless ALAC-to-FLAC conversion with Vorbis Comments and MD5 verification.' },
    ],
  },
  {
    key: 'download.flac_compression_level',
    section: 'quality',
    type: 'select',
    label: 'FLAC compression level',
    help: 'Higher levels produce smaller files at the cost of extra CPU time; audio stays bit-identical.',
    defaultValue: 5,
    options: [
      { value: 0, label: '0 — Fastest' },
      { value: 1, label: '1' },
      { value: 2, label: '2' },
      { value: 3, label: '3' },
      { value: 4, label: '4' },
      { value: 5, label: '5 — Balanced (default)' },
      { value: 6, label: '6' },
      { value: 7, label: '7' },
      { value: 8, label: '8 — Smallest' },
    ],
  },
  {
    key: 'catalog.album_track_url_mode',
    section: 'quality',
    type: 'select',
    label: 'When an album link points to one track',
    defaultValue: 'song',
    options: [
      { value: 'song', label: 'Download that track' },
      { value: 'album', label: 'Download the whole album' },
    ],
  },
  {
    key: 'download.radio_duration_seconds',
    section: 'quality',
    type: 'number',
    label: 'Live radio recording length',
    help: 'Seconds to capture from a live Apple Music radio station (0 defaults to 30, max 3600).',
    defaultValue: 30,
    min: 0,
    max: 3600,
    unit: 's',
  },
  // Storage & files
  {
    key: 'download.downloads_dir',
    section: 'files',
    type: 'path',
    label: 'Downloads folder',
    help: 'A relative path starts at the backend’s folder.',
    defaultValue: 'data/downloads',
  },
  {
    key: 'download.temp_dir',
    section: 'files',
    type: 'path',
    label: 'Temporary folder',
    defaultValue: 'data/tmp',
  },
  {
    key: 'download.overwrite_existing',
    section: 'files',
    type: 'switch',
    label: 'Overwrite existing files',
    help: 'Off keeps a file already at a track’s path as its download.',
    defaultValue: false,
  },
  { key: 'download.library_path_format', section: 'files', type: 'template', label: 'Library', help: 'Songs, albums and artists; {SongNumber} counts across discs and {TrackNumber} restarts at 1 per disc.', defaultValue: 'library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}' },
  { key: 'download.playlist_path_format', section: 'files', type: 'template', label: 'Playlists', help: '{SongNumber} is the position in the playlist.', defaultValue: 'playlists/{PlaylistName}/{SongNumber:02d}. {SongName}' },
  { key: 'download.station_path_format', section: 'files', type: 'template', label: 'Stations', help: '{SongNumber} is the position in the station’s track list.', defaultValue: 'stations/{StationName}/{SongNumber:02d}. {SongName}' },
  {
    key: 'download.disc_folder_format',
    section: 'files',
    type: 'select',
    label: 'Multi-disc subfolder',
    help: 'Multi-disc albums only; use {TrackNumber:02d} in Library to restart numbering per disc.',
    defaultValue: '',
    options: [
      { value: '', label: 'Off' },
      { value: 'CD{DiscNumber}', label: 'CD1' },
      { value: 'Disc {DiscNumber}', label: 'Disc 1' },
      { value: 'CD{DiscNumber:02d}', label: 'CD01' },
      { value: 'Disc {DiscNumber:02d}', label: 'Disc 01' },
    ],
    custom: true,
    customPlaceholder: 'CD{DiscNumber} or Disc {DiscNumber}',
  },
  {
    key: 'download.artist_separator',
    section: 'files',
    type: 'text',
    label: 'Multi-artist separator',
    help: 'Joins multiple artists in path templates and embedded M4A artist tags, such as "; ", or leave blank to keep Apple’s wording.',
    defaultValue: '',
  },
  // Lyrics & artwork
  {
    key: 'download.cover_size',
    section: 'lyrics_artwork',
    type: 'select',
    label: 'Cover size',
    help: 'Smaller standard sizes are tried when Apple lacks this one.',
    defaultValue: '5000x5000',
    // The sizes config.example.yaml documents; Custom… takes any other.
    options: [
      { value: '5000x5000', label: '5000 × 5000 px' },
      { value: '3000x3000', label: '3000 × 3000 px' },
      { value: '1400x1400', label: '1400 × 1400 px' },
      { value: '600x600', label: '600 × 600 px' },
      { value: '300x300', label: '300 × 300 px' },
    ],
    custom: true,
    customPlaceholder: 'Width x height, as 2000x2000',
    // The backend's rule (internal/config Validate).
    pattern: '^[1-9][0-9]*x[1-9][0-9]*$',
    patternHint: 'Write it as width x height in whole pixels above 0, for example 3000x3000.',
  },
  {
    key: 'download.cover_format',
    section: 'lyrics_artwork',
    type: 'select',
    label: 'Cover format',
    defaultValue: 'jpg',
    options: [
      { value: 'jpg', label: 'JPEG (.jpg)' },
      { value: 'jpeg', label: 'JPEG (.jpeg)' },
      { value: 'png', label: 'PNG (.png)' },
    ],
  },
  { key: 'download.embed_cover', section: 'lyrics_artwork', type: 'switch', label: 'Embed the cover in each track', defaultValue: true },
  { key: 'download.save_album_cover', section: 'lyrics_artwork', type: 'switch', label: 'Save an album cover file', defaultValue: true },
  { key: 'download.save_artist_cover', section: 'lyrics_artwork', type: 'switch', label: 'Save an artist picture file', help: 'Saved in the artist’s folder, when the path has one.', defaultValue: true },
  { key: 'download.save_playlist_cover', section: 'lyrics_artwork', type: 'switch', label: 'Save a playlist cover file', defaultValue: true },
  {
    key: 'download.motion_cover_files',
    section: 'lyrics_artwork',
    type: 'set',
    label: 'Save animated cover files',
    help: 'Writes cover.mp4 (1:1) and/or cover_tall.mp4 (3:4) in the album or curated playlist folder. Typically 5-60 MiB each.',
    defaultValue: [],
    options: [
      { value: 'square', label: '1:1 Square' },
      { value: 'tall', label: '3:4 Tall' },
    ],
  },
  {
    key: 'download.motion_cover_quality',
    section: 'lyrics_artwork',
    type: 'select',
    label: 'Animated cover quality',
    defaultValue: 'hevc',
    options: [
      { value: 'hevc', label: 'HEVC (up to 4K)', hint: 'Highest-resolution HEVC (up to 2160x2160 / 2048x2732), falling back to H.264.' },
      { value: 'h264', label: 'H.264 (up to 1080p)', hint: 'Highest-resolution H.264 for broad player compatibility.' },
      { value: 'balanced', label: 'H.264 balanced (~768p)', hint: 'Smaller H.264 files (~5-6 MiB each).' },
    ],
  },
  { key: 'download.embed_lyrics', section: 'lyrics_artwork', type: 'switch', label: 'Embed lyrics in each track', defaultValue: true },
  {
    key: 'download.lyrics_files',
    section: 'lyrics_artwork',
    type: 'set',
    label: 'Lyrics files next to each track',
    help: 'LRC suits most players; TTML keeps Apple’s word timing, translation and romanization, which Navidrome 0.63+ reads.',
    defaultValue: [],
    options: [
      { value: 'lrc', label: 'LRC' },
      { value: 'ttml', label: 'TTML' },
    ],
  },
  {
    key: 'download.lyrics_timing',
    section: 'lyrics_artwork',
    type: 'select',
    label: 'Lyrics timing',
    help: 'Word by word is Enhanced LRC; songs Apple doesn’t time word by word stay line by line.',
    defaultValue: 'line',
    options: [
      { value: 'line', label: 'Line by line' },
      { value: 'word', label: 'Word by word' },
    ],
  },
  {
    key: 'download.lyrics_extras',
    section: 'lyrics_artwork',
    type: 'set',
    label: 'Extra lines in LRC',
    help: 'Added under each LRC line when Apple has them; the translation is in the catalog language.',
    defaultValue: [],
    options: [
      { value: 'translation', label: 'Translation' },
      { value: 'pronunciation', label: 'Romanization' },
    ],
  },
  // Jobs
  { key: 'download.max_running_jobs', section: 'jobs', type: 'number', label: 'Jobs at once', help: `1-32. ${RESTART}`, defaultValue: 3, min: 1, max: 32, restart: true },
  { key: 'download.max_parallel_downloads', section: 'jobs', type: 'number', label: 'Parallel track downloads', help: `1-64. ${RESTART}`, defaultValue: 16, min: 1, max: 64, restart: true },
  { key: 'catalog.max_parallel_requests', section: 'jobs', type: 'number', label: 'Apple Music requests at once', help: `1-64. ${RESTART}`, defaultValue: 16, min: 1, max: 64, restart: true },
  {
    key: 'download.max_attempts',
    section: 'jobs',
    type: 'number',
    label: 'Tries per file',
    help: 'For each step of a track (1-10).',
    defaultValue: 3,
    min: 1,
    max: 10,
  },
  {
    key: 'download.give_up_after_runs',
    section: 'jobs',
    type: 'number',
    label: 'Runs before giving up',
    help: 'For a failed track, retried after 30 min, then 2 h; 0: never (0-20).',
    defaultValue: 3,
    min: 0,
    max: 20,
  },
  {
    key: 'download.check_integrity',
    section: 'jobs',
    type: 'switch',
    label: 'Check file integrity',
    help: "Verifies container and codec packets in pure Go, patches Apple's damaged ALAC escape-frame tails for decodability, and warns when source tail samples were lost.",
    defaultValue: true,
  },
  {
    key: 'download.alac_escape_repair',
    section: 'jobs',
    type: 'select',
    label: 'ALAC damaged-frame repair',
    help: 'Applies when integrity check is on. Keep as-is leaves decrypted packets untouched; VAR(16)/AR24 click concealment smooths overwritten escape-frame tail samples to remove clicks (lossy; source-damage warnings remain).',
    defaultValue: 'end_only',
    options: [
      { value: 'none', label: 'Keep as-is (untouched)' },
      { value: 'end_only', label: 'End tag only (preserve source samples)' },
      { value: 'conceal', label: 'VAR(16)/AR24 click concealment (lossy smoothing)' },
    ],
  },
  {
    key: 'download.media_cdn_ip',
    section: 'jobs',
    type: 'text',
    label: 'Apple media CDN IP',
    help: 'Pin one or more edge IPs (comma-separated). Blank uses DNS.',
    placeholder: '17.253.85.134, 17.253.85.138',
    probeTarget: 'media_cdn_ip',
    defaultValue: '',
  },
  {
    key: 'catalog.proxy',
    section: 'jobs',
    type: 'text',
    label: 'Catalog proxy',
    help: 'HTTP/SOCKS5 proxy for Apple Music metadata, artwork, and account requests (e.g. WARP); media downloads stay direct.',
    placeholder: 'socks5://127.0.0.1:40000',
    probeTarget: 'catalog_proxy',
    defaultValue: '',
  },
  {
    key: 'catalog.motion_artwork_enabled',
    section: 'lyrics_artwork',
    type: 'switch',
    label: 'Look up animated covers',
    help: 'One extra request per album; it never holds up a download.',
    defaultValue: true,
  },
  // Library sync
  {
    key: 'library_sync.enabled',
    section: 'library_sync',
    type: 'switch',
    label: 'Watch my library',
    help: 'Needs a signed-in account.',
    defaultValue: false,
  },
  {
    key: 'library_sync.interval_minutes',
    section: 'library_sync',
    type: 'number',
    label: 'Check every',
    help: 'A check is usually one Apple request (1-1440).',
    defaultValue: 15,
    min: 1,
    max: 1440,
    unit: 'min',
  },
  {
    key: 'apple_library.sync_interval_minutes',
    section: 'library_sync',
    type: 'number',
    label: 'Sync Apple library every',
    help: '0 turns it off (0-1440).',
    defaultValue: 30,
    min: 0,
    max: 1440,
    unit: 'min',
  },
  {
    key: 'apple_library.full_sync_hours',
    section: 'library_sync',
    type: 'number',
    label: 'Full Apple library sync every',
    help: '0 turns it off (0-720).',
    defaultValue: 24,
    min: 0,
    max: 720,
    unit: 'h',
  },
  // Logs
  {
    key: 'logging.level',
    section: 'logging',
    type: 'select',
    label: 'Log level',
    defaultValue: 'info',
    options: [
      { value: 'debug', label: 'Debug' },
      { value: 'info', label: 'Info' },
      { value: 'warn', label: 'Warn' },
      { value: 'error', label: 'Error' },
    ],
  },
];

/**
 * RuntimeConfig keys the page shows no field for, each with the reason.
 */
export const NOT_EDITED = {
  'wrapper.timeout_seconds': 'remote wrapper HTTP timeout in seconds (set in config.yaml)',
  'catalog.token_cache_ttl_hours': 'internal developer token cache TTL (set in config.yaml)',
  'download.progress_event_interval_ms': 'internal SSE progress throttling interval (set in config.yaml)',
  'logging.access_log': 'server ops HTTP access log toggle (set in config.yaml)',
  'logging.console': 'server ops stdout log toggle (set in config.yaml)',
  'logging.buffer_size': 'internal in-memory log buffer size (set in config.yaml)',
  'simulate.enabled': 'developer/CI test simulation mode (set in config.yaml or CLI)',
  'simulate.min_speed_kbps': 'developer/CI test simulation speed bound (set in config.yaml or CLI)',
  'simulate.max_speed_kbps': 'developer/CI test simulation speed bound (set in config.yaml or CLI)',
};

export const FIELD_KEYS = FIELDS.map((f) => f.key);
export const BY_KEY = new Map(FIELDS.map((f) => [f.key, f]));

export const fieldByKey = (key) => BY_KEY.get(key);

const has = (list, v) => Array.isArray(list) && list.includes(v);
// Fields that apply only while another value allows them: shown disabled,
// never hidden, so the section keeps its height when a switch flips.
const REQUIRES = {
  'download.alac_max_sample_rate': (v) => has(v('download.quality_priority'), 'alac'),
  'download.alac_max_bit_depth': (v) => has(v('download.quality_priority'), 'alac'),
  'download.lossless_format': (v) => has(v('download.quality_priority'), 'alac'),
  'download.flac_compression_level': (v) => has(v('download.quality_priority'), 'alac') && v('download.lossless_format') === 'flac',
  'download.motion_cover_quality': (v) => Array.isArray(v('download.motion_cover_files')) && v('download.motion_cover_files').length > 0,
  'download.lyrics_timing': (v) => v('download.embed_lyrics') === true || has(v('download.lyrics_files'), 'lrc'),
  'download.lyrics_extras': (v) => v('download.embed_lyrics') === true || has(v('download.lyrics_files'), 'lrc'),
};

/** Whether the field of `key` takes no input under the values `valueOf` gives (the draft over the base). */
export const fieldDisabled = (key, valueOf) => Object.hasOwn(REQUIRES, key) && !REQUIRES[key](valueOf);
export const sectionFields = (id) => FIELDS.filter((f) => f.section === id);

/** A value as the page words it: On/Off, an option's label, a list of labels, a number with its unit. */
export function valueLabel(field, v) {
  const label = (x) => (field.options.find((o) => o.value === x) || { label: String(x) }).label;
  switch (field.type) {
    case 'switch':
      return v ? 'On' : 'Off';
    case 'select':
      return label(v);
    case 'list':
    case 'set':
      return Array.isArray(v) && v.length ? v.map(label).join(', ') : 'None';
    case 'number':
      return field.unit ? `${v} ${field.unit}` : String(v);
    default:
      return v === '' ? 'Empty' : String(v);
  }
}
