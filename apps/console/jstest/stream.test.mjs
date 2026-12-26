import test from 'node:test';
import assert from 'node:assert/strict';
import {
  backoffDelay,
  withCursor,
  isNewerCursor,
  isFeatureUnavailable,
  endsStream,
  StreamClient,
  claimSecondary,
  releaseSecondary,
  currentSecondary,
  createCoalescer,
  EPOCH_AFTER_MS,
} from '../static/js/lib/stream.js';
import * as stream from '../static/js/lib/stream.js';

const tick = () => new Promise((r) => setImmediate(r));
async function settle(n = 6) {
  for (let i = 0; i < n; i++) await tick();
}

/** Manual timers and clock. */
function fakeEnv() {
  let now = 1_000_000;
  let seq = 0;
  const timers = new Map();
  return {
    timers,
    now: () => now,
    advance(ms) {
      now += ms;
    },
    setTimeout(fn, ms) {
      const id = ++seq;
      timers.set(id, { fn, at: now + ms, ms });
      return id;
    },
    clearTimeout(id) {
      timers.delete(id);
    },
    /** Runs the earliest timer, moving the clock to it. */
    runNext() {
      let best = null;
      for (const [id, t] of timers) if (!best || t.at < best[1].at) best = [id, t];
      if (!best) return false;
      timers.delete(best[0]);
      now = Math.max(now, best[1].at);
      best[1].fn();
      return true;
    },
    random: () => 0.5,
  };
}

/** A stream body we can write to; it errors when the request is aborted. */
function liveBody(signal) {
  let ctrl;
  const body = new ReadableStream({
    start(c) {
      ctrl = c;
    },
  });
  signal.addEventListener('abort', () => {
    try {
      ctrl.error(new DOMException('aborted', 'AbortError'));
    } catch {
      // already closed
    }
  });
  const enc = new TextEncoder();
  return {
    body,
    write: (s) => ctrl.enqueue(enc.encode(s)),
    close: () => ctrl.close(),
  };
}

test('backoff doubles from 1 s to a 30 s cap with ±20% jitter', () => {
  const mid = () => 0.5;
  assert.deepEqual([0, 1, 2, 3, 4, 5, 9].map((a) => backoffDelay(a, mid)), [1000, 2000, 4000, 8000, 16000, 30000, 30000]);
  assert.equal(backoffDelay(2, () => 0), 3200);
  assert.equal(backoffDelay(2, () => 1), 4800);
  assert.equal(backoffDelay(0, () => 0), 1000, 'never below 1 s');
  assert.equal(backoffDelay(5, () => 1), 30000, 'never above 30 s');
});

test('withCursor and isNewerCursor', () => {
  assert.equal(withCursor('http://h/api/v1/downloads/events', 42), 'http://h/api/v1/downloads/events?cursor=42');
  assert.equal(withCursor('http://h/api/v1/logs/stream?level=info', '7'), 'http://h/api/v1/logs/stream?level=info&cursor=7');
  assert.equal(withCursor('http://h/x', null), 'http://h/x');
  assert.equal(withCursor('http://h/x', 0), 'http://h/x');
  assert.equal(isNewerCursor(null, '1'), true);
  assert.equal(isNewerCursor('9', '10'), true, 'numeric, not lexical');
  assert.equal(isNewerCursor('10', '9'), false);
  assert.equal(isNewerCursor('10', '10'), false);
  assert.equal(isNewerCursor('10', 'abc'), false);
});

