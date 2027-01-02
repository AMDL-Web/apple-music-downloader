import { test, expect, open } from './fixtures.mjs';

test('the overview loads the live queue, job counts and throughput', async ({ page }) => {
  await open(page, '#/');
  await expect(page.getByRole('heading', { name: 'Overview', level: 1 })).toBeVisible();
  await expect(page.getByText('Live updates on')).toBeAttached();

  const live = page.getByRole('list', { name: 'Active jobs' });
  await expect(live.getByRole('listitem')).toHaveCount(3);
  await expect(live.getByRole('link', { name: /^Pop·2025·.*Glass Weather Mira Solenne · Album 5 of 12 tracks, 52% done/ })).toBeVisible();

  const jobs = page.getByRole('region', { name: 'Jobs' });
  await expect(jobs.getByRole('link', { name: 'Running 2' })).toBeVisible();
  await expect(jobs.getByRole('link', { name: 'Failed 1' })).toBeVisible();
  await expect(page.getByRole('table', { name: /Completed tracks and bytes written per day/ })).toBeAttached();

  const primary = page.getByRole('navigation', { name: 'Primary' });
  await expect(primary.getByRole('link', { name: 'Overview' })).toHaveAttribute('aria-current', 'page');
  await primary.getByRole('link', { name: /^Activity/ }).click();
  await expect(page.getByRole('heading', { name: 'Activity', level: 1 })).toBeVisible();
  await expect(primary.getByRole('link', { name: /^Activity/ })).toHaveAttribute('aria-current', 'page');
  await expect(primary.getByRole('link', { name: 'Overview' })).not.toHaveAttribute('aria-current', 'page');
});

// The demo backend does not filter the Apple library, so the search box is
// not exercised here.
test('the library lists the Apple Music library by kind', async ({ page }) => {
  await open(page, '#/library');
  await expect(page.getByRole('heading', { name: 'Library', level: 1 })).toBeVisible();
  const kind = page.getByRole('group', { name: 'Kind' });
  await expect(kind.getByRole('button', { name: 'Albums 5' })).toHaveAttribute('aria-pressed', 'true');
  const main = page.getByRole('main');
  // Albums amdl already has link to them; the one it lacks offers Add.
  const salt = main.getByRole('listitem').filter({ hasText: 'Salt & Static' });
  await expect(salt.getByRole('button', { name: 'Add' })).toBeVisible();
  const glass = main.getByRole('listitem').filter({ hasText: 'Glass Weather' });
  await expect(glass.getByRole('link', { name: 'In Library' })).toBeVisible();

  await kind.getByRole('button', { name: /^Playlists/ }).click();
  await expect(kind.getByRole('button', { name: /^Playlists/ })).toHaveAttribute('aria-pressed', 'true');
  await expect(main.getByText('Favourite Songs')).toBeVisible();
  await expect(main.getByText('Salt & Static')).toBeHidden();
});

test('the command palette opens with Ctrl+K and runs a filter', async ({ page }) => {
  await page.setViewportSize({ width: 1280, height: 800 });
  await open(page, '#/');
  await page.keyboard.press('Control+k');
  const palette = page.getByRole('dialog', { name: 'Command palette' });
  await expect(palette).toBeVisible();
  const input = palette.getByRole('combobox', { name: 'Search or paste a link' });
  await expect(input).toBeFocused();

  // At 800px viewport height, built-in theme commands at the bottom must remain
  // cleanly visible inside the listbox instead of being bisected (w17-web-console-deep-15).
  const list = palette.getByRole('listbox', { name: 'Results' });
  const listBox = await list.boundingBox();
  const darkThemeBox = await palette.getByRole('option', { name: 'Use dark theme' }).boundingBox();
  expect(listBox).not.toBeNull();
  expect(darkThemeBox).not.toBeNull();
  expect(darkThemeBox.y + darkThemeBox.height).toBeLessThanOrEqual(listBox.y + listBox.height + 1);

  // On shorter viewports where the list overflows, the listbox shows a bottom scroll-fade hint.
  await page.setViewportSize({ width: 1280, height: 520 });
  await expect(list).toHaveAttribute('data-fade', 'end');
  await page.setViewportSize({ width: 1280, height: 800 });

  await input.fill('failed');
  await expect(palette.getByRole('option', { name: 'Show failed jobs' })).toBeVisible();
  await page.keyboard.press('Enter');
  await expect(palette).toBeHidden();
  await expect(page.getByRole('heading', { name: 'Activity', level: 1 })).toBeVisible();
  await expect(page.getByRole('group', { name: 'Show' }).getByRole('button', { name: /^Failed/ })).toHaveAttribute('aria-pressed', 'true');
  await expect(page.getByRole('list', { name: 'Downloads' }).getByRole('link', { name: /^Tidal Rooms / })).toBeVisible();
});

