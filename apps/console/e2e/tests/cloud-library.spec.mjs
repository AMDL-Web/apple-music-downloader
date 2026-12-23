import { test, expect, open } from './fixtures.mjs';

const accounts = [
  { id: 'a1', state: 'active', name: 'a@example.com', region: 'jp', default: true, apple_library: true, enabled: true },
  { id: 'a2', state: 'active', name: 'b@example.com', region: 'us', enabled: true },
];

test.beforeEach(async ({ page }) => {
  await page.route('**/api/v1/accounts', (r) => r.fulfill({ json: { accounts } }));
  await page.route('**/api/v1/cloud-library/jobs?*', (r) => r.fulfill({ json: { jobs: [] } }));
});

test('transfer preview belongs to its target and link, while options are read at submit', async ({ page }) => {
  await page.route('**/api/v1/cloud-library/transfers/preview', (r) => r.fulfill({ json: {
    account_id: r.request().postDataJSON().account_id,
    source_account_id: 'a1', title: 'Source album', summary: { catalog_add: 1, upload: 2 }, source_storefront: 'jp', target_storefront: 'us',
  } }));
  await page.route('**/api/v1/cloud-library/transfers', (r) => r.fulfill({ status: 202, json: {} }));
  await open(page, '#/library');
  await page.getByRole('button', { name: 'Upload to cloud' }).click();
  const modal = page.getByRole('dialog', { name: 'Cloud library' });
  const click = (name) => modal.getByRole('button', { name, exact: true }).click();
  const target = modal.getByRole('combobox', { name: 'Target account' });
  const link = modal.getByRole('textbox', { name: 'Apple Music link' });
  const start = modal.getByRole('button', { name: 'Start transfer' });
  await click('Transfer');
  const url = 'https://music.apple.com/jp/album/a/123';
  await link.fill(url);
  await click('Preview');
  await expect(start).toBeEnabled();
  await target.selectOption('a2');
  await expect(start).toBeDisabled();
  await click('Preview');
  await expect(modal.getByText('JP → US')).toBeVisible();
  await link.fill(url + '4');
  await expect(start).toBeDisabled();
  await click('ALAC');
  await click('Keep in library');
  await modal.getByRole('textbox', { name: 'Playlist name (optional)' }).fill('JP mix');
  await click('Preview');
  const submit = page.waitForRequest('**/api/v1/cloud-library/transfers');
  await start.click();
  expect((await submit).postDataJSON()).toEqual({
    account_id: 'a2', url: url + '4', quality: 'lossless_alac', local_copy: 'keep_local', create_playlist_name: 'JP mix',
  });
  await expect(modal.getByRole('button', { name: 'Queue' })).toHaveAttribute('aria-pressed', 'true');
});

test('uploaded track edits and deletion stay inline on the selected account', async ({ page }) => {
  let title = 'My recording';
  await page.route('**/api/v1/cloud-library/tracks*', async (r) => {
    const req = r.request();
    if (req.method() === 'GET') {
      expect(new URL(req.url()).searchParams.get('account_id')).toBe('a2');
      expect(new URL(req.url()).searchParams.get('uploaded_only')).toBe('true');
      return r.fulfill({ json: { tracks: title ? [{ title, cloud_id: 81, artist: 'Artist' }] : [] } });
    }
    if (req.method() === 'PATCH') {
      expect(req.postDataJSON()).toEqual({ account_id: 'a2', edits: [{ cloud_id: 81, title: 'Edited' }] });
      title = 'Edited';
    } else {
      expect(req.method()).toBe('DELETE');
      expect(req.postDataJSON()).toEqual({ account_id: 'a2', cloud_ids: [81], mode: 'everywhere' });
      title = '';
    }
    return r.fulfill({ json: {} });
  });
  await open(page, '#/library');
  await page.getByRole('button', { name: 'Upload to cloud' }).click();
  const modal = page.getByRole('dialog', { name: 'Cloud library' });
  const click = (name) => modal.getByRole('button', { name, exact: true }).click();
  await modal.getByRole('combobox').selectOption('a2');
  await click('Uploaded');
  await click('Rename');
  await modal.getByRole('textbox', { name: 'Track title' }).fill('Edited');
  await click('Save');
  await expect(modal.getByText('Edited')).toBeVisible();
  await click('Delete');
  await click('Confirm delete');
  await expect(modal.getByText('No uploaded tracks')).toBeVisible();
});

test('a downloaded record submits its library reference and opens the cloud queue', async ({ page }) => {
  await page.route('**/api/v1/library/playlists/123', (r) => r.fulfill({ json: {
    id: '123', name: 'Local mix', tracks_done: 2, tracks_wanted: 2, state: 'complete', tracks: [],
  } }));
  let queued = false;
  await page.route('**/api/v1/cloud-library/uploads', (r) => {
    expect(r.request().postDataJSON()).toEqual({ account_id: 'a2', library: { kind: 'playlists', id: '123' }, allow_duplicate: true });
    queued = true;
    return r.fulfill({ status: 202, json: {} });
  });
  await page.route('**/api/v1/cloud-library/jobs?*', (r) => r.fulfill({ json: { jobs: queued ? [
    { id: 'j1', account_id: 'a2', title: 'Local mix', status: 'queued', kind: 'upload_library', completed_items: 0, total_items: 2 },
  ] : [] } }));
  await open(page, '#/queue/playlists/123');
  await page.getByRole('button', { name: 'Upload to cloud' }).click();
  const modal = page.getByRole('dialog', { name: 'Cloud library' });
  await expect(modal.getByText('Local mix')).toBeVisible();
  await modal.getByRole('combobox').selectOption('a2');
  await modal.getByRole('switch').check();
  await modal.getByRole('button', { name: 'Start upload' }).click();
  await expect(modal.getByText('0/2')).toBeVisible();
  await expect(modal.getByRole('button', { name: 'Cancel' })).toBeEnabled();
});

test('the open queue follows cloud_library invalidations from the shared event stream', async ({ page }) => {
  // Supply just the SSE stream. The in-memory demo has no cloud job producer.
  await page.addInitScript(() => {
    const fetch = window.fetch.bind(window);
    window.fetch = async (url, opts) => {
      if (new URL(url, location.href).pathname !== '/api/v1/downloads/events') return fetch(url, opts);
      const stream = new ReadableStream({
        start(controller) {
          window.invalidateCloud = () => {
            const msg = { type: 'state_invalidated', invalidation: { domain: 'cloud_library' } };
            controller.enqueue(new TextEncoder().encode('event: state_invalidated\ndata: ' + JSON.stringify(msg) + '\n\n'));
          };
        },
      });
      return new Response(stream, { headers: { 'Content-Type': 'text/event-stream' } });
    };
  });
  const job = { id: 'j1', account_id: 'a1', title: 'Transfer', status: 'running', kind: 'transfer', completed_items: 1, total_items: 3 };
  await page.route('**/api/v1/cloud-library/jobs?*', (r) => r.fulfill({ json: { jobs: [job] } }));
  await open(page, '#/library');
  await page.getByRole('button', { name: 'Upload to cloud' }).click();
  const modal = page.getByRole('dialog', { name: 'Cloud library' });
  await modal.getByRole('button', { name: 'Queue' }).click();
  await expect(modal.getByText('1/3')).toBeVisible();
  job.completed_items = 3;
  job.status = 'completed';
  await page.evaluate(() => window.invalidateCloud());
  await expect(modal.getByText('3/3')).toBeVisible();
  await expect(modal.getByRole('button', { name: 'Cancel' })).toBeHidden();
  await expect(modal.getByRole('button', { name: 'Delete' })).toBeEnabled();
});
