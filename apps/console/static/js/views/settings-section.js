// The open Settings section's body, below its status head: its draft
// fields, its fact rows (startup values) and its action blocks, never
// mixed. Server has sub-groups under headings (lib/settings-sections.js
// SETTINGS_GROUPS); a ?section= that names a group opens Server scrolled
// to it.

import { html, useEffect, useRef, useState } from '../ui/preact.js';
import { useMountedRef } from '../ui/hooks.js';
import { probeStorage, putConfig } from '../api.js';
import { invalidateStatus } from '../ui/system-status.js';
import { lyricsFileSwitch, lyricsExtrasMode, lyricsExtrasList } from '../lib/lyrics-settings.js';
import {
  FIELD_GROUP_LABELS,
  sectionFields,
  fieldDisabled,
  fieldByKey,
  alacRepairRemoteActive,
  localAccountMissing,
  supportsClassic,
  supportsMusicVideo,
  supportsDRMPool,
  supportsDRMKind,
  LOCAL_ACCOUNT_REQUIRED,
  LOCAL_ACCOUNT_ONLY,
} from '../lib/settings.js';
import { crossFieldWarningAction, remoteRateLimitState, REMOTE_RATE_LIMIT_KEY } from '../lib/settings-draft.js';
import { SETTINGS_GROUPS } from '../lib/settings-sections.js';
import { bytes, absTime } from '../lib/format.js';
import { groupByDisk, storageAdvice } from '../lib/storage.js';
import { Notice, ErrorNote, SkeletonRows, Unavailable, Button, CopyButton, Icon, useApp } from '../ui/components.js';
import { ConfirmDialog } from '../ui/dialogs.js';
import { SettingsField } from './settings-fields.js';
import { AccountPanel } from './settings-account.js';
import { SyncResetAction, SyncAccountLines, ConfigFilePanel, LogExportAction } from './settings-panels.js';
import { FactRows } from './settings-facts.js';
import { HooksPanel } from './settings-hooks.js';
import { RulesPanel } from './settings-rules.js';
import { MigrationsPanel, FlacMigrateInlinePrompt, AlacRepairInlinePrompt, migrationToolHash } from './settings-migrations.js';
import { MusicVideoPanel } from './settings-drm.js';
import { TOOL_FLAC, TOOL_ALAC_REPAIR, findTool, shouldShowFlacMigratePrompt } from '../lib/migrations.js';
import { settingsHash } from '../lib/route.js';

function mediaCDNHelp(status) {
  const route = status.effective_value || 'System DNS';
  switch (status.state) {
    case 'ready': return `New tracks use ${route}`;
    case 'pending': return `Waiting for idle time · Using ${route}`;
    case 'testing': return `Testing in the background · Using ${route}`;
    case 'standby': return 'Will check again on the next download.';
    case 'offline': return 'Waiting for a network connection.';
    case 'simulated': return 'Paused in simulation mode.';
    default: return `Test inconclusive · Using ${route}`;
  }
}

/** The DOM id of a sub-group's block. */
export const groupDomId = (id) => `settings-group-${id}`;

/**
 * `form` carries the page state every field needs: valueOf, dirtyKeys,
 * errors, warnings, setValue, revert, showKeys. `after` maps a key to a
 * line under its row.
 */
