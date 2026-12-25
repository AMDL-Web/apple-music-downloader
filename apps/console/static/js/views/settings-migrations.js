// Settings -> Migrations panel and stepped Migration Guide dialog.
// Hosts faststart-m4a-v1 and alac-to-flac-v1 with read-only header probing,
// pre-conversion review (damaged ALAC, existing .flac, hook DB path sync),
// live progress polling, background continuation, and clean cancellation.

import { html, useState, useEffect, useRef, useCallback } from '../ui/preact.js';
import { scanUpgrade, runUpgrade, cancelUpgrade } from '../api.js';
import { pollStatus, refreshStatus } from '../ui/system-status.js';
import {
  TOOL_FLAC,
  TOOL_ALAC_REPAIR,
  SCOPES,
  COVER_MODES,
  toolMeta,
  isToolActive,
  isToolCompliant,
  orderedTools,
  toolProgressFraction,
  toolRowSummary,
  toolRowStat,
  flacReviewCategories,
  migrationStartAction,
} from '../lib/migrations.js';
import { count, bytes } from '../lib/format.js';
import { settingsHash } from '../lib/route.js';
import { useApp, Button, Icon, Notice, Segmented, SkeletonRows, ErrorNote } from '../ui/components.js';
import { Dialog } from '../ui/dialogs.js';

const POLL_MS = 800;

/** Inline prompt under download.lossless_format when switching to FLAC. */
export function FlacMigrateInlinePrompt({ flacTool, onOpen, onDismiss }) {
  const active = isToolActive(flacTool);
  const label = active ? 'View progress' : 'Open migration guide';
  const text = active
    ? 'ALAC to FLAC conversion is running in the background.'
    : 'Existing ALAC tracks stay .m4a until converted with the migration tool.';
  return html`<div class="flac-migrate-prompt" data-state=${active ? 'active' : 'idle'}>
    <${Icon} name="layers" size="sm" />
    <span class="flac-migrate-prompt-text">${text}</span>
    <${Button}
      variant="secondary"
      size="sm"
      className="flac-migrate-prompt-btn"
      room=${['Open migration guide', 'View progress']}
      onClick=${onOpen}
    >${label}</${Button}>
    ${!active && onDismiss
      ? html`<${Button} variant="ghost" size="sm" icon="x" className="field-warning-dismiss" aria-label="Dismiss migration hint" onClick=${onDismiss} />`
      : null}
  </div>`;
}

/** Inline prompt under Integrity settings when remote lossless ALAC repair is active. */
export function AlacRepairInlinePrompt({ tool, onOpen }) {
  const active = isToolActive(tool);
  const label = active ? 'View progress' : 'Open repair tool';
  const countReady = tool && tool.probe ? tool.probe.actionable || 0 : 0;
  const text = active
    ? 'Remote lossless ALAC repair is running in the background.'
    : countReady > 0
      ? `${count(countReady)} damaged ALAC ${countReady === 1 ? 'file' : 'files'} ready for lossless repair.`
      : 'Scan damaged ALAC files in your library database or a folder for lossless repair.';
  return html`<div class="flac-migrate-prompt" data-state=${active ? 'active' : 'idle'}>
    <${Icon} name="zap" size="sm" />
    <span class="flac-migrate-prompt-text">${text}</span>
    <${Button}
      variant="secondary"
      size="sm"
      className="flac-migrate-prompt-btn"
      room=${['Open repair tool', 'View progress']}
      onClick=${onOpen}
    >${label}</${Button}>
  </div>`;
}

