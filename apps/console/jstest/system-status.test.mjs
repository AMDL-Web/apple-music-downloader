import test from 'node:test';
import assert from 'node:assert/strict';

test('superseded log pages cannot advance the next request’s cursor', async (t) => {
  globalThis.window = new EventTarget();
  globalThis.document = Object.assign(new EventTarget(), { baseURI: 'http://localhost/console/' });
  t.after(() => {
    delete globalThis.window;
    delete globalThis.document;
  });
  const { refreshStatus, statusEpoch } = await import('../static/js/ui/system-status.js');
  const pending = [];
  t.mock.method(globalThis, 'fetch', (url) => {
    const reply = Promise.withResolvers();
    pending.push({ query: new URL(url).searchParams, reply });
    return reply.promise;
  });
  const page = (cursor) => Response.json({ next_cursor: cursor, logs: [{ sequence: cursor, time: new Date().toISOString() }] });
  const old = refreshStatus('logs');
  statusEpoch();
  const fresh = refreshStatus('logs');
  pending[1].reply.resolve(page(2));
  await fresh;
  pending[0].reply.resolve(page(99));
  await old;
  const check = refreshStatus('logs');
  pending[2].reply.resolve(page(3));
  await check;
  assert.equal(pending[2].query.get('cursor'), '2');
});
