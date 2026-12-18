// Path templates (download.*_path_format): the variables
// configs/config.example.yaml documents, for the Settings page's Variables
// popover, its unknown-variable warning and the example path under each
// template. The example follows internal/media/paths.go (formatPattern,
// templateValue, safeName, outputPath) and internal/media/library.go
// (libraryTrackPath) rule for rule. Pure.

/** The template variables config.example.yaml documents, with what each holds. */
export const TEMPLATE_VARIABLES = [
  ['SongName', 'Track title'],
  ['SongNumber', 'Number in the album (library), keeps counting across discs; position in the playlist or station'],
  ['TrackNumber', 'Apple’s track number, restarting at 1 on every disc'],
  ['TrackCount', 'Tracks on the track’s own disc'],
  ['DiscNumber', 'Disc number'],
  ['DiscCount', 'Number of discs'],
  ['SongId', 'Apple song id'],
  ['ArtistName', 'Track artist; library folders use AlbumArtist'],
  ['UrlArtistName', 'Same as ArtistName'],
  ['ArtistId', 'Apple artist id'],
  ['AlbumName', 'Album title'],
  ['AlbumId', 'Apple album id'],
  ['AlbumArtist', 'Album artist'],
  ['PrimaryAlbumArtist', 'Primary album artist (first credited artist; falls back to AlbumArtist)'],
  ['ReleaseDate', 'Release date (e.g. :YYYY.MM.DD or :YYMMDD)'],
  ['ReleaseYear', 'Release year'],
  ['UPC', 'Album UPC'],
  ['Copyright', 'Copyright line'],
  ['RecordLabel', 'Record label'],
  ['PlaylistName', 'Playlist title'],
  ['PlaylistId', 'Apple playlist id'],
  ['StationName', 'Station title'],
  ['StationId', 'Apple station id'],
  ['Quality', 'Quality label of the chosen codec'],
  ['Codec', 'Chosen codec'],
  ['Tag', 'Always empty; accepted so older templates still parse'],
];

/**
 * Variables that take :02d zero padding, e.g. {TrackNumber:02d}. The
 * backend reads only the exact suffix ":02d".
 */
export const PADDED_VARIABLES = ['SongNumber', 'DiscNumber', 'DiscCount', 'TrackNumber', 'TrackCount'];

const KNOWN_VARS = new Set(TEMPLATE_VARIABLES.map(([v]) => v));

const MAX_DATE_LAYOUT_BYTES = 32;
const ISO_DATE_RE = /^(\d{4})(?:-(\d{2})(?:-(\d{2}))?)?(?:$|T)/;
const isDateLayoutSep = (ch) => ch === '-' || ch === '.' || ch === '_' || ch === ' ';

/**
 * Parses a {ReleaseDate:<layout>} format spec, mirroring
 * internal/config/date_layout.go (ParseReleaseDateLayout).
 */
export function parseReleaseDateLayout(layout) {
  if (!layout || layout.length > MAX_DATE_LAYOUT_BYTES) return null;
  const parts = [];
  let seenYear = false;
  let seenMonth = false;
  let seenDay = false;
  let i = 0;
  while (i < layout.length) {
    let sep = '';
    if (parts.length > 0) {
      const start = i;
      while (i < layout.length && isDateLayoutSep(layout[i])) i += 1;
      sep = layout.slice(start, i);
      if (i >= layout.length) return null;
    }
    let tok = '';
    if (layout.startsWith('YYYY', i)) {
      if (seenYear) return null;
      seenYear = true;
      tok = 'YYYY';
    } else if (layout.startsWith('YY', i)) {
      if (seenYear) return null;
      seenYear = true;
      tok = 'YY';
    } else if (layout.startsWith('MM', i)) {
      if (seenMonth) return null;
      seenMonth = true;
      tok = 'MM';
    } else if (layout.startsWith('DD', i)) {
      if (seenDay) return null;
      seenDay = true;
      tok = 'DD';
    } else {
      return null;
    }
    i += tok.length;
    parts.push({ sep, tok });
  }
  return parts.length > 0 ? parts : null;
}

/**
 * Formats an ISO-8601 release date using layout, mirroring
 * internal/config/date_layout.go (FormatReleaseDate). Returns null when
 * layout is invalid.
 */
export function formatReleaseDate(raw, layout) {
  const parts = parseReleaseDateLayout(layout);
  if (!parts) return null;
  const m = ISO_DATE_RE.exec(String(raw || '').trim());
  if (!m) return '';
  const [, year, month = '', day = ''] = m;
  let out = '';
  for (const { sep, tok } of parts) {
    let val = '';
    if (tok === 'YYYY') val = year;
    else if (tok === 'YY') val = year.length >= 2 ? year.slice(-2) : '';
    else if (tok === 'MM') val = month;
    else if (tok === 'DD') val = day;
    if (!val) continue;
    if (out) out += sep;
    out += val;
  }
  return out;
}

