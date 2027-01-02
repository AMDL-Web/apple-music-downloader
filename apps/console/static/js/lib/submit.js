// Pure submission logic for the New download page: the per-URL results of
// POST downloads (BatchSubmitResponse) as rows, what stays in the text box
// afterwards, live job updates from the feed, and the bookmarklet. Codes
// and statuses follow internal/api/openapi.yaml (SubmitResult,
// SubmitErrorCode). The checks before a submit are lib/submit-check.js.

import { parseLink } from './links.js';
import { sentence } from './format.js';
import { sanitizeOverrides } from './overrides.js';
import { summarizeError } from './health.js';
import { trackState } from './records.js';

/** The backend's per-request URL limit; larger batches are sent in chunks. */
export const MAX_URLS_PER_REQUEST = 100;

/** Splits a list into chunks of at most `size`. */
export function chunk(list, size = MAX_URLS_PER_REQUEST) {
  const out = [];
  for (let i = 0; i < list.length; i += size) out.push(list.slice(i, i + size));
  return out;
}

// Per-URL codes: the short state and the human reason. The server's own
// message is shown as well only where it can say more than this table.
export const CODES = {
  invalid_url: ['Not accepted', 'Not an Apple Music link the backend can read'],
  invalid_configuration: ['Not accepted', 'The server configuration cannot handle this link'],
  unsupported_input: ['Not accepted', 'This kind of link cannot be downloaded'],
  decryptor_unavailable: ['Account not ready', 'No Apple Music account is ready yet; sign in or try again in a moment'],
  duplicate_in_request: ['Listed twice', 'An earlier link in this batch downloads the same thing'],
  duplicate_active: ['Already downloading', ''],
  queue_full: ['Queue full', 'The job queue is full; try again shortly'],
  store_error: ['Server error', 'The server could not save the job'],
  internal_error: ['Server error', 'The server could not check this link'],
};
const SERVER_DETAIL = new Set(['invalid_url', 'invalid_configuration', 'unsupported_input', 'store_error', 'internal_error']);
const RETRYABLE = new Set(['queue_full', 'decryptor_unavailable', 'store_error', 'internal_error']);
const ROLES = { duplicate_active: 'info', duplicate_in_request: 'neutral', queue_full: 'warning', decryptor_unavailable: 'warning' };
const ICONS = { duplicate_active: 'rotate', duplicate_in_request: 'layers', queue_full: 'clock', decryptor_unavailable: 'triangle-alert' };
const UNREACHABLE = /cannot reach the (?:remote )?(?:wrapper|Apple Music engine)|connection refused|no such host|deadline exceeded|timed? ?out/i;

// Results the server took without queuing a run now.
const TAKEN = {
  pending: { role: 'neutral', icon: 'clock', label: 'Adding' },
  already_downloaded: { role: 'neutral', icon: 'circle-check', label: 'Already downloaded' },
};

/**
 * How one SubmitResult reads: {status, code, role, icon, label, message,
 * detail, retry, existingJobId, storefronts}. `label` is the short state,
 * `message` the human reason for the code, `detail` the server's message
 * where it says more (store errors, parse failures, unknown codes);
 * `retry` marks results a later submit may fix. An accepted link without a
 * run waits for its record's retry ("Waiting"); a pending one is read into
 * records first ("Adding"); one whose record has every track is "Already
 * downloaded".
 */
