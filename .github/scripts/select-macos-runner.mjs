#!/usr/bin/env node
// Selects whether macOS desktop packaging races the repository's self-hosted
// macOS runner ([self-hosted, macOS, amdl-macos]) in parallel with GitHub's
// hosted macos-latest runner, or runs directly on macos-latest alone.
//
// Direct hosted-only triggers (skip self-hosted leg, no race overhead):
//   1. MACOS_SELF_HOSTED_ENABLED=false|0|no|off|hosted|official (kill switch)
//   2. Non-official repository (forks never touch self-hosted runners)
//   3. Disallowed event (only maintainer-triggered workflow_call / workflow_dispatch)
//   4. Missing MACOS_RUNNER_PROBE_TOKEN (unless MACOS_SELF_HOSTED_ENABLED=force)
//   5. Runners API probe failure, timeout, or unparseable JSON
//   6. No online self-hosted macOS runner matching the required label
//
// When use_self_hosted=true, desktop.yml dispatches both macos-latest and
// [self-hosted, macOS, amdl-macos] in parallel, adopts whichever finishes first
// with a verified desktop-macOS artifact, and cancels the slower run immediately.
import { appendFileSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const GITHUB_MACOS_RUNNER = 'macos-latest';
export const AVREA_MACOS_RUNNER = 'avrea-macos-latest-8-vcpu';
export const DEFAULT_SELF_HOSTED_LABEL = 'amdl-macos';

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

function hasLabel(runner, target) {
  if (!runner || !Array.isArray(runner.labels)) return false;
  const want = String(target).toLowerCase();
  return runner.labels.some((l) => {
    const name = typeof l === 'string' ? l : l && typeof l.name === 'string' ? l.name : '';
    return name.toLowerCase() === want;
  });
}

export function findOnlineMacOSRunners(payload, requiredLabel = DEFAULT_SELF_HOSTED_LABEL) {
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
      hasLabel(r, 'macOS') &&
      hasLabel(r, requiredLabel),
  );
  const idle = matching.filter((r) => !r.busy);
  return { total: matching.length, idle: idle.length };
}

function probeSelfHosted({ enabled, hasToken, runnersJson, probeError, requiredLabel }) {
  const normEnabled = String(enabled || '').trim().toLowerCase();
  if (isExplicitlyDisabled(normEnabled)) {
    return { available: false, reason: 'self-hosted-disabled' };
  }
  if (!hasToken) {
    if (normEnabled === 'force' || normEnabled === 'always') {
      return { available: true, reason: 'forced-by-var-without-token' };
    }
    return { available: false, reason: 'no-probe-token' };
  }
  if (probeError) {
    return { available: false, reason: 'probe-failed' };
  }
  let parsed;
  try {
    parsed = JSON.parse(String(runnersJson || ''));
  } catch {
    return { available: false, reason: 'probe-unparseable' };
  }
  const stats = findOnlineMacOSRunners(parsed, requiredLabel);
  if (stats === null) {
    return { available: false, reason: 'probe-unparseable' };
  }
  if (stats.total === 0) {
    return { available: false, reason: 'self-hosted-offline' };
  }
  return {
    available: true,
    reason:
      stats.idle > 0
        ? `self-hosted-online(idle=${stats.idle}/${stats.total})`
        : `self-hosted-online(busy=${stats.total})`,
  };
}