function FieldRows({ fields, form, after = {}, layout = '', noLocalAccount = false, classicSupported = !noLocalAccount, mvSupported = !noLocalAccount, rateLimit = null }) {
  if (fields.length === 0) return null;
  return html`<div class=${`field-list ${layout}`}>
    ${fields.map((f) => {
      const lockedBy = (form.lockedKeys && form.lockedKeys[f.key]) || '';
      const warnAct = crossFieldWarningAction(f.key, form.valueOf, form.lockedKeys);
      const canDismissWarn =
        (f.key === 'download.lossless_format' || f.key === 'download.embed_cover_format') &&
        Boolean(form.warnings[f.key]) &&
        typeof form.dismissFlacPngWarning === 'function';
      const rl = f.key === REMOTE_RATE_LIMIT_KEY ? rateLimit : null;
      let field = f;
      if (rl && rl.help) {
        field = { ...f, help: rl.help };
      } else if (f.key === 'download.media_cdn_auto' && form.valueOf(f.key) && form.mediaCDNStatus) {
        field = { ...f, help: mediaCDNHelp(form.mediaCDNStatus) };
      } else if (noLocalAccount && f.key === 'download.radio_duration_seconds') {
        field = { ...f, help: LOCAL_ACCOUNT_REQUIRED };
      } else if (!classicSupported && f.key === 'download.quality_priority' && Array.isArray(f.options)) {
        field = {
          ...f,
          options: f.options.map((o) =>
            o.value === 'aac-classic' ? { ...o, dim: true, note: LOCAL_ACCOUNT_ONLY, hint: LOCAL_ACCOUNT_REQUIRED } : o,
          ),
        };
      }
      const suppressed = Boolean(rl && rl.suppressed);
      const wrapperUrlBlank = f.key === 'wrapper.enabled' && String(form.valueOf('wrapper.address') || '').trim() === '';
      return html`<${SettingsField}
        key=${f.key}
        field=${field}
        value=${rl ? rl.value : wrapperUrlBlank ? false : form.valueOf(f.key)}
        probeToken=${
          f.probeTarget === 'remote_wrapper'
            ? form.valueOf('wrapper.token')
            : f.probeTarget === 'alac_repair_remote'
              ? form.valueOf('download.alac_repair_remote_token')
              : undefined
        }
        losslessFormat=${f.type === 'template' ? form.valueOf('download.lossless_format') : undefined}
        changed=${suppressed ? false : form.dirtyKeys.includes(f.key)}
        error=${suppressed ? undefined : form.errors[f.key]}
        warning=${suppressed ? undefined : form.warnings[f.key]}
        warningAction=${warnAct ? { label: warnAct.label, onClick: () => form.setValue(warnAct.key, warnAct.value) } : null}
        onDismissWarning=${canDismissWarn ? form.dismissFlacPngWarning : null}
        showKeys=${form.showKeys}
        lockedBy=${lockedBy}
        disabled=${(rl && rl.disabled) || fieldDisabled(f.key, form.valueOf, { noLocalAccount, classicSupported, mvSupported }) || Boolean(lockedBy)}
        after=${after[f.key]}
        onChange=${(v) => form.setValue(f.key, v)}
        onRevert=${() => form.revert(f.key)}
      />`;
    })}
  </div>`;
}

function LyricsRows({ form, base }) {
  function cell(key, format) {
    const spec = fieldByKey(key);
    const field = { ...spec, help: '' };
    const lockedBy = form.lockedKeys[key] || '';
    let value = form.valueOf(key);
    let changed = form.dirtyKeys.includes(key);
    let onChange = (v) => form.setValue(key, v);
    let onRevert = () => form.revert(key);
    if (format) {
      const toggle = lyricsFileSwitch(format, base[key], value);
      field.idSuffix = '-' + format;
      field.type = 'switch';
      field.label = format.toUpperCase() + ' file';
      field.defaultValue = false;
      value = toggle.value;
      changed = toggle.changed;
      onChange = (v) => form.setValue(key, toggle.update(v));
      onRevert = () => form.setValue(key, toggle.undo());
    } else if (key === 'download.lyrics_extras') {
      field.type = 'select';
      field.options = fieldByKey('download.lyrics_file_extras').options.filter((o) => o.value !== '');
      field.defaultValue = 'none';
      value = lyricsExtrasMode(value);
      onChange = (v) => form.setValue(key, lyricsExtrasList(v, base[key]));
    }
    return html`<${SettingsField}
      field=${field} value=${value} changed=${changed} error=${format === 'ttml' ? '' : form.errors[key]}
      showKeys=${form.showKeys} lockedBy=${lockedBy} disabled=${fieldDisabled(key, form.valueOf) || Boolean(lockedBy)}
      onChange=${onChange} onRevert=${onRevert}
    />`;
  }
  return html`<section class="settings-group lyrics-settings" aria-labelledby="lyrics-title">
    <h3 class="section-title settings-group-title" id="lyrics-title">Lyrics</h3>
    <div class="lyrics-row lyrics-head" aria-hidden="true">
      <span>Output</span><span>Timing</span><span>Extra lines</span>
    </div>
    <div class="lyrics-row">
      ${cell('download.embed_lyrics')}
      ${cell('download.lyrics_timing')}
      ${cell('download.lyrics_extras')}
    </div>
    <div class="lyrics-row">
      ${cell('download.lyrics_files', 'lrc')}
      ${cell('download.lyrics_file_timing')}
      ${cell('download.lyrics_file_extras')}
    </div>
    <div class="lyrics-row">
      ${cell('download.lyrics_files', 'ttml')}
      <p class="field-help">Keep Apple Music’s original timing and text.</p>
    </div>
  </section>`;
}

