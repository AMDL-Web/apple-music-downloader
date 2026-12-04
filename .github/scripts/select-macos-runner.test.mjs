import assert from 'node:assert/strict';
import test from 'node:test';

import {
  DEFAULT_SELF_HOSTED_LABEL,
  GITHUB_MACOS_RUNNER,
  findOnlineMacOSRunners,
  selectMacOSRunner,
} from './select-macos-runner.mjs';

const ONLINE_IDLE_PAYLOAD = JSON.stringify({
  total_count: 1,
  runners: [
    {
      id: 1,
      name: 'amdl-macos-ci',
      os: 'macOS',
      status: 'online',
      busy: false,
      labels: [{ name: 'self-hosted' }, { name: 'macOS' }, { name: 'X64' }, { name: 'amdl-macos' }],
    },
  ],
});

test('kill switch forces macos-latest even when runner is online', () => {
  for (const val of ['false', 'FALSE', '0', 'no']) {
    const r = selectMacOSRunner({
      enabled: val,
      hasToken: true,
      runnersJson: ONLINE_IDLE_PAYLOAD,
    });
    assert.equal(r.use_self_hosted, 'false');
    assert.equal(r.macos_runner, GITHUB_MACOS_RUNNER);
    assert.equal(r.reason, 'disabled-by-var');
  }
});

test('non-official repo and disallowed events always fall back to macos-latest', () => {
  const fork = selectMacOSRunner({
    isOfficialRepo: false,
    hasToken: true,
    runnersJson: ONLINE_IDLE_PAYLOAD,
  });
  assert.equal(fork.use_self_hosted, 'false');
  assert.equal(fork.reason, 'non-official-repo');

  const pr = selectMacOSRunner({
    isAllowedEvent: false,
    hasToken: true,
    runnersJson: ONLINE_IDLE_PAYLOAD,
  });
  assert.equal(pr.use_self_hosted, 'false');
  assert.equal(pr.reason, 'disallowed-event');
});

test('missing probe token fails safe to macos-latest unless explicitly forced', () => {
  const safe = selectMacOSRunner({ hasToken: false });
  assert.equal(safe.use_self_hosted, 'false');
  assert.equal(safe.macos_runner, GITHUB_MACOS_RUNNER);
  assert.equal(safe.reason, 'no-probe-token');

  const forced = selectMacOSRunner({ enabled: 'force', hasToken: false });
  assert.equal(forced.use_self_hosted, 'true');
  assert.equal(forced.macos_runner, DEFAULT_SELF_HOSTED_LABEL);
  assert.equal(forced.reason, 'forced-by-var-without-token');
});

test('selects self-hosted macOS runner when online (idle or busy) and falls back when offline', () => {
  const idle = selectMacOSRunner({ hasToken: true, runnersJson: ONLINE_IDLE_PAYLOAD });
  assert.equal(idle.use_self_hosted, 'true');
  assert.equal(idle.macos_runner, DEFAULT_SELF_HOSTED_LABEL);
  assert.equal(idle.reason, 'self-hosted-online(idle=1/1)');

  const busy = selectMacOSRunner({
    hasToken: true,
    runnersJson: JSON.stringify({
      runners: [
        {
          name: 'amdl-macos-ci',
          status: 'online',
          busy: true,
          labels: [{ name: 'self-hosted' }, { name: 'macOS' }, { name: 'amdl-macos' }],
        },
      ],
    }),
  });
  assert.equal(busy.use_self_hosted, 'true');
  assert.equal(busy.reason, 'self-hosted-online(busy=1)');

  const offline = selectMacOSRunner({
    hasToken: true,
    runnersJson: JSON.stringify({
      runners: [
        {
          name: 'amdl-macos-ci',
          status: 'offline',
          busy: false,
          labels: [{ name: 'self-hosted' }, { name: 'macOS' }, { name: 'amdl-macos' }],
        },
      ],
    }),
  });
  assert.equal(offline.use_self_hosted, 'false');
  assert.equal(offline.macos_runner, GITHUB_MACOS_RUNNER);
  assert.equal(offline.reason, 'self-hosted-offline');
});

test('ignores online runners without required labels and fails safe on API errors', () => {
  const wrongLabel = selectMacOSRunner({
    hasToken: true,
    runnersJson: JSON.stringify({
      runners: [
        {
          name: 'other-mac',
          status: 'online',
          busy: false,
          labels: [{ name: 'self-hosted' }, { name: 'macOS' }],
        },
      ],
    }),
  });
  assert.equal(wrongLabel.use_self_hosted, 'false');
  assert.equal(wrongLabel.reason, 'self-hosted-offline');

  const apiErr = selectMacOSRunner({ hasToken: true, probeError: true });
  assert.equal(apiErr.use_self_hosted, 'false');
  assert.equal(apiErr.reason, 'probe-failed');

  const badJson = selectMacOSRunner({ hasToken: true, runnersJson: 'not-json' });
  assert.equal(badJson.use_self_hosted, 'false');
  assert.equal(badJson.reason, 'probe-unparseable');

  assert.equal(findOnlineMacOSRunners({ unexpected: true }), null);
});