export function selectMacOSRunner({
  enabled = '',
  avreaEnabled = '',
  isOfficialRepo = true,
  isAllowedEvent = true,
  hasToken = false,
  runnersJson = '',
  probeError = false,
  requiredLabel = DEFAULT_SELF_HOSTED_LABEL,
} = {}) {
  const official = isOfficialRepo === true || String(isOfficialRepo).trim().toLowerCase() === 'true';
  if (!official) {
    return {
      use_self_hosted: 'false',
      use_worker: 'false',
      worker_runners: '',
      fallback_on_unavailable: 'false',
      macos_mode: 'hosted',
      macos_runner: GITHUB_MACOS_RUNNER,
      reason: 'non-official-repo',
    };
  }

  const allowed = isAllowedEvent === true || String(isAllowedEvent).trim().toLowerCase() === 'true';
  if (!allowed) {
    return {
      use_self_hosted: 'false',
      use_worker: 'false',
      worker_runners: '',
      fallback_on_unavailable: 'false',
      macos_mode: 'hosted',
      macos_runner: GITHUB_MACOS_RUNNER,
      reason: 'disallowed-event',
    };
  }

  const useAvrea = !isExplicitlyDisabled(avreaEnabled);
  const selfHosted = probeSelfHosted({ enabled, hasToken, runnersJson, probeError, requiredLabel });

  if (useAvrea && selfHosted.available) {
    return {
      use_self_hosted: 'true',
      use_worker: 'true',
      worker_runners: 'avrea,self-hosted',
      fallback_on_unavailable: 'true',
      macos_mode: 'avrea-race',
      macos_runner: AVREA_MACOS_RUNNER,
      reason: `avrea+${selfHosted.reason}`,
    };
  }

  if (useAvrea) {
    return {
      use_self_hosted: 'false',
      use_worker: 'true',
      worker_runners: 'avrea',
      fallback_on_unavailable: 'true',
      macos_mode: 'avrea',
      macos_runner: AVREA_MACOS_RUNNER,
      reason: `avrea-primary(${selfHosted.reason})`,
    };
  }

  if (selfHosted.available) {
    return {
      use_self_hosted: 'true',
      use_worker: 'true',
      worker_runners: 'hosted,self-hosted',
      fallback_on_unavailable: 'false',
      macos_mode: 'race',
      macos_runner: requiredLabel,
      reason: selfHosted.reason,
    };
  }

  return {
    use_self_hosted: 'false',
    use_worker: 'false',
    worker_runners: '',
    fallback_on_unavailable: 'false',
    macos_mode: 'hosted',
    macos_runner: GITHUB_MACOS_RUNNER,
    reason: `avrea-disabled(${selfHosted.reason})`,
  };
}

if (process.argv[1] && process.argv[1] === fileURLToPath(import.meta.url)) {
  let runnersJson = '';
  const runnersFile = process.env.RUNNERS_FILE;
  if (runnersFile) {
    try {
      runnersJson = readFileSync(runnersFile, 'utf8');
    } catch {
      runnersJson = '';
    }
  }

  const decision = selectMacOSRunner({
    enabled: process.env.MACOS_SELF_HOSTED_ENABLED || '',
    avreaEnabled: process.env.AVREA_MACOS_ENABLED || '',
    isOfficialRepo: process.env.IS_OFFICIAL_REPO === 'true',
    isAllowedEvent: process.env.IS_ALLOWED_EVENT === 'true',
    hasToken: process.env.HAS_TOKEN === 'true',
    runnersJson,
    probeError: process.env.PROBE_ERROR === 'true',
    requiredLabel: process.env.MACOS_SELF_HOSTED_LABEL || DEFAULT_SELF_HOSTED_LABEL,
  });

  const out =
    [
      `use_self_hosted=${decision.use_self_hosted}`,
      `use_worker=${decision.use_worker}`,
      `worker_runners=${decision.worker_runners}`,
      `fallback_on_unavailable=${decision.fallback_on_unavailable}`,
      `macos_mode=${decision.macos_mode}`,
      `macos_runner=${decision.macos_runner}`,
      `reason=${decision.reason}`,
    ].join('\n') + '\n';

  if (process.env.GITHUB_OUTPUT) {
    appendFileSync(process.env.GITHUB_OUTPUT, out);
  }
  console.log(
    `macos-runner-select: mode=${decision.macos_mode} use_worker=${decision.use_worker} worker_runners=${decision.worker_runners || 'direct'} fallback=${decision.fallback_on_unavailable} macos_runner=${decision.macos_runner} reason=${decision.reason}`,
  );
}
