// Pure state helpers for the optional Beta WebAssembly console (/wasm/):
// version-locked banner dismissal, minimum viewport gating, status copy, and
// reverse-proxy-safe URL/cookie path resolution.

export const WASM_BANNER_DISMISSED_KEY = 'amdl.console.wasmBannerDismissedVersion';
export const WASM_PREF_COOKIE = 'amdl_console';

// Desktop UI requires at least 820 DIP; only show the proactive banner on
// desktop-width viewports (mobile and narrow windows keep the classic console).
export const WASM_BANNER_MIN_WIDTH = 900;
export const WASM_BANNER_MEDIA_QUERY = `(min-width: ${WASM_BANNER_MIN_WIDTH}px)`;

export const WASM_ACTION_ROOMS = Object.freeze(['Downloading 100%', 'Enable & switch']);

/** Reports whether the server can offer the Beta WASM console (ready or installable). */
export function canOfferWasmConsole(status) {
  if (!status || !status.state) return false;
  if (status.state === 'ready' || status.state === 'downloading') return true;
  return Boolean(status.can_install);
}

/**
 * Reports whether the banner has been dismissed for the running backend version.
 * Dismissal is locked to `currentVersion`, so upgrading AMDL shows the banner again.
 */
export function isWasmBannerDismissed(dismissedVersion, currentVersion) {
  const dismissed = typeof dismissedVersion === 'string' ? dismissedVersion.trim() : '';
  const current = typeof currentVersion === 'string' ? currentVersion.trim() : '';
  return dismissed !== '' && current !== '' && dismissed === current;
}

/** Reports whether the top-of-page WASM console banner should be displayed. */
export function shouldShowWasmBanner({ status, dismissedVersion, wideEnough }) {
  if (!wideEnough) return false;
  if (!canOfferWasmConsole(status)) return false;
  return !isWasmBannerDismissed(dismissedVersion, status.version);
}

/** Formats byte counts compactly in MB for install progress. */
export function formatMB(bytes) {
  if (!Number.isFinite(bytes) || bytes <= 0) return '0.0 MB';
  return `${(bytes / 1048576).toFixed(1)} MB`;
}

/** Button label for the WASM console switch/install control. */
export function wasmActionLabel(status) {
  if (!status) return 'Switch to Beta';
  switch (status.state) {
    case 'ready':
      return 'Switch to Beta';
    case 'update_available':
      return 'Update & switch';
    case 'downloading': {
      if (status.stage === 'checksum') return 'Preparing…';
      if (status.stage === 'verifying') return 'Verifying…';
      if (status.stage === 'extracting') return 'Installing…';
      if (status.total_bytes > 0) {
        const pct = Math.min(100, Math.round((status.downloaded_bytes / status.total_bytes) * 100));
        return `Downloading ${pct}%`;
      }
      return 'Downloading…';
    }
    default:
      return 'Enable & switch';
  }
}

/** Single-line copy for the proactive top banner. */
export function wasmBannerCopy(status) {
  if (!status) return '';
  switch (status.state) {
    case 'ready':
      return 'Try the new Beta WebAssembly console with the desktop interface in your browser.';
    case 'update_available':
      return `An updated Beta WebAssembly console is available for ${status.version || 'this version'}.`;
    case 'downloading':
      if (status.stage === 'downloading' && status.total_bytes > 0) {
        return `Downloading the Beta WebAssembly console (${formatMB(status.downloaded_bytes)} / ${formatMB(status.total_bytes)}).`;
      }
      if (status.stage === 'verifying') return 'Verifying the Beta WebAssembly console download…';
      if (status.stage === 'extracting') return 'Installing the Beta WebAssembly console…';
      return 'Preparing the Beta WebAssembly console download…';
    case 'error':
      return status.error ? `Beta WebAssembly console download failed: ${status.error}` : 'Beta WebAssembly console download failed.';
    default:
      return 'Try the new Beta WebAssembly console (downloads on first enable).';
  }
}

/** Single-line copy for the Settings switcher card. */
export function wasmSettingsCopy(status) {
  if (!status) return '';
  switch (status.state) {
    case 'ready':
      return 'Desktop interface compiled to WebAssembly, ready to open in this browser.';
    case 'update_available':
      return `Installed ${status.installed_version || 'previous'} bundle; update to ${status.version || 'latest'} to switch.`;
    case 'downloading':
      return wasmBannerCopy(status);
    case 'error':
      return wasmBannerCopy(status);
    default:
      return 'Desktop interface compiled to WebAssembly; downloads automatically on first enable.';
  }
}

/** Resolves the cookie Path above /console/ so subpath reverse proxies work. */
export function wasmRootCookiePath(baseURI = 'http://localhost/console/') {
  try {
    return new URL('../', baseURI).pathname || '/';
  } catch {
    return '/';
  }
}

/** Resolves ../wasm/ relative to the classic console's base URI. */
export function wasmConsoleUrl(baseURI = 'http://localhost/console/') {
  try {
    return new URL('../wasm/', baseURI).toString();
  } catch {
    return '/wasm/';
  }
}
