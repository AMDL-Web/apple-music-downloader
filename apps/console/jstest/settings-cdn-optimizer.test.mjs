import test from 'node:test';
import assert from 'node:assert/strict';
import { createMediaCDNOptimizer } from '../static/js/lib/media-cdn-optimizer.js';
import { sameIPSet, toggleCDNIP, progressPct, formatCDNTrials } from '../static/js/views/settings-cdn-optimizer.js';

test('system DNS is applied only for an empty input, and pool ordering is immaterial', () => {
  assert.ok(sameIPSet('', ''));
  assert.ok(!sameIPSet('192.0.2.10', ''));
  assert.ok(!sameIPSet(',', ''));
  assert.ok(!sameIPSet('not-an-ip', ''));
  assert.ok(!sameIPSet('192.0.2.1, ', '192.0.2.1'));
  assert.ok(sameIPSet('192.0.2.1, 192.0.2.2', '192.0.2.2,192.0.2.1'));
  assert.ok(sameIPSet('2001:DB8:0:0:0:0:0:10, 2001:db8::10', '2001:db8::10'));
});

test('toggleCDNIP matches canonical IPv6 spellings and removes all duplicate pins', () => {
  assert.equal(toggleCDNIP('2001:db8:0:0:0:0:0:10', '2001:db8::10'), '');
  assert.equal(toggleCDNIP('192.0.2.1, 2001:DB8:0000::10, 2001:db8::10', '2001:db8::10'), '192.0.2.1');
  assert.equal(toggleCDNIP('192.0.2.1, 192.0.2.1', '192.0.2.1'), '');
  assert.equal(toggleCDNIP('192.0.2.1', '2001:db8:0:0:0:0:0:10'), '192.0.2.1, 2001:db8::10');
});

test('pool comparison continues from the previous phase when zero done is omitted', () => {
  let last = 0;
  for (const phase of ['probing', 'benchmarking', 'benchmarking_cold', 'comparing_pools', 'validating']) {
    const start = progressPct({ phase, total: 6 });
    const end = progressPct({ phase, total: 6, done: 6 });
    assert.ok(last <= start && start < end && end < 100, phase);
    last = end;
  }
});

test('trials distinguish partial rates, insufficient timeouts and ordinary failures', () => {
  const samples_mbps = [2.2, 0, 0];
  assert.equal(formatCDNTrials({ samples_mbps, sample_timeouts: [true, true, false] }), '2.2* / —* / —');
  assert.equal(formatCDNTrials({ samples_mbps }), '2.2 / — / —');
});

function session(t, reads) {
  const applied = [], started = [];
  let value = '192.0.2.1', status;
  const tool = createMediaCDNOptimizer({
    input: () => value,
    apply: (v) => applied.push(v),
    publish: (s) => { status = s; },
    read: async () => reads.shift(),
    start: async (v) => {
      started.push(v);
      return { state: 'completed', current_value: v, measured_at: String(started.length) };
    },
    cancel: async () => {},
  });
  t.after(() => tool.dispose());
  return { tool, applied, started, status: () => status, edit: (v) => { value = v; } };
}

test('a network change prevents Apply and restarts once per open drawer', async (t) => {
  const changed = { state: 'stale', note: 'network_changed' };
  const { tool, applied, started, status, edit } = session(t, [changed, changed]);
  await tool.toggle();
  edit('192.0.2.3');
  await tool.choose('');
  assert.deepEqual(started, ['192.0.2.1', '192.0.2.3']);
  await tool.choose('192.0.2.2');
  assert.deepEqual(applied, []);
  assert.equal(status().snap.state, 'stale');
  assert.equal(started.length, 2);
});

test('freshness is checked again on reopen and before applying the exact measurement', async (t) => {
  const next = { state: 'completed', measured_at: '2' };
  const { tool, started, applied } = session(t, [{ state: 'stale', note: 'expired' }, next, { ...next, measured_at: '3' }]);
  await tool.toggle();
  await tool.toggle();
  await tool.toggle();
  assert.equal(started.length, 2);
  await tool.choose('');
  await tool.choose('192.0.2.20');
  assert.deepEqual(applied, ['']);
});

test('an edit, close or hide during the backend check cannot overwrite a draft', async (t) => {
  for (const action of ['edit', 'close', 'hide']) {
    const { promise, resolve } = Promise.withResolvers();
    const { tool, applied, edit } = session(t, [promise]);
    await tool.toggle();
    const pending = tool.choose('');
    if (action === 'edit') edit('192.0.2.7');
    if (action === 'close') await tool.toggle();
    if (action === 'hide') tool.setVisible(false);
    resolve({ state: 'completed', measured_at: '1' });
    await pending;
    assert.deepEqual(applied, [], action);
  }
});

test('an offline result waits for a visible reconnection before retrying', async (t) => {
  const { tool, started, applied, status } = session(t, [
    { state: 'stale', note: 'offline' },
    { state: 'stale', note: 'network_changed' },
  ]);
  await tool.toggle();
  await tool.choose('');
  assert.equal(status().snap.note, 'offline');
  tool.setVisible(false);
  assert.equal(started.length, 1);
  await tool.setVisible(true);
  assert.equal(started.length, 2);
  assert.deepEqual(applied, []);
});

test('a failed freshness check clears the choices and keeps the draft', async (t) => {
  const { tool, applied, status } = session(t, [Promise.reject(new Error('Offline'))]);
  await tool.toggle();
  await tool.choose('');
  assert.equal(status().error, 'Offline');
  assert.equal(status().snap, null);
  assert.deepEqual(applied, []);
});

test('resuming during a slow start cannot replace the run with an earlier snapshot', async (t) => {
  const { promise, resolve } = Promise.withResolvers();
  let state;
  const tool = createMediaCDNOptimizer({
    input: () => '',
    publish: (s) => { state = s; },
    start: () => promise,
    read: async () => ({ state: 'completed', measured_at: 'older' }),
  });
  t.after(() => tool.dispose());
  const pending = tool.toggle();
  tool.setVisible(false);
  await tool.setVisible(true);
  resolve({ state: 'running', phase: 'probing' });
  await pending;
  assert.equal(state.snap.state, 'running');
});

test('losing the validated DNS route prevents clearing a pin without starting another test', async (t) => {
  const { tool, started, applied, status } = session(t, [{ state: 'stale', note: 'dns_changed' }]);
  await tool.toggle();
  await tool.choose('');
  assert.equal(started.length, 1);
  assert.deepEqual(applied, []);
  assert.equal(status().snap.note, 'dns_changed');
});