/** Settings -> Migrations section body. */
export function MigrationsPanel({ upgradesEntry, offline, remoteRepairActive = false, initialTool = '', onClearInitialTool }) {
  const app = useApp();
  const [openToolId, setOpenToolId] = useState(initialTool || '');
  const allTools = orderedTools(upgradesEntry && upgradesEntry.data);
  const tools = allTools.filter(
    (t) => t.id !== TOOL_ALAC_REPAIR || remoteRepairActive || isToolActive(t) || t.state === 'failed' || initialTool === TOOL_ALAC_REPAIR,
  );
  const anyActive = tools.some(isToolActive);

  useEffect(() => {
    if (initialTool) setOpenToolId(initialTool);
  }, [initialTool]);

  const refresh = useCallback(() => refreshStatus('upgrades'), []);

  // Fast polls share the tab's read. A mutation starts a fresh one.
  useEffect(() => {
    if (!anyActive || offline) return undefined;
    const t = setInterval(() => pollStatus('upgrades'), POLL_MS);
    return () => clearInterval(t);
  }, [anyActive, offline]);

  const closeDialog = () => {
    setOpenToolId('');
    if (onClearInitialTool) onClearInitialTool();
  };

  if (upgradesEntry && upgradesEntry.error && !upgradesEntry.data) {
    return html`<${ErrorNote} title="Couldn't load migration tools" error=${upgradesEntry.error} onRetry=${() => refreshStatus('upgrades')} />`;
  }
  if (!upgradesEntry || !upgradesEntry.data) {
    return html`<${SkeletonRows} n=${2} kind="line" />`;
  }
  if (tools.length === 0) {
    return html`<p class="small">No optional library migration tools are registered on this server.</p>`;
  }

  const activeTool = openToolId ? tools.find((t) => t.id === openToolId) || null : null;

  return html`<div class="migrations-panel">
    <p class="migrations-sub">Optional, non-destructive library tools you can inspect first and run in the background.</p>
    <ul class="migration-list" aria-label="Library migration tools">
      ${tools.map((tool) => {
        const meta = toolMeta(tool.id);
        const active = isToolActive(tool);
        const stat = toolRowStat(tool);
        const iconRole =
          tool.state === 'failed'
            ? 'danger'
            : tool.state === 'done' || isToolCompliant(tool)
              ? 'success'
              : active
                ? 'info'
                : 'neutral';
        return html`<li key=${tool.id} class="migration-row" data-tool=${tool.id} data-state=${tool.state}>
          <span class="migration-row-icon" data-role=${iconRole}>
            <${Icon} name=${tool.state === 'failed' ? 'triangle-alert' : tool.state === 'done' || isToolCompliant(tool) ? 'circle-check' : meta.icon} />
          </span>
          <span class="migration-row-main">
            <span class="migration-row-title">${meta.title}</span>
            <span class="migration-row-sub">${toolRowSummary(tool)}</span>
          </span>
          ${stat ? html`<span class="migration-row-stat num" data-role=${stat.role}>${stat.text}</span>` : null}
          <${Button}
            variant="secondary"
            size="sm"
            room=${['Open guide', 'View progress']}
            disabled=${offline}
            onClick=${() => setOpenToolId(tool.id)}
          >${active ? 'View progress' : 'Open guide'}</${Button}>
        </li>`;
      })}
    </ul>
    ${activeTool
      ? html`<${MigrationGuideDialog}
          tool=${activeTool}
          offline=${offline}
          onRefresh=${refresh}
          onClose=${closeDialog}
          toast=${app.toast}
        />`
      : null}
  </div>`;
}

function initialStepFor(tool, totalSteps) {
  if (!tool) return 0;
  if (tool.state === 'failed' || tool.state === 'cancelled') return totalSteps - 1;
  return 0;
}

