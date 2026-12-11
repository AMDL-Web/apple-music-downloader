// A running job's average download speed and the time it has left, mirroring
// internal/progress (eta.go, speed.go) and internal/format (Rate, Remaining).
// TestETAConstantsMatchConsole in tools/repocheck and apps/console/jstest/speed.test.mjs
// keep both implementations aligned against the same shared golden vectors.

import { OVERALL_WEIGHTS } from './status.js';

/** How far back rolling-window samples reach (internal/progress RateWindow). */
export const RATE_WINDOW_MS = 30000;

/** Shortest elapsed span needed before reporting an ETA (internal/progress RateMinWindow). */
export const RATE_MIN_WINDOW_MS = 3000;

/** Coalescing gap for rapid event bursts (internal/progress RateSampleGap). */
export const SAMPLE_GAP_MS = 500;

/** Minimum newly completed tracks in window before trusting completion rate. */
export const RATE_MIN_COMPLETIONS = 2;

/** Minimum downloaded-but-uncompleted tracks to treat post-download as bottlenecked. */
export const RATE_MIN_BACKLOG = 2;

/** Minimum completed tracks in summary-only mode before inferred backlog engages completion rate. */
export const RATE_SUMMARY_MIN_COMPLETED = 4;

const WORK_EPSILON = 1e-6;
const SUMMARY_ROUNDING_SLACK = 0.00051;

const STATUS_RANK = {
  queued: 0,
  resolving: 1,
  waiting_download: 2,
  downloading: 3,
  waiting_decrypt: 4,
  decrypting: 5,
  remuxing: 6,
  saving: 7,
  tagging: 8,
  completed: 9,
};

const clamp01 = (v) => (typeof v === 'number' && v > 0 ? Math.min(1, v) : 0);
const nonNegInt = (n) => (typeof n === 'number' && n > 0 ? Math.floor(n) : 0);
const bytesOf = (n) => (typeof n === 'number' && n > 0 ? n : 0);

/**
 * The bytes a run has moved so far: the sizes of the tracks written plus
 * what the tracks still in flight have downloaded, so the average has a value
 * from the first downloaded bytes. Tracks already on disk were not moved.
 */
export function transferred(items) {
  let n = 0;
  for (const it of Array.isArray(items) ? items : []) {
    if (!it) continue;
    n += it.status === 'completed' ? bytesOf(it.file_size) : bytesOf(it.progress && it.progress.download_bytes);
  }
  return n;
}

/**
 * Bytes per second over the run: until `nowMs`, or until the job finished.
 * 0 when unknown (no start time, or under a second in).
 */
export function avgSpeed(job, items, nowMs) {
  const start = Date.parse((job && job.started_at) || '');
  if (!Number.isFinite(start)) return 0;
  const finish = Date.parse((job && job.finished_at) || '');
  const end = Number.isFinite(finish) ? finish : nowMs;
  const elapsed = (end - start) / 1000;
  if (!(elapsed >= 1)) return 0;
  return transferred(items) / elapsed;
}

function itemDownloadFraction(it) {
  const status = it && it.status;
  const p = (it && it.progress) || {};
  if (status === 'completed' || p.saved) return 1;
  const rank = Object.prototype.hasOwnProperty.call(STATUS_RANK, status) ? STATUS_RANK[status] : -1;
  if (rank >= STATUS_RANK.waiting_decrypt) return 1;
  return clamp01(p.download);
}

function singleTrackProgress(it) {
  const status = it && it.status;
  const p = (it && it.progress) || {};
  if (status === 'completed' || p.saved) return 1;
  const rank = Object.prototype.hasOwnProperty.call(STATUS_RANK, status) ? STATUS_RANK[status] : -1;
  const done = (flag, past) => (flag || (rank >= 0 && rank >= STATUS_RANK[past]) ? 1 : 0);
  const frac = (v, past) => (rank >= 0 && rank >= STATUS_RANK[past] ? 1 : clamp01(v));
  const postResolveWeight = 1 - OVERALL_WEIGHTS.resolve;
  const sum =
    OVERALL_WEIGHTS.download * frac(p.download, 'waiting_decrypt') +
    OVERALL_WEIGHTS.decrypt * frac(p.decrypt, 'remuxing') +
    OVERALL_WEIGHTS.remux * done(Boolean(p.remuxed), 'saving') +
    OVERALL_WEIGHTS.verify * done(Boolean(p.verified), 'tagging') +
    OVERALL_WEIGHTS.tag * done(Boolean(p.tagged), 'completed') +
    OVERALL_WEIGHTS.save * done(Boolean(p.saved), 'completed');
  return postResolveWeight > 0 ? clamp01(sum / postResolveWeight) : clamp01(sum);
}

/**
 * Builds an ETA Work snapshot from per-track items when available, or infers
 * it from scalar job counters and job.progress (overview feed).
 */
