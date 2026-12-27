import assert from 'node:assert/strict';
import test from 'node:test';
import {
  BLACKSMITH_RUNNER,
  GITHUB_RUNNER,
  selectRunner,
} from './select-runner.mjs';

const ONLINE_GCP = JSON.stringify({
  runners: [
    {
      name: 'amdl-gcp-c4d-1a',
      status: 'online',
      busy: false,
      labels: [{ name: 'self-hosted' }, { name: 'Linux' }, { name: 'X64' }, { name: 'gcp-c4d' }],
    },
    {
      name: 'amdl-gcp-c4d-1b',
      status: 'online',
      busy: true,
      labels: [{ name: 'self-hosted' }, { name: 'Linux' }, { name: 'X64' }, { name: 'gcp-c4d' }],
    },
  ],
});

const OFFLINE_GCP = JSON.stringify({
  runners: [
    {
      name: 'amdl-gcp-c4d-1a',
      status: 'offline',
      busy: false,
      labels: [{ name: 'self-hosted' }, { name: 'Linux' }, { name: 'X64' }, { name: 'gcp-c4d' }],
    },
  ],
});

test('non-PR events and external forks always stay on GitHub free runners without waking GCP', () => {
  for (const eventName of ['push', 'workflow_call', 'workflow_dispatch', 'schedule']) {
    const res = selectRunner({
      eventName,
      gcpEnabled: 'true',
      hasRunnersProbe: true,
      runnersJson: ONLINE_GCP,
      hasToken: true,
      usageJson: JSON.stringify({ billing_minutes: 100 }),
    });
    assert.deepEqual(JSON.parse(res.heavy_runner), GITHUB_RUNNER);
    assert.equal(res.use_gcp, 'false');
    assert.equal(res.use_blacksmith, 'false');
    assert.equal(res.need_gcp_wake, 'false');
  }

  const fork = selectRunner({
    eventName: 'pull_request',
    isFork: true,
    gcpEnabled: 'true',
    hasRunnersProbe: true,
    runnersJson: ONLINE_GCP,
    hasToken: true,
    usageJson: JSON.stringify({ billing_minutes: 100 }),
  });
  assert.deepEqual(JSON.parse(fork.heavy_runner), GITHUB_RUNNER);
  assert.equal(fork.use_gcp, 'false');
  assert.equal(fork.use_blacksmith, 'false');
  assert.equal(fork.need_gcp_wake, 'false');
});

test('Tier 1 selects online GCP C4D runners on same-repo PRs without burning Blacksmith quota', () => {
  const res = selectRunner({
    eventName: 'pull_request',
    gcpEnabled: 'true',
    hasRunnersProbe: true,
    runnersJson: ONLINE_GCP,
    hasToken: true,
    usageJson: JSON.stringify({ billing_minutes: 6000 }),
  });
  assert.deepEqual(JSON.parse(res.heavy_runner), ['self-hosted', 'Linux', 'X64', 'gcp-c4d']);
  assert.equal(res.use_gcp, 'true');
  assert.equal(res.use_blacksmith, 'false');
  assert.equal(res.need_gcp_wake, 'false');
  assert.match(res.reason, /gcp-online\(1\/2\)/);
});

test('offline GCP requests async wake while immediately falling back to Blacksmith or GitHub', () => {
  const toBlacksmith = selectRunner({
    eventName: 'pull_request',
    gcpEnabled: 'true',
    hasRunnersProbe: true,
    runnersJson: OFFLINE_GCP,
    hasToken: true,
    usageJson: JSON.stringify({ billing_minutes: 400 }),
  });
  assert.deepEqual(JSON.parse(toBlacksmith.heavy_runner), BLACKSMITH_RUNNER);
  assert.equal(toBlacksmith.use_gcp, 'false');
  assert.equal(toBlacksmith.use_blacksmith, 'true');
  assert.equal(toBlacksmith.need_gcp_wake, 'true');

  const toGitHub = selectRunner({
    eventName: 'pull_request',
    gcpEnabled: 'true',
    hasRunnersProbe: true,
    runnersJson: OFFLINE_GCP,
    hasToken: true,
    usageJson: JSON.stringify({ billing_minutes: 5600 }),
  });
  assert.deepEqual(JSON.parse(toGitHub.heavy_runner), GITHUB_RUNNER);
  assert.equal(toGitHub.use_gcp, 'false');
  assert.equal(toGitHub.use_blacksmith, 'false');
  assert.equal(toGitHub.need_gcp_wake, 'true');
});

test('GCP kill switch suppresses both GCP routing and async wake', () => {
  const res = selectRunner({
    eventName: 'pull_request',
    gcpEnabled: 'false',
    hasRunnersProbe: true,
    runnersJson: ONLINE_GCP,
    hasToken: true,
    usageJson: JSON.stringify({ billing_minutes: 5600 }),
  });
  assert.deepEqual(JSON.parse(res.heavy_runner), GITHUB_RUNNER);
  assert.equal(res.use_gcp, 'false');
  assert.equal(res.need_gcp_wake, 'false');
});
