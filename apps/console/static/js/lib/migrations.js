// Pure state, copy and view models for Settings -> Migrations and the
// Migration Guide dialog. Keeps every decision testable under node --test.

import { count, bytes } from './format.js';
import { frame, plural } from './domain-frame.js';
import { alacRepairRemoteActive } from './settings.js';

export const TOOL_FASTSTART = 'faststart-m4a-v1';
export const TOOL_FLAC = 'alac-to-flac-v1';
export const TOOL_ALAC_REPAIR = 'alac-remote-repair-v1';

export const SCOPES = [
  { value: 'db', label: 'Library database' },
  { value: 'dir', label: 'Downloads folder' },
];

export const COVER_MODES = [
  { value: 'all_jpeg', label: 'Convert all to JPEG' },
  { value: 'oversized', label: 'Oversized >16 MiB only' },
  { value: 'none', label: 'Keep original' },
];

export const TOOL_META = {
  [TOOL_FASTSTART]: {
    id: TOOL_FASTSTART,
    title: 'Faststart M4A layout',
    shortTitle: 'Faststart M4A',
    icon: 'zap',
    overview: 'Move MP4 metadata to the front of existing M4A files for instant playback.',
    steps: 3,
    facts: [
      { role: 'success', title: 'Lossless audio & metadata', body: 'Copies audio and tags verbatim without re-encoding.' },
      { role: 'warning', title: 'File hashes change', body: 'Byte order changes, so backup and sync tools re-transfer updated files.' },
      { role: 'info', title: 'Modified timestamps', body: 'Preserving mtime keeps Recently Added order intact in media servers.' },
      { role: 'info', title: 'Atomic & cancellable', body: 'Writes to a temp file beside each track and can be cancelled anytime.' },
    ],
  },
  [TOOL_FLAC]: {
    id: TOOL_FLAC,
    title: 'ALAC to FLAC conversion',
    shortTitle: 'ALAC to FLAC',
    icon: 'disc',
    overview: 'Convert existing lossless ALAC tracks to FLAC and sync paths in amdl.db.',
    steps: 4,
    facts: [
      { role: 'success', title: 'Pure-Go lossless conversion', body: 'Decodes ALAC and encodes FLAC directly with tags, artwork, and lyrics.' },
      { role: 'warning', title: 'Replaces .m4a with .flac', body: 'Removes each old .m4a only after verifying audio MD5 and updating amdl.db.' },
      { role: 'info', title: 'Embedded cover safety', body: 'FLAC limits covers to 16 MiB; JPEG conversion keeps covers compact and safe.' },
      { role: 'info', title: 'Safe background run', body: 'Atmos and AAC stay .m4a; existing .flac files are never overwritten.' },
    ],
  },
  [TOOL_ALAC_REPAIR]: {
    id: TOOL_ALAC_REPAIR,
    title: 'ALAC lossless repair',
    shortTitle: 'ALAC repair',
    icon: 'zap',
    overview: 'Scan database records or a folder to restore damaged ALAC frames losslessly via the configured v2 service.',
    steps: 3,
    facts: [
      { role: 'success', title: 'Zero-trust local verification', body: 'Verifies challenge proof SHA-256, surviving high bits, and post-patch decode before touching disk.' },
      { role: 'info', title: 'Only damaged samples change', body: 'Rewrites only corrupted escape-frame tail bits and clears AlacBroken with zero mdat shift.' },
      { role: 'info', title: 'Database or folder scope', body: 'Repair damaged tracks recorded in amdl.db or scan any folder of .m4a files containing an ISRC tag.' },
      { role: 'info', title: 'Atomic & cancellable', body: 'Writes to a temp file beside each track, preserves mtime, and skips unmatched tracks safely.' },
    ],
  },
};

export function toolMeta(id) {
  return (
    TOOL_META[id] || {
      id,
      title: id,
      shortTitle: id,
      icon: 'layers',
      overview: 'Optional library migration tool.',
      steps: 3,
      facts: [],
    }
  );
}

