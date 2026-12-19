// Scope reuse to CI's own push run on main, never a PR, benchmark, Release
// or third-party status with the same display name. The final check happens
// after staging: prepare's snapshot is not permission to publish.
import { execFileSync } from 'node:child_process';
import { appendFileSync } from 'node:fs';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';
import { isSetupFailure } from './ci-health.mjs';

export const fullChecks = [
  'Build and test', 'Changed paths', 'Build and checks', 'Script tests', 'Tests',
  'Race detector (api 1/2)', 'Race detector (api 2/2)',
  'Race detector (other 1/2)', 'Race detector (other 2/2)',
  'Release files', 'Upgrade check', 'Docker build', 'Console browser tests', 'Windows OS tests',
];

function get(path) {
  return JSON.parse(execFileSync('gh', ['api', path], {
    encoding: 'utf8', timeout: 20000, maxBuffer: 4 * 1024 * 1024,
    stdio: ['ignore', 'pipe', 'pipe'],
  }));
}

export function inspectPush(repo, sha, read = get) {
  const unknown = { state: 'unknown' };
  if (!repo || !sha) return unknown;
  const api = `repos/${repo}/actions`;
  try {
    const runs = read(`${api}/workflows/ci.yml/runs?branch=main&event=push&head_sha=${sha}&per_page=100`);
    if (runs.total_count !== runs.workflow_runs.length) return unknown;
    if (!runs.total_count) return { state: 'missing' };
    const run = runs.workflow_runs.sort((a, b) => b.id - a.id)[0];
    if (run.event !== 'push' || run.head_branch !== 'main' || run.head_sha !== sha) return unknown;
    const data = read(`${api}/runs/${run.id}/jobs?filter=latest&per_page=100`);
    const jobs = data.jobs;
    if (jobs.length !== data.total_count || jobs.some(j => j.run_id !== run.id || j.head_sha !== sha)) return unknown;

    // Prefer the underlying failure when the aggregate also failed. A job
    // can already be red while the enclosing run is still in progress.
    const blocked = jobs.filter(j => j.conclusion && !['skipped', 'success'].includes(j.conclusion));
    const failures = blocked.filter(j => j.name !== 'Build and test');
    if (failures.length) {
      if (failures.every(j => j.conclusion === 'cancelled')) return { state: 'cancelled' };
      const infra = failures.every(j => j.steps?.some(s => s.conclusion === 'failure' && isSetupFailure(s.name)));
      return { state: infra ? 'infrastructure' : 'failed', jobs: failures.map(j => j.name) };
    }
    if (blocked.length) return { state: 'failed', jobs: ['Build and test'] };
    if (run.status !== 'completed') return { state: 'pending' };
    if (run.conclusion !== 'success') return { state: run.conclusion === 'cancelled' ? 'cancelled' : 'failed' };
    if (jobs.some(j => j.status !== 'completed' || !['skipped', 'success'].includes(j.conclusion))) return unknown;

    const passed = name => jobs.some(j => j.name === name && j.conclusion === 'success');
    if (!passed('Build and test')) return unknown;
    if (passed('Light checks')) return { state: 'light' };
    if (fullChecks.every(passed)) return { state: 'full' };
    return unknown;
  } catch {
    return unknown;
  }
}

const fastRC = opts => opts.prerelease && opts.mode === 'false';

export function planRelease(ci, opts) {
  if (!['full', 'light', 'missing', 'pending'].includes(ci.state)) {
    throw new Error(`Release blocked for ${opts.sha}: push CI ${ci.state} ${ci.jobs?.join(', ') ?? ''}; resolve push CI before packaging`);
  }
  if (fastRC(opts)) return false;
  return opts.mode === 'true' || ci.state !== 'full';
}

export function requireRelease(ci, opts) {
  if (!opts.sha) throw new Error('Missing release SHA');
  if (fastRC(opts) && ['full', 'light', 'missing', 'pending'].includes(ci.state)) return;
  if (ci.state === 'full' && opts.mode !== 'true') return;
  if (['full', 'light', 'missing'].includes(ci.state) && opts.passedSHA === opts.sha) return;
  throw new Error(`Release blocked for ${opts.sha}: push CI ${ci.state} ${ci.jobs?.join(', ') ?? ''}; need a completed full gate on this commit`);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const opts = {
    sha: process.env.GITHUB_SHA,
    prerelease: process.env.PRERELEASE === 'true',
    mode: process.env.INPUT_RUN_GATES || 'auto',
    passedSHA: process.env.PASSED_SHA,
  };
  const inspect = () => inspectPush(process.env.GITHUB_REPOSITORY, opts.sha);
  let ci = inspect();
  console.log(`Push CI at ${opts.sha}: ${ci.state}; mode=${opts.mode}, fast RC=${fastRC(opts)}`);
  const publish = process.argv[2] === '--publish';
  // Retry transient reads at both checkpoints. Only wait on running jobs
  // at publication; packaging can already start in parallel.
  for (let i = 0; i < 12; i++) {
    const waitForPush = publish && ci.state === 'pending' && !fastRC(opts);
    if (!waitForPush && !(ci.state === 'unknown' && i < 2)) break;
    await delay(15000);
    ci = inspect();
    console.log(`Push CI: ${ci.state}`);
  }
  if (publish) {
    requireRelease(ci, opts);
  } else {
    const output = `run_gates=${planRelease(ci, opts)}\n`;
    if (process.env.GITHUB_OUTPUT) appendFileSync(process.env.GITHUB_OUTPUT, output);
    process.stdout.write(output);
  }
}
