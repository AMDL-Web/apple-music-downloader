// Pure status mapping: every state the API can report becomes one
// {icon, role, label, detail?} view, so color is never the only cue.
// Roles are the status token families in css/tokens.css.

import { albumTotal } from './album-coverage.js';
import { errorSummary } from './format.js';

const clamp01 = (v) => (typeof v === 'number' && v > 0 ? Math.min(1, v) : 0);

/** @typedef {{icon: string, role: 'info'|'success'|'danger'|'warning'|'neutral'|'skipped', label: string, detail?: string, pulse?: boolean}} StatusView */

/** Counters of a job, with the 2.0 disjoint fields defaulted to 0. */
export function jobCounts(job) {
  const n = (v) => (typeof v === 'number' && v > 0 ? v : 0);
  const total = n(job && job.total_items);
  const completed = n(job && job.completed_items);
  const skipped = n(job && job.skipped_items);
  const failed = n(job && job.failed_items);
  const cancelled = n(job && job.cancelled_items);
  return { total, completed, skipped, failed, cancelled, done: completed + skipped };
}

/** Whether a completed job wrote nothing: each track was on disk already or does not offer the quality. */
export function wroteNothing(job) {
  const c = jobCounts(job);
  return Boolean(job && job.status === 'completed' && c.total > 0 && c.completed === 0 && c.skipped === c.total);
}

/**
 * Whether a completed job wrote nothing because every track was already on
 * disk. The job's counters put a track that does not offer the quality with
 * those on disk, so only its tracks (`items`) can tell.
 */
export function isAlreadyInLibrary(job, items) {
  return wroteNothing(job) && Array.isArray(items) && items.length > 0 && items.every((it) => it.status === 'skipped_existing');
}

/** Whether a run ended because its record was paused (cancelled, error "paused"). */
export const isPausedRun = (job) => Boolean(job && job.status === 'cancelled' && job.error === 'paused');

/**
 * A job's status as one view. `items`, where the caller has them (the job
 * drawer), tell a run that found every track on disk from one whose tracks
 * do not offer its quality; a list row without them says what both share.
 * @returns {StatusView}
 */
export function jobStatusView(job, items) {
  const status = job && job.status;
  const c = jobCounts(job);
  switch (status) {
    case 'queued':
      return { icon: 'circle-dashed', role: 'neutral', label: 'Queued' };
    case 'running':
      return { icon: 'dot', role: 'info', label: 'Running', pulse: true, detail: c.total === 0 ? 'Resolving' : undefined };
    case 'completed':
      if (isAlreadyInLibrary(job, items)) {
        return { icon: 'archive', role: 'skipped', label: 'Already in library', detail: 'Every track was already on disk' };
      }
      if (wroteNothing(job)) {
        const offered = Array.isArray(items) && items.length > 0 && items.every((it) => it.status === 'unavailable');
        return offered ? { icon: 'circle-minus', role: 'warning', label: 'Not offered' } : { icon: 'circle-minus', role: 'skipped', label: 'Nothing downloaded' };
      }
      return {
        icon: 'circle-check',
        role: 'success',
        label: 'Completed',
        detail: c.skipped > 0 ? `${c.skipped} already on disk` : undefined,
      };
    case 'failed':
      return { icon: 'circle-x', role: 'danger', label: 'Failed', detail: (job && job.error) || undefined };
    case 'cancelled':
      return isPausedRun(job) ? { icon: 'pause', role: 'neutral', label: 'Paused' } : { icon: 'circle-slash', role: 'neutral', label: 'Cancelled' };
    default:
      return { icon: 'circle-help', role: 'neutral', label: status ? String(status) : 'Unknown' };
  }
}

const ITEM_STAGES = {
  resolving: ['search', 'Resolving'],
  downloading: ['download', 'Downloading'],
  decrypting: ['key', 'Decrypting'],
  remuxing: ['layers', 'Remuxing'],
  tagging: ['tag', 'Tagging'],
  saving: ['save', 'Saving'],
};

const WAIT_NOTICE_COPY = {
  cover_wait: ['Waiting cover', 'Waiting for cover artwork'],
  cover_timeout: ['Cover slow', 'Cover CDN slow, switching edge'],
  lyrics_wait: ['Waiting lyrics', 'Waiting for track lyrics'],
  cdn_slow: ['CDN slow', 'Waiting for CDN response'],
  cdn_stalled: ['Stalled', 'Transfer stalled, waiting for data'],
  key_wait: ['Waiting key', 'Waiting for decryption key'],
  manifest_slow: ['Manifest slow', 'Waiting for track manifest'],
  catalog_slow: ['Catalog slow', 'Waiting for Apple Music catalog'],
  decrypt_slow: ['Decrypt slow', 'Decrypting / verifying slowly'],
  disk_slow: ['Disk slow', 'Writing to destination storage'],
};

