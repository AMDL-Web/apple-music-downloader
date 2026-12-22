// The job drawer's track sections: the album progress bar and the track list. A track is one line of number, title, length and size;
// its artist, codec chip and status with stage meters appear only when they
// say something (lib/jobview.js trackView).

import { html, memo, useEffect, useMemo, useState } from '../ui/preact.js';
import { trackLength, bytes, codecMeaning, errorSummary } from '../lib/format.js';
import { albumCodec, trackView, trackNote, stagePercent } from '../lib/jobview.js';
import { itemStatusView, jobWaitSummary, isTerminal, isPausedRun, alacDamageView, codecFallbackView } from '../lib/status.js';
import { albumProgress } from '../lib/album-progress.js';
import { useJobRate } from '../ui/job-rate.js';
import { StatusText, StageTrack, Icon, Chip, Artwork } from '../ui/components.js';
import { videoStill } from '../lib/music-video.js';

const OUTCOME_WORDS = { completed: 'saved', skipped_existing: 'already on disk', unavailable: 'not offered', failed: 'failed', cancelled: 'cancelled' };

const isWaitingItem = (it) => Boolean(it && it.wait_notice && !isTerminal(it.status));

/**
 * The album bar, after the AMDL iOS app (lib/album-progress.js): a solid fill
 * of the finished tracks in the order they finished, a translucent fill to the
 * overall stage-weighted progress, and under it the finished count, the
 * tracks saved or on disk with the failed ones counted apart, and the
 * percent. A job that failed, was cancelled or put no track on disk drops
 * the percent, which no longer measures anything; so does a single track, whose row has its own
 * stage percent beside it. Drawn
 * from the first render, resolving included, so nothing below it moves when
 * tracks arrive or the job ends.
 */
function useWaitClock(active) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!active) return undefined;
    setNow(Date.now());
    const id = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(id);
  }, [active]);
  return now;
}

export function AlbumProgress({ job, items }) {
  const hasWait = useMemo(() => Array.isArray(items) && items.some(isWaitingItem), [items]);
  const now = useWaitClock(hasWait && job.status === 'running');
  const wait = job.status === 'running' ? jobWaitSummary(items, now) : null;
  const p = useMemo(() => albumProgress(job.status, items), [job.status, items]);
  const rate = useJobRate(job, items);
  const speed = [rate.avg, rate.left].filter(Boolean).join(' · ');
  const resolving = p.total === 0;
  // A run that failed, was cancelled or put nothing on disk drops its percent: 100% would read as done.
  const short = isTerminal(job.status) && (job.status !== 'completed' || (p.total > 0 && p.onDisk === 0));
  const counts = useMemo(() => {
    const out = {};
    for (const it of items) if (OUTCOME_WORDS[it.status]) out[it.status] = (out[it.status] || 0) + 1;
    return out;
  }, [items]);
  const extra = Object.keys(OUTCOME_WORDS)
    .filter((k) => k !== 'completed' && counts[k])
    .map((k) => `${counts[k]} ${k === 'cancelled' && isPausedRun(job) ? 'paused' : OUTCOME_WORDS[k]}`);
  const text = resolving
    ? 'Resolving tracks'
    : short
      ? [`${p.onDisk} of ${p.total} tracks on disk`, ...extra].join(', ')
      : [`${p.onDisk} of ${p.total} tracks finished`, ...extra, `${p.percent}% overall`].join(', ');
  const failed = p.failed ? ` · ${p.failed} failed` : '';
  return html`<div class="abar-wrap">
    <div
      class=${resolving && !isTerminal(job.status) ? 'abar is-indeterminate' : 'abar'}
      role="progressbar"
      aria-label="Album progress"
      aria-valuemin="0"
      aria-valuemax="100"
      aria-valuenow=${resolving || short ? undefined : p.percent}
      aria-valuetext=${text}
      data-ticks=${p.ticks ? '' : undefined}
      style=${{ '--n': String(p.ticks || 1) }}
    >
      <span class="abar-live" style=${{ '--w': String(p.live) }}></span>
      <span class="abar-done">
        ${p.runs.map((r, i) => html`<span key=${i} class="abar-run" data-state=${r.state} data-role=${r.role} style=${{ '--w': String(r.share) }}></span>`)}
      </span>
    </div>
    <div class="abar-caption num" aria-hidden="true">
      <span class="abar-count">${resolving ? 'Resolving' : `${p.onDisk} / ${p.total}${failed}`}${wait ? html`<span class="abar-wait" title=${wait.detail}>${wait.text}</span>` : speed ? html`<span class="abar-rate" title=${speed}>${speed}</span>` : null}</span>
      <span class="abar-pct">${resolving || short || p.total === 1 || job.status === 'queued' ? '' : `${p.percent}%`}</span>
    </div>
  </div>`;
}

