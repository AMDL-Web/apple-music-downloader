// Library › Apple Music: the cached account library (GET
// /apple-library/{kind}): albums, songs, playlists, artists and music videos,
// a search, Sync now with the last sync, Load more. An album, catalog playlist
// or music video amdl has a record of is marked and opens it; any other item
// with a catalog link has Add (POST /downloads). A playlist without a catalog
// link (Favourite Songs, an unshared own playlist) opens its tracks, each added
// on its own. An artist opens its albums in New download.

import { CloudUploadDialog, CloudTracksDialog, CloudTransferDialog, CloudActivityStrip } from './cloud-library-dialog.js';
import { eligibleCloudTargets } from '../lib/cloud-library.js';
import { useCloudAccounts, useStatus } from '../ui/system-status.js';
import { html, useState, useEffect, useRef } from '../ui/preact.js';
import { useMountedRef } from '../ui/hooks.js';
import { accountLabel, appleAccounts, selectAppleAccount } from '../lib/accounts.js';
import {
  getAppleLibraryStatus,
  syncAppleLibrary,
  downloadAppleLibrary,
  listAppleLibrary,
  listAppleLibraryTracks,
  createDownload,
} from '../api.js';
import { appleBulkButtonLabel, appleBulkTitle, appleKindCount, appleBulkToast } from '../lib/library-actions.js';
import { recordHash, buildHash, settingsHash } from '../lib/route.js';
import { count, trackLength } from '../lib/format.js';
import { resultView } from '../lib/submit.js';
import { useApp, Icon, ErrorNote, SkeletonJobRows, Button, Empty, Notice, Artwork, RelTime } from '../ui/components.js';
import { Dialog } from '../ui/dialogs.js';

const PAGE = 50;
const REFRESH_LIMIT = 200;
const REFRESH_MS = 1500;
const SYNC_POLL_MS = 2000;
const RECORD_KIND = { albums: 'album', playlists: 'playlist', 'music-videos': 'music-video' };

// The page already carries the matching record from the local database.
// Scope live changes by kind: an album and a music video can share an ID.
function applyMarks(items, kind, changes) {
  const type = RECORD_KIND[kind];
  if (!type || !changes.size) return items;
  let next;
  items.forEach((it, index) => {
    const id = it.resource?.id || it.catalog_id ||
      (kind === 'albums' && it.id?.startsWith('l.') || kind === 'playlists' && it.id?.startsWith('p.') ? it.id : '');
    const present = id ? changes.get(`${type}:${id}`) : undefined;
    if (present === undefined || Boolean(it.resource) === present) return;
    next ||= items.slice();
    next[index] = { ...it, resource: present ? { kind: type, id } : null };
  });
  return next || items;
}

/** The selected (or default) account's sync status and full account list, polled while a sync runs. */
export function useAppleStatus(app, selectedAccount = '') {
  const { accounts: accountsEntry } = useStatus(['accounts']);
  const accountsRev = accountsEntry ? `${accountsEntry.at || 0}:${accountsEntry.okAt || 0}` : '';
  const [raw, setRaw] = useState({ data: null, error: null });
  const [stamp, setStamp] = useState(0);
  useEffect(() => {
    let live = true;
    getAppleLibraryStatus().then(
      (data) => live && setRaw({ data, error: null }),
      (error) => live && setRaw((s) => ({ data: s.data, error })),
    );
    return () => {
      live = false;
    };
  }, [stamp, app.epoch, accountsRev]);
  const accounts = appleAccounts(raw.data);
  const data = selectAppleAccount(raw.data, selectedAccount);
  const running = Boolean(data && data.state === 'running');
  useEffect(() => {
    if (!running) return undefined;
    const t = setTimeout(() => setStamp((n) => n + 1), SYNC_POLL_MS);
    return () => clearTimeout(t);
  }, [running, stamp]);
  return [{ data, accounts, error: raw.error, loaded: Boolean(raw.data) }, () => setStamp((n) => n + 1), running];
}

