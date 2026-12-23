// One modal for uploads, cross-region planning and cloud library management.
import { html, useState, useRef, useEffect, useCallback } from '../ui/preact.js';
import { useApp, Button, Icon, Segmented, Notice, SkeletonRows } from '../ui/components.js';
import { Dialog } from '../ui/dialogs.js';
import { onStatusReconnect } from '../ui/system-status.js';
import { accountLabel } from '../lib/accounts.js';
import { summarizeCloudPreview } from '../lib/cloud-library.js';
import { bytes, trackLength } from '../lib/format.js';
import {
  listCloudLibraryJobs, cancelCloudLibraryJob, retryCloudLibraryJob, deleteCloudLibraryJob,
  listCloudLibraryTracks, editCloudLibraryTracks, deleteCloudLibraryTracks,
  previewCloudLibraryTransfer, createCloudLibraryTransfer, createCloudLibraryUpload, uploadCloudLibraryFile,
} from '../api.js';

const TABS = ['Upload', 'Transfer', 'Queue', 'Uploaded'].map((label) => ({ label, value: label }));
const QUALITY = [{ value: 'strict_aac', label: 'AAC 256' }, { value: 'lossless_alac', label: 'ALAC' }];
const LOCAL = [{ value: 'temp_only', label: 'Temp only' }, { value: 'keep_local', label: 'Keep in library' }];

function ErrorMessage({ error }) {
  return error ? html`<${Notice} role="danger" icon="circle-x">${error.message}</${Notice}>` : null;
}

// Keep at most one read in flight and one queued, even during a burst of
// progress events. Unmounting the account's panel retires its outstanding read.
function useCloudList(id, jobs) {
  const { subscribeFeed, epoch } = useApp();
  const [state, setState] = useState({ rows: null, error: null });
  const reload = useRef(null);
  useEffect(() => {
    let live = true;
    let reading = false;
    let dirty = false;
    const load = async () => {
      if (!live) return;
      if (reading) {
        dirty = true;
        return;
      }
      reading = true;
      do {
        dirty = false;
        try {
          const rows = jobs
            ? (await listCloudLibraryJobs({ account_id: id, limit: 200 })).jobs?.filter((j) => j.account_id === id)
            : (await listCloudLibraryTracks(id, true)).tracks;
          if (live) setState({ rows: rows || [], error: null });
        } catch (error) {
          if (live) setState((prev) => ({ ...prev, error }));
        }
      } while (live && dirty);
      reading = false;
    };
    reload.current = load;
    load();
    const off = jobs && subscribeFeed((batch) => {
      if (batch.some((m) => m.type === 'state_invalidated' && m.invalidation?.domain === 'cloud_library')) load();
    });
    const disconnect = onStatusReconnect(load);
    return () => {
      live = false;
      if (off) off();
      disconnect();
    };
  }, [id, jobs, subscribeFeed, epoch]);
  return { ...state, refresh: useCallback(() => reload.current?.(), []) };
}

export function CloudLibraryDialog({ accounts, initialId, record, onClose }) {
  const [id, setId] = useState(() => accounts.find((a) => a.id === initialId)?.id || accounts[0]?.id);
  const [tab, setTab] = useState('Upload');
  const [draft, setDraft] = useState({
    record, file: null, duplicate: false, url: '', quality: 'strict_aac', local: 'temp_only', playlist: '',
  });
  const [busy, setBusy] = useState('');
  const valid = accounts.some((a) => a.id === id);
  useEffect(() => {
    if (!valid) onClose();
  }, [valid]);
  if (!valid) return null;

  return html`<${Dialog} name="cloud-library" className="sheet cloud-dialog" labelledBy="cloud-title" onClose=${onClose}>
    <div class="sheet-head">
      <h2 id="cloud-title" class="card-title apple-bulk-title">Cloud library</h2>
      <${Button} variant="ghost" icon="x" aria-label="Close" onClick=${onClose} />
    </div>
    <label class="cloud-row">Target account
      <select class="select" value=${id} disabled=${Boolean(busy)} onChange=${(e) => setId(e.currentTarget.value)}>
        ${accounts.map((a) => html`<option key=${a.id} value=${a.id}>${accountLabel(a) || a.id}</option>`)}
      </select>
    </label>
    <${Segmented} label="Cloud library" options=${TABS} value=${tab} onChange=${setTab} />
    <${CloudPanel} key=${id} id=${id} tab=${tab} setTab=${setTab} busy=${busy} setBusy=${setBusy}
      draft=${draft} update=${(patch) => setDraft((d) => ({ ...d, ...patch }))} />
  </${Dialog}>`;
}

