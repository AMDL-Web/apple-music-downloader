// Thin client for the public /api/v1 contract (internal/api/openapi.yaml).
// Paths are written out in full so the Go contract guard in console_test.go
// can check each one against the spec. They resolve against the console's
// own location, so the app also works behind a path prefix.

import { encodeQuery } from './lib/route.js';

/** An error response: HTTP status (0 for a network failure) plus the 2.0 error envelope. */
export class ApiError extends Error {
  constructor(status, code, message, details, body) {
    super(message);
    this.name = 'ApiError';
    this.status = status;
    this.code = code;
    this.details = details;
    this.body = body;
  }
}

const REQUEST_TIMEOUT_MS = 15000;
// A login or 2FA round-trip may wait for Apple authentication and two-step
// verification; keep in sync with client.LoginWait, which console_test.go
// checks. A quality probe reads one master playlist per track and has no
// server-side deadline. Both outlast the default bound.
const LOGIN_TIMEOUT_MS = 600000;
const QUALITY_TIMEOUT_MS = 180000;
// The server bounds a lookup at 15 s and a search at 10 s and answers 504;
// wait a little longer.
const LOOKUP_TIMEOUT_MS = 20000;
// Synchronous hook test/replay can run up to the backend's 120 s webhook timeout;
// keep in sync with client.HookActionWait (135 s), which console_test.go checks.
const HOOK_TEST_TIMEOUT_MS = 135000;

/** Resolves an "/api/..." path against the server root above /console/. */
const networkErrorListeners = new Set();

/** Registers a callback invoked when any non-aborted API request fails at the transport layer (status 0). */
export function onNetworkError(fn) {
  networkErrorListeners.add(fn);
  return () => networkErrorListeners.delete(fn);
}