test('events advance the cursor and a closed stream resumes from it', async () => {
  const env = fakeEnv();
  const urls = [];
  const bodies = [];
  env.fetch = async (url, init) => {
    urls.push(url);
    const b = liveBody(init.signal);
    bodies.push(b);
    return new Response(b.body, { status: 200 });
  };
  const events = [];
  const states = [];
  let closes = 0;
  const client = new StreamClient({
    url: 'http://h/api/v1/downloads/events',
    cursor: 100,
    env,
    onEvent: (ev) => events.push(ev),
    onState: (s) => states.push(s.state),
    onClose: () => closes++,
  }).start();
  await settle();
  assert.equal(urls[0], 'http://h/api/v1/downloads/events?cursor=100');
  assert.equal(client.state, 'live');

  bodies[0].write('id: 101\nevent: download_upserted\ndata: {"event_id":101}\n\n: keepalive\n\nid: 105\nevent: download_deleted\ndata: {"event_id":105}\n\n');
  await settle();
  assert.deepEqual(events.map((e) => [e.type, e.id]), [
    ['download_upserted', '101'],
    ['download_deleted', '105'],
  ]);
  assert.equal(client.cursor, '105');

  bodies[0].close();
  await settle();
  assert.equal(closes, 1);
  assert.equal(client.state, 'reconnecting');
  assert.ok(env.runNext(), 'a reconnect is scheduled');
  await settle();
  assert.equal(urls[1], 'http://h/api/v1/downloads/events?cursor=105');
  assert.equal(client.state, 'live');
  client.stop();
  assert.equal(client.state, 'stopped');
  assert.deepEqual(states.slice(0, 2), ['connecting', 'live']);
});

test('204 ends the stream without a reconnect', async () => {
  const env = fakeEnv();
  env.fetch = async () => new Response(null, { status: 204 });
  let ended = null;
  const client = new StreamClient({ url: 'http://h/api/v1/downloads/job_1/events', cursor: 5, env, onEvent: () => {}, onEnd: (r) => (ended = r) }).start();
  await settle();
  assert.deepEqual(ended, { status: 204, body: null });
  assert.equal(client.state, 'ended');
  assert.equal(env.timers.size, 0);
});

test('404 and 400 end the stream and pass the error body on', async () => {
  const env = fakeEnv();
  env.fetch = async () =>
    new Response(JSON.stringify({ error: { code: 'invalid_request', message: 'bad cursor' } }), { status: 400, headers: { 'Content-Type': 'application/json' } });
  let ended = null;
  new StreamClient({ url: 'http://h/x', env, onEvent: () => {}, onEnd: (r) => (ended = r) }).start();
  await settle();
  assert.equal(ended.status, 400);
  assert.equal(ended.body.error.code, 'invalid_request');
  assert.equal(env.timers.size, 0);
});

test('503 feature_unavailable ends the stream; any other 503 is retried', async () => {
  const off = { error: { code: 'feature_unavailable', message: 'the log buffer is not available in this process' } };
  assert.equal(isFeatureUnavailable(503, off), true);
  assert.equal(isFeatureUnavailable(503, { error: { code: 'queue_full', message: 'full' } }), false);
  assert.equal(isFeatureUnavailable(503, null), false, 'a proxy page has no envelope');
  assert.equal(isFeatureUnavailable(500, off), false);
  assert.equal(endsStream(404, null), true);
  assert.equal(endsStream(502, null), false);

  const env = fakeEnv();
  env.fetch = async () => new Response(JSON.stringify(off), { status: 503, headers: { 'Content-Type': 'application/json' } });
  let ended = null;
  const client = new StreamClient({ url: 'http://h/api/v1/logs/stream', env, onEvent: () => {}, onEnd: (r) => (ended = r) }).start();
  await settle();
  assert.equal(client.state, 'ended');
  assert.equal(ended.status, 503);
  assert.equal(ended.body.error.code, 'feature_unavailable');
  assert.equal(env.timers.size, 0, 'no reconnect is scheduled');

  const retry = fakeEnv();
  let calls = 0;
  retry.fetch = async () => {
    calls++;
    return new Response('<html>Service Unavailable</html>', { status: 503, headers: { 'Content-Type': 'text/html' } });
  };
  let retryEnded = null;
  const proxied = new StreamClient({ url: 'http://h/api/v1/logs/stream', env: retry, onEvent: () => {}, onEnd: (r) => (retryEnded = r) }).start();
  await settle();
  assert.equal(proxied.state, 'reconnecting');
  assert.equal(retryEnded, null);
  assert.ok(retry.runNext(), 'a reconnect is scheduled');
  await settle();
  assert.equal(calls, 2);
  proxied.stop();
});

