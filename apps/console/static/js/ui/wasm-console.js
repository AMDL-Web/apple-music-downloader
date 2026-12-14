// Beta WASM console hook, dismissible version-locked banner, and Settings card.

import { html, useState, useEffect, useCallback, useRef } from './preact.js';
import { getWasmConsoleStatus, installWasmConsole } from '../api.js';
import { readPref, writePref } from '../lib/prefs.js';
import {
  WASM_BANNER_DISMISSED_KEY,
  WASM_SWITCH_CONFIRMED_KEY,
  WASM_BANNER_MEDIA_QUERY,
  WASM_PREF_COOKIE,
  WASM_ACTION_ROOMS,
  canOfferWasmConsole,
  isWasmSwitchConfirmed,
  shouldShowWasmBanner,
  wasmBrowserWarning,
  wasmSwitchDialog,
  wasmActionLabel,
  wasmBannerCopy,
  wasmSettingsCopy,
  wasmRootCookiePath,
  wasmConsoleUrl,
} from '../lib/wasm-console.js';
import { useMedia } from './hooks.js';
import { Button, Icon, Notice, useApp } from './components.js';
import { ConfirmDialog } from './dialogs.js';

const getStorage = () => {
  try {
    return window.localStorage;
  } catch {
    return null;
  }
};

function setConsolePreference(value) {
  try {
    const baseURI = document.baseURI || window.location.href;
    const cookiePath = wasmRootCookiePath(baseURI);
    document.cookie = `${WASM_PREF_COOKIE}=${encodeURIComponent(value)}; Path=${cookiePath}; Max-Age=31536000; SameSite=Lax`;
  } catch {}
}

function navigateToWasm() {
  setConsolePreference('wasm');
  const baseURI = document.baseURI || window.location.href;
  window.location.assign(wasmConsoleUrl(baseURI));
}

function detectWasmBrowserWarning() {
  try {
    const nav = typeof navigator !== 'undefined' ? navigator : null;
    return wasmBrowserWarning({
      userAgent: nav ? nav.userAgent : '',
      userAgentData: nav ? nav.userAgentData : null,
      maxTouchPoints: nav && typeof nav.maxTouchPoints === 'number' ? nav.maxTouchPoints : 0,
      hasWebAssembly: typeof WebAssembly === 'object' && typeof WebAssembly.instantiateStreaming === 'function',
      hasWebGL2: typeof WebGL2RenderingContext === 'function',
    });
  } catch {
    return null;
  }
}

/**
 * Shared hook managing Beta WASM console status, version-locked banner
 * dismissal, viewport width gating, and first-enable on-demand download.
 */
export function useWasmConsole() {
  const [status, setStatus] = useState(null);
  const [dismissedVersion, setDismissedVersion] = useState(() =>
    readPref(getStorage(), WASM_BANNER_DISMISSED_KEY, (v) => (typeof v === 'string' ? v : '')),
  );
  const [confirmedVersion, setConfirmedVersion] = useState(() =>
    readPref(getStorage(), WASM_SWITCH_CONFIRMED_KEY, (v) => (typeof v === 'string' ? v : '')),
  );
  const [activating, setActivating] = useState(false);
  const [switchDialog, setSwitchDialog] = useState(null);
  const autoNavigateRef = useRef(false);
  const wideEnough = useMedia(WASM_BANNER_MEDIA_QUERY);

  const refresh = useCallback(async () => {
    try {
      const st = await getWasmConsoleStatus();
      setStatus(st);
      return st;
    } catch {
      return null;
    }
  }, []);

  useEffect(() => {
    // Remember classic console preference when user is intentionally here,
    // without clobbering an explicit switch-in-progress.
    setConsolePreference('console');
    refresh();
  }, [refresh]);

  useEffect(() => {
    if (!status) return;
    if (status.state === 'ready' && autoNavigateRef.current) {
      autoNavigateRef.current = false;
      setActivating(false);
      navigateToWasm();
      return;
    }
    if (status.state !== 'downloading') {
      if (status.state === 'error' && autoNavigateRef.current) {
        autoNavigateRef.current = false;
        setActivating(false);
      }
      return;
    }
    const t = setTimeout(() => {
      refresh();
    }, 400);
    return () => clearTimeout(t);
  }, [status, refresh]);

  const dismissBanner = useCallback(() => {
    const ver = status && status.version ? status.version : '';
    if (!ver) return;
    setDismissedVersion(ver);
    writePref(getStorage(), WASM_BANNER_DISMISSED_KEY, ver);
  }, [status]);

  const performActivate = useCallback(async () => {
    if (!status || activating || status.state === 'downloading') return;
    if (status.state === 'ready') {
      navigateToWasm();
      return;
    }
    setActivating(true);
    autoNavigateRef.current = true;
    try {
      const next = await installWasmConsole();
      setStatus(next);
      if (next && next.state === 'ready') {
        autoNavigateRef.current = false;
        setActivating(false);
        navigateToWasm();
      }
    } catch (err) {
      autoNavigateRef.current = false;
      setActivating(false);
      setStatus((prev) => ({
        ...(prev || { version: '', can_install: true, source: 'managed' }),
        state: 'error',
        error: err && err.message ? err.message : 'Download failed',
      }));
    }
  }, [status, activating]);

  const activate = useCallback(() => {
    if (!status || activating || status.state === 'downloading') return;
    const warning = detectWasmBrowserWarning();
    const alreadyConfirmed = isWasmSwitchConfirmed(confirmedVersion, status.version);
    if (!alreadyConfirmed) {
      setSwitchDialog(wasmSwitchDialog(status, warning));
      return;
    }
    performActivate();
  }, [status, activating, confirmedVersion, performActivate]);

  const cancelSwitchDialog = useCallback(() => {
    setSwitchDialog(null);
  }, []);

  const confirmSwitchDialog = useCallback(() => {
    const ver = status && status.version ? status.version : '';
    if (ver) {
      setConfirmedVersion(ver);
      writePref(getStorage(), WASM_SWITCH_CONFIRMED_KEY, ver);
    }
    setSwitchDialog(null);
    performActivate();
  }, [status, performActivate]);

  return {
    status,
    wideEnough,
    switchDialog,
    available: canOfferWasmConsole(status),
    showBanner: shouldShowWasmBanner({ status, dismissedVersion, wideEnough }),
    busy: activating || Boolean(status && status.state === 'downloading'),
    dismissBanner,
    activate,
    cancelSwitchDialog,
    confirmSwitchDialog,
  };
}

