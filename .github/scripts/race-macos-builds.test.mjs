import assert from 'node:assert/strict';
import { mkdtempSync, readFileSync, rmSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { test } from 'node:test';
import { cleanupRaceRuns, formatSummaryMarkdown, raceMacOSBuilds } from './race-macos-builds.mjs';
import { AVREA_MACOS_RUNNER, GITHUB_MACOS_RUNNER, selectMacOSRunner } from './select-macos-runner.mjs';

function jsonResponse(status, body) {
  const text = body === undefined ? '' : JSON.stringify(body);
  return {
    ok: status >= 200 && status < 300,
    status,
    async text() {
      return text;
    },
  };
}

function baseOpts(fetchImpl, extra = {}) {
  return {
    fetchImpl,
    sleep: async () => {},
    log: () => {},
    repo: 'AMDL-Web/apple-music-downloader',
    token: 'test-token',
    dispatchRef: 'main',
    checkoutRef: 'abcdef123456',
    version: 'v2.2.3-rc.2',
    commit: 'abcdef12',
    buildDate: '2026-12-08T02:00:00Z',
    raceId: '999-1',
    pollIntervalMs: 0,
    artifactVerifyIntervalMs: 0,
    retryDelayMs: 0,
    discoveryIntervalMs: 0,
    ...extra,
  };
}

test('hosted winner immediately cancels slower in-progress self-hosted run', async () => {
  const cancelled = [];
  let pollCount = 0;

  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      const body = JSON.parse(init.body);
      const id = body.inputs.runner === 'hosted' ? 101 : 202;
      return jsonResponse(200, {
        workflow_run_id: id,
        html_url: `https://github.com/AMDL-Web/apple-music-downloader/actions/runs/${id}`,
      });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/101')) {
      pollCount += 1;
      return jsonResponse(200, {
        id: 101,
        status: pollCount >= 2 ? 'completed' : 'in_progress',
        conclusion: pollCount >= 2 ? 'success' : null,
        updated_at: '2026-12-08T02:02:00Z',
      });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/202')) {
      return jsonResponse(200, {
        id: 202,
        status: 'in_progress',
        conclusion: null,
        updated_at: '2026-12-08T02:01:00Z',
      });
    }
    if (method === 'GET' && url.includes('/actions/runs/101/artifacts')) {
      return jsonResponse(200, {
        artifacts: [{ id: 1, name: 'desktop-macOS', expired: false, size_in_bytes: 1234 }],
      });
    }
    if (method === 'POST' && url.endsWith('/actions/runs/202/cancel')) {
      cancelled.push(202);
      return jsonResponse(202, {});
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  const result = await raceMacOSBuilds(baseOpts(fetchImpl));
  assert.equal(result.fallbackDirect, false);
  assert.equal(result.winner.runner, 'hosted');
  assert.equal(result.winner.runId, 101);
  assert.deepEqual(cancelled, [202]);
  assert.equal(result.loser.cancelResult, 'cancelled');
});

test('self-hosted winner immediately cancels queued hosted run without waiting', async () => {
  const cancelled = [];

  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      const body = JSON.parse(init.body);
      const id = body.inputs.runner === 'hosted' ? 301 : 302;
      return jsonResponse(200, { workflow_run_id: id });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/301')) {
      return jsonResponse(200, { id: 301, status: 'queued', conclusion: null });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/302')) {
      return jsonResponse(200, {
        id: 302,
        status: 'completed',
        conclusion: 'success',
        updated_at: '2026-12-08T02:01:30Z',
      });
    }
    if (method === 'GET' && url.includes('/actions/runs/302/artifacts')) {
      return jsonResponse(200, {
        artifacts: [{ id: 2, name: 'desktop-macOS', expired: false }],
      });
    }
    if (method === 'POST' && url.endsWith('/actions/runs/301/cancel')) {
      cancelled.push(301);
      return jsonResponse(202, {});
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  const result = await raceMacOSBuilds(baseOpts(fetchImpl));
  assert.equal(result.winner.runner, 'self-hosted');
  assert.equal(result.winner.runId, 302);
  assert.deepEqual(cancelled, [301]);
});

test('photo finish picks earliest completed run and skips cancelling already-completed loser', async () => {
  const cancelled = [];

  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      const body = JSON.parse(init.body);
      const id = body.inputs.runner === 'hosted' ? 401 : 402;
      return jsonResponse(200, { workflow_run_id: id });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/401')) {
      return jsonResponse(200, {
        id: 401,
        status: 'completed',
        conclusion: 'success',
        updated_at: '2026-12-08T02:03:05Z',
      });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/402')) {
      return jsonResponse(200, {
        id: 402,
        status: 'completed',
        conclusion: 'success',
        updated_at: '2026-12-08T02:03:01Z',
      });
    }
    if (method === 'GET' && url.includes('/artifacts')) {
      return jsonResponse(200, {
        artifacts: [{ id: 9, name: 'desktop-macOS', expired: false }],
      });
    }
    if (method === 'POST' && url.endsWith('/cancel')) {
      cancelled.push(url);
      return jsonResponse(409, {});
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  const result = await raceMacOSBuilds(baseOpts(fetchImpl));
  assert.equal(result.winner.runner, 'self-hosted');
  assert.equal(result.winner.runId, 402);
  assert.deepEqual(cancelled, []);
});

test('survives single-lane failure and adopts the other runner once it succeeds', async () => {
  let hostedPolls = 0;

  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      const body = JSON.parse(init.body);
      return jsonResponse(200, { workflow_run_id: body.inputs.runner === 'hosted' ? 501 : 502 });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/502')) {
      return jsonResponse(200, { id: 502, status: 'completed', conclusion: 'failure' });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/501')) {
      hostedPolls += 1;
      return jsonResponse(200, {
        id: 501,
        status: hostedPolls >= 2 ? 'completed' : 'in_progress',
        conclusion: hostedPolls >= 2 ? 'success' : null,
        updated_at: '2026-12-08T02:04:00Z',
      });
    }
    if (method === 'GET' && url.includes('/actions/runs/501/artifacts')) {
      return jsonResponse(200, {
        artifacts: [{ id: 5, name: 'desktop-macOS', expired: false }],
      });
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  const result = await raceMacOSBuilds(baseOpts(fetchImpl));
  assert.equal(result.winner.runner, 'hosted');
  assert.equal(result.winner.runId, 501);
  assert.equal(result.loser.conclusion, 'failure');
});

test('rejects when both workers fail', async () => {
  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      const body = JSON.parse(init.body);
      return jsonResponse(200, { workflow_run_id: body.inputs.runner === 'hosted' ? 601 : 602 });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/601')) {
      return jsonResponse(200, { id: 601, status: 'completed', conclusion: 'failure' });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/602')) {
      return jsonResponse(200, { id: 602, status: 'completed', conclusion: 'timed_out' });
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  await assert.rejects(
    () => raceMacOSBuilds(baseOpts(fetchImpl)),
    /All macOS race workers failed: hosted=failure.*self-hosted=timed_out/,
  );
});

test('falls back directly to macos-latest when neither worker can be dispatched', async () => {
  const fetchImpl = async (url, init = {}) => {
    if (init.method === 'POST' && url.endsWith('/dispatches')) {
      return jsonResponse(404, { message: 'Not Found' });
    }
    throw new Error(`unexpected request: ${init.method} ${url}`);
  };

  const result = await raceMacOSBuilds(baseOpts(fetchImpl));
  assert.equal(result.fallbackDirect, true);
  assert.equal(result.winner, null);
});

test('discovers run IDs by race_id when dispatch returns 204 No Content and tolerates delayed artifact listing', async () => {
  let artifactChecks = 0;

  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      return jsonResponse(204);
    }
    if (method === 'GET' && url.includes('/runs?event=workflow_dispatch')) {
      return jsonResponse(200, {
        workflow_runs: [
          { id: 701, name: 'Desktop macOS (hosted · v2.2.3-rc.2 · 999-1-hosted)' },
          { id: 702, name: 'Desktop macOS (self-hosted · v2.2.3-rc.2 · 999-1-self-hosted)' },
        ],
      });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/701')) {
      return jsonResponse(200, {
        id: 701,
        status: 'completed',
        conclusion: 'success',
        updated_at: '2026-12-08T02:02:00Z',
      });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/702')) {
      return jsonResponse(200, { id: 702, status: 'in_progress', conclusion: null });
    }
    if (method === 'GET' && url.includes('/actions/runs/701/artifacts')) {
      artifactChecks += 1;
      return jsonResponse(200, {
        artifacts: artifactChecks >= 2 ? [{ id: 7, name: 'desktop-macOS', expired: false }] : [],
      });
    }
    if (method === 'POST' && url.endsWith('/actions/runs/702/cancel')) {
      return jsonResponse(202, {});
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  const result = await raceMacOSBuilds(baseOpts(fetchImpl));
  assert.equal(result.winner.runner, 'hosted');
  assert.equal(result.winner.runId, 701);
  assert.equal(artifactChecks, 2);
});

test('skips a succeeded run missing desktop-macOS artifact and falls back to remaining runner', async () => {
  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      const body = JSON.parse(init.body);
      return jsonResponse(200, { workflow_run_id: body.inputs.runner === 'hosted' ? 801 : 802 });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/802')) {
      return jsonResponse(200, {
        id: 802,
        status: 'completed',
        conclusion: 'success',
        updated_at: '2026-12-08T02:01:00Z',
      });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/801')) {
      return jsonResponse(200, {
        id: 801,
        status: 'completed',
        conclusion: 'success',
        updated_at: '2026-12-08T02:02:00Z',
      });
    }
    if (method === 'GET' && url.includes('/actions/runs/802/artifacts')) {
      return jsonResponse(200, { artifacts: [] });
    }
    if (method === 'GET' && url.includes('/actions/runs/801/artifacts')) {
      return jsonResponse(200, {
        artifacts: [{ id: 8, name: 'desktop-macOS', expired: false }],
      });
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  const result = await raceMacOSBuilds(baseOpts(fetchImpl, { artifactVerifyAttempts: 1 }));
  assert.equal(result.winner.runner, 'hosted');
  assert.equal(result.winner.runId, 801);
});

test('cleanupRaceRuns cancels lingering non-winner runs and leaves winner untouched', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'amdl-macos-race-'));
  const stateFile = join(dir, 'state.json');
  try {
    const cancelled = [];
    const fetchImpl = async (url, init = {}) => {
      const method = init.method || 'GET';
      if (method === 'POST' && url.endsWith('/dispatches')) {
        const body = JSON.parse(init.body);
        return jsonResponse(200, { workflow_run_id: body.inputs.runner === 'hosted' ? 901 : 902 });
      }
      if (method === 'GET' && url.endsWith('/actions/runs/901')) {
        return jsonResponse(200, { id: 901, status: 'completed', conclusion: 'success' });
      }
      if (method === 'GET' && url.endsWith('/actions/runs/902')) {
        return jsonResponse(200, { id: 902, status: 'in_progress', conclusion: null });
      }
      if (method === 'GET' && url.includes('/actions/runs/901/artifacts')) {
        return jsonResponse(200, {
          artifacts: [{ id: 91, name: 'desktop-macOS', expired: false }],
        });
      }
      if (method === 'POST' && url.endsWith('/actions/runs/902/cancel')) {
        cancelled.push(902);
        return jsonResponse(202, {});
      }
      throw new Error(`unexpected request: ${method} ${url}`);
    };

    await raceMacOSBuilds(baseOpts(fetchImpl, { stateFile }));
    const saved = JSON.parse(readFileSync(stateFile, 'utf8'));
    assert.equal(saved.winnerRunId, 901);

    cancelled.length = 0;
    const cleaned = await cleanupRaceRuns({
      fetchImpl,
      sleep: async () => {},
      log: () => {},
      token: 't',
      stateFile,
    });
    assert.equal(cleaned.checked, 1);
    assert.deepEqual(cleaned.cancelled, [902]);
    assert.deepEqual(cancelled, [902]);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('cleanupRaceRuns cancels workers mid-dispatch using persisted IDs and pre-recorded race IDs', async () => {
  const dir = mkdtempSync(join(tmpdir(), 'amdl-macos-race-mid-'));
  const stateFile = join(dir, 'state.json');
  try {
    let releaseHostedDispatch;
    const hostedBlocked = new Promise((resolve) => {
      releaseHostedDispatch = resolve;
    });
    let selfHostedPersisted;
    const waitSelfHostedPersisted = new Promise((resolve) => {
      selfHostedPersisted = resolve;
    });

    const raceFetch = async (url, init = {}) => {
      const method = init.method || 'GET';
      if (method === 'POST' && url.endsWith('/dispatches')) {
        const body = JSON.parse(init.body);
        if (body.inputs.runner === 'self-hosted') {
          queueMicrotask(selfHostedPersisted);
          return jsonResponse(200, { workflow_run_id: 1002 });
        }
        // Hold hosted dispatch open to simulate cancellation mid-dispatch.
        await hostedBlocked;
        return jsonResponse(404, { message: 'cancelled' });
      }
      if (method === 'GET' && url.endsWith('/actions/runs/1002')) {
        return jsonResponse(200, { id: 1002, status: 'completed', conclusion: 'cancelled' });
      }
      throw new Error(`unexpected race request: ${method} ${url}`);
    };

    const racePromise = raceMacOSBuilds(baseOpts(raceFetch, { stateFile }));
    await waitSelfHostedPersisted;
    // Allow persistState after self-hosted resolution to flush.
    await new Promise((r) => setTimeout(r, 10));

    const midState = JSON.parse(readFileSync(stateFile, 'utf8'));
    assert.equal(midState.runs.find((r) => r.runner === 'self-hosted').runId, 1002);
    assert.equal(midState.runs.find((r) => r.runner === 'hosted').runId, null);
    assert.equal(midState.runs.find((r) => r.runner === 'hosted').candidateRaceId, '999-1-hosted');

    const cancelled = [];
    const cleanupFetch = async (url, init = {}) => {
      const method = init.method || 'GET';
      if (method === 'GET' && url.includes('/runs?event=workflow_dispatch')) {
        return jsonResponse(200, {
          workflow_runs: [
            { id: 1001, name: 'Desktop macOS (hosted · v2.2.3-rc.2 · 999-1-hosted)' },
          ],
        });
      }
      if (method === 'GET' && (url.endsWith('/actions/runs/1001') || url.endsWith('/actions/runs/1002'))) {
        return jsonResponse(200, { status: 'queued', conclusion: null });
      }
      if (method === 'POST' && url.endsWith('/actions/runs/1001/cancel')) {
        cancelled.push(1001);
        return jsonResponse(202, {});
      }
      if (method === 'POST' && url.endsWith('/actions/runs/1002/cancel')) {
        cancelled.push(1002);
        return jsonResponse(202, {});
      }
      throw new Error(`unexpected cleanup request: ${method} ${url}`);
    };

    const cleaned = await cleanupRaceRuns({
      fetchImpl: cleanupFetch,
      sleep: async () => {},
      log: () => {},
      token: 't',
      stateFile,
      discoveryAttempts: 1,
      discoveryIntervalMs: 0,
    });
    assert.equal(cleaned.checked, 2);
    assert.deepEqual(cleaned.cancelled.sort((a, b) => a - b), [1001, 1002]);
    assert.deepEqual(cancelled.sort((a, b) => a - b), [1001, 1002]);

    releaseHostedDispatch();
    await assert.rejects(() => racePromise, /All macOS race workers failed/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test('forwards arch in dispatch inputs and verifies per-arch artifactName', async () => {
  const dispatchedInputs = [];
  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      const body = JSON.parse(init.body);
      dispatchedInputs.push(body.inputs);
      return jsonResponse(200, { workflow_run_id: body.inputs.runner === 'hosted' ? 1101 : 1102 });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/1101')) {
      return jsonResponse(200, { id: 1101, status: 'completed', conclusion: 'success' });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/1102')) {
      return jsonResponse(200, { id: 1102, status: 'queued', conclusion: null });
    }
    if (method === 'GET' && url.includes('/actions/runs/1101/artifacts')) {
      return jsonResponse(200, {
        artifacts: [{ id: 11, name: 'desktop-macOS-arm64', expired: false }],
      });
    }
    if (method === 'POST' && url.endsWith('/actions/runs/1102/cancel')) {
      return jsonResponse(202, {});
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  const result = await raceMacOSBuilds(
    baseOpts(fetchImpl, {
      raceId: '999-1-arm64',
      arch: 'arm64',
      artifactName: 'desktop-macOS-arm64',
    }),
  );
  assert.equal(result.winner.runId, 1101);
  assert.deepEqual(
    dispatchedInputs.map((i) => ({ runner: i.runner, arch: i.arch, race_id: i.race_id })),
    [
      { runner: 'hosted', arch: 'arm64', race_id: '999-1-arm64-hosted' },
      { runner: 'self-hosted', arch: 'arm64', race_id: '999-1-arm64-self-hosted' },
    ],
  );
});

test('avrea primary lane falls back directly to macos-latest when cancelled by quota exhaustion', async () => {
  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      const body = JSON.parse(init.body);
      assert.equal(body.inputs.runner, 'avrea');
      return jsonResponse(200, {
        workflow_run_id: 1201,
        html_url: 'https://github.com/AMDL-Web/apple-music-downloader/actions/runs/1201',
      });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/1201')) {
      return jsonResponse(200, {
        id: 1201,
        status: 'completed',
        conclusion: 'cancelled',
        html_url: 'https://github.com/AMDL-Web/apple-music-downloader/actions/runs/1201',
      });
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  const result = await raceMacOSBuilds(
    baseOpts(fetchImpl, {
      runners: ['avrea'],
      fallbackOnUnavailable: true,
      queueTimeoutMs: 90_000,
    }),
  );
  assert.equal(result.fallbackDirect, true);
  assert.equal(result.winner, null);
  assert.match(result.reason, /avrea=cancelled/);
  const summary = formatSummaryMarkdown(result);
  assert.match(summary, /falling back directly to GitHub `macos-latest`/);
  assert.match(summary, /\| `avrea` \| \[#1201\]/);
});

test('avrea primary lane cancels queued run and falls back to macos-latest past queueTimeoutMs', async () => {
  const cancelled = [];
  let currentNow = 0;

  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      return jsonResponse(200, { workflow_run_id: 1301 });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/1301')) {
      currentNow += 50_000;
      return jsonResponse(200, { id: 1301, status: 'queued', conclusion: null });
    }
    if (method === 'POST' && url.endsWith('/actions/runs/1301/cancel')) {
      cancelled.push(1301);
      return jsonResponse(202, {});
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  const result = await raceMacOSBuilds(
    baseOpts(fetchImpl, {
      now: () => currentNow,
      runners: ['avrea'],
      fallbackOnUnavailable: true,
      queueTimeoutMs: 90_000,
    }),
  );
  assert.equal(result.fallbackDirect, true);
  assert.deepEqual(cancelled, [1301]);
  assert.match(result.reason, /avrea=queue_timeout/);
});

test('avrea primary lane falls back to macos-latest after 12 consecutive status poll failures', async () => {
  const cancelled = [];
  let polls = 0;

  const fetchImpl = async (url, init = {}) => {
    const method = init.method || 'GET';
    if (method === 'POST' && url.endsWith('/dispatches')) {
      return jsonResponse(200, { workflow_run_id: 1401 });
    }
    if (method === 'GET' && url.endsWith('/actions/runs/1401')) {
      polls += 1;
      return jsonResponse(503, { message: 'Service Unavailable' });
    }
    if (method === 'POST' && url.endsWith('/actions/runs/1401/cancel')) {
      cancelled.push(1401);
      return jsonResponse(202, {});
    }
    throw new Error(`unexpected request: ${method} ${url}`);
  };

  const result = await raceMacOSBuilds(
    baseOpts(fetchImpl, {
      runners: ['avrea'],
      fallbackOnUnavailable: true,
      queueTimeoutMs: 90_000,
    }),
  );
  assert.equal(polls, 12);
  assert.equal(result.fallbackDirect, true);
  assert.deepEqual(cancelled, [1401]);
  assert.match(result.reason, /12 consecutive GitHub API poll failures/);
});

test('selectMacOSRunner defaults to Avrea with fallback on official repo and honors kill switch and forks', () => {
  const officialDefault = selectMacOSRunner({
    isOfficialRepo: true,
    isAllowedEvent: true,
    hasToken: false,
  });
  assert.equal(officialDefault.macos_mode, 'avrea');
  assert.equal(officialDefault.use_worker, 'true');
  assert.equal(officialDefault.worker_runners, 'avrea');
  assert.equal(officialDefault.fallback_on_unavailable, 'true');
  assert.equal(officialDefault.macos_runner, AVREA_MACOS_RUNNER);

  const avreaDisabled = selectMacOSRunner({
    avreaEnabled: 'false',
    isOfficialRepo: true,
    isAllowedEvent: true,
    hasToken: false,
  });
  assert.equal(avreaDisabled.macos_mode, 'hosted');
  assert.equal(avreaDisabled.use_worker, 'false');
  assert.equal(avreaDisabled.worker_runners, '');
  assert.equal(avreaDisabled.macos_runner, GITHUB_MACOS_RUNNER);

  const fork = selectMacOSRunner({
    isOfficialRepo: false,
    isAllowedEvent: true,
  });
  assert.equal(fork.macos_mode, 'hosted');
  assert.equal(fork.use_worker, 'false');
  assert.equal(fork.macos_runner, GITHUB_MACOS_RUNNER);

  const onlineSelfHosted = JSON.stringify({
    runners: [
      {
        status: 'online',
        busy: false,
        labels: [{ name: 'self-hosted' }, { name: 'macOS' }, { name: 'amdl-macos' }],
      },
    ],
  });
  const avreaPlusSelfHosted = selectMacOSRunner({
    isOfficialRepo: true,
    isAllowedEvent: true,
    hasToken: true,
    runnersJson: onlineSelfHosted,
  });
  assert.equal(avreaPlusSelfHosted.macos_mode, 'avrea-race');
  assert.equal(avreaPlusSelfHosted.worker_runners, 'avrea,self-hosted');
  assert.equal(avreaPlusSelfHosted.fallback_on_unavailable, 'true');
});

test('desktop.yml allows Avrea/self-hosted runner selection for main push reusable workflow calls', () => {
  const desktopYml = readFileSync(new URL('../workflows/desktop.yml', import.meta.url), 'utf8');
  const match = desktopYml.match(/^\s*IS_ALLOWED_EVENT:\s*\$\{\{\s*(.+?)\s*\}\}\s*$/m);
  assert.ok(match, 'desktop.yml must define IS_ALLOWED_EVENT');
  const expr = match[1];
  // Reusable workflows invoked from main.yml on push keep github.event_name == 'push'.
  assert.match(expr, /github\.event_name == 'push' && github\.ref == 'refs\/heads\/main'/);
  assert.match(expr, /github\.event_name == 'workflow_dispatch'/);
  assert.match(expr, /github\.event_name == 'workflow_call'/);
});