export function jobWork(job, items) {
  const list = Array.isArray(items) ? items.filter(Boolean) : [];
  if (list.length === 0) return jobWorkFromSummary(job);

  let active = 0;
  let downloadDone = 0;
  let completed = 0;
  let backlog = 0;
  let onlyActive = null;
  let haveOnlyActive = false;

  for (const it of list) {
    const status = it.status;
    if (status === 'skipped_existing' || status === 'unavailable' || status === 'failed' || status === 'cancelled') {
      continue;
    }
    active++;
    if (active === 1) {
      onlyActive = it;
      haveOnlyActive = true;
    } else {
      haveOnlyActive = false;
    }
    if (status === 'completed' || (it.progress && it.progress.saved)) {
      completed++;
      downloadDone += 1;
      continue;
    }
    const dl = itemDownloadFraction(it);
    downloadDone += dl;
    if (dl >= 1) backlog++;
  }

  const totalItems = nonNegInt(job && job.total_items);
  if (totalItems > list.length) {
    active += totalItems - list.length;
    haveOnlyActive = false;
  }

  const singleProgress = active === 1 && haveOnlyActive ? singleTrackProgress(onlyActive) : 0;
  return { active, downloadDone, completed, backlog, singleProgress, summary: false };
}

function jobWorkFromSummary(job) {
  const total = nonNegInt(job && job.total_items);
  const skipped = nonNegInt(job && job.skipped_items);
  const failed = nonNegInt(job && job.failed_items);
  const cancelled = nonNegInt(job && job.cancelled_items);
  const completed = nonNegInt(job && job.completed_items);
  const active = Math.max(0, total - skipped - failed - cancelled);
  const done = Math.min(completed, active);
  const work = { active, downloadDone: done, completed: done, backlog: 0, singleProgress: 0, summary: true };
  if (active === 0) return work;
  if (!job || typeof job.progress !== 'number') {
    if (active === 1 && done >= 1) work.singleProgress = 1;
    return work;
  }
  const p = clamp01(job.progress);
  const nonDone = active - done;
  const slack = SUMMARY_ROUNDING_SLACK * total;
  if (active === 1) {
    if (done >= 1) {
      work.singleProgress = 1;
      work.downloadDone = 1;
      return work;
    }
    const inFlight = clamp01(p * total - skipped - (failed + cancelled) - slack);
    const postResolveWeight = 1 - OVERALL_WEIGHTS.resolve;
    work.singleProgress = postResolveWeight > 0 ? clamp01((inFlight - OVERALL_WEIGHTS.resolve) / postResolveWeight) : inFlight;
    work.downloadDone = work.singleProgress;
    return work;
  }
  if (nonDone <= 0) {
    work.downloadDone = active;
    return work;
  }
  const inFlightWeighted = p * total - skipped - done - (failed + cancelled) - slack;
  const dlWeighted = inFlightWeighted - nonDone * OVERALL_WEIGHTS.resolve;
  const dlAhead = OVERALL_WEIGHTS.download > 0 && dlWeighted > 0 ? Math.min(nonDone, dlWeighted / OVERALL_WEIGHTS.download) : 0;
  work.downloadDone = done + dlAhead;
  work.backlog = Math.floor(dlAhead);
  return work;
}

function trimWindow(samples, atMs) {
  let cut = 0;
  while (cut < samples.length - 2 && atMs - samples[cut + 1].at > RATE_WINDOW_MS) cut++;
  if (cut > 0) samples.splice(0, cut);
}

function addWindowSample(samples, atMs, val) {
  const n = samples.length;
  if (n > 0) {
    const last = samples[n - 1];
    if (atMs < last.at) return;
    if (val < last.val - 1e-9) {
      samples.length = 0;
    } else if (n >= 2 && atMs - samples[n - 2].at < SAMPLE_GAP_MS) {
      samples[n - 1] = { at: atMs, val };
      trimWindow(samples, atMs);
      return;
    }
  }
  samples.push({ at: atMs, val });
  trimWindow(samples, atMs);
}

function windowRatePerMs(samples, nowMs, minDelta) {
  if (samples.length < 2) return 0;
  const last = samples[samples.length - 1];
  let end = last.at;
  if (nowMs > end) {
    if (nowMs - last.at > RATE_WINDOW_MS) return 0;
    end = nowMs;
  }
  let cut = 0;
  while (cut < samples.length - 2 && end - samples[cut + 1].at > RATE_WINDOW_MS) cut++;
  const first = samples[cut];
  const dt = end - first.at;
  const dv = last.val - first.val;
  if (dt < RATE_MIN_WINDOW_MS || dv < minDelta || dv <= 0) return 0;
  return dv / dt;
}

/** An empty ETA estimator state. */
export function createRate() {
  return {
    mode: 'none',
    samples: [],
    lastScalar: 0,
    dl: [],
    fin: [],
    single: [],
    lastWork: null,
    lastAt: null,
  };
}

/**
 * Records a scalar overall progress (0..1) at a moment, dropping samples older
 * than the window while keeping the oldest sample inside it as the base.
 * Progress that went back (a retry) starts over.
 */