test.describe('on a phone', () => {
  test.use({ viewport: { width: 390, height: 844 }, hasTouch: true, isMobile: true });

  test('a tab bar replaces the sidebar, New download in the middle, and marks the current page', async ({ page }) => {
    await open(page, '#/queue');
    const tabs = page.getByRole('navigation', { name: 'Primary' }).getByRole('link');
    // The sidebar is gone from the accessibility tree; only the tab bar is left.
    await expect(page.getByRole('navigation', { name: 'Primary' })).toHaveCount(1);
    await expect(tabs).toHaveText(['Overview', 'Activity', '', 'Library', 'Settings']);
    await expect(tabs.nth(2)).toHaveAccessibleName('New download');
    await expect(page.getByRole('link', { name: 'Activity' })).toHaveAttribute('aria-current', 'page');

    await page.getByRole('link', { name: 'Settings' }).click();
    await expect(page.getByRole('heading', { name: 'Settings', level: 1 })).toBeVisible();
    await expect(page.getByRole('link', { name: 'Settings', exact: true })).toHaveAttribute('aria-current', 'page');
    await expect(page.getByRole('link', { name: 'Activity' })).not.toHaveAttribute('aria-current', 'page');
  });

  test('narrow phone stacks account rows cleanly and keeps Library segmented tabs non-overlapping', async ({ page }) => {
    // 1. Settings -> Account at 390px with multiple accounts (non-default rows have 5 action buttons):
    //    .account-name keeps full width (no 30+ line vertical crush) and all 5 action buttons wrap
    //    cleanly inside 390px with zero clipping or horizontal overflow (c07-web-dual-01 + 09a).
    await page.route('**/api/v1/accounts', (route) =>
      route.fulfill({
        json: {
          accounts: [
            { id: 'jp-def', name: 'member-jp-01', state: 'active', enabled: true, default: true, region: 'jp', apple_library: true },
            { id: 'cn-alt', name: 'member-cn-02', state: 'active', enabled: true, default: false, region: 'cn', apple_library: true },
            { id: 'us-alt', name: 'member-us-demo@example.invalid', state: 'active', enabled: true, default: false, region: 'us', apple_library: true },
          ],
        },
      }),
    );
    await open(page, '#/settings?section=account');
    const rows = page.locator('.account-row');
    await expect(rows).toHaveCount(3);
    const cardBox = await page.locator('.account-rows').boundingBox();
    expect(cardBox).not.toBeNull();
    const expectedBtnCounts = [4, 5, 5];
    for (let idx = 0; idx < expectedBtnCounts.length; idx++) {
      const row = rows.nth(idx);
      const nameBox = await row.locator('.account-name').boundingBox();
      expect(nameBox).not.toBeNull();
      expect(nameBox.width).toBeGreaterThan(220);
      expect(nameBox.height).toBeLessThan(64);

      const actionBtns = row.locator('.account-row-actions button');
      await expect(actionBtns).toHaveCount(expectedBtnCounts[idx]);
      const btnMetrics = await actionBtns.evaluateAll((els) =>
        els.map((el) => {
          const r = el.getBoundingClientRect();
          return { text: el.textContent?.trim(), left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width };
        }),
      );
      for (const b of btnMetrics) {
        expect(b.width, `row ${idx} button ${b.text}`).toBeGreaterThan(0);
        expect(b.left, `row ${idx} button ${b.text}`).toBeGreaterThanOrEqual(cardBox.x - 1);
        expect(b.right, `row ${idx} button ${b.text} stays inside card and 390px`).toBeLessThanOrEqual(Math.min(390, cardBox.x + cardBox.width + 1));
      }
    }
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
    expect(overflow).toBeLessThanOrEqual(1);
    await page.unroute('**/api/v1/accounts');

    // 2. Library 5-tab .seg at 390px must wrap cleanly so all 5 tabs (including Music videos)
    // are fully visible inside the 390px viewport with zero clipping and zero overlap.
    await open(page, '#/library');
    const segBtns = page.locator('.page-library .seg .seg-btn');
    await expect(segBtns).toHaveCount(5);
    const metrics = await segBtns.evaluateAll((els) =>
      els.map((el) => {
        const r = el.getBoundingClientRect();
        return { text: el.textContent?.trim(), left: r.left, right: r.right, top: r.top, bottom: r.bottom, width: r.width, scrollWidth: el.scrollWidth, clientWidth: el.clientWidth };
      }),
    );
    for (let i = 0; i < metrics.length; i++) {
      expect(metrics[i].scrollWidth, metrics[i].text).toBeLessThanOrEqual(metrics[i].clientWidth + 1);
      expect(metrics[i].left, `${metrics[i].text} left`).toBeGreaterThanOrEqual(0);
      expect(metrics[i].right, `${metrics[i].text} right clipped past 390px`).toBeLessThanOrEqual(390);
      for (let j = i + 1; j < metrics.length; j++) {
        const sameRow = Math.min(metrics[i].bottom, metrics[j].bottom) - Math.max(metrics[i].top, metrics[j].top) > 1;
        if (sameRow) {
          const horizOverlap = Math.min(metrics[i].right, metrics[j].right) - Math.max(metrics[i].left, metrics[j].left);
          expect(horizOverlap, `${metrics[i].text} vs ${metrics[j].text}`).toBeLessThanOrEqual(0.5);
        }
      }
    }
  });
});

