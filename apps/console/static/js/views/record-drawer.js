// Record drawer (#/queue/albums/:id, #/queue/playlists/:id): one album or
// playlist record from GET /library/{kind}/{id}. The head (cover, title,
// artist, facts with the tracks the storefront withholds, its qualities, its
// state, with its active run's status, and Paused), the actions (Reset and
// Add quality, which keep their cells, then Resume, or Pause while it has
// something to download, and Download missing last, so it appears without
// moving the others, then Remove from amdl), each track with its state (each
// quality's own state once it has more than one), and its last runs, newest
// first, a run of another quality naming it. Kept fresh by the feed's
// resource_updated, resource_deleted and check_updated; what it changes it
// tells the app at once (recordsChanged), ahead of the feed.

import { CloudUploadDialog } from './cloud-library-dialog.js';
import { useCloudAccounts, useStatus } from '../ui/system-status.js';
import { html, useState, useEffect, useRef } from '../ui/preact.js';
import { createDownload, getRecord, pauseRecord, resumeRecord, resetRecord, repairRecordALAC, deleteRecord, downloadRecord, listDownloads } from '../api.js';
import { alacRepairRemoteActive } from '../lib/settings.js';
import { isCheckFinished } from '../lib/library-actions.js';
import { artPalette, paletteStyle, artWidths, trackLength, count } from '../lib/format.js';
import { recordTitle, recordSub, recordArt, recordPalette, recordView, trackState, slotQuality, audioView, slotStates, hasExtraSlots, extraCodecs, runSlot, recordHasWork, trackCountText, kindWord, commonQuality, resetNote, retryScope, replacementSlots, replacementNote } from '../lib/records.js';
import { slotChoices, CHOICE_LABEL } from '../lib/download-ask.js';
import { alacDamageView, codecFallbackView, fallbackSummary } from '../lib/status.js';
import { buildHash } from '../lib/route.js';
import { artistIdFromUrl } from '../lib/links.js';
import { useApp, Artwork, Badge, JobProgress, Button, Empty, ErrorNote, SkeletonRows, StatusText, Chip, Icon } from '../ui/components.js';
import { ConfirmDialog } from '../ui/dialogs.js';
import { MenuButton } from '../ui/menu.js';
import { JobRow } from './queue-row.js';
import { VideoArt, VideoRecord, videoMeta } from './drawer-video.js';
import { TrackIdentity } from './drawer-tracks.js';
import { videoSlot, videoStill } from '../lib/music-video.js';
import { canExpand } from '../lib/album-coverage.js';
import { recordFailed, wholeAlbumLink } from '../lib/queue-rows.js';
import { RegionTag, useRegions } from './region-tag.js';
import { regionTag } from '../lib/accounts.js';

const HEAD_ART = artWidths(88, 112);
const FOCUSABLE = 'a[href], button:not([disabled]), summary, input:not([disabled]), select:not([disabled]), textarea, [tabindex]:not([tabindex="-1"])';
const REFRESH_MS = 800;
const RUNS = 5;

const RESET_ITEMS = [
  { id: 'audio', label: 'Download again' },
  { id: 'lyrics', label: 'Lyrics again' },
  { id: 'covers', label: 'Covers again' },
  { id: 'all', label: 'Everything again' },
];
const MV_RESET_ITEMS = [{ id: 'audio', label: 'Download again' }];

const singularKind = (kind) => (kind === 'playlists' ? 'playlist' : kind === 'music-videos' ? 'music-video' : 'album');

