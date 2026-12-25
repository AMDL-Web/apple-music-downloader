// Whether a download or library sync has a local media-user-token to use.
// A remote decryption backend makes GET /wrapper/status report logged_in: true
// without supplying a personal media-user-token, so GET /accounts is consulted
// for a usable local Apple Music account. Pure.

const UNKNOWN = { known: false, present: false, key: '' };
const SIGNED_IN = { known: true, present: true, key: 'signed-in' };
const SIGNED_OUT = { known: true, present: false, key: 'signed-out' };

/** True when an active remote backend itself can make wrapper.logged_in true. */
export function remoteProvidesLogin(w) {
  const r = w && w.remote && typeof w.remote === 'object' ? w.remote : null;
  return Boolean(r && r.active && r.ready !== false && (!Array.isArray(r.regions) || r.regions.length > 0));
}

function usable(account) {
  return typeof account?.id === 'string' && account.id.trim() !== '' &&
    account.state !== 'missing' && account.enabled !== false &&
    !account.locked && !account.needs_login && !account.device_limit_reached;
}

export function localTokenState(status = {}) {
  return status && Object.hasOwn(status, 'accounts')
    ? tokenState(status.wrapper, status.accounts)
    : tokenState(status?.wrapper);
}

// A missing accounts argument denotes a wrapper-only status feed. On pages
// subscribed to both feeds the first /accounts response can still be pending.
export function tokenState(wrapper, accounts) {
  if (wrapper?.error?.status > 0 || (accounts?.error?.status > 0 && accounts.error.status !== 404)) return SIGNED_OUT;
  const list = accounts?.error?.status > 0 ? null : accounts?.data?.accounts;
  if (Array.isArray(list) && !list.some(usable)) return SIGNED_OUT;
  if (wrapper?.data === undefined && !wrapper?.error) return UNKNOWN;
  const data = wrapper?.data;
  if (!data || data.ready === false || data.logged_in !== true) return SIGNED_OUT;
  if (Array.isArray(list)) return SIGNED_IN;

  const remote = remoteProvidesLogin(data);
  if (arguments.length > 1 && accounts?.data === undefined && !accounts?.error &&
      (remote || data.regions?.length === 0)) return UNKNOWN;
  return remote ? SIGNED_OUT : SIGNED_IN;
}
