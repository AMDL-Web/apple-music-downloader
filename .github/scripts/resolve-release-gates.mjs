#!/usr/bin/env node
// Decides whether Release must run its internal CI gate jobs (`unit`, `test`,
// `race`) or can safely reuse an already-passing "Build and test" check on the
// exact release commit.
//
// Policy:
//   - run_gates=true: always run gates (stable and prerelease/RC).
//   - Stable (prerelease=false):
//       - run_gates=false cannot bypass gates unconditionally; it emits a
//         notice and falls through to the same strict check verification.
//       - run_gates=auto skips duplicate gates ONLY when the exact commit has
//         a completed GitHub Actions "Build and test" check with conclusion
//         "success" and zero failed "Build and test" checks. Never uses the RC
//         main-ref shortcut, and fails closed if check lookup fails.
//   - Prerelease / RC (prerelease=true):
//       - run_gates=false skips gates.
//       - run_gates=auto skips when the exact commit passed "Build and test"
//         with zero failures, OR when dispatched from branch-protected
//         refs/heads/main with zero failed checks (e.g. right after merging a
//         green PR while push CI is still running). Fails closed on lookup
//         failure.
import { execFileSync } from 'node:child_process';
import { appendFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

export const GATE_CHECK_NAME = 'Build and test';
const NON_FAILURE_CONCLUSIONS = new Set(['success', 'skipped', 'neutral']);

export function summarizeGateChecks(checkRuns) {
  let passed = 0;
  let failed = 0;
  let pending = 0;

  for (const run of Array.isArray(checkRuns) ? checkRuns : []) {
    if (!run || run.name !== GATE_CHECK_NAME) continue;
    if (run.status !== 'completed') {
      pending++;
      continue;
    }
    if (run.conclusion === 'success') {
      if (run.app?.slug === 'github-actions') {
        passed++;
      }
    } else if (!NON_FAILURE_CONCLUSIONS.has(run.conclusion)) {
      failed++;
    }
  }

  return { passed, failed, pending };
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
      'Stable releases require a passing Build and test check on the exact commit; treating run_gates=false as auto.',
    );
  }

  if (fetchFailed) {
    notices.push(
      `Could not verify ${GATE_CHECK_NAME} check runs for ${sha || 'commit'}; running release gates.`,
    );
    return {
      runGates: true,
      notices,
      reason: `Check-run lookup failed for ${sha || 'commit'}; running release gates.`,
    };
  }

  const { passed, failed, pending } = summarizeGateChecks(checkRuns);

  if (passed > 0 && failed === 0) {
    return {
      runGates: false,
      notices,
      reason: `${GATE_CHECK_NAME} already passed on ${sha || 'commit'}; reusing CI gate for ${prerelease ? 'RC' : 'stable release'}.`,
    };
  }

  if (prerelease && ref === 'refs/heads/main' && failed === 0) {
    return {
      runGates: false,
      notices,
      reason: 'Dispatching RC from branch-protected main with no failed Build and test check; fast-tracking RC.',
    };
  }

  notices.push(
    `No completed passing ${GATE_CHECK_NAME} check on ${sha || 'commit'} (ref=${ref || 'unknown'}, passed=${passed}, failed=${failed}, pending=${pending}); running release gates.`,
  );
  return {
    runGates: true,
    notices,
    reason: `Running release gates for ${prerelease ? 'RC' : 'stable release'} (passed=${passed}, failed=${failed}, pending=${pending}).`,
  };
}

export function fetchGateCheckRuns(repo, sha) {
  if (!repo || !sha) {
    return { checkRuns: [], fetchFailed: true };
  }
  const endpoint = `repos/${repo}/commits/${sha}/check-runs?check_name=${encodeURIComponent(GATE_CHECK_NAME)}&filter=latest&per_page=100`;
  try {
    const raw = execFileSync('gh', ['api', endpoint], {
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'pipe'],
    });
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed?.check_runs)) {
      return { checkRuns: [], fetchFailed: true };
    }
    return { checkRuns: parsed.check_runs, fetchFailed: false };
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
