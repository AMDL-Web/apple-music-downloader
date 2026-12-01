// Read-only fact rows for the Settings sections: what GET /system reports that
// the API cannot change (built-in pool sizes, the three keys set only in
// config.yaml), and which saved config keys make the stores refetch. Pure.

import { count } from './format.js';

const num = (n) => (typeof n === 'number' && Number.isFinite(n) ? { text: count(n) } : null);
const str = (s, mono = false) => (typeof s === 'string' && s !== '' ? (mono ? { text: s, mono: true } : { text: s }) : null);

function ffmpeg(system) {
  const tool = Array.isArray(system.tools) ? system.tools.find((t) => t && t.name === 'ffmpeg') : null;
  if (!tool) return null;
  if (tool.available) return tool.path ? { text: tool.path, mono: true } : { text: 'Available' };
  return { text: 'Missing', role: system.simulate === true ? 'neutral' : 'danger' };
}

// { id, label, section, configKey?, chip: 'config' | 'builtin' | 'file' | 'managed', read(system) -> {text, mono?, role?} | null, title? }
export const FIXED_ROWS = [
  // Shown only while amdl runs the wrapper itself (managedWrapperRow); the
  // address is otherwise the wrapper.address field.
  { id: 'wrapper_address', label: 'Session service', section: 'account', configKey: 'wrapper.address', chip: 'managed', read: () => null },
  { id: 'decrypts', label: 'Decrypt slots', section: 'jobs', chip: 'builtin', title: 'One per CPU', read: (s) => num(s.pools && s.pools.decrypts) },
  { id: 'wrapper_requests', label: 'Session-service requests', section: 'jobs', chip: 'builtin', read: (s) => num(s.pools && s.pools.wrapper_requests) },
  { id: 'listen', label: 'Listen address', section: 'server', configKey: 'server.listen', chip: 'config', read: (s) => str(s.startup && s.startup.listen, true) },
  { id: 'database_path', label: 'Database', section: 'server', configKey: 'database.path', chip: 'config', read: (s) => str(s.startup && s.startup.database_path, true) },
  { id: 'ffmpeg', label: 'ffmpeg', section: 'server', configKey: 'tools.ffmpeg', chip: 'config', read: ffmpeg },
  { id: 'hooks_file', label: 'Hooks file', section: 'hooks', chip: 'file', read: () => ({ text: 'hooks.yaml', mono: true }) },
].map((row) => ({ ...row, read: (system) => (system && typeof system === 'object' ? row.read(system) : null) }));

/**
 * The session service row when amdl runs the wrapper itself (`managed` of
 * GET /wrapper/status): config.yaml does not set it then.
 */
function managedWrapperRow(row, system, managed) {
  const address = system && system.startup && system.startup.wrapper_address;
  const accel = typeof managed.accel === 'string' && managed.accel ? managed.accel : 'QEMU';
  // accel "native": the manager runs as a process of that machine, no QEMU.
  const text = accel === 'native' ? 'This machine, native' : `This machine, QEMU (${accel})`;
  return { ...row, chip: 'managed', title: address || undefined, value: { text } };
}

/**
 * The rows of one section, in table order, each with its `value`; rows whose
 * value is unknown are left out. While `pending` (no answer from GET /system
 * yet) every row comes with an empty value, so the rows hold their place.
 * `wrapper` is the GET /wrapper/status body, when known.
 */
export function factRows(section, system, pending = false, wrapper = null) {
  const out = [];
  for (const row of FIXED_ROWS) {
    if (row.section !== section) continue;
    if (row.id === 'wrapper_address') {
      if (!pending && wrapper && wrapper.managed) out.push(managedWrapperRow(row, system, wrapper.managed));
      continue;
    }
    const value = pending ? { text: '' } : row.read(system);
    if (value) out.push({ ...row, value });
  }
  return out;
}

/** The chip for a fact row: what fixes it and how to change it. */
export function chipOf(row) {
  if (row.chip === 'config') {
    return { label: 'config.yaml', icon: 'lock', title: `Set in configs/config.yaml (${row.configKey}); restart to change` };
  }
  if (row.chip === 'managed') return { label: 'Run by amdl', icon: '', title: 'amdl runs it, natively on macOS arm64, Linux x86_64 and Windows x86_64, or in a QEMU guest; amdl wrapper start, stop, update and switch manage it' };
  if (row.chip === 'builtin') return { label: 'Built in', icon: '', title: row.title || 'Fixed by the server' };
  return { label: 'At startup', icon: 'lock', title: 'Read at startup; restart to change' };
}

/** [config key prefix, status store keys to refetch] pairs; a prefix ending in "." matches a section. */
export const REFRESH_ON_SAVE = [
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
