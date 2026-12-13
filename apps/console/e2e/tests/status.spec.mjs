import { test, expect, open } from './fixtures.mjs';

// Observe the first paint after the held response, before a subsequent
// poll can repair a transient rollback.
async function deliver(page, route, options) {
  await route.fulfill(options);
  await (await route.request().response()).finished();
  await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
}

test('a late migration poll cannot restart a finished scan', async ({ page }) => {
  const path = '**/api/v1/system/upgrades';
  const tools = (state) => ({ tools: [{ id: 'faststart-m4a-v1', state }] });
  await page.route(path, (route) => route.fulfill({ json: tools('scanning') }));
  await open(page, '#/settings?section=migrations');
  const progress = page.getByRole('button', { name: 'View progress', exact: true });
  await expect(progress).toBeVisible();

  // Hold the next fast poll. A manual refresh sees the completed scan.
  const held = Promise.withResolvers();
  await page.route(path, (route) => held.resolve(route), { times: 1 });
  const poll = await held.promise;
  await page.route(path, (route) => route.fulfill({ json: tools('done') }));
  await page.evaluate(async () => {
    const main = document.querySelector('script[type="module"]').src;
    const { refreshStatus } = await import(new URL('./ui/system-status.js', main));
    await refreshStatus('upgrades');
  });
  await expect(progress).toBeHidden();
  await deliver(page, poll, { json: tools('scanning') });
  expect(await progress.isVisible()).toBe(false);
});

test('the reload after discarding edits cannot undo the next save', async ({ page }) => {
  await open(page, '#/settings?section=quality');
  const rate = page.getByRole('combobox', { name: 'Highest ALAC sample rate' });
  const bar = page.getByRole('region', { name: 'Unsaved changes' });
  await rate.selectOption({ label: '48 kHz' });
  const held = Promise.withResolvers();
  await page.route('**/api/v1/config', async (route) => held.resolve({ route, response: await route.fetch() }), { times: 1 });
  await bar.getByRole('button', { name: 'Discard' }).click();
  const { route, response } = await held.promise;
  await rate.selectOption({ label: '48 kHz' });
  const chosen = await rate.inputValue();
  await bar.getByRole('button', { name: 'Save' }).click();
  await expect(bar).toBeHidden();
  await deliver(page, route, { response });
  expect(await rate.inputValue()).toBe(chosen);
});