export function addSample(rate, atMs, progress) {
  if (rate.mode !== 'scalar') {
    rate.mode = 'scalar';
    rate.samples.length = 0;
  } else if (rate.lastAt !== null && atMs < rate.lastAt) {
    return;
  }
  addWindowSample(rate.samples, atMs, progress);
  rate.lastScalar = progress;
  rate.lastAt = atMs;
}

/** Records a dual-axis Work snapshot at a moment. */
export function addWork(rate, atMs, work) {
  const prev = rate.lastWork;
  if (rate.mode !== 'work') {
    rate.mode = 'work';
    rate.dl.length = 0;
    rate.fin.length = 0;
    rate.single.length = 0;
    rate.lastWork = null;
  } else if (rate.lastAt !== null && atMs < rate.lastAt) {
    return;
  }
  rate.lastWork = work;
  rate.lastAt = atMs;

  if (!work || work.active <= 0) {
    rate.dl.length = 0;
    rate.fin.length = 0;
    rate.single.length = 0;
    return;
  }
  if (work.active === 1) {
    if (!prev || prev.active !== 1 || prev.summary !== work.summary) rate.single.length = 0;
    addWindowSample(rate.single, atMs, work.singleProgress);
    return;
  }
  if (!prev || prev.active <= 1 || prev.summary !== work.summary) rate.dl.length = 0;
  addWindowSample(rate.dl, atMs, work.downloadDone);

  if (work.completed >= 1) addWindowSample(rate.fin, atMs, work.completed);
}

/**
 * The estimated milliseconds left evaluated at `nowMs` (defaulting to the last
 * sample timestamp), or 0 when there is too little to go on or the job has
 * stalled past RATE_WINDOW_MS.
 */
export function remainingMs(rate, nowMs) {
  if (!rate || rate.lastAt === null) return 0;
  const now = typeof nowMs === 'number' && Number.isFinite(nowMs) ? nowMs : rate.lastAt;
  if (rate.mode === 'scalar') {
    if (rate.lastScalar >= 1) return 0;
    const r = windowRatePerMs(rate.samples, now, 0);
    return r > 0 ? (1 - rate.lastScalar) / r : 0;
  }
  if (rate.mode === 'work') {
    const w = rate.lastWork;
    if (!w || w.active <= 0 || w.completed >= w.active) return 0;
    if (w.active === 1) {
      if (w.singleProgress >= 1) return 0;
      const r = windowRatePerMs(rate.single, now, 0);
      return r > 0 ? (1 - w.singleProgress) / r : 0;
    }
    const dlRem = Math.max(0, w.active - w.downloadDone);
    const finRem = w.active - w.completed;

    let dlMs = 0;
    if (dlRem > WORK_EPSILON) {
      const r = windowRatePerMs(rate.dl, now, 0);
      if (r > 0) dlMs = dlRem / r;
    }

    let finMs = 0;
    const finGated = w.summary
      ? dlRem <= WORK_EPSILON || (w.backlog >= RATE_MIN_BACKLOG && w.completed >= RATE_SUMMARY_MIN_COMPLETED)
      : dlRem <= WORK_EPSILON || w.backlog >= RATE_MIN_BACKLOG;
    if (finGated) {
      const minComp = dlRem <= WORK_EPSILON && w.active <= RATE_MIN_COMPLETIONS + 1 ? 1 : RATE_MIN_COMPLETIONS;
      const r = windowRatePerMs(rate.fin, now, minComp);
      if (r > 0) finMs = finRem / r;
    }
    const out = Math.max(dlMs, finMs);
    return Number.isFinite(out) && out > 0 ? out : 0;
  }
  return 0;
}

const trimmed = (v) => String(Number(v.toFixed(1)));

/** Bytes per second in decimal units: "41 MB/s", "1.5 MB/s", "120 MB/s". '' for none. */
export function formatRate(bps) {
  if (!(bps > 0)) return '';
  const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  let v = bps;
  let i = 0;
  while (v >= 1000 && i < units.length - 1) {
    v /= 1000;
    i++;
  }
  return `${v >= 100 || i === 0 ? v.toFixed(0) : trimmed(v)} ${units[i]}/s`;
}

/** An estimate of time left: "~58 s", "~4 min", "~1.5 h". '' for none. */
export function formatRemaining(ms) {
  if (!(ms > 0)) return '';
  if (ms < 60000) return `~${Math.round(ms / 1000)} s`;
  if (ms < 3600000) return `~${Math.round(ms / 60000)} min`;
  return `~${trimmed(ms / 3600000)} h`;
}

/**
 * The words for a job's speed, each '' when unknown: `rate` ("41 MB/s"),
 * `time` ("~1 min"), and with the filler words `avg` ("avg 41 MB/s") and
 * `left` ("~1 min left"). `time` is only for a running job.
 */
export function speedWords(avgBps, leftMs) {
  const rate = formatRate(avgBps);
  const time = formatRemaining(leftMs);
  return { rate, time, avg: rate ? `avg ${rate}` : '', left: time ? `${time} left` : '' };
}