function MigrationGuideDialog({ tool, offline, onRefresh, onClose, toast }) {
  const meta = toolMeta(tool.id);
  const isFlac = tool.id === TOOL_FLAC;
  const isAlacRepair = tool.id === TOOL_ALAC_REPAIR;
  const totalSteps = meta.steps;
  const [step, setStep] = useState(() => initialStepFor(tool, totalSteps));
  const [scope, setScope] = useState(() => (tool.options && tool.options.scope) || (tool.probe && tool.probe.scope) || 'db');
  const [dir, setDir] = useState(() => (tool.options && tool.options.dir) || '');
  const [preserveMtime, setPreserveMtime] = useState(() => (tool.options && tool.options.preserve_mtime !== undefined ? Boolean(tool.options.preserve_mtime) : true));
  const [coverMode, setCoverMode] = useState(() => (tool.options && tool.options.cover_mode) || 'all_jpeg');
  const [reviewTab, setReviewTab] = useState('');
  const [busy, setBusy] = useState('');
  const [err, setErr] = useState('');
  const autoScanned = useRef(false);

  const buildOpts = useCallback(
    () => ({
      scope,
      preserve_mtime: preserveMtime,
      ...(isFlac ? { cover_mode: coverMode } : {}),
      ...(isAlacRepair && scope === 'dir' && dir.trim() ? { dir: dir.trim() } : {}),
    }),
    [scope, preserveMtime, isFlac, coverMode, isAlacRepair, dir],
  );

  const triggerScan = useCallback(
    async (optsOverride) => {
      if (offline) return;
      setErr('');
      setBusy('scan');
      try {
        await scanUpgrade(tool.id, optsOverride || buildOpts());
        await onRefresh();
      } catch (e) {
        setErr((e && e.message) || 'Could not start library scan.');
      } finally {
        setBusy('');
      }
    },
    [offline, tool.id, buildOpts, onRefresh],
  );

  // Trigger an initial non-blocking header scan if no probe exists yet.
  useEffect(() => {
    if (autoScanned.current) return;
    if (!tool.probe && !isToolActive(tool) && tool.state === 'idle' && !offline) {
      autoScanned.current = true;
      triggerScan();
    }
  }, [tool.id, tool.probe, tool.state, offline, triggerScan]);

  const handleScopeChange = (nextScope) => {
    setScope(nextScope);
    if (!isToolActive(tool) && (!tool.probe || tool.probe.scope !== nextScope)) {
      triggerScan({ ...buildOpts(), scope: nextScope });
    }
  };

  const handleStart = async () => {
    if (offline || busy) return;
    setErr('');
    setBusy('run');
    try {
      await runUpgrade(tool.id, buildOpts());
      await onRefresh();
    } catch (e) {
      setErr((e && e.message) || 'Could not start migration.');
    } finally {
      setBusy('');
    }
  };

  const handleCancel = async () => {
    if (offline || busy) return;
    setErr('');
    setBusy('cancel');
    try {
      await cancelUpgrade(tool.id);
      await onRefresh();
      if (toast) toast({ message: `${meta.shortTitle} cancelled` });
    } catch (e) {
      setErr((e && e.message) || 'Could not cancel migration.');
    } finally {
      setBusy('');
    }
  };

  const running = tool.state === 'running';
  const scanning = tool.state === 'scanning';
  const doneView = !running && !scanning && tool.state === 'done' && Boolean(tool.last_run) && step === totalSteps;

  // Automatically transition into the completion view when a run finishes while the guide is open.
  const wasRunning = useRef(running);
  useEffect(() => {
    if (wasRunning.current && !running && (tool.state === 'done' || tool.state === 'cancelled' || tool.state === 'failed')) {
      setStep(totalSteps);
    }
    wasRunning.current = running;
  }, [running, tool.state, totalSteps]);

  const probe = tool.probe;
  const startAct = migrationStartAction(tool.id, probe, scanning);
  const categories = isFlac ? flacReviewCategories(probe) : [];
  const activeCat = categories.find((c) => c.id === reviewTab) || categories[0] || null;
  const inOutcome = running || doneView || ((tool.state === 'cancelled' || tool.state === 'failed') && step === totalSteps);

  return html`<${Dialog}
    name="migration-guide"
    className="sheet migration-dialog"
    labelledBy="migration-dialog-title"
    onClose=${onClose}
  >
    <div class="migration-dialog-head">
      <div class="migration-dialog-title-row">
        <span class="migration-dialog-eyebrow">${inOutcome ? meta.shortTitle : `Step ${step + 1} of ${totalSteps}`}</span>
        <${Button} variant="ghost" size="sm" icon="x" aria-label="Close migration guide" onClick=${onClose} />
      </div>
      <h2 id="migration-dialog-title" class="card-title migration-dialog-title">${meta.title}</h2>
      <p class="migration-dialog-sub">
        ${running
          ? 'Running safely in the background; you can close this window anytime.'
          : doneView
            ? 'Migration finished. Summary of updated tracks below.'
            : step === 0
              ? meta.overview
              : step === 1
                ? 'Review what changes on disk before starting.'
                : step === 2
                  ? 'Choose which files to include and how to handle metadata.'
                  : probe && probe.damaged_sources > 0
                    ? 'Inspect source-damaged ALAC tracks and skipped items before converting.'
                    : 'Confirm the scan summary and start conversion.'}
      </p>
    </div>

    <div class="migration-dialog-body">
      ${err ? html`<${Notice} role="danger" icon="circle-x">${err}</${Notice}>` : null}

      ${running
        ? html`<${RunningStage} tool=${tool} />`
        : inOutcome
          ? html`<${OutcomeStage} tool=${tool} />`
          : step === 0
            ? html`<${OverviewStage} tool=${tool} isFlac=${isFlac} isAlacRepair=${isAlacRepair} scanning=${scanning} onRescan=${() => triggerScan()} disabled=${offline || Boolean(busy)} />`
            : step === 1
              ? html`<${SafetyStage} facts=${meta.facts} />`
              : step === 2
                ? html`<${OptionsStage}
                    isFlac=${isFlac}
                    isAlacRepair=${isAlacRepair}
                    scope=${scope}
                    onScope=${handleScopeChange}
                    dir=${dir}
                    onDir=${setDir}
                    onRescan=${() => triggerScan()}
                    preserveMtime=${preserveMtime}
                    onPreserveMtime=${setPreserveMtime}
                    coverMode=${coverMode}
                    onCoverMode=${setCoverMode}
                    probe=${probe}
                    scanning=${scanning}
                  />`
                : html`<${FlacReviewStage}
                    probe=${probe}
                    scanning=${scanning}
                    categories=${categories}
                    activeCat=${activeCat}
                    onSelectTab=${setReviewTab}
                    scope=${scope}
                    preserveMtime=${preserveMtime}
                    coverMode=${coverMode}
                  />`}
    </div>

    <div class="migration-dialog-foot">
      <div class="migration-foot-left">
        ${running
          ? html`<${Button}
              variant="ghost"
              size="sm"
              room=${['Cancel migration', 'Cancelling…']}
              disabled=${offline || busy === 'cancel'}
              onClick=${handleCancel}
            >${busy === 'cancel' ? 'Cancelling…' : 'Cancel migration'}</${Button}>`
          : inOutcome
            ? html`<${Button} variant="secondary" onClick=${() => setStep(totalSteps - 1)}>Review options</${Button}>`
            : step > 0
              ? html`<${Button} variant="secondary" onClick=${() => setStep((s) => Math.max(0, s - 1))}>Previous</${Button}>`
              : html`<${Button} variant="ghost" onClick=${onClose}>Close</${Button}>`}
      </div>

      ${!inOutcome
        ? html`<div class="migration-dots" aria-hidden="true">
            ${Array.from({ length: totalSteps }, (_, i) => html`<span key=${i} class="migration-dot" data-state=${i === step ? 'active' : i < step ? 'done' : 'idle'}></span>`)}
          </div>`
        : null}

      <div class="migration-foot-right">
        ${running
          ? html`<${Button} variant="primary" onClick=${onClose}>Continue in background</${Button}>`
          : inOutcome
            ? html`<${Button} variant="primary" onClick=${onClose}>Done</${Button}>`
            : step < totalSteps - 1
              ? html`<${Button} variant="primary" onClick=${() => setStep((s) => Math.min(totalSteps - 1, s + 1))}>Next</${Button}>`
              : startAct.mode === 'clean'
                ? html`<${Button} variant="primary" onClick=${onClose}>Done</${Button}>`
                : html`<${Button}
                    variant="primary"
                    room=${[startAct.label, 'Starting…']}
                    disabled=${offline || startAct.disabled || busy === 'run'}
                    onClick=${handleStart}
                  >${busy === 'run' ? 'Starting…' : startAct.label}</${Button}>`}
      </div>
    </div>
  </${Dialog}>`;
}

