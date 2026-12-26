import { test, expect, open } from './fixtures.mjs';

test('a settings edit is marked unsaved, saved, and still there after a reload', async ({ page }) => {
  await open(page, '#/settings');
  await page.getByRole('navigation', { name: 'Settings sections' }).getByRole('link', { name: 'Quality' }).click();
  const rate = page.getByRole('combobox', { name: 'Highest ALAC sample rate' });
  await rate.selectOption({ label: '48 kHz' });

  const unsaved = page.getByRole('region', { name: 'Unsaved changes' });
  await expect(unsaved.getByText('1 unsaved change')).toBeVisible();
  await expect(page.getByRole('button', { name: 'Undo the change to Highest ALAC sample rate' })).toBeVisible();
  await unsaved.getByRole('button', { name: 'Save' }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Saved 1 setting' })).toBeVisible();
  await expect(unsaved).toBeHidden();

  await page.reload();
  const after = page.getByRole('combobox', { name: 'Highest ALAC sample rate' });
  await expect(after.getByRole('option', { name: '48 kHz', selected: true })).toHaveCount(1);
});

test('a hook is added from a preset, then edited', async ({ page }) => {
  await open(page, '#/settings?section=hooks');
  const hooks = page.getByRole('region', { name: 'Hooks' });
  await hooks.getByRole('button', { name: 'Add hook' }).click();
  await page.getByRole('dialog', { name: 'Add hook' }).getByRole('button', { name: 'ntfy' }).click();

  const sheet = page.getByRole('dialog', { name: 'ntfy' });
  await sheet.getByRole('textbox', { name: 'Topic' }).fill('amdl-e2e');
  await sheet.getByRole('button', { name: 'Add' }).click();
  await expect(sheet).toBeHidden();
  await expect(hooks.getByRole('switch', { name: 'ntfy on' })).toBeChecked();

  await hooks.getByRole('button', { name: 'More actions for ntfy' }).click();
  await page.getByRole('menuitem', { name: 'Edit…' }).click();
  // The secret fields stay on the server; editing changes when it runs.
  await expect(sheet.getByText('ntfy · ntfy.sh')).toBeVisible();
  await expect(sheet.getByRole('checkbox', { name: 'Cancelled' })).not.toBeChecked();
  await sheet.getByRole('checkbox', { name: 'Cancelled' }).check();
  await sheet.getByRole('button', { name: 'Save' }).click();
  await expect(sheet).toBeHidden();
  await expect(hooks.getByRole('listitem').filter({ hasText: 'ntfy' })).toContainText('Finished · Failed · Cancelled');
});

test('featured credit cleanup starts with filenames only and keeps the rule editable', async ({ page }) => {
  await open(page, '#/settings?section=rules');
  await page.getByRole('button', { name: 'Add rule' }).click();
  const sheet = page.getByRole('dialog');
  const preset = sheet.getByRole('button', { name: 'Remove (feat. …) from filenames' });
  await preset.click();
  const preview = sheet.getByRole('region', { name: 'Live preview' });
  await expect(preview.getByText('01. Midnight (feat. Luna).m4a', { exact: true })).toBeVisible();
  await expect(preview.getByText('01. Midnight.m4a', { exact: true })).toBeVisible();
  await expect(preview.getByText('TITLE', { exact: true })).toHaveCount(0);
  await sheet.getByRole('button', { name: 'Tags only' }).click();
  await expect(preview.getByText('TITLE', { exact: true })).toBeVisible();
  await expect(preview.getByText('Track file')).toHaveCount(0);
  await sheet.getByRole('button', { name: 'Back' }).click();
  await preset.click();
  await sheet.getByRole('button', { name: 'JSON', exact: true }).click();
  const doc = JSON.parse(await sheet.getByLabel('Rule JSON').inputValue());
  expect(doc.actions).toMatchObject([{ processor: 'text_replace', params: { field: 'title', apply_to: 'paths' } }]);
});

test('processing rules support live preview, collision notice, reordering, editing and deletion', async ({ page }) => {
  await open(page, '#/settings?section=rules');
  const rules = page.getByRole('region', { name: 'Processing rules' });
  await expect(rules.getByRole('button')).toHaveCount(1);
  await rules.getByRole('button', { name: 'Add rule' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Remove - Single / - EP from albums' }).click();

  const sheet = page.getByRole('dialog', { name: 'Remove - Single / - EP from albums' });
  await expect(sheet.getByText(/(?:^|\/)Artist Name\/Midnight$/)).toBeVisible();
  await expect(sheet.getByText(/(?:^|\/)Artist Name\/Midnight \[1440857781\]$/)).toBeVisible();
  await sheet.getByRole('button', { name: 'Add', exact: true }).click();
  await expect(sheet).toBeHidden();

  await expect(rules.getByRole('switch', { name: 'Remove - Single / - EP from albums on' })).toBeChecked();
  await expect(rules.getByText('Same-name albums auto-append [AlbumId] to avoid folder collisions.')).toBeVisible();

  await rules.getByRole('button', { name: 'Add rule' }).click();
  await page.getByRole('dialog', { name: 'Add rule' }).getByRole('button', { name: 'Keep only the year in DATE' }).click();
  const dateSheet = page.getByRole('dialog', { name: 'Keep only the year in DATE' });
  await expect(dateSheet.getByText('2026', { exact: true })).toBeVisible();
  await expect(dateSheet.getByRole('button', { name: 'This rule' })).toHaveAttribute('aria-pressed', 'true');
  await expect(dateSheet.locator('[data-collision]')).toHaveCount(0);
  await dateSheet.getByRole('button', { name: 'All rules' }).click();
  await expect(dateSheet.locator('[data-collision]')).toBeVisible();
  await dateSheet.getByRole('button', { name: 'Add', exact: true }).click();
  await expect(dateSheet).toBeHidden();

  const items = rules.getByRole('list', { name: 'Processing rules' }).getByRole('listitem');
  await expect(items).toHaveCount(2);
  await expect(items.nth(0)).toContainText('Remove - Single / - EP from albums');
  await expect(items.nth(1)).toContainText('Keep only the year in DATE');

  await rules.getByRole('button', { name: 'Move Keep only the year in DATE up' }).click();
  await expect(items.nth(0)).toContainText('Keep only the year in DATE');
  await expect(items.nth(1)).toContainText('Remove - Single / - EP from albums');

  // Restrict album cleanup to tags and confirm the folder collision note clears.
  await rules.getByRole('button', { name: 'More actions for Remove - Single / - EP from albums' }).click();
  await page.getByRole('menuitem', { name: 'Edit…' }).click();
  const editSheet = page.getByRole('dialog', { name: 'Remove - Single / - EP from albums' });
  await editSheet.getByRole('button', { name: 'Tags only' }).click();
  await editSheet.getByRole('button', { name: 'Save' }).click();
  await expect(editSheet).toBeHidden();
  await expect(rules.getByText('Same-name albums auto-append [AlbumId] to avoid folder collisions.')).toBeHidden();

  // Delete both rules and restore focus to the only entry point.
  for (const name of ['Keep only the year in DATE', 'Remove - Single / - EP from albums']) {
    await rules.getByRole('button', { name: `More actions for ${name}` }).click();
    await page.getByRole('menuitem', { name: 'Delete…' }).click();
    const dlg = page.getByRole('alertdialog', { name: `Delete “${name}”?` });
    await dlg.getByRole('button', { name: 'Delete' }).click();
    await expect(dlg).toBeHidden();
  }
  await expect(rules.getByRole('button')).toHaveCount(1);
  await expect(rules.getByRole('button', { name: 'Add rule' })).toBeFocused();
});

test('an account logs out, and another logs in with its two-step code', async ({ page }) => {
  await open(page, '#/settings?section=account');
  const accounts = page.getByRole('region', { name: 'Logged-in accounts' });
  await expect(accounts.getByText('demo@example.com · US')).toBeVisible();
  const library = page.getByRole('navigation', { name: 'Primary' }).getByRole('link', { name: 'Library' });
  await expect(library).toBeVisible();

  await accounts.getByRole('button', { name: 'Log out' }).click();
  const confirm = page.getByRole('alertdialog', { name: 'Log out of this account?' });
  await confirm.getByRole('button', { name: 'Log out' }).click();
  await expect(page.getByRole('status').filter({ hasText: 'Logged out demo@example.com' })).toBeVisible();
  await expect(accounts).toBeHidden();
  // The Library page follows the account that copies its Apple library.
  await expect(library).toBeHidden();

  const login = page.getByRole('form', { name: 'Log in' });
  await login.getByRole('textbox', { name: 'Apple ID' }).fill('someone@example.com');
  await login.getByRole('textbox', { name: 'Password' }).fill('correct horse');
  await login.getByRole('button', { name: 'Log in' }).click();

  const twoStep = page.getByRole('form', { name: 'Two-step verification' });
  await expect(twoStep.getByText('Apple sent a code to the trusted devices of someone@example.com.')).toBeVisible();
  await twoStep.getByRole('textbox', { name: 'Verification code' }).fill('123456');
  await twoStep.getByRole('button', { name: 'Verify' }).click();
  // The demo backend logs its one account back in, whatever the Apple ID.
  await expect(accounts.getByText('demo@example.com · US')).toBeVisible();
  await expect(library).toBeVisible();
});

test('switching lossless format to FLAC offers the migration guide and steps through it', async ({ page }) => {
  await open(page, '#/settings?section=quality');
  const fmt = page.getByRole('combobox', { name: 'Lossless output format' });
  await fmt.selectOption({ value: 'flac' });

  const openGuide = page.getByRole('button', { name: 'Open migration guide' });
  await expect(openGuide).toBeVisible();
  await openGuide.click();

  const dialog = page.getByRole('dialog', { name: 'ALAC to FLAC conversion' });
  await expect(dialog).toBeVisible();
  await dialog.getByRole('button', { name: 'Next' }).click();
  await expect(dialog.getByText('Pure-Go lossless conversion')).toBeVisible();
  await dialog.getByRole('button', { name: 'Next' }).click();
  await expect(dialog.getByText('Embedded covers')).toBeVisible();
  await dialog.getByRole('button', { name: 'Next' }).click();
  await expect(dialog.getByText('Scope:')).toBeVisible();
  await dialog.getByRole('button', { name: 'Close migration guide' }).click();
  await expect(dialog).toBeHidden();
});

test('lyrics outputs can be changed, undone and saved independently', async ({ page }) => {
  await open(page, '#/settings?section=lyrics_artwork');
  const lyrics = page.getByRole('region', { name: 'Lyrics', exact: true });
  const lrc = lyrics.getByRole('switch', { name: 'LRC file' });
  const ttml = lyrics.getByRole('switch', { name: 'TTML file' });
  const timing = lyrics.getByRole('combobox', { name: 'LRC file timing' });
  const extras = lyrics.getByRole('combobox', { name: 'Embedded extra lines' });
  await ttml.check();
  await expect(timing).toBeDisabled();
  await lrc.check();
  await lyrics.getByRole('button', { name: 'Undo the change to TTML file' }).click();
  await expect(ttml).not.toBeChecked();
  await expect(lrc).toBeChecked();
  await timing.selectOption('word');
  await extras.selectOption('both');
  await expect(lyrics.getByRole('combobox', { name: 'LRC file extra lines' })).toHaveValue('');
  const unsaved = page.getByRole('region', { name: 'Unsaved changes' });
  await unsaved.getByRole('button', { name: 'Save' }).click();
  await expect(unsaved).toBeHidden();
  await page.reload();
  await expect(timing).toHaveValue('word');
  await expect(extras).toHaveValue('both');
  await expect(lyrics.getByRole('combobox', { name: 'Embedded timing' })).toHaveValue('line');
  await expect(ttml).not.toBeChecked();
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(lyrics).toBeVisible();
  expect(await lyrics.evaluate((el) => el.scrollWidth <= el.clientWidth)).toBe(true);
});

test('cover overrides keep their values when embedding is turned off and back on', async ({ page }) => {
  await open(page, '#/settings?section=lyrics_artwork');
  const embed = page.getByRole('switch', { name: 'Embedded cover', exact: true });
  const format = page.getByRole('combobox', { name: 'Embedded cover format' });
  const size = page.getByRole('combobox', { name: 'Embedded cover size' });
  await format.selectOption('png');
  await size.selectOption('600x600');
  await embed.click();
  await expect(format).toBeDisabled();
  await expect(size).toBeDisabled();
  await expect(page.getByRole('combobox', { name: 'Cover format', exact: true })).toBeEnabled();
  await embed.click();
  await expect(format).toHaveValue('png');
  await expect(size).toHaveValue('600x600');
  await page.getByRole('region', { name: 'Unsaved changes' }).getByRole('button', { name: 'Save' }).click();
  await expect(page.getByRole('region', { name: 'Unsaved changes' })).toBeHidden();
  await page.reload();
  await expect(size).toHaveValue('600x600');
  await expect(format).toHaveValue('png');
});

test('verification and automatic downloads gate only their dependent controls', async ({ page }) => {
  await open(page, '#/settings?section=quality');
  const verify = page.getByRole('switch', { name: 'Check file integrity' });
  const repair = page.getByRole('combobox', { name: 'ALAC frame repair' });
  await verify.check();
  await repair.selectOption('conceal');
  await verify.uncheck();
  await expect(repair).toBeDisabled();
  await verify.check();
  await expect(repair).toHaveValue('conceal');
  await open(page, '#/settings?section=library_sync');
  const automatic = page.getByRole('switch', { name: 'Auto-download new albums', exact: true });
  await automatic.uncheck();
  await expect(page.getByRole('textbox', { name: 'Check every' })).toBeDisabled();
  await expect(page.getByRole('textbox', { name: 'Full update' })).toBeEnabled();
  await automatic.check();
  await expect(page.getByRole('textbox', { name: 'Check every' })).toBeEnabled();
});

test('embedded tag exclusions persist independently and can be cleared', async ({ page }) => {
  await open(page, '#/settings?section=files&field=download.disabled_tags');
  const toggle = page.getByRole('button', { name: 'Embedded tags', exact: true });
  const tag = (name) => page.getByRole('checkbox', { name, exact: true });
  const save = async () => {
    const bar = page.getByRole('region', { name: 'Unsaved changes' });
    await bar.getByRole('button', { name: 'Save' }).click();
    await expect(bar).toBeHidden();
    await page.reload();
    await expect(toggle).toHaveAttribute('aria-expanded', 'false');
    await toggle.click();
  };
  await expect(toggle).toHaveAttribute('aria-expanded', 'false');
  await expect(tag('ARTISTSORT')).toBeHidden();
  await expect(toggle).toBeFocused();
  await toggle.press('Enter');
  await expect(tag('ARTISTSORT')).toBeChecked();
  await tag('ARTISTSORT').uncheck();
  await tag('TITLESORT').uncheck();
  await toggle.click();
  await expect(tag('TITLESORT')).toBeHidden();
  await expect(toggle).toContainText('28 / 30');
  await save();
  await expect(tag('ARTISTSORT')).not.toBeChecked();
  await expect(tag('TITLESORT')).not.toBeChecked();
  await expect(tag('ARTIST')).toBeChecked();
  await page.getByRole('button', { name: 'Reset Embedded tags to its default, All' }).click();
  await expect(tag('TITLESORT')).toBeChecked();
  await page.getByRole('button', { name: 'Undo the change to Embedded tags' }).click();
  await expect(tag('TITLESORT')).not.toBeChecked();
  await tag('ARTISTSORT').check();
  await tag('TITLESORT').check();
  await save();
  await expect(tag('ARTISTSORT')).toBeChecked();
  await expect(tag('TITLESORT')).toBeChecked();
});

test('token detail follows only the selected cold account and clears its error on a switch', async ({ page }) => {
  const asked = [];
  await page.route('**/api/v1/accounts', (route) => route.fulfill({ json: { accounts: [
    { id: 'first', name: 'First', state: 'active', enabled: true, default: true, region: 'jp' },
    { id: 'second', name: 'Second', state: 'active', enabled: true, region: 'jp', media_user_token: { source: 'wrapper' } },
    { id: 'third', name: 'Third', state: 'active', enabled: true, region: 'us' },
  ] } }));
  await page.route('**/api/v1/accounts/*/media-user-token', (route) => {
    const id = new URL(route.request().url()).pathname.split('/').at(-2);
    asked.push(id);
    return id === 'first'
      ? route.fulfill({ status: 503, json: { error: { message: 'First account offline' } } })
      : route.fulfill({ json: { source: 'manual', manual: { account: id, mode: 'override' } } });
  });
  await open(page, '#/settings?section=account');
  const form = page.getByRole('form', { name: 'Media-user-token' });
  const select = form.getByRole('combobox', { name: 'Account' });
  await expect(form.getByText('First account offline')).toBeVisible();
  await select.selectOption('second');
  await expect(form.getByText('First account offline')).toBeHidden();
  await expect(form.getByRole('button', { name: 'Remove given token' })).toBeHidden();
  await select.selectOption('third');
  await expect(form.getByRole('button', { name: 'Remove given token' })).toBeVisible();
  expect(asked).toEqual(['first', 'third']);
});

test('custom cover size keeps focus across keystrokes matching saved presets and collapses after save', async ({ page }) => {
  await open(page, '#/settings?section=lyrics_artwork');
  const size = page.getByRole('combobox', { name: 'Cover size', exact: true });
  const custom = page.getByRole('textbox', { name: 'Cover size, custom value' });
  const unsaved = page.getByRole('region', { name: 'Unsaved changes' });

  // Saved 5000x5000 -> Custom -> typing "5000x4200" key-by-key must not lose focus at "5000".
  await size.selectOption('__custom__');
  await expect(custom).toHaveValue('5000');
  await custom.click();
  await custom.press('ControlOrMeta+a');
  await custom.press('Backspace');
  await custom.pressSequentially('5000x4200');
  await expect(custom).toBeFocused();
  await expect(custom).toHaveValue('5000x4200');

  // Switch to 300 px and save, then Custom -> type "3001" key-by-key across "300".
  await size.selectOption('300x300');
  await expect(custom).toBeHidden();
  await unsaved.getByRole('button', { name: 'Save' }).click();
  await expect(unsaved).toBeHidden();

  await size.selectOption('__custom__');
  await expect(custom).toHaveValue('300');
  await custom.click();
  await custom.press('ControlOrMeta+a');
  await custom.press('Backspace');
  await custom.pressSequentially('3001');
  await expect(custom).toBeFocused();
  await expect(custom).toHaveValue('3001');
  await unsaved.getByRole('button', { name: 'Save' }).click();
  await expect(unsaved).toBeHidden();

  await page.reload();
  await expect(custom).toHaveValue('3001');

  // Saving a preset shorthand ("3000") collapses back to the preset dropdown.
  await custom.click();
  await custom.press('ControlOrMeta+a');
  await custom.press('Backspace');
  await custom.pressSequentially('3000');
  await unsaved.getByRole('button', { name: 'Save' }).click();
  await expect(unsaved).toBeHidden();
  await expect(custom).toBeHidden();
  await expect(size).toHaveValue('3000x3000');
});

test('editing custom cover size back to the stale base while PUT is in flight keeps focus and draft', async ({ page }) => {
  await open(page, '#/settings?section=lyrics_artwork');
  const size = page.getByRole('combobox', { name: 'Cover size', exact: true });
  const custom = page.getByRole('textbox', { name: 'Cover size, custom value' });
  const unsaved = page.getByRole('region', { name: 'Unsaved changes' });

  await size.selectOption('__custom__');
  await custom.click();
  await custom.press('ControlOrMeta+a');
  await custom.press('Backspace');
  await custom.pressSequentially('3000x3000');

  let intercepted = false;
  let releasePut;
  let markPutSeen;
  const putSeen = new Promise((res) => {
    markPutSeen = res;
  });
  await page.route('**/api/v1/config', async (route) => {
    if (intercepted || route.request().method() !== 'PUT') return route.continue();
    intercepted = true;
    markPutSeen();
    await new Promise((done) => {
      releasePut = done;
    });
    await route.continue();
  });

  await unsaved.getByRole('button', { name: 'Save' }).click();
  await putSeen;

  // While saving 3000x3000 (stale base still 5000x5000), type "5000" before releasing PUT.
  await custom.click();
  await custom.press('ControlOrMeta+a');
  await custom.press('Backspace');
  await custom.pressSequentially('5000');
  await expect(custom).toBeFocused();
  await expect(custom).toHaveValue('5000');

  releasePut();
  await expect(page.getByRole('status').filter({ hasText: 'Saved 1 setting' })).toBeVisible();
  await expect(custom).toBeFocused();
  await expect(custom).toHaveValue('5000');

  await custom.pressSequentially('x4200');
  await expect(custom).toBeFocused();
  await expect(custom).toHaveValue('5000x4200');
});

test('continuing to type across a resolving PUT for the same prefix keeps focus and trailing digits', async ({ page }) => {
  await open(page, '#/settings?section=lyrics_artwork');
  const size = page.getByRole('combobox', { name: 'Cover size', exact: true });
  const custom = page.getByRole('textbox', { name: 'Cover size, custom value' });
  const unsaved = page.getByRole('region', { name: 'Unsaved changes' });

  await size.selectOption('__custom__');
  await custom.click();
  await custom.press('ControlOrMeta+a');
  await custom.press('Backspace');
  await custom.pressSequentially('300');

  let intercepted = false;
  let releasePut;
  let markPutSeen;
  const putSeen = new Promise((res) => {
    markPutSeen = res;
  });
  await page.route('**/api/v1/config', async (route) => {
    if (intercepted || route.request().method() !== 'PUT') return route.continue();
    intercepted = true;
    markPutSeen();
    await new Promise((done) => {
      releasePut = done;
    });
    await route.continue();
  });

  await unsaved.getByRole('button', { name: 'Save' }).click();
  await putSeen;

  // Refocus and re-type "300" before releasing PUT, then type trailing "1" after save settles.
  await custom.click();
  await custom.press('ControlOrMeta+a');
  await custom.press('Backspace');
  await custom.pressSequentially('300');
  await expect(custom).toBeFocused();

  releasePut();
  await expect(page.getByRole('status').filter({ hasText: 'Saved 1 setting' })).toBeVisible();
  await expect(custom).toBeFocused();
  await expect(custom).toHaveValue('300');

  await custom.pressSequentially('1');
  await expect(custom).toBeFocused();
  await expect(custom).toHaveValue('3001');
  await unsaved.getByRole('button', { name: 'Save' }).click();
  await expect(unsaved).toBeHidden();
  await page.reload();
  await expect(custom).toHaveValue('3001');
});

test('external config update while custom cover size is focused syncs on blur', async ({ page }) => {
  await open(page, '#/settings?section=lyrics_artwork');
  const size = page.getByRole('combobox', { name: 'Cover size', exact: true });
  const format = page.getByRole('combobox', { name: 'Cover format', exact: true });
  const custom = page.getByRole('textbox', { name: 'Cover size, custom value' });

  await size.selectOption('__custom__');
  await custom.click();
  await custom.press('ControlOrMeta+a');
  await custom.press('Backspace');
  await custom.pressSequentially('501');
  await custom.press('ControlOrMeta+a');
  await custom.press('Backspace');
  await custom.pressSequentially('5000');
  await expect(custom).toBeFocused();

  // Another client in the same test world updates cover_size and cover_format via API (delivered over SSE).
  const res = await page.request.put('/api/v1/config', { data: { download: { cover_size: '1400x1400', cover_format: 'png' } } });
  expect(res.ok()).toBe(true);
  await expect(format).toHaveValue('png');
  await expect(custom).toBeFocused();

  // Blurring applies the deferred external update cleanly.
  await custom.press('Tab');
  await expect(custom).toBeHidden();
  await expect(size).toHaveValue('1400x1400');
});

test('custom processing rules keep ordered actions, variables and conditions across edits', async ({ page }) => {
  await open(page, '#/settings?section=rules');
  const rules = page.getByRole('region', { name: 'Processing rules' });
  await rules.getByRole('button', { name: 'Add rule' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Custom rule' }).click();
  const sheet = page.getByRole('dialog');
  await sheet.getByLabel('Rule name').fill('Collaboration');
  const add = sheet.getByRole('combobox', { name: 'Add action' });
  await add.selectOption('join');
  await sheet.getByLabel('Separator').fill(' & ');
  await sheet.getByRole('button', { name: 'Add condition' }).click();
  await sheet.getByLabel('Condition 1 value').fill('No match');
  await expect(sheet.getByText('Sample does not match')).toBeVisible();
  const save = sheet.getByRole('button', { name: 'Add', exact: true });
  const before = await save.boundingBox();
  await sheet.getByRole('button', { name: 'Add condition' }).click();
  await sheet.getByLabel('Condition 2 operator').selectOption('not_empty');
  await sheet.getByRole('button', { name: 'Any', exact: true }).click();
  await expect(sheet.getByText('Sample matches')).toBeVisible();
  expect(await save.boundingBox()).toEqual(before);
  await add.selectOption('set');
  await sheet.getByRole('group', { name: 'Action 2' }).getByLabel('Target', { exact: true }).selectOption('tag');
  await sheet.getByLabel('Tag key').fill('ORIGINALALBUM');
  await sheet.getByLabel('Template').fill('Album ');
  await sheet.getByLabel('Insert variable').selectOption('album_raw');
  await expect(sheet.getByLabel('Template')).toHaveValue('Album {album_raw}');
  await add.selectOption('text_replace');
  await sheet.getByLabel('Pattern').fill(' - Single');
  await expect(sheet.getByRole('group', { name: 'Action 2' })).toContainText('Text replace');
  await sheet.getByRole('button', { name: 'Move action 2 up' }).click();
  await expect(sheet.getByRole('group', { name: 'Action 1' })).toContainText('Text replace');
  await expect(sheet.getByRole('button', { name: 'Move action 3 up' })).toBeDisabled();
  await sheet.getByRole('button', { name: 'Add', exact: true }).click();
  await expect(sheet).toBeHidden();
  await page.reload();
  await rules.getByRole('button', { name: 'More actions for Collaboration' }).click();
  await page.getByRole('menuitem', { name: 'Edit…' }).click();
  await expect(sheet.getByLabel('Separator')).toHaveValue(' & ');
  await expect(sheet.getByLabel('Template')).toHaveValue('Album {album_raw}');
  await expect(sheet.getByLabel('Condition 1 value')).toHaveValue('No match');
  await expect(sheet.getByRole('button', { name: 'Any', exact: true })).toHaveAttribute('aria-pressed', 'true');
  await sheet.getByRole('button', { name: 'Remove condition 1' }).click();
  await sheet.getByRole('button', { name: 'Remove condition 1' }).click();
  await sheet.getByRole('button', { name: 'Remove action 1' }).click();
  await sheet.getByRole('button', { name: 'Remove action 2' }).click();
  await sheet.getByRole('button', { name: 'Save' }).click();
  await expect(sheet).toBeHidden();
  await expect(rules.getByText(/“ & ”/)).toBeVisible();
});

test('processing rules keep independent separators and fit a phone viewport', async ({ page }) => {
  await page.setViewportSize({ width: 375, height: 760 });
  await open(page, '#/settings?section=rules');
  const rules = page.getByRole('region', { name: 'Processing rules' });
  await rules.getByRole('button', { name: 'Add rule' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Multi-artist separator' }).click();
  const sheet = page.getByRole('dialog');
  const track = sheet.getByRole('group', { name: 'Action 1' });
  await expect(track.getByLabel('Separator')).toHaveValue('; ');
  await track.getByRole('button', { name: 'Tags only' }).click();
  await track.getByLabel('Album artists').uncheck();
  await sheet.getByLabel('Add action').selectOption('join');
  const album = sheet.getByRole('group', { name: 'Action 2' });
  await album.getByLabel('Track artists').uncheck();
  await album.getByLabel('Separator').fill('、');
  await album.getByRole('button', { name: 'Paths only' }).click();
  await sheet.getByRole('button', { name: 'Add condition' }).click();
  await sheet.getByLabel('Condition 1 field').selectOption('album_artist_count');
  await sheet.getByLabel('Condition 1 operator').selectOption('gt');
  await sheet.getByLabel('Condition 1 value').fill('1');
  await expect(sheet.getByText('Sample matches')).toBeVisible();
  await expect(sheet.getByText('Calvin Harris; Disciples', { exact: true })).toBeVisible();
  await expect(sheet.getByText(/Calvin Harris、Disciples\//).first()).toBeVisible();
  expect(await sheet.locator('.rule-sheet-body').evaluate((el) => el.scrollWidth - el.clientWidth)).toBe(0);
  await sheet.getByRole('button', { name: 'Add', exact: true }).click();
  await expect(sheet).toBeHidden();
  await expect(rules.getByRole('switch')).toBeChecked();
});

test('changing a list destination moves the step and sends only its active fields', async ({ page }) => {
  await open(page, '#/settings?section=rules');
  await page.getByRole('button', { name: 'Add rule' }).click();
  const sheet = page.getByRole('dialog');
  await sheet.getByRole('button', { name: 'Multi-artist separator' }).click();
  await sheet.evaluate((el) => Promise.all(el.getAnimations({ subtree: true }).map((a) => a.finished.catch(() => {}))));
  const separator = sheet.getByLabel('Separator');
  const initial = await separator.boundingBox();
  const action = sheet.getByRole('group', { name: 'Action 1' });
  const initialAction = await action.boundingBox();
  await sheet.getByRole('button', { name: 'Named tag' }).click();
  await expect(sheet.getByLabel('Tag key')).toBeVisible();
  expect(await separator.boundingBox()).toEqual(initial);
  expect(await action.boundingBox()).toEqual(initialAction);
  await expect(sheet.getByRole('button', { name: 'Add', exact: true })).toBeDisabled();
  await sheet.getByRole('button', { name: 'In place' }).click();
  const add = sheet.getByLabel('Add action');
  await add.selectOption('text_replace');
  await sheet.getByLabel('Pattern').fill(' - Single');
  const first = sheet.getByRole('group', { name: 'Action 1' });
  const second = sheet.getByRole('group', { name: 'Action 2' });
  await first.getByRole('button', { name: 'Named tag' }).click();
  await expect(first.getByLabel('Pattern')).toHaveValue(' - Single');
  await second.getByLabel('Tag key').fill('CREDITS');
  await second.getByRole('button', { name: 'In place' }).click();
  await expect(second.getByLabel('Tag key')).toHaveCount(0);
  await second.getByRole('button', { name: 'Named tag' }).click();
  await expect(second.getByLabel('Tag key')).toHaveValue('CREDITS');
  await second.getByLabel('Separator').fill(' / ');
  await expect(sheet.getByText('Calvin Harris / Disciples', { exact: true })).toBeVisible();
  await sheet.getByRole('button', { name: 'JSON', exact: true }).click();
  const actions = JSON.parse(await sheet.getByLabel('Rule JSON').inputValue()).actions;
  expect(actions[1]).toEqual({ processor: 'join', params: { field: 'tag', source: 'artist', separator: ' / ', tag_key: 'CREDITS' } });
  await sheet.getByRole('button', { name: 'Visual' }).click();
  await second.getByRole('button', { name: 'In place' }).click();
  await second.getByLabel('Separator').fill('; ');
  await expect(second.getByLabel('Tag key')).toHaveCount(0);
  await expect(second.getByLabel('Album artists')).toBeChecked();
  await expect(sheet.getByRole('button', { name: 'Add', exact: true })).toBeEnabled();
});

test('JSON import checks raw and fenced text, preserves tests and never writes until confirmed', async ({ page, context }) => {
  await page.setExtraHTTPHeaders({ 'Accept-Language': 'zh-TW,zh;q=0.8' });
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  const clipboard = () => page.evaluate(() => navigator.clipboard.readText());
  const writes = [];
  page.on('request', (req) => {
    if (req.url().includes('/api/v1/rules/') && req.method() === 'PUT') writes.push(req.postDataJSON());
  });
  await open(page, '#/settings?section=rules');
  const rules = page.getByRole('region', { name: 'Processing rules' });
  await rules.getByRole('button', { name: 'Add rule' }).click();
  const sheet = page.getByRole('dialog');
  const copyPrompt = sheet.getByRole('button', { name: 'Copy AI prompt' });
  await copyPrompt.click();
  await expect.poll(clipboard).toMatch(/JSON.*https:\/\/raw\.githubusercontent\.com\/AMDL-Web\/apple-music-downloader\/refs\/(heads|tags)\/[^\s]+\/docs\/processing-rules-ai\.md$/s);
  const prompt = await clipboard();
  const catalogPrompt = async (locale) => {
    const res = await page.request.get('/api/v1/rules/catalog', { headers: { 'Accept-Language': locale } });
    return (await res.json()).ai_guide;
  };
  expect(prompt).toBe(await catalogPrompt('zh-Hant'));
  expect(prompt).not.toBe(await catalogPrompt('en'));
  expect(prompt.match(/https:\/\//g)).toHaveLength(1);
  expect(prompt).not.toContain('```');
  await sheet.getByRole('button', { name: 'Import JSON' }).click();
  const input = sheet.getByLabel('Rule JSON');
  const add = sheet.getByRole('button', { name: 'Add', exact: true });
  const visual = sheet.getByRole('button', { name: 'Visual' });
  const json = sheet.getByRole('button', { name: 'JSON', exact: true });
  const errors = sheet.getByRole('button', { name: 'Copy errors' });
  const doc = {
    version: 1, name: 'Credits',
    actions: [{ processor: 'join', params: { field: 'source', separator: ' + ', targets: 'artist', apply_to: 'tags' } }],
    tests: [{ name: 'Two artists', input: { artist: 'A & B', artists: ['A', 'B'] }, expect: { tags: { ARTIST: 'wrong' } } }],
  };
  await input.fill('{"version": 1,');
  await expect(errors).toBeVisible();
  await expect(visual).toBeDisabled();
  await expect(add).toBeDisabled();
  await input.fill(JSON.stringify(doc));
  await expect(sheet.getByText('1 test failed')).toBeVisible();
  await expect(add).toBeDisabled();
  await errors.click();
  await expect.poll(clipboard).toMatch(/Two artists.*ARTIST.*wrong.*A \+ B/);
  await copyPrompt.click();
  await expect.poll(clipboard).toBe(prompt);
  await expect(input).toHaveValue(JSON.stringify(doc));
  await expect(add).toBeDisabled();
  doc.tests[0].expect.tags.ARTIST = 'A + B';
  const source = '```json\n' + JSON.stringify(doc) + '\n```';
  await input.fill(source);
  await expect(sheet.getByText('1 test passed')).toBeVisible();
  await visual.click();
  await expect(sheet.getByLabel('Separator')).toHaveValue(' + ');
  await json.click();
  await expect(input).toHaveValue(source);
  await visual.click();
  await sheet.getByLabel('Rule name').fill('Collaborators');
  await json.click();
  await expect(input).toHaveValue(/Collaborators/);
  await expect(sheet.getByText('1 test passed')).toBeVisible();
  expect(writes).toHaveLength(0);
  await add.click();
  await expect(sheet).toBeHidden();
  expect(writes).toHaveLength(1);
  expect(writes[0].create_only).toBe(true);
  expect(writes[0].tests).toMatchObject(doc.tests);
  const menu = rules.getByRole('button', { name: 'More actions for Collaborators' });
  await menu.click();
  await page.getByRole('menuitem', { name: 'Copy JSON' }).click();
  await expect.poll(clipboard).toContain('Collaborators');
  const portable = JSON.parse(await clipboard());
  expect(portable).toMatchObject({ ...doc, name: 'Collaborators' });
  expect(portable).not.toHaveProperty('id');
  expect(portable).not.toHaveProperty('enabled');
  await menu.click();
  const download = page.waitForEvent('download');
  await page.getByRole('menuitem', { name: 'Export JSON' }).click();
  const file = await download;
  expect(file.suggestedFilename()).toMatch(/\.json$/);
  const chunks = [];
  for await (const chunk of await file.createReadStream()) chunks.push(chunk);
  expect(JSON.parse(Buffer.concat(chunks).toString())).toEqual(portable);
  await rules.getByRole('switch').uncheck();
  await menu.click();
  await page.getByRole('menuitem', { name: 'Duplicate…' }).click();
  await expect(sheet.getByText('1 test passed')).toBeVisible();
  await add.click();
  await expect(sheet).toBeHidden();
  await expect(rules.getByRole('switch')).toHaveCount(2);
  await expect(rules.getByRole('switch').last()).not.toBeChecked();
  await rules.getByRole('button', { name: 'More actions for Collaborators', exact: true }).click();
  await page.getByRole('menuitem', { name: 'Edit…' }).click();
  await json.click();
  await input.fill(JSON.stringify({ ...portable, tests: [] }));
  await expect(sheet.getByText('Valid format · No tests')).toBeVisible();
  await sheet.getByRole('button', { name: 'Save', exact: true }).click();
  await expect(sheet).toBeHidden();
  await expect(rules.getByRole('switch').first()).not.toBeChecked();
  expect(writes.at(-1).tests).toEqual([]);

  // Leaving a duplicate draft must not carry its disabled switch into a new preset.
  await rules.getByRole('button', { name: 'More actions for Collaborators', exact: true }).click();
  await page.getByRole('menuitem', { name: 'Duplicate…' }).click();
  await sheet.getByRole('button', { name: 'Back' }).click();
  await sheet.getByRole('button', { name: 'Remove - Single / - EP from albums' }).click();
  await add.click();
  await expect(sheet).toBeHidden();
  await expect(rules.getByRole('switch').last()).toBeChecked();
});

test('a late rule check cannot enable saving a newer invalid draft', async ({ page }) => {
  let release;
  const held = new Promise((resolve) => { release = resolve; });
  let responded;
  const received = new Promise((resolve) => { responded = resolve; });
  await page.route('**/api/v1/rules/check', async (route) => {
    if (route.request().postDataJSON().document.includes('Slow')) {
      const response = await route.fetch();
      responded();
      await held;
      return route.fulfill({ response });
    }
    return route.continue();
  });
  await open(page, '#/settings?section=rules');
  await page.getByRole('button', { name: 'Add rule' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Import JSON' }).click();
  const input = page.getByLabel('Rule JSON');
  const save = page.getByRole('button', { name: 'Add', exact: true });
  await input.fill(JSON.stringify({ version: 1, name: 'Slow', actions: [{ processor: 'remove_tag', params: { tag_key: 'COMPOSER' } }] }));
  await received;
  await input.fill('{');
  await expect(page.getByRole('button', { name: 'Copy errors' })).toBeVisible();
  release();
  await expect(save).toBeDisabled();
  await expect(page.getByRole('button', { name: 'Visual' })).toBeDisabled();
});

test('typed condition operators, map entries, and join item limits serialize cleanly', async ({ page }) => {
  await open(page, '#/settings?section=rules');
  const rules = page.getByRole('region', { name: 'Processing rules' });
  await rules.getByRole('button', { name: 'Add rule' }).click();
  await page.getByRole('dialog').getByRole('button', { name: 'Custom rule' }).click();
  const sheet = page.getByRole('dialog');

  await sheet.getByLabel('Rule name').fill('Genre cleanup');
  await sheet.getByRole('button', { name: 'Add condition' }).click();
  const field = sheet.getByLabel('Condition 1 field');
  const op = sheet.getByLabel('Condition 1 operator');
  await field.selectOption('is_compilation');
  await expect(op).toHaveValue('not_empty');
  await op.selectOption('eq');
  await expect(sheet.getByLabel('Condition 1 value')).toHaveValue('true');
  await expect(sheet.getByLabel('Condition 1 value')).not.toBeEditable();

  await field.selectOption('genres');
  await expect(op).toHaveValue('in');
  await sheet.getByLabel('Condition 1 value').fill('Pop; J-Pop; Pop');

  const addAction = sheet.getByRole('combobox', { name: 'Add action' });
  await addAction.selectOption('map');
  const add = sheet.getByRole('button', { name: 'Add', exact: true });
  await expect(add).toBeDisabled();
  await sheet.getByLabel('Entry 1 from').fill('J-Pop');
  await sheet.getByLabel('Entry 1 to').fill('Japanese Pop');
  await sheet.getByRole('button', { name: 'Add entry' }).click();
  await sheet.getByLabel('Entry 2 from').fill('K-Pop');
  await sheet.getByLabel('Entry 2 to').fill('Korean Pop');

  await addAction.selectOption('join');
  const joinAction = sheet.getByRole('group', { name: 'Action 2' });
  await joinAction.getByRole('button', { name: 'Limit items' }).click();
  await joinAction.getByLabel('Max items').fill('2');
  await joinAction.getByLabel('Overflow suffix').fill(' et al.');

  await sheet.getByRole('button', { name: 'JSON', exact: true }).click();
  const doc = JSON.parse(await sheet.getByLabel('Rule JSON').inputValue());
  expect(doc.conditions).toEqual([{ field: 'genres', op: 'in', values: ['Pop', 'J-Pop'] }]);
  expect(doc.actions[0]).toMatchObject({
    processor: 'map',
    entries: { 'J-Pop': 'Japanese Pop', 'K-Pop': 'Korean Pop' },
  });
  expect(doc.actions[1]).toMatchObject({
    processor: 'join',
    params: { max_items: '2', overflow: ' et al.' },
  });
});

test('Copy errors includes the JSON fix context, and bundles support check, import, and Export all', async ({ page, context }) => {
  await context.grantPermissions(['clipboard-read', 'clipboard-write']);
  const clipboard = () => page.evaluate(() => navigator.clipboard.readText());
  await open(page, '#/settings?section=rules');
  const rules = page.getByRole('region', { name: 'Processing rules' });
  await expect(rules.getByRole('button', { name: 'Export all' })).toHaveCount(0);

  await rules.getByRole('button', { name: 'Add rule' }).click();
  const sheet = page.getByRole('dialog');
  await sheet.getByRole('button', { name: 'Import JSON' }).click();
  const input = sheet.getByLabel('Rule JSON');
  const add = sheet.getByRole('button', { name: 'Add', exact: true });
  const visual = sheet.getByRole('button', { name: 'Visual' });

  const bundle = {
    version: 1,
    rules: [
      {
        version: 1,
        name: 'Strip EP',
        actions: [{ processor: 'text_replace', params: { field: 'album', match_mode: 'suffix', pattern: ' - EP', replacement: '', apply_to: 'both' } }],
        tests: [{ name: 'EP suffix', input: { album: 'Light - EP' }, expect: { tags: { ALBUM: 'Light' } } }],
      },
      {
        version: 1,
        name: 'Drop composer',
        actions: [{ processor: 'remove_tag', params: { tag_key: 'COMPOSER' } }],
      },
    ],
    tests: [{ name: 'Combined', input: { album: 'Light - EP', composer: 'Ada' }, expect: { tags: { ALBUM: 'Wrong', COMPOSER: null } } }],
  };

  await input.fill(JSON.stringify(bundle));
  await expect(sheet.getByText('2 rules · 1 of 2 tests passed')).toBeVisible();
  await expect(visual).toBeDisabled();
  await expect(add).toBeDisabled();

  await sheet.getByRole('button', { name: 'Copy errors' }).click();
  await expect.poll(clipboard).toContain('```json');
  const copied = await clipboard();
  expect(copied).toMatch(/Combined.*ALBUM.*Wrong.*Light/);
  expect(copied).toContain('"Strip EP"');

  bundle.tests[0].expect.tags.ALBUM = 'Light';
  await input.fill(JSON.stringify(bundle));
  await expect(sheet.getByText('2 rules · 2 of 2 tests passed')).toBeVisible();
  await expect(add).toBeEnabled();
  await add.click();
  await expect(sheet).toBeHidden();

  const items = rules.getByRole('list', { name: 'Processing rules' }).getByRole('listitem');
  await expect(items).toHaveCount(2);
  await expect(items.nth(0)).toContainText('Strip EP');
  await expect(items.nth(1)).toContainText('Drop composer');

  const exportBtn = rules.getByRole('button', { name: 'Export all' });
  await expect(exportBtn).toBeVisible();
  const download = page.waitForEvent('download');
  await exportBtn.click();
  const file = await download;
  expect(file.suggestedFilename()).toBe('amdl-rules-bundle.json');
  const chunks = [];
  for await (const chunk of await file.createReadStream()) chunks.push(chunk);
  const exported = JSON.parse(Buffer.concat(chunks).toString());
  expect(exported.version).toBe(1);
  expect(exported.rules.map((r) => r.name)).toEqual(['Strip EP', 'Drop composer']);
});

test('preview sample switcher forwards a selected library track to preview', async ({ page }) => {
  const previewBodies = [];
  await page.route('**/api/v1/rules/samples*', (route) =>
    route.fulfill({
      json: {
        samples: [
          {
            label: 'Hikaru Utada — First Love (First Love)',
            album_id: '1440857781',
            song_id: '1440857782',
            sample: { title: 'First Love', artist: 'Hikaru Utada', album: 'First Love - Single', album_artist: 'Hikaru Utada' },
          },
        ],
      },
    }),
  );
  await page.route('**/api/v1/rules/preview', async (route) => {
    previewBodies.push(route.request().postDataJSON());
    return route.continue();
  });

  await open(page, '#/settings?section=rules');
  await page.getByRole('button', { name: 'Add rule' }).click();
  const sheet = page.getByRole('dialog');
  await sheet.getByRole('button', { name: 'Remove - Single / - EP from albums' }).click();

  const sampleSelect = sheet.getByRole('combobox', { name: 'Preview sample' });
  await expect(sampleSelect).toBeVisible();
  await sampleSelect.selectOption('0');
  await expect.poll(() => previewBodies.some((b) => b.album === 'First Love - Single')).toBe(true);
});