const TERMINAL_ITEM_STATUSES = ['completed', 'skipped_existing', 'unavailable', 'failed', 'cancelled'];

/** Format a transient WaitNotice for single-line inline display (no height change). */
export function waitNoticeView(notice, nowMs = Date.now()) {
  if (!notice || !notice.code) return null;
  const [shortLabel, reason] = WAIT_NOTICE_COPY[notice.code] || ['Slow', 'Stage taking longer than usual'];
  const sinceMs = notice.since ? Date.parse(notice.since) : NaN;
  const sec = Number.isFinite(sinceMs) ? Math.max(1, Math.floor((nowMs - sinceMs) / 1000)) : 1;
  const text = `${reason} (${sec}s)`;
  const detail = notice.detail ? `${text} — ${notice.detail}` : text;
  return { code: notice.code, shortLabel, reason, sec, text, detail };
}

/** Aggregate active item wait notices into one concise job-level summary line. */
export function jobWaitSummary(items, nowMs = Date.now()) {
  if (!Array.isArray(items) || items.length === 0) return null;
  const counts = new Map();
  const earliest = new Map();
  let bestCode = '';
  let bestCount = 0;
  for (const it of items) {
    if (!it || !it.wait_notice || !it.wait_notice.code || TERMINAL_ITEM_STATUSES.includes(it.status)) continue;
    const code = it.wait_notice.code;
    const next = (counts.get(code) || 0) + 1;
    counts.set(code, next);
    const ms = it.wait_notice.since ? Date.parse(it.wait_notice.since) : nowMs;
    const prev = earliest.get(code);
    if (prev === undefined || (Number.isFinite(ms) && ms < prev)) {
      earliest.set(code, Number.isFinite(ms) ? ms : nowMs);
    }
    if (next > bestCount || (next === bestCount && bestCode && earliest.get(code) < earliest.get(bestCode))) {
      bestCount = next;
      bestCode = code;
    }
  }
  if (!bestCode) return null;
  const view = waitNoticeView({ code: bestCode, since: new Date(earliest.get(bestCode)).toISOString() }, nowMs);
  const text = bestCount > 1 ? `${bestCount} tracks · ${view.text}` : view.text;
  return { ...view, count: bestCount, text };
}

/** @returns {StatusView & {retry?: string, wait?: {code: string, shortLabel: string, text: string, detail: string}}} */
export function itemStatusView(item, nowMs = Date.now()) {
  const status = item && item.status;
  let view;
  if (ITEM_STAGES[status]) {
    const [icon, label] = ITEM_STAGES[status];
    view = { icon, role: 'info', label };
  } else {
    switch (status) {
      case 'queued':
        view = { icon: 'circle-dashed', role: 'neutral', label: 'Queued' };
        break;
      case 'waiting_download':
        view = { icon: 'clock', role: 'neutral', label: 'Waiting for download slot' };
        break;
      case 'waiting_decrypt':
        view = { icon: 'clock', role: 'neutral', label: 'Waiting to decrypt' };
        break;
      case 'completed':
        view = { icon: 'circle-check', role: 'success', label: 'Completed' };
        break;
      case 'skipped_existing':
        view = { icon: 'archive', role: 'skipped', label: 'Already on disk' };
        break;
      case 'unavailable':
        view =
          item && (isRightsUnavailableText(item.status_message) || isRightsUnavailableText(item.error))
            ? { icon: 'lock', role: 'skipped', label: 'Rights restricted' }
            : { icon: 'circle-minus', role: 'skipped', label: 'Not offered' };
        break;
      case 'failed':
        view = { icon: 'circle-x', role: 'danger', label: 'Failed', detail: (item && item.error) || undefined };
        break;
      case 'cancelled':
        view = { icon: 'circle-slash', role: 'neutral', label: 'Cancelled' };
        break;
      default:
        view = { icon: 'circle-help', role: 'neutral', label: status ? String(status) : 'Unknown' };
    }
  }
  if (item && item.wait_notice && !TERMINAL_ITEM_STATUSES.includes(status)) {
    const wait = waitNoticeView(item.wait_notice, nowMs);
    if (wait) {
      view = { icon: 'triangle-alert', role: 'warning', label: wait.shortLabel, detail: wait.detail, wait };
    }
  }
  if (item && item.attempt > 1 && !['completed', 'skipped_existing', 'unavailable', 'cancelled'].includes(status)) {
    view.retry = item.max_attempts > 0 ? `Retry ${item.attempt}/${item.max_attempts}` : `Retry ${item.attempt}`;
  }
  return view;
}