export function resultView(result) {
  const r = result || {};
  const err = r.error || {};
  if (r.status === 'accepted') return { status: 'accepted', code: '', role: 'success', icon: 'circle-check', label: r.job || !r.resource ? 'Queued' : 'Waiting', message: '', detail: '', retry: false };
  if (TAKEN[r.status]) return { status: r.status, code: '', ...TAKEN[r.status], message: '', detail: '', retry: false };
  const code = err.code || r.status || '';
  const known = CODES[code];
  const isError = r.status === 'error';
  // decryptor_unavailable covers a wrapper that answers without an account
  // and one that does not answer at all; only the second needs a look at
  // wrapper.address, and waiting does not fix it.
  if (code === 'decryptor_unavailable' && UNREACHABLE.test(err.message || '')) {
    return {
      status: r.status || 'invalid', code, role: 'danger', icon: 'circle-x', label: 'Decryptor unreachable',
      message: 'The backend cannot reach the decryption backend; check account status or remote decryption backend settings',
      detail: summarizeError(err.message) || '', retry: true, existingJobId: '', storefronts: [],
    };
  }
  // decryptor_unavailable naming storefronts: no signed-in account (or remote wrapper) serves the one the run reads in.
  if (code === 'decryptor_unavailable' && err.details && err.details.storefront) {
    const served = Array.isArray(err.details.supported_storefronts) ? err.details.supported_storefronts : [];
    return {
      status: r.status || 'invalid', code, role: 'danger', icon: 'circle-x', label: 'Storefront not served',
      message: `No signed-in Apple Music account serves ${String(err.details.storefront).toUpperCase()}`,
      detail: '', retry: false, existingJobId: '', storefronts: served,
    };
  }
  return {
    status: r.status || 'error',
    code,
    role: ROLES[code] || 'danger',
    icon: ICONS[code] || 'circle-x',
    label: known ? known[0] : isError ? 'Server error' : 'Not accepted',
    message: known ? known[1] : sentence(err.message) || 'The server did not accept this link',
    detail: known && SERVER_DETAIL.has(code) ? sentence(err.message) : '',
    retry: RETRYABLE.has(code) || r.status === 'queue_full' || isError,
    existingJobId: r.status === 'duplicate_active' && r.existing_job_id ? r.existing_job_id : '',
    storefronts: err.details && Array.isArray(err.details.supported_storefronts) ? err.details.supported_storefronts : [],
  };
}

const normalized = (url) => {
  const link = parseLink(url);
  return link ? link.url : url;
};

/**
 * Pairs the URLs sent with the results: by position when the counts match
 * (results are in request order), else by normalized URL. Returns
 * [{url, result}] in the order sent; a URL without a result gets null.
 */
export function pairResults(sent, results) {
  const list = Array.isArray(results) ? results : [];
  if (list.length === sent.length) return sent.map((url, i) => ({ url, result: list[i] }));
  const byUrl = new Map();
  for (const r of list) if (r && r.url && !byUrl.has(normalized(r.url))) byUrl.set(normalized(r.url), r);
  return sent.map((url) => ({ url, result: byUrl.get(normalized(url)) || null }));
}

const DONE = new Set(['accepted', 'pending', 'already_downloaded', 'duplicate_active', 'duplicate_in_request']);

/** The sent URLs to keep in the text box: those not queued, not already downloading and not a repeat. */
export function keptAfterSubmit(pairs) {
  return pairs.filter((p) => !p.result || !DONE.has(p.result.status)).map((p) => p.url);
}

/** The sent URLs the server took or already runs: those leave the text box (keptAfterSubmit keeps the rest). */
export function handledUrls(pairs) {
  const done = new Set(pairs.map((p) => p.url));
  for (const u of keptAfterSubmit(pairs)) done.delete(u);
  return done;
}

// The preview fields a job row shows before Apple names the job: the same
// names on LookupResponse and Job.
const PREVIEW_KEYS = [
  'type',
  'title',
  'artist_name',
  'curator_name',
  'artwork_url',
  'release_date',
  'genre',
  'artwork_bg_color',
  'artwork_text_color1',
  'artwork_text_color2',
  'artwork_text_color3',
  'artwork_text_color4',
];

/** The preview fields of a LookupResponse a result row keeps, or null. */
export function previewSeed(data) {
  if (!data || typeof data !== 'object') return null;
  const out = {};
  for (const key of PREVIEW_KEYS) if (typeof data[key] === 'string' && data[key]) out[key] = data[key];
  return out.title ? out : null;
}

/** `job` with the preview's fields where the job has none yet (its own win once it resolves). */
export function seedJob(job, preview) {
  if (!job || !preview || !job.type || job.type !== preview.type) return job;
  const out = { ...job };
  for (const key of PREVIEW_KEYS) if (!out[key] && preview[key]) out[key] = preview[key];
  return out;
}

const INCLUDES = new Set(['all', 'albums', 'singles', 'live', 'compilations', 'appears_on', 'raw']);
const sanitizeInclude = (v) => (typeof v === 'string' && INCLUDES.has(v) ? v : '');

const PENDING_CLOCK_SKEW_MS = 15000;
let pendingTokenSeq = 0;

