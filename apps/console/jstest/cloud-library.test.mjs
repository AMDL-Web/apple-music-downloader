import test from 'node:test';
import assert from 'node:assert/strict';

import {
  listCloudLibraryTracks,
  editCloudLibraryTracks,
  deleteCloudLibraryTracks,
  createCloudLibraryUpload,
  checkCloudLibraryUpload,
  uploadCloudLibraryFile,
  uploadCloudLibraryBatch,
  previewCloudLibraryTransfer,
  createCloudLibraryTransfer,
  listCloudLibraryJobs,
  getCloudLibraryJob,
  deleteCloudLibraryJob,
  cancelCloudLibraryJob,
  retryCloudLibraryJob,
} from '../static/js/api.js';
import {
  eligibleCloudAccounts,
  eligibleCloudTargets,
  summarizeCloudPreview,
  diffCloudTrackEdit,
  collectPickedAudioFiles,
  planCloudLocalUpload,
} from '../static/js/lib/cloud-library.js';

function withMockFetch(handler, fn) {
  const orig = globalThis.fetch;
  globalThis.fetch = handler;
  return Promise.resolve()
    .then(fn)
    .finally(() => {
      globalThis.fetch = orig;
    });
}

test('cloud-library api wrappers hit exact OpenAPI routes and methods', async () => {
  const calls = [];
  const jsonResp = (data, status = 200) => ({
    ok: status >= 200 && status < 300,
    status,
    statusText: 'OK',
    text: async () => (status === 204 ? '' : JSON.stringify(data)),
  });

  await withMockFetch(async (url, init) => {
    calls.push({ url: String(url), method: init.method, body: init.body, headers: init.headers });
    if (init.method === 'DELETE' && String(url).includes('/jobs/')) return jsonResp(null, 204);
    return jsonResp({ ok: true });
  }, async () => {
    await listCloudLibraryTracks('acc-us', true);
    await editCloudLibraryTracks({ account_id: 'acc-us', edits: [{ cloud_id: 1, title: 'New' }] });
    await deleteCloudLibraryTracks({ account_id: 'acc-us', cloud_ids: [1], mode: 'everywhere' });
    await createCloudLibraryUpload({ account_id: 'acc-us', library: { kind: 'albums', id: '123' } });
    await checkCloudLibraryUpload({ account_id: 'acc-us', file_sha256: ['a'.repeat(64)] });
    await previewCloudLibraryTransfer({ account_id: 'acc-us', url: 'https://music.apple.com/jp/album/x/1', quality: 'strict_aac', local_copy: 'temp_only' });
    await createCloudLibraryTransfer({ account_id: 'acc-us', url: 'https://music.apple.com/jp/album/x/1', quality: 'lossless_alac', local_copy: 'keep_local', create_playlist_name: 'Mix' });
    await listCloudLibraryJobs({ account_id: 'acc-us', limit: 20 });
    await getCloudLibraryJob('cj-1');
    await cancelCloudLibraryJob('cj-1');
    await retryCloudLibraryJob('cj-1');
    await deleteCloudLibraryJob('cj-1');
  });

  const got = calls.map((c) => `${c.method} ${new URL(c.url).pathname}${new URL(c.url).search}`);
  assert.deepEqual(got, [
    'GET /api/v1/cloud-library/tracks?account_id=acc-us&uploaded_only=true',
    'PATCH /api/v1/cloud-library/tracks',
    'DELETE /api/v1/cloud-library/tracks',
    'POST /api/v1/cloud-library/uploads',
    'POST /api/v1/cloud-library/uploads/check',
    'POST /api/v1/cloud-library/transfers/preview',
    'POST /api/v1/cloud-library/transfers',
    'GET /api/v1/cloud-library/jobs?account_id=acc-us&limit=20',
    'GET /api/v1/cloud-library/jobs/cj-1',
    'POST /api/v1/cloud-library/jobs/cj-1/cancel',
    'POST /api/v1/cloud-library/jobs/cj-1/retry',
    'DELETE /api/v1/cloud-library/jobs/cj-1',
  ]);
});