function OverviewStage({ tool, isFlac, isAlacRepair = false, scanning, onRescan, disabled }) {
  const probe = tool.probe;
  const p = tool.progress;
  return html`<div class="migration-stage">
    <div class="migration-status-slot">
      ${scanning
        ? html`<span class="migration-status-text" data-role="info">
            <span class="pulse" aria-hidden="true"></span>
            <span>${p && p.total > 0 ? `Scanning headers: ${count(p.processed || 0)} / ${count(p.total)} tracks…` : 'Scanning library headers…'}</span>
          </span>`
        : probe
          ? html`<span class="migration-status-text" data-role=${isToolCompliant(tool) ? 'success' : 'info'}>
              <${Icon} name=${isToolCompliant(tool) ? 'circle-check' : 'layers'} size="sm" />
              <span class="num">
                ${isToolCompliant(tool)
                  ? `${count(probe.scanned)} scanned · all compliant`
                  : `${count(probe.actionable)} / ${count(probe.scanned)} ready${probe.estimated_bytes > 0 ? ` · ${bytes(probe.estimated_bytes)}` : ''}${probe.db_path_sync > 0 ? ` · ${count(probe.db_path_sync)} DB sync` : ''}`}
              </span>
            </span>`
          : html`<span class="migration-status-text">Not scanned yet.</span>`}
      <${Button} variant="ghost" size="sm" icon="rotate" room=${['Rescan', 'Scanning…']} disabled=${disabled || scanning} onClick=${onRescan}>
        ${scanning ? 'Scanning…' : 'Rescan'}
      </${Button}>
    </div>

    ${isAlacRepair
      ? html`<div class="migration-visual" aria-label="Verified lossless ALAC tail repair flow">
          <div class="migration-flow">
            <span class="migration-flow-node" data-tone="muted"><strong>.m4a</strong> <span>Damaged ALAC</span></span>
            <span class="migration-flow-arrow" aria-hidden="true">→</span>
            <span class="migration-flow-node" data-tone="accent"><strong>.m4a</strong> <span>v2 verified lossless</span></span>
          </div>
          <p class="migration-visual-caption">Only corrupted escape-frame tail bits are patched; containers, tags, artwork, and lyrics stay intact.</p>
        </div>`
      : isFlac
      ? html`<div class="migration-visual" aria-label="Container conversion from ALAC M4A to FLAC">
          <div class="migration-flow">
            <span class="migration-flow-node" data-tone="muted"><strong>.m4a</strong> <span>ALAC</span></span>
            <span class="migration-flow-arrow" aria-hidden="true">→</span>
            <span class="migration-flow-node" data-tone="accent"><strong>.flac</strong> <span>FLAC + tags + cover + lyrics</span></span>
          </div>
          <p class="migration-visual-caption">Dolby Atmos and AAC files stay untouched as .m4a.</p>
        </div>`
      : html`<div class="migration-visual" aria-label="MP4 container byte layout before and after faststart">
          <div class="migration-track-row">
            <span class="migration-track-label">Before</span>
            <span class="migration-track-bar">
              <span class="migration-seg" data-kind="ftyp" style=${{ '--w': '1' }}>ftyp</span>
              <span class="migration-seg" data-kind="mdat" style=${{ '--w': '7' }}>mdat (audio)</span>
              <span class="migration-seg" data-kind="moov-old" style=${{ '--w': '2' }}>moov</span>
            </span>
          </div>
          <div class="migration-track-row">
            <span class="migration-track-label">After</span>
            <span class="migration-track-bar">
              <span class="migration-seg" data-kind="ftyp" style=${{ '--w': '1' }}>ftyp</span>
              <span class="migration-seg" data-kind="moov" style=${{ '--w': '2' }}>moov</span>
              <span class="migration-seg" data-kind="free" style=${{ '--w': '1' }}>free</span>
              <span class="migration-seg" data-kind="mdat" style=${{ '--w': '6' }}>mdat (audio)</span>
            </span>
          </div>
          <p class="migration-visual-caption">Players read track metadata immediately without seeking to the end of the file.</p>
        </div>`}
  </div>`;
}

