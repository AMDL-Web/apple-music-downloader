import { test, expect, open } from './fixtures.mjs';

test('clear completed removes finished history after confirmation and leaves active downloads', async ({ page }) => {
  await open(page, '#/queue');
  await expect(page.getByRole('heading', { name: 'Activity', level: 1 })).toBeVisible();

  const clearBtn = page.getByRole('button', { name: 'Clear' });
  await expect(clearBtn).toBeVisible();
  await clearBtn.click();

  const menu = page.getByRole('menu');
  const clearCompleted = menu.getByRole('menuitem', { name: /Clear completed/ });
  await expect(clearCompleted).toBeVisible();
  await clearCompleted.click();

  const dialog = page.getByRole('alertdialog');
  await expect(dialog).toBeVisible();
  await expect(dialog).toContainText('files stay');

  // Canceling keeps everything intact.
  await dialog.getByRole('button', { name: 'Cancel' }).click();
  await expect(dialog).toBeHidden();

  // Confirming clears completed records while leaving active items.
  await clearBtn.click();
  await page.getByRole('menu').getByRole('menuitem', { name: /Clear completed/ }).click();
  await expect(dialog).toBeVisible();
  await dialog.getByRole('button', { name: /^Clear \d+$/ }).click();
  await expect(dialog).toBeHidden();

  await page.getByRole('button', { name: /^Done/ }).click();
  await expect(page.getByRole('list', { name: 'Downloads' })).toHaveCount(0);

  // Active still has running/queued downloads.
  await page.getByRole('button', { name: /^Active/ }).click();
  await expect(page.getByRole('list', { name: 'Downloads' }).getByRole('link').first()).toBeVisible();
});

test('clear queue clears waiting items by default and can optionally stop running downloads', async ({ page }) => {
  await open(page, '#/queue');

  const clearBtn = page.getByRole('button', { name: 'Clear' });
  await clearBtn.click();
  await page.getByRole('menu').getByRole('menuitem', { name: /Clear queue/ }).click();

  const dialog = page.getByRole('alertdialog');
  await expect(dialog).toBeVisible();
  const stopRunning = dialog.getByRole('checkbox', { name: /Also stop .* currently downloading/ });
  await expect(stopRunning).toBeVisible();
  await expect(stopRunning).not.toBeChecked();

  // Confirm without stopping running downloads: queued item disappears, running items stay.
  await dialog.getByRole('button', { name: 'Clear queue' }).click();
  await expect(dialog).toBeHidden();
  await expect(page.getByRole('list', { name: 'Downloads' }).getByRole('link', { name: /Queued/ })).toHaveCount(0);
  await expect(page.getByRole('list', { name: 'Downloads' }).getByRole('link', { name: /Running/ }).first()).toBeVisible();

  // Now Clear menu offers stopping the remaining active downloads.
  await clearBtn.click();
  await page.getByRole('menu').getByRole('menuitem', { name: /Stop active downloads/ }).click();
  await expect(dialog).toBeVisible();
  await dialog.getByRole('button', { name: 'Stop downloads' }).click();
  await expect(dialog).toBeHidden();
  await expect(page.getByRole('list', { name: 'Downloads' }).getByRole('link', { name: /Running/ })).toHaveCount(0);
});

test('pending dialogs stay visually disabled and ignore duplicate input', async ({ page }) => {
  let requests = 0;
  const held = Promise.withResolvers();
  await page.route('**/api/v1/downloads/clear', async (route) => {
    requests++;
    await held.promise;
    await route.continue();
  });
  await open(page, '#/queue');
  await page.getByRole('button', { name: 'Clear' }).click();
  await page.getByRole('menuitem', { name: /Clear completed/ }).click();
  const dialog = page.getByRole('alertdialog');
  await dialog.getByRole('button', { name: /^Clear \d+$/ }).click();
  try {
    const buttons = dialog.getByRole('button');
    await expect(buttons).toHaveCount(2);
    await expect.poll(() => requests).toBe(1);
    await page.mouse.move(1, 1);
    const color = (button) => button.evaluate((el) => getComputedStyle(el).backgroundColor);
    for (const button of await buttons.all()) {
      await expect(button).toBeDisabled();
      await expect(button).toHaveCSS('cursor', 'not-allowed');
      const idle = await color(button);
      await button.hover();
      // A transition can otherwise pass on its first, still-unmodified frame.
      await button.evaluate((el) => Promise.allSettled(el.getAnimations().filter((a) => a instanceof CSSTransition).map((a) => a.finished)));
      expect(await color(button)).toBe(idle);
      await button.click({ force: true });
      await expect(dialog).toBeVisible();
      await page.mouse.move(1, 1);
    }
    expect(requests).toBe(1);
  } finally {
    held.resolve();
  }
  await expect(dialog).toBeHidden();
});
