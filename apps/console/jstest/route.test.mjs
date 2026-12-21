import test from 'node:test';
import assert from 'node:assert/strict';
import { historyIndex, refusedMove, parseHash } from '../static/js/lib/route.js';
import { resolveUrl, toApiError } from '../static/js/api.js';

test('a job id with a malformed percent escape is Not found, not a thrown URIError', () => {
  for (const h of ['#/queue/foo%80', '#/showcase/%E0%A4%A', '#/new/%', '#/queue/%E0%A4%A?tab=all', '#/queue/albums/%E0%A4%A']) {
    assert.equal(parseHash(h).page, 'notfound', h);
    assert.equal(parseHash(h).jobId, null, h);
  }
  assert.equal(parseHash('#/queue/a%20b').jobId, 'a b', 'a valid escape still decodes');
});

test('API URLs resolve against the server root above the console', () => {
  assert.equal(resolveUrl('/api/v1/downloads', { limit: 1 }, 'http://h:18080/console/'), 'http://h:18080/api/v1/downloads?limit=1');
  assert.equal(resolveUrl('/api/v1/health', undefined, 'https://h/amdl/console/'), 'https://h/amdl/api/v1/health');
  assert.equal(resolveUrl('/api/v1/system', {}, 'http://h/console/#/system'), 'http://h/api/v1/system');
});

test('toApiError reads the 2.0 error envelope', () => {
  const e = toApiError(404, { error: { code: 'job_not_found', message: 'job job_1 not found', details: {} } }, 'fallback');
  assert.equal(e.status, 404);
  assert.equal(e.code, 'job_not_found');
  assert.equal(e.message, 'job job_1 not found');
  const bare = toApiError(502, null, 'GET /x failed with HTTP 502.');
  assert.equal(bare.message, 'GET /x failed with HTTP 502.');
  assert.equal(bare.code, '');
});

test('refusedMove undoes a refused hash change without adding an entry', () => {
  assert.equal(historyIndex({ amdlIdx: 3 }), 3);
  assert.equal(historyIndex(null), null);
  assert.equal(historyIndex({ other: 1 }), null);
  assert.deepEqual(refusedMove(5, null), { undo: -1, redo: null }, 'a link pushed a new entry');
  assert.deepEqual(refusedMove(5, { amdlIdx: 4 }), { undo: 1, redo: -1 }, 'Back');
  assert.deepEqual(refusedMove(5, { amdlIdx: 7 }), { undo: -2, redo: 2 }, 'Forward twice');
  assert.equal(refusedMove(5, { amdlIdx: 5 }).undo, 0, 'the same stamp cannot be undone through the history');
});

test('library music-video routes follow the Apple Music library and alias old record URLs to queue', () => {
  const lib = parseHash('#/library?kind=music-videos&q=North');
  assert.equal(lib.page, 'library');
  assert.deepEqual(lib.params, { kind: 'music-videos', q: 'North' });

  const aliased = parseHash('#/library/music-videos/70001');
  assert.deepEqual(aliased, { page: 'queue', jobId: null, record: { kind: 'music-videos', id: '70001' }, params: {}, replace: true });
});