test('uploadCloudLibraryFile builds multipart FormData with explicit account_id and optional fields', async () => {
  let seenUrl = '';
  let seenMethod = '';
  let seenForm = null;
  const audio = new Blob(['FAKE-AUDIO'], { type: 'audio/mp4' });
  const cover = new Blob(['FAKE-IMG'], { type: 'image/jpeg' });

  await withMockFetch(async (url, init) => {
    seenUrl = String(url);
    seenMethod = init.method;
    seenForm = init.body;
    return {
      ok: true,
      status: 202,
      statusText: 'Accepted',
      text: async () => JSON.stringify({ id: 'cj-file-1', status: 'queued' }),
    };
  }, async () => {
    const out = await uploadCloudLibraryFile({
      accountId: 'acc-us',
      file: audio,
      filename: 'track.m4a',
      allowDuplicate: true,
      strictMp4Padding: true,
      metadata: { title: 'Custom Title' },
      artwork: cover,
    });
    assert.equal(out.id, 'cj-file-1');
  });

  assert.equal(seenMethod, 'POST');
  assert.equal(new URL(seenUrl).pathname, '/api/v1/cloud-library/uploads/file');
  assert.ok(seenForm instanceof FormData, 'expected multipart FormData body');
  assert.equal(seenForm.get('account_id'), 'acc-us');
  assert.equal(seenForm.get('allow_duplicate'), 'true');
  assert.equal(seenForm.get('strict_mp4_padding'), 'true');
  assert.deepEqual(JSON.parse(seenForm.get('metadata')), { title: 'Custom Title' });
  assert.ok(seenForm.get('file') instanceof Blob);
  assert.ok(seenForm.get('artwork') instanceof Blob);
});

test('eligibleCloudAccounts filters to active enabled unlocked local accounts only', () => {
  const accounts = eligibleCloudAccounts({
    accounts: [
      { id: 'jp', name: 'jp@example.com', region: 'jp', state: 'active', enabled: true },
      { id: 'us', name: 'us@example.com', region: 'us', state: 'active', enabled: true, locked: false, needs_login: false, device_limit_reached: false },
      { id: 'off', name: 'off@example.com', region: 'gb', state: 'active', enabled: false },
      { id: 'locked', name: 'l@example.com', region: 'cn', state: 'active', enabled: true, locked: true },
      { id: 'relogin', name: 'r@example.com', region: 'de', state: 'active', enabled: true, needs_login: true },
      { id: 'devlim', name: 'd@example.com', region: 'fr', state: 'active', enabled: true, device_limit_reached: true },
      { id: 'missing', name: 'm@example.com', region: 'kr', state: 'missing', enabled: true },
    ],
  });
  assert.deepEqual(
    accounts.map((a) => a.id),
    ['jp', 'us'],
  );
});

test('summarizeCloudPreview omits zero counts and gates transfer on source account', () => {
  const actionable = summarizeCloudPreview({
    source_account_id: 'acc-jp',
    source_storefront: 'jp',
    target_storefront: 'us',
    summary: { total: 5, catalog_add: 2, upload: 1, reuse_existing: 0, unavailable: 0 },
  });
  assert.equal(actionable.canStart, true);
  assert.equal(actionable.needsUpload, true);
  assert.equal(actionable.route, 'JP → US');
  assert.equal(actionable.actionableCount, 3);
  assert.deepEqual(actionable.rows.map((r) => [r.key, r.count]), [['catalog_add', 2], ['upload', 1]]);

  const catalogOnly = summarizeCloudPreview({
    source_account_id: 'acc-jp',
    source_storefront: 'jp',
    target_storefront: 'us',
    summary: { total: 5, catalog_add: 5, upload: 0, reuse_existing: 0, unavailable: 0 },
  });
  assert.equal(catalogOnly.allCatalog, true);
  assert.equal(catalogOnly.needsUpload, false);
  assert.equal(catalogOnly.rows.length, 1);

  const noop = summarizeCloudPreview({
    source_account_id: 'acc-jp',
    source_storefront: 'jp',
    target_storefront: 'us',
    summary: { total: 2, catalog_add: 0, upload: 0, reuse_existing: 1, unavailable: 1 },
  });
  assert.equal(noop.canStart, false);
  assert.equal(noop.actionableCount, 0);
});