function IntegrityRows({ form, alacRepairTool, onOpenRepair }) {
  const checkField = fieldByKey('download.check_integrity');
  const escapeField = fieldByKey('download.alac_escape_repair');
  const urlField = fieldByKey('download.alac_repair_remote_url');
  const tokenField = fieldByKey('download.alac_repair_remote_token');
  const markField = fieldByKey('download.alac_repair_remote_mark');
  const checkOn = form.valueOf('download.check_integrity') === true;
  const remoteOn = form.valueOf('download.alac_repair_remote_enabled') === true;
  const escapeVal = form.valueOf('download.alac_escape_repair') || 'end_only';
  const modeField = {
    ...escapeField,
    options: [
      ...escapeField.options,
      {
        value: 'remote',
        label: 'Remote lossless repair',
        hint: 'Verifies and restores damaged ALAC samples via an external v2 endpoint.',
      },
    ],
  };
  const modeVal = remoteOn ? 'remote' : escapeVal;
  const modeChanged =
    form.dirtyKeys.includes('download.alac_repair_remote_enabled') ||
    (!remoteOn && form.dirtyKeys.includes('download.alac_escape_repair'));
  const modeLocked =
    form.lockedKeys['download.alac_repair_remote_enabled'] ||
    (!remoteOn ? form.lockedKeys['download.alac_escape_repair'] : '') ||
    '';
  const handleModeChange = (next) => {
    if (next === 'remote') {
      form.setValue('download.alac_repair_remote_enabled', true);
    } else {
      form.setValue('download.alac_repair_remote_enabled', false);
      form.setValue('download.alac_escape_repair', next);
    }
  };
  const handleModeRevert = () => {
    form.revert('download.alac_repair_remote_enabled');
    if (!remoteOn) form.revert('download.alac_escape_repair');
  };
  const fallbackField = {
    ...escapeField,
    idSuffix: '-fallback',
    label: 'When unrepairable',
    help: 'Local fallback when no verified match is returned.',
  };
  const remoteActive = checkOn && remoteOn && String(form.valueOf('download.alac_repair_remote_url') || '').trim() !== '';
  return html`<section class="settings-group" aria-labelledby="group-integrity">
    <h3 class="section-title settings-group-title" id="group-integrity">${FIELD_GROUP_LABELS.integrity}</h3>
    <div class="field-list">
      <${SettingsField}
        key=${checkField.key}
        field=${checkField}
        value=${checkOn}
        changed=${form.dirtyKeys.includes(checkField.key)}
        error=${form.errors[checkField.key]}
        warning=${form.warnings[checkField.key]}
        showKeys=${form.showKeys}
        lockedBy=${form.lockedKeys[checkField.key] || ''}
        disabled=${Boolean(form.lockedKeys[checkField.key])}
        onChange=${(v) => form.setValue(checkField.key, v)}
        onRevert=${() => form.revert(checkField.key)}
      />
      <${SettingsField}
        key="alac-repair-mode"
        field=${modeField}
        value=${modeVal}
        changed=${modeChanged}
        error=${remoteOn ? form.errors['download.alac_repair_remote_enabled'] : form.errors[escapeField.key]}
        warning=${form.warnings[escapeField.key]}
        showKeys=${form.showKeys}
        lockedBy=${modeLocked}
        disabled=${!checkOn || Boolean(modeLocked)}
        onChange=${handleModeChange}
        onRevert=${handleModeRevert}
      />
      ${checkOn && remoteOn
        ? html`<div class="field-nested">
            <${SettingsField}
              key=${urlField.key}
              field=${urlField}
              value=${form.valueOf(urlField.key)}
              probeToken=${form.valueOf(tokenField.key)}
              changed=${form.dirtyKeys.includes(urlField.key)}
              error=${form.errors[urlField.key]}
              warning=${form.warnings[urlField.key]}
              showKeys=${form.showKeys}
              lockedBy=${form.lockedKeys[urlField.key] || ''}
              disabled=${Boolean(form.lockedKeys[urlField.key])}
              onChange=${(v) => form.setValue(urlField.key, v)}
              onRevert=${() => form.revert(urlField.key)}
            />
            <${SettingsField}
              key=${tokenField.key}
              field=${tokenField}
              value=${form.valueOf(tokenField.key)}
              changed=${form.dirtyKeys.includes(tokenField.key)}
              error=${form.errors[tokenField.key]}
              warning=${form.warnings[tokenField.key]}
              showKeys=${form.showKeys}
              lockedBy=${form.lockedKeys[tokenField.key] || ''}
              disabled=${Boolean(form.lockedKeys[tokenField.key])}
              onChange=${(v) => form.setValue(tokenField.key, v)}
              onRevert=${() => form.revert(tokenField.key)}
            />
            <${SettingsField}
              key="alac-repair-fallback"
              field=${fallbackField}
              value=${escapeVal}
              changed=${form.dirtyKeys.includes(escapeField.key)}
              error=${form.errors[escapeField.key]}
              warning=${form.warnings[escapeField.key]}
              showKeys=${form.showKeys}
              lockedBy=${form.lockedKeys[escapeField.key] || ''}
              disabled=${Boolean(form.lockedKeys[escapeField.key])}
              onChange=${(v) => form.setValue(escapeField.key, v)}
              onRevert=${() => form.revert(escapeField.key)}
            />
            <${SettingsField}
              key=${markField.key}
              field=${markField}
              value=${form.valueOf(markField.key) || 'repaired'}
              changed=${form.dirtyKeys.includes(markField.key)}
              error=${form.errors[markField.key]}
              warning=${form.warnings[markField.key]}
              showKeys=${form.showKeys}
              lockedBy=${form.lockedKeys[markField.key] || ''}
              disabled=${Boolean(form.lockedKeys[markField.key])}
              onChange=${(v) => form.setValue(markField.key, v)}
              onRevert=${() => form.revert(markField.key)}
            />
          </div>`
        : null}
    </div>
    ${remoteActive && alacRepairTool
      ? html`<${AlacRepairInlinePrompt} tool=${alacRepairTool} onOpen=${onOpenRepair} />`
      : null}
  </section>`;
}

