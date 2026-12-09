// Messages for the wrapper account calls the Settings page makes (status,
// login, two-step code, logout), keyed by the API's error codes. Pure.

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
      return { message: step === 'code' ? 'Apple did not accept this code. Enter your password to start again.' : 'Apple did not accept this Apple ID and password.', detail: '' };
    case 'session_expired':
      return { message: 'This Apple ID session expired. Log in again to refresh it.', detail: '' };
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
      return { message: 'The remote wrapper rejected the configured access token.', detail: raw };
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
  if (status === 401) return wrapperErrorText({ status, code: 'authentication_failed' }, step);
  if (status === 404) return { message: step === 'code' ? 'This sign-in expired or already finished. Start again.' : 'Not found.', detail: raw };
  if (status === 409) return { message: 'This account is currently busy.', detail: raw };
  if (status === 502) return { message: 'The Apple Music request could not be completed.', detail: raw };
  if (status === 503) return { message: 'The Apple Music engine is not available.', detail: raw };
  if (status === 504) return { message: 'Apple Music did not answer in time. Try again.', detail: raw };
  return { message: raw || `The request failed with HTTP ${status}.`, detail: '' };
}
