import { appendFileSync, readFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const RACE_IMBALANCE_SPREAD_SEC = 45;
export const RACE_IMBALANCE_RATIO = 1.35;

// Reconstruct the plan independently of job-level `if` expressions. A
// missing need is not a skip, and a skipped required job is never a pass.
export function requireCI(needs, event) {
  const outputs = needs.changes?.outputs;
  for (const key of ['go', 'console', 'windows_os', 'gpu_visual']) {
    if (!['true', 'false'].includes(outputs?.[key])) throw new Error(`Missing or invalid changes.${key}`);
  }
  const full = outputs.go === 'true';
  const release = event !== 'pull_request' && event !== 'push';
  const required = {
    changes: true, unit: full, cross: full, lint: full, scripts: full, 'test-heavy': full, test: full, dist: full, upgrade: full, docker: full, light: !full,
    'gpu-gate': event === 'pull_request' && outputs.gpu_visual === 'true',
    'console-e2e': event !== 'pull_request' || outputs.console === 'true',
    'windows-os': (event !== 'pull_request' && full) || outputs.windows_os === 'true',
  };
  if (release && !full) throw new Error('Release requires full CI');
  for (const key of new Set([...Object.keys(required), ...Object.keys(needs)])) {
    const result = needs[key]?.result;
    if (result === 'success' || (result === 'skipped' && required[key] === false)) continue;
    throw new Error(`${key}: ${result ?? 'missing'} (required: ${required[key] !== false})`);
  }
}

const raceShardRe = /^(?:CI \/ )?Race detector \((desktop UI|api|other) (\d+)\/(\d+)\)$/;

// Inspects completed race shard durations for a single CI run and returns
// non-blocking imbalance warnings when a multi-shard group drifts significantly
// (spread >= 45s AND slowest/fastest >= 1.35x) so normal runner jitter stays quiet.
export function evaluateRaceShardBalance(jobs, {
  minSpreadSec = RACE_IMBALANCE_SPREAD_SEC,
  minRatio = RACE_IMBALANCE_RATIO,
} = {}) {
  const groups = new Map();
  for (const job of jobs || []) {
    if (!job || job.conclusion !== 'success') continue;
    const match = raceShardRe.exec(String(job.name || ''));
    if (!match) continue;
    const [, group, idxStr, totalStr] = match;
    const idx = Number(idxStr);
    const total = Number(totalStr);
    const start = Date.parse(job.started_at ?? job.startedAt);
    const end = Date.parse(job.completed_at ?? job.completedAt);
    if (!Number.isInteger(total) || total < 2 || !Number.isFinite(start) || !Number.isFinite(end) || end <= start) continue;
    const seconds = Math.round((end - start) / 1000);
    if (seconds <= 0) continue;
    if (!groups.has(group)) groups.set(group, { total, shards: new Map() });
    const entry = groups.get(group);
    if (entry.total === total) entry.shards.set(idx, seconds);
  }

  const warnings = [];
  for (const [group, { total, shards }] of groups.entries()) {
    if (shards.size !== total) continue;
    const ordered = Array.from({ length: total }, (_, i) => ({ index: i + 1, seconds: shards.get(i + 1) }));
    const min = Math.min(...ordered.map((s) => s.seconds));
    const max = Math.max(...ordered.map((s) => s.seconds));
    const spread = max - min;
    const ratio = min > 0 ? max / min : Infinity;
    if (spread >= minSpreadSec && ratio >= minRatio) {
      const detail = ordered.map((s) => `${s.index}/${total}=${s.seconds}s`).join(', ');
      warnings.push({
        group,
        total,
        shards: ordered,
        min,
        max,
        spread,
        ratio,
        message: `Race detector (${group}) shards are imbalanced (${detail}; spread ${spread}s, ${ratio.toFixed(2)}x) — rebalance PACKAGE_WEIGHTS in .github/scripts/race-packages.mjs`,
      });
    }
  }
  return warnings;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  if (process.argv[2] === '--check-race-balance') {
    const raw = readFileSync(0, 'utf8').trim();
    // `gh api --paginate` may emit concatenated JSON objects across pages.
    const jobs = [];
    if (raw) {
      const chunks = raw.split(/\}\s*\{/).map((s, i, arr) =>
        (i > 0 ? '{' : '') + s + (i < arr.length - 1 ? '}' : ''));
      for (const chunk of chunks) {
        const parsed = JSON.parse(chunk);
        if (Array.isArray(parsed)) jobs.push(...parsed);
        else if (Array.isArray(parsed?.jobs)) jobs.push(...parsed.jobs);
      }
    }
    const warnings = evaluateRaceShardBalance(jobs);
    for (const w of warnings) {
      console.log(`::warning title=Race shard imbalance (${w.group})::${w.message}`);
    }
    if (warnings.length && process.env.GITHUB_STEP_SUMMARY) {
      const lines = [
        '',
        '### Race shard balance warning',
        '',
        ...warnings.map((w) => `- **${w.group}**: ${w.message}`),
        '',
      ];
      appendFileSync(process.env.GITHUB_STEP_SUMMARY, lines.join('\n'));
    }
  } else {
    const needs = JSON.parse(process.env.NEEDS);
    for (const [key, job] of Object.entries(needs)) console.log(`${key}: ${job.result}`);
    requireCI(needs, process.env.GITHUB_EVENT_NAME);
  }
}