const STORAGE_NAMES = { 'download.downloads_dir': 'downloads_dir', 'download.temp_dir': 'temp_dir' };

/**
 * The line under a folder field, for the saved path: its free space with
 * Copy path, "Same disk as Downloads" for a temporary folder that shares
 * it, or why the folder cannot be read. It holds its room until /system
 * answers.
 */
function FolderStatus({ fieldKey, storage }) {
  const entry = storage ? storage.find((d) => d.name === STORAGE_NAMES[fieldKey]) : null;
  if (!entry) return html`<span class="folder-status" aria-hidden="true"> </span>`;
  if (entry.error) {
    return html`<span class="folder-status" data-role="warning"><${Icon} name="triangle-alert" size="sm" /><span class="wrap-any">Can't read this folder: ${entry.error}</span></span>`;
  }
  const shared = fieldKey === 'download.temp_dir' && groupByDisk(storage).some((g) => g.folders.includes(entry) && g.folders.some((f) => f.name === 'downloads_dir'));
  const text = shared ? 'Same disk as Downloads' : typeof entry.free_bytes === 'number' ? `${bytes(entry.free_bytes)} free` : '';
  return html`<span class="folder-status">
    <span>${text}</span>
    ${entry.path ? html`<${CopyButton} text=${entry.path} label="Copy path" />` : null}
  </span>`;
}

/**
 * Cross-volume topology & speed-probe advisory rendered directly beneath the
 * Temporary folder field in Settings -> Storage & files.
 */
