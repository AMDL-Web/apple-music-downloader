#!/usr/bin/env node
// Selects whether AMDL's Windows OS tests and pull-request GPU visual gate run
// on the repository's self-hosted Z16 Windows GPU runner or fall back to
// GitHub's hosted windows-latest / local maintainer GPU sign-off.
//
// Fallback triggers (always fail-safe to hosted / local fallback):
//   1. Z16_RUNNER_ENABLED=false|0|no|off|hosted|official (repo variable kill switch)
//   2. Non-official repository or external fork PR (forks never touch Z16)
//   3. Missing runner probe token (unless Z16_RUNNER_ENABLED=force|always)
//   4. Runners API probe failure, timeout, or unparseable JSON
//   5. No online self-hosted Windows runner carrying the required label
//   6. For GPU visual gate: non-PR event, gpu_visual != true, or PR head already
//      carries a trusted "GPU Visual Gate" commit status
import { appendFileSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const GITHUB_WINDOWS_RUNNER = ['windows-latest'];
export const DEFAULT_Z16_WINDOWS_LABEL = 'z16';
export const DEFAULT_Z16_GPU_LABEL = 'z16-gpu';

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

function asBool(v) {
  return v === true || String(v || '').trim().toLowerCase() === 'true';
}

function hasLabel(runner, target) {
  if (!runner || !Array.isArray(runner.labels)) return false;
  const want = String(target).toLowerCase();
  return runner.labels.some((l) => {
    const name = typeof l === 'string' ? l : l && typeof l.name === 'string' ? l.name : '';
    return name.toLowerCase() === want;
  });
}

export function findOnlineZ16Runners(payload, requiredLabel = DEFAULT_Z16_WINDOWS_LABEL) {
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
      hasLabel(r, 'Windows') &&
      hasLabel(r, requiredLabel),
  );
  const idle = matching.filter((r) => !r.busy);
  return { total: matching.length, idle: idle.length };
}

function fallbackResult(reason) {
  return {
    windows_runner: JSON.stringify(GITHUB_WINDOWS_RUNNER),
    use_z16_windows: 'false',
    use_z16_gpu: 'false',
    reason,
  };
}

export function selectZ16Runner({
  enabled = '',
  isOfficialRepo = true,
  isFork = false,
  hasToken = false,
  runnersJson = '',
  probeError = false,
  eventName = 'pull_request',
  gpuVisual = false,
  gpuAlreadySigned = false,
  windowsLabel = DEFAULT_Z16_WINDOWS_LABEL,
  gpuLabel = DEFAULT_Z16_GPU_LABEL,
} = {}) {
  const normEnabled = String(enabled || '').trim().toLowerCase();
  if (isExplicitlyDisabled(normEnabled)) {
    return fallbackResult('z16-disabled');
  }
  if (!asBool(isOfficialRepo)) {
    return fallbackResult('non-official-repo');
  }
  if (asBool(isFork)) {
    return fallbackResult('fork-pr');
  }

  const wantsGpu = eventName === 'pull_request' && asBool(gpuVisual) && !asBool(gpuAlreadySigned);
  const z16WinLabels = ['self-hosted', 'Windows', 'X64', windowsLabel];

  if (!asBool(hasToken)) {
    if (normEnabled === 'force' || normEnabled === 'always') {
      return {
        windows_runner: JSON.stringify(z16WinLabels),
        use_z16_windows: 'true',
        use_z16_gpu: wantsGpu ? 'true' : 'false',
        reason: 'forced-by-var-without-token',
      };
    }
    return fallbackResult('no-probe-token');
  }

  if (asBool(probeError)) {
    return fallbackResult('probe-failed');
  }

  let parsed;
  try {
    parsed = JSON.parse(String(runnersJson || ''));
  } catch {
    return fallbackResult('probe-unparseable');
  }

  const winStats = findOnlineZ16Runners(parsed, windowsLabel);
  const gpuStats = findOnlineZ16Runners(parsed, gpuLabel);
  if (winStats === null || gpuStats === null) {
    return fallbackResult('probe-unparseable');
  }

  const useWin = winStats.total > 0;
  const useGpu = wantsGpu && gpuStats.total > 0;

  if (!useWin && !useGpu) {
    return fallbackResult('z16-offline');
  }

  const gpuNote = !asBool(gpuVisual) || eventName !== 'pull_request'
    ? ''
    : asBool(gpuAlreadySigned)
      ? ',gpu=already-signed'
      : useGpu
        ? `,gpu=online(${gpuStats.idle}/${gpuStats.total})`
        : ',gpu=offline';

  const winNote = useWin
    ? `win=online(${winStats.idle}/${winStats.total})`
    : 'win=offline';

  return {
    windows_runner: JSON.stringify(useWin ? z16WinLabels : GITHUB_WINDOWS_RUNNER),
    use_z16_windows: useWin ? 'true' : 'false',
    use_z16_gpu: useGpu ? 'true' : 'false',
    reason: `z16(${winNote}${gpuNote})`,
  };
}

function main() {
  const runnersFile = process.env.RUNNERS_FILE || '';
  let runnersJson = '';
  let probeError = asBool(process.env.PROBE_ERROR);
  if (runnersFile && !probeError) {
    try {
      runnersJson = readFileSync(runnersFile, 'utf8');
    } catch {
      probeError = true;
    }
  }

  const result = selectZ16Runner({
    enabled: process.env.Z16_RUNNER_ENABLED,
    isOfficialRepo: process.env.IS_OFFICIAL_REPO,
    isFork: process.env.IS_FORK,
    hasToken: process.env.HAS_TOKEN,
    runnersJson,
    probeError,
    eventName: process.env.EVENT_NAME || process.env.GITHUB_EVENT_NAME || '',
    gpuVisual: process.env.GPU_VISUAL,
    gpuAlreadySigned: process.env.GPU_ALREADY_SIGNED,
    windowsLabel: process.env.Z16_WINDOWS_LABEL || DEFAULT_Z16_WINDOWS_LABEL,
    gpuLabel: process.env.Z16_GPU_LABEL || DEFAULT_Z16_GPU_LABEL,
  });

  if (process.env.GITHUB_OUTPUT) {
    const lines = [
      `windows_runner=${result.windows_runner}`,
      `use_z16_windows=${result.use_z16_windows}`,
      `use_z16_gpu=${result.use_z16_gpu}`,
      `reason=${result.reason}`,
    ];
    appendFileSync(process.env.GITHUB_OUTPUT, `${lines.join('\n')}\n`);
  }

  console.log(
    `Z16 runner selection: windows_runner=${result.windows_runner} use_z16_windows=${result.use_z16_windows} use_z16_gpu=${result.use_z16_gpu} (${result.reason})`,
  );
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  main();
}