export function AppleLibrary({ filters, status, reloadStatus, syncing }) {
  const app = useApp();
  const offline = Boolean(app.conn && app.conn.state === 'offline');
  const accounts = useCloudAccounts();
  const [cloudModal, setCloudModal] = useState(null);
  const [cloudTrigger, setCloudTrigger] = useState(0);
  const kind = filters.kind;
  const st = status.data;
  const accountId = st?.account_id || filters.account || '';
  const accountName = accountLabel(st) || accountId;
  // Keep an explicit route target visible while the two account lists catch up.
  // It can be queried by ID, but isn't a writable target until confirmed.
  const cloudAccounts = accountId && (!status.loaded || st?.available) && !accounts.some((a) => a.id === accountId)
    ? [{ id: accountId, name: accountName, pending: true }, ...accounts] : accounts;
  const sourceRegion = st?.region || accounts.find((a) => a.id === accountId)?.region || '';
  const key = `${accountId}|${kind}|${filters.q}`;
  const empty = { key, items: [], total: 0, loading: true, error: null, more: false, syncedAt: '' };
  const [page, setPage] = useState(empty);
  const cur = page.key === key ? page : empty;
  const live = useMountedRef();
  const pending = useRef(null);
  const refresh = useRef(null);

  // A slower page response must not erase a newer feed event. Keep deltas
  // only for the lifetime of that request, never the entire download history.
  const update = (changes) => {
    if (pending.current) {
      for (const [id, present] of changes) pending.current.changes.set(id, present);
    }
    setPage((s) => {
      if (s.key !== key) return s;
      const items = applyMarks(s.items, kind, changes);
      return items === s.items ? s : { ...s, items };
    });
  };
  useEffect(() => {
    let timer;
    const off = app.subscribeFeed((batch) => {
      const changes = new Map();
      for (const m of batch) {
        if (m.type !== 'resource_updated' && m.type !== 'resource_deleted') continue;
        const id = m.resource_id || m.resource?.id;
        const type = m.resource_kind || m.resource?.kind;
        if (!type || !id) {
          clearTimeout(timer);
          timer = setTimeout(() => refresh.current(), REFRESH_MS);
        } else if (type === RECORD_KIND[kind]) {
          changes.set(`${type}:${id}`, m.type === 'resource_updated');
        }
      }
      if (changes.size) update(changes);
    });
    return () => {
      off();
      clearTimeout(timer);
    };
  }, [key, app.subscribeFeed]);

  const load = async (offset, count = PAGE) => {
    pending.current?.ctrl.abort();
    const ctrl = new AbortController();
    const changes = new Map();
    pending.current = { ctrl, changes };
    setPage((s) => {
      const base = s.key === key ? s : empty;
      return { ...base, loading: !base.items.length, more: offset > 0 };
    });
    try {
      const rows = [];
      let total = 0;
      let syncedAt = '';
      // On reconnect, reconcile all visible pages without walking unrelated records.
      while (rows.length < count) {
        const limit = Math.min(REFRESH_LIMIT, count - rows.length);
        const r = await listAppleLibrary(
          kind,
          { limit, offset: offset + rows.length, ...(filters.q ? { q: filters.q } : {}), ...(accountId ? { account: accountId } : {}) },
          { signal: ctrl.signal },
        );
        if (ctrl.signal.aborted || !live.current) return;
        total = r.total;
        syncedAt = r.synced_at || syncedAt;
        rows.push(...r.items);
        if (offset + rows.length >= total || r.items.length < limit) break;
      }
      const batch = applyMarks(rows, kind, changes);
      setPage((s) => ({
        key, items: offset && s.key === key ? [...s.items, ...batch] : batch,
        total, loading: false, error: null, more: false, syncedAt,
      }));
      return true;
    } catch (error) {
      if (ctrl.signal.aborted || !live.current) return false;
      setPage((s) => ({ ...(s.key === key ? s : empty), loading: false, error, more: false }));
      return false;
    } finally {
      if (pending.current?.ctrl === ctrl) pending.current = null;
    }
  };
  refresh.current = () => load(0, Math.max(PAGE, cur.items.length));
  const wasSyncing = useRef(syncing);
  useEffect(() => {
    refresh.current();
    return () => pending.current?.ctrl.abort();
  }, [key, app.epoch, app.recordsStamp]);
  useEffect(() => {
    if (wasSyncing.current && !syncing) load(0);
    wasSyncing.current = syncing;
  }, [syncing]);

  const [sent, setSent] = useState(() => new Map());
  const adding = useRef(new Set());
  const add = async (url, label) => {
    if (offline || adding.current.has(url)) return;
    adding.current.add(url);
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
    if (result?.job?.id) app.watchJobs?.([result.job.id]);
    // A submit may finish after its record was removed or a new filter was
    // selected. Reconcile only when the accepted resource belongs to this tab's
    // record kind (not a song added inside an expanded library-only playlist).
    const resRef = result?.resource || result?.job?.resource;
    const reconcile = result?.status === 'accepted' && Boolean(RECORD_KIND[kind]) && resRef?.kind === RECORD_KIND[kind] && Boolean(resRef?.id);
    const refreshed = reconcile ? await refresh.current() : false;
    adding.current.delete(url);
    if (!live.current) return;
    setSent((m) => {
      const next = new Map(m);
      if (refreshed) next.delete(url);
      else next.set(url, { busy: false, view: result && resultView(result) });
      return next;
    });
  };
  const sync = async () => {
    if (offline) return;
    try {
      await syncAppleLibrary(accountId);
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
  }, [kind, accountId]);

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
          <span>
            ${accountName ? html`<strong class="library-account-label">${accountName}</strong> · ` : null}
            ${syncing
              ? 'Syncing…'
              : last && last.finished_at
                ? html`Synced <${RelTime} value=${last.finished_at} />${last.ok ? '' : ' · failed'}`
                : offline
                  ? 'Offline'
                  : status.error
                    ? 'Couldn’t check sync status'
                    : 'Not synced yet'}
          </span>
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
      accounts=${cloudAccounts} initialId=${accountId} initialFile=${cloudModal.file}
      onStarted=${() => setCloudTrigger((n) => n + 1)}
      onClose=${() => setCloudModal(null)}
    />`}
    ${cloudModal?.kind === 'tracks' && html`<${CloudTracksDialog}
      accounts=${cloudAccounts} initialId=${accountId}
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
          account=${accountId}
          syncing=${syncing}
          offline=${offline}
          onClose=${() => setBulkOpen(false)}
          onQueued=${() => {
            setBulkOpen(false);
            refresh.current();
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
                      key=${it.id} it=${it} kind=${kind} account=${accountId} sent=${sent} add=${add} offline=${offline}
                      open=${open === it.id} onOpen=${() => setOpen(open === it.id ? '' : it.id)}
                      onTransfer=${(kind === 'albums' || kind === 'playlists') && it.url && accountId && eligibleCloudTargets(accounts, accountId).length > 0
                        ? () => setCloudModal({ kind: 'transfer', source: { url: it.url, title: it.name, artist: it.artist_name, kind, accountId, storefront: sourceRegion } })
                        : null}
                    />`)}
                  </ul>`}
          ${left > 0
            ? html`<div class="load-more"><${Button} onClick=${() => load(cur.items.length)} disabled=${cur.more || offline}>${cur.more ? 'Loading…' : `Load more (${count(left)} left)`}</${Button}></div>`
            : null}
        </div></div>
  </div>`;
}

function AppleRow({ it, kind, account, sent, add, offline, open, onOpen, onTransfer }) {
  const type = RECORD_KIND[kind];
  const rec = type && (!it.resource?.kind || it.resource.kind === type) && it.resource?.id;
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
    ${open ? html`<${PlaylistTracks} id=${it.id} account=${account} sent=${sent} add=${add} offline=${offline} />` : null}
  </li>`;
}

/** A library-only playlist's tracks, each with Add when it has a catalog link. */
function PlaylistTracks({ id, account, sent, add, offline }) {
  const app = useApp();
  const [state, setState] = useState({ items: null, error: null });
  useEffect(() => {
    let live = true;
    setState((s) => (s.error ? { items: s.items, error: null } : s));
    listAppleLibraryTracks(id, account).then(
      (r) => live && setState({ items: r.items || [], error: null }),
      (error) => live && setState({ items: null, error }),
    );
    return () => {
      live = false;
    };
  }, [id, account, app.epoch]);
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
function AppleBulkDownloadDialog({ kind: currentKind, q: currentQuery, account: currentAccount = '', syncing, offline = false, onClose, onQueued }) {
  const app = useApp();
  // Keep the preview, title and target together until the submit settles.
  // A failed write then resumes previewing the latest filter.
  const [pending, setPending] = useState(null);
  const submitting = !!pending;
  const { kind, q, account } = pending || { kind: currentKind, q: currentQuery, account: currentAccount };
  const reqKey = `${account}|${kind}|${q}`;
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
      const body = { kind, preview: true, ...(q ? { q } : {}), ...(account ? { account } : {}) };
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
  }, [kind, q, account, offline]);

  const stale = state.reqKey !== reqKey;
  const loading = state.loading || stale;
  const p = stale ? null : state.preview;
  const err = stale ? null : state.error;

  const confirm = async () => {
    if (submittingRef.current || offline || loading || !p || p.eligible === 0) return;
    submittingRef.current = true;
    setPending({ kind, q, account });
    setState((s) => (s.error ? { ...s, error: null } : s));
    try {
      const body = { kind, preview: false, ...(q ? { q } : {}), ...(account ? { account } : {}) };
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