function SafetyStage({ facts }) {
  return html`<ul class="migration-facts">
    ${facts.map(
      (f) => html`<li key=${f.title} class="migration-fact">
        <span class="migration-fact-dot" data-role=${f.role} aria-hidden="true"></span>
        <div class="migration-fact-text">
          <strong>${f.title}</strong>
          <p>${f.body}</p>
        </div>
      </li>`,
    )}
  </ul>`;
}

function OptionsStage({ isFlac, isAlacRepair = false, scope, onScope, dir = '', onDir, onRescan, preserveMtime, onPreserveMtime, coverMode, onCoverMode, probe, scanning }) {
  const scopeOptions = isAlacRepair
    ? [
        { value: 'db', label: 'Database damaged records' },
        { value: 'dir', label: 'Selected folder' },
      ]
    : SCOPES;
  return html`<div class="migration-options">
    <div class="migration-option-row" data-wide="">
      <div class="migration-option-text">
        <span class="migration-option-label">Library scope</span>
        <span class="migration-option-help">${isAlacRepair ? 'Repair damaged ALAC records in amdl.db or recursively scan a folder of .m4a files.' : 'Scan tracked library records or every matching file in downloads_dir.'}</span>
      </div>
      <${Segmented} label="Library scope" size="sm" options=${scopeOptions} value=${scope} onChange=${onScope} />
    </div>

    ${isAlacRepair && scope === 'dir'
      ? html`<div class="migration-option-row" data-wide="">
          <div class="migration-option-text">
            <label class="migration-option-label" for="mig-repair-dir">Folder path</label>
            <span class="migration-option-help">Optional. Leave blank to scan the downloads folder.</span>
          </div>
          <div class="probe-row">
            <input
              id="mig-repair-dir"
              type="text"
              class="field-input mono"
              value=${dir}
              placeholder="Leave blank to scan the downloads folder"
              autocomplete="off"
              spellcheck="false"
              onInput=${(e) => onDir && onDir(e.currentTarget.value)}
            />
            <${Button} variant="secondary" size="sm" className="probe-btn" disabled=${scanning} onClick=${onRescan}>
              ${scanning ? 'Scanning…' : 'Scan'}
            </${Button}>
          </div>
        </div>`
      : null}

    <div class="migration-option-row">
      <div class="migration-option-text">
        <label class="migration-option-label" for="mig-preserve-mtime">Preserve modified time</label>
        <span class="migration-option-help">Keep original timestamps so media servers retain Recently Added order.</span>
      </div>
      <input
        id="mig-preserve-mtime"
        type="checkbox"
        role="switch"
        class="field-switch"
        checked=${preserveMtime}
        onChange=${(e) => onPreserveMtime(e.currentTarget.checked)}
      />
    </div>

    ${isFlac
      ? html`<div class="migration-option-row" data-wide="">
          <div class="migration-option-text">
            <span class="migration-option-label">Embedded covers</span>
            <span class="migration-option-help">FLAC caps embedded pictures at 16 MiB; JPEG avoids oversized PNG errors.</span>
          </div>
          <${Segmented} label="Embedded covers" size="sm" options=${COVER_MODES} value=${coverMode} onChange=${onCoverMode} />
        </div>`
      : null}

    <div class="migration-status-slot migration-options-summary">
      ${scanning
        ? html`<span class="migration-status-text" data-role="info"><span class="pulse" aria-hidden="true"></span><span>Updating scan for selected scope…</span></span>`
        : probe
          ? html`<span class="migration-status-text num">
              ${count(probe.actionable)} actionable · ${count(probe.compliant)} compliant${probe.oversized_covers > 0 ? ` · ${count(probe.oversized_covers)} covers >16 MiB` : ''}
            </span>`
          : html`<span class="migration-status-text">Ready to scan and run.</span>`}
    </div>
  </div>`;
}