test('failures back off, turn offline after a minute and resync after five', async () => {
  const env = fakeEnv();
  let fail = true;
  const urls = [];
  env.fetch = async (url, init) => {
    urls.push(url);
    if (fail) throw new TypeError('network down');
    return new Response(liveBody(init.signal).body, { status: 200 });
  };
  let resyncs = 0;
  const client = new StreamClient({ url: 'http://h/x', cursor: 9, env, onEvent: () => {}, onResync: () => resyncs++ }).start();
  await settle();
  assert.equal(client.state, 'reconnecting');
  const delays = [];
  for (let i = 0; i < 4; i++) {
    const [t] = [...env.timers.values()];
    delays.push(t.ms);
    env.runNext();
    await settle();
  }
  assert.deepEqual(delays, [1000, 2000, 4000, 8000]);
  env.advance(60000);
  env.runNext();
  await settle();
  assert.equal(client.state, 'offline');
  env.advance(5 * 60000);
  fail = false;
  client.retryNow();
  await settle();
  assert.equal(client.state, 'live');
  assert.equal(resyncs, 1);
  assert.ok(urls.every((u) => u === 'http://h/x?cursor=9'), 'every retry resumes from the same cursor');
  client.stop();
});

test('a short outage reports onReconnect once and no resync', async () => {
  const env = fakeEnv();
  let fail = false;
  let open = null;
  env.fetch = async (url, init) => {
    if (fail) throw new TypeError('network down');
    open = liveBody(init.signal);
    return new Response(open.body, { status: 200 });
  };
  let reconnects = 0;
  let resyncs = 0;
  const client = new StreamClient({
    url: 'http://h/x',
    cursor: 3,
    env,
    onEvent: () => {},
    onReconnect: () => reconnects++,
    onResync: () => resyncs++,
  }).start();
  await settle();
  assert.equal(client.state, 'live');
  assert.equal(reconnects, 0, 'the first connect is not a reconnect');
  fail = true;
  open.close();
  await settle();
  assert.equal(client.state, 'reconnecting');
  env.runNext();
  await settle();
  assert.equal(client.state, 'reconnecting', 'the server is still down');
  fail = false;
  env.advance(20000);
  env.runNext();
  await settle();
  assert.equal(client.state, 'live');
  assert.equal(reconnects, 1);
  assert.equal(resyncs, 0, 'twenty seconds is not a long outage');
  client.stop();
});

test('a silent connection is dropped by the idle watchdog and retried', async () => {
  const env = fakeEnv();
  let calls = 0;
  env.fetch = async (url, init) => {
    calls++;
    return new Response(liveBody(init.signal).body, { status: 200 });
  };
  const client = new StreamClient({ url: 'http://h/x', env, onEvent: () => {}, idleTimeoutMs: 45000 }).start();
  await settle();
  const idle = [...env.timers.values()].find((t) => t.ms === 45000);
  assert.ok(idle, 'idle watchdog armed');
  env.runNext();
  await settle();
  assert.equal(client.state, 'reconnecting');
  env.runNext();
  await settle();
  assert.equal(calls, 2);
  client.stop();
});

test('the stream pauses 30 s after the tab hides and resumes from the cursor', async () => {
  const env = fakeEnv();
  const listeners = new Set();
  env.document = {
    hidden: false,
    addEventListener: (_, fn) => listeners.add(fn),
    removeEventListener: (_, fn) => listeners.delete(fn),
  };
  const urls = [];
  const bodies = [];
  env.fetch = async (url, init) => {
    urls.push(url);
    const b = liveBody(init.signal);
    bodies.push(b);
    return new Response(b.body, { status: 200 });
  };
  let reconnects = 0;
  let resyncs = 0;
  const client = new StreamClient({
    url: 'http://h/x',
    cursor: 1,
    env,
    onEvent: () => {},
    onReconnect: () => reconnects++,
    onResync: () => resyncs++,
    idleTimeoutMs: 10 ** 9,
  }).start();
  await settle();
  bodies[0].write('id: 3\nevent: log\ndata: {}\n\n');
  await settle();

  env.document.hidden = true;
  for (const fn of listeners) fn();
  const hidden = [...env.timers.values()].find((t) => t.ms === 30000);
  assert.ok(hidden, 'pause scheduled 30 s out');
  env.clearTimeout([...env.timers.entries()].find(([, t]) => t.ms === 10 ** 9)[0]);
  env.runNext();
  await settle();
  assert.equal(client.state, 'paused');

  env.document.hidden = false;
  for (const fn of listeners) fn();
  await settle();
  assert.equal(client.state, 'live');
  assert.equal(urls[1], 'http://h/x?cursor=3');
  assert.equal(reconnects, 1, 'resuming from hidden pause reconciles missed state beacons via onReconnect');
  assert.equal(resyncs, 0, 'hidden pause resume does not force a full epoch resync');
  client.stop();
  assert.equal(listeners.size, 0, 'stop removes the visibility listener');
});

