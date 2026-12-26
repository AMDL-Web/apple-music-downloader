import test from 'node:test';
import assert from 'node:assert/strict';
import { DEFAULT_THEME, THEME_KEY, LEGACY_THEME_KEYS, THEMES, readThemePref, writeThemePref } from '../static/js/lib/prefs.js';

test('the blocking theme script reads the same key and the same explicit themes', async () => {
  const { readFile } = await import('node:fs/promises');
  const src = await readFile(new URL('../static/js/theme-boot.js', import.meta.url), 'utf8');
  assert.equal(THEME_KEY, 'amdl.theme');
  assert.ok(src.includes(`'${THEME_KEY}'`), 'theme-boot.js reads THEME_KEY');
  for (const legacy of LEGACY_THEME_KEYS) assert.ok(src.includes(`'${legacy}'`), `theme-boot.js falls back to ${legacy}`);
  for (const t of THEMES.filter((x) => x !== DEFAULT_THEME)) assert.ok(src.includes(`'${t}'`), `theme-boot.js applies ${t}`);
});

test('readThemePref and writeThemePref share amdl.theme across /console/ and /wasm/ with eager legacy migration', async () => {
  const { readFile } = await import('node:fs/promises');
  const makeStorage = (init = {}) => {
    const map = new Map(Object.entries(init));
    return {
      map,
      getItem: (k) => (map.has(k) ? map.get(k) : null),
      setItem: (k, v) => map.set(k, String(v)),
      removeItem: (k) => map.delete(k),
    };
  };

  // Reading from a legacy key immediately migrates to amdl.theme and removes retired keys.
  const fromWasm = makeStorage({ 'amdl:wasm:theme': 'dark' });
  assert.equal(readThemePref(fromWasm), 'dark');
  assert.equal(fromWasm.map.get('amdl.theme'), 'dark');
  assert.equal(fromWasm.map.has('amdl:wasm:theme'), false);

  // Conflicting legacy keys follow deterministic precedence (console before wasm) and converge immediately.
  const conflicting = makeStorage({ 'amdl.console.theme': 'light', 'amdl:wasm:theme': 'dark' });
  assert.equal(readThemePref(conflicting), 'light');
  assert.equal(conflicting.map.get('amdl.theme'), 'light');
  assert.equal(conflicting.map.has('amdl.console.theme'), false);
  assert.equal(conflicting.map.has('amdl:wasm:theme'), false);

  // Existing unified key wins over legacy keys without rewriting.
  const unified = makeStorage({ 'amdl.theme': 'system', 'amdl:wasm:theme': 'dark' });
  assert.equal(readThemePref(unified), 'system');
  assert.equal(unified.map.get('amdl.theme'), 'system');

  const st = makeStorage({ 'amdl.console.theme': 'light', 'amdl:wasm:theme': 'dark' });
  assert.equal(writeThemePref(st, 'dark'), true);
  assert.equal(st.map.get('amdl.theme'), 'dark');
  assert.equal(st.map.has('amdl.console.theme'), false);
  assert.equal(st.map.has('amdl:wasm:theme'), false);

  const bootSrc = await readFile(new URL('../static/js/theme-boot.js', import.meta.url), 'utf8');
  assert.match(bootSrc, /setItem\('amdl\.theme',\s*theme\)/, 'theme-boot.js eagerly migrates legacy theme to amdl.theme');
});
