import { test, expect, open } from './fixtures.mjs';

const checkPath = '**/api/v1/library/check';

// The demo completes checks immediately. Show one aborted run on both
// status routes until the next real check takes its place.
async function openAbortedCheck(page, reason, scope = 'all') {
  const response = await page.request.post('/api/v1/library/check');
  const { check } = await response.json();
  const showCheck = async (route) => {
    if (route.request().method() !== 'GET') return route.continue();
    const response = await route.fetch();
    const json = await response.json();
    if (json.check?.id === check.id) {
      json.check.scope = scope;
      json.check.aborted_reason = reason;
      if (reason === 'interrupted') delete json.check.finished_at;
    }
    await route.fulfill({ response, json });
  };
  await page.route('**/api/v1/library/summary', showCheck);
  await page.route(checkPath, showCheck);
  await open(page, '#/queue?tab=done');
  const bar = page.locator('[data-section="missing"]');
  await expect(bar).toHaveAttribute('data-role', 'warning');
  await singleLine(bar.locator('.library-check-text > span'));
  return bar;
}

async function singleLine(locator) {
  const lines = await locator.evaluate((el) => Math.round(el.getBoundingClientRect().height / parseFloat(getComputedStyle(el).lineHeight)));
  expect(lines).toBe(1);
}

test('a disk check interrupted by a restart can be retried without force', async ({ page }) => {
  const bar = await openAbortedCheck(page, 'interrupted');
  const retry = bar.getByRole('button', { name: 'Check files', exact: true });
  await expect(bar.getByRole('button', { name: /Force check/ })).toHaveCount(0);
  await expect(retry).toBeEnabled();
  const before = await retry.boundingBox();
  const request = page.waitForRequest(checkPath);
  await retry.click();
  const posted = await request;
  expect(posted.method()).toBe('POST');
  expect(posted.postDataJSON().force).toBeFalsy();
  await expect(bar).toHaveAttribute('data-role', 'success');
  await expect(retry).toBeEnabled();
  expect(await retry.boundingBox()).toEqual(before);
});

test('confirming a guarded album check never forces a whole-library scan', async ({ page }) => {
  const bar = await openAbortedCheck(page, 'too_many_missing', 'album:42');
  await bar.getByRole('button', { name: /Force check/ }).click();
  const dialog = page.getByRole('alertdialog');
  await singleLine(dialog.locator('h2'));
  await singleLine(dialog.locator('p'));
  const request = page.waitForRequest(checkPath);
  await dialog.getByRole('button', { name: 'Force check', exact: true }).click();
  expect((await request).postDataJSON()).toEqual({ kind: 'albums', id: '42', force: true });
});

test('a newer check dismisses the previous force confirmation', async ({ page }) => {
  const bar = await openAbortedCheck(page, 'too_many_missing', 'playlist:pl.x');
  await bar.getByRole('button', { name: /Force check/ }).click();
  const dialog = page.getByRole('alertdialog');
  await expect(dialog).toBeVisible();
  await singleLine(dialog.locator('h2'));
  await page.request.post('/api/v1/library/check');
  await expect(bar).toHaveAttribute('data-role', 'success');
  await expect(dialog).toBeHidden();
});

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