/** Dismissible banner shown at the top of desktop-width pages. */
export function WasmConsoleBanner({ wasm }) {
  if (!wasm || !wasm.showBanner) return null;
  const role = wasm.status && wasm.status.state === 'error' ? 'danger' : 'info';
  return html`<${Notice}
    role=${role}
    icon="monitor"
    action=${html`<div class="wasm-banner-actions">
      <${Button}
        size="sm"
        variant="primary"
        room=${WASM_ACTION_ROOMS}
        disabled=${wasm.busy}
        onClick=${wasm.activate}
      >${wasmActionLabel(wasm.status)}</${Button}>
      <button
        type="button"
        class="btn btn-ghost btn-icon btn-sm"
        aria-label="Dismiss banner for this version"
        title="Dismiss for this version"
        onClick=${wasm.dismissBanner}
      ><${Icon} name="x" size="sm" /></button>
    </div>`}
  >${wasmBannerCopy(wasm.status)}</${Notice}>`;
}

/** On-click first-switch & browser-compatibility dialog rendered at the app's root overlay layer. */
export function WasmConsoleCompatDialog({ wasm }) {
  if (!wasm || !wasm.switchDialog) return null;
  const dlg = wasm.switchDialog;
  return html`<${ConfirmDialog}
    title=${dlg.title}
    cancelLabel=${dlg.cancelLabel}
    confirmLabel=${dlg.confirmLabel}
    confirmFocus=${dlg.confirmFocus}
    onCancel=${wasm.cancelSwitchDialog}
    onConfirm=${wasm.confirmSwitchDialog}
  >
    ${dlg.lines.length === 1
      ? dlg.lines[0]
      : dlg.lines.map((line, i) => html`<p key=${i} style=${i > 0 ? 'margin-top:8px' : undefined}>${line}</p>`)}
  </${ConfirmDialog}>`;
}

/** Explicit Settings card to enable or switch to the Beta WASM console. */
export function WasmConsoleCard() {
  const app = useApp();
  const wasm = app && app.wasm;
  if (!wasm || !wasm.available) return null;
  return html`<section class="card wasm-card" aria-labelledby="wasm-console-title">
    <div class="card-body wasm-card-body">
      <div class="wasm-card-copy">
        <h2 class="wasm-card-title" id="wasm-console-title">Beta WebAssembly console</h2>
        <p class="wasm-card-desc" data-role=${wasm.status && wasm.status.state === 'error' ? 'danger' : undefined}>
          ${wasmSettingsCopy(wasm.status)}
        </p>
      </div>
      <${Button}
        size="sm"
        variant="secondary"
        room=${WASM_ACTION_ROOMS}
        disabled=${wasm.busy}
        onClick=${wasm.activate}
      >${wasmActionLabel(wasm.status)}</${Button}>
    </div>
  </section>`;
}
