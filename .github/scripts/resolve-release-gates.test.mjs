import assert from 'node:assert/strict';
import test from 'node:test';

import {
  GATE_CHECK_NAME,
  resolveReleaseGates,
  summarizeGateChecks,
} from './resolve-release-gates.mjs';

const passedRun = (overrides = {}) => ({
  name: GATE_CHECK_NAME,
  status: 'completed',
  conclusion: 'success',
  app: { slug: 'github-actions' },
  ...overrides,
});

const failedRun = (overrides = {}) => ({
  name: GATE_CHECK_NAME,
  status: 'completed',
  conclusion: 'failure',
  app: { slug: 'github-actions' },
  ...overrides,
});

const pendingRun = (overrides = {}) => ({
  name: GATE_CHECK_NAME,
  status: 'in_progress',
  conclusion: null,
  app: { slug: 'github-actions' },
  ...overrides,
});

test('stable auto reuses gate only when exact commit has a completed GitHub Actions pass and zero failures', () => {
  const reuse = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [passedRun()],
  });
  assert.equal(reuse.runGates, false);
  assert.equal(reuse.notices.length, 0);

  // Unlike RC, stable on main with only an in-progress or missing check MUST still run gates.
  const pendingOnMain = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [pendingRun()],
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

test('stable rejects non-github-actions check runs, mixed pass+failure, and lookup errors', () => {
  const thirdPartyPass = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [passedRun({ app: { slug: 'third-party-bot' } })],
  });
  assert.equal(thirdPartyPass.runGates, true);

  const mixedPassAndFail = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [passedRun(), failedRun()],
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
    checkRuns: [passedRun()],
  });
  assert.equal(forced.runGates, true);

  const falseWithoutPass = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'false',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [],
  });
  assert.equal(falseWithoutPass.runGates, true);
  assert.match(falseWithoutPass.notices[0], /treating run_gates=false as auto/);

  const falseWithPass = resolveReleaseGates({
    prerelease: false,
    inputRunGates: 'false',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [passedRun()],
  });
  assert.equal(falseWithPass.runGates, false);
  assert.match(falseWithPass.notices[0], /treating run_gates=false as auto/);
});

test('prerelease/RC preserves fast-track on main, respects explicit overrides, and fails closed on failure or API error', () => {
  const rcMainPending = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [pendingRun()],
  });
  assert.equal(rcMainPending.runGates, false);

  const rcBranchPending = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'auto',
    ref: 'refs/heads/feat/test',
    sha: '73d80e17',
    checkRuns: [pendingRun()],
  });
  assert.equal(rcBranchPending.runGates, true);

  const rcMainFailed = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'auto',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [passedRun(), failedRun()],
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
    checkRuns: [failedRun()],
  });
  assert.equal(rcExplicitFalse.runGates, false);

  const rcExplicitTrue = resolveReleaseGates({
    prerelease: true,
    inputRunGates: 'true',
    ref: 'refs/heads/main',
    sha: '73d80e17',
    checkRuns: [passedRun()],
  });
  assert.equal(rcExplicitTrue.runGates, true);
});

test('summarizeGateChecks ignores unrelated checks and counts skipped/neutral as non-failure', () => {
  const summary = summarizeGateChecks([
    { name: 'Other check', status: 'completed', conclusion: 'failure', app: { slug: 'github-actions' } },
    passedRun({ conclusion: 'skipped' }),
    passedRun({ conclusion: 'neutral' }),
    passedRun(),
    pendingRun(),
  ]);
  assert.deepEqual(summary, { passed: 1, failed: 0, pending: 1 });
});