function isRightsUnavailableText(raw) {
  const lower = String(raw || '').trim().toLowerCase();
  return (
    lower === 'rights_unavailable' ||
    lower.includes('unavailable for streaming') ||
    lower.includes('track unavailable in region') ||
    lower.includes('track unavailable in storefront') ||
    lower.includes('failuretype=3076') ||
    lower.includes('failuretype 3076') ||
    lower.includes('failuretype=3077') ||
    lower.includes('failuretype 3077') ||
    lower.includes('failuretype=3046') ||
    lower.includes('failuretype 3046')
  );
}

/** @returns {StatusView} */
export function hookStatusView(status) {
  switch (status) {
    case 'running':
      return { icon: 'dot', role: 'info', label: 'Running' };
    case 'succeeded':
      return { icon: 'circle-check', role: 'success', label: 'Succeeded' };
    case 'failed':
      return { icon: 'circle-x', role: 'danger', label: 'Failed' };
    case 'interrupted':
      return { icon: 'triangle-alert', role: 'warning', label: 'Interrupted' };
    default:
      return { icon: 'circle-help', role: 'neutral', label: status ? String(status) : 'Unknown' };
  }
}

const LEVELS = {
  debug: { short: 'DBG', role: 'neutral', label: 'Debug' },
  info: { short: 'INF', role: 'neutral', label: 'Info' },
  warn: { short: 'WRN', role: 'warning', label: 'Warn' },
  error: { short: 'ERR', role: 'danger', label: 'Error' },
};

/** Log level marker: 3-letter code, role and label. */
export function logLevelView(level) {
  return LEVELS[level] || { short: String(level || '?').slice(0, 3).toUpperCase(), role: 'neutral', label: String(level || 'Unknown') };
}

/** @returns {StatusView} */
/**
 * Copy for the log routes answering 503 feature_unavailable, which the backend
 * does when logging.buffer_size is 0 and it keeps no log history.
 */
export const LOG_RETENTION_OFF = 'In-memory log retention is off (logging.buffer_size: 0)';

export function connectionView(state) {
  switch (state) {
    case 'live':
      return { icon: 'dot', role: 'success', label: 'Live updates on' };
    case 'reconnecting':
      return { icon: 'dot', role: 'warning', label: 'Reconnecting' };
    case 'offline':
      return { icon: 'dot', role: 'danger', label: 'Offline' };
    case 'paused':
      return { icon: 'dot', role: 'neutral', label: 'Paused' };
    default:
      return { icon: 'dot', role: 'neutral', label: 'Connecting' };
  }
}

function displayCounts(job) {
  const p = job?.album_progress;
  if (!p) return jobCounts(job);
  const done = p.tracks_done || 0;
  return { total: albumTotal(p), done, completed: done, skipped: 0, failed: 0, cancelled: 0 };
}

/**
 * Segmented progress of a job: done (completed + skipped), failed, of total.
 * Album records show release coverage across runs. For other jobs,
 * while a job runs, one measure fills it from start to end: the job's overall
 * progress (Job.progress, the mean of its tracks' stage-weighted progress,
 * which counts a finished track whole), and the text is its percentage; a
 * count would stand still for a whole track and, once the first track
 * finished, read less than the percentage before it. A finished job counts
 * its tracks. A running job that has not read its tracks yet is Resolving; a
 * queued one that has not either waits, with an empty bar and no text, as it
 * is not resolving anything yet.
 */
export function jobProgress(job) {
  const c = displayCounts(job);
  if (job?.album_progress) {
    const working = job.status === 'running' && c.total > 0;
    const live = working ? job.album_progress.in_flight || 0 : 0;
    const fraction = c.total ? clamp01((c.done + live) / c.total) : 0;
    const percent = working ? Math.min(99, Math.round(fraction * 100)) : 0;
    const text = `${c.done}/${c.total || '—'}`;
    let aria = c.total ? `${c.done} of ${c.total} tracks` : `${c.done} of unknown tracks`;
    if (working) aria += `, ${percent}% done`;
    return { ...c, working, indeterminate: !c.total, fraction, text, aria };
  }
  const indeterminate = c.total === 0 && Boolean(job) && job.status === 'running';
  const waiting = c.total === 0 && Boolean(job) && job.status === 'queued';
  const working = Boolean(job) && job.status === 'running' && c.total > 0;
  // Never below the tracks already finished, should a snapshot lack progress.
  const fraction = working ? Math.max(clamp01(job.progress), c.total ? (c.done + c.failed + c.cancelled) / c.total : 0) : 0;
  const percent = working ? Math.min(99, Math.round(fraction * 100)) : 0;
  if (job && job.type === 'music-video') {
    const text = indeterminate ? 'Resolving' : working ? `${percent}%` : '';
    return { ...c, indeterminate, working, fraction, text, aria: text || jobStatusView(job).label };
  }
  let aria = `${c.done} of ${c.total} tracks`;
  if (c.skipped) aria += `, ${c.skipped} already on disk`;
  if (c.failed) aria += `, ${c.failed} failed`;
  if (c.cancelled) aria += `, ${c.cancelled} cancelled`;
  if (working) aria += `, ${percent}% done`;
  return {
    ...c,
    indeterminate,
    working,
    fraction,
    text: indeterminate ? 'Resolving' : waiting ? '' : working ? `${percent}%` : `${c.done} / ${c.total}`,
    aria: indeterminate ? 'Resolving tracks' : waiting ? 'Not started' : aria,
  };
}