/** The record and its last runs, read again when the feed says it changed. */
function useRecord(app, kind, id) {
  const [state, setState] = useState({ record: null, runs: [], error: null });
  const [stamp, setStamp] = useState(0);
  const key = `${kind}/${id}`;
  useEffect(() => setState({ record: null, runs: [], error: null }), [key]);
  useEffect(() => {
    let live = true;
    const res = singularKind(kind);
    Promise.allSettled([getRecord(kind, id), listDownloads({ resource_kind: res, resource_id: id, sort: 'created_at', order: 'desc', limit: RUNS })]).then(([r, j]) => {
      if (!live) return;
      setState((s) => ({
        record: r.status === 'fulfilled' ? r.value : s.record,
        error: r.status === 'rejected' ? r.reason : null,
        runs: j.status === 'fulfilled' && j.value && Array.isArray(j.value.downloads) ? j.value.downloads : s.runs,
      }));
    });
    return () => {
      live = false;
    };
  }, [key, stamp, app.epoch]);
  const timer = useRef(null);
  useEffect(() => {
    const res = singularKind(kind);
    const off = app.subscribeFeed((batch) => {
      const mine = batch.some(
        (m) =>
          ((m.type === 'resource_updated' || m.type === 'resource_deleted') && m.resource_kind === res && m.resource_id === id) ||
          (m.type === 'check_updated' && isCheckFinished(m.check)) ||
          (m.type === 'download_upserted' && m.job && m.job.resource && m.job.resource.id === id),
      );
      if (!mine) return;
      // Progress ticks may arrive faster than REFRESH_MS. Keep the first
      // deadline so a steady stream cannot postpone updates until completion.
      if (timer.current === null) {
        timer.current = setTimeout(() => {
          timer.current = null;
          setStamp((n) => n + 1);
        }, REFRESH_MS);
      }
    });
    return () => {
      off();
      clearTimeout(timer.current);
      timer.current = null;
    };
  }, [key]);
  return [state, () => setStamp((n) => n + 1)];
}

export function RecordDrawer({ record: ref, onClose }) {
  const app = useApp();
  const { kind, id } = ref;
  const [{ record, runs, error }, reload] = useRecord(app, kind, id);
  const panel = useRef(null);
  const accounts = useCloudAccounts();
  const [cloud, setCloud] = useState(null);
  const canUpload = accounts.length > 0 && (kind === 'albums' || kind === 'playlists') &&
    record?.id === id && !record.active_job_id && record.tracks_done > 0;

  useEffect(() => {
    const el = panel.current;
    if (!el) return undefined;
    const first = Array.from(el.querySelectorAll('[data-autofocus]')).find((n) => n.offsetParent !== null);
    if (first) first.focus();
    const onKey = (e) => {
      if (e.key !== 'Tab') return;
      const nodes = Array.from(el.querySelectorAll(FOCUSABLE)).filter((n) => n.offsetParent !== null);
      if (nodes.length === 0) return;
      const a = nodes[0];
      const z = nodes[nodes.length - 1];
      if (e.shiftKey && document.activeElement === a) {
        e.preventDefault();
        z.focus();
      } else if (!e.shiftKey && document.activeElement === z) {
        e.preventDefault();
        a.focus();
      }
    };
    el.addEventListener('keydown', onKey);
    return () => el.removeEventListener('keydown', onKey);
  }, [kind, id]);

  const missing = error && error.status === 404;
  return html`<div class="drawer-host">
    <div class="scrim" onClick=${onClose}></div>
    <aside class="drawer record-drawer" role="dialog" aria-modal="true" aria-labelledby="drawer-title" ref=${panel}>
      <div class="drawer-bar">
        <${Button} variant="ghost" icon="x" className="drawer-close" aria-label="Close" onClick=${onClose} data-autofocus />
        <${Button} variant="ghost" icon="chevron-left" className="drawer-back" aria-label="Back" onClick=${onClose} data-autofocus>Back</${Button}>
      </div>
      <div class="drawer-scroll">
        ${missing
          ? html`<h2 id="drawer-title" class="sr-only">Not in the library</h2><${Empty} icon="circle-slash" title=${`No ${kindWord(kind)} with this id in the library`} />`
          : !record && error
            ? html`<${ErrorNote} title="Couldn't load this record" error=${error} onRetry=${reload} />`
            : !record
              ? html`<h2 id="drawer-title" class="sr-only">Loading</h2><${SkeletonRows} n=${8} kind="track" />`
              : html`<${RecordBody} key=${`${kind}/${id}`} upload=${canUpload ? () => setCloud({ kind, id, name: recordTitle(record) }) : null} kind=${kind} record=${record} runs=${runs} reload=${reload} onClose=${onClose} />`}
      </div>
    </aside>
    ${cloud && cloud.kind === kind && cloud.id === id && html`<${CloudUploadDialog} accounts=${accounts} record=${cloud} onClose=${() => setCloud(null)} />`}
  </div>`;
}

