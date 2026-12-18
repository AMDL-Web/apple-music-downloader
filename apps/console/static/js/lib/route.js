// Pure hash routing and filter mapping. Routes are #/ (also #/overview),
// #/overview/:id, #/queue (Activity; also #/activity), #/queue/:id (a job),
// #/queue/albums/:id and #/queue/playlists/:id (a record), #/library (the
// Apple Music library), #/logs, #/new, #/new/:id and #/settings; filters
// live in the hash query so a filtered view is a shareable link.

export const PAGES = ['overview', 'queue', 'library', 'logs', 'new', 'settings'];

const PAGE_PATHS = { overview: '', queue: 'queue', library: 'library', logs: 'logs', new: 'new', settings: 'settings' };
// #/overview is an alias of #/: a natural guess at the address. buildHash
// writes #/, or #/overview/:id with a job. #/showcase is the address of a
// page the Overview replaced; its links, drawer included, land there.
const PATH_PAGES = { ...Object.fromEntries(Object.entries(PAGE_PATHS).map(([k, v]) => [v, k])), overview: 'overview', showcase: 'overview', activity: 'queue' };
const RECORD_KINDS = ['albums', 'playlists', 'music-videos'];
// Addresses of pages merged into another: the route reports `replace`, and
// the router rewrites the address in place, so Back does not return to it.
const PAGE_ALIASES = { system: 'settings' };

/** Pages whose route may carry a job id that opens the job drawer. */
const DRAWER_PAGES = new Set(['overview', 'queue', 'new']);

/** decodeURIComponent, or null for a malformed escape such as "%E0%A4%A". */
function decodeSegment(s) {
  try {
    return decodeURIComponent(s);
  } catch {
    return null;
  }
}

/**
 * Parses location.hash into {page, jobId, params}, plus `record` and `replace:
 * true` for an alias address. `record` ({kind: 'albums'|'playlists', id})
 * opens a record's drawer over Activity. The Library's record addresses of
 * before (#/library/albums/:id, #/library?tab=albums|playlists) are aliases
 * of Activity's. Unknown paths, and an id with a malformed percent escape,
 * give page "notfound".
 */
export function parseHash(hash) {
  let h = typeof hash === 'string' ? hash : '';
  if (h.startsWith('#')) h = h.slice(1);
  const qi = h.indexOf('?');
  const path = qi >= 0 ? h.slice(0, qi) : h;
  const query = qi >= 0 ? h.slice(qi + 1) : '';
  const params = {};
  for (const [k, v] of new URLSearchParams(query)) params[k] = v;
  const parts = path.split('/').filter(Boolean);
  if (parts.length === 1 && PAGE_ALIASES[parts[0]]) return { page: PAGE_ALIASES[parts[0]], jobId: null, params: {}, replace: true };
  const page = PATH_PAGES[parts[0] || ''];
  if (!page) return { page: 'notfound', jobId: null, params };
  if (page === 'library' && parts.length === 1 && OLD_LIBRARY_TABS.includes(params.tab)) return { page: 'queue', jobId: null, params: oldLibraryParams(params), replace: true };
  if (parts.length === 1 || parts.length === 0) return { page, jobId: null, params };
  if (parts.length === 2 && DRAWER_PAGES.has(page)) {
    const jobId = decodeSegment(parts[1]);
    if (jobId !== null) return { page, jobId, params };
  }
  if (parts.length === 3 && (page === 'queue' || page === 'library') && RECORD_KINDS.includes(parts[1])) {
    const id = decodeSegment(parts[2]);
    if (id && (page === 'queue' || parts[1] === 'music-videos')) {
      if (page === 'library') params.kind = 'music-videos';
      return { page, jobId: null, record: { kind: parts[1], id }, params };
    }
    if (id) return { page: 'queue', jobId: null, record: { kind: parts[1], id }, params: {}, replace: true };
  }
  return { page: 'notfound', jobId: null, params };
}