function CloudPanel({ id, tab, setTab, busy, setBusy, draft, update }) {
  const jobs = useCloudList(id, true);
  const [error, setError] = useState(null);
  const [preview, setPreview] = useState(null);
  const [checking, setChecking] = useState(false);
  const seq = useRef(0);
  const { record, file, url, duplicate, quality, local, playlist } = draft;
  const transfer = {
    account_id: id, url: url.trim(), quality, local_copy: local,
    ...(playlist.trim() && { create_playlist_name: playlist.trim() }),
  };
  const check = async () => {
    const current = ++seq.current;
    setChecking(true);
    setPreview(null);
    setError(null);
    try {
      const p = await previewCloudLibraryTransfer(transfer);
      if (current === seq.current) setPreview(p);
    } catch (err) {
      if (current === seq.current) setError(err);
    } finally {
      if (current === seq.current) setChecking(false);
    }
  };
  const changeLink = (e) => {
    seq.current++;
    setChecking(false);
    setPreview(null);
    setError(null);
    update({ url: e.currentTarget.value });
  };
  const summary = summarizeCloudPreview(preview);
  // The backend can still return counts when no account serves the source.
  const canStart = summary.canStart && preview.account_id === id && Boolean(preview.source_account_id);
  const submit = async () => {
    if (busy) return;
    setBusy(tab);
    setError(null);
    try {
      if (tab === 'Transfer') {
        if (!canStart) return;
        await createCloudLibraryTransfer(transfer);
        setPreview(null);
      } else {
        if (record) {
          await createCloudLibraryUpload({ account_id: id, library: { kind: record.kind, id: record.id }, allow_duplicate: duplicate });
        } else {
          await uploadCloudLibraryFile({ accountId: id, file, allowDuplicate: duplicate });
        }
        update({ record: null, file: null });
      }
      jobs.refresh();
      setTab('Queue');
    } catch (err) {
      setError(err);
    } finally {
      setBusy('');
    }
  };
  const upload = tab === 'Upload';
  const ready = upload ? record || file : canStart;
  const labels = upload ? ['Start upload', 'Uploading…'] : ['Start transfer', 'Starting…'];

  return html`<div class="cloud-content">
    <${ErrorMessage} error=${error} />
    ${upload ? html`<${CloudUpload} draft=${draft} update=${update} busy=${busy} setError=${setError} />`
      : tab === 'Transfer' ? html`<div class="cloud-row">
          <input class="field-input" placeholder="Apple Music link" aria-label="Apple Music link" value=${url} onInput=${changeLink} />
          <${Button} room=${['Preview', 'Checking…']} disabled=${!url.trim() || checking || Boolean(busy)} onClick=${check}>
            ${checking ? 'Checking…' : 'Preview'}
          </${Button}>
        </div>
        <div class="cloud-row">Audio quality
          <${Segmented} size="sm" label="Audio quality" options=${QUALITY} value=${quality} onChange=${(q) => update({ quality: q })} />
        </div>
        <div class="cloud-warning" aria-hidden=${quality !== 'lossless_alac'}>
          <div><${Notice} role="warning">Some devices may not play uploaded ALAC files.</${Notice}></div>
        </div>
        <div class="cloud-row">Local files
          <${Segmented} size="sm" label="Local files" options=${LOCAL} value=${local} onChange=${(v) => update({ local: v })} />
        </div>
        <input class="field-input" aria-label="Playlist name (optional)" placeholder="Playlist name (optional)"
          value=${playlist} onInput=${(e) => update({ playlist: e.currentTarget.value })} />
        ${preview && html`<div class="apple-bulk-stats">
          <div class="apple-bulk-row apple-bulk-row-primary">
            <span class="cloud-truncate">${preview.title}</span><span class="mono">${summary.route}</span>
          </div>
          ${summary.rows.map((r) => html`<div key=${r.label} class="apple-bulk-row">${r.label}<span class="mono">${r.count}</span></div>`)}
        </div>
        ${preview.warnings?.map((w) => html`<${Notice} role="warning"><div class="cloud-truncate" title=${w}>${w}</div></${Notice}>`)}`}`
      : tab === 'Queue' ? html`<${CloudJobs} jobs=${jobs} />` : html`<${CloudTracks} id=${id} />`}
    ${(upload || tab === 'Transfer') && html`<div class="apple-bulk-foot">
      <${Button} variant="primary" room=${labels} disabled=${!ready || Boolean(busy)} onClick=${submit}>
        ${labels[busy === tab ? 1 : 0]}
      </${Button}>
    </div>`}
  </div>`;
}

