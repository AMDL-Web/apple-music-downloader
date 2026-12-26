// Settings > Account, below its status head: the logged-in accounts with
// Log out, the native Apple ID login form with its two-step verification step,
// and the manual media-user-token form. While the account backend cannot be
// reached, only the token form is shown below the status head.

import { html, useState, useEffect, useRef } from '../ui/preact.js';
import { useMountedRef } from '../ui/hooks.js';
import {
  loginWrapper,
  submitWrapperTwoStep,
  logoutWrapper,
  setAccountToken,
  clearAccountToken,
  getAccountToken,
  getAccountSubscription,
  listAccountDevices,
  removeAccountDevice,
  updateAccount,
} from '../api.js';
import {
  wrapperErrorText,
  wrapperUnreachable,
  subscriptionBadgeView,
  isDeviceReauthError,
  deviceSlotTitle,
  deviceSlotMeta,
  canManageAccountDevices,
  showUnlistedAccount,
} from '../lib/settings-account.js';
import { useApp, Button, Notice, Badge, Chip, SkeletonRows } from '../ui/components.js';
import { ConfirmDialog, Dialog } from '../ui/dialogs.js';
import { useStatus, refreshStatus, invalidateStatus, primeStatus } from '../ui/system-status.js';
import { accountLabel, accountList, applyAccountPatch } from '../lib/accounts.js';

/** The badge of an account whose Apple session stopped working: log it in again below. */
const NEEDS_LOGIN = { role: 'warning', icon: 'triangle-alert', label: 'Session expired', title: 'Its Apple session stopped working. Log in again with this Apple ID or unbind an unused device.' };

/** The badge of an account that hit Apple's 10-device slot limit (3058). */
const DEVICE_LIMIT = { role: 'warning', icon: 'triangle-alert', label: 'Device limit (3058)', title: 'Reached Apple\'s 10-device authorization limit (3058). Unbind an unused device to recover.' };

/** A failed wrapper call as a notice: the message, then the server's text in mono. */
function WrapperError({ error, step, role = 'danger' }) {
  if (!error) return null;
  const t = wrapperErrorText(error, step);
  return html`<${Notice} role=${role} icon=${role === 'danger' ? 'circle-x' : 'triangle-alert'}>
    <span class="account-error-msg">${t.message}</span>
    ${t.detail ? html`<details class="account-error-details"><summary>Details from the server</summary><span class="mono small wrap-any account-error-detail">${t.detail}</span></details>` : null}
  </${Notice}>`;
}

