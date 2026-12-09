// Read-only fact rows for the Settings sections: what GET /system reports that
// the API cannot change (built-in pool sizes, the two keys set only in
// config.yaml), and which saved config keys make the stores refetch. Pure.

import { count } from './format.js';

const num = (n) => (typeof n === 'number' && Number.isFinite(n) ? { text: count(n) } : null);
const str = (s, mono = false) => (typeof s === 'string' && s !== '' ? (mono ? { text: s, mono: true } : { text: s }) : null);

// { id, label, section, configKey?, chip: 'config' | 'builtin' | 'file', read(system) -> {text, mono?, role?} | null, title? }
export const FIXED_ROWS = [
  { id: 'listen', label: 'Listen address', section: 'server', configKey: 'server.listen', chip: 'config', read: (s) => str(s.startup && s.startup.listen, true) },
  { id: 'database_path', label: 'Database', section: 'server', configKey: 'database.path', chip: 'config', read: (s) => str(s.startup && s.startup.database_path, true) },
  { id: 'hooks_file', label: 'Command hooks', section: 'hooks', chip: 'file', read: () => ({ text: 'hooks.yaml', mono: true }) },
].map((row) => ({ ...row, read: (system) => (system && typeof system === 'object' ? row.read(system) : null) }));

/**
 * The rows of one section, in table order, each with its `value`; rows whose
 * value is unknown are left out. While `pending` (no answer from GET /system
 * yet) every row comes with an empty value, so the rows hold their place.
 */
export function factRows(section, system, pending = false) {
  const out = [];
  for (const row of FIXED_ROWS) {
    if (row.section !== section) continue;
    const value = pending ? { text: '' } : row.read(system);
    if (value) {
      const chip = row.chip === 'config' && !(system && system.startup && system.startup.config_path) ? 'startup' : row.chip;
      out.push({ ...row, chip, value });
    }
  }
  return out;
}

/** The chip for a fact row: what fixes it and how to change it. */
export function chipOf(row) {
  if (row.chip === 'config') {
    return { label: 'config.yaml', icon: 'lock', title: `Set in config.yaml (${row.configKey}); restart to change` };
  }
  if (row.chip === 'startup') {
    return { label: 'At startup', icon: 'lock', title: `Set at startup (${row.configKey}); restart to change` };
  }
  if (row.chip === 'builtin') return { label: 'Built in', icon: '', title: row.title || 'Fixed by the server' };
  return { label: 'At startup', icon: 'lock', title: 'Read at startup; restart to change' };
}

/** [config key prefix, status store keys to refetch] pairs; a prefix ending in "." matches a section. */
export const REFRESH_ON_SAVE = [
  ['wrapper.', ['wrapper', 'accounts']],
  ['simulate.', ['system']],
  ['library_sync.', ['librarySync']],
  ['catalog.motion_artwork_enabled', ['system']],
  ['catalog.default_storefront', ['system']],
  ['download.downloads_dir', ['system']],
  ['download.temp_dir', ['system']],
];

/** The store keys to refetch after saving these dotted config keys, de-duplicated in first-seen order. */
export function refreshKeys(changedKeys) {
  const out = [];
  for (const changed of changedKeys || []) {
    for (const [prefix, keys] of REFRESH_ON_SAVE) {
      if (changed !== prefix && !changed.startsWith(prefix)) continue;
      for (const k of keys) if (!out.includes(k)) out.push(k);
    }
  }
  return out;
}
