import assert from 'node:assert/strict';
import test from 'node:test';

import { findOnlineZ16Runners, GITHUB_WINDOWS_RUNNER, selectZ16Runner } from './select-z16-runner.mjs';

const ONLINE_Z16 = JSON.stringify({
  total_count: 1,
  runners: [
    {
      name: 'rog-z16-amdl-gpu',
      status: 'online',
      busy: false,
      labels: [
        { name: 'self-hosted' },
        { name: 'Windows' },
        { name: 'X64' },
        { name: 'z16' },
        { name: 'z16-gpu' },
      ],
    },
  ],
});

const OFFLINE_Z16 = JSON.stringify({
  total_count: 1,
  runners: [
    {
      name: 'rog-z16-amdl-gpu',
      status: 'offline',
      busy: false,
      labels: [{ name: 'self-hosted' }, { name: 'Windows' }, { name: 'z16' }, { name: 'z16-gpu' }],
    },
  ],
});

test('selectZ16Runner routes official non-fork PR to Z16 for Windows tests and unsigned GPU visual gate', () => {
  const res = selectZ16Runner({
    isOfficialRepo: true,
    isFork: false,
    hasToken: true,
    runnersJson: ONLINE_Z16,
    eventName: 'pull_request',
    gpuVisual: true,
    gpuAlreadySigned: false,
  });
  assert.deepEqual(JSON.parse(res.windows_runner), ['self-hosted', 'Windows', 'X64', 'z16']);
  assert.equal(res.use_z16_windows, 'true');
  assert.equal(res.use_z16_gpu, 'true');
});

test('selectZ16Runner skips Z16 GPU gate when PR head already has a trusted GPU Visual Gate status', () => {
  const res = selectZ16Runner({
    isOfficialRepo: true,
    isFork: false,
    hasToken: true,
    runnersJson: ONLINE_Z16,
    eventName: 'pull_request',
    gpuVisual: true,
    gpuAlreadySigned: true,
  });
  assert.equal(res.use_z16_windows, 'true');
  assert.equal(res.use_z16_gpu, 'false');
  assert.match(res.reason, /already-signed/);
});

test('selectZ16Runner always falls back to GitHub windows-latest on offline, fork, non-official, disabled, or probe error', () => {
  const cases = [
    ['offline', { isOfficialRepo: true, isFork: false, hasToken: true, runnersJson: OFFLINE_Z16, gpuVisual: true }],
    ['fork', { isOfficialRepo: true, isFork: true, hasToken: true, runnersJson: ONLINE_Z16, gpuVisual: true }],
    ['non-official', { isOfficialRepo: false, isFork: false, hasToken: true, runnersJson: ONLINE_Z16, gpuVisual: true }],
    ['disabled', { enabled: 'false', isOfficialRepo: true, isFork: false, hasToken: true, runnersJson: ONLINE_Z16, gpuVisual: true }],
    ['no-token', { isOfficialRepo: true, isFork: false, hasToken: false, runnersJson: ONLINE_Z16, gpuVisual: true }],
    ['probe-error', { isOfficialRepo: true, isFork: false, hasToken: true, probeError: true, runnersJson: ONLINE_Z16, gpuVisual: true }],
    ['bad-json', { isOfficialRepo: true, isFork: false, hasToken: true, runnersJson: '{broken', gpuVisual: true }],
  ];
  for (const [label, opts] of cases) {
    const res = selectZ16Runner({ eventName: 'pull_request', ...opts });
    assert.deepEqual(JSON.parse(res.windows_runner), GITHUB_WINDOWS_RUNNER, label);
    assert.equal(res.use_z16_windows, 'false', label);
    assert.equal(res.use_z16_gpu, 'false', label);
  }
});

test('selectZ16Runner allows Windows tests on push/workflow_call while restricting GPU gate to pull_request', () => {
  const res = selectZ16Runner({
    isOfficialRepo: true,
    isFork: false,
    hasToken: true,
    runnersJson: ONLINE_Z16,
    eventName: 'workflow_call',
    gpuVisual: true,
  });
  assert.equal(res.use_z16_windows, 'true');
  assert.equal(res.use_z16_gpu, 'false');
});

test('findOnlineZ16Runners ignores non-Windows or missing-label runners', () => {
  const stats = findOnlineZ16Runners({
    runners: [
      { status: 'online', busy: false, labels: ['self-hosted', 'Linux', 'z16'] },
      { status: 'online', busy: true, labels: ['self-hosted', 'Windows', 'z16'] },
    ],
  }, 'z16');
  assert.deepEqual(stats, { total: 1, idle: 0 });
});
