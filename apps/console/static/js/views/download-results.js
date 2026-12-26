// New download: what the last submit did, per link (accepted jobs as live
// job rows that open the drawer over this page, the rest with the reason
// and, where a later try may work, Retry), the state behind it, the
// Browser shortcut (the bookmarklet), and the send behind every submit.

import { html, useMemo, useState, useEffect, useRef, useCallback } from '../ui/preact.js';
import { createDownload, getDownload, listDownloads, listPendingAdds, getRecord } from '../api.js';
import { buildHash } from '../lib/route.js';
import { chunk, pairResults, classifySubmitError, submitSummary, bookmarklet, applyFeedToResults, reconcilePendingRows, isPendingRow, rowPendingIds, feedTouchesPendingCandidate, storedResults, parseStoredResults, seedJob, RESULTS_KEY } from '../lib/submit.js';
import { servedNote } from '../lib/submit-check.js';
import { readPref, writePref } from '../lib/prefs.js';
import { jobTitle, sentence } from '../lib/format.js';
import { useApp, Card, Button, LinkButton, Icon } from '../ui/components.js';
import { JobRow } from './queue.js';

const bare = (url) => url.replace(/^https?:\/\//i, '');

const session = () => {
  try {
    return window.sessionStorage;
  } catch {
    return null;
  }
};

// The last results outlive the page for the life of the tab, so leaving
// New download and coming back shows them again, and sessionStorage keeps
// them over a reload of the tab (where storage is refused, they last for
// the page view).
const EMPTY = { rows: [], overrides: {} };
let kept = null;
const keep = (next) => {
  kept = next;
  writePref(session(), RESULTS_KEY, storedResults(next));
  return next;
};

/** Accepted jobs read again when the page has not seen their feed batches; the rest wait for the feed. */
const REFRESH_MAX = 25;
const PENDING_POLL_MS = 2000;
const PENDING_INITIAL_MS = 800;
const BARE_CANDIDATE_BATCH = 6;
const CHECKED_JOBS_MAX = 100;

function isValidRecordDetail(body) {
  return Boolean(
    body &&
      typeof body === 'object' &&
      !Array.isArray(body) &&
      typeof body.id === 'string' &&
      body.id.length > 0 &&
      typeof body.state === 'string' &&
      body.state.length > 0 &&
      Array.isArray(body.tracks) &&
      body.tracks.every(
        (t) =>
          Boolean(t && typeof t === 'object' && !Array.isArray(t)) &&
          typeof t.song_id === 'string' &&
          t.song_id.length > 0 &&
          (t.files === undefined || t.files === null || Array.isArray(t.files)),
      ),
  );
}

function mergeFresherJob(downloads, byJobId, nextJob) {
  if (!nextJob || !nextJob.id) return;
  const prev = byJobId.get(nextJob.id);
  const prevTime = Date.parse((prev && prev.updated_at) || '') || 0;
  const nextTime = Date.parse(nextJob.updated_at || '') || 0;
  const prevActive = prev && (prev.status === 'queued' || prev.status === 'running');
  const nextActive = nextJob.status === 'queued' || nextJob.status === 'running';
  if (!prev || nextTime >= prevTime || (prevActive && !nextActive)) {
    byJobId.set(nextJob.id, nextJob);
    const idx = downloads.findIndex((d) => d && d.id === nextJob.id);
    if (idx >= 0) downloads[idx] = nextJob;
    else downloads.push(nextJob);
  }
}

async function reconcilePendingAgainstServer(rows, pruneUnmatched, reconcileState = null) {
  const pendingRows = (rows || []).filter(isPendingRow);
  if (pendingRows.length === 0) return null;
  const targets = new Set();
  for (const r of pendingRows) {
    targets.add(r);
    if (r.pending?.token) targets.add(r.pending.token);
  }

  const [addsRes, dlRes] = await Promise.all([
    listPendingAdds(),
    listDownloads({ limit: 30 }),
  ]);
  if (!addsRes || !Array.isArray(addsRes.items) || !dlRes || !Array.isArray(dlRes.downloads)) {
    return null;
  }
  const pendingAdds = addsRes.items;
  const downloads = dlRes.downloads.slice();
  const byJobId = new Map(downloads.filter((j) => j && j.id).map((j) => [j.id, j]));
  const checkedJobs = reconcileState && reconcileState.checkedJobs instanceof Map ? reconcileState.checkedJobs : null;
  let secondaryOk = true;

  // Inspect candidate album jobs for any pending song row (albumId filters
  // candidates; direct song_id evidence comes from GET /downloads/:id items).
  const songRows = pendingRows.map((r) => ({ row: r, ids: rowPendingIds(r) })).filter((x) => x.ids.songId);
  const itemsByJobId = new Map();
  if (checkedJobs) {
    for (const j of downloads) {
      if (!j || !j.id) continue;
      const cached = checkedJobs.get(j.id);
      if (cached && Array.isArray(cached.items) && (cached.items.length > 0 || cached.terminal)) {
        itemsByJobId.set(j.id, cached.items);
        if (cached.job) mergeFresherJob(downloads, byJobId, cached.job);
      }
    }
  }
  const candidateIds = new Set();
  const bareCandidates = [];
  if (songRows.length > 0 && downloads.length > 0) {
    const knownAlbums = new Set(songRows.map((x) => x.ids.albumId).filter(Boolean));
    const hasBareSong = songRows.some((x) => !x.ids.albumId);
    const earliest = songRows.reduce((min, x) => {
      const t = Date.parse(x.ids.submittedAt || '');
      return !Number.isNaN(t) && t < min ? t : min;
    }, Infinity);
    for (const j of downloads) {
      if (!j || !j.id) continue;
      const active = j.status === 'queued' || j.status === 'running';
      const stamp = Date.parse(j.updated_at || j.created_at || '');
      if (earliest !== Infinity && !active && !Number.isNaN(stamp) && stamp < earliest - 15000) continue;
      if (j.resource?.kind === 'album' && j.resource.id && knownAlbums.has(j.resource.id)) {
        candidateIds.add(j.id);
      } else if ((hasBareSong || (!j.resource?.id && knownAlbums.size > 0)) && j.type === 'album') {
        bareCandidates.push(j);
      }
    }
  }
  const bareToFetch = bareCandidates.filter((j) => !candidateIds.has(j.id) && !itemsByJobId.has(j.id));
  if (bareToFetch.length <= BARE_CANDIDATE_BATCH) {
    for (const j of bareToFetch) candidateIds.add(j.id);
    if (reconcileState?.cursorRef) reconcileState.cursorRef.current = 0;
  } else {
    const start = (reconcileState?.cursorRef?.current || 0) % bareToFetch.length;
    for (let i = 0; i < BARE_CANDIDATE_BATCH; i++) {
      candidateIds.add(bareToFetch[(start + i) % bareToFetch.length].id);
    }
    if (reconcileState?.cursorRef) {
      reconcileState.cursorRef.current = (start + BARE_CANDIDATE_BATCH) % bareToFetch.length;
    }
  }

  const inspectJob = (id) =>
    getDownload(id).then(
      (body) => {
        if (body && Array.isArray(body.items)) {
          itemsByJobId.set(id, body.items);
          if (body.job && body.job.id) {
            mergeFresherJob(downloads, byJobId, body.job);
          }
          const job = body.job || byJobId.get(id) || null;
          const terminal = Boolean(job && job.status && job.status !== 'queued' && job.status !== 'running');
          if (checkedJobs && (body.items.length > 0 || terminal)) {
            checkedJobs.set(id, { items: body.items, job, terminal });
            if (checkedJobs.size > CHECKED_JOBS_MAX) {
              checkedJobs.delete(checkedJobs.keys().next().value);
            }
          }
        } else {
          secondaryOk = false;
        }
      },
      (err) => {
        if (err?.status !== 404) secondaryOk = false;
      },
    );

  if (candidateIds.size > 0) {
    await Promise.all([...candidateIds].map(inspectJob));
  }

  // For pending rows with a known albumId, read RecordDetail (top-level state
  // and tracks[].files[].audio_state) and inspect any active_job_id missed by
  // the recent downloads window.
  const recordsByAlbumId = new Map();
  const albumIds = [...new Set(pendingRows.map((r) => rowPendingIds(r).albumId).filter(Boolean))];
  if (albumIds.length > 0) {
    await Promise.all(
      albumIds.map((id) =>
        getRecord('album', id).then(
          (body) => {
            if (isValidRecordDetail(body)) recordsByAlbumId.set(id, body);
            else secondaryOk = false;
          },
          (err) => {
            if (err?.status !== 404) secondaryOk = false;
          },
        ),
      ),
    );
    const extraJobIds = new Set();
    for (const { ids } of songRows) {
      const rec = ids.albumId ? recordsByAlbumId.get(ids.albumId) : null;
      if (rec && rec.active_job_id && !itemsByJobId.has(rec.active_job_id) && !candidateIds.has(rec.active_job_id)) {
        extraJobIds.add(rec.active_job_id);
      }
    }
    if (extraJobIds.size > 0) {
      await Promise.all([...extraJobIds].map(inspectJob));
    }
  }

  return { pendingAdds, downloads, itemsByJobId, recordsByAlbumId, pruneUnmatched, allowSettleUnmatched: secondaryOk, targets };
}

/**
 * The page's results, {rows, overrides} (rows from lib/submit.js
 * resultRows), and a setter taking a value or an updater. Rows stay live
 * through the feed; restored rows and those left after a feed resync
 * (app.epoch) are read again with GET downloads/:id, and async pending
 * rows reconcile against GET /library/pending and GET /downloads so they
 * never stay stuck in "Adding".
 */
export function useResults() {
  const app = useApp();
  if (kept === null) kept = readPref(session(), RESULTS_KEY, parseStoredResults) || EMPTY;
  const [results, setState] = useState(kept);
  const [reconcileBump, setReconcileBump] = useState(0);
  const setResults = useCallback((next) => setState((cur) => keep(typeof next === 'function' ? next(cur) : next || EMPTY)), []);

  const rowsRef = useRef(results.rows);
  rowsRef.current = results.rows;
  const checkedJobItemsRef = useRef(new Map());
  const candidateCursorRef = useRef(0);
  const reconcileStateRef = useRef({ checkedJobs: checkedJobItemsRef.current, cursorRef: candidateCursorRef });

  useEffect(
    () =>
      app.subscribeFeed((batch) => {
        let shouldReconcile = false;
        setResults((r) => {
          if (!r.rows.length) return r;
          const nextRows = applyFeedToResults(r.rows, batch);
          shouldReconcile = feedTouchesPendingCandidate(nextRows, batch);
          return nextRows === r.rows ? r : { ...r, rows: nextRows };
        });
        if (shouldReconcile) setReconcileBump((n) => n + 1);
      }),
    [],
  );

  const firstEpoch = useRef(null);
  useEffect(() => {
    // On mount only rows restored from an earlier visit are stale.
    const mount = firstEpoch.current === null;
    if (mount) firstEpoch.current = app.epoch;
    if (!mount && app.epoch === firstEpoch.current) return undefined;
    let off = false;
    const ids = rowsRef.current.filter((r) => r.job && !r.deleted).map((r) => r.job.id).slice(0, REFRESH_MAX);
    if (ids.length > 0) {
      Promise.all(
        ids.map((id) =>
          getDownload(id).then(
            (body) => ({ type: 'download_upserted', job: body.job }),
            (err) => (err.status === 404 ? { type: 'download_deleted', job_id: id } : null),
          ),
        ),
      ).then((msgs) => !off && setResults((r) => ({ ...r, rows: applyFeedToResults(r.rows, msgs) })));
    }
    checkedJobItemsRef.current.clear();
    candidateCursorRef.current = 0;
    if (rowsRef.current.some(isPendingRow)) {
      reconcilePendingAgainstServer(rowsRef.current, mount, reconcileStateRef.current).then(
        (ctx) => {
          if (off || !ctx) return;
          setResults((r) => {
            const nextRows = reconcilePendingRows(r.rows, ctx);
            if (nextRows === r.rows) return r;
            const promotedIds = nextRows.filter((x) => x.job && !r.rows.some((o) => o.job?.id === x.job.id)).map((x) => x.job.id);
            if (promotedIds.length && app.watchJobs) app.watchJobs(promotedIds);
            return { ...r, rows: nextRows };
          });
        },
        () => {},
      );
    }
    return () => {
      off = true;
    };
  }, [app.epoch]);

  const hasPending = results.rows.some(isPendingRow);
  const offline = Boolean(app.conn && app.conn.state === 'offline');
  useEffect(() => {
    if (!hasPending) {
      checkedJobItemsRef.current.clear();
      candidateCursorRef.current = 0;
      return undefined;
    }
    if (offline) return undefined;
    let off = false;
    let timer = null;
    const step = async () => {
      try {
        const ctx = await reconcilePendingAgainstServer(rowsRef.current, false, reconcileStateRef.current);
        if (off) return;
        if (ctx) {
          setResults((r) => {
            const nextRows = reconcilePendingRows(r.rows, ctx);
            if (nextRows === r.rows) return r;
            const promotedIds = nextRows.filter((x) => x.job && !r.rows.some((o) => o.job?.id === x.job.id)).map((x) => x.job.id);
            if (promotedIds.length && app.watchJobs) app.watchJobs(promotedIds);
            return { ...r, rows: nextRows };
          });
        }
      } catch {
        // Retry on the next interval if the server is momentarily unreachable.
      }
      if (!off && rowsRef.current.some(isPendingRow)) {
        timer = setTimeout(step, PENDING_POLL_MS);
      }
    };
    timer = setTimeout(step, reconcileBump > 0 ? 0 : PENDING_INITIAL_MS);
    return () => {
      off = true;
      clearTimeout(timer);
    };
  }, [hasPending, offline, reconcileBump]);

  return [results, setResults];
}

/**
 * Props: rows (lib/submit.js resultRows, kept live by the page; a job
 * shows its link's preview until Apple names it), params
 * (the page's hash params, kept when a row opens the drawer), busy (the
 * URLs being retried), onRetry(urls), onClear().
 */
export function ResultsCard({ rows, params, busy, onRetry, onClear }) {
  const retryable = rows.filter((r) => !r.job && r.view.retry).map((r) => r.url);
  const summary = submitSummary(rows);
  const actions = [
    retryable.length > 1
      ? html`<${Button} key="retry" size="sm" icon="rotate" className="new-results-retry" disabled=${busy.size > 0} onClick=${() => onRetry(retryable)}>Retry ${retryable.length}</${Button}>`
      : null,
    html`<${Button} key="clear" variant="ghost" size="sm" className="new-results-clear" onClick=${onClear}>Clear</${Button}>`,
  ];
  return html`<${Card} section="results" className="card-flush new-results-card" title="Submitted" labelId="new-results-title" actions=${actions}>
    <p id="new-results-summary" class="new-results-summary" role="status" tabindex="-1">${summary}</p>
    <ul class="job-list job-list-compact new-results" aria-labelledby="new-results-title">
      ${rows.map((r) => html`<li key=${r.url} class="new-result" data-status=${r.deleted ? 'deleted' : r.view.status}>
        ${r.job && !r.deleted
          ? html`<${JobRow} job=${seedJob(r.job, r.preview)} href=${buildHash('new', params, r.job.id)} />`
          : html`<${ResultRow} row=${r} params=${params} busy=${busy.has(r.url)} onRetry=${onRetry} />`}
      </li>`)}
    </ul>
  </${Card}>`;
}

function ResultRow({ row, params, busy, onRetry }) {
  const v = row.deleted ? { role: 'neutral', icon: 'circle-minus', label: 'Deleted', message: 'This job was deleted after it was queued' } : row.view;
  const served = servedNote(v.storefronts);
  const title = row.deleted && row.job ? jobTitle(row.job) : '';
  return html`<div class="new-result-row" data-role=${v.role}>
    <span class="new-result-icon"><${Icon} name=${v.icon} /></span>
    <span class="new-result-main">
      <span class="new-result-label">${v.label}</span>
      ${title ? html`<span class="new-result-title" dir="auto">${title}</span>` : null}
      <span class="new-result-url mono" title=${row.url}>${bare(row.url)}</span>
      ${v.message || served ? html`<span class="new-result-msg">${[sentence(v.message), served].filter(Boolean).join(' ')}</span>` : null}
      ${v.detail ? html`<span class="new-result-detail">Server: ${v.detail}</span>` : null}
    </span>
    <span class="new-result-actions">
      ${v.existingJobId ? html`<${LinkButton} size="sm" href=${buildHash('new', params, v.existingJobId)}>View job</${LinkButton}>` : null}
      ${!row.deleted && v.retry
        ? html`<${Button} size="sm" icon="rotate" room=${busy ? 'Retry' : 'Retrying…'} aria-busy=${busy ? 'true' : undefined} disabled=${busy} onClick=${() => onRetry([row.url])}>${busy ? 'Retrying…' : 'Retry'}</${Button}>`
        : null}
    </span>
  </div>`;
}

/**
 * The bookmarklet as copyable text (never a link) in a closed "Browser
 * shortcut" disclosure under the form; hidden on a touch screen, where a
 * bookmarklet cannot be clicked. Opening it on an Apple Music page brings
 * that page here as #/new?url=. Built from this page's own address, so it
 * works under any path prefix.
 */
export function BrowserShortcut() {
  const app = useApp();
  const code = useMemo(() => bookmarklet(window.location.href), []);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(code);
      app.toast({ message: 'Bookmarklet copied', role: 'success' });
    } catch {
      const el = document.getElementById('new-bookmarklet-code');
      const sel = window.getSelection();
      if (el && sel) sel.selectAllChildren(el);
      app.toast({ message: 'The browser blocked copying. The code is selected: press Ctrl+C or ⌘C.', role: 'warning' });
    }
  };
  return html`<details class="new-shortcut">
    <summary class="new-shortcut-summary"><${Icon} name="chevron-down" size="sm" /><span>Browser shortcut</span></summary>
    <div class="new-shortcut-body">
      <div class="new-bookmarklet">
        <code id="new-bookmarklet-code" class="new-bookmarklet-code">${code}</code>
        <${Button} size="sm" icon="copy" className="new-bookmarklet-copy" onClick=${copy}>Copy</${Button}>
      </div>
      <ol class="new-steps">
        <li>Copy the code above.</li>
        <li>Add a bookmark in this browser and paste the code as its address (URL).</li>
        <li>On music.apple.com, open an album, song or playlist and click the bookmark.</li>
      </ol>
    </div>
  </details>`;
}

/** Sends `urls` in chunks the backend accepts; `include` picks an artist link's releases; returns {pairs, failure}. */
export async function sendUrls(urls, ov, include = '') {
  const pairs = [];
  let fail = null;
  for (const part of chunk(urls)) {
    const body = { urls: part };
    if (Object.keys(ov).length) body.overrides = ov;
    if (include) body.include = include;
    try {
      const resp = await createDownload(body);
      pairs.push(...pairResults(part, resp.results));
    } catch (err) {
      const c = classifySubmitError(err);
      if (c.kind !== 'results') {
        fail = c;
        break;
      }
      pairs.push(...pairResults(part, c.response.results));
    }
  }
  return { pairs, fail };
}
