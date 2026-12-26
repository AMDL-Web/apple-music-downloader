import { localTokenState } from './user-token.js';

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

const CATALOG_LANGUAGE_ALIASES = {
  'zh-cn': 'zh-Hans_CN',
  'zh_cn': 'zh-Hans_CN',
  'zh-hans': 'zh-Hans_CN',
  'zh-hans-cn': 'zh-Hans_CN',
  'zh-hans_cn': 'zh-Hans_CN',
  'zh_hans_cn': 'zh-Hans_CN',
  'zh-tw': 'zh-Hant_TW',
  'zh_tw': 'zh-Hant_TW',
  'zh-hant': 'zh-Hant_TW',
  'zh-hant-tw': 'zh-Hant_TW',
  'zh-hant_tw': 'zh-Hant_TW',
  'zh_hant_tw': 'zh-Hant_TW',
  'en-us': 'en-US',
  'en_us': 'en-US',
  'ja-jp': 'ja-JP',
  'ja_jp': 'ja-JP',
};

/** Normalizes common catalog.language aliases (e.g. zh-CN, zh-Hans-CN) onto preset values. */
export function normalizeCatalogLanguage(raw) {
  if (typeof raw !== 'string') return '';
  const s = raw.trim();
  if (!s) return '';
  return CATALOG_LANGUAGE_ALIASES[s.toLowerCase()] || s;
}

/**
 * Normalizes a cover size input (single positive pixel integer such as "5000",
 * or "{width}x{height}" using x, X, ×, or * with optional spaces) into the
 * canonical lowercase "{width}x{height}" form, or "" when invalid.
 */
export function normalizeCoverSize(raw) {
  if (typeof raw !== 'string') return '';
  const s = raw.trim();
  if (!s) return '';
  if (/^(?:original|0x0ss)$/i.test(s)) return 'original';
  if (/^[1-9][0-9]*$/.test(s)) return `${s}x${s}`;
  const m = /^([1-9][0-9]*)\s*[xX×*]\s*([1-9][0-9]*)$/.exec(s);
  return m ? `${m[1]}x${m[2]}` : '';
}

/** Formats a canonical square "NxN" cover size as "N" for single-number custom editing. */
export function formatCoverSizeCustom(raw) {
  if (typeof raw !== 'string') return raw === undefined || raw === null ? '' : String(raw);
  const m = /^([1-9][0-9]*)x([1-9][0-9]*)$/.exec(raw);
  return m && m[1] === m[2] ? m[1] : raw;
}