export function AccountPanel() {
  const app = useApp();
  const live = useMountedRef();
  const { wrapper: res, accounts: accountsRes } = useStatus(['wrapper', 'accounts']);
  // The account list follows a login or logout a moment later (the backend
  // discovers the wrapper's accounts after it).
  const reload = () => {
    refreshStatus('wrapper');
    refreshStatus('accounts');
    invalidateStatus(['librarySync']);
    setTimeout(() => refreshStatus('accounts'), 1500);
  };
  // Login needs the session service; say why it cannot be used instead of failing late.
  const down = res && res.error && res.error.code !== 'wrapper_unauthorized' ? wrapperUnreachable(res.error) : null;
  // null: no dialog; '': ask for the Apple ID; else the account to log out.
  const [logout, setLogout] = useState(null);
  // Active account whose authorized device slots modal is open, or null.
  const [devicesAccount, setDevicesAccount] = useState(null);
  // Unified per-account write lock (account id -> {kind, enabled?, library_sync?})
  // so Set default, Disable/Enable, and Auto-download cannot race each other.
  const [rowOps, setRowOps] = useState({});
  const rowOpsRef = useRef({});
  const setOp = (id, op) => {
    const next = { ...rowOpsRef.current };
    if (op) next[id] = op;
    else delete next[id];
    rowOpsRef.current = next;
    if (live.current) setRowOps(next);
  };
  // Apple ID prefilled into LoginForm when re-authenticating from the devices modal.
  const [prefillUser, setPrefillUser] = useState('');
  const [prefillSeq, setPrefillSeq] = useState(0);
  // Cached subscription probes keyed by account id.
  const [subs, setSubs] = useState({});
  const probedSubs = useRef(new Set());

  // The section head says the service is unreachable, its note the error in
  // a line with the server's own words as its tooltip; the body has nothing
  // more to add but the token form, which works without the wrapper.
  const w = res && !res.error && !down ? res.data : null;
  const accounts = accountsRes && !accountsRes.error ? accountList(accountsRes.data) : [];
  const activeKey = accounts
    .filter((a) => canManageAccountDevices(w, a) && a.enabled !== false && !a.needs_login)
    .map((a) => a.id)
    .join(',');

  useEffect(() => {
    if (!activeKey) return undefined;
    let live = true;
    const ids = activeKey.split(',').filter(Boolean);
    for (const id of ids) {
      if (probedSubs.current.has(id)) continue;
      probedSubs.current.add(id);
      getAccountSubscription(id).then(
        (data) => live && setSubs((prev) => ({ ...prev, [id]: data })),
        () => {},
      );
    }
    return () => {
      live = false;
    };
  }, [activeKey]);

  const activeDevicesAccount = devicesAccount
    ? accounts.find((a) => a.id === devicesAccount.id && canManageAccountDevices(w, a)) || null
    : null;
  useEffect(() => {
    if (devicesAccount && !activeDevicesAccount) setDevicesAccount(null);
  }, [devicesAccount, activeDevicesAccount]);

  if (down) return html`<div class="account"><${TokenForm} accounts=${accounts} ready=${!!accountsRes && !accountsRes.error} /></div>`;

  const showUnlisted = showUnlistedAccount(w);

  const hasDefaultOp = () => Object.values(rowOpsRef.current).some((op) => op.kind === 'default');
  const applyUpdatedAccount = (updated) => {
    if (accountsRes && !accountsRes.error && accountsRes.data && updated && updated.id) {
      primeStatus('accounts', applyAccountPatch(accountsRes.data, updated));
    }
  };

  const toggleEnabled = async (a, next) => {
    if (rowOpsRef.current[a.id] || hasDefaultOp()) return;
    setOp(a.id, { kind: 'enabled', enabled: next });
    try {
      const updated = await updateAccount(a.id, { enabled: next });
      applyUpdatedAccount(updated);
      await Promise.all([refreshStatus('accounts'), refreshStatus('wrapper'), refreshStatus('librarySync')]).catch(() => {});
    } catch (error) {
      if (live.current) app.toast({ message: `Couldn't update account: ${(error && error.message) || 'the request failed'}`, role: 'danger' });
      await refreshStatus('accounts').catch(() => {});
    } finally {
      setOp(a.id, null);
    }
  };

  const toggleLibrarySync = async (a, next) => {
    if (rowOpsRef.current[a.id] || hasDefaultOp() || a.enabled === false) return;
    setOp(a.id, { kind: 'sync', library_sync: next });
    try {
      const updated = await updateAccount(a.id, { library_sync: next });
      applyUpdatedAccount(updated);
      await Promise.all([refreshStatus('accounts'), refreshStatus('librarySync')]).catch(() => {});
    } catch (error) {
      if (live.current) app.toast({ message: `Couldn't update automatic downloads: ${(error && error.message) || 'the request failed'}`, role: 'danger' });
      await refreshStatus('accounts').catch(() => {});
    } finally {
      setOp(a.id, null);
    }
  };

  const setDefaultAccount = async (a) => {
    if (Object.keys(rowOpsRef.current).length > 0 || a.enabled === false) return;
    setOp(a.id, { kind: 'default' });
    try {
      const updated = await updateAccount(a.id, { position: 0 });
      applyUpdatedAccount(updated);
      await Promise.all([refreshStatus('accounts'), refreshStatus('wrapper'), refreshStatus('librarySync')]).catch(() => {});
      if (live.current) {
        if (updated && updated.default === true) {
          app.toast({ message: `Set ${accountLabel(updated) || accountLabel(a) || a.id} as default account`, role: 'success' });
        } else {
          app.toast({ message: `${accountLabel(a) || a.id} could not be set as default account`, role: 'warning' });
        }
      }
    } catch (error) {
      if (live.current) app.toast({ message: `Couldn't update default account: ${(error && error.message) || 'the request failed'}`, role: 'danger' });
      await refreshStatus('accounts').catch(() => {});
    } finally {
      setOp(a.id, null);
    }
  };

  const anyOpBusy = Object.keys(rowOps).length > 0;
  const anyDefaultBusy = Object.values(rowOps).some((op) => op.kind === 'default');

  return html`<div class="account">
    ${res && res.error
      ? html`<section class="account-block" aria-label="Apple Music accounts"><${WrapperError} error=${res.error} step="status" role="warning" /></section>`
      : null}
    ${w && (accounts.length || showUnlisted)
      ? html`<section class="account-block" aria-labelledby="account-list-title">
          <div class="account-block-head">
            <h3 class="section-title" id="account-list-title">Logged-in accounts</h3>
          </div>
          ${accounts.length
            ? html`<ul class="account-rows">
                ${accounts.map((a) => {
                  const op = rowOps[a.id];
                  const rowBusy = Boolean(op);
                  const enabled = op && op.enabled !== undefined ? op.enabled : a.enabled !== false;
                  const syncOn = op && op.library_sync !== undefined ? op.library_sync : a.library_sync === true;
                  const canManage = canManageAccountDevices(w, a);
                  const subBadge = canManage && enabled && !a.needs_login ? subscriptionBadgeView(subs[a.id]) : null;
                  return html`<li key=${a.id} class=${enabled ? 'account-row' : 'account-row is-disabled'} data-account=${a.id}>
                    <span class="account-name mono">${accountLabel(a) || a.id}</span>
                    ${accounts.length > 1 && a.default ? html`<${Chip}>Default</${Chip}>` : null}
                    ${!enabled ? html`<${Chip}>Disabled</${Chip}>` : null}
                    ${subBadge ? html`<${Badge} view=${subBadge} />` : null}
                    ${enabled && a.device_limit_reached ? html`<${Badge} view=${DEVICE_LIMIT} />` : null}
                    ${enabled && a.needs_login ? html`<${Badge} view=${NEEDS_LOGIN} />` : null}
                    <span class="account-row-actions">
                      ${accounts.length > 1 && !a.default
                        ? html`<${Button}
                            variant="ghost"
                            size="sm"
                            className="account-set-default"
                            disabled=${anyOpBusy || !enabled}
                            title="Use as the default account for catalog lookups and library"
                            onClick=${() => setDefaultAccount(a)}
                          >Set default</${Button}>`
                        : null}
                      <${Button}
                        variant="ghost"
                        size="sm"
                        icon=${syncOn ? 'circle-check' : 'circle-minus'}
                        className="account-sync-toggle"
                        aria-pressed=${String(syncOn)}
                        disabled=${rowBusy || anyDefaultBusy || !enabled}
                        title="Automatically download new albums added to this account’s Apple Music library"
                        onClick=${() => toggleLibrarySync(a, !syncOn)}
                      >Auto-download</${Button}>
                      <${Button}
                        variant="ghost"
                        size="sm"
                        room=${['Disable', 'Enable']}
                        disabled=${rowBusy || anyDefaultBusy}
                        title="Pause or resume this account across downloads, load balancing, and library sync"
                        onClick=${() => toggleEnabled(a, !enabled)}
                      >${enabled ? 'Disable' : 'Enable'}</${Button}>
                      ${canManage
                        ? html`<${Button}
                            variant=${a.device_limit_reached ? 'secondary' : 'ghost'}
                            size="sm"
                            className="account-devices"
                            onClick=${() => setDevicesAccount(a)}
                          >Devices</${Button}>`
                        : null}
                      <${Button} variant="secondary" size="sm" className="account-logout" onClick=${() => setLogout(a.name || '')}>Log out</${Button}>
                    </span>
                  </li>`;
                })}
              </ul>`
            : showUnlisted
              ? html`<p class="small">An account is logged in.</p>
                  <div class="form-actions">
                    <${Button} variant="secondary" size="sm" className="account-logout" onClick=${() => setLogout('')}>Log out…</${Button}>
                  </div>`
              : null}
        </section>`
      : null}
    ${w && w.login_supported !== false
      ? html`<${LoginForm} key=${prefillSeq} onDone=${reload} again=${accounts.length > 0 || showUnlisted} prefillUser=${prefillUser} prefillSeq=${prefillSeq} />`
      : null}
    <${TokenForm} accounts=${accounts} ready=${!!accountsRes && !accountsRes.error} />
    ${activeDevicesAccount
      ? html`<${DevicesDialog}
          key=${activeDevicesAccount.id}
          account=${activeDevicesAccount}
          onClose=${() => setDevicesAccount(null)}
          onChanged=${reload}
          onReauth=${(appleId) => {
            setDevicesAccount(null);
            setPrefillUser(appleId || '');
            setPrefillSeq((n) => n + 1);
          }}
        />`
      : null}
    ${logout !== null
      ? html`<${LogoutDialog}
          account=${logout}
          onClose=${() => setLogout(null)}
          onDone=${() => {
            setLogout(null);
            reload();
          }}
        />`
      : null}
  </div>`;
}

