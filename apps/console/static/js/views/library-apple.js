// Library › Apple Music: the cached account library (GET
// /apple-library/{kind}): albums, songs, playlists, artists and music videos,
// a search, Sync now with the last sync, Load more. An album, catalog playlist
// or music video amdl has a record of is marked and opens it; any other item
// with a catalog link has Add (POST /downloads). A playlist without a catalog
// link (Favourite Songs, an unshared own playlist) opens its tracks, each added
// on its own. An artist opens its albums in New download.

import { CloudUploadDialog, CloudTracksDialog, CloudTransferDialog, CloudActivityStrip } from './cloud-library-dialog.js';
import { eligibleCloudTargets } from '../lib/cloud-library.js';
import { useCloudAccounts } from '../ui/system-status.js';
import { html, useState, useEffect, useRef } from '../ui/preact.js';
import { useMountedRef } from '../ui/hooks.js';
import { defaultAppleAccount } from '../lib/accounts.js';
import {
  getAppleLibraryStatus,
  syncAppleLibrary,
  downloadAppleLibrary,
  listAppleLibrary,
  listAppleLibraryTracks,
  listAlbumRecords,
  listPlaylistRecords,
  listMusicVideoRecords,
  createDownload,
} from '../api.js';
import { appleBulkButtonLabel, appleBulkTitle, appleKindCount, appleBulkToast } from '../lib/library-actions.js';
import { recordHash, buildHash, settingsHash } from '../lib/route.js';
import { count, trackLength } from '../lib/format.js';
import { resultView } from '../lib/submit.js';
import { useApp, Icon, ErrorNote, SkeletonJobRows, Button, Empty, Notice, Artwork, RelTime } from '../ui/components.js';
import { Dialog } from '../ui/dialogs.js';

const PAGE = 50;
const MARK_PAGES = 10;
const REFRESH_MS = 1500;
const SYNC_POLL_MS = 2000;

/** The ids of every album, playlist and music-video record, to mark the items amdl has. */
function useRecordIds(app) {
  const [ids, setIds] = useState(() => new Set());
  const [stamp, setStamp] = useState(0);
  useEffect(() => {
    let live = true;
    const all = async (list) => {
      const first = await list({ limit: 500, offset: 0 });
      const out = first.items.map((x) => x.id);
      if (out.length >= first.total) return out;
      const pages = Math.min(MARK_PAGES, Math.ceil(first.total / 500));
      for (let base = 1; base < pages; base += 4) {
        const batch = [];
        for (let p = base; p < Math.min(pages, base + 4); p++) batch.push(list({ limit: 500, offset: p * 500 }));
        const results = await Promise.all(batch);
        for (const r of results) out.push(...r.items.map((x) => x.id));
        if (out.length >= first.total) break;
      }
      return out;
    };
    Promise.allSettled([all(listAlbumRecords), all(listPlaylistRecords), all(listMusicVideoRecords)]).then(([a, p, v]) => {
      if (!live) return;
      setIds(new Set([
        ...(a.status === 'fulfilled' ? a.value : []),
        ...(p.status === 'fulfilled' ? p.value : []),
        ...(v.status === 'fulfilled' ? v.value : []),
      ]));
    });
    return () => {
      live = false;
    };
  }, [stamp, app.epoch, app.recordsStamp]);
  const timer = useRef(null);
  useEffect(() => {
    const off = app.subscribeFeed((batch) => {
      let fallback = false;
      const toAdd = [];
      const toDelete = [];
      for (const m of batch) {
        if (m.type === 'resource_updated') {
          const id = (m.resource && m.resource.id) || m.resource_id;
          if (id) toAdd.push(id);
          else fallback = true;
        } else if (m.type === 'resource_deleted') {
          if (m.resource_id) toDelete.push(m.resource_id);
          else fallback = true;
        }
      }
      if (toAdd.length > 0 || toDelete.length > 0) {
        setIds((prev) => {
          let next = null;
          for (const id of toAdd) {
            if (!(next || prev).has(id)) {
              next = next || new Set(prev);
              next.add(id);
            }
          }
          for (const id of toDelete) {
            if ((next || prev).has(id)) {
              next = next || new Set(prev);
              next.delete(id);
            }
          }
          return next || prev;
        });
      }
      if (!fallback) return;
      clearTimeout(timer.current);
      timer.current = setTimeout(() => setStamp((n) => n + 1), REFRESH_MS);
    });
    return () => {
      off();
      clearTimeout(timer.current);
    };
  }, []);
  const markId = (id) => {
    if (!id) {
      setStamp((n) => n + 1);
      return;
    }
    setIds((prev) => {
      if (prev.has(id)) return prev;
      const next = new Set(prev);
      next.add(id);
      return next;
    });
  };
  return [ids, markId];
}

