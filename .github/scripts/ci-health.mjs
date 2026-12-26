// Read CI metadata, not PR checkouts or artifacts. Only failed Go steps need logs.
import { appendFileSync } from 'node:fs';
import { setTimeout as delay } from 'node:timers/promises';

const day = 86400000;
const goJob = /^(?:Tests|Race detector(?: \([a-z0-9 /]+\))?)$/i;
const pkg = /^amdl(?:\/[A-Za-z0-9_-]+)+$/;
const test = /^Test[A-Za-z0-9_]{0,180}$/;
const stripCI = name => String(name || '').replace(/^CI \/ /, '');

// First-pass PR timings need only the check metadata, not annotations or logs.
const query = `query($ids: [ID!]!, $warnings: Boolean!) {
  nodes(ids: $ids) { ... on CheckSuite {
    id
    checkRuns(first: 50, filterBy: { checkType: ALL }) {
      totalCount nodes {
        name conclusion startedAt completedAt
        annotations(first: 10) @include(if: $warnings) { totalCount nodes { annotationLevel title message } }
      }
    }
  } }
}`;

export function github(repo, token, request = fetch, pause = delay) {
  const api = { calls: 0, errors: 0, stopped: false };
  const deadline = Date.now() + 10 * 60000;
  api.read = async (path, ids, retry = true) => {
    if (api.stopped || api.calls >= 300 || Date.now() > deadline) {
      api.stopped = true;
      return null;
    }
    api.calls++;
    const url = ids ? 'https://api.github.com/graphql' : `https://api.github.com/repos/${repo}/${path}`;
    const signal = AbortSignal.timeout(20000);
    try {
      const res = await request(url, {
        headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
        method: ids ? 'POST' : 'GET',
        body: ids ? JSON.stringify({ query, variables: { ids, warnings: path === 'main' } }) : undefined,
        redirect: 'manual', signal,
      });
      const left = res.headers.get('x-ratelimit-remaining');
      if (left !== null && Number(left) < 100) api.stopped = true;
      if ([403, 429].includes(res.status)) {
        const wait = Number(res.headers.get('retry-after') || 60) * 1000;
        if (!api.stopped && retry && wait > 0 && Date.now() + wait < deadline) {
          await pause(wait);
          return api.read(path, ids, false);
        }
        api.stopped = true;
      }
      if (path.endsWith('/logs') && res.status === 302) {
        // The signed HTTPS URL comes only from GitHub. Never forward the token.
        const location = res.headers.get('location');
        if (!location?.startsWith('https://')) throw new Error();
        const log = await request(location, { redirect: 'error', signal });
        if (!log.ok) throw new Error();
        const chunks = [];
        let bytes = 0;
        for await (const chunk of log.body) {
          bytes += chunk.length;
          if (bytes > 1024 * 1024) throw new Error();
          chunks.push(chunk);
        }
        return Buffer.concat(chunks).toString();
      }
      if (!res.ok) throw new Error();
      const data = await res.json();
      if (data.errors) throw new Error();
      return data;
    } catch {
      // Errors can contain signed URLs, response bodies or untrusted log text.
      api.errors++;
      return null;
    }
  };
  return api;
}

function readWarnings(run, suite) {
  const checks = suite?.checkRuns;
  if (!checks) return;
  run.suiteRead = checks.totalCount === checks.nodes.length;
  for (const { name, annotations } of checks.nodes) {
    if (!goJob.test(stripCI(name))) continue;
    if (!annotations || annotations.totalCount !== annotations.nodes.length) run.suiteRead = false;
    for (const a of annotations?.nodes ?? []) {
      if (a.annotationLevel !== 'WARNING' || a.title !== 'Flaky test on main') continue;
      const prefix = 'Reran flaky test(s) passed: ';
      if (!a.message.startsWith(prefix)) continue;
      for (const group of a.message.slice(prefix.length).split(', ')) {
        const [path, names, extra] = group.split(':');
        if (!pkg.test(path) || path.length > 180 || !names || extra !== undefined) continue;
        for (const name of names.split(',')) {
          if (test.test(name)) run.recovered.add(`${path}:${name}`);
        }
      }
    }
  }
}