test('external account changes propagate immediately over SSE state_invalidated without polling', async ({ page, context, world }) => {
  const controlHits = [];
  page.on('request', (req) => {
    const p = new URL(req.url()).pathname;
    if (/^\/api\/v1\/(health|system|wrapper\/status|accounts|library-sync|hooks|rules|stats|logs|config|system\/upgrades)$/.test(p) && req.method() === 'GET') {
      controlHits.push(p);
    }
  });
  await open(page, '#/queue');
  const primary = page.getByRole('navigation', { name: 'Primary' });
  await expect(page.getByText('Live updates on')).toBeAttached();
  await expect(primary.getByRole('link', { name: 'Library' })).toBeVisible();
  // Sidebar HookProgress subscribes to /hooks on mount; wait for initial load to settle.
  await expect.poll(() => [...new Set(controlHits)].sort()).toEqual(['/api/v1/accounts', '/api/v1/hooks', '/api/v1/system']);

  // Mutate the account out-of-band (simulating Desktop/CLI) without touching the UI.
  const beforePatch = controlHits.length;
  const res = await context.request.patch('/api/v1/accounts/demo', { data: { apple_library: false } });
  expect(res.status()).toBe(200);

  // Console receives state_invalidated(accounts, system) over SSE and hides Library immediately,
  // fetching only the affected subscribed domains (never hooks/stats/logs/wrapper/library-sync/config).
  // The SSE coalescer flushes the first frame immediately and batches subsequent frames in a 100ms
  // window, so poll until both invalidated domains settle before asserting no extra domains ran.
  await expect(primary.getByRole('link', { name: 'Library' })).toBeHidden();
  await expect.poll(() => [...new Set(controlHits.slice(beforePatch))].sort()).toEqual(['/api/v1/accounts', '/api/v1/system']);

  // Advancing 90s on a non-status page with live SSE feed activity must incur zero control-plane polls.
  const settledCount = controlHits.length;
  for (let i = 0; i < 3; i++) {
    await page.clock.fastForward(30_000);
    if (i < 2) await world.step(2000);
  }
  expect(controlHits.slice(settledCount)).toEqual([]);
});

test('external config updates sync into clean Settings fields via SSE without polling', async ({ page, context }) => {
  await open(page, '#/settings?section=quality');
  await expect(page.getByText('Live updates on')).toBeAttached();
  const verify = page.getByRole('switch', { name: 'Check file integrity' });
  const initial = await verify.isChecked();

  // Mutate config out-of-band (simulating Desktop/CLI) while Console Settings has no unsaved draft.
  const res = await context.request.put('/api/v1/config', { data: { download: { check_integrity: !initial } } });
  expect(res.status()).toBe(200);

  if (initial) await expect(verify).not.toBeChecked();
  else await expect(verify).toBeChecked();
});