function nextPendingToken() {
  if (typeof globalThis.crypto?.randomUUID === 'function') {
    return `p_${globalThis.crypto.randomUUID()}`;
  }
  return `p_${Date.now().toString(36)}_${Math.random().toString(36).slice(2, 10)}_${++pendingTokenSeq}`;
}

/** Whether a result row is still waiting for backend async resolution. */
export const isPendingRow = (row) => Boolean(row && !row.job && !row.deleted && row.view?.status === 'pending');

function pendingMeta(url, result, rawPreview, now = Date.now()) {
  const link = parseLink(url);
  const res = result && result.resource;
  const pendingId = Number.isSafeInteger(result?.pending_id) && result.pending_id > 0 ? result.pending_id : 0;
  const albumId =
    (res && res.kind === 'album' && typeof res.id === 'string' && res.id) ||
    (rawPreview && typeof rawPreview.album_id === 'string' && rawPreview.album_id) ||
    (link && link.kind === 'album' && link.id) ||
    '';
  const songId =
    (link && link.kind === 'song' && link.id) ||
    (link && link.kind === 'album' && link.trackId) ||
    '';
  const catalogId =
    (res && typeof res.id === 'string' && res.id) ||
    songId ||
    (link && link.id) ||
    '';
  const kind = (res && typeof res.kind === 'string' && res.kind) || (songId ? 'song' : (link && link.kind) || '');
  return {
    token: nextPendingToken(),
    ...(pendingId ? { pendingId } : {}),
    ...(kind ? { kind } : {}),
    ...(catalogId ? { catalogId } : {}),
    ...(albumId ? { albumId } : {}),
    ...(songId ? { songId } : {}),
    submittedAt: new Date(now).toISOString(),
  };
}

function sanitizePending(raw) {
  const out = {};
  if (raw && typeof raw === 'object') {
    if (Number.isSafeInteger(raw.pendingId) && raw.pendingId > 0) out.pendingId = raw.pendingId;
    for (const k of ['kind', 'catalogId', 'albumId', 'songId', 'submittedAt']) {
      if (typeof raw[k] === 'string' && raw[k]) out[k] = raw[k];
    }
  }
  // Always mint a fresh per-session instance token when restoring persisted
  // rows so a restored row can never collide with a new submit after reload.
  out.token = nextPendingToken();
  return out;
}

export function rowPendingIds(row) {
  const link = parseLink(row && row.url);
  const p = (row && row.pending) || {};
  const pendingId = Number.isSafeInteger(p.pendingId) && p.pendingId > 0 ? p.pendingId : 0;
  const songId = p.songId || (link && link.kind === 'song' ? link.id : '') || (link && link.kind === 'album' && link.trackId ? link.trackId : '') || '';
  const albumId = p.albumId || (link && link.kind === 'album' ? link.id : '') || '';
  const catalogId = p.catalogId || songId || (link && link.id) || '';
  const kind = p.kind || (songId ? 'song' : (link && link.kind) || '');
  return { pendingId, kind, catalogId, albumId, songId, submittedAt: p.submittedAt || '' };
}

function dropPending(row) {
  if (!Object.hasOwn(row, 'pending')) return row;
  const { pending: _drop, ...rest } = row;
  return rest;
}

/**
 * Result rows for the page: [{url, view, job, deleted, preview, include?, pending?}]
 * where `job` is the Job of an accepted URL, kept live by applyFeedToResults,
 * `preview` the link's preview fields (previewOf(url), previewSeed), shown
 * until the job resolves, `include` an artist link's scope for Retry, and
 * `pending` the correlation hints kept on async pending rows until resolved.
 */
export function resultRows(pairs, previewOf = () => null, include = '', now = Date.now()) {
  const inc = sanitizeInclude(include);
  return pairs.map(({ url, result }) => {
    const rawPreview = previewOf(url);
    const view = result
      ? resultView(result)
      : { status: 'error', role: 'danger', icon: 'circle-x', label: 'No answer', message: 'The server did not report on this link', detail: '', retry: true };
    const isPending = view.status === 'pending' && !(result && result.job);
    return {
      url,
      view,
      job: result && result.status === 'accepted' && result.job ? result.job : null,
      deleted: false,
      preview: previewSeed(rawPreview),
      ...(inc ? { include: inc } : {}),
      ...(isPending ? { pending: pendingMeta(url, result, rawPreview, now) } : {}),
    };
  });
}