function FlacReviewStage({ probe, scanning, categories, activeCat, onSelectTab, scope, preserveMtime, coverMode }) {
  const coverLabel = (COVER_MODES.find((c) => c.value === coverMode) || COVER_MODES[0]).label;
  return html`<div class="migration-review">
    <div class="migration-metrics">
      <div class="migration-metric">
        <span class="migration-metric-label">Convert</span>
        <span class="migration-metric-value num" data-role=${probe && probe.actionable > 0 ? 'info' : 'success'}>
          ${scanning ? 'Scanning…' : probe ? count(probe.actionable) : '—'}
        </span>
      </div>
      ${probe && probe.damaged_sources > 0
        ? html`<div class="migration-metric">
            <span class="migration-metric-label">Damaged ALAC</span>
            <span class="migration-metric-value num" data-role="warning">${count(probe.damaged_sources)}</span>
          </div>`
        : null}
      ${probe && probe.existing_flac > 0
        ? html`<div class="migration-metric">
            <span class="migration-metric-label">Existing FLAC</span>
            <span class="migration-metric-value num">${count(probe.existing_flac)}</span>
          </div>`
        : null}
      ${probe && probe.db_path_sync > 0
        ? html`<div class="migration-metric">
            <span class="migration-metric-label">DB path sync</span>
            <span class="migration-metric-value num" data-role="success">${count(probe.db_path_sync)}</span>
          </div>`
        : null}
    </div>

    ${categories.length === 0
      ? html`<div class="migration-clean">
          <${Icon} name="circle-check" />
          <div>
            <strong>No exceptions detected</strong>
            <p>All actionable tracks are clean lossless ALAC files with no conflicting .flac paths.</p>
          </div>
        </div>`
      : html`<div class="migration-findings">
          ${categories.length > 1
            ? html`<div class="migration-tabs" role="tablist" aria-label="Pre-conversion findings">
                ${categories.map(
                  (c) => html`<button
                    key=${c.id}
                    type="button"
                    role="tab"
                    class="migration-tab"
                    aria-selected=${String(activeCat && activeCat.id === c.id)}
                    data-role=${c.role}
                    onClick=${() => onSelectTab(c.id)}
                  >${c.label}</button>`,
                )}
              </div>`
            : html`<div class="migration-tab-single" data-role=${activeCat.role}>
                <${Icon} name=${activeCat.icon} size="sm" />
                <span>${activeCat.label}</span>
              </div>`}

          ${activeCat
            ? html`<div class="migration-explain" data-role=${activeCat.role}>
                  <${Icon} name=${activeCat.icon} size="sm" />
                  <span>${activeCat.explain}</span>
                </div>
                <ul class="migration-file-list">
                  ${activeCat.items.map(
                    (it) => html`<li key=${it.path} class="migration-file-item">
                      <span class="migration-file-path mono" title=${it.path}>${it.path}</span>
                      <span class="migration-file-meta num">${it.meta}</span>
                    </li>`,
                  )}
                </ul>`
            : null}
        </div>`}

    <p class="migration-recap">
      Scope: ${scope === 'dir' ? 'Downloads folder' : 'Library database'} · mtime: ${preserveMtime ? 'Preserved' : 'Updated'} · Covers: ${coverLabel}
    </p>
  </div>`;
}

