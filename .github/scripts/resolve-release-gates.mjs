#!/usr/bin/env node
// Decides whether Release must run its internal CI gate jobs (`unit`, `test`,
// `race`) or can safely reuse already-passing CI checks on the exact release
// commit.
//
// Policy:
//   - run_gates=true: always run gates (stable and prerelease/RC).
//   - Stable (prerelease=false):
//       - run_gates=false cannot bypass gates unconditionally; it emits a
//         notice and falls through to the same strict verification as `auto`.
//       - run_gates=auto skips duplicate gates ONLY when the exact commit has
//         a single GitHub Actions check suite where "Build and test", "Build
//         and checks", "Tests", and all four "Race detector" shards completed
//         with conclusion "success", and zero of those checks failed on the
//         commit. Light-only CI runs (where full Go jobs were skipped),
//         in-progress runs, third-party checks, and API errors all fail closed.
//   - Prerelease / RC (prerelease=true):
//       - run_gates=false skips gates.
//       - run_gates=auto skips when the exact commit passed "Build and test"
//         with zero failures, OR when dispatched from branch-protected
//         refs/heads/main with zero failed gate checks (e.g. right after
//         merging a green PR while push CI is still running). Fails closed on
//         lookup failure.
import { execFileSync } from 'node:child_process';
import { appendFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const GATE_CHECK_NAME = 'Build and test';
export const FULL_GATE_CHECK_NAMES = [
  GATE_CHECK_NAME,
  'Build and checks',
  'Tests',
  'Race detector (api 1/2)',
  'Race detector (api 2/2)',
  'Race detector (other 1/2)',
  'Race detector (other 2/2)',
];

const FULL_GATE_SET = new Set(FULL_GATE_CHECK_NAMES);
const NON_FAILURE_CONCLUSIONS = new Set(['success', 'skipped', 'neutral']);

export function summarizeGateChecks(checkRuns) {
  let aggregatePassed = 0;
  let failed = 0;
  let pending = 0;
  const passedBySuite = new Map();

  for (const run of Array.isArray(checkRuns) ? checkRuns : []) {
    if (!run || !FULL_GATE_SET.has(run.name)) continue;

    if (run.status !== 'completed') {
      pending++;
      continue;
    }

    if (run.conclusion === 'success') {
      if (run.app?.slug === 'github-actions') {
        if (run.name === GATE_CHECK_NAME) {
          aggregatePassed++;
        }
        const suiteId = run.check_suite?.id;
        if (suiteId !== undefined && suiteId !== null) {
          let names = passedBySuite.get(suiteId);
          if (!names) {
            names = new Set();
            passedBySuite.set(suiteId, names);
          }
          names.add(run.name);
        }
      }
    } else if (!NON_FAILURE_CONCLUSIONS.has(run.conclusion)) {
      failed++;
    }
  }

  let fullSuitesPassed = 0;
  for (const names of passedBySuite.values()) {
    if (FULL_GATE_CHECK_NAMES.every((name) => names.has(name))) {
      fullSuitesPassed++;
    }
  }

  return { aggregatePassed, fullSuitesPassed, failed, pending };
}

export function resolveReleaseGates({
  prerelease,
  inputRunGates = 'auto',
  ref = '',
  sha = '',
  checkRuns = [],
  fetchFailed = false,
}) {
  const notices = [];
  const mode = String(inputRunGates || 'auto').trim().toLowerCase();

  if (mode === 'true') {
    return {
      runGates: true,
      notices,
      reason: 'run_gates=true explicitly requested; running release gates.',
    };
  }

  if (prerelease && mode === 'false') {
    return {
      runGates: false,
      notices,
      reason: 'run_gates=false on prerelease/RC; skipping release gates.',
    };
  }

  if (!prerelease && mode === 'false') {
    notices.push(
      'Stable releases require a completed full CI gate pass on the exact commit; treating run_gates=false as auto.',
    );
  }

  if (fetchFailed) {
    notices.push(
      `Could not verify CI gate check runs for ${sha || 'commit'}; running release gates.`,
    );
    return {
      runGates: true,
      notices,
      reason: `Check-run lookup failed for ${sha || 'commit'}; running release gates.`,
    };
  }

  const { aggregatePassed, fullSuitesPassed, failed, pending } = summarizeGateChecks(checkRuns);

  if (!prerelease) {
    if (fullSuitesPassed > 0 && failed === 0) {
      return {
        runGates: false,
        notices,
        reason: `Full CI gate (Build and test, Build and checks, Tests, and 4 Race detector shards) already passed on ${sha || 'commit'}; reusing CI gate for stable release.`,
      };
    }

    notices.push(
      `No completed full CI gate pass on ${sha || 'commit'} (aggregate_passed=${aggregatePassed}, full_suites=${fullSuitesPassed}, failed=${failed}, pending=${pending}); running release gates.`,
    );
    return {
      runGates: true,
      notices,
      reason: `Running release gates for stable release (aggregate_passed=${aggregatePassed}, full_suites=${fullSuitesPassed}, failed=${failed}, pending=${pending}).`,
    };
  }

  if (aggregatePassed > 0 && failed === 0) {
    return {
      runGates: false,
      notices,
      reason: `${GATE_CHECK_NAME} already passed on ${sha || 'commit'}; fast-tracking RC.`,
    };
  }

  if (ref === 'refs/heads/main' && failed === 0) {
    return {
      runGates: false,
      notices,
      reason: 'Dispatching RC from branch-protected main with no failed CI gate checks; fast-tracking RC.',
    };
  }

  notices.push(
    `No passing ${GATE_CHECK_NAME} check on ${sha || 'commit'} (ref=${ref || 'unknown'}, passed=${aggregatePassed}, failed=${failed}, pending=${pending}); running release gates.`,
  );
  return {
    runGates: true,
    notices,
    reason: `Running release gates for RC (passed=${aggregatePassed}, failed=${failed}, pending=${pending}).`,
  };
}

export function fetchGateCheckRuns(repo, sha) {
  if (!repo || !sha) {
    return { checkRuns: [], fetchFailed: true };
  }
  const endpoint = `repos/${repo}/commits/${sha}/check-runs?filter=latest&per_page=100`;
  try {
    const raw = execFileSync('gh', ['api', '--paginate', '--slurp', endpoint], {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    const pages = JSON.parse(raw);
    if (!Array.isArray(pages)) {
      return { checkRuns: [], fetchFailed: true };
    }
    const checkRuns = [];
    for (const page of pages) {
      if (!Array.isArray(page?.check_runs)) {
        return { checkRuns: [], fetchFailed: true };
      }
      checkRuns.push(...page.check_runs);
    }
    return { checkRuns, fetchFailed: false };
  } catch {
    return { checkRuns: [], fetchFailed: true };
  }
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const prerelease = process.env.PRERELEASE === 'true';
  const inputRunGates = String(process.env.INPUT_RUN_GATES || 'auto').trim().toLowerCase();
  const ref = process.env.GITHUB_REF_FULL || '';
  const sha = process.env.SOURCE_SHA || '';
  const repo = process.env.REPO || '';

  const needsLookup = inputRunGates !== 'true' && !(prerelease && inputRunGates === 'false');
  const { checkRuns, fetchFailed } = needsLookup
    ? fetchGateCheckRuns(repo, sha)
    : { checkRuns: [], fetchFailed: false };

  const decision = resolveReleaseGates({
    prerelease,
    inputRunGates,
    ref,
    sha,
    checkRuns,
    fetchFailed,
  });

  for (const notice of decision.notices) {
    console.log(`::notice::${notice}`);
  }
  console.log(decision.reason);

  const out = `run_gates=${decision.runGates}\n`;
  if (process.env.GITHUB_OUTPUT) {
    appendFileSync(process.env.GITHUB_OUTPUT, out);
  } else {
    process.stdout.write(out);
  }
}