/**
 * Groups URLs being retried by the `include` stored on their result row,
 * keeping each group in URL order so a retry sends the same scope as the
 * original submit.
 */
export function groupRetryByInclude(urls, rows) {
  const byUrl = new Map((rows || []).map((r) => [r.url, sanitizeInclude(r.include)]));
  const groups = new Map();
  for (const url of urls || []) {
    const inc = byUrl.get(url) || '';
    if (!groups.has(inc)) groups.set(inc, []);
    groups.get(inc).push(url);
  }
  return [...groups.entries()].map(([include, list]) => ({ include, urls: list }));
}

const time = (v) => {
  const t = Date.parse(v || '');
  return Number.isNaN(t) ? 0 : t;
};

/** Whether `job` (plus optional `items` from GET /downloads/:id) resolves a pending result row. */
export function matchesPendingJob(row, job, items = null) {
  if (!isPendingRow(row) || !job || !job.id) return false;
  const ids = rowPendingIds(row);
  const subAt = time(ids.submittedAt);
  const active = job.status === 'queued' || job.status === 'running';
  if (subAt > 0 && !active) {
    const stamp = Math.max(time(job.created_at), time(job.updated_at));
    if (stamp > 0 && stamp < subAt - PENDING_CLOCK_SKEW_MS) return false;
  }
  if (job.input && normalized(job.input) === normalized(row.url)) return true;
  if (ids.songId) {
    const jobLink = parseLink(job.input || '');
    if (jobLink && ((jobLink.kind === 'song' && jobLink.id === ids.songId) || (jobLink.kind === 'album' && jobLink.trackId === ids.songId))) {
      return true;
    }
    const list = Array.isArray(items) ? items : Array.isArray(job.items) ? job.items : null;
    if (list && list.some((it) => it && (it.song_id === ids.songId || it.adam_id === ids.songId))) return true;
    // Single-song rows require direct song-level proof; albumId is candidate-filtering only.
    return false;
  }
  if (ids.albumId && job.resource?.kind === 'album' && job.resource.id === ids.albumId) return true;
  return false;
}

/** Whether a feed batch touched a candidate album job or record for any pending song row. */
export function feedTouchesPendingCandidate(rows, batch) {
  const pendingSongs = (rows || []).filter((r) => isPendingRow(r) && rowPendingIds(r).songId);
  if (!pendingSongs.length || !Array.isArray(batch) || !batch.length) return false;
  const albumIds = new Set(pendingSongs.map((r) => rowPendingIds(r).albumId).filter(Boolean));
  const hasBareSong = pendingSongs.some((r) => !rowPendingIds(r).albumId);
  for (const msg of batch) {
    if (!msg) continue;
    if (msg.type === 'download_upserted' && msg.job) {
      const j = msg.job;
      if (j.resource?.kind === 'album' && j.resource.id && albumIds.has(j.resource.id)) return true;
      if (hasBareSong && j.type === 'album') return true;
    } else if (msg.type === 'resource_updated') {
      const kind = msg.resource_kind || msg.resource?.kind || '';
      const id = msg.resource_id || msg.resource?.id || '';
      if (kind === 'album' && id && albumIds.has(id)) return true;
    }
  }
  return false;
}

function recordConfirmsPending(rec, ids) {
  if (!rec || typeof rec !== 'object') return false;
  if (ids.songId) {
    if (!Array.isArray(rec.tracks)) return false;
    const track = rec.tracks.find((t) => t && t.song_id === ids.songId);
    if (!track) return false;
    const st = trackState(track);
    return Boolean(
      (st.main && st.main.audio_state === 'done') ||
        st.extra.some((f) => f && f.audio_state === 'done'),
    );
  }
  return rec.state === 'complete';
}