/** The default account's sync status, polled while a sync runs. */
export function useAppleStatus(app) {
  const [status, setStatus] = useState({ data: null, error: null });
  const [stamp, setStamp] = useState(0);
  useEffect(() => {
    let live = true;
    getAppleLibraryStatus().then(
      (data) => live && setStatus({ data: defaultAppleAccount(data), error: null }),
      (error) => live && setStatus((s) => ({ data: s.data, error })),
    );
    return () => {
      live = false;
    };
  }, [stamp, app.epoch]);
  const running = Boolean(status.data && status.data.state === 'running');
  useEffect(() => {
    if (!running) return undefined;
    const t = setTimeout(() => setStamp((n) => n + 1), SYNC_POLL_MS);
    return () => clearTimeout(t);
  }, [running, stamp]);
  return [status, () => setStamp((n) => n + 1), running];
}

export function AppleLibrary({ filters, status, reloadStatus, syncing }) {
  const app = useApp();
  const offline = Boolean(app.conn && app.conn.state === 'offline');
  const accounts = useCloudAccounts();
  const [cloudModal, setCloudModal] = useState(null);
  const [cloudTrigger, setCloudTrigger] = useState(0);
  const kind = filters.kind;
  const [ids, reloadIds] = useRecordIds(app);
  const key = `${kind}|${filters.q}`;
  const [page, setPage] = useState({ key, items: [], total: 0, loading: true, error: null, more: false, syncedAt: '' });
  const live = useMountedRef();
  const loadCtrl = useRef(null);
  const load = (offset) => {
    loadCtrl.current?.abort();
    const ctrl = new AbortController();
    loadCtrl.current = ctrl;
    const reqKey = key;
    setPage((s) => ({
      ...(s.key === reqKey ? s : { key: reqKey, items: [], total: 0, error: null, syncedAt: '' }),
      loading: offset === 0 && (s.key !== reqKey || s.items.length === 0),
      more: offset > 0,
    }));
    return listAppleLibrary(kind, { limit: PAGE, offset, ...(filters.q ? { q: filters.q } : {}) }, { signal: ctrl.signal }).then(
      (r) => {
        if (ctrl.signal.aborted || !live.current) return;
        setPage((s) => ({
          key: reqKey,
          items: offset && s.key === reqKey ? [...s.items, ...r.items] : r.items,
          total: r.total,
          loading: false,
          error: null,
          more: false,
          syncedAt: r.synced_at || '',
        }));
      },
      (error) => {
        if (ctrl.signal.aborted || !live.current) return;
        setPage((s) => ({ ...(s.key === reqKey ? s : { key: reqKey, items: [], total: 0, syncedAt: '' }), loading: false, error, more: false }));
      },
    );
  };
  const wasSyncing = useRef(syncing);
  useEffect(() => {
    load(0);
    return () => {
      loadCtrl.current?.abort();
    };
  }, [key, app.epoch]);
  useEffect(() => {
    if (wasSyncing.current && !syncing) load(0);
    wasSyncing.current = syncing;
  }, [syncing]);

  const [sent, setSent] = useState(() => new Map());
  const add = async (url, label) => {
    if (offline) return;
    setSent((m) => new Map(m).set(url, { busy: true }));
    let result = null;
    try {
      const r = await createDownload({ urls: [url] });
      result = r.results && r.results[0];
    } catch (e) {
      result = e && e.details && e.details.results ? e.details.results[0] : null;
      if (!result && live.current) app.toast({ message: `Couldn't add “${label}”: ${(e && e.message) || 'the request failed'}`, role: 'danger' });
    }
    if (!live.current) return;
    setSent((m) => new Map(m).set(url, { busy: false, view: result ? resultView(result) : null }));
    if (result && result.job && result.job.id && app.watchJobs) app.watchJobs([result.job.id]);
    const recId = result && result.job && result.job.resource && result.job.resource.id;
    if (recId) reloadIds(recId);
    else if (result) reloadIds();
  };
  const sync = async () => {
    if (offline) return;
    try {
      await syncAppleLibrary();
    } catch (e) {
      if (!(e && e.code === 'apple_library_sync_running') && live.current) app.toast({ message: `Couldn't sync: ${(e && e.message) || 'the request failed'}`, role: 'danger' });
    }
    if (live.current) reloadStatus();
  };
  const [open, setOpen] = useState('');
  const [bulkOpen, setBulkOpen] = useState(false);
  useEffect(() => {
    setOpen('');
    setBulkOpen(false);
  }, [kind]);

  const cur = page.key === key ? page : { key, items: [], total: 0, loading: true, error: null, more: false, syncedAt: '' };
  const st = status.data;
  const unavailable = (st && !st.available) || (cur.error && cur.error.code === 'apple_library_unavailable');
  const last = st && st.last_sync;
  const left = Math.max(0, cur.total - cur.items.length);
  const canBulk = kind !== 'artists' && cur.items.length > 0;
  if (unavailable) {
    return html`<${Notice} role="warning" icon="key" action=${html`<a class="link" href=${settingsHash('account')}>Account settings</a>`}>
      ${st && st.reason === 'disabled' ? 'The Apple Music library is turned off for this account.' : st && st.reason === 'token_refused' ? 'Apple refused the account’s token.' : 'No signed-in account to read the Apple Music library with.'}
    </${Notice}>`;
  }
  return html`<div class="apple-lib">
    <div class="card library-check" data-section="apple-sync">
      <div class="card-body library-check-body">
        <span class="library-check-text">
          <${Icon} name="rotate" />
          <span>${syncing ? 'Syncing…' : last && last.finished_at ? html`Synced <${RelTime} value=${last.finished_at} />${last.ok ? '' : ' · failed'}` : 'Not synced yet'}</span>
        </span>
        <span class="library-check-actions">
          ${accounts.length > 0 && html`<${Button} variant="secondary" size="sm" icon="upload" onClick=${() => setCloudModal({ kind: 'upload' })}>Upload to cloud</${Button}>`}
          ${canBulk
            ? html`<${Button} variant="secondary" size="sm" icon="download" disabled=${offline} onClick=${() => setBulkOpen(true)}>${appleBulkButtonLabel(kind, filters.q)}</${Button}>`
            : null}
          <${Button} size="sm" icon="rotate" room=${syncing ? 'Sync now' : 'Syncing…'} disabled=${syncing || offline} aria-busy=${syncing ? 'true' : undefined} onClick=${sync}>${syncing ? 'Syncing…' : 'Sync now'}</${Button}>
        </span>
      </div>
    </div>
    <${CloudActivityStrip} accounts=${accounts} trigger=${cloudTrigger} />
    ${cloudModal?.kind === 'upload' && html`<${CloudUploadDialog}
      accounts=${accounts} initialId=${st?.account_id} initialFile=${cloudModal.file}
      onStarted=${() => setCloudTrigger((n) => n + 1)}
      onClose=${() => setCloudModal(null)}
    />`}
    ${cloudModal?.kind === 'tracks' && html`<${CloudTracksDialog}
      accounts=${accounts} initialId=${st?.account_id}
      onClose=${() => setCloudModal(null)}
    />`}
    ${cloudModal?.kind === 'transfer' && html`<${CloudTransferDialog}
      accounts=${accounts} source=${cloudModal.source}
      onStarted=${() => setCloudTrigger((n) => n + 1)}
      onClose=${() => setCloudModal(null)}
    />`}
    ${bulkOpen
      ? html`<${AppleBulkDownloadDialog}
          kind=${kind}
          q=${filters.q}
          syncing=${syncing}
          offline=${offline}
          onClose=${() => setBulkOpen(false)}
          onQueued=${() => {
            setBulkOpen(false);
            reloadIds();
          }}
        />`
      : null}
    <div class="card card-flush" data-section="apple-items"><div class="card-body">
          ${cur.error && cur.items.length === 0
            ? html`<${ErrorNote} title="Couldn't load the Apple Music library" error=${cur.error} onRetry=${() => load(0)} />`
            : cur.loading && cur.items.length === 0
              ? html`<${SkeletonJobRows} n=${6} />`
              : cur.items.length === 0
                ? html`<${Empty} icon="music" title=${filters.q ? 'Nothing matches' : cur.syncedAt ? 'Nothing here' : 'Not synced yet'} />`
                : html`<ul class="apple-list">
                    ${cur.items.map((it) => html`<${AppleRow}
                      key=${it.id} it=${it} kind=${kind} ids=${ids} sent=${sent} add=${add} offline=${offline}
                      open=${open === it.id} onOpen=${() => setOpen(open === it.id ? '' : it.id)}
                      onTransfer=${(kind === 'albums' || kind === 'playlists') && it.url && eligibleCloudTargets(accounts, st?.account_id).length > 0
                        ? () => setCloudModal({ kind: 'transfer', source: { url: it.url, title: it.name, artist: it.artist_name, kind, accountId: st?.account_id, storefront: st?.region } })
                        : null}
                    />`)}
                  </ul>`}
          ${left > 0
            ? html`<div class="load-more"><${Button} onClick=${() => load(cur.items.length)} disabled=${cur.more || offline}>${cur.more ? 'Loading…' : `Load more (${count(left)} left)`}</${Button}></div>`
            : null}
        </div></div>
  </div>`;
}