function RunningStage({ tool }) {
  const p = tool.progress || {};
  const frac = toolProgressFraction(tool);
  const pct = Math.round(frac * 100);
  return html`<div class="migration-running">
    <div class="migration-progress-head">
      <span class="num">${p.total > 0 ? `${count(p.processed || 0)} of ${count(p.total)} tracks` : 'Working…'}</span>
      <span class="num">${pct}%${p.rate_bytes_per_sec > 0 ? ` · ${bytes(p.rate_bytes_per_sec)}/s` : ''}</span>
    </div>
    <div class="pbar" role="progressbar" aria-valuemin="0" aria-valuemax="100" aria-valuenow=${pct}>
      <span class="jprog-live" style=${{ '--w': String(frac) }}></span>
    </div>
    <div class="migration-progress-stats num">
      <span data-role="success">${count(p.migrated || 0)} converted</span>
      <span>${count(p.skipped || 0)} skipped</span>
      ${p.failed > 0 ? html`<span data-role="danger">${count(p.failed)} failed</span>` : null}
    </div>
    <p class="migration-current-item mono" title=${p.current_item || ''}>${p.current_item || 'Preparing next track…'}</p>
  </div>`;
}

function OutcomeStage({ tool }) {
  const r = tool.last_run;
  const role = tool.state === 'failed' ? 'danger' : tool.state === 'cancelled' ? 'warning' : 'success';
  const icon = role === 'danger' ? 'circle-x' : role === 'warning' ? 'triangle-alert' : 'circle-check';
  const heading =
    tool.state === 'failed'
      ? 'Migration stopped with an error'
      : tool.state === 'cancelled'
        ? 'Migration cancelled'
        : 'Migration complete';
  return html`<div class="migration-outcome">
    <div class="migration-outcome-head" data-role=${role}>
      <${Icon} name=${icon} />
      <strong>${heading}</strong>
    </div>
    ${r
      ? html`<div class="migration-metrics">
          <div class="migration-metric">
            <span class="migration-metric-label">Converted</span>
            <span class="migration-metric-value num" data-role="success">${count(r.migrated || 0)}</span>
          </div>
          ${r.synced > 0
            ? html`<div class="migration-metric">
                <span class="migration-metric-label">DB synced</span>
                <span class="migration-metric-value num" data-role="success">${count(r.synced)}</span>
              </div>`
            : null}
          <div class="migration-metric">
            <span class="migration-metric-label">Skipped</span>
            <span class="migration-metric-value num">${count(r.skipped || 0)}</span>
          </div>
          ${r.failed > 0
            ? html`<div class="migration-metric">
                <span class="migration-metric-label">Failed</span>
                <span class="migration-metric-value num" data-role="danger">${count(r.failed)}</span>
              </div>`
            : null}
        </div>`
      : null}
    ${tool.last_error || (r && r.last_error)
      ? html`<${Notice} role="danger" icon="circle-x">${tool.last_error || r.last_error}</${Notice}>`
      : null}
  </div>`;
}

export function migrationToolHash(toolId) {
  return settingsHash('migrations', '', { tool: toolId });
}
