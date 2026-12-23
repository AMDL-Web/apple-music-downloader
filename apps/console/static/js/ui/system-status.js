// The status store (lib/status-store.js) bound to the API and the page: one
// read per status endpoint for the whole tab, shared by Overview, System,
// Settings, New download and the shell. All keys are push-invalidated via SSE
// state_invalidated beacons (and reconciled on SSE reconnect); views that
// display OS-external drift metrics (disk free space, DB health) attach a
// scoped drift-poll lease via useStatusPoll while mounted and visible.
// An entry is {data, error, at, okAt}: `error` set when the last read failed,
// `data` from the last read that succeeded (at okAt); undefined before the
// first answer.

import { useEffect, useRef, useState } from './preact.js';
import { getHealth, getSystem, getWrapperStatus, getAccounts, getLibrarySync, getHooks, getRules, getStats, getConfig, listLogs, listUpgrades } from '../api.js';
import { createStatusStore } from '../lib/status-store.js';
import { STATS_DAYS, createErrorLogsReader } from '../lib/sysdata.js';
import { eligibleCloudAccounts } from '../lib/cloud-library.js';

export { STATS_DAYS };

export function useCloudAccounts() {
  const { accounts } = useStatus(['accounts']);
  return eligibleCloudAccounts(accounts?.data);
}

// Per-account cloud job lists are scoped to an open dialog. Reconcile them
// even on a short reconnect that does not advance the feed epoch.
const reconnectListeners = new Set();
export function onStatusReconnect(fn) {
  reconnectListeners.add(fn);
  return () => reconnectListeners.delete(fn);
}

/** Backend state_invalidated domain name -> status-store key(s). */
export const DOMAIN_STATUS_KEYS = Object.freeze({
  accounts: ['accounts'],
  config: ['config'],
  wrapper: ['wrapper'],
  library_sync: ['librarySync'],
  hooks: ['hooks'],
  rules: ['rules'],
  stats: ['stats'],
  logs: ['logs'],
  system: ['system'],
  upgrades: ['upgrades'],
});

const ALL_STATUS_KEYS = ['health', 'system', 'wrapper', 'accounts', 'librarySync', 'hooks', 'rules', 'stats', 'logs', 'config', 'upgrades'];

// The error log of the last 24 hours: one read of it, then only what is
// newer (the cursor). Resets on reconnect or when the server sequence counter
// rolls back after a restart, and fences superseded reads against advancing
// the cursor.
const errorLogs = createErrorLogsReader(listLogs);
const readLogs = () => errorLogs.read();

const store = createStatusStore({
  fetchers: {
    health: getHealth,
    system: getSystem,
    wrapper: getWrapperStatus,
    accounts: getAccounts,
    librarySync: getLibrarySync,
    hooks: getHooks,
    rules: getRules,
    stats: () => getStats(STATS_DAYS),
    logs: readLogs,
    config: getConfig,
    upgrades: listUpgrades,
  },
  every: {},
  visible: () => document.visibilityState === 'visible',
});

window.addEventListener('focus', () => store.focus());
document.addEventListener('visibilitychange', () => {
  if (document.visibilityState === 'visible') store.focus();
});

/**
 * The entries of `keys`, re-rendering when one changes; the first frame
 * paints what the tab already read.
 */
export function useStatus(keys) {
  const id = keys.join(' ');
  const [, setTick] = useState(0);
  const out = {};
  for (const k of keys) out[k] = store.get(k);
  const shown = useRef(out);
  shown.current = out;
  useEffect(() => {
    const off = store.subscribe(keys, () => setTick((n) => n + 1));
    // An answer that landed between this render and the subscription.
    if (keys.some((k) => store.get(k) !== shown.current[k])) setTick((n) => n + 1);
    return off;
  }, [id]);
  return out;
}

/** Extra poll for an active operation, sharing the regular reader. */
export const pollStatus = (key) => store.poll(key);

/**
 * Attaches a scoped periodic drift-poll lease for OS-external metrics while
 * the calling view is mounted (and only while the tab is visible).
 */
export function useStatusPoll(keys, intervalMs) {
  const id = `${intervalMs}:${keys.join(' ')}`;
  useEffect(() => {
    if (!keys.length || !(intervalMs > 0)) return undefined;
    return store.lease(keys, intervalMs);
  }, [id]);
}
/** Reads `key` again now (a Retry or Refresh button). */
export const refreshStatus = (key) => store.refresh(key);
/** Reads `keys` again: now where shown, else on their next subscribe. */
export const invalidateStatus = (keys) => store.invalidate(keys);
/** Invalidates only keys currently holding an active drift-poll lease. */
export const invalidateIfPolled = (keys) => store.invalidateIfPolled(keys);
/** Maps backend state_invalidated domain names to status-store invalidations. */
export function invalidateDomains(domains) {
  const keys = [];
  for (const d of domains || []) {
    for (const k of DOMAIN_STATUS_KEYS[d] || []) {
      if (!keys.includes(k)) keys.push(k);
    }
  }
  if (keys.length > 0) store.invalidate(keys);
}
/**
 * Reconciles subscribed control-plane slices after any SSE reconnect or tab
 * unpause. Always resets the in-memory log cursor so a fast (<5 s) backend
 * restart cannot leave the reader stranded past the new process's sequences.
 */
export const invalidateAllStatus = () => {
  errorLogs.reset();
  store.invalidate(ALL_STATUS_KEYS);
  for (const refresh of reconnectListeners) refresh();
};
/** Stores an answer of the same GET read elsewhere. */
export const primeStatus = (key, data) => store.prime(key, data);
/** The feed came back after an outage (app.epoch went up); the server may have restarted, so the log cursor too. */
export const statusEpoch = () => {
  errorLogs.reset();
  store.bumpEpoch();
};
