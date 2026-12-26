// Music video settings and unified PlayReady/Widevine DRM credential pool.
// Reuses the exact same dual-block sortable engine as Codec Priority (settings-list.js).

import { html, useState, useEffect, useRef, useLayoutEffect, useCallback } from '../ui/preact.js';
import {
  listDRMCredentials,
  importDRMCredential,
  reorderDRMCredentials,
  verifyDRMCredential,
  verifyAllDRMCredentials,
  deleteDRMCredential,
} from '../api.js';
import { FIELD_GROUP_LABELS, fieldDisabled } from '../lib/settings.js';
import { createDRMReorderQueue } from '../lib/drm-reorder.js';
import { locate, placeItem, canonicalIndex, dropTarget, keyTarget, moveMessage } from '../lib/sortable.js';
import { useSortable } from '../ui/sortable.js';
import { Button, Icon, ErrorNote, SkeletonRows } from '../ui/components.js';
import { SettingsField } from './settings-fields.js';

function statusText(cred, busy) {
  if (busy) return 'Verifying…';
  if (cred.verify_incomplete) return 'Online verification incomplete';
  switch (cred.status) {
    case 'verified':
      return cred.max_quality === '2160p' ? '4K / HDR' : 'Up to 1080p';
    case 'rejected':
      return 'Rejected';
    case 'error':
      return 'Check failed';
    default:
      return 'Local check';
  }
}

function kindLabel(cred) {
  const k = cred.kind === 'playready' ? 'PlayReady' : 'Widevine';
  return cred.security_level ? `${k} · ${cred.security_level}` : k;
}

