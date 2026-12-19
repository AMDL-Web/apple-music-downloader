// First run: read-only CI restore, or modules alone. Repeat on the same VM
// to measure the local warm bound without uploading multi-GB benchmark caches.
import { execFileSync } from 'node:child_process';
import { appendFileSync, mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

// GNU make passes --eval to the recursive, parallel vet make. A target-specific
// variable also reaches vet-cross's prerequisites, but not vet-native or build.
export const splitVet = '--eval=vet-cross: export GOCACHE := $(BENCH_CROSS)';

function run(phase) {
  const { SUITE, MODE, MODULE_KEY, BUILD_KEY, GITHUB_STEP_SUMMARY } = process.env;
  const note = text => appendFileSync(GITHUB_STEP_SUMMARY, `${text}\n`);
  const size = dir => execFileSync('du', ['-sm', dir], { encoding: 'utf8' }).split('\t')[0];
  const cold = MODE === 'module' || MODE === 'image-module' || MODE === 'slim';
  // Reuse only this job's objects, even if the runner image ships a populated cache.
  if (cold) process.env.GOCACHE = join(process.env.RUNNER_TEMP, 'benchmark-go-build');
  if (phase === 'first') {
    note(`### ${SUITE} / ${MODE}`);
    note(`Restored modules: \`${MODULE_KEY || 'miss'}\`; build: \`${cold ? 'disabled' : BUILD_KEY || 'miss'}\`.\n`);
  }
  const cross = MODE === 'slim' && mkdtempSync(join(tmpdir(), 'vet-cross-'));
  try {
    const options = { stdio: 'inherit' };
    if (SUITE === 'console') {
      execFileSync('npm', ['test'], { ...options, cwd: 'apps/console/e2e' });
    } else {
      const target = { plain: 'ci-go-checks', cover: 'cover', upgrade: 'upgradecheck' }[SUITE];
      if (!target) throw new Error(`Unknown suite: ${SUITE}`);
      if (cross) options.env = { ...process.env, BENCH_CROSS: cross };
      execFileSync('make', cross ? [splitVet, target] : [target], options);
    }
    const cache = execFileSync('go', ['env', 'GOCACHE'], { encoding: 'utf8' }).trim();
    note(`- ${phase}: GOCACHE ${size(cache)} MiB${cross ? ` + ${size(cross)} MiB disposable cross vet` : ''}`);
  } finally {
    if (cross) rmSync(cross, { recursive: true, force: true });
  }
}

function seconds(start, end) {
  const ms = Date.parse(end) - Date.parse(start);
  return ms >= 0 ? (ms / 1000).toFixed(1) : '—';
}

export function report(jobs, suite, sha) {
  const rows = jobs.filter(job => job.name.startsWith(`${suite} / `) && job.conclusion !== 'skipped');
  if (!rows.length) throw new Error('No benchmark jobs in this attempt');
  const lines = [
    `## ${suite} at \`${sha}\` · ubuntu-latest · seconds`,
    '',
    '| Mode | Result | Go setup | Browser setup | First | Start → first done | Local warm | Job total |',
    '|---|---|---:|---:|---:|---:|---:|---:|',
  ];
  for (const job of rows) {
    const success = name => job.steps?.find(step => step.name === name && step.conclusion === 'success');
    const duration = name => {
      const step = success(name);
      return seconds(step?.started_at, step?.completed_at);
    };
    const first = success('First run');
    const values = [
      job.name, job.conclusion, duration('Go setup'),
      duration(job.name.startsWith('console / image') ? 'Initialize containers' : 'Install Chromium'),
      duration('First run'), seconds(job.started_at, first?.completed_at),
      duration('Warm repeat'), seconds(job.started_at, job.completed_at),
    ];
    lines.push(`| ${values.join(' | ')} |`);
  }
  lines.push('', 'Compare **Start → first done** (includes setup, restores and image pull). Job total also includes the repeat and teardown, not queue time.',
    'Build/image-build restore the Go build cache read-only; see job summaries for matched keys and misses. Module/image-module/slim start build-cold. Slim discards cross-vet objects each pass.',
    'Local warm repeats the workload without downloading caches, reinstalling browsers or starting another VM. No cache upload is measured.');
  return lines.join('\n');
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const phase = process.argv[2];
  if (phase === 'report') {
    console.log(report(JSON.parse(readFileSync(0, 'utf8')).jobs, process.env.SUITE, process.env.GITHUB_SHA));
  } else if (phase === 'first' || phase === 'warm') {
    run(phase);
  } else {
    throw new Error('Expected first, warm or report');
  }
}