test('eligibleCloudTargets excludes source account and diffCloudTrackEdit sends partial PATCH only', () => {
  const targets = eligibleCloudTargets([{ id: 'cn' }, { id: 'jp' }], 'cn');
  assert.deepEqual(targets.map((a) => a.id), ['jp']);

  const orig = {
    cloud_id: 9, title: 'Sweet Escape', artist: 'sumimi', album: 'Single',
    album_artist: 'sumimi', genre: 'Anime', composer: 'Old', comment: '',
    year: 2025, track_number: 1, track_count: 2, disc_number: 1, disc_count: 1,
    compilation: false, rating: 40,
  };
  const { edit, changed } = diffCloudTrackEdit(orig, {
    ...orig, composer: 'Deguchi Ryo', comment: 'Note', disc_number: '2', compilation: true, ratingStars: 5,
  });
  assert.equal(changed, true);
  assert.deepEqual(edit, {
    cloud_id: 9, composer: 'Deguchi Ryo', comment: 'Note', disc_number: 2, compilation: true, rating: 100,
  });
});

test('uploadCloudLibraryBatch builds multi-file FormData and collectPickedAudioFiles filters folders cleanly', async () => {
  const f2 = { name: '10-ten.flac', size: 1024, webkitRelativePath: 'Album/10-ten.flac' };
  const f1 = { name: '2-two.flac', size: 1024, webkitRelativePath: 'Album/2-two.flac' };
  const hidden = { name: '._2-two.flac', size: 512, webkitRelativePath: 'Album/._2-two.flac' };
  const junk = { name: 'notes.txt', size: 100, webkitRelativePath: 'Album/notes.txt' };
  const cover = { name: 'cover.jpg', size: 2048, webkitRelativePath: 'Album/cover.jpg' };
  const empty = { name: 'broken.mp3', size: 0, webkitRelativePath: 'Album/broken.mp3' };

  const got = collectPickedAudioFiles([f2, hidden, junk, cover, empty, f1]);
  assert.equal(got.folderName, 'Album');
  assert.equal(got.folderCover, cover);
  assert.equal(got.skipped, 1);
  assert.deepEqual(got.files.map((x) => x.name), ['2-two.flac', '10-ten.flac']);

  let seenUrl = '';
  let seenForm = null;
  await withMockFetch(async (url, init) => {
    seenUrl = String(url);
    seenForm = init.body;
    return { ok: true, status: 202, statusText: 'Accepted', text: async () => JSON.stringify({ id: 'cj-batch-1' }) };
  }, async () => {
    const out = await uploadCloudLibraryBatch({
      accountId: 'acc-us',
      files: [
        { file: new Blob(['A']), filename: '01.mp3' },
        { file: new Blob(['B']), filename: '02.mp3' },
      ],
      jobTitle: 'Album',
      allowDuplicate: false,
      metadata: { album: 'Album' },
      itemMetadata: [null, { title: 'Track Two' }],
      artwork: new Blob(['IMG']),
      artworkMode: 'fallback',
    });
    assert.equal(out.id, 'cj-batch-1');
  });
  assert.equal(new URL(seenUrl).pathname, '/api/v1/cloud-library/uploads/batch');
  assert.equal(seenForm.get('account_id'), 'acc-us');
  assert.equal(seenForm.get('job_title'), 'Album');
  assert.equal(seenForm.get('artwork_mode'), 'fallback');
  assert.equal(seenForm.getAll('file').length, 2);
  assert.deepEqual(JSON.parse(seenForm.get('item_metadata')), [null, { title: 'Track Two' }]);
});

