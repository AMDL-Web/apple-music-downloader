import test from 'node:test';
import assert from 'node:assert/strict';

import {
  TOOL_FASTSTART,
  TOOL_FLAC,
  TOOL_ALAC_REPAIR,
  orderedTools,
  visibleTools,
  toolRowSummary,
  toolRowStat,
  flacReviewCategories,
  migrationStartAction,
  shouldShowFlacMigratePrompt,
  migrationDomainView,
} from '../static/js/lib/migrations.js';
import { domainView } from '../static/js/lib/domains.js';
import { SETTINGS_SECTIONS } from '../static/js/lib/settings-sections.js';

test('Settings includes Migrations section and canonical tool ordering', () => {
  assert.ok(SETTINGS_SECTIONS.some((s) => s.id === 'migrations' && s.board));
  const ordered = orderedTools({
    tools: [
      { id: TOOL_ALAC_REPAIR, state: 'idle' },
      { id: TOOL_FLAC, state: 'idle' },
      { id: 'custom-tool', state: 'idle' },
      { id: TOOL_FASTSTART, state: 'idle' },
    ],
  });
  assert.deepEqual(
    ordered.map((t) => t.id),
    [TOOL_FASTSTART, TOOL_FLAC, TOOL_ALAC_REPAIR, 'custom-tool'],
  );
  assert.equal(migrationStartAction(TOOL_ALAC_REPAIR, { actionable: 2 }, false).label, 'Repair 2 tracks');
  assert.match(toolRowSummary({ id: TOOL_ALAC_REPAIR, state: 'done', last_run: { migrated: 3 } }), /3 tracks repaired/);
});

test('ALAC to FLAC pre-conversion review surfaces damaged sources, existing FLACs, and hook DB sync', () => {
  const probe = {
    scanned: 12,
    actionable: 4,
    compliant: 5,
    damaged_sources: 2,
    damaged_files: [{ path: '/music/a.m4a', damaged_escape_frames: 3 }],
    existing_flac: 1,
    existing_flac_files: ['/music/b.m4a'],
    db_path_sync: 2,
    db_path_sync_files: ['/music/c.flac', '/music/d.flac'],
  };
  const cats = flacReviewCategories(probe);
  assert.deepEqual(
    cats.map((c) => c.id),
    ['damaged', 'existing', 'sync'],
  );
  assert.match(cats[0].explain, /not strictly lossless/i);
  assert.equal(migrationStartAction(TOOL_FLAC, probe, false).label, 'Convert 4 tracks');

  const syncOnly = { scanned: 5, actionable: 0, compliant: 5, db_path_sync: 3, db_path_sync_files: [] };
  const syncAct = migrationStartAction(TOOL_FLAC, syncOnly, false);
  assert.equal(syncAct.mode, 'sync');
  assert.equal(syncAct.label, 'Sync 3 DB paths');
  assert.equal(syncAct.disabled, false);

  const clean = { scanned: 5, actionable: 0, compliant: 5, db_path_sync: 0 };
  assert.equal(migrationStartAction(TOOL_FLAC, clean, false).mode, 'clean');
});

test('FLAC inline migration prompt shows on switch or active run and suppresses when compliant', () => {
  assert.equal(
    shouldShowFlacMigratePrompt({ baseFormat: 'alac', currentFormat: 'flac', dismissed: false, flacTool: { id: TOOL_FLAC, state: 'idle' } }),
    true,
  );
  assert.equal(
    shouldShowFlacMigratePrompt({
      baseFormat: 'alac',
      currentFormat: 'flac',
      dismissed: false,
      flacTool: { id: TOOL_FLAC, state: 'idle', probe: { actionable: 0, db_path_sync: 0 } },
    }),
    false,
  );
  assert.equal(
    shouldShowFlacMigratePrompt({
      baseFormat: 'flac',
      currentFormat: 'flac',
      dismissed: true,
      flacTool: { id: TOOL_FLAC, state: 'running' },
    }),
    true,
  );
});

test('migrations domain view reflects running, failed, and actionable counts', () => {
  const running = domainView('migrations', {
    upgrades: {
      data: {
        tools: [{ id: TOOL_FLAC, state: 'running', progress: { processed: 3, total: 10, bytes_done: 30, bytes_total: 100 } }],
      },
      okAt: Date.now(),
    },
  });
  assert.equal(running.tag.label, 'Running');
  assert.equal(running.viz.kind, 'meter');
  assert.equal(toolRowStat({ id: TOOL_FLAC, state: 'running', progress: { processed: 3, total: 10, bytes_done: 30, bytes_total: 100 } }).text, '30%');
  assert.match(toolRowSummary({ id: TOOL_FLAC, state: 'running', progress: { processed: 3, total: 10 } }), /Processed 3 of 10/);

  const failed = migrationDomainView({
    upgrades: { data: { tools: [{ id: TOOL_FASTSTART, state: 'failed', last_error: 'permission denied' }] }, okAt: Date.now() },
  });
  assert.equal(failed.role, 'warning');
  assert.equal(failed.tag.label, 'Failed');
});

test('migrationDomainView and visibleTools hide inactive remote ALAC repair so card count matches panel', () => {
  const allThree = {
    tools: [
      { id: TOOL_FASTSTART, state: 'idle' },
      { id: TOOL_FLAC, state: 'idle' },
      { id: TOOL_ALAC_REPAIR, state: 'idle' },
    ],
  };
  assert.deepEqual(
    visibleTools(allThree, { remoteRepairActive: false }).map((t) => t.id),
    [TOOL_FASTSTART, TOOL_FLAC],
  );
  const inactiveView = migrationDomainView({
    upgrades: { data: allThree, okAt: Date.now() },
    config: { data: { config: { download: { check_integrity: true, alac_repair_remote_enabled: false, alac_repair_remote_url: '' } } } },
  });
  assert.equal(inactiveView.figure.value, '2');
  assert.equal(inactiveView.figure.unit, 'tools');
  assert.equal(inactiveView.note.text, 'Faststart M4A · ALAC to FLAC');
  assert.equal(inactiveView.summary.text, '2 tools ready');

  const activeView = migrationDomainView({
    upgrades: { data: allThree, okAt: Date.now() },
    config: {
      data: {
        config: {
          download: { check_integrity: true, alac_repair_remote_enabled: true, alac_repair_remote_url: 'https://repair.example' },
        },
      },
    },
  });
  assert.equal(activeView.figure.value, '3');
  assert.equal(activeView.note.text, 'Faststart M4A · ALAC to FLAC · ALAC repair');
  assert.equal(activeView.summary.text, '3 tools ready');

  // R10: Deep-linking ?section=migrations&tool=alac-remote-repair-v1 keeps head count consistent with panel.
  const deepLinkedView = migrationDomainView(
    {
      upgrades: { data: allThree, okAt: Date.now() },
      config: { data: { config: { download: { check_integrity: true, alac_repair_remote_enabled: false, alac_repair_remote_url: '' } } } },
    },
    { initialTool: TOOL_ALAC_REPAIR, remoteRepairActive: false },
  );
  assert.equal(deepLinkedView.figure.value, '3');
  assert.equal(deepLinkedView.note.text, 'Faststart M4A · ALAC to FLAC · ALAC repair');
  assert.equal(deepLinkedView.summary.text, '3 tools ready');
});