/** Authorized device slots modal (10 max) for unbinding unused devices on 3058. */
function DevicesDialog({ account, onClose, onChanged, onReauth }) {
  const app = useApp();
  const [state, setState] = useState({ loading: true, data: null, error: null });
  const [removing, setRemoving] = useState('');
  const live = useMountedRef();
  const loadCtrl = useRef(null);
  const label = accountLabel(account) || account.id;

  const load = async () => {
    loadCtrl.current?.abort();
    const ctrl = new AbortController();
    loadCtrl.current = ctrl;
    setState((s) => ({ ...s, loading: true, error: null }));
    try {
      const data = await listAccountDevices(account.id, { signal: ctrl.signal });
      if (ctrl.signal.aborted) return;
      setState({ loading: false, data, error: null });
    } catch (error) {
      if (ctrl.signal.aborted) return;
      setState((s) => ({ ...s, loading: false, error }));
    }
  };

  useEffect(() => {
    load();
    return () => {
      loadCtrl.current?.abort();
    };
  }, [account.id]);

  const unbind = async (slot) => {
    if (removing) return;
    setRemoving(slot.guid);
    setState((s) => (s.error ? { ...s, error: null } : s));
    try {
      await removeAccountDevice(account.id, slot.guid);
      if (!live.current) return;
      app.toast({ message: `Unbound ${deviceSlotTitle(slot)}`, role: 'success' });
      onChanged();
      await load();
    } catch (error) {
      if (live.current) setState((s) => ({ ...s, error }));
    } finally {
      if (live.current) setRemoving('');
    }
  };

  const reauth = isDeviceReauthError(state.error);
  const slots = state.data && Array.isArray(state.data.slots) ? state.data.slots : [];

  return html`<${Dialog}
    name="account-devices"
    className="sheet devices-dialog"
    labelledBy="devices-dialog-title"
    onClose=${removing ? undefined : onClose}
  >
    <div class="devices-dialog-head">
      <div>
        <h2 id="devices-dialog-title" class="card-title devices-dialog-title">Authorized devices</h2>
        <p class="devices-dialog-sub">
          <span class="mono">${label}</span>
          ${state.data ? ` · ${state.data.total} of ${state.data.limit} slots used` : ''}
        </p>
      </div>
      <${Button} variant="ghost" size="sm" icon="x" aria-label="Close authorized devices" disabled=${Boolean(removing)} onClick=${onClose} />
    </div>

    ${state.error ? html`<${WrapperError} error=${state.error} step="devices" role=${reauth ? 'warning' : 'danger'} />` : null}

    <div class="devices-dialog-body">
      ${state.loading && !state.data
        ? html`<${SkeletonRows} n=${4} kind="line" />`
        : state.data && slots.length === 0
          ? html`<p class="small">No authorized devices are listed for this Apple ID.</p>`
          : state.data
            ? html`<ul class="device-list" aria-label="Authorized devices">
                ${slots.map((slot) => {
                  const title = deviceSlotTitle(slot);
                  const meta = deviceSlotMeta(slot);
                  const busy = removing === slot.guid;
                  return html`<li key=${slot.guid} class="device-row">
                    <div class="device-row-main">
                      <div class="device-row-title-line">
                        <span class="device-row-title">${title}</span>
                        ${slot.is_current_device ? html`<${Chip}>This device</${Chip}>` : null}
                        ${!slot.removable
                          ? html`<${Chip} title="Apple locks newly associated devices for 90 days before unbinding">Locked${slot.days_remaining ? ` · ${slot.days_remaining}` : ''}</${Chip}>`
                          : null}
                      </div>
                      <span class="device-row-meta">${meta}</span>
                    </div>
                    ${slot.removable
                      ? html`<${Button}
                          variant="secondary"
                          size="sm"
                          room=${['Unbind', 'Unbinding…']}
                          disabled=${Boolean(removing)}
                          onClick=${() => unbind(slot)}
                        >${busy ? 'Unbinding…' : 'Unbind'}</${Button}>`
                      : null}
                  </li>`;
                })}
              </ul>`
            : null}
    </div>

    <div class="devices-dialog-foot">
      ${reauth
        ? html`<${Button} variant="primary" onClick=${() => onReauth(account.name || '')}>Log in again</${Button}>`
        : null}
      <${Button}
        variant="secondary"
        room=${['Refresh', 'Refreshing…']}
        disabled=${state.loading || Boolean(removing)}
        onClick=${load}
      >${state.loading ? 'Refreshing…' : 'Refresh'}</${Button}>
      <${Button} variant=${reauth ? 'secondary' : 'primary'} disabled=${Boolean(removing)} onClick=${onClose}>Close</${Button}>
    </div>
  </${Dialog}>`;
}