/** Formats a saved cover size for summaries: "Original", "5000 px" for square, "1200 × 800 px" for rectangular. */
export function formatCoverSizeLabel(raw) {
  if (typeof raw !== 'string' || !raw) return '';
  const norm = normalizeCoverSize(raw) || raw;
  if (norm === 'original') return 'Original';
  const m = /^([1-9][0-9]*)x([1-9][0-9]*)$/.exec(norm);
  if (!m) return raw;
  return m[1] === m[2] ? `${m[1]} px` : `${m[1]} × ${m[2]} px`;
}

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
    group: 'catalog',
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
    group: 'catalog',
    type: 'select',
    label: 'Catalog language',
    help: `Used for tags and folders; changing redownloads albums. ${RESTART}`,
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
    normalize: normalizeCatalogLanguage,
  },
  {
    key: 'wrapper.enabled',
    section: 'account',
    group: 'wrapper',
    type: 'switch',
    label: 'Enable remote decryption backend',
    help: 'Turn off to pause remote decryption while keeping the URL and token.',
    defaultValue: true,
  },
  {
    key: 'wrapper.address',
    section: 'account',
    group: 'wrapper',
    type: 'text',
    label: 'Remote decryption backend URL',
    help: 'Optional remote decryption backend. Leave blank to use built-in decryption.',
    placeholder: 'https://wrapper.example.com',
    probeTarget: 'remote_wrapper',
    defaultValue: '',
  },
  {
    key: 'wrapper.token',
    section: 'account',
    group: 'wrapper',
    type: 'token',
    label: 'Remote decryption backend token',
    defaultValue: '',
  },
  {
    key: 'wrapper.max_requests_per_second',
    section: 'account',
    group: 'wrapper',
    type: 'number',
    label: 'Request rate limit',
    help: 'Total requests per second across all endpoints. Set 0 for unlimited.',
    min: 0,
    max: 1000,
    unit: 'req/s',
    defaultValue: 5,
  },
  // Quality
  {
    key: 'download.quality_priority',
    section: 'quality',
    group: 'codecs',
    type: 'list',
    label: 'Codec priority',
    defaultValue: ['alac', 'aac', 'aac-classic'],
    minItems: 1,
    addNoun: 'codec',
    options: [
      { value: 'alac', label: 'ALAC (lossless)', hint: 'Apple Lossless, up to the limits below' },
      { value: 'ec3', label: 'Dolby Atmos (E-AC-3)', hint: 'Dolby Atmos in Dolby Digital Plus' },
      { value: 'ac3', label: 'Dolby Digital (AC-3)', hint: 'Dolby Digital surround' },
      { value: 'aac', label: 'AAC (Enhanced HLS)', hint: 'The native Enhanced HLS AAC stream' },
      { value: 'aac-classic', label: 'AAC Classic (M4P)', hint: 'Classic non-fragmented AAC audio (up to 256 kbps)' },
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
    group: 'codecs',
    type: 'switch',
    label: 'Allow fallback',
    defaultValue: true,
  },
  {
    key: 'download.alac_max_sample_rate',
    section: 'quality',
    group: 'lossless',
    type: 'select',
    label: 'Highest ALAC sample rate',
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
    group: 'lossless',
    type: 'select',
    label: 'Highest ALAC bit depth',
    defaultValue: 24,
    options: [
      { value: 16, label: '16-bit' },
      { value: 24, label: '24-bit' },
    ],
  },
  {
    key: 'download.lossless_format',
    section: 'quality',
    group: 'lossless',
    type: 'select',
    label: 'Lossless output format',
    defaultValue: 'alac',
    options: [
      { value: 'alac', label: 'ALAC (.m4a)', hint: 'Native .m4a' },
      { value: 'flac', label: 'FLAC (.flac)', hint: 'MD5-verified FLAC' },
    ],
  },
  {
    key: 'download.check_integrity',
    section: 'quality',
    group: 'integrity',
    type: 'switch',
    label: 'Check file integrity',
    help: 'Catches truncated downloads and broken ALAC packets.',
    defaultValue: true,
  },
  {
    key: 'download.alac_escape_repair',
    section: 'quality',
    group: 'integrity',
    type: 'select',
    label: 'ALAC frame repair',
    defaultValue: 'end_only',
    options: [
      { value: 'none', label: 'Keep as-is', hint: 'Keeps raw decrypted packets; damaged frames may click.' },
      { value: 'end_only', label: 'End tag only', hint: 'Patches missing terminators while keeping original samples.' },
      { value: 'conceal', label: 'Click concealment (lossy)', hint: 'Smooths damaged tail samples to remove clicks.' },
    ],
  },
  {
    key: 'download.alac_repair_remote_enabled',
    section: 'quality',
    group: 'integrity',
    type: 'switch',
    label: 'Remote lossless repair',
    help: 'Verifies and restores damaged ALAC samples via an external v2 endpoint.',
    defaultValue: false,
  },
  {
    key: 'download.alac_repair_remote_url',
    section: 'quality',
    group: 'integrity',
    type: 'text',
    label: 'Repair service URL',
    help: 'HTTP/HTTPS endpoint implementing the v2 challenge-response protocol.',
    placeholder: 'https://repair.amdl.dev',
    probeTarget: 'alac_repair_remote',
    defaultValue: 'https://repair.amdl.dev',
  },
  {
    key: 'download.alac_repair_remote_token',
    section: 'quality',
    group: 'integrity',
    type: 'token',
    label: 'Access token',
    help: 'Optional. Leave blank if the server does not require authentication.',
    defaultValue: '',
  },
  {
    key: 'download.alac_repair_remote_mark',
    section: 'quality',
    group: 'integrity',
    type: 'select',
    label: 'After repair',
    defaultValue: 'repaired',
    options: [
      { value: 'repaired', label: 'Mark as repaired', hint: 'Clears AlacBroken, writes AlacRepaired, and shows a repaired badge.' },
      { value: 'clear', label: 'Clear completely', hint: 'Removes AlacBroken and clears the database damage record completely.' },
    ],
  },
  {
    key: 'download.replaygain',
    section: 'quality',
    group: 'loudness',
    type: 'select',
    label: 'ReplayGain',
    defaultValue: 'off',
    options: [
      { value: 'off', label: 'Off', hint: 'Stereo downloads keep container loudness without ReplayGain tags.' },
      { value: 'track', label: 'Track gain', hint: 'Writes per-track gain for stereo downloads (skips Atmos).' },
      { value: 'album', label: 'Album + track gain', hint: 'Writes album and track gain for stereo albums (skips Atmos).' },
    ],
  },
  // Music videos
  {
    key: 'download.music_video_quality',
    section: 'music_video',
    group: 'video_quality',
    type: 'select',
    label: 'Max resolution',
    help: 'Picks the highest tier up to this cap.',
    defaultValue: '2160p',
    options: [
      { value: '2160p', label: '4K (2160p)' },
      { value: '1080p', label: '1080p HD' },
      { value: '720p', label: '720p HD' },
      { value: '480p', label: '480p SD' },
      { value: 'sd', label: 'SD' },
    ],
  },
  {
    key: 'download.music_video_codec',
    section: 'music_video',
    group: 'video_quality',
    type: 'select',
    label: 'Video codec',
    defaultValue: 'hevc',
    options: [
      { value: 'hevc', label: 'HEVC first' },
      { value: 'h264', label: 'H.264 first' },
    ],
  },
  {
    key: 'download.music_video_dynamic_range',
    section: 'music_video',
    group: 'video_quality',
    type: 'select',
    label: 'Dynamic range',
    defaultValue: 'hdr',
    options: [
      { value: 'hdr', label: 'HDR first', hint: 'Prefers HDR10/HLG and skips Dolby Vision.' },
      { value: 'dv', label: 'Dolby Vision first', hint: 'Prefers Dolby Vision for compatible displays.' },
      { value: 'sdr', label: 'SDR only', hint: 'Always selects SDR for consistent colors.' },
    ],
  },
  {
    key: 'download.music_video_audio',
    section: 'music_video',
    group: 'video_quality',
    type: 'select',
    label: 'Video audio',
    defaultValue: 'aac',
    options: [
      { value: 'aac', label: 'Stereo AAC' },
      { value: 'atmos', label: 'Dolby Atmos first' },
      { value: 'ac3', label: 'Dolby Digital first' },
    ],
  },
  {
    key: 'download.music_video_embed_subtitles',
    section: 'music_video',
    group: 'mv_subtitles',
    type: 'switch',
    label: 'Embed subtitles',
    defaultValue: true,
  },
  {
    key: 'download.music_video_subtitle_files',
    section: 'music_video',
    group: 'mv_subtitles',
    type: 'set',
    label: 'Subtitle files',
    defaultValue: [],
    options: [
      { value: 'srt', label: 'SRT' },
      { value: 'vtt', label: 'WebVTT' },
    ],
  },
  { key: 'download.music_video_path_format', section: 'music_video', group: 'names', type: 'template', label: 'Music videos', defaultValue: 'music-videos/{ArtistName}/{SongName}' },
  // Storage & files
  {
    key: 'download.downloads_dir',
    section: 'files',
    group: 'folders',
    type: 'path',
    label: 'Downloads folder',
    help: 'A relative path starts at the backend’s folder.',
    defaultValue: 'data/downloads',
  },
  {
    key: 'download.temp_dir',
    section: 'files',
    group: 'folders',
    type: 'path',
    label: 'Temporary folder',
    defaultValue: 'data/tmp',
  },
  {
    key: 'download.overwrite_existing',
    section: 'files',
    group: 'folders',
    type: 'switch',
    label: 'Overwrite existing files',
    help: 'Off keeps a file already at a track’s path as its download.',
    defaultValue: false,
  },
  { key: 'download.library_path_format', section: 'files', group: 'names', type: 'template', label: 'Library', help: 'Songs, albums and artists; {SongNumber} counts across discs and {TrackNumber} restarts at 1 per disc.', defaultValue: 'library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}' },
  { key: 'download.playlist_path_format', section: 'files', group: 'names', type: 'template', label: 'Playlists', help: '{SongNumber} is the position in the playlist.', defaultValue: 'playlists/{PlaylistName}/{SongNumber:02d}. {SongName}' },
  { key: 'download.station_path_format', section: 'files', group: 'names', type: 'template', label: 'Stations', help: '{SongNumber} is the position in the station’s track list.', defaultValue: 'stations/{StationName}/{SongNumber:02d}. {SongName}' },
  { key: 'download.disc_folder_format', section: 'files', group: 'names', type: 'select',
    label: 'Multi-disc subfolder',
    help: 'Skipped for single-disc albums.',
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
    key: 'download.disabled_tags',
    section: 'files',
    type: 'set',
    label: 'Embedded tags',
    help: 'Write checked tags to new M4A and FLAC downloads.',
    defaultValue: [],
    inverted: true,
    options: [
      'TITLE', 'ARTIST', 'ALBUM', 'ALBUMARTIST', 'COMPOSER',
      'GENRE', 'TRACKNUMBER', 'TRACKTOTAL', 'DISCNUMBER', 'DISCTOTAL',
      'DATE', 'RELEASETIME', 'LABEL', 'PUBLISHER', 'PERFORMER',
      'ARTISTS', 'ALBUMARTISTS', 'ISRC', 'UPC', 'COPYRIGHT',
      'TITLESORT', 'ARTISTSORT', 'ALBUMSORT', 'ALBUMARTISTSORT', 'COMPOSERSORT',
      'ITUNESALBUMID', 'ITUNESARTISTID', 'ITUNESCATALOGID', 'ITUNESADVISORY',
      'ALACBROKEN',
    ].map((value) => ({ value, label: value })),
  },
  // Lyrics & artwork
  {
    key: 'download.cover_size',
    section: 'lyrics_artwork',
    group: 'defaults',
    type: 'select',
    label: 'Cover size',
    defaultValue: '5000x5000',
    // The sizes config.example.yaml documents; Custom… takes any other.
    options: [
      { value: 'original', label: 'Original' },
      { value: '5000x5000', label: '5000 px' },
      { value: '3000x3000', label: '3000 px' },
      { value: '1400x1400', label: '1400 px' },
      { value: '600x600', label: '600 px' },
      { value: '300x300', label: '300 px' },
    ],
    custom: true,
    customPlaceholder: 'Pixels, e.g. 2000 or 1200x800',
    // The backend's rule (internal/config Validate / NormalizeCoverSize).
    pattern: '^\\s*([Oo][Rr][Ii][Gg][Ii][Nn][Aa][Ll]|0[xX]0[sS][sS]|[1-9][0-9]*(\\s*[xX×*]\\s*[1-9][0-9]*)?)\\s*$',
    patternHint: 'Enter original, 0x0ss, or pixels above 0 (e.g. 3000 or 1200x800).',
    normalize: normalizeCoverSize,
    formatCustom: formatCoverSizeCustom,
  },
  {
    key: 'download.cover_format',
    section: 'lyrics_artwork',
    group: 'defaults',
    type: 'select',
    label: 'Cover format',
    defaultValue: 'jpg',
    options: [
      { value: 'jpg', label: 'JPEG (.jpg)' },
      { value: 'jpg-100', label: 'JPEG 100% (.jpg)' },
      { value: 'jpeg', label: 'JPEG (.jpeg)' },
      { value: 'png', label: 'PNG (.png)' },
    ],
  },
  { key: 'download.embed_cover', section: 'lyrics_artwork', group: 'embedded', type: 'switch', label: 'Embedded cover', defaultValue: true },
  {
    key: 'download.embed_cover_size',
    section: 'lyrics_artwork',
    group: 'embedded',
    type: 'select',
    label: 'Embedded cover size',
    defaultValue: '',
    options: [
      { value: '', label: 'Use default' },
      { value: 'original', label: 'Original' },
      { value: '5000x5000', label: '5000 px' },
      { value: '3000x3000', label: '3000 px' },
      { value: '1400x1400', label: '1400 px' },
      { value: '600x600', label: '600 px' },
      { value: '300x300', label: '300 px' },
    ],
    custom: true,
    customPlaceholder: 'Pixels, e.g. 1400 or 1200x800',
    pattern: '^\\s*([Oo][Rr][Ii][Gg][Ii][Nn][Aa][Ll]|0[xX]0[sS][sS]|[1-9][0-9]*(\\s*[xX×*]\\s*[1-9][0-9]*)?)\\s*$',
    patternHint: 'Enter original, 0x0ss, or pixels above 0 (e.g. 1400 or 1200x800).',
    normalize: normalizeCoverSize,
    formatCustom: formatCoverSizeCustom,
  },
  {
    key: 'download.embed_cover_format',
    section: 'lyrics_artwork',
    group: 'embedded',
    type: 'select',
    label: 'Embedded cover format',
    defaultValue: '',
    options: [
      { value: '', label: 'Use default' },
      { value: 'jpg', label: 'JPEG (.jpg)' },
      { value: 'jpg-100', label: 'JPEG 100% (.jpg)' },
      { value: 'jpeg', label: 'JPEG (.jpeg)' },
      { value: 'png', label: 'PNG (.png)' },
    ],
  },
  { key: 'download.save_album_cover', section: 'lyrics_artwork', group: 'images', type: 'switch', label: 'Album cover', defaultValue: true },
  { key: 'download.save_artist_cover', section: 'lyrics_artwork', group: 'images', type: 'switch', label: 'Artist photo', defaultValue: true },
  { key: 'download.save_playlist_cover', section: 'lyrics_artwork', group: 'images', type: 'switch', label: 'Playlist cover', defaultValue: true },
  {
    key: 'catalog.motion_artwork_enabled',
    section: 'lyrics_artwork',
    group: 'motion',
    type: 'switch',
    label: 'Show animated covers in the app',
    help: 'Independent of saved video files.',
    defaultValue: true,
  },
  {
    key: 'download.motion_cover_files',
    section: 'lyrics_artwork',
    group: 'motion',
    type: 'set',
    label: 'Save video files',
    help: 'Saves cover.mp4 / cover_tall.mp4 (~5–60 MiB each).',
    defaultValue: [],
    options: [
      { value: 'square', label: '1:1 Square' },
      { value: 'tall', label: '3:4 Tall' },
    ],
  },
  {
    key: 'download.motion_cover_quality',
    section: 'lyrics_artwork',
    group: 'motion',
    type: 'select',
    label: 'Video quality',
    defaultValue: 'hevc',
    options: [
      { value: 'hevc', label: 'HEVC (up to 4K)', hint: 'Highest-resolution HEVC (up to 2160x2160 / 2048x2732), falling back to H.264.' },
      { value: 'h264', label: 'H.264 (up to 1080p)', hint: 'Highest-resolution H.264 for broad player compatibility.' },
      { value: 'balanced', label: 'H.264 balanced (~768p)', hint: 'Smaller H.264 files (~5-6 MiB each).' },
    ],
  },
  { key: 'download.embed_lyrics', section: 'lyrics_artwork', type: 'switch', label: 'Embedded lyrics', defaultValue: true },
  {
    key: 'download.lyrics_timing',
    section: 'lyrics_artwork',
    type: 'select',
    label: 'Embedded timing',
    help: 'Word by word uses Enhanced LRC when available.',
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
    label: 'Embedded extra lines',
    defaultValue: [],
    options: [
      { value: 'translation', label: 'Translation' },
      { value: 'pronunciation', label: 'Romanization' },
    ],
  },
  {
    key: 'download.lyrics_files',
    section: 'lyrics_artwork',
    type: 'set',
    label: 'Lyrics files next to each track',
    help: 'LRC for most players; TTML keeps word timing and translations.',
    defaultValue: [],
    options: [
      { value: 'lrc', label: 'LRC' },
      { value: 'ttml', label: 'TTML' },
    ],
  },
  {
    key: 'download.lyrics_file_timing',
    section: 'lyrics_artwork',
    type: 'select',
    label: 'LRC file timing',
    defaultValue: '',
    options: [
      { value: '', label: 'Match embedded' },
      { value: 'line', label: 'Line by line' },
      { value: 'word', label: 'Word by word' },
    ],
  },
  {
    key: 'download.lyrics_file_extras',
    section: 'lyrics_artwork',
    type: 'select',
    label: 'LRC file extra lines',
    defaultValue: '',
    options: [
      { value: '', label: 'Match embedded' },
      { value: 'none', label: 'None' },
      { value: 'translation', label: 'Translation' },
      { value: 'pronunciation', label: 'Romanization' },
      { value: 'both', label: 'Both' },
    ],
  },
  // Jobs
  {
    key: 'catalog.album_track_url_mode',
    section: 'jobs',
    group: 'behavior',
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
    section: 'jobs',
    group: 'behavior',
    type: 'number',
    label: 'Live radio recording length',
    help: 'Use 0 for the default of 30 seconds (max 3600).',
    defaultValue: 30,
    min: 0,
    max: 3600,
    unit: 's',
  },
  { key: 'download.max_running_jobs', section: 'jobs', group: 'parallel', type: 'number', label: 'Jobs at once', defaultValue: 16, min: 1, max: 32, restart: true },
  { key: 'download.max_parallel_downloads', section: 'jobs', group: 'parallel', type: 'number', label: 'Parallel tracks', defaultValue: 16, min: 1, max: 64, restart: true },
  { key: 'catalog.max_parallel_requests', section: 'jobs', group: 'parallel', type: 'number', label: 'API requests', defaultValue: 16, min: 1, max: 64, restart: true },
  {
    key: 'download.max_attempts',
    section: 'jobs',
    group: 'failure',
    type: 'number',
    label: 'Attempts per step',
    help: 'Includes the first attempt (1–10).',
    defaultValue: 3,
    min: 1,
    max: 10,
  },
  {
    key: 'download.give_up_after_runs',
    section: 'jobs',
    group: 'failure',
    type: 'number',
    label: 'Runs before giving up',
    help: 'For a failed track, retried after 30 min, then 2 h; 0: never (0-20).',
    defaultValue: 3,
    min: 0,
    max: 20,
  },
  {
    key: 'download.media_cdn_auto',
    section: 'jobs',
    group: 'network',
    type: 'switch',
    label: 'Auto-select media CDN',
    help: 'Tests when idle. Each run can use hundreds of MB.',
    defaultValue: false,
  },
  {
    key: 'download.media_cdn_ip',
    section: 'jobs',
    group: 'network',
    type: 'text',
    label: 'Apple media CDN IP',
    help: 'Manual IPs, separated by commas. Leave blank for DNS.',
    placeholder: '17.253.85.134, 17.253.85.138',
    probeTarget: 'media_cdn_ip',
    defaultValue: '',
  },
  {
    key: 'catalog.proxy',
    section: 'jobs',
    group: 'network',
    type: 'text',
    label: 'Catalog proxy',
    help: 'HTTP/SOCKS5 proxy for API and account calls; media stays direct.',
    placeholder: 'socks5://127.0.0.1:40000',
    probeTarget: 'catalog_proxy',
    defaultValue: '',
  },
  // Library sync
  {
    key: 'library_sync.enabled',
    section: 'library_sync',
    group: 'automatic',
    type: 'switch',
    label: 'Auto-download new albums',
    help: 'Only for accounts with auto-download enabled.',
    defaultValue: false,
  },
  {
    key: 'library_sync.interval_minutes',
    section: 'library_sync',
    group: 'automatic',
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
    group: 'updates',
    type: 'number',
    label: 'Incremental update',
    defaultValue: 30,
    min: 0,
    max: 1440,
    unit: 'min',
  },
  {
    key: 'apple_library.full_sync_hours',
    section: 'library_sync',
    group: 'updates',
    type: 'number',
    label: 'Full update',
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
  'download.artist_separator': 'migrated to Processing rules; the legacy key is read-only',
  'wrapper.timeout_seconds': 'remote decryption backend HTTP timeout in seconds (set in config.yaml)',
  'catalog.token_cache_ttl_hours': 'internal developer token cache TTL (set in config.yaml)',
  'download.alac_repair_remote_timeout_seconds': 'remote ALAC repair HTTP timeout in seconds (set in config.yaml)',
  'download.flac_compression_level': 'FLAC encoder effort level 0-8 (defaults to 5; set in config.yaml or API)',
  'download.progress_event_interval_ms': 'internal SSE progress throttling interval (set in config.yaml)',
  'logging.access_log': 'server ops HTTP access log toggle (set in config.yaml)',
  'logging.console': 'server ops stdout log toggle (set in config.yaml)',
  'logging.buffer_size': 'internal in-memory log buffer size (set in config.yaml)',
  'simulate.enabled': 'developer/CI test simulation mode (set in config.yaml or CLI)',
  'simulate.min_speed_kbps': 'developer/CI test simulation speed bound (set in config.yaml or CLI)',
  'simulate.max_speed_kbps': 'developer/CI test simulation speed bound (set in config.yaml or CLI)',
};

/** Display titles for visual sub-groups inside Settings sections. */
export const FIELD_GROUP_LABELS = {
  catalog: 'Catalog preferences',
  wrapper: 'Remote decryption backend',
  codecs: 'Codec priority',
  lossless: 'Lossless audio',
  integrity: 'File verification',
  loudness: 'Loudness',
  video_quality: 'Video quality',
  mv_subtitles: 'Subtitles',
  folders: 'Folders',
  names: 'File names',
  defaults: 'Static covers',
  embedded: 'Static covers',
  images: 'Save separate files',
  motion: 'Animated covers',
  behavior: 'Download behavior',
  parallel: 'Concurrency limits',
  failure: 'Retries',
  network: 'Network',
  automatic: 'New albums',
  updates: 'Library updates',
};

export const FIELD_KEYS = FIELDS.map((f) => f.key);
export const BY_KEY = new Map(FIELDS.map((f) => [f.key, f]));

export const fieldByKey = (key) => BY_KEY.get(key);

const has = (list, v) => Array.isArray(list) && list.includes(v);
const savesLRC = (v) => has(v('download.lyrics_files'), 'lrc');
const usesLyricsDefault = (override) => (v) => v('download.embed_lyrics') === true || (savesLRC(v) && !v(override));
// Fields that apply only while another value allows them: shown disabled,
// never hidden, so the section keeps its height when a switch flips.
const REQUIRES = {
  'wrapper.enabled': (v) => String(v('wrapper.address') || '').trim() !== '',
  'wrapper.max_requests_per_second': (v) => String(v('wrapper.address') || '').trim() !== '' && v('wrapper.enabled') !== false,
  'download.alac_escape_repair': (v) => v('download.check_integrity') === true,
  'download.alac_repair_remote_enabled': (v) => v('download.check_integrity') === true,
  'download.alac_repair_remote_url': (v) => v('download.check_integrity') === true && v('download.alac_repair_remote_enabled') === true,
  'download.alac_repair_remote_token': (v) => v('download.check_integrity') === true && v('download.alac_repair_remote_enabled') === true,
  'download.alac_repair_remote_mark': (v) => v('download.check_integrity') === true && v('download.alac_repair_remote_enabled') === true,
  'library_sync.interval_minutes': (v) => v('library_sync.enabled') === true,
  'download.alac_max_sample_rate': (v) => has(v('download.quality_priority'), 'alac'),
  'download.alac_max_bit_depth': (v) => has(v('download.quality_priority'), 'alac'),
  'download.lossless_format': (v) => has(v('download.quality_priority'), 'alac'),
  'download.embed_cover_size': (v) => v('download.embed_cover') === true,
  'download.embed_cover_format': (v) => v('download.embed_cover') === true,
  'download.motion_cover_quality': (v) => Array.isArray(v('download.motion_cover_files')) && v('download.motion_cover_files').length > 0,
  'download.lyrics_timing': usesLyricsDefault('download.lyrics_file_timing'),
  'download.lyrics_file_timing': savesLRC,
  'download.lyrics_extras': usesLyricsDefault('download.lyrics_file_extras'),
  'download.lyrics_file_extras': savesLRC,
  'download.music_video_dynamic_range': (v) => {
    const q = String(v('download.music_video_quality') ?? '2160p').trim().toLowerCase();
    if (q === '' || q === 'best' || q === '4k' || q === '2160p') return true;
    return String(v('download.music_video_codec') || 'hevc').trim().toLowerCase() !== 'h264';
  },
};

export const LOCAL_ACCOUNT_REQUIRED = 'Requires a local account.';
export const LOCAL_ACCOUNT_ONLY = 'Local account only';

const LOCAL_ACCOUNT_ONLY_KEYS = new Set([
  'library_sync.enabled',
  'library_sync.interval_minutes',
  'apple_library.sync_interval_minutes',
  'apple_library.full_sync_hours',
  'download.radio_duration_seconds',
]);

const MUSIC_VIDEO_KEYS = new Set([
  'download.music_video_quality',
  'download.music_video_codec',
  'download.music_video_dynamic_range',
  'download.music_video_audio',
  'download.music_video_embed_subtitles',
  'download.music_video_subtitle_files',
  'download.music_video_path_format',
]);

function remoteSupportsDRMType(caps, kind) {
  if (!caps || !caps.license || !Array.isArray(caps.license_drm_types)) return false;
  const k = String(kind || '').trim().toLowerCase();
  const want = k === 'playready' || k === 'pr' ? 'pr' : k === 'widevine' || k === 'wv' ? 'wv' : '';
  if (!want) return false;
  return caps.license_drm_types.some((t) => {
    const v = String(t || '').trim().toLowerCase();
    return v === want || (want === 'pr' && v === 'com.microsoft.playready') || (want === 'wv' && v === 'com.widevine.alpha');
  });
}

function remoteHasLicense(caps) {
  return remoteSupportsDRMType(caps, 'widevine') || remoteSupportsDRMType(caps, 'playready');
}

export function localAccountMissing(st) {
  const token = localTokenState(st);
  return token.known && !token.present;
}

/** Active, ready remote decryption backend capabilities, or null when unavailable/legacy. */
export function remoteCapabilities(st) {
  if (st?.wrapper?.error?.status > 0) return null;
  const remote = st && st.wrapper && st.wrapper.data && st.wrapper.data.remote;
  if (!remote || !remote.active || !remote.ready || !remote.capabilities) return null;
  return remote.capabilities;
}

/** True when DRM license acquisition is supported for a specific credential kind ('playready' | 'widevine'). */
export function supportsDRMKind(st, kind) {
  if (!localAccountMissing(st)) return true;
  const caps = remoteCapabilities(st);
  return Boolean(caps && caps.web_playback && remoteSupportsDRMType(caps, kind));
}

/** True when AAC Classic is supported by a usable local account or active remote backend. */
export function supportsClassic(st) {
  if (!localAccountMissing(st)) return true;
  const caps = remoteCapabilities(st);
  return Boolean(caps && caps.classic);
}

/** True when music-video download/playback settings are supported locally or remotely. */
export function supportsMusicVideo(st) {
  if (!localAccountMissing(st)) return true;
  const caps = remoteCapabilities(st);
  return Boolean(caps && (caps.classic || (caps.web_playback && (caps.mv_fairplay_key || remoteHasLicense(caps)))));
}

/** True when PlayReady/Widevine DRM credential pool verification & license exchange are supported. */
export function supportsDRMPool(st) {
  if (!localAccountMissing(st)) return true;
  const caps = remoteCapabilities(st);
  return Boolean(caps && caps.web_playback && remoteHasLicense(caps));
}

/** Whether remote lossless ALAC repair is active in a nested RuntimeConfig or flat map. */
export function alacRepairRemoteActive(cfg) {
  if (!cfg || typeof cfg !== 'object') return false;
  if (cfg.download && typeof cfg.download === 'object') {
    const dl = cfg.download;
    return Boolean(dl.check_integrity && dl.alac_repair_remote_enabled && String(dl.alac_repair_remote_url || '').trim());
  }
  return Boolean(
    cfg['download.check_integrity'] &&
      cfg['download.alac_repair_remote_enabled'] &&
      String(cfg['download.alac_repair_remote_url'] || '').trim(),
  );
}

/** Whether the field of `key` takes no input under the values `valueOf` gives (the draft over the base). */
export const fieldDisabled = (key, valueOf, opts = {}) => {
  const noLocal = Boolean(opts && opts.noLocalAccount);
  const mvUnsupported = opts && Object.hasOwn(opts, 'mvSupported') ? !opts.mvSupported : noLocal;
  return (
    (noLocal && LOCAL_ACCOUNT_ONLY_KEYS.has(key)) ||
    (mvUnsupported && MUSIC_VIDEO_KEYS.has(key)) ||
    (Object.hasOwn(REQUIRES, key) && !REQUIRES[key](valueOf))
  );
};
export const sectionFields = (id) => FIELDS.filter((f) => f.section === id);

/** Matches `v` against a field's options, applying `field.normalize` when present. */
export function matchOption(field, v) {
  if (!field || !Array.isArray(field.options)) return null;
  const direct = field.options.find((o) => o.value === v);
  if (direct) return direct;
  if (typeof field.normalize === 'function' && typeof v === 'string' && v !== '') {
    const norm = field.normalize(v);
    if (norm) return field.options.find((o) => o.value === norm) || null;
  }
  return null;
}

/** A value as the page words it: On/Off, an option's label, a list of labels, a number with its unit. */
export function valueLabel(field, v) {
  const label = (x) => (matchOption(field, x) || { label: String(x) }).label;
  switch (field.type) {
    case 'switch':
      return v ? 'On' : 'Off';
    case 'select':
      return label(v);
    case 'list':
    case 'set':
      if (field.inverted) return v?.length ? 'All except ' + v.map(label).join(', ') : 'All';
      return Array.isArray(v) && v.length ? v.map(label).join(', ') : 'None';
    case 'number':
      return field.unit ? `${v} ${field.unit}` : String(v);
    default:
      return v === '' ? 'Empty' : String(v);
  }
}
