import test from 'node:test';
import assert from 'node:assert/strict';

import { ApiError, uploadCloudLibraryFile } from '../static/js/api.js';
import { eligibleCloudAccounts } from '../static/js/lib/cloud-library.js';

function withMockFetch(handler, fn) {
  const orig = globalThis.fetch;
  globalThis.fetch = handler;
  return Promise.resolve()
    .then(fn)
    .finally(() => {
      globalThis.fetch = orig;
    });
}

test('uploadCloudLibraryFile propagates structured ApiError on 413 and 409', async () => {
  await withMockFetch(async () => ({
    ok: false,
    status: 413,
    statusText: 'Payload Too Large',
    text: async () => JSON.stringify({ error: { code: 'request_too_large', message: 'file exceeds 200 MiB' } }),
  }), async () => {
    await assert.rejects(
      () => uploadCloudLibraryFile({ accountId: 'acc-us', file: new Blob(['x']), filename: 'big.flac' }),
      (err) => err instanceof ApiError && err.status === 413 && err.code === 'request_too_large',
    );
  });

  await withMockFetch(async () => ({
    ok: false,
    status: 409,
    statusText: 'Conflict',
    text: async () => JSON.stringify({ error: { code: 'manual_token_forbidden', message: 'manual token cannot write' } }),
  }), async () => {
    await assert.rejects(
      () => uploadCloudLibraryFile({ accountId: 'acc-us', file: new Blob(['x']), filename: 'ok.m4a' }),
      (err) => err instanceof ApiError && err.status === 409 && err.code === 'manual_token_forbidden',
    );
  });
});

test('uploadCloudLibraryFile omits unset optional multipart fields', async () => {
  let seenForm = null;
  await withMockFetch(async (_url, init) => {
    seenForm = init.body;
    return {
      ok: true,
      status: 202,
      statusText: 'Accepted',
      text: async () => JSON.stringify({ id: 'cj-min-1', status: 'queued' }),
    };
  }, async () => {
    await uploadCloudLibraryFile({ accountId: 'acc-jp', file: new Blob(['data']), filename: 'song.m4a' });
  });
  assert.equal(seenForm.get('account_id'), 'acc-jp');
  assert.equal(seenForm.has('allow_duplicate'), false);
  assert.equal(seenForm.has('strict_mp4_padding'), false);
  assert.equal(seenForm.has('metadata'), false);
  assert.equal(seenForm.has('artwork'), false);
});

test('eligibleCloudAccounts handles empty, null, and all-degraded responses safely', () => {
  assert.deepEqual(eligibleCloudAccounts(null), []);
  assert.deepEqual(eligibleCloudAccounts({}), []);
  assert.deepEqual(eligibleCloudAccounts({ accounts: [] }), []);
  assert.deepEqual(
    eligibleCloudAccounts({
      accounts: [
        { id: 'a', state: 'missing', enabled: true },
        { id: 'b', state: 'active', enabled: false },
        { id: 'c', state: 'active', enabled: true, locked: true },
      ],
    }),
    [],
  );
});
