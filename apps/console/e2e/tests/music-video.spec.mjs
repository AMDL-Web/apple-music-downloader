import { test, expect, open } from './fixtures.mjs';

// The demo catalog has no video records. Keep the real page, router, feed
// and mixed queue, supplying only the missing video responses.
const hit = {
  id: '70001', type: 'music-video', name: 'Night Sky', artist_name: 'North', artist_id: '901',
  release_date: '2022-03-14', duration_ms: 198000, artwork_url: 'https://example.invalid/{w}x{h}mv.jpg',
  url: 'https://music.apple.com/us/music-video/night-sky/70001',
};
const file = { quality_label: '1080p', codec: 'h264', file_size: 135500000 };
const record = {
  ...hit, artwork: { url: hit.artwork_url }, state: 'complete', catalog_state: 'ok', tracks_done: 1, tracks_wanted: 1,
  pinned_storefront: 'us', activity_at: '2026-03-14T14:59:57Z', file,
};

test('video search and pasted link use landscape art, with the action outside the timecode', async ({ page }) => {
  const saved = { ...hit, id: '70002', name: 'Dawn', url: 'https://music.apple.com/us/music-video/dawn/70002',
    resource: { kind: hit.type, id: '70002', state: 'complete', tracks_done: 1, tracks_wanted: 1, file } };
  await page.route('**/api/v1/search?*', (r) => r.fulfill({ json: { term: 'North', music_videos: { items: [hit, saved] } } }));
  await page.route('**/api/v1/lookup', (r) => r.fulfill({ json: { ...saved, title: saved.name, track_count: 1 } }));
  await open(page, '#/new?q=North&group=music_videos');
  const tiles = page.getByRole('list', { name: 'Music videos' }).getByRole('listitem');
  const tile = tiles.first();
  const time = tile.getByText('3:18');
  await expect(time).toBeVisible();
  const art = await time.locator('..').boundingBox();
  expect(art.width / art.height).toBeCloseTo(16 / 9, 2);
  const action = tile.getByRole('button', { name: 'Download Night Sky' });
  expect((await action.boundingBox()).y).toBeGreaterThanOrEqual(art.y + art.height);
  await expect(tiles.last()).toContainText('1080p · H.264 · 135.5 MB');
  await expect(tiles.last()).not.toContainText('2022');
  await page.getByRole('textbox', { name: 'Search or paste links' }).fill(saved.url);
  const preview = page.getByRole('region', { name: 'Detected links' });
  await expect(preview.getByText(saved.name)).toBeVisible();
  expect(await preview.locator('.art').boundingBox()).toMatchObject({ width: 96, height: 54 });
  await expect(preview).toContainText('1080p · H.264 · 135.5 MB');
  await expect(preview.getByRole('link', { name: 'Open' })).toHaveAttribute('href', '#/queue/music-videos/70002');
  await expect(preview).not.toContainText(/1 track|Download again/);
  await expect(page.locator('.new-dock-asks')).toHaveCount(0);
});

test('library music-videos tab reads Apple Music cloud library and marks downloaded records', async ({ page }) => {
  await page.route('**/api/v1/apple-library/status', (r) => r.fulfill({ json: {
    accounts: [{ account_id: 'us', name: 'user@example.com', region: 'us', default: true, enabled: true, available: true, state: 'idle', counts: { albums: 2, songs: 10, playlists: 1, artists: 1, 'music-videos': 1 } }],
  } }));
  await page.route('**/api/v1/apple-library/music-videos?*', (r) => {
    const query = new URL(r.request().url()).searchParams;
    const item = {
      kind: 'music-videos', id: 'v.70001', catalog_id: '70001', url: hit.url,
      name: hit.name, artist_name: hit.artist_name, duration_ms: hit.duration_ms, artwork_url: hit.artwork_url,
      resource: { kind: hit.type, id: hit.id, state: record.state, tracks_done: 1, tracks_wanted: 1, file },
    };
    return r.fulfill({ json: { kind: 'music-videos', items: query.get('q') === 'North' ? [item] : [], total: 1, synced_at: '2026-03-14T15:00:00Z' } });
  });
  let recordLists = 0;
  await page.route('**/api/v1/library/music-videos?*', (r) => {
    recordLists++;
    return r.fulfill({ json: { items: [], total: 0 } });
  });
  await page.route('**/api/v1/library/music-videos/70001', (r) => r.fulfill({ json: {
    ...record, tracks: [{ kind: hit.type, song_id: hit.id, files: [{ ...file, slot: 'main', audio_state: 'done', path: '/downloads/night.m4v' }] }],
  } }));
  await page.route('**/api/v1/downloads?*resource_kind=music-video*', (r) => r.fulfill({ json: { downloads: [] } }));
  await open(page, '#/library?kind=music-videos&q=North');
  const row = page.locator('.apple-item[data-kind="music-videos"]');
  await expect(row).toContainText('Night Sky');
  await expect(row).toContainText('North · 3:18');
  const mark = row.getByRole('link', { name: 'In Library' });
  await expect(mark).toHaveAttribute('href', '#/queue/music-videos/70001');
  expect(recordLists).toBe(0);
  await mark.click();
  const drawer = page.getByRole('dialog', { name: hit.name });
  await expect(drawer.getByText('/downloads/night.m4v')).toBeVisible();
  const art = await drawer.locator('.art').first().boundingBox();
  expect(art.width / art.height).toBeCloseTo(16 / 9, 2);
  await expect(drawer.getByRole('link', { name: 'North' })).toHaveAttribute('href', '#/new?artist=901');
  await expect(drawer.getByRole('region', { name: 'Tracks' })).toHaveCount(0);
  await expect(drawer.getByRole('button', { name: 'Copy file path' })).toBeVisible();
});