function hasUnresolvedSongCandidate(ids, jobs, itemsByJobId, rec) {
  if (rec && typeof rec === 'object') {
    if (Array.isArray(rec.tracks)) {
      const track = rec.tracks.find((t) => t && t.song_id === ids.songId);
      if (track && track.wanted && track.availability !== 'unavailable') {
        const st = trackState(track);
        const state = st.main ? st.main.audio_state : 'pending';
        if (state === 'pending' || state === 'running') return true;
      }
    }
    if (rec.active_job_id) {
      const activeItems = itemsByJobId ? itemsByJobId.get(rec.active_job_id) : null;
      if (!Array.isArray(activeItems) || activeItems.length === 0) return true;
    }
  }
  const subAt = time(ids.submittedAt);
  for (const j of jobs) {
    if (!j || !j.id) continue;
    const active = j.status === 'queued' || j.status === 'running';
    if (subAt > 0 && !active) {
      const stamp = Math.max(time(j.created_at), time(j.updated_at));
      if (stamp > 0 && stamp < subAt - PENDING_CLOCK_SKEW_MS) continue;
    }
    const candidate = ids.albumId
      ? (j.resource?.kind === 'album' && j.resource.id === ids.albumId) || (!j.resource?.id && j.type === 'album')
      : j.type === 'album';
    if (!candidate) continue;
    const inspected = itemsByJobId && itemsByJobId.has(j.id) ? itemsByJobId.get(j.id) : Array.isArray(j.items) ? j.items : null;
    if (inspected === null) return true;
    if (active && inspected.length === 0) return true;
  }
  return false;
}

function inTargetSet(row, targets) {
  if (!targets) return true;
  if (targets.has(row)) return true;
  const tok = row && row.pending && row.pending.token;
  return Boolean(tok && targets.has(tok));
}

function promotePendingRow(row, job) {
  return {
    ...dropPending(row),
    view: resultView({ status: 'accepted', job, resource: job.resource }),
    job,
  };
}

/**
 * Applies a batch of feed messages to result rows: a snapshot of a job a
 * row holds replaces it unless it is older; a deleted job marks its row;
 * legacy pending rows may match a job or a completed resource. When the
 * backend assigned a pending ID, only its status can resolve that submission.
 * Unrelated jobs are ignored.
 */
export function applyFeedToResults(rows, batch) {
  let next = rows;
  const setAt = (index, updated) => {
    if (updated === next[index]) return;
    if (next === rows) next = rows.slice();
    next[index] = updated;
  };
  for (const msg of batch || []) {
    if (!msg) continue;
    if (msg.type === 'resource_updated') {
      const res = msg.resource;
      const resKind = msg.resource_kind || res?.kind || '';
      const resId = msg.resource_id || res?.id || '';
      if (resKind === 'album' && resId && res?.state === 'complete' && !res.active_job_id) {
        for (let i = 0; i < next.length; i++) {
          const row = next[i];
          if (!isPendingRow(row)) continue;
          const ids = rowPendingIds(row);
          if (ids.pendingId || ids.albumId !== resId) continue;
          // Summary album resource_updated cannot prove a single song was
          // downloaded (e.g. partial wanted_all:false or withheld_count > 0);
          // leave pending so detail reconciliation verifies track audio_state.
          if (ids.songId) continue;
          setAt(i, { ...dropPending(row), view: resultView({ status: 'already_downloaded' }) });
        }
      }
      continue;
    }
    const id = msg.type === 'download_deleted' ? msg.job_id : msg.job && msg.job.id;
    if (!id) continue;
    let matchedExisting = false;
    for (let i = 0; i < next.length; i++) {
      const row = next[i];
      if (!row.job || row.job.id !== id) continue;
      matchedExisting = true;
      if (msg.type === 'download_deleted') setAt(i, { ...row, deleted: true });
      else if (msg.type === 'download_upserted' && time(msg.job.updated_at) >= time(row.job.updated_at)) setAt(i, { ...row, job: msg.job });
    }
    if (matchedExisting || msg.type !== 'download_upserted') continue;
    for (let i = 0; i < next.length; i++) {
      const row = next[i];
      if (!row.pending?.pendingId && matchesPendingJob(row, msg.job)) setAt(i, promotePendingRow(row, msg.job));
    }
  }
  return next;
}

function failedPendingView(errMsg) {
  return {
    status: 'error',
    code: 'pending_failed',
    role: 'danger',
    icon: 'circle-x',
    label: 'Failed to add',
    message: sentence(errMsg) || 'The server could not resolve this link',
    detail: '',
    retry: true,
    existingJobId: '',
    storefronts: [],
  };
}

function removedPendingView(errMsg) {
  return {
    status: 'removed',
    code: 'pending_removed',
    role: 'neutral',
    icon: 'circle-minus',
    label: 'Removed',
    message: sentence(errMsg) || 'Removed before a download started',
    detail: '',
    retry: true,
    existingJobId: '',
    storefronts: [],
  };
}

