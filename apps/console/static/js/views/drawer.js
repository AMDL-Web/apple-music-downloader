// Job drawer: one job's header with a summary line, the failure reason,
// actions (Cancel, or Pause for a record's run; Retry, which opens the new
// run; Remove), the tracks, where the files are and a
// closed Details (times, id, Activity, hooks), kept live by the per-job event
// stream and, once that stream has ended, by the overview feed. Parts:
// drawer-detail.js (snapshot and stream), drawer-tracks.js (tracks),
// drawer-info.js (failure notice, files, Details).

import { html, useState, useEffect, useRef, useMemo, useCallback } from '../ui/preact.js';
import { cancelDownload, retryDownload, deleteDownload, deleteRecord } from '../api.js';
import {
  jobTitle,
  jobSubtitle,
  typeLabel,
  artPalette,
  paletteStyle,
  artWidths,
  count,
  safeHttpUrl,
  isUnresolved,
  inputLabel,
} from '../lib/format.js';
import { drawerSummary, codecNote, isNotFound, rowView } from '../lib/jobview.js';
import { jobStatusView, isTerminal, isPausedRun, alacDamageView, fallbackSummary } from '../lib/status.js';
import { jobAllows, actionDone, actionError, retryToast, openRecordLabel } from '../lib/jobactions.js';
import { buildHash, parseHash, recordHash } from '../lib/route.js';
import { artistIdFromUrl } from '../lib/links.js';
import { useDrawerDetail } from './drawer-detail.js';
import { AlbumProgress, TrackList } from './drawer-tracks.js';
import { FailureNotice, FilesSection, DetailsSection } from './drawer-info.js';
import { VideoArt, VideoJob, videoMeta } from './drawer-video.js';
import {
  useApp,
  Artwork,
  Badge,
  Button,
  LinkButton,
  Empty,
  ErrorNote,
  Icon,
  SkeletonRows,
} from '../ui/components.js';
import { ConfirmDialog } from '../ui/dialogs.js';
import { MotionCover } from '../ui/motion.js';

// The header cover: 112 px wide from 640 px up, 88 px on a phone.
const HEAD_ART = artWidths(88, 112);

const FOCUSABLE = 'a[href], button:not([disabled]), summary, input:not([disabled]), select:not([disabled]), textarea, [tabindex]:not([tabindex="-1"])';

