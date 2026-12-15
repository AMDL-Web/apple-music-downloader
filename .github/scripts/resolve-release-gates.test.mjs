import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

import {
  FULL_GATE_CHECK_NAMES,
  GATE_CHECK_NAME,
  resolveReleaseGates,
  summarizeGateChecks,
} from './resolve-release-gates.mjs';

const REPO_ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '..', '..');

const checkRun = (name, overrides = {}) => ({
  name,
  status: 'completed',
  conclusion: 'success',
  app: { slug: 'github-actions' },
  check_suite: { id: 1001 },
  ...overrides,
});

const fullSuitePass = (suiteId = 1001) =>
  FULL_GATE_CHECK_NAMES.map((name) => checkRun(name, { check_suite: { id: suiteId } }));

const lightOnlySuitePass = (suiteId = 1002) => [
  checkRun(GATE_CHECK_NAME, { check_suite: { id: suiteId } }),
  checkRun('Light checks', { check_suite: { id: suiteId } }),
  ...FULL_GATE_CHECK_NAMES.filter((name) => name !== GATE_CHECK_NAME).map((name) =>
    checkRun(name, { conclusion: 'skipped', check_suite: { id: suiteId } }),
  ),
];

test('stable auto reuses gate only when exact commit has a full GitHub Actions CI suite pass', () => {
  const reuse = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: fullSuitePass(),
  });
  assert.equal(reuse.runGates, false);
  assert.equal(reuse.notices.length, 0);

  // A docs-only / release-notes-only commit runs Light checks and skips the full
  // Go jobs while Build and test still succeeds. Stable releases MUST NOT skip
  // full tests, race shards, and vuln scan on that SHA.
  const lightOnly = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: lightOnlySuitePass(),
  });
  assert.equal(lightOnly.runGates, true);
  assert.equal(lightOnly.notices.length, 1);

  // Unlike RC, stable on main with only an in-progress or missing check MUST still run gates.
  const pendingOnMain = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [checkRun(GATE_CHECK_NAME, { status: 'in_progress', conclusion: null })],
  });
  assert.equal(pendingOnMain.runGates, true);
  assert.equal(pendingOnMain.notices.length, 1);

  const missingOnMain = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [],
  });
  assert.equal(missingOnMain.runGates, true);
});

test('stable rejects mismatched suites, missing race shards, non-github-actions checks, failures, and API errors', () => {
  const missingShard = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: fullSuitePass().filter((run) => run.name !== 'Race detector (other 2/2)'),
  });
  assert.equal(missingShard.runGates, true);

  const splitAcrossSuites = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: fullSuitePass(1001).map((run, idx) =>
      idx === 0 ? { ...run, check_suite: { id: 2002 } } : run,
    ),
  });
  assert.equal(splitAcrossSuites.runGates, true);

  const thirdPartyPass = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: fullSuitePass().map((run) => ({ ...run, app: { slug: 'third-party-bot' } })),
  });
  assert.equal(thirdPartyPass.runGates, true);

  const mixedPassAndFail = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [
      ...fullSuitePass(1001),
      checkRun('Race detector (other 1/2)', { conclusion: 'failure', check_suite: { id: 1002 } }),
    ],
  });
  assert.equal(mixedPassAndFail.runGates, true);

  const lookupError = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    fetchFailed: true,
  });
  assert.equal(lookupError.runGates, true);
  assert.match(lookupError.notices[0], /Could not verify/);
});

test('stable respects run_gates=true and never blindly skips on run_gates=false', () => {
  const forced = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'true',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: fullSuitePass(),
  });
  assert.equal(forced.runGates, true);

  const falseWithLightOnly = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'false',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: lightOnlySuitePass(),
  });
  assert.equal(falseWithLightOnly.runGates, true);
  assert.match(falseWithLightOnly.notices[0], /treating run_gates=false as auto/);

  const falseWithFullPass = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'false',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: fullSuitePass(),
  });
  assert.equal(falseWithFullPass.runGates, false);
  assert.match(falseWithFullPass.notices[0], /treating run_gates=false as auto/);
});

test('prerelease/RC preserves fast-track on main and light CI, respects explicit overrides, and fails closed on failure or API error', () => {
  const rcLightOnly = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'auto',
    ref: 'refs/heads/feat/docs',
    sha: '73d80e17',
    checkRuns: lightOnlySuitePass(),
  });
  assert.equal(rcLightOnly.runGates, false);

  const rcMainPending = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [checkRun(GATE_CHECK_NAME, { status: 'in_progress', conclusion: null })],
  });
  assert.equal(rcMainPending.runGates, false);

  const rcBranchPending = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'auto',
    ref: 'refs/heads/feat/test',
    sha: '73d80e17',
    checkRuns: [checkRun(GATE_CHECK_NAME, { status: 'in_progress', conclusion: null })],
  });
  assert.equal(rcBranchPending.runGates, true);

  const rcMainFailed = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [
      ...fullSuitePass(1001),
      checkRun(GATE_CHECK_NAME, { conclusion: 'failure', check_suite: { id: 1002 } }),
    ],
  });
  assert.equal(rcMainFailed.runGates, true);

  const rcFetchFailed = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    fetchFailed: true,
  });
  assert.equal(rcFetchFailed.runGates, true);

  const rcExplicitFalse = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'false',
    ref: 'refs/heads/feat/test',
    sha: '73d80e17',
    checkRuns: [checkRun(GATE_CHECK_NAME, { conclusion: 'failure' })],
  });
  assert.equal(rcExplicitFalse.runGates, false);

  const rcExplicitTrue = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'true',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: fullSuitePass(),
  });
  assert.equal(rcExplicitTrue.runGates, true);
});

test('summarizeGateChecks ignores unrelated checks and counts skipped/neutral as non-failure', () => {
  const summary = summarizeGateChecks([
    checkRun('Other check', { conclusion: 'failure' }),
    ...lightOnlySuitePass(1002),
    ...fullSuitePass(1001),
    checkRun('Tests', { status: 'in_progress', conclusion: null, check_suite: { id: 1003 } }),
  ]);
  assert.deepEqual(summary, {
    aggregatePassed: 2,
    fullSuitesPassed: 1,
    failed: 0,
    pending: 1,
  });
});

test('FULL_GATE_CHECK_NAMES stays in sync with .github/workflows/ci.yml job names', () => {
  const ci = readFileSync(resolve(REPO_ROOT, '.github/workflows/ci.yml'), 'utf8');
  for (const name of FULL_GATE_CHECK_NAMES) {
    const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    assert.match(
      ci,
      new RegExp(`name:\\s*'?${escaped}'?(?:,|\\s|$)`),
      `expected ci.yml to define check "${name}"`,
    );
  }
});