function noDownloadsPendingView() {
  return {
    status: 'no_downloads',
    code: '',
    role: 'neutral',
    icon: 'circle-check',
    label: 'Nothing to download',
    message: 'No downloadable items were found',
    detail: '',
    retry: false,
    existingJobId: '',
    storefronts: [],
  };
}

function unresolvedPendingView() {
  return {
    status: 'unresolved',
    code: 'pending_unknown',
    role: 'neutral',
    icon: 'circle-help',
    label: 'Status unknown',
    message: 'No longer pending; check Activity or Library',
    detail: '',
    retry: true,
    existingJobId: '',
    storefronts: [],
  };
}

function multiJobQueuedView(count) {
  return {
    status: 'accepted',
    code: '',
    role: 'success',
    icon: 'circle-check',
    label: 'Queued',
    message: `${count} downloads queued`,
    detail: '',
    retry: false,
    existingJobId: '',
    storefronts: [],
  };
}

/**
 * Reconciles pending rows against authoritative GET /library/pending/{id}
 * status when available, falling back to GET /library/pending, GET /downloads,
 * optional job items and album record snapshots for legacy backends or rows
 * without pending_id. Never infers success from disappearance and preserves
 * known or unresolved outcomes instead of dropping them across refresh.
 */
export function reconcilePendingRows(
  rows,
  {
    pendingAdds = [],
    downloads = [],
    itemsByJobId = null,
    recordsByAlbumId = null,
    pendingStatusesById = null,
    deletedJobIds = null,
    allowSettleUnmatched = true,
    targets = null,
  } = {},
) {
  const list = Array.isArray(rows) ? rows : [];
  if (!list.some((r) => isPendingRow(r) && inTargetSet(r, targets))) return list;
  const adds = Array.isArray(pendingAdds) ? pendingAdds : [];
  const jobs = Array.isArray(downloads) ? downloads : [];
  const out = [];
  let changed = false;

  for (const row of list) {
    if (!isPendingRow(row) || !inTargetSet(row, targets)) {
      out.push(row);
      continue;
    }
    const ids = rowPendingIds(row);

    // 1. Authoritative per-ID PendingStatus (GET /api/v1/library/pending/{pending_id}).
    const authEntry = ids.pendingId > 0 && pendingStatusesById ? pendingStatusesById.get(ids.pendingId) : null;
    if (authEntry) {
      if (authEntry.error) {
        out.push(row);
        continue;
      }
      if (authEntry.status && typeof authEntry.status === 'object') {
        const st = authEntry.status;
        switch (st.status) {
          case 'resolving':
          case 'queued_for_picker':
            out.push(row);
            continue;
          case 'failed':
            changed = true;
            out.push({ ...dropPending(row), view: failedPendingView(st.error) });
            continue;
          case 'removed':
            changed = true;
            out.push({ ...dropPending(row), view: removedPendingView(st.error) });
            continue;
          case 'completed':
            changed = true;
            out.push({
              ...dropPending(row),
              view: st.already_downloaded ? resultView({ status: 'already_downloaded' }) : noDownloadsPendingView(),
            });
            continue;
          case 'job_created': {
            const jobIds = Array.isArray(st.job_ids)
              ? [...new Set(st.job_ids.filter((id) => typeof id === 'string' && id))]
              : [];
            if (jobIds.length === 0) {
              out.push(row);
              continue;
            }
            if (jobIds.length === 1) {
              const job = jobs.find((j) => j && j.id === jobIds[0]);
              if (job) {
                changed = true;
                out.push(promotePendingRow(row, job));
                continue;
              }
              if (deletedJobIds && deletedJobIds.has(jobIds[0])) {
                changed = true;
                out.push({ ...dropPending(row), deleted: true, view: resultView({ status: 'accepted' }) });
                continue;
              }
              // Keep pending until the job snapshot can be fetched.
              out.push(row);
              continue;
            }
            changed = true;
            out.push({ ...dropPending(row), view: multiJobQueuedView(jobIds.length) });
            continue;
          }
          default:
            out.push(row);
            continue;
        }
      }
      // authEntry.notFound / authEntry.unsupported falls through to legacy evidence below.
    }

    // 2. Legacy / fallback reconciliation (rows without pending_id or 404/405/501 fallback).
    const pa = adds.find(
      (a) =>
        a &&
        ((ids.pendingId > 0 && a.id === ids.pendingId) ||
          (ids.songId && a.kind === 'song' && a.catalog_id === ids.songId) ||
          (!ids.songId && ids.catalogId && a.catalog_id === ids.catalogId && (!ids.kind || a.kind === ids.kind)) ||
          (!ids.songId && ids.albumId && a.kind === 'album' && a.catalog_id === ids.albumId)),
    );
    if (pa && pa.state === 'pending') {
      out.push(row);
      continue;
    }
    if (pa && pa.state === 'failed') {
      changed = true;
      out.push({ ...dropPending(row), view: failedPendingView(pa.last_error) });
      continue;
    }

    const matchedJob = jobs.find((j) => matchesPendingJob(row, j, itemsByJobId ? itemsByJobId.get(j.id) : null));
    if (matchedJob) {
      changed = true;
      out.push(promotePendingRow(row, matchedJob));
      continue;
    }

    const rec = ids.albumId && recordsByAlbumId ? recordsByAlbumId.get(ids.albumId) : null;
    if (recordConfirmsPending(rec, ids)) {
      changed = true;
      out.push({ ...dropPending(row), view: resultView({ status: 'already_downloaded' }) });
      continue;
    }

    if (!allowSettleUnmatched || (ids.songId && hasUnresolvedSongCandidate(ids, jobs, itemsByJobId, rec))) {
      out.push(row);
      continue;
    }

    // Disappearance without proof of a job or completed record must never
    // fabricate success ("Added" / "Started 1 download") or vanish on reload.
    changed = true;
    out.push({ ...dropPending(row), view: unresolvedPendingView() });
  }
  return changed ? out : list;
}

