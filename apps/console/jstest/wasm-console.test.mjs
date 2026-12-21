import test from 'node:test';
import assert from 'node:assert/strict';

import {
  WASM_BANNER_MIN_WIDTH,
  canOfferWasmConsole,
  isModernDesktopBrowser,
  isWasmBannerDismissed,
  isWasmSwitchConfirmed,
  shouldShowWasmBanner,
  wasmBrowserWarning,
  wasmSwitchDialog,
  wasmTransferNotice,
  wasmActionLabel,
  wasmBannerCopy,
  wasmRootCookiePath,
  wasmConsoleUrl,
} from '../static/js/lib/wasm-console.js';

test('banner dismissal locks to current version and reappears on upgrade', () => {
  const statusV26 = { state: 'not_installed', version: 'v2.6.0', can_install: true };
  const statusV27 = { state: 'not_installed', version: 'v2.7.0', can_install: true };

  assert.equal(isWasmBannerDismissed('v2.6.0', 'v2.6.0'), true);
  assert.equal(isWasmBannerDismissed('v2.6.0', 'v2.7.0'), false);
  assert.equal(isWasmBannerDismissed('', 'v2.6.0'), false);

  assert.equal(shouldShowWasmBanner({ status: statusV26, dismissedVersion: 'v2.6.0', wideEnough: true }), false);
  assert.equal(shouldShowWasmBanner({ status: statusV27, dismissedVersion: 'v2.6.0', wideEnough: true }), true);
});

test('banner stays hidden on narrow viewports below desktop width', () => {
  assert.ok(WASM_BANNER_MIN_WIDTH >= 820);
  const ready = { state: 'ready', version: 'v2.6.0', can_install: false };
  assert.equal(shouldShowWasmBanner({ status: ready, dismissedVersion: '', wideEnough: false }), false);
  assert.equal(shouldShowWasmBanner({ status: ready, dismissedVersion: '', wideEnough: true }), true);
});

test('wasmBrowserWarning returns tailored guidance on switch for old, mobile, or missing-feature browsers', () => {
  assert.equal(
    wasmBrowserWarning({
      userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
    }),
    null,
  );
  assert.match(
    wasmBrowserWarning({
      userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/98.0.4758.102 Safari/537.36',
    }),
    /Chrome 110\+/,
  );
  assert.match(
    wasmBrowserWarning({
      userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1',
    }),
    /mobile/i,
  );
  assert.match(
    wasmBrowserWarning({
      userAgent: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
      hasWebGL2: false,
    }),
    /WebGL 2/,
  );
  assert.match(
    wasmBrowserWarning({
      userAgent: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
      hasWebAssembly: false,
    }),
    /WebAssembly/,
  );
});

test('isModernDesktopBrowser allows modern Chrome/Edge/Firefox/Safari and rejects old or mobile UAs', () => {
  // Modern desktop browsers pass.
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
    }),
    true,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36 Edg/126.0.0.0',
    }),
    true,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (X11; Linux x86_64; rv:128.0) Gecko/20100101 Firefox/128.0',
    }),
    true,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.6 Safari/605.1.15',
    }),
    true,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/90.0.0.0 Safari/537.36',
      userAgentData: { mobile: false, brands: [{ brand: 'Google Chrome', version: '130' }] },
    }),
    true,
  );

  // Outdated desktop browsers, legacy IE/EdgeHTML, mobile/iPadOS, and missing WebGL2/WASM are rejected.
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/98.0.4758.102 Safari/537.36',
    }),
    false,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (X11; Linux x86_64; rv:102.0) Gecko/20100101 Firefox/102.0',
    }),
    false,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/15.6 Safari/605.1.15',
    }),
    false,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/70.0.3538.102 Safari/537.36 Edge/18.18362',
    }),
    false,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Mobile/15E148 Safari/604.1',
    }),
    false,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/18.0 Safari/605.1.15',
      maxTouchPoints: 5,
    }),
    false,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
      userAgentData: { mobile: true, brands: [{ brand: 'Google Chrome', version: '131' }] },
    }),
    false,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
      hasWebGL2: false,
    }),
    false,
  );
  assert.equal(
    isModernDesktopBrowser({
      userAgent: 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36',
      hasWebAssembly: false,
    }),
    false,
  );
  assert.equal(isModernDesktopBrowser({ userAgent: 'curl/8.7.1' }), false);
});