function RecordBody({ kind, record, runs, reload, onClose, upload }) {
  const app = useApp();
  const { config: configEntry } = useStatus(['config']);
  const remoteRepairActive = alacRepairRemoteActive(configEntry && configEntry.data && configEntry.data.config);
  const palette = artPalette(recordPalette(record));
  const run = record.active_job_id ? runs.find((j) => j.id === record.active_job_id) : null;
  const { view, flags } = recordView(record, run ? run.status : '');
  const sub = [recordSub(record), kind === 'albums' && 'Album'].filter(Boolean).join(' · ');
  const year = record.release_date ? record.release_date.slice(0, 4) : '';
  // While the accounts serve two regions or more, its region is a tag by its
  // state; the storefront of its last read is said only where it differs.
  const region = regionTag(record.pinned_storefront, useRegions());
  const read = record.storefront_read ? record.storefront_read.toUpperCase() : '';
  const isMV = kind === 'music-videos';
  const kindLabel = kind === 'playlists' ? 'Playlist' : 'Album';
  const meta = isMV ? videoMeta(record) : [kind === 'albums' ? '' : kindLabel, year, record.genre, trackCountText(record), read !== region ? read : ''].filter(Boolean).join(' · ');
  // The quality most tracks have is said once, with the record's other
  // qualities; a track shows a chip only where its main quality differs.
  // With another quality, each track's state names every quality it has.
  const usual = commonQuality(record);
  const multi = hasExtraSlots(record);
  const qualities = [usual, ...extraCodecs(record)].filter(Boolean).join(' · ');
  const [busy, setBusy] = useState('');
  const [ask, setAsk] = useState(null);
  const active = Boolean(record.active_job_id);
  const tracks = Array.isArray(record.tracks) ? record.tracks : [];
  const name = recordTitle(record);

  const act = async (key, fn, done, onStart) => {
    setBusy(key);
    if (onStart) app.toast(typeof onStart === 'string' ? { message: onStart, role: 'info' } : onStart);
    try {
      const out = await fn();
      if (out && out.job && out.job.id && app.watchJobs) app.watchJobs([out.job.id]);
      if (done) {
        const res = typeof done === 'function' ? done(out) : done;
        if (res && typeof res === 'object') app.toast(res);
        else if (res) app.toast({ message: res, role: 'success' });
      }
      reload();
      if (app.recordsChanged) app.recordsChanged();
      return true;
    } catch (e) {
      app.toast({ message: `Couldn't do that: ${(e && e.message) || 'the request failed'}`, role: 'danger' });
      return false;
    } finally {
      setBusy('');
    }
  };
  const reset = (scope) => act(`reset-${scope.what}`, () => resetRecord(kind, record.id, scope), (out) => resetNote(out, record, `Downloading “${name}” again`, scope.what));
  const resetWhat = (what, songs) => {
    const scope = songs ? { what, songs } : { what };
    if (what === 'audio' || what === 'all') {
      scope.replace_slots = replacementSlots(record, scope);
      if (!songs) return setAsk(scope);
    }
    return reset(scope);
  };
  const addQuality = (codec) => act(`add-${codec}`, () => downloadRecord(kind, record.id, { codec }), `Adding ${CHOICE_LABEL[codec] || codec} to “${name}”`);
  const repairALAC = () =>
    act(
      'repair-alac',
      () => repairRecordALAC(kind, record.id),
      (out) => {
        const repaired = out && out.repaired ? out.repaired : 0;
        const failed = out && out.failed ? out.failed : 0;
        if (repaired > 0 && failed > 0) {
          return { message: `Repaired ${count(repaired)} track(s); ${count(failed)} failed`, role: 'warning' };
        }
        if (repaired > 0) return { message: `Repaired ${count(repaired)} damaged ALAC ${repaired === 1 ? 'track' : 'tracks'} losslessly`, role: 'success' };
        if (failed > 0) {
          const items = Array.isArray(out && out.items) ? out.items : [];
          const bad = items.find((it) => it && (it.error || it.status === 'error'));
          const detail = bad && (bad.error || bad.reason) ? String(bad.error || bad.reason).replace(/^alacrepair:\s*/i, '').trim() : '';
          return {
            message: detail ? `ALAC repair failed: ${detail}` : `ALAC repair failed for ${count(failed)} ${failed === 1 ? 'track' : 'tracks'}`,
            role: 'danger',
          };
        }
        return { message: 'No verified match returned by the remote repair service', role: 'warning' };
      },
      { message: 'Requesting remote lossless ALAC repair…', role: 'info' },
    );
  const remove = async () => {
    setBusy('delete');
    try {
      await deleteRecord(kind, record.id);
      app.toast({ message: `Removed “${name}” from amdl`, role: 'success' });
      if (app.recordsChanged) app.recordsChanged();
      setAsk(null);
      onClose();
    } catch (e) {
      app.toast({ message: `Couldn't remove it: ${(e && e.message) || 'the request failed'}`, role: 'danger' });
      setBusy('');
    }
  };
  const doneTracks = record.tracks_done || 0;
  const allFiles = tracks.flatMap((t) => (Array.isArray(t.files) ? t.files : []));
  const alacViews = allFiles.map((f) => alacDamageView(f.alac_damage, f.sample_rate)).filter(Boolean);
  const unrepairedALACViews = alacViews.filter((v) => !v.remoteRepaired);
  const confirmedALACViews = unrepairedALACViews.filter((v) => v.confirmedEscape);
  const hasConfirmedALACDamage = confirmedALACViews.length > 0;
  const allConfirmedALACUntouched = hasConfirmedALACDamage && confirmedALACViews.every((v) => v.untouched);
  const hasALACPatchedOnly = !hasConfirmedALACDamage && unrepairedALACViews.length > 0;
  const hasALACRemoteRepaired = !hasConfirmedALACDamage && !hasALACPatchedOnly && alacViews.some((v) => v.remoteRepaired);
  const fbSummary = fallbackSummary(allFiles.map((f) => f.codec_fallback));
  const artistId = kind === 'albums' || isMV ? record.artist_id || artistIdFromUrl(record.artist_url) : '';
  const latest = record.active_job_id || runs[0]?.id;
  const jobId = isMV ? latest || videoSlot(record)?.last_job_id : '';
  const removeButton = html`<${Button} variant="ghost" icon="trash" className="drawer-delete" disabled=${Boolean(busy) || active} title=${active ? 'Pause it first' : undefined} onClick=${() => setAsk({ what: 'delete' })}>Remove from amdl</${Button}>`;
  const toggle = record.paused && record.state !== 'complete'
    ? html`<${Button} variant="primary" icon="play" disabled=${Boolean(busy)} onClick=${() => act('resume', () => resumeRecord(kind, record.id), 'Resumed')}>Resume</${Button}>`
    : recordHasWork(record)
      ? html`<${Button} icon="pause" disabled=${Boolean(busy)} onClick=${() => act('pause', () => pauseRecord(kind, record.id), 'Paused')}>Pause</${Button}>`
      : null;
  return html`<div class="drawer-body">
    <header class=${isMV ? 'drawer-head video-head' : 'drawer-head'} style=${paletteStyle(palette)}>
      ${isMV ? html`<${VideoArt} url=${recordArt(record)} bg=${palette?.bg} />`
        : html`<${Artwork} url=${recordArt(record)} bg=${palette && palette.bg} px=${240} widths=${HEAD_ART} sizes="(max-width: 639px) 88px, 112px" className="art-64" eager />`}
      <div class="drawer-head-text">
        <h2 id="drawer-title" class=${record.name ? 'drawer-title' : 'drawer-title is-unresolved'} dir="auto">${name}</h2>
        ${sub
          ? artistId
            ? html`<a class="drawer-artist" href=${buildHash('new', { artist: artistId })} title=${`Open ${sub}`} dir="auto">${sub}</a>`
            : html`<p class="drawer-artist" dir="auto">${sub}</p>`
          : null}
        ${meta ? html`<p class="drawer-meta">${meta}</p>` : null}
        ${!isMV && qualities ? html`<p class="drawer-meta drawer-summary">${qualities}</p>` : null}
        <div class="drawer-badges">
          <${RegionTag} region=${region} />
          <${Badge} view=${view} />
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
          ${flags.map((f) => html`<span key=${f.key} class="badge record-flag" data-flag=${f.key}><span class="badge-label">${f.label}</span></span>`)}
        </div>
      </div>
    </header>
    ${kind === 'albums' && (run || canExpand(record))
      ? html`<${JobProgress} job=${{ ...run, type: 'album', album_progress: run?.album_progress || record }} />`
      : null}

    ${fbSummary && fbSummary.isDowngrade
      ? html`<div class="notice" data-role="warning"><${Icon} name="triangle-alert" /><div class="notice-body">${fbSummary.banner}</div></div>`
      : null}

    ${isMV ? html`<${VideoRecord} jobId=${jobId} record=${record}>
      <div class="drawer-actions">
        <div class="drawer-actions-row">
          ${!active && !doneTracks && recordFailed(record)
            ? html`<${Button} variant="primary" icon="rotate" disabled=${Boolean(busy)} onClick=${() => reset(retryScope(kind, record))}>Retry</${Button}>`
            : !active && doneTracks
              ? html`<${Button} icon="rotate" disabled=${Boolean(busy)} onClick=${() => resetWhat('audio')}>Download again</${Button}>`
              : toggle}
          ${removeButton}
        </div>
        ${jobId ? html`<div class="drawer-actions-row">
          <a class="btn btn-ghost" href=${buildHash('logs', { job_id: jobId })}><${Icon} name="file-text" />View logs</a>
          <a class="btn btn-ghost" href=${buildHash('queue', {}, jobId)}><${Icon} name="chevron-right" />Run details</a>
        </div>` : null}
      </div>
    </${VideoRecord}>` : html`<div class="drawer-actions">
      <div class="drawer-actions-row">
        <${MenuButton} className="record-reset" text="Reset" icon="rotate" label="Reset" title=${active ? 'Pause it first' : undefined} heading=${name} disabled=${Boolean(busy) || active} items=${RESET_ITEMS} onChoose=${resetWhat} />
        <${MenuButton}
              className="record-add"
              text="Add quality"
              icon="plus"
              label="Add quality"
              title=${active ? 'Pause it first' : undefined}
              heading="Add quality"
              disabled=${Boolean(busy) || active || !doneTracks}
              items=${slotChoices([]).map((c) => ({ id: c, label: CHOICE_LABEL[c] || c }))}
              onChoose=${addQuality}
            />
        ${toggle}
        ${kind === 'albums' && canExpand(record)
          ? html`<${Button} icon="download" disabled=${Boolean(busy)} onClick=${() => act('remaining', () => createDownload({ urls: [wholeAlbumLink(record, app.defaultStorefront)] }), 'Album added')}>Download remaining tracks</${Button}>`
          : null}
        ${record.tracks_missing
          ? html`<${Button} icon="download" className="record-missing" disabled=${Boolean(busy) || active} title=${active ? 'Pause it first' : undefined} onClick=${() => act('missing', () => resetRecord(kind, record.id, { what: 'audio', states: ['missing'] }), (out) => resetNote(out, record, `Downloading ${count(record.tracks_missing)} missing`))}>Download missing</${Button}>`
          : null}
      </div>
      <div class="drawer-actions-row">
        ${remoteRepairActive && hasConfirmedALACDamage
          ? html`<${Button}
              icon="zap"
              room=${['Repair ALAC', 'Repairing…']}
              disabled=${Boolean(busy) || active}
              title=${active ? 'Pause it first' : 'Restore damaged ALAC frames losslessly via the remote repair service'}
              onClick=${repairALAC}
            >${busy === 'repair-alac' ? 'Repairing…' : 'Repair ALAC'}</${Button}>`
          : null}
        ${upload && html`<${Button} icon="upload" disabled=${Boolean(busy)} onClick=${upload}>Upload to cloud</${Button}>`}
        ${removeButton}
      </div>
    </div>

    <section class="drawer-section" aria-labelledby="tracks-title">
      <div class="section-head"><h3 id="tracks-title" class="section-title">Tracks</h3></div>
      ${tracks.length === 0
        ? html`<${Empty} icon="list" title=${record.resolved_at ? 'No tracks' : 'Not read yet'} />`
        : html`<${RecordTracks} record=${record} usual=${usual} multi=${multi} disabled=${Boolean(busy) || active} resetWhat=${resetWhat} />`}
    </section>`}

    ${runs.length > (isMV ? 1 : 0)
      ? html`<section class="drawer-section" aria-labelledby="runs-title">
          <div class="section-head"><h3 id="runs-title" class="section-title">${isMV ? 'Earlier runs' : 'Runs'}</h3></div>
          <ul class="job-list record-runs">
            ${runs.filter((j) => j.id !== jobId).map((j) => html`<li key=${j.id} class="job-item"><${JobRow} job=${j} record=${record} href=${buildHash('queue', {}, j.id)} also=${runSlot(record, j.id)} /></li>`)}
          </ul>
        </section>`
      : null}

    ${ask && ask.what === 'delete'
      ? html`<${ConfirmDialog}
          title=${`Remove “${name}” from amdl?`}
          confirmLabel="Remove"
          busyLabel="Removing…"
          danger
          busy=${busy === 'delete'}
          onConfirm=${remove}
          onCancel=${() => setAsk(null)}
        >The files stay.</${ConfirmDialog}>`
      : null}
    ${ask && (ask.what === 'audio' || ask.what === 'all')
      ? html`<${ConfirmDialog}
          title=${`Download “${name}” again?`}
          confirmLabel="Download again"
          busyLabel="Queueing…"
          busy=${busy.startsWith('reset')}
          onConfirm=${() => reset(ask).then(() => setAsk(null))}
          onCancel=${() => setAsk(null)}
        >${isMV ? 'Replaces the downloaded file.' : replacementNote(ask.replace_slots.length)}</${ConfirmDialog}>`
      : null}
  </div>`;
}