test('planCloudLocalUpload preserves album metadata and fallback artwork when duplicate filtering leaves 1 track', () => {
  const e1 = { file: { name: '01.flac' }, digest: 'aaa', dirty: false, meta: { title: 'One' } };
  const e2 = { file: { name: '02.flac' }, digest: 'bbb', dirty: true, meta: { title: 'Two Custom', artist: 'Track Artist' } };
  const albumMeta = { album: 'Shared Album', artist: 'Album Artist', year: '2025', compilation: 'true' };
  const cover = { file: new Blob(['IMG']), fallback: true };

  // 2-track folder with 1 duplicate + fallback cover routes to /uploads/batch with fallback artwork and shared metadata.
  const dupFallback = planCloudLocalUpload({
    accountId: 'acc-jp', entries: [e1, e2], dupSet: new Set(['aaa']), partialDups: true,
    allowDuplicate: false, albumMeta, folderName: 'Folder', artwork: cover,
  });
  assert.equal(dupFallback.mode, 'batch');
  assert.equal(dupFallback.payload.artworkMode, 'fallback');
  assert.equal(dupFallback.payload.files.length, 1);
  assert.deepEqual(dupFallback.payload.metadata, { album: 'Shared Album', artist: 'Album Artist', year: 2025, compilation: true });
  assert.deepEqual(dupFallback.payload.itemMetadata, [{ title: 'Two Custom', artist: 'Track Artist' }]);
  assert.match(dupFallback.toast, /Two Custom/);

  // Non-fallback 2-track upload filtered to 1 merges albumMeta under item metadata (item overrides win).
  const dupFile = planCloudLocalUpload({
    accountId: 'acc-jp', entries: [e1, e2], dupSet: new Set(['aaa']), partialDups: true,
    allowDuplicate: false, albumMeta, artwork: { file: cover.file, fallback: false },
  });
  assert.equal(dupFile.mode, 'file');
  assert.deepEqual(dupFile.payload.metadata, { album: 'Shared Album', artist: 'Track Artist', year: 2025, compilation: true, title: 'Two Custom' });

  // Single-track folder with fallback cover still uses batch so embedded artwork is not overwritten.
  const singleFallback = planCloudLocalUpload({ accountId: 'acc-jp', entries: [e1], albumMeta, artwork: cover });
  assert.equal(singleFallback.mode, 'batch');
  assert.equal(singleFallback.payload.artworkMode, 'fallback');
  assert.equal(singleFallback.payload.metadata, undefined);

  // Control: true single file without fallback keeps /uploads/file.
  const singlePlain = planCloudLocalUpload({ accountId: 'acc-jp', entries: [e1], albumMeta, artwork: null });
  assert.equal(singlePlain.mode, 'file');
  assert.equal(singlePlain.payload.metadata, undefined);
});

test('summarizeCloudPreview flags missingSource for catalog-only previews when no source account serves the storefront', () => {
  const missing = summarizeCloudPreview({
    source_account_id: '',
    source_storefront: 'us',
    target_storefront: 'jp',
    summary: { total: 5, catalog_add: 5, upload: 0, reuse_existing: 0, unavailable: 0 },
  });
  assert.equal(missing.missingSource, true);
  assert.equal(missing.canStart, false);
  assert.equal(missing.allCatalog, true);
  assert.equal(missing.needsUpload, false);

  const ready = summarizeCloudPreview({
    source_account_id: 'acc-us',
    source_storefront: 'us',
    target_storefront: 'jp',
    summary: { total: 5, catalog_add: 5, upload: 0, reuse_existing: 0, unavailable: 0 },
  });
  assert.equal(ready.missingSource, false);
  assert.equal(ready.canStart, true);

  const noopNoSource = summarizeCloudPreview({
    source_account_id: '',
    source_storefront: 'us',
    target_storefront: 'jp',
    summary: { total: 2, catalog_add: 0, upload: 0, reuse_existing: 2, unavailable: 0 },
  });
  assert.equal(noopNoSource.missingSource, false);
  assert.equal(noopNoSource.canStart, false);
});

test('summarizeCloudPreview keeps upload options visible for reuse-only previews with a source account and filters ineligible targets', () => {
  const reuseOnly = summarizeCloudPreview({
    source_account_id: 'acc-cn',
    source_storefront: 'cn',
    target_storefront: 'jp',
    summary: { total: 2, catalog_add: 0, upload: 0, reuse_existing: 2, unavailable: 0 },
  });
  assert.equal(reuseOnly.canStart, false);
  assert.equal(reuseOnly.needsUpload, false);
  assert.equal(reuseOnly.showUploadOptions, true);

  const catalogOnly = summarizeCloudPreview({
    source_account_id: 'acc-cn',
    source_storefront: 'cn',
    target_storefront: 'jp',
    summary: { total: 2, catalog_add: 2, upload: 0, reuse_existing: 0, unavailable: 0 },
  });
  assert.equal(catalogOnly.showUploadOptions, false);

  const noSourceReuse = summarizeCloudPreview({
    source_account_id: '',
    source_storefront: 'cn',
    target_storefront: 'jp',
    summary: { total: 2, catalog_add: 0, upload: 0, reuse_existing: 2, unavailable: 0 },
  });
  assert.equal(noSourceReuse.showUploadOptions, false);

  const targets = eligibleCloudTargets([
    { id: 'cn', state: 'active', enabled: true },
    { id: 'jp', state: 'active', enabled: true },
    { id: 'locked', state: 'active', enabled: true, locked: true },
    { id: 'off', state: 'active', enabled: false },
    { id: 'relogin', state: 'active', enabled: true, needs_login: true },
    { id: 'missing', state: 'missing', enabled: true },
  ], 'cn');
  assert.deepEqual(targets.map((a) => a.id), ['jp']);
});