/** The item's record id when amdl keeps one: an album's (catalog or library l.*), playlist's (catalog or library p.*) or music video's. */
const recordOf = (it, kind, ids) => {
  const id =
    it.catalog_id ||
    ((kind === 'albums' && it.id && it.id.startsWith('l.')) || (kind === 'playlists' && it.id && it.id.startsWith('p.'))
      ? it.id
      : '');
  return id && (kind === 'albums' || kind === 'playlists' || kind === 'music-videos') && ids.has(id) ? id : '';
};

function AppleRow({ it, kind, ids, sent, add, offline, open, onOpen, onTransfer }) {
  const rec = recordOf(it, kind, ids);
  const s = it.url ? sent.get(it.url) : null;
  const sub = [
    it.artist_name,
    kind === 'songs' ? it.album_name : '',
    kind === 'albums' && it.track_count ? `${count(it.track_count)} ${it.track_count === 1 ? 'song' : 'songs'}` : '',
    kind === 'music-videos' && it.duration_ms ? trackLength(it.duration_ms) : '',
  ]
    .filter(Boolean)
    .join(' · ');
  const libraryOnly = kind === 'playlists' && !it.catalog_id && !it.url;
  let action = null;
  if (rec) action = html`<a class="btn btn-ghost btn-sm apple-mark" href=${recordHash(kind, rec)}><${Icon} name="circle-check" /><span>In Library</span></a>`;
  else if (kind === 'artists' && it.catalog_id) action = html`<a class="btn btn-secondary btn-sm" href=${buildHash('new', { artist: it.catalog_id })}><${Icon} name="chevron-right" /><span>Albums</span></a>`;
  else if (libraryOnly) action = html`<${Button} size="sm" icon=${open ? 'chevron-up' : 'chevron-down'} aria-expanded=${String(open)} onClick=${onOpen}>Tracks</${Button}>`;
  else if (s && s.view) action = html`<span class="status-text" data-role=${s.view.role}><${Icon} name=${s.view.icon} size="sm" /><span>${s.view.label}</span></span>`;
  else if (it.url) action = html`<${Button} size="sm" icon="plus" aria-busy=${s && s.busy ? 'true' : undefined} disabled=${Boolean(s && s.busy) || offline} onClick=${() => add(it.url, it.name)}>Add</${Button}>`;
  return html`<li class="apple-item" data-kind=${kind} data-marked=${rec ? '' : undefined}>
    <div class="apple-row" data-row>
      <${Artwork} url=${it.artwork_url} px=${100} widths=${[40, 80, 120]} sizes="40px" className=${kind === 'artists' ? 'art-40 art-round' : 'art-40'} />
      <span class="apple-main">
        <span class="apple-title" dir="auto" title=${it.name}>${it.name}</span>
        ${sub ? html`<span class="apple-sub" dir="auto">${sub}</span>` : null}
      </span>
      <span class="apple-action">
        ${onTransfer ? html`<${Button} size="sm" variant="ghost" icon="upload" aria-label=${`Transfer ${it.name} to another account`} title="Transfer to another account" onClick=${onTransfer} />` : null}
        ${action}
      </span>
    </div>
    ${open ? html`<${PlaylistTracks} id=${it.id} sent=${sent} add=${add} offline=${offline} />` : null}
  </li>`;
}