function StorageAdvicePanel({ sys, offline, dirty, tempDirLocked = false, storageSavedSeq, onReloaded }) {
  const app = useApp();
  const [probing, setProbing] = useState(false);
  const [probeState, setProbeState] = useState(null);
  const [probeErr, setProbeErr] = useState('');
  const [confirmMove, setConfirmMove] = useState(false);
  const [moving, setMoving] = useState(false);
  const live = useMountedRef();
  const lastAutoSeq = useRef(0);
  const probeReq = useRef(0);

  useEffect(() => {
    if ((tempDirLocked || offline || dirty) && !moving) setConfirmMove(false);
  }, [tempDirLocked, offline, dirty, moving]);

  const runProbe = async (refresh) => {
    if (probing || offline) return;
    const seq = ++probeReq.current;
    setProbing(true);
    setProbeErr('');
    try {
      const res = await probeStorage(refresh);
      if (!live.current || probeReq.current !== seq) return;
      setProbeState(res);
      invalidateStatus(['system']);
    } catch (e) {
      if (!live.current || probeReq.current !== seq) return;
      setProbeErr((e && e.message) || 'Disk speed probe failed.');
    } finally {
      if (live.current && probeReq.current === seq) setProbing(false);
    }
  };

  // Clear local probe state whenever the user saves a folder change so stale
  // readings cannot outlive the newly saved path pair.
  useEffect(() => {
    if (!storageSavedSeq) return;
    setProbeState(null);
    setProbeErr('');
  }, [storageSavedSeq]);

  // Auto-probe once after the user saves a downloads_dir or temp_dir change
  // when the new pair sits on two different local physical disks (never
  // auto-benchmarking network mounts). Wait if a previous probe is still
  // finishing instead of dropping the trigger.
  const rel = sys && sys.storage_relation;
  const storageList = sys && Array.isArray(sys.storage) ? sys.storage : [];
  const hasNetworkStorage = storageList.some((d) => d && d.is_network);
  useEffect(() => {
    if (!storageSavedSeq || storageSavedSeq === lastAutoSeq.current) return;
    if (probing || offline) return;
    if (!rel || rel.recommendation !== 'cross_volume_untested' || rel.probe_cached || hasNetworkStorage) return;
    lastAutoSeq.current = storageSavedSeq;
    runProbe(false);
  }, [storageSavedSeq, probing, rel && rel.recommendation, rel && rel.probe_cached, hasNetworkStorage, offline]);

  const advice = storageAdvice(sys, probeState);
  if (!advice) return null;

  const applySuggestedTemp = async () => {
    if (moving || offline || dirty || tempDirLocked || !advice.suggestedTempDir) return;
    setMoving(true);
    try {
      const res = await putConfig({ download: { temp_dir: advice.suggestedTempDir } });
      if (!live.current) return;
      setConfirmMove(false);
      setProbeState(null);
      setProbeErr('');
      if (onReloaded) onReloaded(res, ['download.temp_dir']);
      if (app && app.toast) app.toast({ message: 'Moved temporary folder to Downloads volume', role: 'success' });
    } catch (e) {
      if (live.current && app && app.toast) app.toast({ message: (e && e.message) || 'Could not update temporary folder', role: 'danger' });
    } finally {
      if (live.current) setMoving(false);
    }
  };

  const hasMetrics = Boolean(advice.metrics);
  return html`<div class="storage-advice">
    <${Notice} role=${advice.role} icon=${advice.icon}>
      <div class="storage-advice-body">
        <strong>${advice.title}</strong>
        <p>${advice.body}</p>
        ${hasMetrics
          ? html`<p class="storage-advice-metrics mono">${advice.metrics}${advice.activeDownloads ? ' (downloads active)' : ''}</p>`
          : null}
        ${advice.probeError || probeErr
          ? html`<p class="storage-advice-err">${probeErr || advice.probeError}</p>`
          : null}
        ${advice.canProbe || advice.canMove
          ? html`<div class="storage-advice-actions">
              ${advice.canMove
                ? html`<${Button}
                    variant="secondary"
                    size="sm"
                    disabled=${offline || dirty || moving || tempDirLocked}
                    title=${tempDirLocked ? 'Locked by configuration override' : dirty ? 'Save or discard unsaved changes first' : advice.suggestedTempDir}
                    onClick=${() => setConfirmMove(true)}
                  >Use same-volume folder…</${Button}>`
                : null}
              ${advice.canProbe
                ? html`<${Button}
                    variant="ghost"
                    size="sm"
                    room=${['Test disk speed', 'Testing disk speed…']}
                    disabled=${offline || probing}
                    onClick=${() => runProbe(hasMetrics)}
                  >${probing ? 'Testing disk speed…' : hasMetrics ? 'Re-test speed' : 'Test disk speed'}</${Button}>`
                : null}
            </div>`
          : null}
      </div>
    </${Notice}>
    ${confirmMove
      ? html`<${ConfirmDialog}
          title="Move temporary folder to Downloads volume?"
          confirmLabel="Move temporary folder"
          cancelLabel="Cancel"
          busy=${moving}
          busyLabel="Moving…"
          onConfirm=${applySuggestedTemp}
          onCancel=${() => setConfirmMove(false)}
        >
          <p>Enables instant zero-copy moves onto the Downloads volume:</p>
          <p class="storage-confirm-path mono wrap-any">${advice.suggestedTempDir}</p>
        </${ConfirmDialog}>`
      : null}
  </div>`;
}

