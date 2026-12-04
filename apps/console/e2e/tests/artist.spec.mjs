import { test, expect, open } from './fixtures.mjs';

// An artist's Download all offers the parts of the discography: the whole
// discography, only the albums, or only the singles and EPs. Each sends the
// artist's link with the include the choice names.
test('an artist download all offers the parts of the discography', async ({ page }) => {
  const submitted = [];
  page.on('request', (req) => {
    if (req.method() === 'POST' && new URL(req.url()).pathname === '/api/v1/downloads') submitted.push(req.postDataJSON());
  });

  await open(page, '#/');
  await page.getByRole('link', { name: 'New download' }).click();
  await page.getByRole('textbox', { name: 'Search or paste links' }).fill('Mira Solenne');
  const artists = page.getByRole('list', { name: 'Artists' });
  await artists.getByRole('button', { name: /Mira Solenne/ }).click();

  const all = page.getByRole('button', { name: 'Download all' });
  await expect(all).toBeVisible();
  await page.getByRole('button', { name: 'Choose shelf to download' }).click();
  await page.getByRole('menuitem', { name: 'Singles & EPs only' }).click();

  // The question names what the choice queues, and its button says so.
  await expect(page.getByRole('alertdialog')).toContainText('Download every single and EP by Mira Solenne?');
  await page.getByRole('button', { name: 'Download singles & EPs' }).click();

  await expect
    .poll(() => submitted.length, { message: 'the choice submitted nothing' })
    .toBeGreaterThan(0);
  expect(submitted[0].include).toBe('singles');
  expect(submitted[0].urls).toHaveLength(1);
  expect(submitted[0].urls[0]).toContain('/artist/');
});

// When a scoped artist submit fails with a retryable error, Retry in the
// Submitted card keeps the same include instead of falling back to all.
test('retrying a failed artist submit preserves its include', async ({ page }) => {
  const submitted = [];
  let failOnce = true;
  await page.route('**/api/v1/downloads', async (route) => {
    const req = route.request();
    if (req.method() !== 'POST') return route.continue();
    const body = req.postDataJSON();
    submitted.push(body);
    if (failOnce) {
      failOnce = false;
      return route.fulfill({
        status: 500,
        contentType: 'application/json',
        body: JSON.stringify({
          error: {
            code: 'store_error',
            message: 'database is locked',
            details: {
              accepted: 0,
              rejected: 1,
              results: [{ url: body.urls[0], status: 'error', error: { code: 'store_error', message: 'database is locked' } }],
            },
          },
        }),
      });
    }
    return route.continue();
  });

  await open(page, '#/');
  await page.getByRole('link', { name: 'New download' }).click();
  await page.getByRole('textbox', { name: 'Search or paste links' }).fill('Mira Solenne');
  const artists = page.getByRole('list', { name: 'Artists' });
  await artists.getByRole('button', { name: /Mira Solenne/ }).click();

  await page.getByRole('button', { name: 'Choose shelf to download' }).click();
  await page.getByRole('menuitem', { name: 'Singles & EPs only' }).click();
  await page.getByRole('button', { name: 'Download singles & EPs' }).click();

  const retry = page.getByRole('button', { name: 'Retry' });
  await expect(retry).toBeVisible();
  await retry.click();

  await expect.poll(() => submitted.length).toBe(2);
  expect(submitted[0].include).toBe('singles');
  expect(submitted[1].include).toBe('singles');
});

// Direct artist routes (#/new?artist=<id>) open the exact artist by ID without
// running a name search (so same-name artists like LiSA vs LISA never collide).
test('opening an artist directly by id does not run a name search', async ({ page }) => {
  const searches = [];
  const artistCalls = [];
  page.on('request', (req) => {
    const u = new URL(req.url());
    if (req.method() === 'GET' && u.pathname === '/api/v1/search') searches.push(u.search);
    if (req.method() === 'GET' && /^\/api\/v1\/artists\/[^/]+\/albums$/.test(u.pathname)) artistCalls.push(u.pathname);
  });

  await open(page, '#/new?artist=910001');
  await expect(page.getByRole('heading', { name: 'Mira Solenne' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Back' })).toBeVisible();
  expect(artistCalls).toContain('/api/v1/artists/910001/albums');
  expect(searches).toHaveLength(0);
});