/** A library-only playlist's tracks, each with Add when it has a catalog link. */
function PlaylistTracks({ id, sent, add, offline }) {
  const [state, setState] = useState({ items: null, error: null });
  useEffect(() => {
    let live = true;
    listAppleLibraryTracks(id).then(
      (r) => live && setState({ items: r.items || [], error: null }),
      (error) => live && setState({ items: null, error }),
    );
    return () => {
      live = false;
    };
  }, [id]);
  if (state.error) return html`<${ErrorNote} title="Couldn't read its tracks" error=${state.error} />`;
  if (!state.items) return html`<${SkeletonJobRows} n=${3} />`;
  if (state.items.length === 0) return html`<p class="apple-tracks-empty">No tracks read yet</p>`;
  return html`<ol class="apple-tracks">
    ${state.items.map((t) => {
      const s = t.url ? sent.get(t.url) : null;
      return html`<li key=${t.position} class="apple-track" data-row>
        <span class="track-index num">${t.position + 1}</span>
        <span class="track-main">
          <span class="track-title" dir="auto">${t.name}</span>
          ${t.artist_name ? html`<span class="track-artist" dir="auto">${t.artist_name}</span>` : null}
        </span>
        <span class="rtrack-len num">${trackLength(t.duration_ms)}</span>
        <span class="apple-action">
          ${s && s.view
            ? html`<span class="status-text" data-role=${s.view.role}><${Icon} name=${s.view.icon} size="sm" /><span>${s.view.label}</span></span>`
            : t.url
              ? html`<${Button} size="sm" variant="ghost" icon="plus" aria-label=${`Add ${t.name}`} title="Add" disabled=${offline || Boolean(s && s.busy)} onClick=${() => add(t.url, t.name)} />`
              : null}
        </span>
      </li>`;
    })}
  </ol>`;
}