test('canOfferWasmConsole hides entry when unavailable', () => {
  assert.equal(canOfferWasmConsole(null), false);
  assert.equal(canOfferWasmConsole({ state: 'unavailable', can_install: false }), false);
  assert.equal(canOfferWasmConsole({ state: 'ready', can_install: false }), true);
  assert.equal(canOfferWasmConsole({ state: 'not_installed', can_install: true }), true);
  assert.equal(canOfferWasmConsole({ state: 'downloading', can_install: true }), true);
});

test('wasmActionLabel and wasmBannerCopy reflect install stages', () => {
  assert.equal(wasmActionLabel({ state: 'not_installed', can_install: true }), 'Enable & switch');
  assert.equal(wasmActionLabel({ state: 'update_available', can_install: true }), 'Update & switch');
  assert.equal(wasmActionLabel({ state: 'ready' }), 'Open new console');
  assert.equal(
    wasmActionLabel({ state: 'downloading', stage: 'downloading', downloaded_bytes: 5 * 1048576, total_bytes: 10 * 1048576 }),
    'Downloading 50%',
  );
  assert.match(
    wasmBannerCopy({ state: 'downloading', stage: 'downloading', downloaded_bytes: 5 * 1048576, total_bytes: 10 * 1048576 }),
    /5\.0 MB \/ 10\.0 MB/,
  );
});

test('cookie path and wasm URL preserve reverse-proxy path prefixes', () => {
  assert.equal(wasmRootCookiePath('http://127.0.0.1:18080/console/'), '/');
  assert.equal(wasmConsoleUrl('http://127.0.0.1:18080/console/'), 'http://127.0.0.1:18080/wasm/');
  assert.equal(wasmRootCookiePath('https://nas.example/amdl/console/'), '/amdl/');
  assert.equal(wasmConsoleUrl('https://nas.example/amdl/console/'), 'https://nas.example/amdl/wasm/');
});

test('wasmSwitchDialog uses dynamic bundle_bytes when ready and merges browser warnings', () => {
  assert.equal(isWasmSwitchConfirmed('v2.6.0', 'v2.6.0'), true);
  assert.equal(isWasmSwitchConfirmed('v2.6.0', 'v2.7.0'), false);

  // Ready bundle with known compressed size -> shows exact formatted size dynamically.
  const readyKnown = wasmSwitchDialog({ state: 'ready', version: 'v2.6.0', bundle_bytes: 12113420 }, null);
  assert.equal(readyKnown.title, 'Switch to the new WebAssembly console?');
  assert.equal(readyKnown.confirmLabel, 'Open new console');
  assert.equal(readyKnown.confirmFocus, true);
  assert.equal(readyKnown.lines.length, 1);
  assert.match(readyKnown.lines[0], /11\.6 MB/);

  // Not yet installed -> never fabricates an MB figure.
  const notInstalled = wasmSwitchDialog({ state: 'not_installed', version: 'v2.6.0', can_install: true }, null);
  assert.equal(notInstalled.title, 'Enable the new WebAssembly console?');
  assert.equal(notInstalled.confirmLabel, 'Enable & switch');
  assert.doesNotMatch(notInstalled.lines[0], /\d+(?:\.\d+)?\s*MB/i);

  // Unsupported browser -> single merged dialog with safe default focus on Cancel.
  const warn = wasmBrowserWarning({
    userAgent: 'Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/98.0.4758.102 Safari/537.36',
  });
  const merged = wasmSwitchDialog({ state: 'ready', version: 'v2.6.0', bundle_bytes: 15 * 1048576 }, warn);
  assert.equal(merged.title, 'Browser compatibility notice');
  assert.equal(merged.confirmLabel, 'Switch anyway');
  assert.equal(merged.confirmFocus, false);
  assert.equal(merged.lines.length, 2);
  assert.match(merged.lines[0], /Chrome 110\+/);
  assert.match(merged.lines[1], /15\.0 MB/);
  assert.match(wasmTransferNotice({ state: 'update_available' }), /updated WebAssembly bundle/);
});