/** Jobs with at most this many tracks get one progress cell per track. */
export const CELL_MAX = 60;

const CELL_ROLES = { completed: 'success', skipped: 'skipped', failed: 'danger', cancelled: 'neutral', remaining: '' };

/**
 * One cell per track for the per-track progress strip, as ordered runs:
 * completed, skipped (already on disk), failed, cancelled, then remaining.
 * The list payload carries counts only, so cells are not in track order.
 * Null when the job has no tracks yet or more than CELL_MAX.
 * @returns {{state: string, role: string}[] | null}
 */
export function progressCells(job) {
  const c = displayCounts(job);
  if (c.total === 0 || c.total > CELL_MAX) return null;
  const out = [];
  const push = (state, n) => {
    for (let i = 0; i < n && out.length < c.total; i++) out.push({ state, role: CELL_ROLES[state] });
  };
  push('completed', c.completed);
  push('skipped', c.skipped);
  push('failed', c.failed);
  push('cancelled', c.cancelled);
  push('remaining', c.total - out.length);
  return out;
}

const LEGEND_LABELS = { completed: 'saved', skipped: 'on disk', failed: 'failed', cancelled: 'cancelled', remaining: 'remaining' };

/**
 * The progress legend: one entry per cell state, in cell order, with its
 * count. Every state is listed, zeros included (a skin may hide zeros);
 * "remaining" covers tracks in flight and waiting alike, because the list
 * payload does not tell them apart. Null while the job has no tracks.
 * @returns {{state: string, role: string, n: number, label: string}[] | null}
 */
export function progressLegend(job) {
  const c = displayCounts(job);
  if (c.total === 0) return null;
  let left = c.total;
  const take = (n) => {
    const v = Math.min(n, left);
    left -= v;
    return v;
  };
  const counts = { completed: take(c.completed), skipped: take(c.skipped), failed: take(c.failed), cancelled: take(c.cancelled) };
  counts.remaining = left;
  return Object.keys(LEGEND_LABELS).map((state) => ({ state, role: CELL_ROLES[state], n: counts[state], label: LEGEND_LABELS[state] }));
}

const STAGE_LABELS = { resolve: 'Resolve', download: 'Download', decrypt: 'Decrypt', remux: 'Remux', verify: 'Verify', tag: 'Tag', save: 'Save' };

/**
 * Each stage's share of a track's wall time, which sets the width of its
 * segment: the measured shares of a typical ALAC track on a home connection.
 * Download dominates and depends on the network; decrypt (key prefetched
 * during download) and the four finishing steps measure under 1% each, so all
 * five share one equal floor. They add up to 1: they size the stage segments,
 * and the drawer's album bar weights its overall progress with them
 * (lib/album-progress.js). The Go clients use the same values
 * (internal/progress#Weights); TestWeightsMatchConsole in tools/repocheck
 * keeps them equal.
 */
export const STAGE_WEIGHTS = Object.freeze({ resolve: 0.13, download: 0.8, decrypt: 0.014, remux: 0.014, verify: 0.014, tag: 0.014, save: 0.014 });

/**
 * Per-stage weights for job/album overall progress (albumProgress / job.progress).
 * Mirrors internal/progress#OverallWeights; TestWeightsMatchConsole keeps both in step.
 * Resolve is 0 because prefetched lookahead tracks resolve before acquiring download slots.
 */
export const OVERALL_WEIGHTS = Object.freeze({ resolve: 0, download: 0.9, decrypt: 0.02, remux: 0.02, verify: 0.02, tag: 0.02, save: 0.02 });

/**
 * The seven pipeline stages of one item. Download and decrypt carry their
 * own fraction; the others are done/not done. Each carries its
 * STAGE_WEIGHTS share as `weight`. The API carries no overall percentage
 * (ItemProgress); lib/album-progress.js computes the drawer's.
 */