function CloudUpload({ draft, update, busy, setError }) {
  const input = useRef(null);
  const { record, file, duplicate } = draft;
  const choose = (e) => {
    const next = e.currentTarget.files[0];
    if (!next) return;
    e.currentTarget.value = '';
    if (!/\.(m4a|flac|mp3)$/i.test(next.name) || !next.size || next.size > 200 * 1024 * 1024) {
      setError(new Error('Choose an M4A, MP3 or FLAC file up to 200 MiB.'));
      return;
    }
    setError(null);
    update({ file: next });
  };
  return html`<div class="cloud-content">
    ${record || file ? html`<div class="cloud-row">
      <${Icon} name="music" />
      <strong class="cloud-truncate">${record?.name || file?.name}</strong>
      ${file && html`<span class="mono">${bytes(file.size)}</span>`}
      <${Button} variant="ghost" icon="x" aria-label="Clear" disabled=${Boolean(busy)} onClick=${() => update({ file: null, record: null })} />
    </div>` : html`<div class="cloud-file">
      <input ref=${input} hidden type="file" accept=".m4a,.mp3,.flac" onChange=${choose} />
      <${Button} icon="upload" onClick=${() => input.current.click()}>Choose audio file</${Button}>
      <span class="apple-bulk-note">M4A, MP3, FLAC · max 200 MiB</span>
    </div>`}
    <label class="cloud-row">Allow duplicate upload
      <input type="checkbox" role="switch" class="field-switch" checked=${duplicate} onChange=${(e) => update({ duplicate: e.currentTarget.checked })} />
    </label>
  </div>`;
}

function CloudJobs({ jobs }) {
  return html`<div class="cloud-list">
    <${ErrorMessage} error=${jobs.error} />
    ${jobs.rows?.map((job) => html`<${JobRow} key=${job.id} job=${job} refresh=${jobs.refresh} />`)}
    ${!jobs.error && !jobs.rows && html`<${SkeletonRows} n=${3} kind="track" />`}
    ${jobs.rows?.length === 0 && html`<p class="quiet-note">No cloud jobs yet</p>`}
  </div>`;
}

const STATUS = { queued: 'Queued', running: 'Running', failed: 'Failed', cancelled: 'Cancelled', completed: 'Completed' };