/**
 * Format specs in a path template that the backend's validatePathFormat
 * rejects on save (mirrors internal/config/validate.go formatSpecPattern):
 * invalid {ReleaseDate:<layout>} layouts and non-:02d specs on any other
 * variable, including nested-brace forms like {ReleaseDate:{ReleaseDate:YYYY}}.
 * Order of appearance, unique.
 */
export function templateInvalidSpecs(template) {
  const out = [];
  for (const m of String(template || '').matchAll(/\{([A-Za-z]+):([^}]*)\}/g)) {
    const [, name, spec] = m;
    const valid = name === 'ReleaseDate' ? Boolean(parseReleaseDateLayout(spec)) : spec === '02d';
    if (!valid && !out.includes(m[0])) out.push(m[0]);
  }
  return out;
}

/**
 * Variables in a path template the backend does not know (they stay in the
 * path literally), and format specs that do not apply to their variable.
 * Order of appearance, unique.
 */
export function templateUnknownVars(template) {
  const out = [];
  for (const m of String(template || '').matchAll(/\{([^{}]*)\}/g)) {
    const colon = m[1].indexOf(':');
    const name = colon === -1 ? m[1] : m[1].slice(0, colon);
    const spec = colon === -1 ? undefined : m[1].slice(colon + 1);
    let bad = !KNOWN_VARS.has(name);
    if (!bad && spec !== undefined) {
      if (name === 'ReleaseDate') {
        bad = !parseReleaseDateLayout(spec);
      } else {
        bad = !PADDED_VARIABLES.includes(name) || spec !== '02d';
      }
    }
    if (bad && !out.includes(m[0])) out.push(m[0]);
  }
  for (const bad of templateInvalidSpecs(template)) {
    if (!out.includes(bad)) out.push(bad);
  }
  return out;
}

/** Which template a path_format key is: library, playlist or station. */
export const templateKind = (key) => (/download\.([a-z_]+)_path_format/.exec(key) || [])[1] || 'library';

// One sample track for the example under each template: track 1 of Blonde
// (ids and UPC are placeholders).
// Playlist and station names exist only for those downloads, as on the server.
const SAMPLE = {
  SongName: 'Nikes',
  SongId: '1000000001',
  ArtistName: 'Frank Ocean',
  UrlArtistName: 'Frank Ocean',
  ArtistId: '1000000002',
  AlbumName: 'Blonde',
  AlbumId: '1146195596',
  AlbumArtist: 'Frank Ocean',
  PrimaryAlbumArtist: 'Frank Ocean',
  ReleaseDate: '2016-08-20',
  ReleaseYear: '2016',
  UPC: '0000000000000',
  Copyright: '℗ 2016 Boys Don’t Cry',
  RecordLabel: 'Boys Don’t Cry',
  DiscNumber: '1',
  DiscCount: '1',
  TrackNumber: '1',
  TrackCount: '17',
  Quality: '16-bit/44 kHz',
  Codec: 'ALAC',
  Tag: '',
};
const COLLECTIONS = {
  playlist: { PlaylistName: 'Summer Mix', PlaylistId: 'pl.u-sample' },
  station: { StationName: 'Frank Ocean Radio', StationId: 'ra.sample' },
};

// safeName: reserved characters become "_", dots and white space go from both
// ends, and an empty name is "_".
const safeName = (v) => v.replace(/[/\\<>:"|?*]/g, '_').replace(/^[.\s]+|[.\s]+$/gu, '') || '_';

/**
 * The relative path a template gives the sample track (".m4a" added), for
 * the line under the template field: "library/Frank Ocean/Blonde/01.
 * Nikes.m4a". Unknown variables stay as written, as on the server.
 */
export function templateExample(template, kind = 'library', losslessFormat = 'alac') {
  const isVideo = kind === 'music_video';
  const isFLAC = !isVideo && losslessFormat === 'flac';
  const ext = isVideo ? '.m4v' : (isFLAC ? '.flac' : '.m4a');
  const codec = isVideo ? 'H264' : (isFLAC ? 'FLAC' : 'ALAC');
  const values = {
    ...SAMPLE,
    Codec: codec,
    ...(isVideo ? { Quality: '1080p' } : {}),
    SongNumber: '1',
    PlaylistName: '',
    PlaylistId: '',
    StationName: '',
    StationId: '',
    ...(COLLECTIONS[kind] || {}),
  };
  const segments = String(template || '').split('/');
  return segments
    .map((segment, i) => {
      const formatted = segment.replace(/\{([A-Za-z]+)(:([^}]*))?\}/g, (whole, name, hasSpec, spec) => {
        if (!Object.hasOwn(values, name)) return whole;
        const v = values[name];
        if (!hasSpec) return v;
        if (name === 'ReleaseDate') {
          const d = formatReleaseDate(v, spec);
          return d === null ? whole : d;
        }
        if (spec === '02d') {
          return String(Number.parseInt(v, 10) || 0).padStart(2, '0');
        }
        return whole;
      });
      return safeName(formatted) + (i === segments.length - 1 ? ext : '');
    })
    .join('/');
}