export function MusicVideoPanel({
  fields,
  cfg,
  form,
  failed,
  offline,
  noLocalAccount = false,
  mvSupported = !noLocalAccount,
  drmPoolSupported = !noLocalAccount,
  drmKindSupported = () => drmPoolSupported,
}) {
  const drmDisabled = offline || !drmPoolSupported;
  const [snap, setSnap] = useState({
    max_credentials: 10,
    credentials: [],
    capabilities: { has_enabled: false, can_4k: false, enabled_count: 0, total_count: 0 },
  });
  const [loaded, setLoaded] = useState(false);
  const [err, setErr] = useState('');
  const [importing, setImporting] = useState(false);
  const [verifyingAll, setVerifyingAll] = useState(false);
  const [verifyingIds, setVerifyingIds] = useState(() => new Set());
  const [said, setSaid] = useState('');
  const fileRef = useRef(null);
  const refocus = useRef(null);
  const root = useRef(null);
  const reorderQueue = useRef(null);

  const load = useCallback(async () => {
    try {
      const next = await listDRMCredentials();
      if (reorderQueue.current && reorderQueue.current.isBusy()) return;
      setSnap(next);
      setErr('');
    } catch (e) {
      setErr(e?.message || 'Failed to load DRM credentials');
    } finally {
      setLoaded(true);
    }
  }, []);

  useEffect(() => {
    const q = createDRMReorderQueue({
      reorder: (ids) => reorderDRMCredentials(ids),
      onSnapshot: (saved) => {
        setSnap(saved);
        setErr('');
      },
      onError: (e) => {
        setErr(e?.message || 'Failed to update key order');
      },
      onReload: async () => {
        try {
          const fresh = await listDRMCredentials();
          setSnap(fresh);
        } catch {
          // Keep the reorder error surfaced above.
        }
      },
    });
    reorderQueue.current = q;
    load();
    return () => {
      q.dispose();
      if (reorderQueue.current === q) reorderQueue.current = null;
    };
  }, [load]);

  const creds = Array.isArray(snap.credentials) ? snap.credentials : [];
  const caps = snap.capabilities || { has_enabled: false, can_4k: false };
  const activeCreds = drmPoolSupported
    ? creds.filter((c) => c && c.enabled && c.status !== 'rejected' && drmKindSupported(c.kind))
    : [];
  const hasKey = drmPoolSupported && (creds.length > 0 ? activeCreds.length > 0 : Boolean(caps.has_enabled));
  const can4K = drmPoolSupported && (creds.length > 0 ? activeCreds.some((c) => c.max_quality === '2160p') : Boolean(caps.can_4k));
  const maxCreds = snap.max_credentials || 10;

  const byId = new Map(creds.map((c) => [c.id, c]));
  const committed = {
    used: creds.filter((c) => c.enabled).map((c) => c.id),
    unused: creds.filter((c) => !c.enabled).map((c) => c.id),
  };
  const canonicalOrder = creds.map((c) => c.id);

  const commitOrder = (id, to, lists) => {
    const from = locate(committed, id);
    const next = lists || placeItem(committed, id, to.list, to.index);
    const enabledSet = new Set(next.used);
    const optimistic = [
      ...next.used.map((cid) => ({ ...byId.get(cid), enabled: true })),
      ...next.unused.map((cid) => ({ ...byId.get(cid), enabled: false })),
    ].filter((c) => c && c.id);
    const hasEnabled = optimistic.some((c) => c.enabled && c.status !== 'rejected');
    const optCan4K = optimistic.some((c) => c.enabled && c.status !== 'rejected' && c.max_quality === '2160p');
    setSnap({
      ...snap,
      credentials: optimistic,
      capabilities: {
        ...caps,
        has_enabled: hasEnabled,
        can_4k: optCan4K,
        enabled_count: enabledSet.size,
        total_count: optimistic.length,
      },
    });
    const label = byId.get(id)?.name || id;
    setSaid(moveMessage(label, from, to, next));
    if (reorderQueue.current) {
      reorderQueue.current.enqueue(next.used);
    }
  };

  const sort = useSortable({
    container: root,
    lists: committed,
    canDrag: () => !drmDisabled,
    resolve: ({ id, list, index, current }) => dropTarget({ lists: committed, order: canonicalOrder, min: 0, id, list, index, current }),
    onDrop: ({ id, to, lists, focused }) => {
      if (focused) refocus.current = id;
      commitOrder(id, to, lists);
    },
  });

  useLayoutEffect(() => {
    const want = refocus.current;
    refocus.current = null;
    if (!want || !root.current) return;
    const el = root.current.querySelector(`[data-sort-id="${CSS.escape(want)}"]`);
    if (el) el.focus({ preventScroll: true });
  });

  const go = (id, to) => {
    if (!to || drmDisabled) return;
    sort.animate();
    refocus.current = id;
    commitOrder(id, to);
  };
  const disableKey = (id) => go(id, { list: 'unused', index: canonicalIndex(canonicalOrder, committed.unused, id) });
  const enableKey = (id) => go(id, { list: 'used', index: committed.used.length });
  const onKey = (e, id) => {
    if (!e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || (e.key !== 'ArrowUp' && e.key !== 'ArrowDown')) return;
    e.preventDefault();
    e.stopPropagation();
    if (sort.drag) return;
    go(id, keyTarget({ lists: committed, order: canonicalOrder, min: 0, id, dir: e.key === 'ArrowUp' ? -1 : 1 }));
  };

  const runVerifyOne = async (id) => {
    setVerifyingIds((prev) => new Set(prev).add(id));
    setErr('');
    try {
      await verifyDRMCredential(id);
      await load();
    } catch (ex) {
      setErr(ex?.message || 'Verification failed');
    } finally {
      setVerifyingIds((prev) => {
        const next = new Set(prev);
        next.delete(id);
        return next;
      });
    }
  };

  const onFilePick = async (e) => {
    const file = e.currentTarget.files && e.currentTarget.files[0];
    e.currentTarget.value = '';
    if (!file) return;
    setImporting(true);
    setErr('');
    let importedId = '';
    try {
      const cred = await importDRMCredential(file, false);
      importedId = cred?.id || '';
      if (importedId && !offline) {
        setVerifyingIds((prev) => new Set(prev).add(importedId));
      }
      await load();
    } catch (ex) {
      setErr(ex?.message || 'Import failed');
    } finally {
      setImporting(false);
    }
    if (importedId && !offline) {
      void runVerifyOne(importedId);
    }
  };

  const onVerifyOne = async (id) => {
    if (drmDisabled || verifyingIds.has(id)) return;
    await runVerifyOne(id);
  };

  const onVerifyAll = async () => {
    if (drmDisabled || verifyingAll || creds.length === 0) return;
    setVerifyingAll(true);
    setErr('');
    try {
      const next = await verifyAllDRMCredentials();
      setSnap(next);
    } catch (ex) {
      setErr(ex?.message || 'Verification failed');
    } finally {
      setVerifyingAll(false);
    }
  };

  const onDelete = async (id) => {
    if (drmDisabled) return;
    setErr('');
    try {
      await deleteDRMCredential(id);
      await load();
    } catch (ex) {
      setErr(ex?.message || 'Delete failed');
    }
  };

  const effectiveQuality = () => {
    const q = String(form.valueOf('download.music_video_quality') || '').trim().toLowerCase();
    if (!q || q === 'best' || q === '4k' || q === '2160p') {
      return can4K ? '2160p' : '1080p';
    }
    return q;
  };
  const codecLockedToHEVC = can4K && effectiveQuality() === '2160p';
  const effectiveCodec = () => {
    if (codecLockedToHEVC) return 'hevc';
    return String(form.valueOf('download.music_video_codec') || 'hevc').trim().toLowerCase() === 'h264' ? 'h264' : 'hevc';
  };

  const decorateField = (f) => {
    if (f.key === 'download.music_video_quality') {
      const help = !hasKey
        ? 'Built-in downloads cap at 1080p; import an SL3000 or L1 key for 4K.'
        : !can4K
          ? 'Current keys cap at 1080p; import an SL3000 or L1 key for 4K.'
          : f.help;
      const options = f.options.map((o) =>
        o.value === '2160p' && !can4K ? { ...o, label: `${o.label} (needs 4K key)`, disabled: true } : o,
      );
      return { ...f, defaultValue: can4K ? f.defaultValue : '1080p', help, options };
    }
    if (f.key === 'download.music_video_codec') {
      if (codecLockedToHEVC) {
        return { ...f, help: '4K streams use HEVC only; lower Max resolution for H.264.' };
      }
      return {
        ...f,
        help:
          effectiveCodec() === 'h264'
            ? 'Broadest player compatibility; caps at 1080p SDR.'
            : 'Higher efficiency and HDR support; falls back to H.264 when unavailable.',
      };
    }
    if (f.key === 'download.music_video_audio') {
      const audioVal = String(form.valueOf('download.music_video_audio') || 'aac').trim().toLowerCase();
      return {
        ...f,
        help:
          audioVal === 'atmos'
            ? 'Prefers Dolby Atmos E-AC-3; falls back to AC-3 or AAC.'
            : audioVal === 'ac3'
              ? 'Prefers Dolby Digital 5.1 AC-3; falls back to stereo AAC.'
              : 'Standard stereo AAC for universal playback.',
      };
    }
    return f;
  };

  const effectiveDisplayValue = (f) => {
    if (f.key === 'download.music_video_quality') return effectiveQuality();
    if (f.key === 'download.music_video_codec') return effectiveCodec();
    return form.valueOf(f.key);
  };

  const isFieldOff = (f) => {
    if (!mvSupported) {
      return true;
    }
    if (f.key === 'download.music_video_codec') {
      return codecLockedToHEVC;
    }
    if (f.key === 'download.music_video_dynamic_range') {
      return effectiveCodec() === 'h264';
    }
    return fieldDisabled(f.key, form.valueOf, { noLocalAccount, mvSupported });
  };

  const { used, unused } = sort.lists;
  const usedEmpty = used.length === 0 && committed.used.length === 0;
  const unusedEmpty = unused.length === 0 && committed.unused.length === 0;

  const renderRow = (id, i, list) => {
    const cred = byId.get(id);
    if (!cred) return null;
    const inUse = list === 'used';
    const busy = verifyingAll || verifyingIds.has(id);
    const where = inUse ? `${cred.name}, ${i + 1} of ${used.length}` : `${cred.name}, not used`;
    const meta = `${kindLabel(cred)} · ${statusText(cred, busy)}`;
    return html`<li
      key=${id}
      class="list-item"
      data-item=${id}
      title=${cred.verify_incomplete ? meta : cred.verify_error || cred.verify_detail || meta}
      tabindex="0"
      aria-label=${where}
      aria-roledescription="sortable item"
      aria-keyshortcuts="Alt+ArrowUp Alt+ArrowDown"
      onKeyDown=${(e) => onKey(e, id)}
      ...${sort.row(id)}
    >
      <span class="list-rank num" aria-hidden="true">${inUse ? i + 1 : ''}</span>
      <span class="list-label" aria-hidden="true">
        <strong>${cred.name}</strong>
        <span class="muted" style="margin-left: 8px; font-size: 0.85em">${meta}</span>
      </span>
      <span style="display:inline-flex;align-items:center;gap:2px">
        <${Button}
          variant="ghost"
          size="sm"
          icon="rotate"
          disabled=${drmDisabled || busy}
          aria-label=${`Verify ${cred.name}`}
          title="Verify against Apple Music"
          onClick=${() => onVerifyOne(id)}
        />
        ${inUse
          ? html`<${Button} variant="ghost" size="sm" icon="x" className="list-remove" disabled=${drmDisabled} aria-label=${`Stop using ${cred.name}`} onClick=${() => disableKey(id)} />`
          : html`<${Button} variant="ghost" size="sm" icon="plus" className="list-add" disabled=${drmDisabled} aria-label=${`Use ${cred.name}`} onClick=${() => enableKey(id)} />`}
        <${Button} variant="ghost" size="sm" icon="trash" disabled=${drmDisabled} aria-label=${`Remove ${cred.name}`} onClick=${() => onDelete(id)} />
      </span>
      <span class="list-grip" aria-hidden="true"><${Icon} name="grip" /></span>
    </li>`;
  };

  const qualityFields = fields.filter((f) => f.group === 'video_quality');
  const subtitleFields = fields.filter((f) => f.group === 'mv_subtitles');
  const pathFields = fields.filter((f) => f.group !== 'video_quality' && f.group !== 'mv_subtitles');

  return html`
    <section class="settings-group" aria-labelledby="group-video_quality">
      <h3 class="section-title settings-group-title" id="group-video_quality">${FIELD_GROUP_LABELS.video_quality}</h3>
      ${failed
        ? failed
        : !cfg.loaded
          ? html`<${SkeletonRows} n=${4} kind="line" />`
          : html`<div class="field-list">
              ${qualityFields.map((raw) => {
                if (raw.key === 'download.music_video_dynamic_range' && effectiveCodec() === 'h264') {
                  return null;
                }
                const f = decorateField(raw);
                const lockedBy = (form.lockedKeys && form.lockedKeys[f.key]) || '';
                return html`<${SettingsField}
                  key=${f.key}
                  field=${f}
                  value=${effectiveDisplayValue(f)}
                  changed=${form.dirtyKeys.includes(f.key)}
                  error=${form.errors[f.key]}
                  warning=${form.warnings[f.key]}
                  showKeys=${form.showKeys}
                  lockedBy=${lockedBy}
                  disabled=${isFieldOff(f) || Boolean(lockedBy)}
                  onChange=${(v) => form.setValue(f.key, v)}
                  onRevert=${() => form.revert(f.key)}
                />`;
              })}
            </div>`}
    </section>

    ${subtitleFields.length > 0
      ? html`<section class="settings-group" aria-labelledby="group-mv_subtitles">
          <h3 class="section-title settings-group-title" id="group-mv_subtitles">${FIELD_GROUP_LABELS.mv_subtitles}</h3>
          ${failed
            ? failed
            : !cfg.loaded
              ? html`<${SkeletonRows} n=${2} kind="line" />`
              : html`<div class="field-list">
                  ${subtitleFields.map((f) => {
                    const lockedBy = (form.lockedKeys && form.lockedKeys[f.key]) || '';
                    return html`<${SettingsField}
                      key=${f.key}
                      field=${f}
                      value=${form.valueOf(f.key)}
                      changed=${form.dirtyKeys.includes(f.key)}
                      error=${form.errors[f.key]}
                      warning=${form.warnings[f.key]}
                      showKeys=${form.showKeys}
                      lockedBy=${lockedBy}
                      disabled=${fieldDisabled(f.key, form.valueOf, { noLocalAccount, mvSupported }) || Boolean(lockedBy)}
                      onChange=${(v) => form.setValue(f.key, v)}
                      onRevert=${() => form.revert(f.key)}
                    />`;
                  })}
                </div>`}
        </section>`
      : null}

    <section class="settings-group" aria-labelledby="group-drm-keys">
      <div style="display:flex;align-items:center;justify-content:space-between;gap:12px;flex-wrap:wrap">
        <h3 class="section-title settings-group-title" id="group-drm-keys">High-quality keys (${creds.length}/${maxCreds})</h3>
        <div style="display:flex;align-items:center;gap:8px">
          <input ref=${fileRef} type="file" accept=".prd,.wvd" style="display:none" onChange=${onFilePick} />
          <${Button}
            size="sm"
            icon="plus"
            disabled=${drmDisabled || importing || creds.length >= maxCreds}
            onClick=${() => fileRef.current && fileRef.current.click()}
          >${importing ? 'Importing…' : creds.length >= maxCreds ? 'Limit reached' : 'Import key'}</${Button}>
          ${creds.length > 0
            ? html`<${Button} size="sm" variant="ghost" disabled=${drmDisabled || verifyingAll} onClick=${onVerifyAll}>
                ${verifyingAll ? 'Verifying…' : 'Verify all'}
              </${Button}>`
            : null}
        </div>
      </div>
      <p class="field-help">Stored privately on backend; excluded from config and logs.</p>
      ${mvSupported && !drmPoolSupported
        ? html`<p class="field-help">External DRM keys require a local account or a license-capable remote decryption backend.</p>`
        : null}
      ${err ? html`<${ErrorNote} title="DRM credential error" error=${{ message: err }} />` : null}
      ${!loaded
        ? html`<${SkeletonRows} n=${2} kind="line" />`
        : creds.length === 0
          ? html`<p class="field-help">No external keys imported. Import .prd or .wvd files; built-in 1080p is used otherwise.</p>`
          : html`<div class="list-editor" role="group" aria-labelledby="group-drm-keys" data-sorting=${sort.drag ? '' : undefined} ref=${root}>
              <div class="list-block" data-sort-list="used">
                <span class="list-block-title" id="drm-used">In use</span>
                <ol class="list-items" data-sort-box="used" aria-labelledby="drm-used" data-empty=${usedEmpty ? '' : undefined}>
                  ${used.map((id, i) => renderRow(id, i, 'used'))}
                  ${usedEmpty ? html`<li key="empty-used" class="list-empty" aria-hidden="true"></li>` : null}
                </ol>
              </div>
              <div class="list-block" data-sort-list="unused">
                <span class="list-block-title" id="drm-unused" data-sort-flip="unused-title">Not used</span>
                <ol class="list-items" data-sort-box="unused" aria-labelledby="drm-unused" data-empty=${unusedEmpty ? '' : undefined}>
                  ${unused.map((id, i) => renderRow(id, i, 'unused'))}
                  ${unusedEmpty ? html`<li key="empty-unused" class="list-empty" aria-hidden="true"></li>` : null}
                </ol>
              </div>
              <span class="sr-only" role="status" aria-live="polite">${said}</span>
            </div>`}
    </section>

    ${pathFields.length > 0
      ? html`<section class="settings-group" aria-labelledby="group-mv-names">
          <h3 class="section-title settings-group-title" id="group-mv-names">${FIELD_GROUP_LABELS.names}</h3>
          ${failed
            ? failed
            : !cfg.loaded
              ? html`<${SkeletonRows} n=${1} kind="line" />`
              : html`<div class="field-list">
                  ${pathFields.map((f) => {
                    const lockedBy = (form.lockedKeys && form.lockedKeys[f.key]) || '';
                    return html`<${SettingsField}
                      key=${f.key}
                      field=${f}
                      value=${form.valueOf(f.key)}
                      changed=${form.dirtyKeys.includes(f.key)}
                      error=${form.errors[f.key]}
                      warning=${form.warnings[f.key]}
                      showKeys=${form.showKeys}
                      lockedBy=${lockedBy}
                      disabled=${fieldDisabled(f.key, form.valueOf, { noLocalAccount, mvSupported }) || Boolean(lockedBy)}
                      onChange=${(v) => form.setValue(f.key, v)}
                      onRevert=${() => form.revert(f.key)}
                    />`;
                  })}
                </div>`}
        </section>`
      : null}
  `;
}