/** Log out `account`, or the Apple ID typed in when `account` is '' (no wrapper lists its accounts). */
function LogoutDialog({ account, onClose, onDone }) {
  const app = useApp();
  const [name, setName] = useState(account);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);
  const live = useMountedRef();
  const [missing, setMissing] = useState(false);
  const asked = account === '';
  const target = name.trim();
  const confirm = async () => {
    if (busy) return;
    if (!target) {
      setMissing(true);
      return;
    }
    setBusy(true);
    setError(null);
    try {
      await logoutWrapper(target);
      if (!live.current) {
        refreshStatus('accounts');
        refreshStatus('wrapper');
        return;
      }
      app.toast({ message: `Logged out ${target}`, role: 'success' });
      onDone();
    } catch (e) {
      if (!live.current) return;
      setError(e);
      setBusy(false);
    }
  };
  return html`<${ConfirmDialog}
    title=${asked ? 'Log out of an account?' : 'Log out of this account?'}
    confirmLabel=${error ? 'Try again' : 'Log out'}
    busyLabel="Logging out…"
    danger
    busy=${busy}
    onConfirm=${confirm}
    onCancel=${onClose}
  >
    ${asked
      ? html`<p>Enter the Apple ID to log out; downloads stop until an account signs in.</p>
          <div class="form-row">
            <label class="field-label" for="logout-user">Apple ID</label>
            <input
              id="logout-user"
              class="field-input"
              type="text"
              name="username"
              inputmode="email"
              autocomplete="username"
              autocapitalize="off"
              spellcheck=${false}
              aria-invalid=${missing && !target ? 'true' : undefined}
              data-autofocus
              value=${name}
              onInput=${(e) => {
                setName(e.currentTarget.value);
                setMissing(false);
              }}
              onKeyDown=${(e) => {
                if (e.key === 'Enter' && !busy) confirm();
              }}
            />
            ${missing && !target ? html`<p class="field-help" role="alert">Enter the Apple ID to log out.</p>` : null}
          </div>`
      : html`<p>Signs out <span class="mono">${account}</span>; downloads stop until an account signs in.</p>`}
    <${WrapperError} error=${error} step="logout" />
  </${ConfirmDialog}>`;
}

