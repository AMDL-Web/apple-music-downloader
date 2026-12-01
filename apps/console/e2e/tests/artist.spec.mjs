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
  await all.click();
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