test('a tab hidden for less than 30 s keeps its stream', async () => {
  const env = fakeEnv();
  const listeners = new Set();
  env.document = { hidden: false, addEventListener: (_, fn) => listeners.add(fn), removeEventListener: (_, fn) => listeners.delete(fn) };
  env.fetch = async (url, init) => new Response(liveBody(init.signal).body, { status: 200 });
  const client = new StreamClient({ url: 'http://h/x', env, onEvent: () => {} }).start();
  await settle();
  env.document.hidden = true;
  for (const fn of listeners) fn();
  env.document.hidden = false;
  for (const fn of listeners) fn();
  assert.ok(![...env.timers.values()].some((t) => t.ms === 30000), 'pause timer cancelled');
  assert.equal(client.state, 'live');
  client.stop();
});

test('only one secondary stream at a time', () => {
  const stopped = [];
  const a = { stop: () => stopped.push('a') };
  const b = { stop: () => stopped.push('b') };
  claimSecondary(a);
  claimSecondary(b);
  assert.deepEqual(stopped, ['a']);
  assert.equal(currentSecondary(), b);
  releaseSecondary(a);
  assert.equal(currentSecondary(), b, 'a stale release does not clear the slot');
  releaseSecondary(b);
  assert.equal(currentSecondary(), null);
});

test('the coalescer flushes at most once per interval', () => {
  const env = fakeEnv();
  const batches = [];
  const c = createCoalescer((b) => batches.push(b), 100, env);
  c.push(1);
  c.push(2);
  c.push(3);
  assert.equal(batches.length, 0, 'nothing renders synchronously');
  env.runNext();
  assert.deepEqual(batches, [[1, 2, 3]]);
  c.push(4);
  const [t] = [...env.timers.values()];
  assert.equal(t.ms, 100, 'the next flush waits out the interval');
  env.runNext();
  assert.deepEqual(batches, [[1, 2, 3], [4]]);
  c.push(5);
  c.cancel();
  assert.equal(env.timers.size, 0);
  c.push(6);
  c.flushNow();
  assert.deepEqual(batches[2], [6]);
});

test('the feed bumps the page epoch after a real outage, not after a closed stream that reconnects at once', async () => {
  const env = fakeEnv();
  let fail = false;
  let open = null;
  env.fetch = async (url, init) => {
    if (fail) throw new TypeError('network down');
    open = liveBody(init.signal);
    return new Response(open.body, { status: 200 });
  };
  let reconnects = 0;
  let bumps = 0;
  const client = new StreamClient({
    url: 'http://h/x',
    cursor: 3,
    env,
    onEvent: () => {},
    onReconnect: () => reconnects++,
    resyncAfterMs: EPOCH_AFTER_MS,
    onResync: () => bumps++,
  }).start();
  await settle();
  // A proxy closes the idle stream; the first retry connects again.
  open.close();
  await settle();
  env.advance(1000);
  env.runNext();
  await settle();
  assert.equal(client.state, 'live');
  assert.equal(reconnects, 1);
  assert.equal(bumps, 0, 'a one-second blip leaves the pages alone');
  // The server goes away for a while.
  fail = true;
  open.close();
  await settle();
  env.advance(EPOCH_AFTER_MS + 1000);
  env.runNext();
  await settle();
  fail = false;
  env.advance(1000);
  env.runNext();
  await settle();
  assert.equal(client.state, 'live');
  assert.equal(bumps, 1, 'a restart makes the pages refetch');
  client.stop();
});

test('isOlderCursor: a backend head below the held cursor is another database', () => {
  assert.equal(stream.isOlderCursor('105', 0), true);
  assert.equal(stream.isOlderCursor(105, '7'), true);
  assert.equal(stream.isOlderCursor('105', 105), false);
  assert.equal(stream.isOlderCursor('105', 106), false);
  assert.equal(stream.isOlderCursor(null, 3), false);
  assert.equal(stream.isOlderCursor('105', null), false);
  assert.equal(stream.isOlderCursor('105', undefined), false);
  assert.equal(stream.isOlderCursor('x', 3), false);
});