/**
 * Native Apple ID sign-in form with optional six-digit two-step verification.
 */
function LoginForm({ onDone, again, prefillUser = '', prefillSeq = 0 }) {
  const app = useApp();
  const [step, setStep] = useState('credentials');
  const [username, setUsername] = useState(prefillUser);
  const [password, setPassword] = useState('');
  const [code, setCode] = useState('');
  const [loginId, setLoginId] = useState('');
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState(null);
  const [shown, setShown] = useState(false);
  const [shortCode, setShortCode] = useState(false);
  const live = useMountedRef();
  const passRef = useRef(null);

  useEffect(() => {
    if (!prefillSeq) return;
    if (passRef.current) {
      passRef.current.scrollIntoView({ block: 'center', behavior: 'smooth' });
      passRef.current.focus();
    }
  }, [prefillSeq, prefillUser]);

  const reset = () => {
    setShown(false);
    setStep('credentials');
    setPassword('');
    setCode('');
    setShortCode(false);
    setLoginId('');
    setFailure(null);
  };
  const succeeded = () => {
    app.toast({ message: `Logged in ${username.trim()}`, role: 'success' });
    reset();
    setUsername('');
    onDone();
  };

  const submitCredentials = async (e) => {
    e.preventDefault();
    if (busy) return;
    setBusy(true);
    setFailure(null);
    try {
      const res = await loginWrapper({ username: username.trim(), password });
      if (!live.current) return;
      if (res && res.status === 'needs_2fa' && res.login_id) {
        setLoginId(res.login_id);
        setStep('code');
      } else succeeded();
    } catch (err) {
      if (!live.current) return;
      if (err.status === 401) setPassword('');
      setFailure({ error: err, step: 'login' });
    } finally {
      if (live.current) setBusy(false);
    }
  };

  const submitCode = async (e) => {
    e.preventDefault();
    if (busy) return;
    // A code that is not six digits never reaches Apple, and the sign-in waits on.
    if (!/^[0-9]{6}$/.test(code)) {
      setShortCode(true);
      return;
    }
    setBusy(true);
    setFailure(null);
    try {
      await submitWrapperTwoStep(loginId, code);
      if (live.current) succeeded();
    } catch (err) {
      if (!live.current) return;
      // The backend ends the sign-in on any failed attempt except a code it
      // refuses to pass on (400) or a second submit while one is being
      // verified (409), so otherwise start over from the password.
      if (err.status === 400 || err.status === 409) setFailure({ error: err, step: 'code' });
      else {
        reset();
        setFailure({ error: err, step: 'code' });
      }
    } finally {
      if (live.current) setBusy(false);
    }
  };

  if (step === 'code') {
    return html`<form class="account-block login-form" data-step="code" aria-labelledby="login-title" onSubmit=${submitCode}>
      <h3 class="section-title" id="login-title">Two-step verification</h3>
      <p class="small">Apple sent a code to the trusted devices of <span class="mono">${username.trim()}</span>. Enter it to finish logging in.</p>
      <div class="form-row">
        <label class="field-label" for="login-code">Verification code</label>
        <input
          id="login-code"
          class="field-input mono login-code"
          type="text"
          inputmode="numeric"
          autocomplete="one-time-code"
          spellcheck=${false}
          required
          aria-invalid=${shortCode ? 'true' : undefined}
          aria-describedby=${shortCode ? 'login-code-error' : undefined}
          data-autofocus
          value=${code}
          onInput=${(e) => {
            setCode(e.currentTarget.value.replace(/\D/g, '').slice(0, 6));
            setShortCode(false);
          }}
        />
        ${shortCode ? html`<p class="field-error" id="login-code-error" role="alert">Enter the six-digit code.</p>` : null}
      </div>
      <${WrapperError} error=${failure && failure.error} step="code" />
      <div class="form-actions">
        <${Button} type="submit" variant="primary" room=${busy ? 'Verify' : 'Verifying…'} aria-disabled=${busy ? 'true' : undefined}>${busy ? 'Verifying…' : 'Verify'}</${Button}>
        <${Button} variant="ghost" onClick=${reset} disabled=${busy}>Start over</${Button}>
      </div>
    </form>`;
  }

  return html`<form class="account-block login-form" data-step="credentials" aria-labelledby="login-title" onSubmit=${submitCredentials}>
    <h3 class="section-title" id="login-title">${!again ? 'Log in' : 'Log in another account'}</h3>
    <div class="form-row">
      <label class="field-label" for="login-user">Apple ID</label>
      <input
        id="login-user"
        class="field-input"
        type="text"
        name="username"
        inputmode="email"
        autocomplete="username"
        autocapitalize="off"
        spellcheck=${false}
        required
        value=${username}
        onInput=${(e) => setUsername(e.currentTarget.value)}
      />
    </div>
    <div class="form-row">
      <label class="field-label" for="login-pass">Password</label>
      <span class="field-secret">
        <input
          id="login-pass"
          ref=${passRef}
          class="field-input"
          type=${shown ? 'text' : 'password'}
          name="password"
          autocomplete="current-password"
          autocapitalize="off"
          spellcheck=${false}
          required
          value=${password}
          onInput=${(e) => setPassword(e.currentTarget.value)}
        />
        <${Button}
          variant="ghost"
          size="sm"
          icon=${shown ? 'eye-off' : 'eye'}
          className="field-secret-toggle"
          aria-label=${shown ? 'Hide the password' : 'Show the password'}
          aria-pressed=${String(shown)}
          aria-controls="login-pass"
          onClick=${() => setShown((v) => !v)}
        />
      </span>
    </div>
    <${WrapperError} error=${failure && failure.error} step=${failure ? failure.step : 'login'} />
    <div class="form-actions">
      <${Button}
        type="submit"
        variant="primary"
        icon="key"
        room=${busy ? 'Log in' : 'Logging in…'}
        aria-disabled=${busy ? 'true' : undefined}
      >${busy ? 'Logging in…' : 'Log in'}</${Button}>
    </div>
  </form>`;
}

