// Display preference: the color theme (system/light/dark), stored per browser
// and shared between /console/ and /wasm/. Pure: the DOM and storage access live in app.js.

export const THEME_KEY = 'amdl.theme';
export const LEGACY_THEME_KEYS = ['amdl.console.theme', 'amdl:wasm:theme'];
export const THEMES = ['system', 'light', 'dark'];
export const DEFAULT_THEME = 'system';
export const LIBRARY_VISIBLE_KEY = 'amdl.libraryVisible';

/** Reads the last confirmed Apple Music library visibility for this origin. */
export function readLibraryVisiblePref(storage) {
  return readPref(storage, LIBRARY_VISIBLE_KEY, (v) => v === '1' || v === 'true');
}

/** Persists the confirmed Apple Music library visibility for this origin. */
export function writeLibraryVisiblePref(storage, visible) {
  return writePref(storage, LIBRARY_VISIBLE_KEY, visible ? '1' : '0');
}

/** A stored theme value, or the default when it is missing or unknown. */
export function normalizeTheme(value) {
  return THEMES.includes(value) ? value : DEFAULT_THEME;
}

/**
 * Reads the shared theme key, falling back to legacy /console/ and /wasm/ keys
 * (same precedence as Wasm) and eagerly migrating the first valid legacy value
 * into THEME_KEY so both web consoles converge immediately.
 */
export function readThemePref(storage) {
  if (!storage) return DEFAULT_THEME;
  try {
    const current = storage.getItem(THEME_KEY);
    if (THEMES.includes(current)) return current;
  } catch {
    return DEFAULT_THEME;
  }
  for (const key of LEGACY_THEME_KEYS) {
    try {
      const raw = storage.getItem(key);
      if (THEMES.includes(raw)) {
        writeThemePref(storage, raw);
        return raw;
      }
    } catch {
      return DEFAULT_THEME;
    }
  }
  return DEFAULT_THEME;
}

/** Writes the shared theme key and clears legacy keys so both web consoles stay in sync. */
export function writeThemePref(storage, value) {
  const norm = normalizeTheme(value);
  const ok = writePref(storage, THEME_KEY, norm);
  if (ok && storage && typeof storage.removeItem === 'function') {
    for (const key of LEGACY_THEME_KEYS) {
      try {
        storage.removeItem(key);
      } catch {
        // Best-effort cleanup of retired keys.
      }
    }
  }
  return ok;
}

/** Reads a preference through `normalize`; a throwing storage (private mode, blocked site data) yields the default. */
export function readPref(storage, key, normalize) {
  try {
    return normalize(storage ? storage.getItem(key) : null);
  } catch {
    return normalize(null);
  }
}

/** Writes a preference; returns false when storage refused it (the choice then lasts for this page view). */
export function writePref(storage, key, value) {
  try {
    if (!storage) return false;
    storage.setItem(key, value);
    return true;
  } catch {
    return false;
  }
}
