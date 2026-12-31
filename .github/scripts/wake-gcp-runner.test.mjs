import test from 'node:test';
import assert from 'node:assert/strict';
import { buildCandidates, wakeGcpRunner } from './wake-gcp-runner.mjs';

function mockResponse(status, body) {
  const text = typeof body === 'string' ? body : JSON.stringify(body);
  return {
    ok: status >= 200 && status < 300,
    status,
    async text() {
      return text;
    },
  };
}

test('buildCandidates deduplicates identical primary and standby entries', () => {
  assert.deepEqual(
    buildCandidates({
      GCP_ZONE: 'us-central1-a',
      GCP_INSTANCE: 'amdl-ci-c4d-1',
      GCP_FALLBACK_ZONE: 'us-central1-a',
      GCP_FALLBACK_INSTANCE: 'amdl-ci-c4d-1',
    }),
    [{ zone: 'us-central1-a', instance: 'amdl-ci-c4d-1', role: 'primary' }],
  );

  assert.deepEqual(
    buildCandidates({
      GCP_ZONE: 'us-central1-a',
      GCP_INSTANCE: 'amdl-ci-c4d-1',
      GCP_FALLBACK_ZONE: 'us-central1-b',
      GCP_FALLBACK_INSTANCE: 'amdl-ci-c4d-2',
    }),
    [
      { zone: 'us-central1-a', instance: 'amdl-ci-c4d-1', role: 'primary' },
      { zone: 'us-central1-b', instance: 'amdl-ci-c4d-2', role: 'standby' },
    ],
  );
});

test('wakeGcpRunner does not start another VM when standby is already booting', async () => {
  const calls = [];
  const res = await wakeGcpRunner({
    project: 'proj',
    token: 'tok',
    candidates: [
      { zone: 'us-central1-a', instance: 'c4d-1', role: 'primary' },
      { zone: 'us-central1-b', instance: 'c4d-2', role: 'standby' },
    ],
    pollDelaysMs: [0, 0],
    log: () => {},
    fetchImpl: async (url, opts) => {
      calls.push(`${opts.method} ${url}`);
      if (url.includes('/c4d-1')) return mockResponse(200, { status: 'TERMINATED' });
      if (url.includes('/c4d-2')) return mockResponse(200, { status: 'STAGING' });
      throw new Error(`unexpected ${url}`);
    },
  });

  assert.equal(res.triggered, true);
  assert.equal(res.activeInstance, 'c4d-2');
  assert.equal(res.reason, 'already-active');
  assert.equal(calls.some((c) => c.startsWith('POST ')), false);
});

test('wakeGcpRunner starts primary and skips standby when primary enters STAGING', async () => {
  const calls = [];
  let c4d1Status = 'TERMINATED';
  const res = await wakeGcpRunner({
    project: 'proj',
    token: 'tok',
    candidates: [
      { zone: 'us-central1-a', instance: 'c4d-1', role: 'primary' },
      { zone: 'us-central1-b', instance: 'c4d-2', role: 'standby' },
    ],
    pollDelaysMs: [0, 0],
    log: () => {},
    fetchImpl: async (url, opts) => {
      calls.push(`${opts.method} ${url}`);
      if (opts.method === 'POST' && url.endsWith('/c4d-1/start')) {
        c4d1Status = 'STAGING';
        return mockResponse(200, { name: 'op-1', status: 'RUNNING' });
      }
      if (url.includes('/c4d-1')) return mockResponse(200, { status: c4d1Status });
      if (url.includes('/c4d-2')) return mockResponse(200, { status: 'TERMINATED' });
      throw new Error(`unexpected ${url}`);
    },
  });

  assert.equal(res.triggered, true);
  assert.equal(res.activeInstance, 'c4d-1');
  assert.equal(res.activeZone, 'us-central1-a');
  assert.equal(res.reason, 'started');
  assert.equal(calls.some((c) => c.includes('/c4d-2/start')), false);
});

test('wakeGcpRunner fails over to standby when primary remains TERMINATED (stockout)', async () => {
  const logs = [];
  let c4d2Status = 'TERMINATED';
  const res = await wakeGcpRunner({
    project: 'proj',
    token: 'tok',
    candidates: [
      { zone: 'us-central1-a', instance: 'c4d-1', role: 'primary' },
      { zone: 'us-central1-b', instance: 'c4d-2', role: 'standby' },
    ],
    pollDelaysMs: [0, 0],
    log: (m) => logs.push(m),
    fetchImpl: async (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/c4d-1/start')) {
        // Async stockout: HTTP 200 accepted, but instance stays TERMINATED.
        return mockResponse(200, { name: 'op-stockout', status: 'RUNNING' });
      }
      if (opts.method === 'POST' && url.endsWith('/c4d-2/start')) {
        c4d2Status = 'STAGING';
        return mockResponse(200, { name: 'op-ok', status: 'RUNNING' });
      }
      if (url.includes('/c4d-1')) return mockResponse(200, { status: 'TERMINATED' });
      if (url.includes('/c4d-2')) return mockResponse(200, { status: c4d2Status });
      throw new Error(`unexpected ${url}`);
    },
  });

  assert.equal(res.triggered, true);
  assert.equal(res.activeInstance, 'c4d-2');
  assert.equal(res.activeZone, 'us-central1-b');
  assert.equal(res.reason, 'started');
  assert.ok(logs.some((l) => l.includes('likely zone stockout')));
});

test('wakeGcpRunner returns triggered=false when every candidate fails to start', async () => {
  const logs = [];
  const res = await wakeGcpRunner({
    project: 'proj',
    token: 'tok',
    candidates: [
      { zone: 'us-central1-a', instance: 'c4d-1', role: 'primary' },
      { zone: 'us-central1-b', instance: 'c4d-2', role: 'standby' },
    ],
    pollDelaysMs: [0, 0],
    log: (m) => logs.push(m),
    fetchImpl: async (url, opts) => {
      if (opts.method === 'POST' && url.endsWith('/c4d-1/start')) {
        return mockResponse(200, { name: 'op-1', status: 'RUNNING' });
      }
      if (opts.method === 'POST' && url.endsWith('/c4d-2/start')) {
        return mockResponse(503, { error: { message: 'ZONE_RESOURCE_POOL_EXHAUSTED' } });
      }
      return mockResponse(200, { status: 'TERMINATED' });
    },
  });

  assert.equal(res.triggered, false);
  assert.equal(res.reason, 'all-failed');
  assert.ok(logs.some((l) => l.includes('skipping 60s wake wait')));
});