const TOKEN_SOURCE = { wrapper: 'from Apple ID sign-in', manual: 'given here', none: 'none' };

/**
 * A media-user-token given by hand, per account: for a wrapper that has none
 * (fallback) or in place of the one it gives (override). The page never
 * reads a token back; it shows where each account's comes from. With no
 * account listed it targets the wrapper's one account, id wrapper.
 */
function TokenForm({ accounts, ready }) {
  const targets = accounts.length ? accounts : [{ id: 'wrapper' }];
  const [id, setId] = useState('');
  const target = targets.find((a) => a.id === id) || targets[0];
  // Keep in-flight writes and drafts attached to their owner, even when
  // a status refresh removes the selected account or changes the default.
  return html`<${TokenEditor} key=${target.id} target=${target} targets=${targets} setId=${setId} ready=${ready} />`;
}

function TokenEditor({ target, targets, setId, ready }) {
  const app = useApp();
  const [token, setToken] = useState('');
  const [mode, setMode] = useState('fallback');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);
  const live = useMountedRef();
  // Only the selected account needs a cold lookup. Drop replies that race
  // an account switch, a mutation or a newer list snapshot.
  const [detail, setDetail] = useState(null);
  useEffect(() => {
    setDetail(null);
    if (!ready || busy || target.media_user_token) return;
    const controller = new AbortController();
    const { signal } = controller;
    getAccountToken(target.id, { signal }).then(
      (body) => { if (!signal.aborted) setDetail({ id: target.id, body }); },
      (err) => { if (!signal.aborted) setDetail({ id: target.id, error: err }); },
    );
    return () => controller.abort();
  }, [target.id, target.media_user_token, ready, busy]);
  const cold = !target.media_user_token && detail?.id === target.id ? detail : null;
  const info = target.media_user_token || cold?.body || {};
  const failure = error || cold?.error;
  const manual = info.manual || null;
  const run = async (fn, message) => {
    setBusy(true);
    setError(null);
    try {
      await fn();
      refreshStatus('accounts');
      if (!live.current) return;
      app.toast({ message, role: 'success' });
      setToken('');
    } catch (e) {
      if (live.current) setError(e);
    } finally {
      if (live.current) setBusy(false);
    }
  };
  const save = (e) => {
    e.preventDefault();
    if (busy || !token.trim()) return;
    run(() => setAccountToken(target.id, token.trim(), mode), 'Media-user-token saved');
  };
  return html`<form class="account-block token-form" aria-labelledby="token-title" onSubmit=${save}>
    <h3 class="section-title" id="token-title">Media-user-token</h3>
    <p class="muted small">Optional fallback or override for the signed-in session token; stored server-side only.</p>
    ${targets.length > 1
      ? html`<div class="form-row">
          <label class="field-label" for="token-account">Account</label>
          <select id="token-account" class="select" value=${target.id} onChange=${(e) => setId(e.currentTarget.value)}>
            ${targets.map((a) => html`<option key=${a.id} value=${a.id}>${accountLabel(a) || a.id}</option>`)}
          </select>
        </div>`
      : null}
    <p class="small token-source">
      ${info.source
        ? html`In use: ${TOKEN_SOURCE[info.source] || info.source}${manual ? ` · given token: ${manual.mode === 'override' ? 'overrides the session token' : 'used when no session token is available'}` : ''}${manual && manual.rejected ? html` <${Badge} view=${{ role: 'warning', icon: 'triangle-alert', label: 'Refused by Apple', title: 'Apple refused the given token. Replace or remove it.' }} />` : null}`
        : '\u00a0'}
    </p>
    <div class="form-row">
      <label class="field-label" for="token-value">Token</label>
      <input id="token-value" class="field-input mono" type="password" autocomplete="off" spellcheck=${false} value=${token} onInput=${(e) => {
        setToken(e.currentTarget.value);
        setError(null);
      }} />
    </div>
    <div class="form-row">
      <label class="field-label" for="token-mode">Use it</label>
      <select id="token-mode" class="select" value=${mode} onChange=${(e) => setMode(e.currentTarget.value)}>
        <option value="fallback">Only when no session token is available</option>
        <option value="override">Instead of the session token</option>
      </select>
    </div>
    ${failure ? html`<${Notice} role="danger" icon="circle-x"><span>${failure.message || String(failure)}</span></${Notice}>` : null}
    <div class="form-actions">
      <${Button} type="submit" variant="primary" icon="key" aria-disabled=${busy || !token.trim() ? 'true' : undefined}>Save token</${Button}>
      ${manual ? html`<${Button} variant="secondary" disabled=${busy} onClick=${() => run(() => clearAccountToken(manual.account || target.id), 'Given token removed')}>Remove given token</${Button}>` : null}
    </div>
  </form>`;
}