/** Whether a tool is currently scanning or executing. */
export function isToolActive(tool) {
  return Boolean(tool && (tool.state === 'scanning' || tool.state === 'running'));
}

/** Whether a tool's latest probe confirmed everything is already up to date. */
export function isToolCompliant(tool) {
  if (!tool || !tool.probe) return false;
  return (tool.probe.actionable || 0) === 0 && (tool.probe.db_path_sync || 0) === 0;
}

/** Finds a tool snapshot by ID from a GET /api/v1/system/upgrades payload. */
export function findTool(upgradesData, id) {
  const list = upgradesData && Array.isArray(upgradesData.tools) ? upgradesData.tools : [];
  return list.find((t) => t && t.id === id) || null;
}

/** Ordered tool list, always surfacing known tools in canonical order. */
export function orderedTools(upgradesData) {
  const list = upgradesData && Array.isArray(upgradesData.tools) ? upgradesData.tools : [];
  const byId = new Map(list.filter((t) => t && t.id).map((t) => [t.id, t]));
  const order = [TOOL_FASTSTART, TOOL_FLAC, TOOL_ALAC_REPAIR];
  const out = [];
  for (const id of order) {
    if (byId.has(id)) {
      out.push(byId.get(id));
      byId.delete(id);
    }
  }
  for (const t of byId.values()) out.push(t);
  return out;
}

/** Tools shown in Settings -> Migrations and counted in its status card. */
export function visibleTools(upgradesData, { remoteRepairActive = false, initialTool = '' } = {}) {
  return orderedTools(upgradesData).filter(
    (t) =>
      t.id !== TOOL_ALAC_REPAIR ||
      remoteRepairActive ||
      isToolActive(t) ||
      t.state === 'failed' ||
      initialTool === TOOL_ALAC_REPAIR,
  );
}

/** Progress fraction 0..1 when a tool is scanning or running. */
export function toolProgressFraction(tool) {
  const p = tool && tool.progress;
  if (!p) return 0;
  if (p.bytes_total > 0 && p.bytes_done > 0) return Math.min(1, p.bytes_done / p.bytes_total);
  if (p.total > 0) return Math.min(1, (p.processed || 0) / p.total);
  return 0;
}

/** One-line subtitle for a tool row in Settings -> Migrations. */
export function toolRowSummary(tool) {
  const meta = toolMeta(tool && tool.id);
  if (!tool) return meta.overview;
  if (tool.state === 'scanning') {
    const p = tool.progress;
    return p && p.total > 0 ? `Scanning ${count(p.processed || 0)} of ${count(p.total)} tracks…` : 'Scanning library headers…';
  }
  if (tool.state === 'running') {
    const p = tool.progress;
    if (p && p.total > 0) {
      const base = `Processed ${count(p.processed || 0)} of ${count(p.total)}`;
      return p.rate_bytes_per_sec > 0 ? `${base} · ${bytes(p.rate_bytes_per_sec)}/s` : base;
    }
    return 'Migration running…';
  }
  if (tool.state === 'failed') {
    return tool.last_error || (tool.last_run && tool.last_run.last_error) || 'Last run failed; open guide to inspect and retry.';
  }
  if (tool.state === 'cancelled') {
    const r = tool.last_run;
    return r ? `Cancelled after ${plural(r.migrated || 0, 'track', 'tracks')}; safe to resume anytime.` : 'Cancelled; safe to resume anytime.';
  }
  if (tool.state === 'done' && tool.last_run) {
    const r = tool.last_run;
    const parts = [];
    const doneVerb = tool.id === TOOL_ALAC_REPAIR ? 'repaired' : 'converted';
    if (r.migrated > 0) parts.push(`${plural(r.migrated, 'track', 'tracks')} ${doneVerb}`);
    if (r.synced > 0) parts.push(`${plural(r.synced, 'DB path', 'DB paths')} synced`);
    if (r.failed > 0) parts.push(`${count(r.failed)} failed`);
    return parts.length ? parts.join(' · ') : 'All scanned tracks are up to date.';
  }
  if (tool.probe) {
    const pr = tool.probe;
    if (isToolCompliant(tool)) return 'All scanned tracks are already compliant.';
    const parts = [];
    if (pr.actionable > 0) {
      parts.push(`${plural(pr.actionable, 'track', 'tracks')} ready${pr.estimated_bytes > 0 ? ` · ${bytes(pr.estimated_bytes)}` : ''}`);
    }
    if (pr.db_path_sync > 0) parts.push(`${plural(pr.db_path_sync, 'DB path', 'DB paths')} to sync`);
    return parts.join(' · ');
  }
  return meta.overview;
}