export function stageSegments(item) {
  const p = (item && item.progress) || {};
  const status = item && item.status;
  const finished = status === 'completed';
  const download = finished ? 1 : clamp01(p.download);
  const decrypt = finished ? 1 : clamp01(p.decrypt);
  const frac = (key, label, v, active) => {
    let state = v >= 1 ? 'done' : v > 0 ? 'partial' : 'empty';
    if (active && v === 0) state = 'indeterminate';
    return { key, label, state, fraction: v, weight: STAGE_WEIGHTS[key] };
  };
  const flag = (key, label, on) => ({ key, label, state: on ? 'done' : 'empty', fraction: on ? 1 : 0, weight: STAGE_WEIGHTS[key] });
  // A track already on disk, or a slot the track does not offer, ran no
  // stage, but it is finished: a full bar in the skipped state, which the
  // skin draws in its quiet ink, not success.
  if (status === 'skipped_existing' || status === 'unavailable') {
    const why = status === 'unavailable' ? 'unavailable' : 'existing';
    return Object.entries(STAGE_LABELS).map(([key, label]) => ({ key, label, state: 'skipped', fraction: 1, weight: STAGE_WEIGHTS[key], why }));
  }
  const verify = flag('verify', 'Verify', Boolean(p.verified));
  if (finished && !p.verified) verify.state = 'unverified';
  return [
    flag('resolve', 'Resolve', Boolean(p.resolved) || finished),
    frac('download', 'Download', download, status === 'downloading'),
    frac('decrypt', 'Decrypt', decrypt, false),
    flag('remux', 'Remux', Boolean(p.remuxed) || finished),
    verify,
    flag('tag', 'Tag', Boolean(p.tagged) || finished),
    flag('save', 'Save', Boolean(p.saved) || finished),
  ];
}

/** Accessible description of the stage segments, e.g. "Download 45%, decrypt not started". */
export function stageText(segments) {
  if (segments.length && segments.every((s) => s.state === 'skipped')) return segments[0].why === 'unavailable' ? 'Not offered, nothing downloaded' : 'Already on disk, nothing downloaded';
  return segments
    .map((s) => {
      if (s.state === 'unverified') return `${s.label}: not verified`;
      if (s.state === 'indeterminate') return `${s.label}: running, size unknown`;
      if (s.key === 'download' || s.key === 'decrypt') {
        if (s.state === 'partial') return `${s.label}: ${Math.round(s.fraction * 100)}%`;
      }
      return `${s.label}: ${s.state === 'done' ? 'done' : 'not started'}`;
    })
    .join(', ');
}

const ACTIVITY_VIEWS = {
  job_queued: ['Queued', 'neutral'],
  job_started: ['Started', 'info'],
  job_recovered: ['Recovered after a restart', 'warning'],
  job_finished: ['Finished', 'success'],
  job_failed: ['Failed', 'danger'],
  job_cancelled: ['Cancelled', 'neutral'],
  resolved_input: ['Resolved', 'neutral'],
  motion_artwork_resolved: ['Motion cover found', 'neutral'],
  standalone_cover_failed: ['Cover failed', 'warning'],
  item_failed: ['Track failed', 'danger'],
  item_unavailable: ['Not offered', 'neutral'],
  lyrics_refreshed: ['Lyrics refreshed', 'neutral'],
  codec_fallback: ['Codec fallback', 'warning'],
  codec_failed: ['Codec failed', 'warning'],
  alac_repaired: ['ALAC source damaged', 'warning'],
  integrity_overruled: ['Quick check overruled', 'neutral'],
  operation_retry: ['Retrying', 'warning'],
  operation_exhausted: ['Gave up', 'danger'],
  operation_recovered: ['Recovered', 'neutral'],
  load_balanced: ['Load balanced', 'info'],
  hook_notice: ['Hook notice', 'info'],
  hook_started: ['Hook started', 'info'],
  hook_succeeded: ['Hook succeeded', 'success'],
  hook_failed: ['Hook failed', 'danger'],
};

/**
 * One Activity entry of the job drawer as {label, role, text}: a word for the
 * event type, and the event's own message as one line when it adds something
 * (the default "job queued" repeats the label; an error loses its JSON body).
 */
