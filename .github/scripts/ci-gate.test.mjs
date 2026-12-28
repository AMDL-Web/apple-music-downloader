import assert from 'node:assert/strict';
import test from 'node:test';
import { evaluateRaceShardBalance, requireCI } from './ci-gate.mjs';

function results(go, console, windows_os, gpu_visual = false, prGpuRan = gpu_visual) {
  const job = (run) => ({ result: run ? 'success' : 'skipped' });
  return {
    changes: {
      ...job(true),
      outputs: {
        go: String(go),
        console: String(console),
        windows_os: String(windows_os),
        gpu_visual: String(gpu_visual),
      },
    },
    'gpu-gate': job(prGpuRan),
    unit: job(go), cross: job(go), lint: job(go), scripts: job(go), 'test-heavy': job(go), test: job(go), dist: job(go), docker: job(go), upgrade: job(go), light: job(!go),
    'console-e2e': job(console), 'windows-os': job(windows_os),
  };
}

test('only planned skips are accepted; a main push always needs the browser and PR UI edits require gpu-gate', () => {
  requireCI(results(false, false, false), 'pull_request');
  requireCI(results(true, false, false), 'pull_request');
  requireCI(results(true, false, false, true, true), 'pull_request');
  assert.throws(() => requireCI(results(true, false, false, true, false), 'pull_request'), /gpu-gate/);
  requireCI(results(true, true, true, true, false), 'workflow_dispatch');
  requireCI(results(false, true, false, false, false), 'push');
  requireCI(results(true, true, true, true, false), 'push');
  assert.throws(() => requireCI(results(true, true, false), 'push'), /windows-os/);
  assert.throws(() => requireCI(results(false, false, false), 'push'), /console-e2e/);
  assert.throws(() => requireCI(results(true, false, false), 'workflow_dispatch'));
  for (const key of ['changes', 'gpu-gate', 'windows-os', 'console-e2e', 'test-heavy', 'test', 'unit', 'cross', 'lint', 'scripts', 'dist', 'upgrade', 'docker']) {
    for (const result of ['skipped', 'cancelled', 'failure', undefined]) {
      const needs = results(true, true, true, true, true);
      needs[key].result = result;
      assert.throws(() => requireCI(needs, 'pull_request'), new RegExp(key));
    }
  }
});

test('unknown path outputs and missing dependencies fail closed', () => {
  for (const key of ['go', 'windows_os', 'console', 'gpu_visual']) {
    const needs = results(false, false, false);
    delete needs.changes.outputs[key];
    assert.throws(() => requireCI(needs, 'pull_request'));
  }
  const needs = results(false, true, false);
  delete needs.light;
  assert.throws(() => requireCI(needs, 'pull_request'), /light/);
  assert.throws(() => requireCI({ ...needs, light: { result: 'skipped' } }, 'pull_request'));
});

test('evaluateRaceShardBalance warns only when multi-shard spread and ratio both exceed thresholds', () => {
  const mkJob = (name, seconds, conclusion = 'success') => ({
    name,
    conclusion,
    started_at: '2026-12-28T00:00:00Z',
    completed_at: new Date(Date.parse('2026-12-28T00:00:00Z') + seconds * 1000).toISOString(),
  });
  // Balanced run (spread 40s, ratio 1.26x): stay quiet.
  const balanced = evaluateRaceShardBalance([
    mkJob('Race detector (other 1/3)', 175),
    mkJob('Race detector (other 2/3)', 191),
    mkJob('Race detector (other 3/3)', 151),
  ]);
  assert.equal(balanced.length, 0);

  // Drifted run (PR #825 actuals: 174s / 200s / 111s => spread 89s, ratio 1.80x): warn.
  const drifted = evaluateRaceShardBalance([
    mkJob('CI / Race detector (other 1/3)', 174),
    mkJob('CI / Race detector (other 2/3)', 200),
    mkJob('CI / Race detector (other 3/3)', 111),
  ]);
  assert.equal(drifted.length, 1);
  assert.equal(drifted[0].group, 'other');
  assert.equal(drifted[0].spread, 89);
  assert.match(drifted[0].message, /1\/3=174s, 2\/3=200s, 3\/3=111s/);
  assert.match(drifted[0].message, /PACKAGE_WEIGHTS/);

  // Incomplete or failed shard group never emits a false warning.
  const incomplete = evaluateRaceShardBalance([
    mkJob('Race detector (other 1/3)', 220),
    mkJob('Race detector (other 2/3)', 100),
    mkJob('Race detector (other 3/3)', 90, 'failure'),
  ]);
  assert.equal(incomplete.length, 0);
});
