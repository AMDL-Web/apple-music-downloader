// Pure state helpers for the optional Beta WebAssembly console (/wasm/):
// version-locked banner dismissal, minimum viewport gating, status copy, and
// reverse-proxy-safe URL/cookie path resolution.

export const WASM_BANNER_DISMISSED_KEY = 'amdl.console.wasmBannerDismissedVersion';
export const WASM_SWITCH_CONFIRMED_KEY = 'amdl.console.wasmSwitchConfirmedVersion';
export const WASM_PREF_COOKIE = 'amdl_console';

// Desktop UI requires at least 820 DIP; only show the proactive banner on
// desktop-width viewports (mobile and narrow windows keep the classic console).
export const WASM_BANNER_MIN_WIDTH = 900;
export const WASM_BANNER_MEDIA_QUERY = `(min-width: ${WASM_BANNER_MIN_WIDTH}px)`;

// Minimum major versions of modern desktop browsers eligible for the proactive
// top banner (WebGL2 + WebAssembly streaming mature baseline).
export const WASM_MIN_BROWSER_VERSIONS = Object.freeze({
  chromium: 110,
  firefox: 115,
  safari: 16,
});

const MOBILE_UA_RE = /\b(?:Mobile|Android|iPhone|iPad|iPod|Tablet|Windows Phone|HarmonyOS|Mobi|CriOS|FxiOS|EdgiOS|OPiOS)\b/i;
const LEGACY_UA_RE = /\b(?:MSIE|Trident)\b|\bEdge\/\d/i;

export const WASM_ACTION_ROOMS = Object.freeze(['Downloading 100%', 'Enable & switch']);

/**
 * Reports whether the current browser identifies as a modern desktop browser
 * capable of running the WebGL2 + WebAssembly console smoothly.
 */
export function isModernDesktopBrowser(env = {}) {
  return wasmBrowserWarning(env) === null;
}

/**
 * Checks browser compatibility on switch/enable and returns a concise warning
 * message for unsupported, outdated, or mobile browsers (or null when ready).
 */
export function wasmBrowserWarning({
  userAgent = '',
  userAgentData = null,
  maxTouchPoints = 0,
  hasWebAssembly = true,
  hasWebGL2 = true,
} = {}) {
  if (!hasWebAssembly) {
    return 'This browser lacks required WebAssembly support; the Beta console may fail to load.';
  }
  if (!hasWebGL2) {
    return 'WebGL 2 is unavailable in this browser; graphics and animations may run slowly.';
  }

  const ua = typeof userAgent === 'string' ? userAgent : '';
  const isMobile =
    Boolean(userAgentData && userAgentData.mobile === true) ||
    MOBILE_UA_RE.test(ua) ||
    (/\bMacintosh\b/i.test(ua) && maxTouchPoints > 1);
  if (isMobile) {
    return 'The Beta WebAssembly console is designed for desktop browsers and may feel cramped or slow on mobile devices.';
  }

  const legacyWarning =
    'This browser appears outdated or unrecognized; for smooth animations we recommend Chrome 110+, Edge 110+, Firefox 115+, or Safari 16+.';

  if (!ua || LEGACY_UA_RE.test(ua)) return legacyWarning;

  if (userAgentData && Array.isArray(userAgentData.brands)) {
    for (const b of userAgentData.brands) {
      if (!b || typeof b.brand !== 'string') continue;
      if (/^(?:Chromium|Google Chrome|Microsoft Edge|Opera|Brave)$/i.test(b.brand)) {
        const major = parseInt(String(b.version || ''), 10);
        if (Number.isFinite(major)) {
          return major >= WASM_MIN_BROWSER_VERSIONS.chromium ? null : legacyWarning;
        }
      }
    }
  }

  const chromeMatch = ua.match(/\b(?:Chrome|Chromium|Edg)\/(\d+)/);
  if (chromeMatch) {
    return parseInt(chromeMatch[1], 10) >= WASM_MIN_BROWSER_VERSIONS.chromium ? null : legacyWarning;
  }

  const firefoxMatch = ua.match(/\bFirefox\/(\d+)/);
  if (firefoxMatch && !/\bSeamonkey\b/i.test(ua)) {
    return parseInt(firefoxMatch[1], 10) >= WASM_MIN_BROWSER_VERSIONS.firefox ? null : legacyWarning;
  }

  const safariMatch = ua.match(/\bVersion\/(\d+)(?:\.\d+)?\b.*\bSafari\//);
  if (safariMatch) {
    return parseInt(safariMatch[1], 10) >= WASM_MIN_BROWSER_VERSIONS.safari ? null : legacyWarning;
  }

  return legacyWarning;
}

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

/**
 * Reports whether the user has already confirmed switching to the Beta WASM
 * console in this browser for `currentVersion`.
 */
export function isWasmSwitchConfirmed(confirmedVersion, currentVersion) {
  return isWasmBannerDismissed(confirmedVersion, currentVersion);
}

/**
 * Dynamic, non-hardcoded download/transfer notice shown in the pre-switch
 * confirmation dialog. Uses the server-reported compressed `bundle_bytes` when
 * a bundle is already on disk, and avoids guessing sizes before download.
 */
export function wasmTransferNotice(status) {
  const bytes = status && Number.isFinite(status.bundle_bytes) && status.bundle_bytes > 0 ? status.bundle_bytes : 0;
  if (status && status.state === 'ready') {
    const size = bytes > 0 ? `a ${formatMB(bytes)}` : 'a larger';
    return `First load transfers ${size} WebAssembly bundle to this browser (cached afterward). You can switch back to the classic console anytime.`;
  }
  if (status && status.state === 'update_available') {
    return 'Downloads the updated WebAssembly bundle on the server and transfers it to this browser on first load (larger than classic, cached afterward).';
  }
  return 'Downloads the WebAssembly bundle on the server and transfers it to this browser on first load (larger than classic, cached afterward).';
}

/**
 * Builds the pre-switch confirmation dialog descriptor. Merges browser
 * compatibility guidance and the dynamic download/transfer notice into a single
 * dialog so users are never prompted twice.
 */
export function wasmSwitchDialog(status, browserWarning = null) {
  const transfer = wasmTransferNotice(status);
  if (browserWarning) {
    return {
      title: 'Browser compatibility notice',
      lines: [browserWarning, transfer],
      cancelLabel: 'Stay on classic',
      confirmLabel: 'Switch anyway',
      confirmFocus: false,
    };
  }
  let title = 'Enable the Beta WebAssembly console?';
  if (status && status.state === 'ready') {
    title = 'Switch to the Beta WebAssembly console?';
  } else if (status && status.state === 'update_available') {
    title = 'Update and switch to the Beta console?';
  }
  return {
    title,
    lines: [transfer],
    cancelLabel: 'Stay on classic',
    confirmLabel: wasmActionLabel(status),
    confirmFocus: true,
  };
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