function readLog(run, log) {
  if (!log) return 'missing';
  if (/WARNING:\s*DATA RACE|panic:|fatal error:|SIG(?:QUIT|SEGV|ABRT):/.test(log)) return 'diagnostic';
  // Go emits each package as a block. Ignore subtests, free-form output and
  // incomplete blocks. main's JSON wrapper also marks the package at the start.
  let pending = [];
  let wrapperPackage;
  let found = false;
  for (const raw of log.split(/\r?\n/)) {
    const line = raw.replace(/^\d{4}-\d\d-\d\dT[\d:.]+Z /, '');
    const header = line.match(/^--- initial failure output: (\S+) ---$/);
    if (header) {
      wrapperPackage = header[1];
      pending = [];
    }
    const failure = line.match(/^--- FAIL: (Test\w+) \([\d.]+s\)$/);
    if (failure && test.test(failure[1])) pending.push(failure[1]);
    const path = line === 'FAIL' ? wrapperPackage : line.match(/^FAIL\s+(\S+)(?:\s|$)/)?.[1];
    if (path && pkg.test(path) && path.length <= 180) {
      for (const name of pending) {
        (run.red ? run.unresolved : run.recovered).add(`${path}:${name}`);
        found = true;
      }
    }
    if (path || /^ok\s/.test(line)) {
      pending = [];
      wrapperPackage = undefined;
    }
  }
  return found ? 'named' : 'other';
}

async function readFailures(api, run) {
  const data = await api.read(`actions/runs/${run.id}/jobs?filter=all&per_page=100`);
  if (!data || data.jobs.length !== data.total_count) return;
  run.jobsRead = true;
  for (const job of data.jobs) {
    const ciName = stripCI(job.name);
    if (ciName === 'Build and test' || job.conclusion !== 'failure') continue;
    if (run.main && run.workflow === 'main.yml' && !String(job.name || '').startsWith('CI / ')) continue;
    if (run.red) {
      if (job.run_attempt !== run.run_attempt) continue;
    } else if (!data.jobs.some(j => j.name === job.name && j.run_attempt > job.run_attempt && j.conclusion === 'success')) {
      continue;
    }
    const step = job.steps?.find(s => s.conclusion === 'failure');
    if (goJob.test(ciName) && step?.name === 'Test') {
      const log = await api.read(`actions/jobs/${job.id}/steps/${step.number}/logs`);
      run.failures.push(readLog(run, log));
    } else if (isSetupFailure(step?.name)) {
      run.failures.push('setup');
    } else {
      run.failures.push('other');
    }
  }
}

export function isSetupFailure(name = '') {
  return /^(?:Checkout repository|Set up |Initialize containers|Retry Docker Buildx |Install test-only |Wait for test-only )/.test(name);
}

const raceGroups = ['api', 'other'];
const raceShardName = /^Race detector \((api|other) (\d+)\/(\d+)\)$/;

function readRace(run, checks) {
  if (!checks || checks.totalCount !== checks.nodes.length) return;
  const jobs = checks.nodes
    .map(j => ({ ...j, ciName: stripCI(j.name) }))
    .filter(j => j.ciName.startsWith('Race detector'));
  if (jobs.every(j => j.conclusion === 'SKIPPED') &&
      (jobs.length || checks.nodes.some(j => stripCI(j.name) === 'Light checks' && j.conclusion === 'SUCCESS'))) {
    run.race = null; // Light CI; distinguish it from missing or partial data.
    return;
  }
  if (!jobs.length) return;
  const parsed = {};
  for (const group of raceGroups) parsed[group] = { total: 0, shards: new Map() };
  for (const job of jobs) {
    const match = raceShardName.exec(job.ciName);
    if (!match) return;
    const [, group, idxStr, totalStr] = match;
    const idx = Number(idxStr);
    const total = Number(totalStr);
    if (!Number.isInteger(total) || total < 2 || idx < 1 || idx > total) return;
    const bucket = parsed[group];
    if (bucket.total && bucket.total !== total) return;
    if (bucket.shards.has(idx)) return;
    if (job.conclusion !== 'SUCCESS') return;
    const seconds = (Date.parse(job.completedAt) - Date.parse(job.startedAt)) / 1000;
    if (!(seconds > 0)) return;
    bucket.total = total;
    bucket.shards.set(idx, seconds);
  }
  const groups = {};
  for (const group of raceGroups) {
    const { total, shards } = parsed[group];
    if (total < 2 || shards.size !== total) return;
    groups[group] = Array.from({ length: total }, (_, i) => shards.get(i + 1));
  }
  run.race = groups;
}

async function readSuites(api, runs, source) {
  for (let i = 0; i < runs.length && !api.stopped; i += 25) {
    const batch = runs.slice(i, i + 25);
    const data = await api.read(source, batch.map(r => r.suite));
    for (const run of batch) {
      const suite = data?.data.nodes.find(s => s?.id === run.suite);
      if (run.main) readWarnings(run, suite);
      if (run.conclusion === 'success' && run.run_attempt === 1) readRace(run, suite?.checkRuns);
    }
  }
}

