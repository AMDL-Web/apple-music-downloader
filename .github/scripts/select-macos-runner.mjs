#!/usr/bin/env node
// Selects whether macOS desktop packaging runs on the repository's self-hosted
// macOS runner ([self-hosted, macOS, amdl-macos]) or falls back to GitHub's
// hosted macos-latest runner.
//
// Fallback triggers (fail-safe to macos-latest):
//   1. MACOS_SELF_HOSTED_ENABLED=false|0|no (repository variable kill switch)
//   2. Non-official repository (forks never touch self-hosted runners)
//   3. Disallowed event (only maintainer-triggered workflow_call / workflow_dispatch)
//   4. Missing MACOS_RUNNER_PROBE_TOKEN (unless MACOS_SELF_HOSTED_ENABLED=force)
//   5. Runners API probe failure, timeout, or unparseable JSON
//   6. No online self-hosted macOS runner matching the required label
//
// Even when pre-flight selects the self-hosted runner, desktop.yml also keeps
// a runtime fallback job on macos-latest if the self-hosted build fails or
// times out.
import { appendFileSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const GITHUB_MACOS_RUNNER = 'macos-latest';
export const DEFAULT_SELF_HOSTED_LABEL = 'amdl-macos';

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

export function selectMacOSRunner({
  enabled = '',
  isOfficialRepo = true,
  isAllowedEvent = true,
  hasToken = false,
  runnersJson = '',
  probeError = false,
  requiredLabel = DEFAULT_SELF_HOSTED_LABEL,
} = {}) {
  const normEnabled = String(enabled).trim().toLowerCase();
  if (normEnabled === 'false' || normEnabled === '0' || normEnabled === 'no') {
    return {
      use_self_hosted: 'false',
      macos_runner: GITHUB_MACOS_RUNNER,
      reason: 'disabled-by-var',
    };
  }

  const official = isOfficialRepo === true || String(isOfficialRepo).trim().toLowerCase() === 'true';
  if (!official) {
    return {
      use_self_hosted: 'false',
      macos_runner: GITHUB_MACOS_RUNNER,
      reason: 'non-official-repo',
    };
  }

  const allowed = isAllowedEvent === true || String(isAllowedEvent).trim().toLowerCase() === 'true';
  if (!allowed) {
    return {
      use_self_hosted: 'false',
      macos_runner: GITHUB_MACOS_RUNNER,
      reason: 'disallowed-event',
    };
  }

  if (!hasToken) {
    if (normEnabled === 'force' || normEnabled === 'always') {
      return {
        use_self_hosted: 'true',
        macos_runner: requiredLabel,
        reason: 'forced-by-var-without-token',
      };
    }
    return {
      use_self_hosted: 'false',
      macos_runner: GITHUB_MACOS_RUNNER,
      reason: 'no-probe-token',
    };
  }

  if (probeError) {
    return {
      use_self_hosted: 'false',
      macos_runner: GITHUB_MACOS_RUNNER,
      reason: 'probe-failed',
    };
  }

  let parsed;
  try {
    parsed = JSON.parse(String(runnersJson || ''));
  } catch {
    return {
      use_self_hosted: 'false',
      macos_runner: GITHUB_MACOS_RUNNER,
      reason: 'probe-unparseable',
    };
  }

  const stats = findOnlineMacOSRunners(parsed, requiredLabel);
  if (stats === null) {
    return {
      use_self_hosted: 'false',
      macos_runner: GITHUB_MACOS_RUNNER,
      reason: 'probe-unparseable',
    };
  }

  if (stats.total === 0) {
    return {
      use_self_hosted: 'false',
      macos_runner: GITHUB_MACOS_RUNNER,
      reason: 'self-hosted-offline',
    };
  }

  return {
    use_self_hosted: 'true',
    macos_runner: requiredLabel,
    reason:
      stats.idle > 0
        ? `self-hosted-online(idle=${stats.idle}/${stats.total})`
        : `self-hosted-online(busy=${stats.total})`,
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
      `macos_runner=${decision.macos_runner}`,
      `reason=${decision.reason}`,
    ].join('\n') + '\n';

  if (process.env.GITHUB_OUTPUT) {
    appendFileSync(process.env.GITHUB_OUTPUT, out);
  }
  console.log(
    `macos-runner-select: use_self_hosted=${decision.use_self_hosted} macos_runner=${decision.macos_runner} reason=${decision.reason}`,
  );
}