export function JobDrawer({ jobId, onClose }) {
  const app = useApp();
  const { detail, error, streamEnded, refetch, reopen, requestHistory, detailRef, jobIdRef } = useDrawerDetail({ jobId, app });
  const panel = useRef(null);

  // Focus moves into the dialog, Tab stays inside it.
  useEffect(() => {
    const el = panel.current;
    if (!el) return undefined;
    const first = Array.from(el.querySelectorAll('[data-autofocus]')).find((n) => n.offsetParent !== null);
    if (first) first.focus();
    const onKey = (e) => {
      if (e.key !== 'Tab') return;
      const nodes = Array.from(el.querySelectorAll(FOCUSABLE)).filter((n) => n.offsetParent !== null);
      if (nodes.length === 0) return;
      const firstNode = nodes[0];
      const last = nodes[nodes.length - 1];
      if (e.shiftKey && document.activeElement === firstNode) {
        e.preventDefault();
        last.focus();
      } else if (!e.shiftKey && document.activeElement === last) {
        e.preventDefault();
        firstNode.focus();
      }
    };
    el.addEventListener('keydown', onKey);
    return () => el.removeEventListener('keydown', onKey);
  }, [jobId]);

  // Remove asks first (the dialog sits beside the panel, outside its Tab
  // trap); on success the drawer closes and the feed's download_deleted
  // takes the row out of every list.
  const [deleting, setDeleting] = useState(null);
  useEffect(() => setDeleting(null), [jobId]);
  const confirmDelete = async () => {
    const id = jobId;
    const job = detailRef.current && detailRef.current.job;
    const title = jobTitle(job);
    setDeleting('busy');
    try {
      // A record's run is that record's row: the record goes with its runs.
      if (job && job.resource) await deleteRecord(job.resource.kind, job.resource.id);
      else await deleteDownload(id);
      app.toast({ message: `Removed ${title}`, role: 'success' });
    } catch (e) {
      if (!actionDone('delete', e)) {
        if (jobIdRef.current === id) setDeleting(null);
        app.toast({ message: actionError('delete', e), role: 'danger' });
        return;
      }
      app.toast({ message: `${title} was already removed` });
    }
    if (jobIdRef.current === id) {
      setDeleting(null);
      onClose();
    }
  };

  const job = detail && detail.job;
  // The job shown is the previous one until jobId's snapshot arrives.
  const stale = Boolean(job && job.id !== jobId);
  // A 404 after the job was on screen means it was deleted; a 404 for a job
  // never loaded (a typo in the link, a job gone before the page opened)
  // says only that no download has this id.
  const gone = Boolean((detail && !stale && detail.deleted) || (error && error.status === 404));
  const deleted = gone && Boolean(job) && !stale;
  const missing = gone && (!job || stale);
  // Deleted elsewhere while the confirm asked: the question is gone, and
  // focus, which was in it, goes to the drawer's Close.
  useEffect(() => {
    if (!gone) return;
    setDeleting((d) => (d === 'ask' ? null : d));
    const active = document.activeElement;
    const close = panel.current && panel.current.querySelector('.drawer-close');
    if (close && (!active || active === document.body)) close.focus({ preventScroll: true });
  }, [gone]);

  const handleChanged = useCallback(() => reopen(true), [reopen]);
  const handleDelete = useCallback(() => setDeleting('ask'), []);

  return html`<div class="drawer-host">
    <div class="scrim" onClick=${onClose}></div>
    <aside
      class="drawer"
      role="dialog"
      aria-modal="true"
      aria-labelledby="drawer-title"
      ref=${panel}
    >
      <div class="drawer-bar">
        <${Button} variant="ghost" icon="x" className="drawer-close" aria-label="Close" onClick=${onClose} data-autofocus />
        <${Button} variant="ghost" icon="chevron-left" className="drawer-back" aria-label="Back" onClick=${onClose} data-autofocus>Back</${Button}>
      </div>
      <div class="drawer-scroll">
        ${missing
          ? html`<h2 id="drawer-title" class="sr-only">Download not found</h2>
              <${Empty} icon="circle-slash" title="No download with this id" />`
          : deleted
          ? html`<h2 id="drawer-title" class="sr-only">Job deleted</h2><${Empty} icon="circle-slash" title="This job was deleted" />`
          : (!job || stale) && error
            ? html`<${ErrorNote} title="Couldn't load this job" error=${error} onRetry=${refetch} />`
            : !job
              ? html`<h2 id="drawer-title" class="sr-only">Loading job</h2><${SkeletonRows} n=${8} kind="track" />`
              : html`<${DrawerBody}
                  key=${job.id}
                  detail=${detail}
                  stale=${stale}
                  streamEnded=${streamEnded}
                  onChanged=${handleChanged}
                  onDelete=${handleDelete}
                  onDetailsOpen=${requestHistory}
                  app=${app}
                />`}
      </div>
    </aside>
    ${deleting && job && !gone
      ? html`<${ConfirmDialog}
          title=${job.resource ? 'Remove from amdl?' : 'Remove this job?'}
          confirmLabel=${job.resource ? 'Remove' : 'Remove job'}
          busyLabel="Removing…"
          danger
          busy=${deleting === 'busy'}
          onConfirm=${confirmDelete}
          onCancel=${() => setDeleting(null)}
        >
          ${job.resource
            ? html`<strong dir="auto">${jobTitle(job)}</strong> leaves amdl with its history. The files stay.`
            : html`<strong dir="auto">${jobTitle(job)}</strong> leaves Activity with its ${count(detail.items.length)}
          ${detail.items.length === 1 ? ' track' : ' tracks'} and event history. Downloaded files stay on disk.`}
        </${ConfirmDialog}>`
      : null}
  </div>`;
}