export async function collect(api, now = Date.now()) {
  const runs = new Map();
  const coverage = [];
  const created = [now - 30 * day, now].map(t => new Date(t).toISOString().split('.')[0] + 'Z').join('..');
  // GitHub caps filtered workflow searches at 1,000 results. Split by event
  // (combined traffic already exceeds the cap), and expose any remaining gap.
  // Main pushes moved from ci.yml into main.yml; query both so the 30-day
  // rolling window stays continuous across the migration.
  for (const [event, workflows] of [['pull_request', ['ci.yml']], ['push', ['main.yml', 'ci.yml']]]) {
    const params = new URLSearchParams({ event, created, per_page: 100, exclude_pull_requests: true });
    if (event === 'push') params.set('branch', 'main');
    const start = runs.size;
    let total = 0;
    let anyTotal = false;
    let missingTotal = false;
    for (const workflow of workflows) {
      let wfTotal;
      for (let page = 1; page <= 10; page++) {
        const data = await api.read(`actions/workflows/${workflow}/runs?${params}&page=${page}`);
        if (!data) break;
        wfTotal ??= data.total_count;
        for (const r of data.workflow_runs) {
          runs.set(r.id, {
            id: r.id, workflow, time: Date.parse(r.created_at), main: event === 'push', suite: r.check_suite_node_id,
            conclusion: r.conclusion, run_attempt: r.run_attempt, red: r.conclusion === 'failure',
            rerun: event === 'pull_request' && r.conclusion === 'success' && r.run_attempt > 1,
            recovered: new Set(), unresolved: new Set(), failures: [],
          });
        }
        if (page * 100 >= wfTotal) break;
      }
      if (wfTotal === undefined) {
        missingTotal = true;
      } else {
        anyTotal = true;
        total += wfTotal;
      }
    }
    coverage.push({ count: runs.size - start, total: anyTotal && !missingTotal ? total : undefined });
  }
  const all = [...runs.values()].sort((a, b) => b.time - a.time);
  const main = all.filter(r => r.main && (r.red || r.conclusion === 'success'));
  // Interleave REST and GraphQL budgets fairly. A secondary limit near
  // the end of a month of annotations must not erase every PR recovery.
  for (const run of all.filter(r => r.rerun)) await readFailures(api, run);
  await readSuites(api, main, 'main');
  // Spend the bounded request budget on recoveries before unresolved reds.
  for (const run of all.filter(r => r.red)) await readFailures(api, run);
  // Optional PR timings must never crowd out the existing failure scan.
  await readSuites(api, all.filter(r => !r.main && r.conclusion === 'success' && r.run_attempt === 1), 'pr');
  return { all, now, coverage, api };
}

function percentiles(values) {
  values.sort((a, b) => a - b);
  const at = p => values[Math.ceil(values.length * p) - 1];
  return `${at(0.5)} / ${at(0.95)}`;
}

function raceSummary(runs) {
  const eligible = runs.filter(r => r.conclusion === 'success' && r.run_attempt === 1);
  const incomplete = eligible.filter(r => r.race === undefined).length;
  const lines = ['', '### Race shard balance', '',
    `Green first attempts, job seconds including setup (nearest-rank P50 / P95). ${incomplete} incomplete; skipped matrices excluded.`,
    '', '| Group | Runs | Fastest shard | Slowest shard | Spread | Slowest index (ties excluded) |',
    '|---|---:|---:|---:|---:|---:|'];
  for (const main of [false, true]) {
    const complete = eligible.filter(r => r.main === main && r.race);
    if (!complete.length) continue;
    for (const group of raceGroups) {
      const tuples = complete.map(r => r.race[group]);
      const fastest = percentiles(tuples.map(t => Math.min(...t)));
      const slowest = percentiles(tuples.map(t => Math.max(...t)));
      const spread = percentiles(tuples.map(t => Math.max(...t) - Math.min(...t)));
      const maxShards = Math.max(...tuples.map(t => t.length));
      const counts = Array.from({ length: maxShards }, () => 0);
      for (const t of tuples) {
        const hi = Math.max(...t);
        const winners = t.map((v, i) => (v === hi ? i : -1)).filter(i => i >= 0);
        if (winners.length === 1) counts[winners[0]]++;
      }
      lines.push(`| ${main ? 'main' : 'PR'} · ${group} | ${tuples.length} | ${fastest} | ${slowest} | ${spread} | ${counts.join(' / ')} |`);
    }
  }
  return lines;
}

