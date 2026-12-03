#!/usr/bin/env node
// Selects whether heavy CI/Release Linux jobs run on Blacksmith or fall back
// to GitHub's free ubuntu-latest runner.
//
// Fallback triggers (fail-safe to ubuntu-latest):
//   1. BLACKSMITH_ENABLED=false|0 (repository variable kill switch)
//   2. External fork PRs (protect org quota and secrets)
//   3. Month-to-date Blacksmith usage >= budget (default 2800 of 3000 free
//      2vCPU-equivalent minutes) when BLACKSMITH_ORG_TOKEN is configured
//   4. Blacksmith usage query error/timeout/unparseable output when a token
//      is configured (never stall CI waiting on an exhausted runner pool)
//
// When BLACKSMITH_ORG_TOKEN is unset on a same-repo run, Blacksmith is enabled
// without quota polling until the maintainer configures the org token.
import { appendFileSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const GITHUB_RUNNER = 'ubuntu-latest';
export const BLACKSMITH_RUNNER = 'blacksmith-4vcpu-ubuntu-2404';
export const FREE_TIER_2VCPU_MINUTES = 3000;
export const DEFAULT_BUDGET_2VCPU_MINUTES = 2800;
export const COST_PER_2VCPU_MINUTE_USD = 0.004;

function asFiniteNumber(v) {
  return typeof v === 'number' && Number.isFinite(v) ? v : null;
}

function extractFromObject(obj) {
  if (!obj || typeof obj !== 'object' || Array.isArray(obj)) return null;

  const remaining = asFiniteNumber(obj.free_tier_remaining_minutes);
  if (remaining !== null) {
    return Math.max(0, FREE_TIER_2VCPU_MINUTES - remaining);
  }

  // `blacksmith usage` reports billing_minutes as vCPU-weighted, platform-
  // adjusted minutes (1 wall-minute on a 2vCPU x64 Linux runner = 2).
  const billing = asFiniteNumber(obj.billing_minutes);
  if (billing !== null) {
    return billing / 2;
  }

  for (const key of [
    'estimated_cost_usd',
    'total_cost_usd',
    'compute_cost_usd',
    'estimated_cost',
    'cost_usd',
    'total_estimated_cost',
  ]) {
    const cost = asFiniteNumber(obj[key]);
    if (cost !== null) {
      return cost / COST_PER_2VCPU_MINUTE_USD;
    }
  }

  const billable = asFiniteNumber(obj.billable_minutes);
  if (billable !== null) {
    return billable / 2;
  }

  return null;
}

function sumRows(rows) {
  if (!Array.isArray(rows)) return null;
  if (rows.length === 0) return 0;
  let total = 0;
  let matched = false;
  for (const row of rows) {
    const used = extractFromObject(row);
    if (used !== null) {
      total += used;
      matched = true;
    }
  }
  return matched ? total : null;
}

// extractUsed2vcpuMinutes returns the month-to-date 2vCPU-equivalent minutes
// from a parsed `blacksmith usage --format json` payload, or null if the
// payload shape is unrecognized.
export function extractUsed2vcpuMinutes(payload) {
  if (!payload || typeof payload !== 'object') return null;

  const direct = extractFromObject(payload);
  if (direct !== null) return direct;

  for (const nestedKey of ['summary', 'totals', 'usage', 'usage_metrics']) {
    const nested = extractFromObject(payload[nestedKey]);
    if (nested !== null) return nested;
  }

  for (const listKey of ['daily', 'days', 'rows', 'breakdown', 'items']) {
    const summed = sumRows(payload[listKey]);
    if (summed !== null) return summed;
  }

  return null;
}

export function parseBudgetMinutes(raw) {
  if (raw === undefined || raw === null || String(raw).trim() === '') {
    return DEFAULT_BUDGET_2VCPU_MINUTES;
  }
  const n = Number(String(raw).trim());
  if (!Number.isFinite(n) || n < 0) {
    return DEFAULT_BUDGET_2VCPU_MINUTES;
  }
  return n;
}

export function selectRunner({
  enabled = '',
  isFork = false,
  hasToken = false,
  usageJson = '',
  usageError = false,
  budgetMinutes = DEFAULT_BUDGET_2VCPU_MINUTES,
  blacksmithRunner = BLACKSMITH_RUNNER,
} = {}) {
  const normEnabled = String(enabled).trim().toLowerCase();
  if (normEnabled === 'false' || normEnabled === '0' || normEnabled === 'no') {
    return { heavy_runner: GITHUB_RUNNER, use_blacksmith: 'false', reason: 'disabled-by-var' };
  }

  const fork = isFork === true || String(isFork).trim().toLowerCase() === 'true';
  if (fork) {
    return { heavy_runner: GITHUB_RUNNER, use_blacksmith: 'false', reason: 'fork-pr' };
  }

  if (!hasToken) {
    return {
      heavy_runner: blacksmithRunner,
      use_blacksmith: 'true',
      reason: 'no-token-default-blacksmith',
    };
  }

  if (usageError) {
    return { heavy_runner: GITHUB_RUNNER, use_blacksmith: 'false', reason: 'quota-check-failed' };
  }

  let parsed;
  try {
    parsed = JSON.parse(String(usageJson || ''));
  } catch {
    return { heavy_runner: GITHUB_RUNNER, use_blacksmith: 'false', reason: 'quota-unparseable' };
  }

  const used = extractUsed2vcpuMinutes(parsed);
  if (used === null) {
    return { heavy_runner: GITHUB_RUNNER, use_blacksmith: 'false', reason: 'quota-unparseable' };
  }

  const budget = parseBudgetMinutes(budgetMinutes);
  const roundedUsed = Math.round(used * 10) / 10;
  if (used >= budget) {
    return {
      heavy_runner: GITHUB_RUNNER,
      use_blacksmith: 'false',
      reason: `quota-exhausted(${roundedUsed}/${budget})`,
      used_minutes: roundedUsed,
    };
  }

  return {
    heavy_runner: blacksmithRunner,
    use_blacksmith: 'true',
    reason: `quota-ok(${roundedUsed}/${budget})`,
    used_minutes: roundedUsed,
  };
}

if (process.argv[1] && process.argv[1] === fileURLToPath(import.meta.url)) {
  let usageJson = '';
  const usageFile = process.env.USAGE_FILE;
  if (usageFile) {
    try {
      usageJson = readFileSync(usageFile, 'utf8');
    } catch {
      usageJson = '';
    }
  }

  const decision = selectRunner({
    enabled: process.env.BLACKSMITH_ENABLED || '',
    isFork: process.env.IS_FORK === 'true',
    hasToken: process.env.HAS_TOKEN === 'true',
    usageJson,
    usageError: process.env.USAGE_ERROR === 'true',
    budgetMinutes: process.env.BLACKSMITH_BUDGET_MINUTES || '',
  });

  const out = [
    `heavy_runner=${decision.heavy_runner}`,
    `use_blacksmith=${decision.use_blacksmith}`,
    `reason=${decision.reason}`,
  ].join('\n') + '\n';

  if (process.env.GITHUB_OUTPUT) {
    appendFileSync(process.env.GITHUB_OUTPUT, out);
  }
  console.log(`runner-select: heavy_runner=${decision.heavy_runner} use_blacksmith=${decision.use_blacksmith} reason=${decision.reason}`);
}
