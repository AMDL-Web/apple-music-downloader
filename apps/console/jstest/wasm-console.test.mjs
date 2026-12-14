import test from 'node:test';
import assert from 'node:assert/strict';

import {
  WASM_BANNER_MIN_WIDTH,
  canOfferWasmConsole,
  isWasmBannerDismissed,
  shouldShowWasmBanner,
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
  assert.equal(wasmActionLabel({ state: 'ready' }), 'Switch to Beta');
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
