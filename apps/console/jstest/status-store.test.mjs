import test from 'node:test';
import assert from 'node:assert/strict';
import { createStatusStore } from '../static/js/lib/status-store.js';
import { createErrorLogsReader, logsCursorRegressed } from '../static/js/lib/sysdata.js';

// A fake clock with timers, and fetchers that count their calls and answer
// when the test resolves them.
function rig({ every = { a: 30000, b: 30000 }, keys = ['a', 'b', 'cfg'] } = {}) {
  let t = 1000;
  let hidden = false;
  const timers = new Map();
  let nextId = 1;
  const calls = Object.fromEntries(keys.map((k) => [k, 0]));
  const pending = Object.fromEntries(keys.map((k) => [k, []]));
  const fetchers = Object.fromEntries(
    keys.map((k) => [
      k,
      () => {
        calls[k]++;
        return new Promise((resolve, reject) => pending[k].push({ resolve, reject }));
      },
    ]),
  );
  const store = createStatusStore({
    fetchers,
    every,
    now: () => t,
    setTimer: (fn, ms) => {
      const id = nextId++;
      timers.set(id, { fn, at: t + ms });
      return id;
    },
    clearTimer: (id) => timers.delete(id),
    visible: () => !hidden,
  });
  const flush = () => new Promise((r) => setImmediate(r));
  return {
    store,
    calls,
    async answer(key, value, i = 0) {
      pending[key].splice(i, 1)[0].resolve(value);
      await flush();
    },
    async fail(key, error) {
      pending[key].shift().reject(error);
      await flush();
    },
    pending: (key) => pending[key].length,
    async advance(ms) {
      const end = t + ms;
      for (;;) {
        const due = [...timers].filter(([, v]) => v.at <= end).sort((x, y) => x[1].at - y[1].at)[0];
        if (!due) break;
        t = due[1].at;
        timers.delete(due[0]);
        due[1].fn();
        await flush();
      }
      t = end;
    },
    hide: (v) => (hidden = v),
    timers: () => timers.size,
  };
}

test('a key polls while it has a subscriber and stops with the last one', async () => {
  const r = rig();
  const offA = r.store.subscribe(['a'], () => {});
  const offB = r.store.subscribe(['a'], () => {});
  assert.equal(r.calls.a, 1, 'two subscribers share one read');
  await r.answer('a', { n: 1 });
  await r.advance(30000);
  assert.equal(r.calls.a, 2);
  await r.answer('a', { n: 2 });
  offA();
  await r.advance(30000);
  assert.equal(r.calls.a, 3, 'one subscriber left keeps it polling');
  await r.answer('a', { n: 3 });
  offB();
  assert.equal(r.timers(), 0);
  await r.advance(120000);
  assert.equal(r.calls.a, 3, 'no subscriber, no reads');
  assert.equal(r.calls.b, 0, 'a key nobody subscribes to is never read');
});

test('a key is never read twice inside its interval', async () => {
  const r = rig();
  const off = r.store.subscribe(['a'], () => {});
  await r.answer('a', 1);
  await r.advance(10000);
  off();
  r.store.subscribe(['a'], () => {});
  assert.equal(r.calls.a, 1, 'a revisit within the interval paints the cache and reads nothing');
  assert.deepEqual(r.store.get('a'), { data: 1, error: undefined, at: 1000, okAt: 1000 });
  await r.advance(19999);
  assert.equal(r.calls.a, 1);
  await r.advance(1);
  assert.equal(r.calls.a, 2, 'the next read is one interval after the last began');
});