function LocalAccountSectionNotice({ show, onSignIn }) {
  if (!show) return null;
  return html`<${Notice} role="neutral" icon="info">
    <div style="display:flex;align-items:center;justify-content:space-between;gap:12px;width:100%">
      <span>${LOCAL_ACCOUNT_REQUIRED}</span>
      <${Button} variant="secondary" size="sm" onClick=${onSignIn}>Sign in</${Button}>
    </div>
  </${Notice}>`;
}

/** One sub-group of a section, under its heading. */
function Group({ group, children }) {
  const titleId = `${groupDomId(group.id)}-title`;
  return html`<section class="settings-group" id=${groupDomId(group.id)} data-group=${group.id} aria-labelledby=${titleId}>
    <h3 class="section-title settings-group-title" id=${titleId}>${group.label}</h3>
    ${children}
  </section>`;
}

/** Server's facts besides the startup values: build, start and version; empty while /system is unanswered. */
function serverFacts(sys, pending) {
  if (pending) {
    return [
      { id: 'built', label: 'Built', value: { text: '' } },
      { id: 'started', label: 'Started', value: { text: '' } },
      { id: 'version', label: 'Version', value: { text: '' }, action: html`<${Button} variant="ghost" size="sm" icon="copy" aria-label="Copy version" disabled />` },
    ];
  }
  if (!sys) return [];
  return [
    sys.build_date ? { id: 'built', label: 'Built', value: { text: absTime(sys.build_date) } } : null,
    sys.started_at ? { id: 'started', label: 'Started', value: { text: absTime(sys.started_at) } } : null,
    sys.version
      ? { id: 'version', label: 'Version', value: { text: sys.version, mono: true }, title: sys.commit ? `Commit ${sys.commit}` : undefined, action: html`<${CopyButton} text=${sys.version} label="Copy version" />` }
      : null,
  ].filter(Boolean);
}

/**
 * The body for `section`. `cfg` is the page's config load state ({loaded,
 * error, base, persisted, reloadError}); `onRetry` loads it again and
 * `onReloaded` takes a ConfigResponse. `st` is the status store's entries,
 * `now` the shared clock, `offline` whether immediate actions are off.
 */