test('video and album keep the same queue geometry and menu alignment', async ({ page }) => {
  await page.route('**/api/v1/library/music-videos?*', (r) => r.fulfill({ json: { items: [record], total: 1 } }));
  await open(page, '#/queue');
  const list = page.getByRole('list', { name: 'Downloads' });
  const video = list.getByRole('link', { name: /Night Sky/ });
  const album = list.getByRole('link', { name: /Glass Weather/ });
  await expect(video).toContainText('MV · 3:18');
  await expect(video).toContainText('1080p · H.264 · 135.5 MB');
  await expect(album).toBeVisible();
  for (const width of [1280, 570]) {
    await page.setViewportSize({ width, height: 800 });
    for (const row of [video, album]) {
      expect(await row.locator('.art').boundingBox()).toMatchObject({ width: 44, height: 44 });
      expect((await row.boundingBox()).height).toBe(65);
    }
    for (const selector of ['.job-title', '.job-progress', '../button']) {
      const x = async (row) => (await row.locator(selector).first().boundingBox()).x;
      expect(await x(video)).toBe(await x(album));
    }
  }
});

test('retry an omitted video group without a next-page cursor', async ({ page }) => {
  let attempts = 0;
  await page.route('**/api/v1/search?*', (r) => {
    const q = new URL(r.request().url()).searchParams;
    if (!q.has('types')) return r.fulfill({ json: { term: 'North', albums: { items: [] } } });
    if (++attempts === 1) return r.fulfill({ status: 503, json: { message: 'Unavailable' } });
    return r.fulfill({ json: { term: 'North', music_videos: { items: [hit] } } });
  });
  await open(page, '#/new?q=North&group=music_videos');
  await page.locator('.new-search-foot-retry').click({ timeout: 5000 });
  await expect(page.locator(`.new-tile[data-kind="music-video"][data-id="${hit.id}"]`)).toContainText(hit.name);
});

test('retry re-arms and unpauses a failed standalone video', async ({ page }) => {
  const failed = { ...record, state: 'none', file: null, paused: true, tracks_done: 0, tracks_failed: 1,
    tracks: [{ kind: hit.type, song_id: hit.id, files: [{ slot: 'main', audio_state: 'failed' }] }] };
  await page.route('**/api/v1/library/music-videos/70001', (r) => r.fulfill({ json: failed }));
  await page.route('**/api/v1/downloads?*resource_kind=music-video*', (r) => r.fulfill({ json: { downloads: [] } }));
  let reset;
  await page.route('**/api/v1/library/music-videos/70001/reset', (r) => {
    reset = r.request().postDataJSON();
    return r.fulfill({ json: { slots: 1, job: null } });
  });
  await open(page, '#/queue/music-videos/70001');
  await page.getByRole('dialog', { name: hit.name }).getByRole('button', { name: 'Retry' }).click({ timeout: 5000 });
  await expect.poll(() => reset?.what).toBe('all');
});

test('a failed video retries into a live stage without a duplicate track list', async ({ page }) => {
  const job = { id: 'mv-failed', type: hit.type, title: hit.name, artist_name: hit.artist_name, total_items: 1,
    resource: { kind: hit.type, id: hit.id }, status: 'failed', failed_items: 1, error: 'Write failed' };
  const item = { id: 'item', kind: hit.type, duration_ms: hit.duration_ms, status: 'failed', error: 'Disk full' };
  const next = { ...job, id: 'mv-live', status: 'running', failed_items: 0, error: '' };
  await page.route('**/api/v1/downloads/mv-failed', (r) => r.fulfill({ json: { job, items: [item] } }));
  await page.route('**/api/v1/downloads/mv-failed/retry', (r) => r.fulfill({ json: { job: next } }));
  await page.route('**/api/v1/downloads/mv-live', (r) => r.fulfill({ json: { job: next,
    items: [{ ...item, status: 'downloading', error: '', progress: { download: 0.54 } }] } }));
  await page.route('**/api/v1/downloads/mv-*/events*', (r) => r.fulfill({ status: 204 }));
  await open(page, '#/queue/mv-failed');
  const drawer = page.getByRole('dialog', { name: hit.name });
  await expect(drawer).toContainText('Disk full');
  await drawer.getByRole('button', { name: 'Retry' }).click();
  await expect(page).toHaveURL(/#\/queue\/mv-live$/);
  await expect(drawer.getByText('54%')).toBeVisible();
  await expect(drawer).not.toContainText(/Disk full|1 track|1 \/ 1/);
  await expect(drawer.getByRole('region', { name: 'Tracks' })).toHaveCount(0);
});
