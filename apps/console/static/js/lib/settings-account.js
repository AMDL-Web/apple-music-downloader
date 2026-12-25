// Messages for the wrapper account calls the Settings page makes (status,
// login, two-step code, logout), keyed by the API's error codes. Pure.

import { remoteProvidesLogin } from './user-token.js';

/**
 * Whether a failed wrapper call means the session service itself cannot be
 * reached (as opposed to Apple refusing a login): the API's wrapper_unavailable
 * code, or a dial error in the text of a 502 from login or logout.
 * Returns null otherwise, else {address, detail}: the address read from the
 * dial error when there is one ('' when not), and the server's own text.
 */
export function wrapperUnreachable(err) {
  if (!err || !err.status) return null;
  const raw = err.message || '';
  if (err.code !== 'wrapper_unavailable' && !/dial tcp |invalid target address /.test(raw)) return null;
  const m = /dial tcp (\S+?):\s/.exec(raw) || /invalid target address (\S+?)[,:]?(?:\s|$)/.exec(raw);
  return { address: m ? m[1] : '', detail: raw };
}

/** The Account section's one line while the Apple Music engine cannot be reached. */
export function unreachableLine(u) {
  return `Apple Music engine unreachable${u.address ? ` at ${u.address}` : ''}.`;
}

/**
 * The plain-words sentence for an unreachable Apple Music engine. Raw backend
 * details appear only under "Details from the server".
 */
export function unreachableText(u) {
  return `The Apple Music engine ${u.address ? `at ${u.address} ` : ''}is not reachable.`;
}

function cleanLoginDetail(raw, redundantPrefixes = []) {
  let s = String(raw || '').trim();
  while (s) {
    const lower = s.toLowerCase();
    let trimmed = false;
    for (const p of redundantPrefixes) {
      const lp = p.toLowerCase();
      if (lower === lp) return '';
      if (lower.startsWith(`${lp}:`)) {
        s = s.slice(p.length + 1).trim();
        trimmed = true;
        break;
      }
    }
    if (!trimmed) break;
  }
  return s;
}

/**
 * Text for a failed account call (an ApiError). `step` is login, code (the
 * two-step code), logout or status. {message, detail}: detail is the
 * server's own text when it adds something.
 */
export function wrapperErrorText(err, step = 'login') {
  const raw = (err && err.message) || '';
  const status = err ? err.status : 0;
  const code = (err && err.code) || '';
  const down = wrapperUnreachable(err);
  if (down) return { message: unreachableText(down), detail: raw };
  if (status === 0) {
    return { message: code === 'timeout' ? 'The Apple Music request timed out. Try again.' : 'Cannot reach the server.', detail: '' };
  }
  switch (code) {
    case 'authentication_failed':
      return {
        message: step === 'code' ? 'Apple did not accept this code. Enter your password to start again.' : 'Apple did not accept this Apple ID and password.',
        detail: cleanLoginDetail(raw, ['authentication failed', 'amcore: authentication failed', 'amcore']),
      };
    case 'session_expired':
      return {
        message: 'This Apple ID session expired. Log in again to refresh it.',
        detail: cleanLoginDetail(raw, ['session expired', 'amcore: session expired', 'amcore']),
      };
    case 'reauth_required':
      return { message: 'Apple requires a fresh sign-in to view or unbind authorized devices.', detail: '' };
    case 'device_limit_reached':
      return { message: raw || "This Apple ID reached Apple's 10-device authorization limit (3058). Unbind an unused device to recover.", detail: '' };
    case 'already_logged_in':
      return { message: 'This account is already logged in.', detail: '' };
    case 'account_limit_reached':
      return { message: raw || 'The server holds the most accounts it can. Log one out first.', detail: '' };
    case 'login_pending':
      return { message: 'A login for this account is already in progress. Finish it, or wait for it to time out.', detail: '' };
    case 'login_not_found':
      return { message: 'This sign-in expired or already finished. Start again.', detail: '' };
    case 'account_not_found':
      return { message: 'This account is not signed in.', detail: '' };
    case 'wrapper_unauthorized':
      return { message: 'The remote decryption backend rejected the configured access token.', detail: '' };
    case 'upstream_timeout':
      return { message: 'Apple Music did not answer in time. Try again.', detail: raw };
    case 'upstream_error':
      return { message: 'The Apple Music request could not be completed.', detail: raw };
    case 'wrapper_unavailable':
      return { message: 'The Apple Music engine is not available.', detail: raw };
    case 'login_unsupported':
      return { message: 'This server does not support signing in here.', detail: '' };
    default:
      break;
  }
  if (status === 400) return { message: raw || 'The request was not valid.', detail: '' };
  if (status === 401) return wrapperErrorText({ status, code: 'authentication_failed', message: raw }, step);
  if (status === 404) return { message: step === 'code' ? 'This sign-in expired or already finished. Start again.' : 'Not found.', detail: raw };
  if (status === 409) return { message: 'This account is currently busy.', detail: raw };
  if (status === 502) return { message: 'The Apple Music request could not be completed.', detail: raw };
  if (status === 503) return { message: 'The Apple Music engine is not available.', detail: raw };
  if (status === 504) return { message: 'Apple Music did not answer in time. Try again.', detail: raw };
  return { message: raw || `The request failed with HTTP ${status}.`, detail: '' };
}

/**
 * Compact badge view for GET /api/v1/accounts/{id}/subscription, or null when
 * subscription state is unknown/unavailable.
 */