/** Compact right-aligned status token for a tool row: {text, role}. */
export function toolRowStat(tool) {
  if (!tool) return null;
  if (tool.state === 'scanning') return { text: 'Scanning…', role: 'info' };
  if (tool.state === 'running') {
    const p = tool.progress;
    const pct = p && p.total > 0 ? `${Math.round(toolProgressFraction(tool) * 100)}%` : 'Running…';
    return { text: pct, role: 'info' };
  }
  if (tool.state === 'failed') return { text: 'Failed', role: 'danger' };
  if (tool.state === 'cancelled') return { text: 'Cancelled', role: 'warning' };
  if (tool.state === 'done') return { text: 'Done', role: 'success' };
  if (tool.probe) {
    if (isToolCompliant(tool)) return { text: 'Up to date', role: 'success' };
    const total = (tool.probe.actionable || 0) + (tool.probe.db_path_sync || 0);
    return { text: `${count(total)} ready`, role: 'info' };
  }
  return null;
}

/** Review tabs for ALAC -> FLAC Step 4 based on the latest probe summary. */
export function flacReviewCategories(probe) {
  if (!probe) return [];
  const out = [];
  if ((probe.damaged_sources || 0) > 0) {
    out.push({
      id: 'damaged',
      label: `Damaged ALAC (${count(probe.damaged_sources)})`,
      role: 'warning',
      icon: 'triangle-alert',
      explain: 'Apple Music delivered damaged ALAC frames; transcoded FLAC is not strictly lossless.',
      items: (probe.damaged_files || []).map((f) => ({
        path: f.path,
        meta: f.damaged_escape_frames ? plural(f.damaged_escape_frames, 'frame', 'frames') : f.patched_packets ? `${count(f.patched_packets)} patched` : 'Source damaged',
      })),
    });
  }
  if ((probe.existing_flac || 0) > 0) {
    out.push({
      id: 'existing',
      label: `Existing FLAC (${count(probe.existing_flac)})`,
      role: 'neutral',
      icon: 'hard-drive',
      explain: 'Matching .flac files already exist beside these .m4a tracks and will be skipped.',
      items: (probe.existing_flac_files || []).map((path) => ({ path, meta: 'Skip' })),
    });
  }
  if ((probe.db_path_sync || 0) > 0) {
    out.push({
      id: 'sync',
      label: `Hook DB sync (${count(probe.db_path_sync)})`,
      role: 'success',
      icon: 'circle-check',
      explain: 'Tracks converted outside AMDL will have their .flac paths synced in amdl.db.',
      items: (probe.db_path_sync_files || []).map((path) => ({ path, meta: 'Sync DB' })),
    });
  }
  return out;
}

/** Primary CTA label and state for the migration guide's start step. */
export function migrationStartAction(toolId, probe, scanning) {
  if (scanning) return { label: 'Scanning…', disabled: true, mode: 'scanning' };
  if (!probe) return { label: 'Start migration', disabled: false, mode: 'run' };
  const actionable = probe.actionable || 0;
  const syncCount = probe.db_path_sync || 0;
  if (actionable > 0) {
    const verb = toolId === TOOL_FLAC ? 'Convert' : toolId === TOOL_ALAC_REPAIR ? 'Repair' : 'Migrate';
    return { label: `${verb} ${plural(actionable, 'track', 'tracks')}`, disabled: false, mode: 'run' };
  }
  if (syncCount > 0) {
    return { label: `Sync ${plural(syncCount, 'DB path', 'DB paths')}`, disabled: false, mode: 'sync' };
  }
  return { label: 'All up to date', disabled: true, mode: 'clean' };
}

