// Per-account answers of the multi-account API, folded back into the one-
// account shapes the console's views were written for. Pure.

import { keysToLabels } from './settings-draft.js';

/** "name · REGION", the region alone when the name is empty, else the name. */
export function accountLabel(a) {
  if (!a) return '';
  const region = typeof a.region === 'string' ? a.region.toUpperCase() : '';
  return [a.name, region].filter(Boolean).join(' · ');
}

/** The accounts of GET /accounts, [] when the answer is missing or not a list. */
export function accountList(body) {
  return body && Array.isArray(body.accounts) ? body.accounts : [];
}

/** Whether an account of GET /accounts has amdl copy its Apple Music library, what the Library page shows. */
export function appleLibraryOn(body) {
  return accountList(body).some((a) => a.enabled !== false && a.apple_library === true);
}

/**
 * The regions the logged-in accounts serve: {regions, fallback}. `regions`
 * are the distinct regions of the accounts not missing, lowercase;
 * `fallback` is the default account's (else the first's), the region an
 * empty storefront means.
 */
export function accountRegions(body) {
  const live = accountList(body).filter((a) => a && a.state !== 'missing' && a.enabled !== false && typeof a.region === 'string' && a.region);
  const regions = [...new Set(live.map((a) => a.region.toLowerCase()))];
  const def = live.find((a) => a.default) || live[0];
  return { regions, fallback: def ? def.region.toLowerCase() : '' };
}

/**
 * A row's region tag ("JP") for `storefront`, or '' while the accounts
 * serve one region or none, where every row is the same region and the tag
 * would say nothing. An empty storefront is the default account's region.
 */
export function regionTag(storefront, info) {
  if (!info || info.regions.length < 2) return '';
  return (storefront || info.fallback || '').toUpperCase();
}

/** All accounts returned by GET /apple-library/status, [] when missing. */
export function appleAccounts(status) {
  return status && Array.isArray(status.accounts) ? status.accounts.filter((a) => a && a.account_id) : [];
}

/**
 * The entry the single-account views read from GET /apple-library/status:
 * the default account's, else the first, else null.
 */
export function defaultAppleAccount(status) {
  const list = appleAccounts(status);
  return list.find((a) => a && a.enabled && a.default) || list.find((a) => a && a.enabled) || list.find((a) => a && a.default) || list[0] || null;
}

/**
 * The account selected from GET /apple-library/status: the entry matching
 * `accountId` when present, else defaultAppleAccount(status).
 */
export function selectAppleAccount(status, accountId = '') {
  const list = appleAccounts(status);
  if (accountId) {
    const hit = list.find((a) => a.account_id === accountId);
    if (hit) return hit;
  }
  return defaultAppleAccount(status);
}

/**
 * The entry a single-account view reads of GET /library-sync, summed over
 * its accounts: one account gives its own figures, several give the tracks
 * and albums added up, the latest check and the first error of the accounts
 * that are polling. `enabled` and `interval_minutes` stay the master switch
 * and the interval.
 */
export function flattenLibrarySync(sync) {
  if (!sync) return sync;
  const list = Array.isArray(sync.accounts) ? sync.accounts : [];
  const polling = list.filter((a) => a.enabled);
  const sum = (key, from = list) => from.reduce((n, a) => n + (Number(a[key]) || 0), 0);
  const stamps = polling.map((a) => Date.parse(a.last_poll_at)).filter((t) => !Number.isNaN(t));
  const failed = polling.find((a) => a.last_error);
  return {
    enabled: sync.enabled,
    interval_minutes: sync.interval_minutes,
    anchor_size: sum('anchor_size'),
    last_submitted: sum('last_submitted'),
    total_submitted: sum('total_submitted'),
    last_poll_at: stamps.length ? new Date(Math.max(...stamps)).toISOString() : undefined,
    last_error: failed ? failed.last_error : '',
  };
}

/**
 * Applies a PATCH /api/v1/accounts/{id} Account response onto the cached
 * GET /api/v1/accounts body so the UI updates immediately without flicker.
 */
export function applyAccountPatch(body, updated) {
  if (!body || !Array.isArray(body.accounts) || !updated || !updated.id) return body;
  const idx = body.accounts.findIndex((a) => a && a.id === updated.id);
  if (idx < 0) return body;
  const merged = { ...body.accounts[idx], ...updated };
  const next = body.accounts.map((a, i) =>
    i === idx ? merged : updated.default === true && a ? { ...a, default: false } : a,
  );
  if (typeof updated.position === 'number' && Number.isInteger(updated.position)) {
    const targetIdx = Math.max(0, Math.min(next.length - 1, updated.position));
    if (targetIdx !== idx) {
      const [item] = next.splice(idx, 1);
      next.splice(targetIdx, 0, item);
    }
  }
  return { ...body, accounts: next };
}

/**
 * Per-account automatic download status, joined with GET /api/v1/accounts when
 * available so the toggle reflects Account.library_sync while monitoring state
 * separately reports disabled accounts. Until /accounts confirms an account is
 * enabled, its row stays read-only (`editable: false`) so a disabled account
 * cannot be toggled during the window before /accounts arrives.
 */
export function librarySyncLines(sync, accountsBody = null) {
  const list = sync && Array.isArray(sync.accounts) ? sync.accounts : [];
  const accountsKnown = Boolean(accountsBody && Array.isArray(accountsBody.accounts));
  const byId = new Map(accountList(accountsBody).map((a) => [a.id, a]));
  return list.map((a) => {
    const acc = byId.get(a.account_id) || null;
    const accountKnown = accountsKnown && acc !== null;
    const accountEnabled = accountKnown ? acc.enabled !== false : false;
    const editable = accountKnown && accountEnabled;
    const enabled = acc ? acc.library_sync === true : Boolean(a.enabled);
    const active = Boolean(a.enabled) && (accountKnown ? accountEnabled : true);
    const prefix = accountLabel(a) || a.account_id;
    let text;
    if (accountKnown && !accountEnabled) text = enabled ? 'account disabled · monitoring paused' : 'account disabled';
    else if (!enabled) text = 'off';
    else if (a.last_error) text = keysToLabels(a.last_error);
    else text = [a.anchor_size > 0 ? `${a.anchor_size} tracks seen` : 'not anchored yet', a.total_submitted > 0 ? `${a.total_submitted} albums since start` : ''].filter(Boolean).join(' · ');
    return {
      id: a.account_id,
      label: prefix,
      enabled,
      accountEnabled,
      accountKnown,
      editable,
      active,
      text,
      role: active && a.last_error ? 'danger' : undefined,
    };
  });
}