test('subscribers hear only their keys, and a failed read keeps the last data', async () => {
  const r = rig();
  let heardA = 0;
  let heardB = 0;
  r.store.subscribe(['a'], () => heardA++);
  r.store.subscribe(['b'], () => heardB++);
  await r.answer('a', 'one');
  assert.equal(heardA, 1);
  assert.equal(heardB, 0);
  await r.advance(30000);
  const err = Object.assign(new Error('down'), { status: 0 });
  await r.fail('a', err);
  assert.equal(r.store.get('a').data, 'one');
  assert.equal(r.store.get('a').error, err);
  assert.equal(r.store.get('a').okAt, 1000, 'okAt stays at the last success');
  assert.equal(r.store.get('a').at, 31000);
  assert.equal(r.store.get('b'), undefined, 'no answer yet');
});

test('prime stores an answer so a subscriber reads nothing, and overtakes a read in flight', async () => {
  const r = rig();
  r.store.prime('cfg', { v: 1 });
  r.store.subscribe(['cfg'], () => {});
  assert.equal(r.calls.cfg, 0);
  assert.deepEqual(r.store.get('cfg').data, { v: 1 });
  r.store.subscribe(['a'], () => {});
  r.store.prime('a', 'primed');
  await r.answer('a', 'older');
  assert.equal(r.store.get('a').data, 'primed', 'the older read is dropped');
});

test('a key without an interval reads once, then only after invalidate or an epoch', async () => {
  const r = rig();
  const off = r.store.subscribe(['cfg'], () => {});
  assert.equal(r.calls.cfg, 1);
  await r.answer('cfg', 1);
  await r.advance(600000);
  off();
  r.store.subscribe(['cfg'], () => {});
  assert.equal(r.calls.cfg, 1);
  r.store.invalidate(['cfg']);
  assert.equal(r.calls.cfg, 2);
  await r.answer('cfg', 2);
  r.store.bumpEpoch();
  assert.equal(r.calls.cfg, 3);
});

test('invalidate reads only the named keys, and an unsubscribed key on its next subscribe', async () => {
  const r = rig();
  r.store.subscribe(['a', 'b'], () => {});
  await r.answer('a', 1);
  await r.answer('b', 1);
  r.store.invalidate(['a']);
  assert.equal(r.calls.a, 2);
  assert.equal(r.calls.b, 1);
  r.store.invalidate(['cfg']);
  assert.equal(r.calls.cfg, 0, 'nobody shows cfg, so nothing reads it yet');
  r.store.subscribe(['cfg'], () => {});
  assert.equal(r.calls.cfg, 1);
});

test('an epoch rereads every subscribed key and drops the answers it overtook', async () => {
  const r = rig();
  r.store.subscribe(['a', 'b'], () => {});
  r.store.bumpEpoch();
  assert.equal(r.calls.a, 2);
  assert.equal(r.calls.b, 2);
  await r.answer('a', 'before the outage', 0);
  assert.equal(r.store.get('a'), undefined);
  await r.answer('a', 'after');
  assert.equal(r.store.get('a').data, 'after');
});

test('hidden tabs skip interval reads and focus catches up at most once per gap', async () => {
  const r = rig();
  r.store.subscribe(['a', 'cfg'], () => {});
  await r.answer('a', 1);
  await r.answer('cfg', 1);
  r.hide(true);
  await r.advance(90000);
  assert.equal(r.calls.a, 1, 'no reads while hidden');
  r.hide(false);
  r.store.focus();
  assert.equal(r.calls.a, 2);
  assert.equal(r.calls.cfg, 1, 'focus leaves keys without an interval alone');
  await r.answer('a', 2);
  await r.advance(1000);
  r.store.focus();
  assert.equal(r.calls.a, 2, 'a second focus within 5 s reads nothing');
});

test('an unknown key fails loudly', () => {
  const r = rig();
  assert.throws(() => r.store.subscribe(['nope'], () => {}), /unknown status key: nope/);
});

test('a read still in flight at its tick waits a full interval instead of spinning', async () => {
  const r = rig();
  r.store.subscribe(['a'], () => {});
  await r.advance(90000);
  assert.equal(r.calls.a, 1, 'no second read while the first hangs');
  await r.answer('a', 1);
  await r.advance(30000);
  assert.equal(r.calls.a, 2);
});