test('a stream resumes only after its cursor checks out; a replaced database ends it as stale', async () => {
  const env = fakeEnv();
  const urls = [];
  let open = null;
  env.fetch = async (url, init) => {
    urls.push(url);
    open = liveBody(init.signal);
    return new Response(open.body, { status: 200 });
  };
  const asked = [];
  let head = 105;
  let reject = false;
  let stale = 0;
  const states = [];
  const client = new StreamClient({
    url: 'http://h/api/v1/downloads/events',
    cursor: 100,
    env,
    onEvent: () => {},
    onState: (s) => states.push(s.state),
    verifyCursor: async (cursor) => {
      asked.push(cursor);
      if (reject) throw new Error('backend down');
      return !(Number(head) < Number(cursor));
    },
    onStale: () => stale++,
  }).start();
  await settle();
  assert.deepEqual(asked, [], 'the first connect uses the snapshot cursor as is');
  open.write('id: 105\nevent: download_upserted\ndata: {}\n\n');
  await settle();

  // Same database: the stream resumes from its cursor.
  open.close();
  await settle();
  env.runNext();
  await settle();
  assert.deepEqual(asked, ['105']);
  assert.equal(urls[1], 'http://h/api/v1/downloads/events?cursor=105');
  assert.equal(client.state, 'live');

  // The check fails (backend not up yet): a failed connect, retried, no stream opened.
  open.close();
  await settle();
  reject = true;
  env.runNext();
  await settle();
  assert.equal(urls.length, 2);
  assert.equal(client.state, 'reconnecting');
  assert.equal(stale, 0);

  // The backend is back on an empty database: no stream at the old cursor.
  reject = false;
  head = 0;
  env.advance(2000);
  env.runNext();
  await settle();
  assert.deepEqual(asked, ['105', '105', '105']);
  assert.equal(urls.length, 2, 'the old cursor is never sent to the new database');
  assert.equal(stale, 1);
  assert.equal(client.state, 'stopped');
  assert.equal(env.timers.size, 0, 'a stopped client leaves no timers behind');
  assert.ok(states.includes('reconnecting'));
});

test('goOffline drops live stream immediately and goOnline recovers half-open streams with forced resync', async () => {
  const env = fakeEnv();
  let calls = 0;
  const signals = [];
  env.fetch = async (url, init) => {
    calls++;
    signals.push(init.signal);
    return new Response(liveBody(init.signal).body, { status: 200 });
  };
  let reconnects = 0;
  let resyncs = 0;
  const client = new StreamClient({
    url: 'http://h/api/v1/downloads/events',
    cursor: 10,
    env,
    resyncAfterMs: EPOCH_AFTER_MS,
    onEvent: () => {},
    onReconnect: () => reconnects++,
    onResync: () => resyncs++,
  }).start();
  await settle();
  assert.equal(client.state, 'live');
  assert.equal(calls, 1);

  // Browser offline event drops the stream immediately and marks offline without waiting 60s.
  client.goOffline();
  assert.equal(client.state, 'offline');
  assert.equal(signals[0].aborted, true);
  assert.equal(env.timers.size, 0, 'pure browser offline does not spin retry timers');

  // Short offline outage (< EPOCH_AFTER_MS) still triggers onReconnect + onResync on goOnline().
  env.advance(500);
  client.goOnline();
  await settle();
  assert.equal(client.state, 'live');
  assert.equal(calls, 2);
  assert.equal(reconnects, 1);
  assert.equal(resyncs, 1);

  // Half-open stream (still reports live) is torn down and resynced on goOnline().
  client.goOnline();
  await settle();
  assert.equal(signals[1].aborted, true);
  assert.equal(client.state, 'live');
  assert.equal(calls, 3);
  assert.equal(reconnects, 2);
  assert.equal(resyncs, 2);

  // Transport-probe offline with retry: true marks offline immediately and schedules automatic reconnect.
  client.goOffline({ retry: true });
  assert.equal(client.state, 'offline');
  assert.equal(signals[2].aborted, true);
  assert.ok(env.runNext(), 'retry timer scheduled');
  await settle();
  assert.equal(client.state, 'live');
  assert.equal(calls, 4);
  assert.equal(resyncs, 3);
  client.stop();
});