/**
 * Whether Settings -> Quality should show the inline ALAC-to-FLAC migration
 * guide prompt beneath download.lossless_format.
 */
export function shouldShowFlacMigratePrompt({ baseFormat, currentFormat, dismissed, flacTool }) {
  if (isToolActive(flacTool)) return true;
  if (dismissed) return false;
  if (currentFormat !== 'flac') return false;
  if (baseFormat === 'flac' && flacTool && isToolCompliant(flacTool)) return false;
  if (flacTool && isToolCompliant(flacTool)) return false;
  return baseFormat !== 'flac' || Boolean(flacTool && flacTool.probe && !isToolCompliant(flacTool));
}

/** Status board / section head view for Settings -> Migrations. */
export function migrationDomainView(s, ctx = {}) {
  const e = s.upgrades;
  const v = frame('migrations', e, ctx);
  if (v.state !== 'ok') return v;
  const remoteRepairActive =
    typeof ctx.remoteRepairActive === 'boolean'
      ? ctx.remoteRepairActive
      : alacRepairRemoteActive(s.config && s.config.data && s.config.data.config);
  const tools = visibleTools(e.data, { remoteRepairActive, initialTool: ctx.initialTool || '' });
  const active = tools.find(isToolActive);
  if (active) {
    const p = active.progress;
    const frac = toolProgressFraction(active);
    const meta = toolMeta(active.id);
    const running = active.state === 'running';
    return {
      ...v,
      tag: { icon: 'dot', role: 'info', label: running ? 'Running' : 'Scanning', pulse: true },
      figure:
        p && p.total > 0
          ? { value: `${count(p.processed || 0)}/${count(p.total)}`, unit: running ? 'tracks' : 'scanned' }
          : { value: running ? 'Running' : 'Scanning', word: true },
      viz: p && p.total > 0 ? { kind: 'meter', fraction: frac, role: 'info', label: `${Math.round(frac * 100)}%`, valuetext: `${Math.round(frac * 100)}% complete` } : null,
      note: { text: meta.title },
      summary: { text: `${meta.shortTitle} · ${running ? `${Math.round(frac * 100)}%` : 'Scanning…'}`, role: 'info' },
    };
  }
  const failed = tools.find((t) => t.state === 'failed');
  if (failed) {
    const meta = toolMeta(failed.id);
    return {
      ...v,
      role: 'warning',
      tag: { icon: 'triangle-alert', role: 'warning', label: 'Failed' },
      figure: { value: meta.shortTitle, word: true },
      viz: null,
      note: { text: failed.last_error || 'Open guide to inspect and retry', role: 'warning' },
      detail: `${meta.shortTitle} failed`,
      summary: { text: `${meta.shortTitle} failed`, role: 'warning' },
    };
  }
  const pending = tools.reduce((sum, t) => sum + ((t.probe && ((t.probe.actionable || 0) + (t.probe.db_path_sync || 0))) || 0), 0);
  if (pending > 0) {
    return {
      ...v,
      tag: { icon: 'layers', role: 'neutral', label: plural(tools.length, 'tool', 'tools') },
      figure: { value: count(pending), unit: pending === 1 ? 'track ready' : 'tracks ready' },
      viz: null,
      note: { text: 'Optional lossless library upgrades' },
      summary: { text: `${plural(pending, 'track', 'tracks')} ready` },
    };
  }
  const noteText = tools.map((t) => toolMeta(t.id).shortTitle).join(' · ');
  return {
    ...v,
    tag: { icon: 'circle-check', role: 'success', label: 'Ready' },
    figure: { value: count(tools.length), unit: tools.length === 1 ? 'tool' : 'tools' },
    viz: null,
    note: noteText ? { text: noteText } : null,
    summary: { text: `${plural(tools.length, 'tool', 'tools')} ready` },
  };
}