export function SectionBody({ section, cfg, form, dirty, onRetry, onReloaded, st, now, offline, storageSavedSeq = 0, initialTool = '', onClearInitialTool }) {
  const app = useApp();
  const fields = sectionFields(section.id);
  const sys = st.system && st.system.data;
  const sysPending = !st.system;
  let failed = null;
  if (cfg.error && !cfg.loaded)
    failed =
      cfg.error.status === 404
        ? html`<${Unavailable} what="Runtime configuration (GET /api/v1/config)" />`
        : html`<${ErrorNote} title="Couldn't load the settings" error=${cfg.error} onRetry=${onRetry} />`;
  // Until the configuration answers, each list of rows holds a skeleton line
  // per field; a failed read says so once, in place of the first list.
  const missingLocal = localAccountMissing(st);
  const classicSupported = supportsClassic(st);
  const mvSupported = supportsMusicVideo(st);
  const drmPoolSupported = supportsDRMPool(st);
  const remoteStatus = st.wrapper && !(st.wrapper.error?.status > 0) && st.wrapper.data && st.wrapper.data.remote;
  const rateLimit = form.rateLimit || remoteRateLimitState(cfg.base, form.valueOf, remoteStatus, form.lockedKeys);
  let told = false;
  const fieldRows = (list, after, layout) => {
    if (failed) {
      if (told) return null;
      told = true;
      return failed;
    }
    if (!cfg.loaded) return list.length ? html`<${SkeletonRows} n=${Math.min(list.length, 6)} kind="line" />` : null;
    return html`<${FieldRows}
      fields=${list}
      form=${form}
      after=${after}
      layout=${layout}
      noLocalAccount=${missingLocal}
      classicSupported=${classicSupported}
      mvSupported=${mvSupported}
      rateLimit=${rateLimit}
    />`;
  };

  const members = (group) => fields.filter((f) => f.group === group);
  const block = (group, layout, after, extra) => html`<section class="settings-group" aria-labelledby=${'group-' + group}>
    <h3 class="section-title settings-group-title" id=${'group-' + group}>${FIELD_GROUP_LABELS[group]}</h3>
    ${fieldRows(members(group), after, layout)}${extra}
  </section>`;
  switch (section.id) {
    case 'account':
      return html`<${FactRows} section="account" system=${sys} pending=${sysPending} showKeys=${form.showKeys} />
        <${AccountPanel} />
        ${block('catalog')}
        ${block('wrapper')}`;
    case 'lyrics_artwork':
      if (!cfg.loaded) return fieldRows(fields);
      return html`<section class="settings-group" aria-labelledby="covers-title">
          <h3 class="section-title settings-group-title" id="covers-title">${FIELD_GROUP_LABELS.defaults}</h3>
          <div class="lyrics-row lyrics-head" aria-hidden="true"><span>Output</span><span>Size</span><span>Format</span></div>
          <div class="lyrics-row"><span class="cover-default">Default cover</span>${fieldRows(members('defaults'), {}, 'cover-controls')}</div>
          <div class="lyrics-row">${fieldRows(members('embedded'), {}, 'cover-controls')}</div>
        </section>
        ${block('images', 'setting-columns')}
        ${block('motion')}
        <${LyricsRows} form=${form} base=${cfg.base} />`;
    case 'rules':
      return html`<${RulesPanel} rulesData=${st.rules && st.rules.data} offline=${offline} />`;
    case 'music_video':
      return html`<${LocalAccountSectionNotice} show=${!mvSupported} onSignIn=${() => app.navigate(settingsHash('account'))} />
        <${MusicVideoPanel}
          fields=${fields}
          cfg=${cfg}
          form=${form}
          failed=${failed}
          offline=${offline}
          noLocalAccount=${missingLocal}
          mvSupported=${mvSupported}
          drmPoolSupported=${drmPoolSupported}
          drmKindSupported=${(kind) => supportsDRMKind(st, kind)}
        />`;
    case 'quality': {
      const flacTool = findTool(st.upgrades && st.upgrades.data, TOOL_FLAC);
      const alacRepairTool = findTool(st.upgrades && st.upgrades.data, TOOL_ALAC_REPAIR);
      const showPrompt =
        cfg.loaded &&
        shouldShowFlacMigratePrompt({
          baseFormat: cfg.base['download.lossless_format'],
          currentFormat: form.valueOf('download.lossless_format'),
          dismissed: Boolean(form.flacMigrateDismissed),
          flacTool,
        });
      const after = showPrompt
        ? {
            'download.lossless_format': html`<${FlacMigrateInlinePrompt}
              flacTool=${flacTool}
              onOpen=${() => app.navigate(migrationToolHash(TOOL_FLAC))}
              onDismiss=${form.dismissFlacMigratePrompt}
            />`,
          }
        : {};
      const fallback = form.valueOf('download.codec_alternative') !== false;
      return html`<div class="codec-settings" data-first-only=${fallback ? undefined : ''}>
          ${fieldRows(members('codecs').map((f) => f.type === 'list' ? { ...f, help: fallback ? 'Tried in order' : 'Only the first codec will be used' } : f))}
        </div>
        ${block('lossless', 'setting-columns', after)}
        ${cfg.loaded ? html`<${IntegrityRows} form=${form} alacRepairTool=${alacRepairTool} onOpenRepair=${() => app.navigate(migrationToolHash(TOOL_ALAC_REPAIR))} />` : block('integrity')}
        ${block('loudness')}`;
    }
    case 'migrations': {
      const remoteRepairActive = cfg.loaded
        ? alacRepairRemoteActive(cfg.base)
        : alacRepairRemoteActive(st.config && st.config.data && st.config.data.config);
      return html`<${MigrationsPanel} upgradesEntry=${st.upgrades} offline=${offline} remoteRepairActive=${remoteRepairActive} initialTool=${initialTool} onClearInitialTool=${onClearInitialTool} />`;
    }
    case 'files': {
      const storage = sys && Array.isArray(sys.storage) ? sys.storage : null;
      const after = {
        'download.downloads_dir': html`<${FolderStatus} fieldKey="download.downloads_dir" storage=${storage} />`,
        'download.temp_dir': html`<${FolderStatus} fieldKey="download.temp_dir" storage=${storage} />
          <${StorageAdvicePanel}
            sys=${sys}
            offline=${offline}
            dirty=${dirty}
            tempDirLocked=${Boolean(form.lockedKeys && form.lockedKeys['download.temp_dir'])}
            storageSavedSeq=${storageSavedSeq}
            onReloaded=${onReloaded}
          />`,
      };
      return html`<${Notice} role="warning" icon="triangle-alert">
          After a folder or template change, tracks saved under the old names download again.
        </${Notice}>
        ${block('folders', '', after)}
        ${block('names')}
        ${fieldRows(members(undefined))}`;
    }
    case 'jobs':
      return html`<${FactRows} section="jobs" system=${sys} pending=${sysPending} showKeys=${form.showKeys} />
        ${block('behavior')}
        ${block('parallel', 'setting-columns', {}, html`<p class="field-help">Restart the server to apply changes to these limits.</p>`)}
        ${block('failure')}
        ${block('network')}`;
    case 'library_sync':
      return html`<${LocalAccountSectionNotice} show=${missingLocal} onSignIn=${() => app.navigate(settingsHash('account'))} />
        ${block('automatic')}
        <${SyncAccountLines} sync=${st.librarySync && st.librarySync.data} accounts=${st.accounts && st.accounts.data} disabled=${offline || missingLocal} /><${SyncResetAction} sync=${st.librarySync && st.librarySync.data} disabled=${offline || missingLocal} />
        ${block('updates', 'setting-columns', {}, html`<p class="field-help">Set either interval to 0 to stop that schedule.</p>`)}`;
    case 'hooks': {
      return html`<${FactRows} section="hooks" system=${sys} pending=${sysPending} showKeys=${form.showKeys} />
        <${HooksPanel} hooks=${st.hooks && st.hooks.data} outcomes=${st.stats && st.stats.data ? st.stats.data.hooks : []} now=${now} offline=${offline} />`;
    }
    case 'logging':
      return html`<${FactRows} section="logging" system=${sys} pending=${sysPending} showKeys=${form.showKeys} />${fieldRows(fields)}<${LogExportAction} disabled=${offline} />`;
    case 'server':
      return html`<${FactRows} section="server" system=${sys} pending=${sysPending} showKeys=${form.showKeys} extra=${serverFacts(sys, sysPending)} />
        ${SETTINGS_GROUPS.filter((g) => g.section === 'server').map(
          (g) => html`<${Group} key=${g.id} group=${g}>
            ${g.id === 'config_file'
              ? html`<${ConfigFilePanel} persisted=${cfg.persisted} configPath=${sys && sys.startup && sys.startup.config_path} reloadError=${cfg.reloadError} dirty=${dirty} base=${cfg.base} onReloaded=${onReloaded} disabled=${offline} />`
              : fieldRows(fields.filter((f) => f.group === g.id))}
          </${Group}>`,
        )}`;
    default:
      return fieldRows(fields);
  }
}