export function render({ all, now, coverage, api }, repo) {
  const [pr, push] = coverage.map(({ count, total }) => `${count}/${total ?? '?'}`);
  const lines = [
    `# CI health · ${new Date(now).toISOString()}`,
    `30-day list coverage: ${pr} PR, ${push} main. ${api.calls}/300 API calls, ${api.errors} errors.`,
    'Windows use run creation time. Counts are unique runs per Go test, not attempts or shards.',
    'Candidates: a failed PR job passed on rerun in the same green run, or a main job emitted the retry warning.',
    'Still-red counts use the final attempt only. Cancelled runs, setup failures and crash/race diagnostics never rank.',
  ];
  if (coverage.some(c => c.count !== c.total) || api.errors || api.stopped) {
    lines.push('', '**Partial data** — missing or truncated API results. Limits: 1,000 runs/event, 50 checks/suite, 10 annotations/check, 100 jobs/run, 1 MiB/log.');
  }
  for (const days of [7, 30]) {
    const runs = all.filter(r => r.time >= now - days * day);
    const main = runs.filter(r => r.main && (r.red || r.conclusion === 'success'));
    const reruns = runs.filter(r => r.rerun);
    const reds = runs.filter(r => r.red);
    const scanned = (list, field = 'jobsRead') => `${list.filter(r => r[field]).length}/${list.length}`;
    const partial = main.some(r => !r.suiteRead) || runs.some(r => (r.rerun || r.red) && !r.jobsRead);
    const cancelled = runs.filter(r => r.conclusion === 'cancelled').length;
    const green = runs.filter(r => r.conclusion === 'success').length;
    lines.push('', `## Last ${days} days`, '',
      `${runs.length} runs: ${green} green, ${reds.length} still red, ${cancelled} cancelled, ${runs.length - green - reds.length - cancelled} other/pending.`,
      `${partial ? '**Partial scan**' : 'Scanned'}: ${scanned(main, 'suiteRead')} main suites, ${scanned(reruns)} PR green reruns, ${scanned(reds)} red job lists.`,
      '', '| Failed jobs | Named Go | Setup/infra | Race/crash | Other | Log missing |',
      '|---|---:|---:|---:|---:|---:|');
    for (const [label, list] of [['PR rerun', reruns], ['Still red', reds]]) {
      const failures = list.flatMap(r => r.failures);
      const counts = ['named', 'setup', 'diagnostic', 'other', 'missing'].map(k => failures.filter(f => f === k).length);
      lines.push(`| ${label} | ${counts.join(' | ')} |`);
    }
    const byTest = new Map();
    for (const run of runs) {
      for (const name of new Set([...run.recovered, ...run.unresolved])) {
        if (!byTest.has(name)) byTest.set(name, { name, pr: 0, main: 0, red: 0 });
        const row = byTest.get(name);
        if (run.unresolved.has(name)) row.red++;
        if (run.recovered.has(name)) {
          row[run.main ? 'main' : 'pr']++;
          row.example ??= run.id;
        }
      }
    }
    const rows = [...byTest.values()].filter(row => row.example)
      .sort((a, b) => b.pr + b.main - a.pr - a.main || a.name.localeCompare(b.name));
    lines.push('', `### Flaky candidates · top ${Math.min(20, rows.length)} of ${rows.length}`, '',
      '| Package:test | PR rerun | Main retry | Still red | Example |', '|---|---:|---:|---:|---|');
    for (const { name, pr, main, red, example } of rows.slice(0, 20)) {
      lines.push(`| \`${name}\` | ${pr} | ${main} | ${red} | [run](https://github.com/${repo}/actions/runs/${example}) |`);
    }
    lines.push(...raceSummary(runs));
  }
  return lines.join('\n') + '\n';
}

if (import.meta.main) {
  const { GITHUB_REPOSITORY: repo, GH_TOKEN, GITHUB_STEP_SUMMARY } = process.env;
  const report = await collect(github(repo, GH_TOKEN));
  appendFileSync(GITHUB_STEP_SUMMARY, render(report, repo));
  // Don't silently publish a clean-looking report after a permission failure.
  const main = report.all.filter(r => r.main && (r.red || r.conclusion === 'success'));
  const reruns = report.all.filter(r => r.rerun);
  if (report.coverage.some(c => c.total === undefined) ||
      (main.length && !main.some(r => r.suiteRead)) ||
      (reruns.length && !reruns.some(r => r.jobsRead))) process.exitCode = 1;
}