function DrawerBody({ detail, stale, streamEnded, onChanged, onDelete, onDetailsOpen, app }) {
  const { job, items, hooks, activity } = detail;
  const video = job.type === 'music-video';
  const unresolved = isUnresolved(job);
  // A link that failed before Apple named anything reads as in the queue row
  // ("Link not found", the link under it) and has no type or region to state.
  const lost = unresolved && job.status === 'failed';
  const lostRow = lost ? rowView(job) : null;
  const title = lost ? lostRow.title : unresolved ? inputLabel(job.input) || jobTitle(job) : jobTitle(job);
  const sub = lost ? '' : jobSubtitle(job);
  const palette = artPalette(job);
  const meta = video ? videoMeta(job, items[0]) : lost
    ? ''
    : [typeLabel(job.type), job.release_date ? job.release_date.slice(0, 4) : '', job.genre, job.storefront ? job.storefront.toUpperCase() : '']
        .filter(Boolean)
        .join(' · ');
  const { summary, summaryTitle, hasConfirmedALACDamage, allConfirmedALACUntouched, hasALACPatchedOnly, hasALACRemoteRepaired, fbSummary } = useMemo(() => {
    const nextSummary = video ? '' : drawerSummary(items);
    const note = codecNote(items);
    const nextSummaryTitle = note && note.text ? `${nextSummary}. ${note.label}: ${note.text}` : nextSummary;
    const alacViews = items.map((it) => alacDamageView(it.alac_damage, it.sample_rate)).filter(Boolean);
    const unrepairedViews = alacViews.filter((v) => !v.remoteRepaired);
    const confirmedALACViews = unrepairedViews.filter((v) => v.confirmedEscape);
    const confirmedDamage = confirmedALACViews.length > 0;
    const allUntouched = confirmedDamage && confirmedALACViews.every((v) => v.untouched);
    const patchedOnly = !confirmedDamage && unrepairedViews.length > 0;
    const remoteRepaired = !confirmedDamage && !patchedOnly && alacViews.some((v) => v.remoteRepaired);
    const fallback = fallbackSummary(items.filter((it) => it.status === 'completed').map((it) => it.codec_fallback));
    return {
      summary: nextSummary,
      summaryTitle: nextSummaryTitle,
      hasConfirmedALACDamage: confirmedDamage,
      allConfirmedALACUntouched: allUntouched,
      hasALACPatchedOnly: patchedOnly,
      hasALACRemoteRepaired: remoteRepaired,
      fbSummary: fallback,
    };
  }, [items, video]);
  const statusView = useMemo(() => jobStatusView(job, items), [job, items]);
  const live = !isTerminal(job.status) && !streamEnded;
  // Once this drawer has shown the job live, finished tracks keep their stage
  // row, so the list does not shrink under the reader as each one completes.
  const seenLive = useRef({ id: '', on: false });
  if (seenLive.current.id !== job.id) seenLive.current = { id: job.id, on: false };
  if (live) seenLive.current.on = true;
  // A finished job with no tracks (a link that never resolved) has nothing to list.
  const tracks = items.length > 0 || !isTerminal(job.status);
  const actions = html`<${Actions} job=${job} app=${app} onChanged=${onChanged} onDelete=${onDelete} />`;
  return html`<div class="drawer-body" data-stale=${stale ? '' : undefined} inert=${stale || undefined} aria-busy=${stale ? 'true' : undefined}>
    <header class=${video ? 'drawer-head video-head' : 'drawer-head'} style=${paletteStyle(palette)}>
      ${video ? html`<${VideoArt} url=${job.artwork_url || items[0]?.artwork_url} bg=${palette?.bg} />`
        : html`<${Artwork} url=${job.artwork_url} bg=${palette && palette.bg} px=${240} widths=${HEAD_ART} sizes="(max-width: 639px) 88px, 112px" className="art-64" eager>
        ${job.motion_artwork_url ? html`<${MotionCover} job=${job} size=${112} />` : null}
      </${Artwork}>`}
      <div class="drawer-head-text">
        <h2 id="drawer-title" class=${unresolved && !lost ? 'drawer-title is-unresolved' : 'drawer-title'} dir="auto">${title}</h2>
        ${lost && lostRow.sub ? html`<p class="drawer-meta drawer-input" dir="auto">${lostRow.sub}</p>` : null}
        ${sub
          ? artistIdFromUrl(job.artist_url)
            ? html`<a class="drawer-artist" href=${buildHash('new', { artist: artistIdFromUrl(job.artist_url) })} title=${`Open ${sub}`} dir="auto">${sub}</a>`
            : safeHttpUrl(job.artist_url)
              ? html`<a class="drawer-artist" href=${safeHttpUrl(job.artist_url)} target="_blank" rel="noopener noreferrer" dir="auto">${sub}</a>`
              : html`<p class="drawer-artist" dir="auto">${sub}</p>`
          : null}
        ${meta ? html`<p class="drawer-meta">${meta}</p>` : null}
        ${summary ? html`<p class="drawer-meta drawer-summary" title=${summaryTitle}>${summary}</p>` : null}
        <div class="drawer-badges">
          <${Badge} view=${statusView} />
          ${hasConfirmedALACDamage
            ? html`<span class="badge" data-role="warning" title=${allConfirmedALACUntouched ? 'Apple Music server-side ALAC escape-frame tail damage detected; kept untouched as configured (not bit-perfect lossless)' : 'Apple Music server-side ALAC escape-frame tail damage detected (not bit-perfect lossless)'}><${Icon} name="triangle-alert" size="sm" /><span class="badge-label">ALAC source damaged</span></span>`
            : hasALACPatchedOnly
              ? html`<span class="badge" data-role="warning" title="Missing ALAC END terminators were patched for decodability (source escape-frame damage unconfirmed)"><${Icon} name="triangle-alert" size="sm" /><span class="badge-label">ALAC patched</span></span>`
              : hasALACRemoteRepaired
                ? html`<span class="badge" data-role="success" title="Upstream ALAC escape-frame tail damage verified via v2 proof_sha256 and restored losslessly"><${Icon} name="circle-check" size="sm" /><span class="badge-label">ALAC repaired</span></span>`
                : null}
          ${fbSummary
            ? html`<span class="badge" data-role=${fbSummary.role} title=${fbSummary.title}><${Icon} name=${fbSummary.isDowngrade ? 'triangle-alert' : 'info'} size="sm" /><span class="badge-label">${fbSummary.badge}</span></span>`
            : null}
          ${live ? html`<span class="live-tag"><span class="pulse-static" aria-hidden="true"></span>Live</span>` : null}
        </div>
      </div>
    </header>

    ${!video && job.status === 'failed' && job.error ? html`<${FailureNotice} error=${job.error} />` : null}
    ${fbSummary && fbSummary.isDowngrade
      ? html`<div class="notice" data-role="warning"><${Icon} name="triangle-alert" /><div class="notice-body">${fbSummary.banner}</div></div>`
      : null}

    ${video ? html`<${VideoJob} detail=${detail}>${actions}</${VideoJob}>` : actions}

    ${tracks && !video
      ? html`<section class="drawer-section" aria-labelledby="tracks-title">
          <div class="section-head">
            <h3 id="tracks-title" class="section-title">Tracks</h3>
          </div>
          <${AlbumProgress} job=${job} items=${items} />
          ${items.length === 0
            ? html`<${Empty} icon="list" title="No tracks resolved yet" />`
            : html`<${TrackList} items=${items} albumArtist=${job.artist_name || ''} parentArt=${job.artwork_url} keepStatus=${seenLive.current.on} paused=${isPausedRun(job)} />`}
        </section>`
      : null}

    ${!video && job.status === 'completed' ? html`<${FilesSection} items=${items} />` : null}

    <${DetailsSection} items=${items} job=${job} activity=${activity} hooks=${hooks} onOpen=${onDetailsOpen} />
  </div>`;
}

