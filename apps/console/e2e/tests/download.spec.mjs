import { test, expect, open } from './fixtures.mjs';

test('a song confirmation only covers its main file, and adding a quality never resets it', async ({ page }) => {
  const resource = { kind: 'album', id: '701', state: 'complete', tracks_done: 2, tracks_wanted: 2, song_state: 'done' };
  const hit = { id: '101', name: 'First', type: 'song', artist_name: 'North', url: 'https://music.apple.com/us/album/a/701?i=101', resource };
  const tracks = ['101', '102'].map((song_id) => ({ song_id, files: [{ slot: 'main', audio_state: 'done' }, { slot: 'alac', audio_state: 'done' }] }));
  const writes = [];
  await page.route('**/api/v1/search?*', (r) => r.fulfill({ json: { term: 'North', songs: { items: [hit] } } }));
  await page.route('**/api/v1/lookup', (r) => r.fulfill({ json: { ...hit, title: hit.name } }));
  await page.route('**/api/v1/library/albums/701', (r) => r.fulfill({ json: { id: resource.id, tracks } }));
  await page.route('**/api/v1/library/albums/701/*', (r) => {
    writes.push([new URL(r.request().url()).pathname.split('/').pop(), r.request().postDataJSON()]);
    return r.fulfill({ json: { slots: 0, job: null } });
  });
  await open(page, '#/new?q=North&group=songs');
  const again = page.getByRole('button', { name: 'Download First again' });
  const dialog = page.getByRole('alertdialog');
  await again.click();
  await dialog.getByRole('button', { name: 'Download again' }).click();
  await expect.poll(() => writes.length).toBe(1);
  await again.click();
  await dialog.getByRole('combobox').selectOption('aac');
  await dialog.getByRole('button', { name: 'Add quality' }).click();
  await expect.poll(() => writes.length).toBe(2);
  await page.getByRole('textbox', { name: 'Search or paste links' }).fill(hit.url);
  await page.getByRole('region', { name: 'Detected links' }).getByRole('button', { name: 'Download again' }).click();
  await dialog.getByRole('button', { name: 'Download again' }).click();
  await expect.poll(() => writes.length).toBe(3);
  expect(writes).toEqual([
    ['reset', { what: 'audio', slot: 'main', songs: ['101'], replace_slots: ['101:main'] }],
    ['download', { codec: 'aac', songs: ['101'] }],
    ['reset', { what: 'audio', slot: 'main', songs: ['101'], replace_slots: ['101:main'] }],
  ]);
});

test('bulk Download again binds each record to its own files at confirmation', async ({ page }) => {
  const items = ['701', '702'].map((id) => ({
    id, name: 'Album ' + id, state: 'complete', tracks_done: 1, tracks_wanted: 1, activity_at: '2026-03-14T14:59:57Z',
  }));
  const writes = {};
  let changed = false;
  await page.route('**/api/v1/library/albums?*', (r) => r.fulfill({ json: { items, total: items.length } }));
  for (const { id } of items) {
    await page.route('**/api/v1/library/albums/' + id, (r) => {
      const tracks = (changed ? [id, '999'] : [id]).map((song_id) => ({ song_id, files: [{ slot: 'main', audio_state: 'done' }] }));
      return r.fulfill({ json: { id, tracks } });
    });
    await page.route('**/api/v1/library/albums/' + id + '/reset', (r) => {
      writes[id] = r.request().postDataJSON();
      return r.fulfill({ status: 409, json: { error: { code: 'overwrite_changed', message: 'Review the files again' } } });
    });
  }
  await open(page, '#/queue?tab=done');
  await page.getByRole('button', { name: 'Select', exact: true }).click();
  for (const item of items) await page.getByRole('checkbox', { name: 'Select ' + item.name }).check();
  await page.getByRole('button', { name: 'Download again 2' }).click();
  const confirm = page.getByRole('alertdialog').getByRole('button', { name: 'Download 2 again' });
  await expect(confirm).toBeVisible();
  changed = true;
  await confirm.click();
  await expect.poll(() => Object.keys(writes).length).toBe(2);
  for (const item of items) expect(writes[item.id]).toEqual({ what: 'audio', replace_slots: [item.id + ':main'] });
});

test('search the catalog and start an album download', async ({ page }) => {
  await open(page, '#/');
  await page.getByRole('link', { name: 'New download' }).click();
  await expect(page.getByRole('heading', { name: 'New download', level: 1 })).toBeVisible();

  await page.getByRole('textbox', { name: 'Search or paste links' }).fill('Salt');
  await expect(page.getByRole('status').filter({ hasText: '1 album and 6 songs for “Salt”' })).toBeVisible();
  const albums = page.getByRole('list', { name: 'Albums' });
  await albums.getByRole('button', { name: 'Download Salt & Static' }).click();

  const submitted = page.getByRole('region', { name: 'Submitted' });
  await expect(submitted.getByText('Started 1 download')).toBeVisible();
  await expect(submitted.getByRole('link', { name: /^Salt & Static Nightjar Coast · Album 0 of 9 tracks/ })).toBeVisible();

  // The new job is in Activity, queued behind the two that run.
  await page.getByRole('link', { name: 'View in Activity' }).click();
  await expect(page.getByRole('heading', { name: 'Activity', level: 1 })).toBeVisible();
  await expect(page.getByRole('list', { name: 'Downloads' }).getByRole('link', { name: /^Salt & Static .* Queued/ })).toBeVisible();
});

test('a submitted job runs to done while Activity watches', async ({ page, world }) => {
  const res = await page.request.post('/api/v1/downloads', {
    data: { urls: ['https://music.apple.com/us/album/salt-static/920004'] },
  });
  expect(res.ok()).toBeTruthy();
  await open(page, '#/queue');
  const job = page.getByRole('list', { name: 'Downloads' }).getByRole('link', { name: /^Salt & Static / });
  await expect(job).toContainText('Queued');

  // The page never reloads: the downloads feed moves the row on as the
  // backend's jobs move. It waits for the two running jobs and the one queued
  // before it, then runs, then lands as downloaded.
  await expect(async () => {
    await world.step(20_000);
    await expect(job).toContainText('Running', { timeout: 1_000 });
  }).toPass({ timeout: 15_000 });
  await expect(job.getByRole('progressbar', { name: 'Tracks' })).toBeVisible();
  await expect(async () => {
    await world.step(20_000);
    await expect(job).toContainText('Downloaded', { timeout: 1_000 });
  }).toPass({ timeout: 15_000 });
  await expect(job).not.toContainText('Running');
});

// An album row in Activity opens the album's record, which the demo backend
// does not serve; the Overview's live queue opens the job itself.
test('the job drawer opens from the live queue, shows the tracks and closes back to the card', async ({ page }) => {
  await open(page, '#/');
  const row = page.getByRole('list', { name: 'Active jobs' }).getByRole('link', { name: /Glass Weather/ });
  await row.click();

  const drawer = page.getByRole('dialog', { name: 'Glass Weather' });
  await expect(drawer).toBeVisible();
  await expect(drawer.getByText('Album · 2025 · Pop · US')).toBeVisible();
  await expect(drawer.getByRole('region', { name: 'Tracks' }).getByRole('listitem')).toHaveCount(12);
  await expect(drawer.getByRole('button', { name: 'Pause' })).toBeVisible();
  await expect(page).toHaveURL(/#\/overview\/demo-0005$/);

  await page.keyboard.press('Escape');
  await expect(drawer).toBeHidden();
  await expect(page).toHaveURL(/#\/$/);
  await expect(row).toBeFocused();
});