export const TrackRow = memo(function TrackRow({ item: it, albumArtist, mode, parentArt, keepStatus, paused, now }) {
  const v = paused && it.status === 'cancelled' ? { icon: 'pause', role: 'neutral', label: 'Paused' } : itemStatusView(it, now);
  const t = trackView(it, albumArtist, mode, keepStatus);
  const dmg = it.status === 'completed' ? alacDamageView(it.alac_damage, it.sample_rate) : null;
  const fb = it.status === 'completed' ? codecFallbackView(it.codec_fallback) : null;
  const waitNote = v.wait ? v.wait.text : '';
  const note = waitNote || ((it.status === 'failed' && it.error) || (paused && it.status === 'cancelled') ? '' : trackNote(it, v.label));
  const noteTitle = v.wait ? v.wait.detail : note;
  const pct = it.file_size > 0 ? '' : stagePercent(it);
  const hasNoteRow = Boolean((it.status === 'failed' && it.error) || dmg || fb);
  return html`<li class="track" data-row tabindex="-1" data-status=${it.status} data-detail=${t.status ? '' : undefined} data-warn=${dmg || fb || v.wait ? '' : undefined}>
    <span class="track-index num">${it.index}</span>
    <${TrackIdentity} title=${it.title} artist=${t.artist} video=${it.kind === 'music-video'} still=${videoStill(it, parentArt)} />
    <span class="track-codec">${t.codec ? html`<${Chip} title=${codecMeaning(it) || undefined}>${t.codec}</${Chip}>` : null}</span>
    <span class="track-len num">${trackLength(it.duration_ms)}</span>
    <span class="track-size num">${it.file_size > 0 ? bytes(it.file_size) : pct ? html`<span class="track-pct">${pct}</span>` : ''}</span>
    ${t.status
      ? html`<span class="track-stages"><${StageTrack} item=${it} /></span>
          <span class="track-status">
            <${StatusText} view=${v} />
            ${v.retry ? html`<span class="badge" data-role="warning"><${Icon} name="rotate" size="sm" /><span class="badge-label">${v.retry}</span></span>` : null}
            ${note ? html`<span class="track-note" data-role=${v.wait ? 'warning' : undefined} title=${noteTitle}>${note}</span>` : null}
          </span>`
      : null}
    ${hasNoteRow
      ? html`<div class="track-notes">
          ${it.status === 'failed' && it.error ? html`<p class="track-error" title=${it.error}>${errorSummary(it.error)}</p>` : null}
          ${dmg ? html`<p class="track-warn"><${Icon} name="triangle-alert" size="sm" /><span>${dmg.detail}</span></p>` : null}
          ${fb
            ? fb.isDowngrade
              ? html`<p class="track-warn"><${Icon} name="triangle-alert" size="sm" /><span>${fb.detail}</span></p>`
              : html`<p class="track-fallback-info"><${Icon} name="info" size="sm" /><span>${fb.detail}</span></p>`
            : null}
        </div>`
      : null}
  </li>`;
});

/** `paused`: the run ended because its record was paused, so its stopped tracks read Paused. */
export function TrackList({ items, albumArtist, parentArt, keepStatus, paused = false }) {
  const hasWait = useMemo(() => Array.isArray(items) && items.some(isWaitingItem), [items]);
  const now = useWaitClock(hasWait);
  const mode = useMemo(() => albumCodec(items), [items]);
  return html`<ol class="tracks">
    ${items.map(
      (it) => html`<${TrackRow}
        key=${it.id}
        item=${it}
        albumArtist=${albumArtist}
        mode=${mode}
        parentArt=${parentArt}
        keepStatus=${keepStatus}
        paused=${paused}
        now=${isWaitingItem(it) ? now : 0}
      />`,
    )}
  </ol>`;
}

export function TrackIdentity({ title, artist, video, still }) {
  const sub = [artist, video ? 'MV' : ''].filter(Boolean).join(' · ');
  return html`<span class=${still ? 'track-main has-still' : 'track-main'}>
    ${still ? html`<${Artwork} url=${still} wide px=${128} widths=${[64, 128, 192]} sizes="64px" className="video-still" />` : null}
    <span class="track-title" dir="auto" title=${title}>${title || html`<span class="muted">Untitled</span>`}</span>
    ${sub ? html`<span class="track-artist" dir="auto">${sub}</span>` : null}
  </span>`;
}