export function resolveUrl(path, query, base = globalThis.document ? globalThis.document.baseURI : 'http://localhost/console/') {
  const root = new URL('../', base);
  const url = new URL(path.replace(/^\//, ''), root);
  const qs = encodeQuery(query);
  if (qs) url.search = qs;
  return url.toString();
}

/** Turns a non-2xx body into an ApiError, reading {error: {code, message, details}}. */
export function toApiError(status, body, fallback) {
  const err = body && body.error;
  if (err && typeof err === 'object') {
    return new ApiError(status, err.code || '', err.message || fallback, err.details, body);
  }
  if (typeof err === 'string') return new ApiError(status, '', err, undefined, body);
  return new ApiError(status, '', fallback, undefined, body);
}

/**
 * One bounded API call. `opts.body` is sent as JSON; `opts.timeoutMs`
 * replaces the default bound for calls the server may hold longer;
 * `opts.signal` cancels the call, which then rejects with code "aborted".
 */
async function request(method, path, query, opts = {}) {
  const { body: payload, rawBody, timeoutMs = REQUEST_TIMEOUT_MS, signal } = opts;
  const controller = new AbortController();
  const timer = setTimeout(() => controller.abort(), timeoutMs);
  const cancel = () => controller.abort();
  if (signal) {
    if (signal.aborted) cancel();
    else signal.addEventListener('abort', cancel, { once: true });
  }
  const headers = { Accept: 'application/json' };
  const init = { method, headers, cache: 'no-store', signal: controller.signal };
  if (payload instanceof FormData) {
    // The browser supplies the multipart boundary.
    init.body = payload;
  } else if (rawBody !== undefined) {
    headers['Content-Type'] = 'application/json';
    init.body = rawBody;
  } else if (payload !== undefined) {
    headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(payload);
  }
  let res;
  try {
    res = await fetch(resolveUrl(path, query), init);
  } catch (e) {
    clearTimeout(timer);
    if (signal) signal.removeEventListener('abort', cancel);
    if (signal && signal.aborted) throw new ApiError(0, 'aborted', 'The request was cancelled.');
    const timedOut = e && e.name === 'AbortError';
    const err = new ApiError(0, timedOut ? 'timeout' : 'network_error', timedOut ? 'The server did not answer in time.' : 'Cannot reach the server.');
    if (!opts.skipNetworkNotify) {
      for (const fn of networkErrorListeners) fn(err);
    }
    throw err;
  }
  let text = '';
  try {
    text = await res.text();
  } catch (e) {
    clearTimeout(timer);
    if (signal) signal.removeEventListener('abort', cancel);
    if (!res.ok) throw toApiError(res.status, null, `${method} ${path} failed with HTTP ${res.status}.`);
    if (signal && signal.aborted) throw new ApiError(0, 'aborted', 'The request was cancelled.');
    const timedOut = e && e.name === 'AbortError';
    const err = new ApiError(0, timedOut ? 'timeout' : 'network_error', timedOut ? 'The server did not answer in time.' : 'Cannot reach the server.');
    if (!opts.skipNetworkNotify) {
      for (const fn of networkErrorListeners) fn(err);
    }
    throw err;
  } finally {
    clearTimeout(timer);
    if (signal) signal.removeEventListener('abort', cancel);
  }
  let body = null;
  if (text) {
    try {
      body = JSON.parse(text);
    } catch {
      if (res.ok) {
        throw new ApiError(res.status, 'invalid_response', `${method} ${path} returned an invalid JSON response.`);
      }
      body = null;
    }
  }
  if (!res.ok) throw toApiError(res.status, body, `${method} ${path} failed with HTTP ${res.status}.`);
  return body;
}

/** Runs a request and returns {data} or {error}, for widgets that render either. */
export async function settle(promise) {
  try {
    return { data: await promise };
  } catch (error) {
    return { error };
  }
}

export const getHealth = () => request('GET', '/api/v1/health');
/** Fast bounded connectivity probe that does not re-trigger network-error listeners. */
export const probeHealth = (timeoutMs = 4000) =>
  request('GET', '/api/v1/health', undefined, { timeoutMs, skipNetworkNotify: true });
export const getSystem = () => request('GET', '/api/v1/system');
export const getStats = (days = 14) => request('GET', '/api/v1/stats', { days });
export const getConfig = () => request('GET', '/api/v1/config');
export const exportConfig = () => request('GET', '/api/v1/config/export');
export const importConfig = (raw) => request('POST', '/api/v1/config/import', undefined, { rawBody: raw });
export const reloadConfig = () => request('POST', '/api/v1/config/reload');
/** Probes connectivity for a candidate catalog_proxy, media_cdn_ip, remote_wrapper, or alac_repair_remote; resolves to {succeeded, latency_ms, detail?, error?}. */
export const testNetworkConfig = (target, value, token) => {
  const body = { target, value };
  if (token) body.token = token;
  return request('POST', '/api/v1/config/test-network', undefined, { body, timeoutMs: LOOKUP_TIMEOUT_MS });
};
/** Reads the current or latest Apple media CDN edge optimization snapshot. */
export const getMediaCDNOptimize = () => request('GET', '/api/v1/config/media-cdn/optimize');
/** Starts live Apple media CDN edge discovery and throughput benchmarking (202). */
export const startMediaCDNOptimize = (currentValue = '') =>
  request('POST', '/api/v1/config/media-cdn/optimize', undefined, {
    body: { current_value: currentValue },
  });
/** Cancels an active Apple media CDN edge optimization run. */
export const cancelMediaCDNOptimize = () => request('POST', '/api/v1/config/media-cdn/optimize/cancel');
/** Stops the server and starts it again in place (202); it does not answer until it is back up. */
export const restartSystem = () => request('POST', '/api/v1/system/restart');
/** WebAssembly console availability and install progress (WASMConsoleStatus). */
export const getWasmConsoleStatus = () => request('GET', '/api/v1/system/wasm');
/** Starts on-demand download of the matching release WebAssembly console bundle. */
export const installWasmConsole = () => request('POST', '/api/v1/system/wasm/install');
/** Runs or returns a cached bounded R/W throughput probe for downloads_dir and temp_dir. */
export const probeStorage = (refresh = false) =>
  request('POST', '/api/v1/system/storage-probe', undefined, { body: refresh ? { refresh: true } : {}, timeoutMs: 20000 });
/** Registered major-upgrade migration tools and their scan/run state. */
export const listUpgrades = () => request('GET', '/api/v1/system/upgrades');
/** Starts a read-only header scan for an upgrade migration tool (202). */
export const scanUpgrade = (toolId, body = {}) =>
  request('POST', `/api/v1/system/upgrades/${encodeURIComponent(toolId)}/scan`, undefined, { body });
/** Starts an upgrade migration tool (202). */
export const runUpgrade = (toolId, body = {}) =>
  request('POST', `/api/v1/system/upgrades/${encodeURIComponent(toolId)}/run`, undefined, { body });
/** Cancels an active scan or migration run cleanly. */
export const cancelUpgrade = (toolId) =>
  request('POST', `/api/v1/system/upgrades/${encodeURIComponent(toolId)}/cancel`);
/** Marks an upgrade migration guide dismissed (or un-dismissed). */
export const dismissUpgrade = (toolId, dismissed = true) =>
  request('POST', `/api/v1/system/upgrades/${encodeURIComponent(toolId)}/dismiss`, undefined, { body: { dismissed } });
export const getHooks = () => request('GET', '/api/v1/hooks');
/** The services a webhook can be made from: {presets: [{id, name, kind, events, fields}]}; the backend builds each one's request. */
export const getHookPresets = () => request('GET', '/api/v1/hooks/presets');
/** Sets hooks.yaml's master switch; resolves to the HooksResponse after it. */
export const setHooksEnabled = (enabled) => request('PUT', '/api/v1/hooks', undefined, { body: { enabled } });
/**
 * Writes the webhook entry `name` (WebhookWrite: an omitted field keeps its
 * value; {preset, values} in place of the request makes the backend build
 * it) and resolves to the HookEntry as written; 409 hook_read_only for a
 * command entry, 422 invalid_hook or invalid_hooks_file, 503 when the server
 * has no hooks.yaml path.
 */
export const putHook = (name, body) => request('PUT', `/api/v1/hooks/${encodeURIComponent(name)}`, undefined, { body });
/** Sends the webhook `name` once with a sample payload; resolves to {succeeded, error?}. */
export const testHook = (name) => request('POST', `/api/v1/hooks/${encodeURIComponent(name)}/test`, undefined, { timeoutMs: HOOK_TEST_TIMEOUT_MS });
/** Removes the webhook entry `name` from hooks.yaml. */
export const deleteHook = (name) => request('DELETE', `/api/v1/hooks/${encodeURIComponent(name)}`);
/** Ordered processing rules, including conditions and follow-up actions. */
export const getRules = () => request('GET', '/api/v1/rules');
/** Built-in processing rule processors and their parameter descriptors: {processors: [...]}. */
export const getRuleCatalog = () => request('GET', '/api/v1/rules/catalog');
/** Read-only validation and isolated tests, including fenced JSON from an AI. */
export const checkRule = (document, { signal } = {}) => request('POST', '/api/v1/rules/check', undefined, { body: { document }, signal });
/** Creates or updates processing rule `id`; resolves to the normalized Rule as persisted. */
export const putRule = (id, body) => request('PUT', `/api/v1/rules/${encodeURIComponent(id)}`, undefined, { body });
/** Removes processing rule `id` from amdl.db. */
export const deleteRule = (id) => request('DELETE', `/api/v1/rules/${encodeURIComponent(id)}`);
/** Sets execution order for all configured processing rules; resolves to the ordered RulesResponse. */
export const reorderRules = (ids) => request('PUT', '/api/v1/rules/order', undefined, { body: { ids } });
/** Previews configured rules (plus an optional draft_rule) against sample metadata without persisting. */
export const previewRules = (body, { signal } = {}) => request('POST', '/api/v1/rules/preview', undefined, { body, signal });
/** Imports a single rule or multi-rule bundle document; resolves to {rules: [...]}. */
export const importRules = (document, opts = {}) =>
  request('POST', '/api/v1/rules/import', undefined, { ...opts, body: { document } });
/** Exports all configured processing rules as a portable rule bundle. */
export const exportRules = (opts = {}) => request('GET', '/api/v1/rules/export', undefined, opts);
/** Lists real tracks from the local library as preview samples: {samples: [{label, album_id, song_id, sample}]}. */
export const getRuleSamples = (params, opts = {}) => request('GET', '/api/v1/rules/samples', params, opts);
/** {enabled, interval_minutes, accounts: [{account_id, name, region, enabled, anchor_size, last_poll_at, last_error, last_submitted, total_submitted}]}. */
export const getLibrarySync = () => request('GET', '/api/v1/library-sync');
/** {accounts: [{id, name, region, position, default, enabled, library_sync, apple_library, state, ...}]}, default first. */
export const getAccounts = () => request('GET', '/api/v1/accounts');
/** Updates an account's switches or position: PATCH /api/v1/accounts/{account_id}. */
export const updateAccount = (id, body) =>
  request('PATCH', `/api/v1/accounts/${encodeURIComponent(id)}`, undefined, { body });
/** Give an account's media-user-token; mode 'fallback' (used while the wrapper has none) or 'override'. */
export const setAccountToken = (id, token, mode) =>
  request('PUT', `/api/v1/accounts/${encodeURIComponent(id)}/media-user-token`, undefined, { body: { token, mode } });
/** Read just the selected account's source if its list entry omitted it. */
export const getAccountToken = (id, { signal } = {}) =>
  request('GET', `/api/v1/accounts/${encodeURIComponent(id)}/media-user-token`, undefined, { timeoutMs: LOOKUP_TIMEOUT_MS, signal });
export const clearAccountToken = (id) => request('DELETE', `/api/v1/accounts/${encodeURIComponent(id)}/media-user-token`);
/** Native Apple Music subscription probe for an account: {active, state, expires_at?, reason?, source?}. */
export const getAccountSubscription = (id) => request('GET', `/api/v1/accounts/${encodeURIComponent(id)}/subscription`);
/** Lists the account's Apple ID authorized device slots (10 max). */
export const listAccountDevices = (id, { signal } = {}) =>
  request('GET', `/api/v1/accounts/${encodeURIComponent(id)}/devices`, undefined, { signal });
/** Unbinds a removable authorized device slot by GUID. */
export const removeAccountDevice = (id, guid) =>
  request('DELETE', `/api/v1/accounts/${encodeURIComponent(id)}/devices/${encodeURIComponent(guid)}`);
export const getWrapperStatus = () => request('GET', '/api/v1/wrapper/status');
export const listDownloads = (query, opts) => request('GET', '/api/v1/downloads', query, opts);
export const getDownload = (id, opts) => request('GET', `/api/v1/downloads/${encodeURIComponent(id)}`, undefined, opts);
export const cancelDownload = (id) => request('POST', `/api/v1/downloads/${encodeURIComponent(id)}/cancel`);
export const retryDownload = (id) => request('POST', `/api/v1/downloads/${encodeURIComponent(id)}/retry`);
/** Moves a queued job in the run order: body {before} or {after} (a queued job's id) or {to: 'first'|'last'}. */
export const moveDownload = (id, body) => request('POST', `/api/v1/downloads/${encodeURIComponent(id)}/move`, undefined, { body });
export const listLogs = (query) => request('GET', '/api/v1/logs', query);

/**
 * Submits links: body {urls: string[], overrides?: DownloadOverrides}.
 * Resolves to the BatchSubmitResponse (202, at least one URL accepted).
 * When none was, it rejects with ApiError 422 no_urls_accepted (or 500
 * store_error) whose `details` is that BatchSubmitResponse.
 */
export const createDownload = (body) => request('POST', '/api/v1/downloads', undefined, { body });
/** Deletes a finished job; 409 job_active while it is queued or running. */
export const deleteDownload = (id) => request('DELETE', `/api/v1/downloads/${encodeURIComponent(id)}`);
/** Clears queued downloads (and running ones with include_running); files on disk stay. */
export const clearQueue = (body = {}) => request('POST', '/api/v1/downloads/clear-queue', undefined, { body });
/** Clears non-active download history for scope ('completed'|'failed'|'all'); files on disk stay. */
export const clearDownloads = (scope) => request('POST', '/api/v1/downloads/clear', undefined, { body: { scope } });
/** The qualities each track of a link offers (QualityResponse); 404 catalog_not_found or 502 upstream_error when the lookup fails. */
export const queryQuality = (url, signal) =>
  request('POST', '/api/v1/quality', undefined, { body: { url }, timeoutMs: QUALITY_TIMEOUT_MS, signal });
/**
 * Previews one link without creating a job (LookupResponse). Errors after the
 * link parsed carry it in details.link.
 */
export const lookupLink = (url, { signal } = {}) =>
  request('POST', '/api/v1/lookup', undefined, { body: { url }, timeoutMs: LOOKUP_TIMEOUT_MS, signal });
/**
 * Searches the catalog (SearchResponse): query {term, types?, offset?,
 * limit?}; the backend's default storefront unless query names one.
 */
export const searchCatalog = (query, { signal } = {}) => request('GET', '/api/v1/search', query, { timeoutMs: LOOKUP_TIMEOUT_MS, signal });
/** An artist and one page of its albums (ArtistAlbumsResponse): query {offset?, limit?}. */
export const getArtistAlbums = (id, query, { signal } = {}) =>
  request('GET', `/api/v1/artists/${encodeURIComponent(id)}/albums`, query, { timeoutMs: LOOKUP_TIMEOUT_MS, signal });
/**
 * Merges `partial` into the runtime config and answers the new ConfigResponse.
 * Send only the changed fields of a fresh GET; 422 config_key_not_mutable or
 * invalid_config name what was refused.
 */
export const putConfig = (partial) => request('PUT', '/api/v1/config', undefined, { body: partial });
/** Resolves to {status: 'logged_in'} or {status: 'needs_2fa', login_id}. */
export const loginWrapper = ({ username, password }) =>
  request('POST', '/api/v1/wrapper/login', undefined, { body: { username, password }, timeoutMs: LOGIN_TIMEOUT_MS });
/** Completes a needs_2fa login; resolves to {status: 'logged_in'}. */
export const submitWrapperTwoStep = (loginId, code) =>
  request('POST', `/api/v1/wrapper/login/${encodeURIComponent(loginId)}/2fa`, undefined, { body: { two_step_code: code }, timeoutMs: LOGIN_TIMEOUT_MS });
export const logoutWrapper = (username) => request('POST', '/api/v1/wrapper/logout', undefined, { body: { username } });
/** Clears the default account's library-sync anchor; the next poll re-anchors without submitting albums. */
export const resetLibrarySync = () => request('POST', '/api/v1/library-sync/reset');

// Records (/library): `kind` is album(s), playlist(s) or music-video(s).
const rec = (kind) =>
  kind === 'playlists' || kind === 'playlist'
    ? 'playlists'
    : kind === 'music-videos' || kind === 'music-video'
      ? 'music-videos'
      : 'albums';
/** Record counts per state and flag, pending adds and the last disk check (LibrarySummary). */
export const getLibrarySummary = () => request('GET', '/api/v1/library/summary');
/** One page of album records: query {state?, flag?, source?, q?, sort?, limit?, offset?}; {items, total}. */
export const listAlbumRecords = (query) => request('GET', '/api/v1/library/albums', query);
export const listPlaylistRecords = (query) => request('GET', '/api/v1/library/playlists', query);
export const listMusicVideoRecords = (query) => request('GET', '/api/v1/library/music-videos', query);
/** One record with its tracks and their slots (RecordDetail); 404 resource_not_found. */
export const getRecord = (kind, id, opts) => {
  const k = rec(kind);
  if (k === 'playlists') return request('GET', `/api/v1/library/playlists/${encodeURIComponent(id)}`, undefined, opts);
  if (k === 'music-videos') return request('GET', `/api/v1/library/music-videos/${encodeURIComponent(id)}`, undefined, opts);
  return request('GET', `/api/v1/library/albums/${encodeURIComponent(id)}`, undefined, opts);
};
/** Queues the record's run now; body {codec?, songs?, now?}: a codec adds that quality as another slot. */
export const downloadRecord = (kind, id, body = {}) => request('POST', `/api/v1/library/${rec(kind)}/${encodeURIComponent(id)}/download`, undefined, { body });
/** Downloads again: body {what: all|audio|lyrics|covers, slot?, songs?, codecs?, states?, replace_slots?}. A changed confirmation returns 409 overwrite_changed. */
export const resetRecord = (kind, id, body) => request('POST', `/api/v1/library/${rec(kind)}/${encodeURIComponent(id)}/reset`, undefined, { body });
/** Repairs damaged ALAC tracks in this record via the configured remote lossless v2 endpoint. */
export const repairRecordALAC = (kind, id, body = {}) =>
  request('POST', `/api/v1/library/${rec(kind)}/${encodeURIComponent(id)}/repair-alac`, undefined, { body, timeoutMs: QUALITY_TIMEOUT_MS });
export const pauseRecord = (kind, id) => request('POST', `/api/v1/library/${rec(kind)}/${encodeURIComponent(id)}/pause`);
export const resumeRecord = (kind, id) => request('POST', `/api/v1/library/${rec(kind)}/${encodeURIComponent(id)}/resume`);
/** Removes a record and its runs; its files stay. 409 run_active. */
export const deleteRecord = (kind, id) => request('DELETE', `/api/v1/library/${rec(kind)}/${encodeURIComponent(id)}`);
/** Resets every record a filter selects: body {what, filter, kind?, states?}; {reset, skipped_active}. */
export const resetRecords = (body) => request('POST', '/api/v1/library/reset', undefined, { body });
/** Running or most recent library disk check: {check}. */
export const getLibraryCheck = () => request('GET', '/api/v1/library/check');
/** Starts a background disk check of stored audio files: body {kind?, id?, force?}; {check}. */
export const startLibraryCheck = (body = {}) => request('POST', '/api/v1/library/check', undefined, { body });
/** Adds that wait for a catalog read: query {state?: pending|failed}; {items: PendingAdd[]}. */
export const listPendingAdds = (query, opts) => request('GET', '/api/v1/library/pending', query, opts);
/** Authoritative resolution status, resources, and resulting job_ids for one pending_id (PendingAddStatus). */
export const getPendingAdd = (id, opts) => request('GET', `/api/v1/library/pending/${encodeURIComponent(id)}`, undefined, opts);
export const retryPendingAdd = (id) => request('POST', `/api/v1/library/pending/${encodeURIComponent(id)}/retry`);
export const deletePendingAdd = (id) => request('DELETE', `/api/v1/library/pending/${encodeURIComponent(id)}`);

// The Apple Music account library cache.
/** {sync_interval_minutes, full_sync_hours, accounts: [{account_id, name, region, default, enabled, available, reason?, state, current?, last_sync?, counts, ...}]}. */
export const getAppleLibraryStatus = () => request('GET', '/api/v1/apple-library/status');
/** Starts a full sync of the selected (or default) account (answers its entry of the status); 409 apple_library_sync_running, 503 apple_library_unavailable. */
export const syncAppleLibrary = (account = '') =>
  request('POST', '/api/v1/apple-library/sync', undefined, { body: account ? { mode: 'full', account } : { mode: 'full' } });
/** Previews or enqueues all eligible cached Apple Music library items of one kind (albums, songs, playlists, music-videos). */
export const downloadAppleLibrary = (body, { signal } = {}) =>
  request('POST', '/api/v1/apple-library/download', undefined, { body, signal });
/** One page of a kind (albums, songs, playlists, artists, music-videos): query {sort?, order?, q?, limit?, offset?}. */
export const listAppleLibrary = (kind, query, { signal } = {}) =>
  request('GET', `/api/v1/apple-library/${encodeURIComponent(kind)}`, query, { signal });
/** A library playlist's tracks in order (AppleLibraryTracks). */
export const listAppleLibraryTracks = (id, account = '') =>
  request('GET', `/api/v1/apple-library/playlists/${encodeURIComponent(id)}/tracks`, account ? { account } : undefined);

/** Stream URLs; StreamClient appends ?cursor=. */
export const listDRMCredentials = () => request('GET', '/api/v1/drm/credentials');
export async function importDRMCredential(file, verify = true) {
  const qs = { filename: file?.name || '', verify: verify ? 'true' : 'false' };
  const url = resolveUrl('/api/v1/drm/credentials', qs);
  const resp = await fetch(url, {
    method: 'POST',
    headers: { 'Content-Type': 'application/octet-stream', 'X-Filename': file?.name || '' },
    body: await file.arrayBuffer(),
  });
  const text = await resp.text();
  let parsed = null;
  try {
    parsed = text ? JSON.parse(text) : null;
  } catch {
    parsed = null;
  }
  if (!resp.ok) throw toApiError(resp.status, parsed, text || resp.statusText);
  return parsed;
}
export const reorderDRMCredentials = (ids) => request('PUT', '/api/v1/drm/credentials/order', undefined, { body: { ids } });
export const verifyDRMCredential = (id) => request('POST', `/api/v1/drm/credentials/${encodeURIComponent(id)}/verify`);
export const verifyAllDRMCredentials = () => request('POST', '/api/v1/drm/credentials/verify');
export const deleteDRMCredential = (id) => request('DELETE', `/api/v1/drm/credentials/${encodeURIComponent(id)}`);

export const feedStreamUrl = () => resolveUrl('/api/v1/downloads/events');
export const jobStreamUrl = (id) => resolveUrl(`/api/v1/downloads/${encodeURIComponent(id)}/events`);
export const logStreamUrl = (query) => resolveUrl('/api/v1/logs/stream', query);
export const logExportUrl = (query) => resolveUrl('/api/v1/logs/export', query);

/** Parses SSE data as JSON, or null. */
export function parseData(ev) {
  try {
    return JSON.parse(ev.data);
  } catch {
    return null;
  }
}

// Cloud library. Job IDs are opaque, account-scoped by the jobs listing.
export const listCloudLibraryTracks = (accountId, uploadedOnly = true) =>
  request('GET', '/api/v1/cloud-library/tracks', { account_id: accountId, uploaded_only: uploadedOnly }, { timeoutMs: QUALITY_TIMEOUT_MS });
export const editCloudLibraryTracks = (body) => request('PATCH', '/api/v1/cloud-library/tracks', undefined, { body });
export const deleteCloudLibraryTracks = (body) => request('DELETE', '/api/v1/cloud-library/tracks', undefined, { body });
export const createCloudLibraryUpload = (body) => request('POST', '/api/v1/cloud-library/uploads', undefined, { body });
export const checkCloudLibraryUpload = (body) => request('POST', '/api/v1/cloud-library/uploads/check', undefined, { body });
export const previewCloudLibraryTransfer = (body) =>
  request('POST', '/api/v1/cloud-library/transfers/preview', undefined, { body, timeoutMs: QUALITY_TIMEOUT_MS });
export const createCloudLibraryTransfer = (body) =>
  request('POST', '/api/v1/cloud-library/transfers', undefined, { body, timeoutMs: QUALITY_TIMEOUT_MS });
export const listCloudLibraryJobs = (query) => request('GET', '/api/v1/cloud-library/jobs', query);
export const getCloudLibraryJob = (id) => request('GET', `/api/v1/cloud-library/jobs/${encodeURIComponent(id)}`);
export const deleteCloudLibraryJob = (id) => request('DELETE', `/api/v1/cloud-library/jobs/${encodeURIComponent(id)}`);
export const cancelCloudLibraryJob = (id) => request('POST', `/api/v1/cloud-library/jobs/${encodeURIComponent(id)}/cancel`);
export const retryCloudLibraryJob = (id) => request('POST', `/api/v1/cloud-library/jobs/${encodeURIComponent(id)}/retry`);

export function uploadCloudLibraryFile({ accountId, file, filename, allowDuplicate, strictMp4Padding, metadata, artwork }) {
  const body = new FormData();
  body.append('account_id', accountId);
  if (allowDuplicate != null) body.append('allow_duplicate', String(allowDuplicate));
  if (strictMp4Padding != null) body.append('strict_mp4_padding', String(strictMp4Padding));
  if (metadata != null) body.append('metadata', JSON.stringify(metadata));
  if (artwork) body.append('artwork', artwork);
  body.append('file', file, filename || file.name || 'audio');
  return request('POST', '/api/v1/cloud-library/uploads/file', undefined, { body, timeoutMs: 600000 });
}

export function uploadCloudLibraryBatch({
  accountId,
  files,
  jobTitle,
  allowDuplicate,
  strictMp4Padding,
  metadata,
  itemMetadata,
  artwork,
  artworkMode,
}) {
  const body = new FormData();
  body.append('account_id', accountId);
  if (jobTitle) body.append('job_title', jobTitle);
  if (allowDuplicate != null) body.append('allow_duplicate', String(allowDuplicate));
  if (strictMp4Padding != null) body.append('strict_mp4_padding', String(strictMp4Padding));
  if (metadata != null) body.append('metadata', JSON.stringify(metadata));
  if (Array.isArray(itemMetadata) && itemMetadata.length > 0) body.append('item_metadata', JSON.stringify(itemMetadata));
  if (artwork) {
    body.append('artwork', artwork);
    if (artworkMode) body.append('artwork_mode', artworkMode);
  }
  for (const item of files || []) {
    const file = item?.file || item;
    const name = item?.filename || file?.name || 'audio';
    body.append('file', file, name);
  }
  return request('POST', '/api/v1/cloud-library/uploads/batch', undefined, { body, timeoutMs: 1800000 });
}