/** Preview & confirm bulk download of cached Apple Music library items. */
function AppleBulkDownloadDialog({ kind: currentKind, q: currentQuery, syncing, offline = false, onClose, onQueued }) {
  const app = useApp();
  // Keep the preview, title and target together until the submit settles.
  // A failed write then resumes previewing the latest filter.
  const [pending, setPending] = useState(null);
  const submitting = !!pending;
  const { kind, q } = pending || { kind: currentKind, q: currentQuery };
  const reqKey = `${kind}|${q}`;
  const [state, setState] = useState({ reqKey, loading: true, preview: null, error: null });
  const submittingRef = useRef(false);
  const live = useMountedRef();
  const previewCtrl = useRef(null);

  const loadPreview = async () => {
    if (submittingRef.current || offline) return;
    previewCtrl.current?.abort();
    const ctrl = new AbortController();
    previewCtrl.current = ctrl;
    const key = reqKey;
    setState({ reqKey: key, loading: true, preview: null, error: null });
    try {
      const body = { kind, preview: true, ...(q ? { q } : {}) };
      const preview = await downloadAppleLibrary(body, { signal: ctrl.signal });
      if (ctrl.signal.aborted || !live.current || submittingRef.current) return;
      setState({ reqKey: key, loading: false, preview, error: null });
    } catch (error) {
      if (ctrl.signal.aborted || !live.current || submittingRef.current) return;
      setState({ reqKey: key, loading: false, preview: null, error });
    }
  };

  useEffect(() => {
    if (offline || submittingRef.current) return;
    loadPreview();
    return () => previewCtrl.current?.abort();
  }, [kind, q, offline]);

  const stale = state.reqKey !== reqKey;
  const loading = state.loading || stale;
  const p = stale ? null : state.preview;
  const err = stale ? null : state.error;

  const confirm = async () => {
    if (submittingRef.current || offline || loading || !p || p.eligible === 0) return;
    submittingRef.current = true;
    setPending({ kind, q });
    setState((s) => (s.error ? { ...s, error: null } : s));
    try {
      const body = { kind, preview: false, ...(q ? { q } : {}) };
      const res = await downloadAppleLibrary(body);
      if (!live.current) return;
      app.toast(appleBulkToast(kind, res));
      onQueued();
    } catch (error) {
      submittingRef.current = false;
      if (!live.current) return;
      setState((s) => ({ ...s, error }));
      setPending(null);
    }
  };

  const skipped = p
    ? [
        p.skipped_downloaded > 0 ? { label: 'Already downloaded', value: p.skipped_downloaded, role: 'success' } : null,
        p.skipped_active > 0 ? { label: 'Already queued or active', value: p.skipped_active, role: 'info' } : null,
        p.skipped_unavailable > 0 ? { label: 'Unavailable in catalog', value: p.skipped_unavailable, role: 'warning' } : null,
      ].filter(Boolean)
    : [];

  return html`<${Dialog}
    name="apple-bulk-download"
    className="sheet apple-bulk-dialog"
    labelledBy="apple-bulk-title"
    onClose=${submitting ? undefined : onClose}
  >
    <div class="apple-bulk-head">
      <div class="apple-bulk-title-row">
        <h2 id="apple-bulk-title" class="card-title apple-bulk-title">${appleBulkTitle(kind)}</h2>
        ${q ? html`<span class="apple-bulk-filter">Filter: “${q}”</span>` : null}
      </div>
      ${!loading && p && p.eligible === 0
        ? html`<p class="apple-bulk-sub">All matching items are already downloaded, queued, or unavailable.</p>`
        : !loading && p && kind === 'albums' && p.eligible > 0
          ? html`<p class="apple-bulk-sub">Queued per album; tracks already on disk are skipped.</p>`
          : null}
    </div>

    ${loading ? html`<p class="apple-bulk-sub">Checking eligible items…</p>` : null}
    ${err
      ? html`<${Notice} role="danger" icon="circle-x">
          <span>${err.message || 'Could not inspect the Apple Music library.'}</span>
        </${Notice}>`
      : null}

    ${!loading && p && (p.eligible > 0 || skipped.length > 0)
      ? html`<div class="apple-bulk-stats">
          ${p.eligible > 0
            ? html`<div class="apple-bulk-row apple-bulk-row-primary">
                <span>Queue to download</span>
                <span class="num" data-role="info">${appleKindCount(kind, p.eligible)}</span>
              </div>`
            : null}
          ${skipped.map(
            (row) => html`<div key=${row.label} class="apple-bulk-row">
              <span>${row.label}</span>
              <span class="num" data-role=${row.role}>${count(row.value)}</span>
            </div>`,
          )}
        </div>`
      : null}

    ${syncing ? html`<p class="apple-bulk-note">Library sync is still running; newly synced items will appear after it finishes.</p>` : null}

    <div class="apple-bulk-foot">
      <${Button} variant="secondary" disabled=${submitting} onClick=${onClose}>Cancel</${Button}>
      ${err && !p
        ? html`<${Button} variant="primary" disabled=${loading || submitting || offline} onClick=${loadPreview}>Retry</${Button}>`
        : html`<${Button}
            variant="primary"
            room=${['Queue downloads', 'Queueing…']}
            disabled=${loading || submitting || offline || !p || p.eligible === 0}
            onClick=${confirm}
          >${submitting ? 'Queueing…' : 'Queue downloads'}</${Button}>`}
    </div>
  </${Dialog}>`;
}