function Actions({ job, app, onChanged, onDelete }) {
  const [confirming, setConfirming] = useState(false);
  const [busy, setBusy] = useState(false);
  useEffect(() => setConfirming(false), [job.id, job.status]);
  const run = async (action, fn, okMessage) => {
    setBusy(true);
    try {
      const res = await fn(job.id);
      // A retry is a new run: the drawer follows it.
      const next = action === 'retry' && res && res.job && res.job.id !== job.id ? res.job.id : '';
      app.toast({ message: action === 'retry' ? retryToast(res, jobTitle(job)) : okMessage, role: 'success' });
      if (next) {
        const at = parseHash(window.location.hash);
        app.navigate(buildHash(at.page, at.params, next), { replace: true });
      } else onChanged();
    } catch (e) {
      app.toast({ message: actionError(action, e), role: 'danger', offline: e.status === 0 });
    } finally {
      setBusy(false);
      setConfirming(false);
    }
  };
  const canCancel = jobAllows(job, 'cancel');
  // Cancel on a record's run pauses the record (its partial downloads kept).
  const pause = Boolean(job.resource);
  // Apple has nothing at this link: asking again fails the same way, so
  // there is no Retry, as in the lists, and the link stays a quiet one.
  const notFound = job.status === 'failed' && isNotFound(job.error);
  const canRetry = jobAllows(job, 'retry') && !notFound;
  const open = safeHttpUrl(job.input);
  // Two rows in every state: the links that never change, then what this
  // status allows. A job that finishes or is cancelled swaps buttons inside
  // the second row; nothing around them moves.
  return html`<div class="drawer-actions">
    <div class="drawer-actions-row">
      <${LinkButton} href=${buildHash('logs', { job_id: job.id })} icon="file-text" variant="ghost">View logs</${LinkButton}>
      ${job.resource ? html`<${LinkButton} href=${recordHash(job.resource.kind, job.resource.id)} icon="disc" variant="ghost">${openRecordLabel(job)}</${LinkButton}>` : null}
      ${open ? html`<${LinkButton} href=${open} variant="ghost" icon="music" external>Open in Apple Music</${LinkButton}>` : null}
    </div>
    <div class="drawer-actions-row">
      ${canCancel && pause
        ? html`<${Button} variant="secondary" icon="pause" onClick=${() => run('cancel', cancelDownload, 'Paused')} disabled=${busy}>Pause</${Button}>`
        : null}
      ${canCancel && !pause && !confirming
        ? html`<${Button} variant="secondary" icon="circle-slash" onClick=${() => setConfirming(true)} disabled=${busy}>Cancel job</${Button}>`
        : null}
      ${canCancel && !pause && confirming
        ? html`<div class="confirm" role="group" aria-label="Confirm cancel">
            <span>Cancel this job? Finished tracks stay on disk, and Retry queues the rest again.</span>
            <${Button} variant="danger" onClick=${() => run('cancel', cancelDownload, 'Job cancelled')} disabled=${busy}>Cancel job</${Button}>
            <${Button} variant="ghost" onClick=${() => setConfirming(false)}>Keep running</${Button}>
          </div>`
        : null}
      ${canRetry && isPausedRun(job)
        ? html`<${Button} variant="primary" icon="play" onClick=${() => run('retry', retryDownload, 'Resumed')} disabled=${busy}>Resume</${Button}>`
        : null}
      ${canRetry && !isPausedRun(job)
        ? html`<${Button} variant="primary" icon="rotate" onClick=${() => run('retry', retryDownload, 'Job queued again')} disabled=${busy}>Retry</${Button}>`
        : null}
      ${jobAllows(job, 'delete') ? html`<${Button} variant="ghost" icon="trash" className="drawer-delete" onClick=${onDelete} disabled=${busy}>Remove</${Button}>` : null}
    </div>
  </div>`;
}