test('fast polls share a slow read while a post-write refresh overtakes it', async () => {
  const r = rig();
  const poll = r.store.poll('a');
  assert.equal(r.store.poll('a'), poll);
  const saved = r.store.refresh('a');
  assert.equal(r.store.poll('a'), saved);
  assert.equal(r.calls.a, 2);
  await r.answer('a', 'done', 1);
  await r.answer('a', 'running');
  assert.equal(r.store.get('a').data, 'done');
});

test('scoped poll leases drive drift polling only while attached and stop on release', async () => {
  const r = rig({ every: {}, keys: ['system', 'health', 'accounts'] });
  const offSub = r.store.subscribe(['system', 'accounts'], () => {});
  assert.equal(r.calls.system, 1);
  assert.equal(r.calls.accounts, 1);
  await r.answer('system', { free: 100 });
  await r.answer('accounts', []);

  // Without a poll lease, idle time produces zero periodic reads.
  await r.advance(120000);
  assert.equal(r.calls.system, 1);
  assert.equal(r.calls.accounts, 1);
  assert.equal(r.timers(), 0);

  // Attaching a 30s drift lease on system catches up stale data and polls while mounted.
  const stopOverview = r.store.lease(['system'], 60000);
  assert.equal(r.calls.system, 2, 'stale key refreshes on entering drift view');
  await r.answer('system', { free: 95 });
  const stopSettings = r.store.lease(['system'], 30000);
  await r.advance(30000);
  assert.equal(r.calls.system, 3, 'shortest active lease wins (30s)');
  await r.answer('system', { free: 90 });

  // Releasing the 30s lease relaxes back to 60s; releasing both stops timers completely.
  stopSettings();
  await r.advance(30000);
  assert.equal(r.calls.system, 3, 'no longer polling at 30s');
  await r.advance(30000);
  assert.equal(r.calls.system, 4, 'still polling at 60s');
  await r.answer('system', { free: 85 });

  stopOverview();
  assert.equal(r.timers(), 0, 'all drift timers cleared when last lease ends');
  await r.advance(120000);
  assert.equal(r.calls.system, 4, 'zero reads after all leases release');
  assert.equal(r.calls.accounts, 1, 'unpolled key never polled');
  offSub();
});

test('invalidateIfPolled refreshes only keys with an active drift-poll lease', async () => {
  const r = rig({ every: {}, keys: ['system', 'accounts'] });
  const offSub = r.store.subscribe(['system', 'accounts'], () => {});
  await r.answer('system', 1);
  await r.answer('accounts', 1);

  r.store.invalidateIfPolled(['system', 'accounts']);
  assert.equal(r.calls.system, 1, 'no lease -> no fetch');
  assert.equal(r.calls.accounts, 1);

  const unpoll = r.store.lease(['system'], 30000);
  r.store.invalidateIfPolled(['system', 'accounts']);
  assert.equal(r.calls.system, 2, 'active poll lease -> refreshed');
  assert.equal(r.calls.accounts, 1, 'no poll lease -> untouched');
  unpoll();
  offSub();
});