export function activityView(entry) {
  const type = (entry && entry.type) || '';
  const known = ACTIVITY_VIEWS[type];
  const plain = type.replaceAll('_', ' ');
  let label = known ? known[0] : plain.charAt(0).toUpperCase() + plain.slice(1);
  let role = known ? known[1] : 'neutral';
  const message = errorSummary(entry && entry.message);
  const phase = entry && entry.phase ? String(entry.phase).replaceAll('_', ' ') : '';
  let text = message && message.toLowerCase() !== plain && !(type === 'item_unavailable' && message.toLowerCase() === 'unavailable') ? message : phase;
  if (type === 'item_unavailable' && (phase === 'rights unavailable' || isRightsUnavailableText(entry && entry.phase) || isRightsUnavailableText(entry && entry.message))) {
    label = 'Rights restricted';
    role = 'neutral';
    text = 'Rights or regional restriction';
  }
  if (type === 'hook_notice' || type === 'hook_succeeded') {
    if (type === 'hook_notice' && entry.payload?.level === 'warn') role = 'warning';
    text = [entry.phase, entry.message].filter(Boolean).join(' — ');
  }
  if (type === 'standalone_cover_failed') {
    const rawMsg = String((entry && entry.message) || '').trim().toLowerCase();
    if ((entry && entry.phase) === 'artist_cover' || rawMsg.startsWith('save artist cover:')) {
      label = 'Artist photo failed';
    }
  }
  if (type === 'alac_repaired') {
    const payload = parseEventPayload(entry && entry.payload);
    if (payload && payload.remote_repaired) {
      label = 'ALAC repaired';
      role = 'success';
    } else if (payload && payload.remote_stage === 'attempting') {
      label = 'Repairing ALAC';
      role = 'info';
      text = 'Requesting remote lossless ALAC repair…';
    } else if (payload && payload.remote_stage === 'failed') {
      label = 'ALAC repair failed';
      role = 'danger';
      const why = errorSummary(payload.error || payload.reason || (entry && entry.message));
      text = why || 'Remote repair service error';
    } else if (payload && payload.remote_stage === 'no_match') {
      label = 'ALAC no match';
      role = 'warning';
      text = 'No verified match returned by remote repair service';
    }
  }
  if (type === 'codec_fallback') {
    const payload = parseEventPayload(entry && entry.payload);
    const from = (payload && (payload.requested_codec || payload.from_codec)) || '';
    const to = (payload && payload.to_codec) || (entry && entry.phase) || '';
    if (from && to && String(from).toLowerCase() !== String(to).toLowerCase()) {
      const downgrade = Boolean(payload && payload.is_downgrade) || isCodecDowngrade(from, to);
      label = downgrade ? 'Codec downgraded' : 'Codec fallback';
      role = downgrade ? 'warning' : 'info';
      const why = errorSummary(payload && payload.reason);
      text = `${fallbackCodecLabel(from)} → ${fallbackCodecLabel(to)}${why ? `: ${why}` : ''}`;
    }
  }
  if (type === 'load_balanced') {
    const payload = parseEventPayload(entry && entry.payload);
    const mode = (payload && payload.mode) || (entry && entry.phase) || '';
    const reg = (payload && payload.target_region) || '';
    if (mode === 'cross_region') {
      label = 'Cross-region';
      const peer = (payload && payload.peer_region) || '';
      if (reg && peer) text = `Sharing ${reg} with ${peer}`;
    } else if (mode === 'same_region') {
      label = 'Same-region';
      const count = Number(payload && payload.same_region_accounts) || 0;
      if (reg && count > 1) text = `${count} ${reg} accounts`;
    } else if (mode === 'summary') {
      const same = Number(payload && payload.same_region_accounts) || 0;
      const primary = Number(payload && payload.primary_requests) || 0;
      const cross = Number(payload && payload.cross_region_requests) || 0;
      const peers = payload && payload.peer_counts && typeof payload.peer_counts === 'object'
        ? Object.keys(payload.peer_counts).sort().map((k) => `${k} ${payload.peer_counts[k]}`).join(' · ')
        : '';
      if (same >= 2 && cross > 0) {
        label = 'Multi-account';
        text = `${reg} (${same}) ${primary}${peers ? ` · ${peers}` : ''}`;
      } else if (cross > 0) {
        label = 'Cross-region';
        text = `${reg} ${primary}${peers ? ` · ${peers}` : ''}`;
      } else if (same >= 2) {
        label = 'Same-region';
        text = `${primary} requests across ${same} ${reg} accounts`;
      }
    }
  }
  return { label, role, text };
}

function parseEventPayload(payload) {
  if (!payload) return null;
  if (typeof payload === 'object') return payload;
  if (typeof payload !== 'string') return null;
  try {
    const parsed = JSON.parse(payload);
    return parsed && typeof parsed === 'object' ? parsed : null;
  } catch {
    return null;
  }
}

/**
 * The Active list with running jobs first, each group in the order given: a
 * batch shares one created_at, so the server cannot say which of its jobs
 * run first, but the ones already running belong on top.
 */
export function runningFirst(jobs) {
  const running = jobs.filter((j) => j.status === 'running');
  return running.length === 0 || running.length === jobs.length ? jobs : [...running, ...jobs.filter((j) => j.status !== 'running')];
}