/**
 * Toast role for a submitted batch:
 * - 'success' when any link was accepted (queued or waiting);
 * - 'neutral' when every link was cleanly taken (pending, already downloaded,
 *   no downloads needed, or already downloading) without warnings/errors;
 * - 'warning' otherwise.
 */
export function submitToastRole(rows) {
  const list = Array.isArray(rows) ? rows : [];
  if (list.some((r) => r.job || r.view?.status === 'accepted')) return 'success';
  if (
    list.length > 0 &&
    list.every(
      (r) =>
        r.view &&
        (r.view.status === 'pending' ||
          r.view.status === 'already_downloaded' ||
          r.view.status === 'no_downloads' ||
          r.view.status === 'duplicate_active'),
    )
  ) {
    return 'neutral';
  }
  return 'warning';
}

// The summary's parts after "Started N downloads":
// accepted jobs that have finished (or were deleted), then the rows the
// server did not queue. Queued and running jobs are what "started" means, so
// they get no part of their own and the words never contradict the list.
const SUMMARY = [
  ['completed', 'completed'],
  ['failed', 'failed'],
  ['cancelled', 'cancelled'],
  ['deleted', 'deleted'],
  ['pending', 'adding'],
  ['already_downloaded', 'already downloaded'],
  ['no_downloads', 'nothing to download'],
  ['removed', 'removed'],
  ['unresolved', 'status unknown'],
  ['duplicate_active', 'already downloading'],
  ['duplicate_in_request', 'listed twice'],
  ['other', 'not accepted'],
];

const SINGLE_ROW_LABELS = {
  pending: TAKEN.pending.label,
  already_downloaded: TAKEN.already_downloaded.label,
  no_downloads: 'Nothing to download',
  removed: 'Removed',
  unresolved: 'Status unknown',
};

/** The state a result row counts as in the summary. */
function summaryState(r) {
  if (r.view.status === 'accepted') {
    if (r.deleted) return 'deleted';
    const st = r.job && r.job.status;
    return SUMMARY.some(([k]) => k === st) ? st : 'started';
  }
  if (r.view.status === 'error' && r.view.code === 'pending_failed') return 'failed';
  if (
    ['pending', 'already_downloaded', 'no_downloads', 'removed', 'unresolved', 'duplicate_active', 'duplicate_in_request'].includes(
      r.view.status,
    )
  ) {
    return r.view.status;
  }
  return 'other';
}

/**
 * One line for the toast, the live region and the Submitted card, from the
 * rows as they are now: "Started 3 downloads · 1 completed · 1 adding · 1
 * already downloaded · 1 not accepted". Every accepted row counts as
 * started; those that finished are named again by how. One row alone that
 * did not start says its own state ("Already downloaded", "Removed", etc.).
 */