function JobRow({ job, refresh }) {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);
  const act = async (fn) => {
    setBusy(true);
    setError(null);
    try {
      await fn(job.id);
      refresh();
    } catch (err) {
      setError(err);
    } finally {
      setBusy(false);
    }
  };
  const running = job.status === 'running' || job.status === 'queued';
  const retryable = job.status === 'failed' || job.status === 'cancelled';
  return html`<div class="cloud-item">
    <div class="cloud-row">
      <div class="cloud-info">
        <strong class="cloud-truncate" title=${job.title}>${job.title}</strong>
        <span class="apple-bulk-note">${job.kind === 'transfer' ? 'Transfer' : 'Upload'} · ${STATUS[job.status] || job.status}</span>
      </div>
      <span class="mono">${job.completed_items}/${job.total_items}</span>
      ${running && html`<${Button} size="sm" disabled=${busy} onClick=${() => act(cancelCloudLibraryJob)}>Cancel</${Button}>`}
      ${retryable && html`<${Button} size="sm" disabled=${busy} onClick=${() => act(retryCloudLibraryJob)}>Retry</${Button}>`}
      ${(retryable || job.status === 'completed') && html`<${Button} size="sm" variant="ghost" disabled=${busy} onClick=${() => act(deleteCloudLibraryJob)}>Delete</${Button}>`}
    </div>
    ${job.error && html`<div class="cloud-truncate" data-role="danger" title=${job.error}>${job.error}</div>`}
    <${ErrorMessage} error=${error} />
  </div>`;
}

function CloudTracks({ id }) {
  const { rows, error, refresh } = useCloudList(id, false);
  const [edit, setEdit] = useState(null);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState(null);
  const reset = (next) => {
    setFailure(null);
    setEdit(next);
  };
  const save = async () => {
    setBusy(true);
    setFailure(null);
    try {
      if (edit.deleting) {
        await deleteCloudLibraryTracks({ account_id: id, cloud_ids: [edit.cloud_id], mode: 'everywhere' });
      } else {
        await editCloudLibraryTracks({ account_id: id, edits: [{ cloud_id: edit.cloud_id, title: edit.title.trim() }] });
      }
      setEdit(null);
      refresh();
    } catch (err) {
      setFailure(err);
    } finally {
      setBusy(false);
    }
  };
  return html`<div class="cloud-list">
    <${ErrorMessage} error=${error} />
    ${!error && !rows && html`<${SkeletonRows} n=${3} kind="track" />`}
    ${rows?.length === 0 && html`<p class="quiet-note">No uploaded tracks</p>`}
    ${rows?.map((t) => {
      const active = edit?.cloud_id === t.cloud_id;
      const deleting = active && edit.deleting;
      const detail = [t.artist, t.album, t.format?.toUpperCase(), trackLength(t.duration_ms)].filter(Boolean).join(' · ');
      return html`<div class="cloud-item" key=${t.cloud_id}>
        <div class="cloud-row">
          ${active && !deleting
            ? html`<input class="field-input" aria-label="Track title" value=${edit.title}
                onInput=${(e) => setEdit({ ...edit, title: e.currentTarget.value })} />`
            : html`<div class="cloud-info">
                <strong class="cloud-truncate" title=${t.title}>${t.title}</strong>
                <span class="apple-bulk-note cloud-truncate" title=${detail}>${deleting ? 'Remove from all devices?' : detail}</span>
              </div>`}
          ${active
            ? html`<${Button} size="sm" variant=${deleting ? 'danger' : 'primary'} disabled=${busy || (!deleting && !edit.title.trim())}
                onClick=${save}>${deleting ? 'Confirm delete' : 'Save'}</${Button}>
              <${Button} size="sm" variant="ghost" disabled=${busy} onClick=${() => reset(null)}>Cancel</${Button}>`
            : html`<${Button} size="sm" disabled=${busy} onClick=${() => reset({ cloud_id: t.cloud_id, title: t.title })}>Rename</${Button}>
              <${Button} size="sm" variant="ghost" disabled=${busy} onClick=${() => reset({ cloud_id: t.cloud_id, deleting: true })}>Delete</${Button}>`}
        </div>
        ${active && html`<${ErrorMessage} error=${failure} />`}
      </div>`;
    })}
  </div>`;
}