const TERMINAL = new Set(['completed', 'failed', 'cancelled']);

/** Whether a job status is terminal. */
export function isTerminal(status) {
  return TERMINAL.has(status);
}

/**
 * Formats persisted ALAC escape-frame damage (`item.alac_damage` / `file.alac_damage`)
 * into a short badge label and a full detail sentence with timestamps.
 * Returns null when no damage is recorded.
 */
export function alacDamageView(dmg, sampleRate = 0) {
  if (!dmg || typeof dmg !== 'object') return null;
  const escaped = Number(dmg.damaged_escape_frames) || 0;
  const patched = Number(dmg.patched_packets) || 0;
  const confirmedEscape = escaped > 0;
  const count = confirmedEscape ? escaped : patched;
  if (count <= 0 && !dmg.remote_repaired) return null;
  const invisible = Number(dmg.invisible_damaged_frames) || 0;
  const indices = Array.isArray(dmg.frame_indices) ? dmg.frame_indices.filter((n) => Number.isFinite(n) && n > 0) : [];
  const spf = Number(dmg.samples_per_frame) || 4096;
  const rate = Number(sampleRate) || 0;

  let where = '';
  if (rate > 0 && indices.length > 0) {
    const shown = indices.slice(0, 5).map((idx) => {
      const tenths = Math.round((idx * spf * 10) / rate);
      const mins = Math.floor(tenths / 600);
      const secs = Math.floor((tenths % 600) / 10);
      const frac = tenths % 10;
      return `${mins}:${String(secs).padStart(2, '0')}.${frac}`;
    });
    where = shown.join(', ');
    if (count > shown.length) where += ` (+${count - shown.length} more)`;
  } else if (indices.length > 0) {
    const shown = indices.slice(0, 5).map((idx) => `#${idx}`);
    where = `frame ${shown.join(', ')}`;
    if (count > shown.length) where += `, +${count - shown.length} more`;
  }

  const loc = where ? ` at ${where}` : '';
  if (dmg.remote_repaired) {
    const noun = count === 1 ? 'frame' : 'frames';
    const badge = count > 0 ? `${count} ${noun} repaired · lossless` : 'ALAC repaired · lossless';
    const detail = `Verified via v2 proof_sha256 — ${count > 0 ? `${count} ALAC escape ${noun}` : 'damaged ALAC frames'} restored losslessly${loc}`;
    return { count, remoteRepaired: true, confirmedEscape: false, concealed: false, untouched: false, badge, detail };
  }
  if (confirmedEscape) {
    const noun = count === 1 ? 'frame' : 'frames';
    const concealed = Boolean(dmg.concealed);
    const untouched = !concealed && patched === 0;
    const badge = concealed
      ? `${count} ${noun} damaged · concealed`
      : untouched
        ? `${count} ${noun} damaged · untouched`
        : `${count} ${noun} damaged`;
    const invNote = invisible > 0 ? ` (${invisible} invisible to FFmpeg)` : '';
    const detail = concealed
      ? `Apple source: ${count} ALAC escape ${noun} damaged${invNote}${loc} — tail samples concealed via AR24 interpolation to suppress clicks; source tail samples lost (not bit-perfect lossless)`
      : untouched
        ? `Apple source: ${count} ALAC escape ${noun} damaged${invNote}${loc} — kept untouched as configured; source tail samples lost (not bit-perfect lossless)`
        : `Apple source: ${count} ALAC escape ${noun} damaged${invNote}${loc} — END tags patched for decodability; source tail samples lost (not bit-perfect lossless)`;
    return { count, confirmedEscape: true, concealed, untouched, badge, detail };
  }
  const pNoun = count === 1 ? 'packet' : 'packets';
  const badge = `${count} ${pNoun} patched`;
  const detail = `ALAC terminator repaired on ${count} ${pNoun}${loc} — missing END tags patched for decodability (source escape-frame damage unconfirmed)`;
  return { count, confirmedEscape: false, concealed: false, untouched: false, badge, detail };
}

const FALLBACK_CODEC_NAMES = {
  alac: 'ALAC',
  ec3: 'Dolby Atmos',
  ac3: 'Dolby Digital',
  aac: 'AAC',
  'aac-classic': 'AAC Classic',
  he: 'HE-AAC',
  xhe: 'xHE-AAC',
  'aac-binaural': 'AAC Binaural',
  'aac-downmix': 'AAC Downmix',
  'he-binaural': 'HE-AAC Binaural',
  'he-downmix': 'HE-AAC Downmix',
  'aac-lc': 'AAC-LC',
  '4k': '4K',
  '1080p': '1080p',
  '720p': '720p',
  '480p': '480p',
  sd: 'SD',
  h264: 'H.264',
  hevc: 'HEVC',
};