function RecordTracks({ record, usual, multi, disabled, resetWhat }) {
  const parentArt = recordArt(record);
  return html`<ol class="rtracks">
    ${record.tracks.map((t, i) => html`<${RecordTrack} key=${t.song_id} t=${t} n=${t.position || t.song_number || i + 1} artist=${record.artist_name} still=${videoStill(t, parentArt)} usual=${usual} multi=${multi} disabled=${disabled} onReset=${(what) => resetWhat(what, [t.song_id])} />`)}
  </ol>`;
}

const TRACK_ITEMS = [
  { id: 'audio', label: 'Download again' },
  { id: 'lyrics', label: 'Lyrics again' },
];

/**
 * One track: number, title, its main quality as a chip where it differs
 * from the record's, its state, a menu to reset it. In a record with more
 * than one quality (`multi`) the state names each quality with its own
 * state ("✓ ALAC ◌ AAC"), so one still waiting never reads as downloaded.
 */
function RecordTrack({ t, n, artist, still, usual, multi, disabled, onReset }) {
  const s = trackState(t);
  const slots = s.main && slotQuality(s.main) !== usual ? [s.main] : [];
  const each = multi && t.wanted && t.availability !== 'unavailable' ? slotStates(t) : [];
  const done = s.main && s.main.audio_state === 'done';
  const damagedSlot = (s.main && alacDamageView(s.main.alac_damage, s.main.sample_rate) ? s.main : null) || s.extra.find((f) => Boolean(alacDamageView(f.alac_damage, f.sample_rate))) || null;
  const dmg = damagedSlot ? alacDamageView(damagedSlot.alac_damage, damagedSlot.sample_rate) : null;
  const fallbackSlot =
    (s.main && codecFallbackView(s.main.codec_fallback) ? s.main : null) ||
    s.extra.find((f) => Boolean(codecFallbackView(f.codec_fallback))) ||
    null;
  const fb = fallbackSlot ? codecFallbackView(fallbackSlot.codec_fallback) : null;
  return html`<li class="rtrack" data-row tabindex="-1" data-state=${s.main ? s.main.audio_state : 'none'} data-wanted=${t.wanted ? undefined : 'false'}>
    <span class="track-index num">${n}</span>
    <${TrackIdentity} title=${t.name} artist=${t.artist_name !== artist ? t.artist_name : ''} video=${t.kind === 'music-video'} still=${still} />
    <span class="rtrack-slots">
      ${slots.map((f) => {
        const q = slotQuality(f);
        const v = audioView(f.audio_state);
        return q ? html`<span key=${f.slot} class="rtrack-slot" data-slot=${f.slot} data-state=${f.audio_state} title=${`${q}: ${v.label}`}><${Chip}>${q}</${Chip}></span>` : null;
      })}
    </span>
    <span class="rtrack-len num">${trackLength(t.duration_ms)}</span>
    <span class="rtrack-state">
      ${each.length
        ? html`<span class="rtrack-each">${each.map((e) => html`<span key=${e.key} class="status-text" data-role=${e.view.role} title=${e.label}><${Icon} name=${e.view.icon} size="sm" /><span aria-hidden="true">${e.codec}</span><span class="sr-only">${e.label}</span></span>`)}</span>`
        : html`<${StatusText} view=${s.view} />`}
    </span>
    <span class="rtrack-menu">
      ${done || (s.main && ['failed', 'given_up', 'missing'].includes(s.main.audio_state))
        ? html`<${MenuButton} className="rtrack-btn" size="sm" label=${`Actions for ${t.name}`} title=${disabled ? 'Pause it first' : 'More actions'} heading=${t.name} disabled=${disabled} items=${t.kind === 'music-video' ? MV_RESET_ITEMS : TRACK_ITEMS} onChoose=${onReset} />`
        : null}
    </span>
    ${s.note || dmg || fb
      ? html`<div class="rtrack-notes">
          ${s.note ? html`<p class="track-error">${s.note}</p>` : null}
          ${dmg ? html`<p class="track-warn"><${Icon} name="triangle-alert" size="sm" /><span>${dmg.detail}</span></p>` : null}
          ${fb
            ? fb.isDowngrade
              ? html`<p class="track-warn"><${Icon} name="triangle-alert" size="sm" /><span>${fb.detail}</span></p>`
              : html`<p class="track-fallback-info"><${Icon} name="info" size="sm" /><span>${fb.detail}</span></p>`
            : null}
        </div>`
      : null}
  </li>`;
}