export function subscriptionBadgeView(sub) {
  if (!sub || typeof sub !== 'object') return null;
  const exp = sub.expires_at ? String(sub.expires_at).slice(0, 10) : '';
  if (sub.active === true || sub.state === 'active') {
    return {
      role: 'success',
      icon: 'circle-check',
      label: 'Subscribed',
      title: exp ? `Apple Music subscription active (renews/expires ${exp})` : 'Apple Music subscription active',
    };
  }
  if (sub.state === 'expired') {
    return {
      role: 'danger',
      icon: 'circle-x',
      label: 'Expired',
      title: exp ? `Apple Music subscription expired on ${exp}` : 'Apple Music subscription expired',
    };
  }
  if (sub.active === false || sub.state === 'inactive' || sub.state === 'none') {
    return {
      role: 'warning',
      icon: 'triangle-alert',
      label: 'No subscription',
      title: sub.reason || 'No active Apple Music subscription on this Apple ID',
    };
  }
  return null;
}

/** Whether a device-slots error requires a fresh Apple ID sign-in. */
export function isDeviceReauthError(err) {
  if (!err) return false;
  return err.code === 'reauth_required' || err.code === 'session_expired' || err.status === 401;
}

/** Display title for one Apple ID authorized device slot. */
export function deviceSlotTitle(slot) {
  if (!slot) return '';
  return (slot.device_name || '').trim() || (slot.product_name || '').trim() || slot.guid || '';
}

/** Concise one-line metadata for one Apple ID authorized device slot. */
export function deviceSlotMeta(slot) {
  if (!slot) return '';
  const title = deviceSlotTitle(slot);
  const parts = [];
  if (slot.product_name && slot.product_name.trim().toLowerCase() !== title.toLowerCase()) parts.push(slot.product_name.trim());
  if (slot.register_date) parts.push(slot.register_date);
  return parts.length ? parts.join(' · ') : slot.guid || '';
}

/** Whether the local engine can manage device slots for `account`, independent of remote backend state. */
export const canManageAccountDevices = (w, a) =>
  Boolean(w && w.ready !== false && w.login_supported !== false && a && a.id && a.id !== 'wrapper' && a.state === 'active' && !a.locked);

/** Whether wrapper.logged_in implies an unlisted local login rather than a ready remote backend. */
export const showUnlistedAccount = (w) =>
  Boolean(w && w.ready !== false && w.logged_in === true && w.login_supported !== false && !remoteProvidesLogin(w));

const REMOTE_AUTH_ERR = [
  [/\b(?:upstream status|http|status|code)\s*401\b|\((?:http\s*)?401\)|unauthori[sz]ed|wrapper_unauthorized|refused the api key|invalid (?:api )?(?:key|token)/, 'The remote decryption backend rejected the configured access token.', 'access token rejected'],
  [/\b(?:upstream status|http|status|code)\s*403\b|\((?:http\s*)?403\)|\bforbidden\b/, 'The remote decryption backend denied access (HTTP 403).', 'access denied (HTTP 403)'],
  [/\b(?:upstream status|http|status|code)\s*429\b|\((?:http\s*)?429\)|too many requests|rate limit/, 'The remote decryption backend rate-limited the status check (HTTP 429).', 'rate limited (HTTP 429)'],
];
const REMOTE_NET_ERR = [
  [/deadline exceeded|timed? ?out|no reply within/, 'The remote decryption backend did not answer in time.', 'timed out'],
  [/proxyconnect|\bproxy\b/, 'Could not connect to the remote decryption backend through the proxy.', 'proxy connection failed'],
  [/x509:|tls:|certificate/, 'TLS verification failed for the remote decryption backend.', 'TLS error'],
  [/no such host|lookup host|\bdns\b/, 'Could not resolve the remote decryption backend host.', 'host not found'],
  [/connection refused/, 'The remote decryption backend refused the connection.', 'connection refused'],
  [/connection reset|broken pipe|unexpected eof|\beof\b/, 'Connection to the remote decryption backend was dropped.', 'connection dropped'],
  [/network is unreachable|no route to host|dial tcp/, 'Could not reach the remote decryption backend.', 'unreachable'],
  [/invalid target address|invalid url|unsupported protocol scheme|missing protocol scheme/, 'The remote decryption backend address is not valid.', 'invalid address'],
  [/unexpected engine response|unexpected response|invalid character|malformed|non-json|unmarshal/, 'The remote decryption backend returned an unexpected response.', 'unexpected response'],
];

/** Sanitized remote backend error summary; never echoes URLs, hosts, IPs, or credentials. */
export function remoteErrorView(raw) {
  const s = String(raw || '').trim().toLowerCase()
    .replace(/\b(?:https?|socks5h?|ftp|wss?):\/\/[^\s"'<>]+/g, 'url')
    .replace(/\bdial\s+tcp\s+\S+/g, 'dial tcp')
    .replace(/\blookup\s+\S+/g, 'lookup host');
  for (const [re, note, detail] of REMOTE_AUTH_ERR) if (re.test(s)) return { note, detail };
  const m = /\b(?:upstream status|http|status|code)\s*([45]\d\d)\b/.exec(s) || /\((?:http\s*)?([45]\d\d)\)/.exec(s);
  if (m) {
    const c = Number(m[1]);
    const note = c === 404 || c === 405 || c === 501
      ? `The remote decryption backend does not support status checks (HTTP ${c}).`
      : `The remote decryption backend ${c >= 500 ? 'returned a server error' : 'rejected the request'} (HTTP ${c}).`;
    return { note, detail: `HTTP ${c}` };
  }
  for (const [re, note, detail] of REMOTE_NET_ERR) if (re.test(s)) return { note, detail };
  return { note: 'The remote decryption backend is unavailable.', detail: 'unavailable' };
}
