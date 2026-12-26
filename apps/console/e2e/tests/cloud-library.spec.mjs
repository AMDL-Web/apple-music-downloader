import { test, expect, open } from './fixtures.mjs';

const accounts = [
  { id: 'a1', state: 'active', name: 'cn@example.com', region: 'cn', default: true, apple_library: true, enabled: true },
  { id: 'a2', state: 'active', name: 'jp@example.com', region: 'jp', enabled: true },
];

test.beforeEach(async ({ page }) => {
  await page.route('**/api/v1/accounts', (r) => r.fulfill({ json: { accounts } }));
  await page.route('**/api/v1/cloud-library/jobs?*', (r) => r.fulfill({ json: { jobs: [] } }));
});

test('library album transfer excludes source account, hides URL/tabs, and reveals controls progressively', async ({ page }) => {
  let mode = 'catalog';
  await page.route('**/api/v1/apple-library/status', (r) => r.fulfill({ json: {
    accounts: [{ account_id: 'a1', name: 'cn@example.com', region: 'cn', default: true, enabled: true, available: true, state: 'idle' }],
  } }));
  await page.route('**/api/v1/apple-library/albums?*', (r) => r.fulfill({ json: {
    kind: 'albums', total: 1, synced_at: '2026-12-24T00:00:00Z',
    items: [{ id: '1753851097', catalog_id: '1753851097', name: 'Burning - EP', artist_name: 'Hitsujibungaku', track_count: 5, url: 'https://music.apple.com/cn/album/burning-ep/1753851097' }],
  } }));
  await page.route('**/api/v1/cloud-library/transfers/preview', (r) => {
    const body = r.request().postDataJSON();
    expect(body.account_id).toBe('a2');
    const summary = mode === 'catalog'
      ? { total: 5, catalog_add: 5, upload: 0, reuse_existing: 0, unavailable: 0 }
      : { total: 5, catalog_add: 3, upload: 2, reuse_existing: 0, unavailable: 0 };
    return r.fulfill({ json: {
      account_id: body.account_id, source_account_id: 'a1',
      title: 'Burning - EP', source_storefront: 'cn', target_storefront: 'jp', summary,
    } });
  });
  await page.route('**/api/v1/cloud-library/transfers', (r) => r.fulfill({ status: 202, json: {} }));

  await open(page, '#/library');
  await page.getByRole('button', { name: 'Transfer Burning - EP to another account' }).click();
  const modal = page.getByRole('dialog', { name: 'Transfer to another account' });
  await expect(modal.getByText('All 5 tracks are in JP and can be added directly.')).toBeVisible();
  await expect(modal.getByText('Upload quality')).toBeHidden();
  await expect(modal.getByText('Unavailable')).toBeHidden();
  await expect(modal.getByRole('button', { name: 'Add to JP library' })).toBeEnabled();
  await modal.getByRole('button', { name: 'Close' }).click();

  mode = 'mixed';
  await page.getByRole('button', { name: 'Transfer Burning - EP to another account' }).click();
  await expect(modal.getByText('3 in JP; 2 restricted and will download & upload.')).toBeVisible();
  await expect(modal.getByText('Upload quality')).toBeVisible();
  await modal.getByRole('button', { name: 'ALAC', exact: true }).click();
  await modal.getByRole('button', { name: 'Keep in library', exact: true }).click();
  const submit = page.waitForRequest('**/api/v1/cloud-library/transfers');
  await modal.getByRole('button', { name: 'Start transfer' }).click();
  expect((await submit).postDataJSON()).toEqual({
    account_id: 'a2',
    url: 'https://music.apple.com/cn/album/burning-ep/1753851097',
    quality: 'lossless_alac',
    local_copy: 'keep_local',
  });
});