const VIDEO_QUALITY_RANK = {
  '4k': 5,
  '1080p': 4,
  '720p': 3,
  '480p': 2,
  sd: 1,
};

function fallbackCodecLabel(codec) {
  const key = String(codec || '').trim().toLowerCase();
  return FALLBACK_CODEC_NAMES[key] || key.toUpperCase();
}

/**
 * Reports whether moving from `requested` to `actual` is a lossy quality
 * downgrade, matching internal/domain.IsCodecDowngrade.
 */
export function isCodecDowngrade(requested, actual) {
  const req = String(requested || '').trim().toLowerCase();
  const act = String(actual || '').trim().toLowerCase();
  if (!req || !act || req === act) return false;
  if (VIDEO_QUALITY_RANK[req] && VIDEO_QUALITY_RANK[act]) {
    return VIDEO_QUALITY_RANK[act] < VIDEO_QUALITY_RANK[req];
  }
  if (act === 'aac-lc') return true;
  if (req === 'alac') return true;
  if (req === 'ec3' || req === 'ac3') return act === 'aac' || act === 'aac-classic' || act === 'he' || act === 'xhe' || act === 'aac-binaural' || act === 'aac-downmix' || act === 'he-binaural' || act === 'he-downmix';
  if (req === 'aac' || req === 'aac-classic') return act === 'he' || act === 'xhe' || act === 'he-binaural' || act === 'he-downmix';
  return false;
}

/**
 * Formats persisted codec fallback metadata (`item.codec_fallback` / `file.codec_fallback`)
 * into a badge, severity role ('warning' for lossy downgrade, 'info' for lateral fallback),
 * and full explanation text. Returns null when no fallback occurred.
 */
export function codecFallbackView(fb) {
  if (!fb || typeof fb !== 'object') return null;
  const requested = String(fb.requested_codec || '').trim().toLowerCase();
  const actual = String(fb.actual_codec || '').trim().toLowerCase();
  if (!requested || !actual || requested === actual) return null;
  const isDowngrade = Boolean(fb.is_downgrade) || isCodecDowngrade(requested, actual);
  const requestedLabel = fallbackCodecLabel(requested);
  const actualLabel = fallbackCodecLabel(actual);
  const reason = errorSummary(fb.reason);
  const role = isDowngrade ? 'warning' : 'info';
  const badge = isDowngrade ? `Downgraded · ${actualLabel}` : `Fallback · ${actualLabel}`;
  const lead = isDowngrade ? `Downgraded from ${requestedLabel} to ${actualLabel}` : `Fell back from ${requestedLabel} to ${actualLabel}`;
  const detail = reason ? `${lead}: ${reason}` : lead;
  return { requested, actual, requestedLabel, actualLabel, reason, isDowngrade, role, badge, detail };
}

/**
 * Summarizes persisted codec fallbacks across a job's completed items or a
 * record's done slots for header badges and completion warning banners.
 */
export function fallbackSummary(fallbacks) {
  const views = (Array.isArray(fallbacks) ? fallbacks : []).map(codecFallbackView).filter(Boolean);
  if (views.length === 0) return null;
  const downgraded = views.filter((v) => v.isDowngrade);
  const lateral = views.filter((v) => !v.isDowngrade);
  const uniformLabel = (list) => {
    const labels = [...new Set(list.map((v) => v.actualLabel))];
    return labels.length === 1 ? labels[0] : '';
  };
  if (downgraded.length > 0) {
    const target = uniformLabel(downgraded);
    const badge = target ? `Downgraded · ${target}` : 'Quality downgraded';
    const noun = downgraded.length === 1 ? 'track' : 'tracks';
    const banner = target
      ? `${downgraded.length} ${noun} downgraded to ${target} because the preferred codec was unavailable.`
      : `${downgraded.length} ${noun} downgraded to a lower codec because the preferred codec was unavailable.`;
    return {
      count: views.length,
      downgradedCount: downgraded.length,
      lateralCount: lateral.length,
      isDowngrade: true,
      role: 'warning',
      badge,
      banner,
      title: banner,
    };
  }
  const target = uniformLabel(lateral);
  const badge = target ? `Fallback · ${target}` : 'Codec fallback';
  const noun = lateral.length === 1 ? 'track' : 'tracks';
  const title = target ? `${lateral.length} ${noun} fell back to ${target}.` : `${lateral.length} ${noun} fell back to another codec.`;
  return {
    count: views.length,
    downgradedCount: 0,
    lateralCount: lateral.length,
    isDowngrade: false,
    role: 'info',
    badge,
    banner: '',
    title,
  };
}
