#!/usr/bin/env node
// Selects the heavy Linux runner for pull requests using a 3-tier fail-safe
// cascade:
//
//   Tier 1: Self-hosted GCP C4D Linux runner (when online on same-repo PRs)
//   Tier 2: Blacksmith 4vCPU runner (same-repo PRs only, while monthly free
//           quota remains; never spent on main pushes or releases)
//   Tier 3: GitHub's free ubuntu-latest runner (always-safe fallback for
//           non-PR events, external forks, offline GCP, or exhausted quota)
//
// When GCP C4D is explicitly enabled (GCP_RUNNER_ENABLED=true) on a same-repo
// PR and no gcp-c4d runner is currently online, this script sets
// `need_gcp_wake=true` so the workflow can fire a non-blocking async start
// request while THIS run immediately proceeds on Tier 2 / Tier 3 with zero
// boot wait.
import { appendFileSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const GITHUB_RUNNER = ['ubuntu-latest'];
export const BLACKSMITH_RUNNER = ['blacksmith-4vcpu-ubuntu-2404'];
export const DEFAULT_GCP_LABEL = 'gcp-c4d';
export const FREE_TIER_2VCPU_MINUTES = 3000;
export const DEFAULT_BUDGET_2VCPU_MINUTES = 2800;
export const COST_PER_2VCPU_MINUTE_USD = 0.004;

function asFiniteNumber(v) {
  return typeof v === 'number' && Number.isFinite(v) ? v : null;
}

function asBool(v) {
  return v === true || String(v || '').trim().toLowerCase() === 'true';
}

function isExplicitlyDisabled(raw) {
  const norm = String(raw || '').trim().toLowerCase();
  return (
    norm === 'false' ||
    norm === '0' ||
    norm === 'no' ||
    norm === 'off' ||
    norm === 'hosted' ||
    norm === 'official'
  );
}

function isExplicitlyEnabled(raw) {
  const norm = String(raw || '').trim().toLowerCase();
  return norm === 'true' || norm === '1' || norm === 'yes' || norm === 'on';
}

function hasLabel(runner, target) {
  if (!runner || !Array.isArray(runner.labels)) return false;
  const want = String(target).toLowerCase();
  return runner.labels.some((l) => {
    const name = typeof l === 'string' ? l : l && typeof l.name === 'string' ? l.name : '';
    return name.toLowerCase() === want;
  });
}

export function findOnlineGcpRunners(payload, requiredLabel = DEFAULT_GCP_LABEL) {
  let list = null;
  if (Array.isArray(payload)) {
    list = payload;
  } else if (payload && typeof payload === 'object' && Array.isArray(payload.runners)) {
    list = payload.runners;
  }
  if (!list) return null;

  const matching = list.filter(
    (r) =>
      r &&
      typeof r === 'object' &&
      String(r.status || '').toLowerCase() === 'online' &&
      hasLabel(r, 'self-hosted') &&
      hasLabel(r, 'Linux') &&
      hasLabel(r, 'X64') &&
      hasLabel(r, requiredLabel),
  );
  const idle = matching.filter((r) => !r.busy);
  return { total: matching.length, idle: idle.length };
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

function probeGcp({
  gcpEnabled = '',
  isOfficialRepo = true,
  isFork = false,
  eventName = 'pull_request',
  hasRunnersProbe = false,
  runnersJson = '',
  runnersProbeError = false,
  gcpLabel = DEFAULT_GCP_LABEL,
}) {
  if (eventName !== 'pull_request' || !asBool(isOfficialRepo) || asBool(isFork)) {
    return { useGcp: false, needWake: false, note: '' };
  }
  if (isExplicitlyDisabled(gcpEnabled)) {
    return { useGcp: false, needWake: false, note: 'gcp=disabled' };
  }
  const wantWakeWhenOffline = isExplicitlyEnabled(gcpEnabled);
  if (!asBool(hasRunnersProbe)) {
    return { useGcp: false, needWake: false, note: '' };
  }
  if (asBool(runnersProbeError)) {
    return { useGcp: false, needWake: false, note: 'gcp=probe-failed' };
  }
  let parsed;
  try {
    parsed = JSON.parse(String(runnersJson || ''));
  } catch {
    return { useGcp: false, needWake: false, note: 'gcp=probe-unparseable' };
  }
  const stats = findOnlineGcpRunners(parsed, gcpLabel);
  if (stats === null) {
    return { useGcp: false, needWake: false, note: 'gcp=probe-unparseable' };
  }
  if (stats.total > 0) {
    return {
      useGcp: true,
      needWake: false,
      note: `gcp-online(${stats.idle}/${stats.total})`,
    };
  }
  return {
    useGcp: false,
    needWake: wantWakeWhenOffline,
    note: wantWakeWhenOffline ? 'gcp=offline(async-wake)' : 'gcp=offline',
  };
}

export function selectRunner({
  eventName = 'pull_request',
  isOfficialRepo = true,
  isFork = false,
  // Tier 1: GCP C4D self-hosted Linux runner
  gcpEnabled = '',
  gcpLabel = DEFAULT_GCP_LABEL,
  hasRunnersProbe = false,
  runnersJson = '',
  runnersProbeError = false,
  // Tier 2: Blacksmith PR-only runner
  enabled = '',
  hasToken = false,
  usageJson = '',
  usageError = false,
  budgetMinutes = DEFAULT_BUDGET_2VCPU_MINUTES,
  blacksmithRunner = BLACKSMITH_RUNNER,
} = {}) {
  const ghResult = (reason, needWake = false) => ({
    heavy_runner: JSON.stringify(GITHUB_RUNNER),
    use_gcp: 'false',
    use_blacksmith: 'false',
    need_gcp_wake: needWake ? 'true' : 'false',
    reason,
  });

  if (eventName !== 'pull_request') {
    return ghResult(`non-pr-event(${eventName || 'unknown'})`);
  }
  if (!asBool(isOfficialRepo)) {
    return ghResult('non-official-repo');
  }
  if (asBool(isFork)) {
    return ghResult('fork-pr');
  }

  // Tier 1: GCP C4D
  const gcp = probeGcp({
    gcpEnabled,
    isOfficialRepo,
    isFork,
    eventName,
    hasRunnersProbe,
    runnersJson,
    runnersProbeError,
    gcpLabel,
  });
  if (gcp.useGcp) {
    return {
      heavy_runner: JSON.stringify(['self-hosted', 'Linux', 'X64', gcpLabel]),
      use_gcp: 'true',
      use_blacksmith: 'false',
      need_gcp_wake: 'false',
      reason: gcp.note,
    };
  }

  const withPrefix = (r) => (gcp.note ? `${gcp.note};${r}` : r);

  // Tier 2: Blacksmith (PR-only)
  if (isExplicitlyDisabled(enabled)) {
    return ghResult(withPrefix('blacksmith-disabled'), gcp.needWake);
  }

  const bsLabels = Array.isArray(blacksmithRunner) ? blacksmithRunner : [String(blacksmithRunner)];
  if (!asBool(hasToken)) {
    return {
      heavy_runner: JSON.stringify(bsLabels),
      use_gcp: 'false',
      use_blacksmith: 'true',
      need_gcp_wake: gcp.needWake ? 'true' : 'false',
      reason: withPrefix('no-token-default-blacksmith'),
    };
  }

  if (asBool(usageError)) {
    return ghResult(withPrefix('quota-check-failed'), gcp.needWake);
  }

  let parsed;
  try {
    parsed = JSON.parse(String(usageJson || ''));
  } catch {
    return ghResult(withPrefix('quota-unparseable'), gcp.needWake);
  }

  const used = extractUsed2vcpuMinutes(parsed);
  if (used === null) {
    return ghResult(withPrefix('quota-unparseable'), gcp.needWake);
  }

  const budget = parseBudgetMinutes(budgetMinutes);
  const roundedUsed = Math.round(used * 10) / 10;
  if (used >= budget) {
    return {
      ...ghResult(withPrefix(`quota-exhausted(${roundedUsed}/${budget})`), gcp.needWake),
      used_minutes: roundedUsed,
    };
  }

  return {
    heavy_runner: JSON.stringify(bsLabels),
    use_gcp: 'false',
    use_blacksmith: 'true',
    need_gcp_wake: gcp.needWake ? 'true' : 'false',
    reason: withPrefix(`quota-ok(${roundedUsed}/${budget})`),
    used_minutes: roundedUsed,
  };
}

function readOptionalFile(filePath) {
  if (!filePath) return { text: '', err: false };
  try {
    return { text: readFileSync(filePath, 'utf8'), err: false };
  } catch {
    return { text: '', err: true };
  }
}

if (process.argv[1] && process.argv[1] === fileURLToPath(import.meta.url)) {
  const mode = process.argv[2] || '';
  const runnersFile = process.env.RUNNERS_FILE || '';
  const runnersRead = runnersFile ? readOptionalFile(runnersFile) : { text: '', err: false };
  const runnersProbeError = asBool(process.env.RUNNERS_PROBE_ERROR) || runnersRead.err;

  if (mode === '--check-gcp-online') {
    const gcp = probeGcp({
      gcpEnabled: process.env.GCP_RUNNER_ENABLED || '',
      isOfficialRepo: process.env.IS_OFFICIAL_REPO !== 'false',
      isFork: process.env.IS_FORK === 'true',
      eventName: process.env.EVENT_NAME || process.env.GITHUB_EVENT_NAME || '',
      hasRunnersProbe: Boolean(runnersFile) || asBool(process.env.HAS_RUNNERS_PROBE),
      runnersJson: runnersRead.text,
      runnersProbeError,
      gcpLabel: process.env.GCP_RUNNER_LABEL || DEFAULT_GCP_LABEL,
    });
    if (process.env.GITHUB_OUTPUT) {
      appendFileSync(process.env.GITHUB_OUTPUT, `gcp_online=${gcp.useGcp ? 'true' : 'false'}\n`);
    }
    console.log(`gcp-probe: gcp_online=${gcp.useGcp} (${gcp.note || 'skipped'})`);
    process.exit(0);
  }

  const usageFile = process.env.USAGE_FILE || '';
  const usageRead = usageFile ? readOptionalFile(usageFile) : { text: '', err: false };

  const decision = selectRunner({
    eventName: process.env.EVENT_NAME || process.env.GITHUB_EVENT_NAME || '',
    isOfficialRepo: process.env.IS_OFFICIAL_REPO !== 'false',
    isFork: process.env.IS_FORK === 'true',
    gcpEnabled: process.env.GCP_RUNNER_ENABLED || '',
    gcpLabel: process.env.GCP_RUNNER_LABEL || DEFAULT_GCP_LABEL,
    hasRunnersProbe: Boolean(runnersFile) || asBool(process.env.HAS_RUNNERS_PROBE),
    runnersJson: runnersRead.text,
    runnersProbeError,
    enabled: process.env.BLACKSMITH_ENABLED || '',
    hasToken: process.env.HAS_TOKEN === 'true',
    usageJson: usageRead.text,
    usageError: process.env.USAGE_ERROR === 'true' || usageRead.err,
    budgetMinutes: process.env.BLACKSMITH_BUDGET_MINUTES || '',
  });

  const out = [
    `heavy_runner=${decision.heavy_runner}`,
    `use_gcp=${decision.use_gcp}`,
    `use_blacksmith=${decision.use_blacksmith}`,
    `need_gcp_wake=${decision.need_gcp_wake}`,
    `reason=${decision.reason}`,
  ].join('\n') + '\n';

  if (process.env.GITHUB_OUTPUT) {
    appendFileSync(process.env.GITHUB_OUTPUT, out);
  }
  console.log(
    `runner-select: heavy_runner=${decision.heavy_runner} use_gcp=${decision.use_gcp} use_blacksmith=${decision.use_blacksmith} need_gcp_wake=${decision.need_gcp_wake} reason=${decision.reason}`,
  );
}