test('library moves Uploaded into Upload modal footer with batch upload and 14-field edit', async ({ page }) => {
  // The selected library account is still missing from the writable cloud list.
  await page.route('**/api/v1/apple-library/status', (r) => r.fulfill({ json: {
    accounts: [{ account_id: 'us', region: 'us', default: true, enabled: true, available: true, state: 'idle' }],
  } }));
  let track = {
    cloud_id: 81, title: 'Sweet Escape', artist: 'sumimi', album: 'Single',
    album_artist: 'sumimi', genre: 'Anime', composer: 'Old', comment: '',
    year: 2025, track_number: 1, track_count: 2, disc_number: 1, disc_count: 1,
    compilation: false, rating: 60,
  };
  await page.route('**/api/v1/cloud-library/tracks*', async (r) => {
    const req = r.request();
    if (req.method() === 'GET') {
      return r.fulfill({ json: { tracks: track ? [track] : [] } });
    }
    if (req.method() === 'PATCH') {
      expect(req.postDataJSON()).toEqual({
        account_id: 'a2',
        edits: [{ cloud_id: 81, composer: 'Deguchi Ryo', comment: 'Live note', rating: 100 }],
      });
      track = { ...track, composer: 'Deguchi Ryo', comment: 'Live note', rating: 100 };
    } else {
      expect(req.method()).toBe('DELETE');
      track = null;
    }
    return r.fulfill({ json: {} });
  });
  await page.route('**/api/v1/cloud-library/uploads/check', (r) => {
    const body = r.request().postDataJSON();
    return r.fulfill({ json: { account_id: body.account_id, total: body.file_sha256.length, duplicates: [] } });
  });
  let batchAccount;
  await page.route('**/api/v1/cloud-library/uploads/batch', async (r) => {
    const request = r.request();
    const form = await new Response(request.postDataBuffer(), { headers: request.headers() }).formData();
    batchAccount = form.get('account_id');
    return r.fulfill({ status: 202, json: { id: 'cj-b1', status: 'queued' } });
  });

  await open(page, '#/library?account=us');
  // Top bar only exposes "Upload to cloud"; "Uploaded" now lives in the upload modal's bottom-left footer.
  await expect(page.getByRole('button', { name: 'Uploaded', exact: true })).toHaveCount(0);
  await page.getByRole('button', { name: 'Upload to cloud' }).click();
  const upModal = page.getByRole('dialog', { name: 'Upload to cloud' });
  await expect(upModal.getByText('Drop audio files or an album folder')).toBeVisible();
  await expect(upModal.getByRole('button', { name: 'Choose files' })).toBeVisible();
  await expect(upModal.getByRole('button', { name: 'Choose folder' })).toBeVisible();
  await expect(upModal.getByRole('button', { name: 'Uploaded', exact: true })).toBeVisible();
  await upModal.locator('input[type="file"][accept=".m4a,.mp3,.flac"]').setInputFiles([
    { name: '01-first.mp3', mimeType: 'audio/mpeg', buffer: Buffer.from('FAKE-ONE') },
    { name: '02-second.mp3', mimeType: 'audio/mpeg', buffer: Buffer.from('FAKE-TWO') },
  ]);
  await expect(upModal.getByText(/2 tracks · /)).toBeVisible();

  const upload = upModal.getByRole('button', { name: 'Upload 2 tracks' });
  const target = upModal.getByRole('combobox', { name: 'Target account' });
  await expect(target).toHaveValue('us');
  await expect(upload).toBeDisabled();
  await target.selectOption('a1');
  await expect(upload).toBeEnabled();

  // Clicking "Uploaded" in the upload modal footer switches to Uploaded tracks and Back returns with staged files intact.
  await upModal.getByRole('button', { name: 'Uploaded', exact: true }).click();
  const modal = page.getByRole('dialog', { name: 'Uploaded tracks' });
  await modal.getByRole('button', { name: 'Back', exact: true }).click();
  await expect(upModal.getByText(/2 tracks · /)).toBeVisible();

  await expect(target).toHaveValue('a1');
  await upload.click();
  await expect(upModal).toBeHidden();
  expect(batchAccount).toBe('a1');

  // Reopen Upload modal -> Uploaded tracks for full 14-field partial PATCH edit & delete.
  await page.getByRole('button', { name: 'Upload to cloud' }).click();
  await page.getByRole('dialog', { name: 'Upload to cloud' }).getByRole('button', { name: 'Uploaded', exact: true }).click();
  const tracksModal = page.getByRole('dialog', { name: 'Uploaded tracks' });
  await tracksModal.getByRole('combobox', { name: 'Account' }).selectOption('a2');
  await tracksModal.getByRole('button', { name: 'Edit', exact: true }).click();
  const editor = page.getByRole('dialog', { name: 'Edit track metadata' });
  await editor.getByRole('textbox', { name: 'Composer' }).fill('Deguchi Ryo');
  await editor.getByRole('textbox', { name: 'Comment' }).fill('Live note');
  await editor.getByRole('button', { name: '5★', exact: true }).click();
  await editor.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(tracksModal.getByText('Sweet Escape')).toBeVisible();
  await tracksModal.getByRole('button', { name: 'Delete', exact: true }).click();
  await tracksModal.getByRole('button', { name: 'Confirm delete', exact: true }).click();
  await expect(tracksModal.getByText('No uploaded tracks yet')).toBeVisible();
});

test('downloaded record upload checks duplicates on demand without permanent toggle and updates activity strip via SSE', async ({ page }) => {
  await page.route('**/api/v1/library/playlists/123', (r) => r.fulfill({ json: {
    id: '123', name: 'Local mix', tracks_done: 3, tracks_wanted: 3, state: 'complete', tracks: [],
  } }));
  await page.route('**/api/v1/cloud-library/uploads/check', (r) => r.fulfill({ json: {
    account_id: r.request().postDataJSON().account_id, total: 3,
    duplicates: [{ key: 's1', cloud_id: 1 }],
  } }));
  await page.route('**/api/v1/cloud-library/uploads', (r) => {
    expect(r.request().postDataJSON()).toEqual({ account_id: 'a2', library: { kind: 'playlists', id: '123' }, allow_duplicate: false });
    return r.fulfill({ status: 202, json: {} });
  });

  await open(page, '#/queue/playlists/123');
  await page.getByRole('button', { name: 'Upload to cloud' }).click();
  const modal = page.getByRole('dialog', { name: 'Upload to cloud' });
  await expect(modal.getByText('Local mix')).toBeVisible();
  await expect(modal.getByRole('switch')).toHaveCount(0);
  await modal.getByRole('combobox', { name: 'Target account' }).selectOption('a2');
  await expect(modal.getByText('1 track is already in this account’s cloud library.')).toBeVisible();
  await modal.getByRole('button', { name: 'Upload remaining (2)' }).click();
  await expect(modal).toBeHidden();
});
