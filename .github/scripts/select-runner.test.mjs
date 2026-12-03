import assert from 'node:assert/strict';
import test from 'node:test';

import {
  BLACKSMITH_RUNNER,
  DEFAULT_BUDGET_2VCPU_MINUTES,
  GITHUB_RUNNER,
  extractUsed2vcpuMinutes,
  parseBudgetMinutes,
  selectRunner,
} from './select-runner.mjs';

test('manual kill switch forces ubuntu-latest regardless of token or quota', () => {
  for (const val of ['false', 'FALSE', '0', 'no']) {
    const r = selectRunner({ enabled: val, hasToken: false });
    assert.equal(r.heavy_runner, GITHUB_RUNNER);
    assert.equal(r.use_blacksmith, 'false');
    assert.equal(r.reason, 'disabled-by-var');
  }
});

test('fork PRs always fall back to ubuntu-latest', () => {
  const r = selectRunner({ isFork: true, hasToken: false });
  assert.equal(r.heavy_runner, GITHUB_RUNNER);
  assert.equal(r.use_blacksmith, 'false');
  assert.equal(r.reason, 'fork-pr');
});

test('same-repo run without org token defaults to Blacksmith', () => {
  const r = selectRunner({ hasToken: false });
  assert.equal(r.heavy_runner, BLACKSMITH_RUNNER);
  assert.equal(r.use_blacksmith, 'true');
  assert.equal(r.reason, 'no-token-default-blacksmith');
});

test('uses Blacksmith when billing_minutes is under budget and falls back at or over budget', () => {
  // 5,000 billing_minutes = 2,500 2vCPU-equivalent minutes (< 2,800 budget).
  const ok = selectRunner({
    hasToken: true,
    usageJson: JSON.stringify({ summary: { billing_minutes: 5000 } }),
  });
  assert.equal(ok.heavy_runner, BLACKSMITH_RUNNER);
  assert.equal(ok.use_blacksmith, 'true');
  assert.equal(ok.used_minutes, 2500);

  // 5,600 billing_minutes = 2,800 2vCPU-equivalent minutes (>= 2,800 budget).
  const full = selectRunner({
    hasToken: true,
    usageJson: JSON.stringify({ summary: { billing_minutes: 5600 } }),
  });
  assert.equal(full.heavy_runner, GITHUB_RUNNER);
  assert.equal(full.use_blacksmith, 'false');
  assert.match(full.reason, /^quota-exhausted/);
});

test('extractUsed2vcpuMinutes supports remaining minutes, cost USD, and daily rows', () => {
  assert.equal(extractUsed2vcpuMinutes({ free_tier_remaining_minutes: 100 }), 2900);
  assert.equal(extractUsed2vcpuMinutes({ estimated_cost_usd: 10.0 }), 2500);
  assert.equal(
    extractUsed2vcpuMinutes({
      daily: [{ billing_minutes: 1200 }, { billing_minutes: 800 }],
    }),
    1000,
  );
  assert.equal(extractUsed2vcpuMinutes({ daily: [] }), 0);
  assert.equal(extractUsed2vcpuMinutes({ unknown: true }), null);
});

test('fails safe to ubuntu-latest on usage query error or malformed JSON', () => {
  const err = selectRunner({ hasToken: true, usageError: true });
  assert.equal(err.heavy_runner, GITHUB_RUNNER);
  assert.equal(err.use_blacksmith, 'false');
  assert.equal(err.reason, 'quota-check-failed');

  const bad = selectRunner({ hasToken: true, usageJson: 'not-json' });
  assert.equal(bad.heavy_runner, GITHUB_RUNNER);
  assert.equal(bad.use_blacksmith, 'false');
  assert.equal(bad.reason, 'quota-unparseable');
});

test('parseBudgetMinutes accepts valid overrides and falls back on invalid values', () => {
  assert.equal(parseBudgetMinutes(''), DEFAULT_BUDGET_2VCPU_MINUTES);
  assert.equal(parseBudgetMinutes('2500'), 2500);
  assert.equal(parseBudgetMinutes('0'), 0);
  assert.equal(parseBudgetMinutes('-5'), DEFAULT_BUDGET_2VCPU_MINUTES);
  assert.equal(parseBudgetMinutes('abc'), DEFAULT_BUDGET_2VCPU_MINUTES);
});
