import test from 'node:test';
import assert from 'node:assert/strict';
import { sameIPSet, progressPct, formatCDNTrials } from '../static/js/views/settings-cdn-optimizer.js';

test('system DNS is applied only for an empty input, and pool ordering is immaterial', () => {
  assert.ok(sameIPSet('', ''));
  assert.ok(!sameIPSet('192.0.2.10', ''));
  assert.ok(!sameIPSet(',', ''));
  assert.ok(sameIPSet('192.0.2.1, 192.0.2.2', '192.0.2.2,192.0.2.1'));
});

test('pool comparison continues from the previous phase when zero done is omitted', () => {
  let last = 0;
  for (const phase of ['probing', 'benchmarking', 'benchmarking_cold', 'comparing_pools']) {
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