export function submitSummary(rows) {
  const n = new Map();
  for (const r of rows) {
    const k = summaryState(r);
    n.set(k, (n.get(k) || 0) + 1);
  }
  const started = rows.filter((r) => r.view.status === 'accepted').length;
  if (rows.length === 1 && !started) {
    const solo = rows[0].view;
    if (SINGLE_ROW_LABELS[solo.status]) return SINGLE_ROW_LABELS[solo.status];
    if (solo.status === 'error' && solo.code === 'pending_failed') return solo.label || 'Failed to add';
  }
  const parts = SUMMARY.filter(([k]) => n.get(k)).map(([k, text]) => `${n.get(k)} ${text}`);
  if (started) parts.unshift(`Started ${started} ${started === 1 ? 'download' : 'downloads'}`);
  return parts.join(' · ') || 'Nothing was submitted';
}

/** sessionStorage key for the last results, so a reload of the tab keeps them (never the token). */
export const RESULTS_KEY = 'amdl.console.download.results';

const isRow = (r) =>
  Boolean(r && typeof r.url === 'string' && r.view && typeof r.view === 'object' && typeof r.view.status === 'string' && typeof r.view.label === 'string') &&
  (r.job === null || (typeof r.job === 'object' && typeof r.job.id === 'string'));

/**
 * Results as stored text: {rows, overrides} with the overrides sanitized
 * (lib/overrides.js). '' when there are no rows.
 */
export function storedResults(results) {
  const rows = results && Array.isArray(results.rows) ? results.rows.filter(isRow) : [];
  if (!rows.length) return '';
  return JSON.stringify({ rows, overrides: sanitizeOverrides(results.overrides) });
}

/** Parses stored results (lib/prefs.js readPref normalizer); null when absent or unusable. */
export function parseStoredResults(raw) {
  if (typeof raw !== 'string' || !raw) return null;
  try {
    const v = JSON.parse(raw);
    const rows = v && Array.isArray(v.rows)
      ? v.rows.filter(isRow).map((r) => {
          const inc = sanitizeInclude(r.include);
          const pending = r.view.status === 'pending' && !r.job ? sanitizePending(r.pending) : null;
          return {
            url: r.url,
            view: r.view,
            job: r.job,
            deleted: r.deleted === true,
            preview: previewSeed(r.preview),
            ...(inc ? { include: inc } : {}),
            ...(pending ? { pending } : {}),
          };
        })
      : [];
    return rows.length ? { rows, overrides: sanitizeOverrides(v.overrides) } : null;
  } catch {
    return null;
  }
}

/**
 * What a failed POST downloads means for the page:
 * - {kind: 'results', response, retryable}: no URL was accepted, and
 *   details carries the BatchSubmitResponse (422 no_urls_accepted, 500
 *   store_error or internal_error, which a retry may fix);
 * - {kind: 'overrides', message}: 422 invalid_overrides;
 * - {kind: 'error', message}: anything else, worded for the page.
 */
export function classifySubmitError(err) {
  const e = err || {};
  const d = e.details;
  if (d && typeof d === 'object' && Array.isArray(d.results)) {
    return { kind: 'results', response: d, retryable: e.status >= 500 };
  }
  if (e.code === 'invalid_overrides') return { kind: 'overrides', message: e.message || 'The options were refused' };
  if (e.status === 413) return { kind: 'error', message: 'The request is too large. Submit fewer links at a time.' };
  if (e.status === 400) return { kind: 'error', message: `The server refused the request: ${e.message || 'invalid request'}` };
  return { kind: 'error', message: e.message || 'The download could not be submitted' };
}

/**
 * The bookmarklet that sends the current Apple Music page here:
 * javascript:location.href='<console>#/new?url='+encodeURIComponent(location.href).
 * `pageUrl` is this console's address (any path prefix); its hash is dropped
 * and quotes and backslashes are escaped so the string stays one literal.
 */
export function bookmarklet(pageUrl) {
  const base = String(pageUrl || '').split('#')[0].replace(/\\/g, '%5C').replace(/'/g, '%27');
  return `javascript:location.href='${base}#/new?url='+encodeURIComponent(location.href)`;
}