test('failed push-only reads are never cached as fresh and retry on resubscribe, focus, and bounded backoff', async () => {
  const r = rig({ every: {}, keys: ['accounts', 'logs'] });
  const transient = Object.assign(new Error('503'), { status: 503 });

  // 1) Initial 503 followed by unsubscribe + resubscribe must retry immediately.
  let off = r.store.subscribe(['accounts'], () => {});
  assert.equal(r.calls.accounts, 1);
  await r.fail('accounts', transient);
  assert.equal(r.store.get('accounts').error, transient);
  off();
  assert.equal(r.timers(), 0, 'unsubscribing clears retry timer');

  off = r.store.subscribe(['accounts'], () => {});
  assert.equal(r.calls.accounts, 2, 'errored push-only key is not treated as fresh on resubscribe');
  await r.fail('accounts', transient);

  // 2) Active subscriber backs off through [5s, 15s, 30s] and then stops without spinning.
  await r.advance(4999);
  assert.equal(r.calls.accounts, 2);
  await r.advance(1);
  assert.equal(r.calls.accounts, 3, 'retry #1 at 5s');
  await r.fail('accounts', transient);

  await r.advance(15000);
  assert.equal(r.calls.accounts, 4, 'retry #2 at 15s');
  await r.fail('accounts', transient);

  await r.advance(30000);
  assert.equal(r.calls.accounts, 5, 'retry #3 at 30s');
  await r.fail('accounts', transient);

  assert.equal(r.timers(), 0, 'stops auto-retrying after bounded retry budget');
  await r.advance(120000);
  assert.equal(r.calls.accounts, 5, 'no further background retries after budget exhausted');

  // 3) Tab focus recovers an errored push-only key after focusGapMs.
  r.store.focus();
  assert.equal(r.calls.accounts, 6, 'focus retries errored push-only key');
  await r.answer('accounts', [{ id: 'a1' }]);
  assert.equal(r.store.get('accounts').error, undefined);
  assert.deepEqual(r.store.get('accounts').data, [{ id: 'a1' }]);
  assert.equal(r.timers(), 0);
  off();

  // 4) Permanent errors (e.g. 503 feature_unavailable or 404) do not schedule background retry timers.
  const unavailable = Object.assign(new Error('logs off'), { status: 503, code: 'feature_unavailable' });
  const offLogs = r.store.subscribe(['logs'], () => {});
  await r.fail('logs', unavailable);
  assert.equal(r.timers(), 0, 'permanent feature_unavailable schedules no retry timer');
  await r.advance(60000);
  assert.equal(r.calls.logs, 1);
  offLogs();
});

test('error log reader resets cursor on reconnect or backend sequence rollback after fast restart', async () => {
  const now = Date.parse('2026-12-14T00:00:00Z');
  const seenQueries = [];
  let processGen = 1;
  const reader = createErrorLogsReader(async (q) => {
    seenQueries.push(q);
    if (processGen === 1) {
      return {
        logs: [{ sequence: 500, time: '2026-12-13T23:55:00Z', message: 'old-err' }],
        next_cursor: 500,
      };
    }
    // Restarted process reset sequence counter back to 1.
    if (q.cursor != null && q.cursor >= 1) {
      return { logs: [], next_cursor: 1 };
    }
    return {
      logs: [{ sequence: 1, time: '2026-12-13T23:59:59Z', message: 'new-proc-err' }],
      next_cursor: 1,
    };
  }, () => now);

  const first = await reader.read();
  assert.equal(first.cursor, 500);
  assert.equal(first.entries.length, 1);

  // Simulate backend fast restart (<5s) where cursor rollback is detected automatically.
  processGen = 2;
  assert.equal(logsCursorRegressed(first, { logs: [], next_cursor: 1 }), true);
  const afterRollback = await reader.read();
  assert.equal(afterRollback.cursor, 1);
  assert.deepEqual(afterRollback.entries.map((e) => e.message), ['new-proc-err']);
  assert.ok(seenQueries.some((q) => q.cursor === 500), 'tried incremental cursor first');
  assert.ok(seenQueries[seenQueries.length - 1].since, 'fell back to full 24h window on rollback');

  // Explicit reset() (used by invalidateAllStatus on SSE reconnect) skips stale cursor immediately.
  const countBeforeReset = seenQueries.length;
  reader.reset();
  const afterReset = await reader.read();
  assert.equal(seenQueries.length, countBeforeReset + 1, 'single window query after explicit reset');
  assert.equal(seenQueries[seenQueries.length - 1].cursor, undefined);
  assert.ok(seenQueries[seenQueries.length - 1].since);
  assert.deepEqual(afterReset.entries.map((e) => e.message), ['new-proc-err']);
});