/** The hash of a record's drawer over Activity; kind is album(s), playlist(s) or music-video(s). */
export function recordHash(kind, id, params = {}) {
  const k =
    kind === 'playlist' || kind === 'playlists'
      ? 'playlists'
      : kind === 'music-video' || kind === 'music-videos'
        ? 'music-videos'
        : 'albums';
  return buildHash('queue', params).replace(/^#\/queue/, `#/queue/${k}/${encodeURIComponent(id)}`);
}

// The Library's record tabs of before, and the Activity filters their state and flag filters became.
const OLD_LIBRARY_TABS = ['albums', 'playlists'];
const FAILED_FLAGS = ['failed', 'given_up', 'missing'];

/** Activity's params for an address of the Library's record tabs of before. */
function oldLibraryParams(params) {
  const tab = params.state === 'complete' ? 'done' : FAILED_FLAGS.includes(params.flag) ? 'failed' : '';
  return { tab, type: params.tab === 'playlists' ? 'playlist' : params.tab === 'albums' ? 'album' : '', q: typeof params.q === 'string' ? params.q : '' };
}

const LIBRARY_KINDS = ['albums', 'songs', 'playlists', 'artists', 'music-videos'];

/** Normalizes Library route params (Apple Music and downloaded videos). */
export function libraryFilters(params = {}) {
  const q = typeof params.q === 'string' ? params.q : '';
  const kind = LIBRARY_KINDS.includes(params.kind) ? params.kind : LIBRARY_KINDS[0];
  return { q, kind };
}

/** The Library hash for these filters (defaults left out). */
export function libraryHash(f = {}) {
  return buildHash('library', { q: f.q || '', kind: f.kind && f.kind !== LIBRARY_KINDS[0] ? f.kind : '' });
}

export const libraryVideoHash = (id, q) => `#/library/music-videos/${encodeURIComponent(id)}${q ? `?${new URLSearchParams({ q })}` : ''}`;

/** Builds a hash from a page, optional job id and params (empty values omitted). */
// The Queue's last tab, type and words, kept for the life of the browser
// tab, so a plain way back to it (the sidebar, the tab bar, `g q`, the
// palette) returns to them; a link that names its own filters still wins.
let queueKept = {};

/** Keeps the Queue's filters; `tab` is '' when the link named none. */
export function rememberQueue({ tab = '', type = '', q = '' } = {}) {
  queueKept = { tab, type, q };
}

/** The plain way to the Queue: its last filters. */
export function queueHash() {
  return buildHash('queue', queueKept);
}

export function buildHash(page, params = {}, jobId = null) {
  const withJob = Boolean(jobId) && DRAWER_PAGES.has(page);
  // The Overview's path is empty; with a job it needs its name back.
  let path = `#/${withJob && page === 'overview' ? 'overview' : (PAGE_PATHS[page] ?? '')}`;
  if (withJob) path += `/${encodeURIComponent(jobId)}`;
  const qs = new URLSearchParams();
  for (const [k, v] of Object.entries(params)) {
    if (v === undefined || v === null || v === '' || v === false) continue;
    qs.set(k, String(v));
  }
  const q = qs.toString();
  return q ? `${path}?${q}` : path;
}

/**
 * The console's position in the tab's history: every entry it shows is
 * stamped history.state = {amdlIdx: n}, counting up from the first.
 * Returns n, or null for an entry without a stamp (one a link or a
 * location.hash assignment just pushed).
 */
export function historyIndex(state) {
  return state && Number.isInteger(state.amdlIdx) ? state.amdlIdx : null;
}

/**
 * Undoing a hash change the leave guard refused, without adding an entry:
 * {undo, redo}, history.go() deltas. A pushed entry (no stamp) is undone
 * by going back one and redone by pushing the hash again (redo null); a
 * Back or Forward to the entry stamped `state` is undone by going the
 * other way and redone by going there again. `shownIdx` is the stamp of
 * the entry shown before the change. {undo: 0} means it cannot be undone
 * through the history.
 */
export function refusedMove(shownIdx, state) {
  const idx = historyIndex(state);
  if (idx === null) return { undo: -1, redo: null };
  return { undo: shownIdx - idx, redo: idx - shownIdx };
}

/** The Queue's tabs in the order drawn; the first, All, is the default. */
export const QUEUE_TABS = ['all', 'active', 'done', 'failed'];

// Tabs of before: Completed is Done, Cancelled lives on All.
const OLD_TABS = { completed: 'done', cancelled: 'all' };

/** Normalizes queue route params: tab, type (album, playlist, music-video, station) and q. */
export function queueFilters(params = {}) {
  const asked = OLD_TABS[params.tab] || params.tab;
  const tab = QUEUE_TABS.includes(asked) ? asked : QUEUE_TABS[0];
  const type = ['album', 'playlist', 'music-video', 'station'].includes(params.type) ? params.type : '';
  const q = typeof params.q === 'string' ? params.q : '';
  return { tab, type, q };
}

/**
 * The links #/new?url= carries: one or more, separated by whitespace or
 * newlines (URL-encoded in the hash). Not validated here; lib/links.js
 * parses them.
 */
export function newDownloadUrls(params = {}) {
  return typeof params.url === 'string' ? params.url.split(/\s+/).filter(Boolean) : [];
}

/** The #/new hash pre-filled with these links, newline-separated; none gives #/new. */
export function newDownloadHash(urls = []) {
  return buildHash('new', { url: urls.join('\n') });
}

/** The #/new hash that searches the catalog for `term` (the text box takes it unless it holds links). */
export function newSearchHash(term = '') {
  return buildHash('new', { q: term });
}

/**
 * The section #/settings?section= names, or '' (the page's first section).
 * Section names are lowercase words joined by underscores; the settings page
 * owns the list (lib/settings-sections.js SETTINGS_SECTIONS), which the command
 * palette also searches.
 */
export function settingsSection(params = {}) {
  const s = params.section;
  return typeof s === 'string' && /^[a-z][a-z0-9_]*$/.test(s) ? s : '';
}

/**
 * The field #/settings?field= names (a config key such as download.max_attempts,
 * which the page focuses once its section is open), or ''.
 */
export function settingsField(params = {}) {
  const f = params.field;
  return typeof f === 'string' && /^[a-z][a-z0-9_.]*$/.test(f) ? f : '';
}

/**
 * The migration tool #/settings?section=migrations&tool= names, or ''.
 */
export function settingsTool(params = {}) {
  const t = params.tool;
  return typeof t === 'string' && /^[a-z0-9-]+$/.test(t) ? t : '';
}

/** The #/settings hash for a section ('' for the page itself), optionally naming a field or extra params. */
export function settingsHash(section = '', field = '', extra = {}) {
  return buildHash('settings', { section, field, ...extra });
}

export const LOG_LEVELS = ['debug', 'info', 'warn', 'error'];
// Every component tag the backend logs with; TestLogComponentsMatchBackend (in
// tools/repocheck) keeps this list equal to the tags in the Go code.
export const LOG_COMPONENTS = ['api', 'accounts', 'jobs', 'media', 'catalog', 'hooks', 'librarysync', 'applelibrary', 'usertoken', 'upgrade', 'http', 'ampapi', 'main'];

/** Normalizes log route params. `level` is a comma list of exact levels. */
export function logFilters(params = {}) {
  const levels = (params.level || 'info,warn,error')
    .split(',')
    .map((l) => l.trim())
    .filter((l) => LOG_LEVELS.includes(l));
  return {
    levels: levels.length ? LOG_LEVELS.filter((l) => levels.includes(l)) : ['info', 'warn', 'error'],
    component: typeof params.component === 'string' ? params.component : '',
    job_id: typeof params.job_id === 'string' ? params.job_id : '',
    request_id: typeof params.request_id === 'string' ? params.request_id : '',
    q: typeof params.q === 'string' ? params.q : '',
  };
}

/** Route params for log filters (the inverse of logFilters). */
export function logParams(filters) {
  const level = filters.levels.join(',');
  return {
    level: level === 'info,warn,error' ? '' : level,
    component: filters.component,
    job_id: filters.job_id,
    request_id: filters.request_id,
    q: filters.q,
  };
}

/** GET /api/v1/logs and /logs/stream query for log filters. */
export function logQuery(filters, extra = {}) {
  const query = { level: filters.levels.join(',') };
  if (filters.component) query.component = filters.component;
  if (filters.job_id) query.job_id = filters.job_id;
  if (filters.request_id) query.request_id = filters.request_id;
  if (filters.q) query.q = filters.q;
  return { ...query, ...extra };
}

/** Encodes a query object as a URL query string (no leading "?"). */
export function encodeQuery(query = {}) {
  const qs = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) {
    if (v === undefined || v === null || v === '') continue;
    qs.set(k, String(v));
  }
  return qs.toString();
}
