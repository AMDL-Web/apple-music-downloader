import test from 'node:test';
import assert from 'node:assert/strict';

import {
  wrapperErrorText,
  remoteErrorView,
  canManageAccountDevices,
  showUnlistedAccount,
  subscriptionBadgeView,
  isDeviceReauthError,
  deviceSlotTitle,
  deviceSlotMeta,
} from '../static/js/lib/settings-account.js';
import { accountRegions, appleLibraryOn, defaultAppleAccount } from '../static/js/lib/accounts.js';
import { localAccountMissing, remoteCapabilities } from '../static/js/lib/settings.js';
import { tokenState } from '../static/js/lib/user-token.js';
import { domainView } from '../static/js/lib/domains.js';
import { servedRegions } from '../static/js/lib/submit-check.js';
import { ApiError } from '../static/js/api.js';

test('subscriptionBadgeView maps active, expired, inactive, and unknown states', () => {
  const active = subscriptionBadgeView({ active: true, state: 'active', expires_at: '2027-01-15T00:00:00Z' });
  assert.equal(active.role, 'success');
  assert.equal(active.label, 'Subscribed');
  assert.match(active.title, /2027-01-15/);

  const expired = subscriptionBadgeView({ active: false, state: 'expired', expires_at: '2026-01-01T00:00:00Z' });
  assert.equal(expired.role, 'danger');
  assert.equal(expired.label, 'Expired');

  const inactive = subscriptionBadgeView({ active: false, state: 'inactive' });
  assert.equal(inactive.role, 'warning');
  assert.equal(inactive.label, 'No subscription');

  assert.equal(subscriptionBadgeView({ state: 'unknown' }), null);
  assert.equal(subscriptionBadgeView(null), null);
});

test('device slot helpers format names, metadata, and reauth detection', () => {
  assert.equal(deviceSlotTitle({ device_name: 'MacBook Pro', product_name: 'Mac', guid: 'abc' }), 'MacBook Pro');
  assert.equal(deviceSlotTitle({ device_name: '', product_name: 'iPhone', guid: 'abc' }), 'iPhone');
  assert.equal(deviceSlotMeta({ device_name: 'MacBook Pro', product_name: 'Mac', register_date: '2026-06-01', guid: 'abc' }), 'Mac · 2026-06-01');
  assert.equal(deviceSlotMeta({ device_name: 'iPhone', product_name: 'iPhone', register_date: '', guid: 'abc' }), 'abc');

  assert.equal(isDeviceReauthError({ code: 'reauth_required', status: 401 }), true);
  assert.equal(isDeviceReauthError({ code: 'session_expired', status: 401 }), true);
  assert.equal(isDeviceReauthError({ code: 'upstream_error', status: 502 }), false);
});

test('wrapperErrorText preserves cleaned backend detail for authentication_failed and HTTP 401', () => {
  const wrapped = wrapperErrorText({
    status: 401,
    code: 'authentication_failed',
    message: 'authentication failed: amcore: authentication failed: auth: store authentication rejected: failure -5000, errorCode -22406',
  }, 'login');
  assert.match(wrapped.message, /Apple did not accept/);
  assert.equal(wrapped.detail, 'auth: store authentication rejected: failure -5000, errorCode -22406');

  const bare = wrapperErrorText({
    status: 401,
    code: 'authentication_failed',
    message: 'authentication failed: amcore: authentication failed',
  }, 'login');
  assert.equal(bare.detail, '');

  const fallback401 = wrapperErrorText({
    status: 401,
    code: '',
    message: 'authentication failed: auth: load bag: dial tcp: no such host',
  }, 'login');
  assert.match(fallback401.message, /Apple did not accept/);
  assert.equal(fallback401.detail, 'auth: load bag: dial tcp: no such host');
});

test('account helpers skip disabled accounts when selecting regions and default Apple library', () => {
  const accounts = {
    accounts: [
      { id: 'cn', region: 'cn', state: 'active', enabled: false, default: false, apple_library: true },
      { id: 'jp', region: 'jp', state: 'active', enabled: true, default: true, apple_library: false },
    ],
  };
  assert.equal(appleLibraryOn(accounts), false);
  assert.deepEqual(accountRegions(accounts), { regions: ['jp'], fallback: 'jp' });

  const status = {
    accounts: [
      { account_id: 'cn', default: false, enabled: false },
      { account_id: 'jp', default: true, enabled: true },
    ],
  };
  assert.equal(defaultAppleAccount(status).account_id, 'jp');
});

test('tokenState, localAccountMissing, remoteCapabilities, and library_sync fail closed for remote-only or HTTP errors', () => {
  const remoteOnly = { data: { ready: true, logged_in: true, regions: ['us'], remote: { active: true, ready: true, regions: ['us'], capabilities: { widevine: true } } } };
  const emptyAccounts = { data: { accounts: [] } };
  const localActive = { data: { accounts: [{ id: 'jp', region: 'jp', state: 'active', enabled: true }] } };

  assert.deepEqual(tokenState(remoteOnly, emptyAccounts), { known: true, present: false, key: 'signed-out' });
  assert.deepEqual(tokenState(remoteOnly, localActive), { known: true, present: true, key: 'signed-in' });
  assert.deepEqual(tokenState(remoteOnly), { known: true, present: false, key: 'signed-out' });
  assert.equal(tokenState(remoteOnly, undefined).known, false);
  assert.equal(tokenState({ data: { ready: true, logged_in: true }, error: new ApiError(401, 'wrapper_unauthorized', 'bad') }, localActive).present, false);

  for (const [wrapper, accounts] of [
    [{ data: null }, localActive],
    [undefined, { error: new ApiError(502, 'upstream_error', 'pending status') }],
    [remoteOnly, { ...localActive, error: new ApiError(404, 'not_found', 'older backend') }],
    [remoteOnly, { data: { accounts: [{}] } }],
  ]) {
    assert.equal(localAccountMissing({ wrapper, accounts }), true);
    assert.equal(tokenState(wrapper, accounts).present, false);
  }

  const syncSt = { wrapper: remoteOnly, accounts: emptyAccounts, librarySync: { data: { enabled: true } }, config: { data: { config: { library_sync: { enabled: true } } } } };
  assert.equal(domainView('library_sync', syncSt, { now: 1000 }).tag.label, 'Needs token');
  assert.equal(domainView('library_sync', { ...syncSt, accounts: localActive }, { now: 1000 }).tag.label, 'Watching');

  const httpErr = { wrapper: { data: remoteOnly.data, error: new ApiError(502, 'upstream_error', 'bad gateway') }, accounts: localActive };
  assert.equal(localAccountMissing(httpErr), true);
  assert.equal(remoteCapabilities(httpErr), null);
  assert.equal(servedRegions({ data: { ready: true, regions: ['us'] } }), null);
  assert.deepEqual(servedRegions({ data: { ready: true, logged_in: true, regions: ['US'] } }), ['us']);

  // Transient network errors (status 0) keep cached accounts in hybrid mode,
  // while cold-start failures without cached accounts still fail closed.
  const netErr = new ApiError(0, 'network_error', 'Cannot reach the server.');
  const timeoutErr = new ApiError(0, 'timeout', 'The server did not answer in time.');
  assert.equal(tokenState(remoteOnly, { ...localActive, error: netErr }).present, true);
  assert.equal(tokenState(remoteOnly, { ...localActive, error: timeoutErr }).present, true);
  assert.equal(tokenState(remoteOnly, { ...emptyAccounts, error: netErr }).present, false);
  assert.equal(tokenState(remoteOnly, { error: netErr }).present, false);
  assert.equal(tokenState({ ...remoteOnly, error: netErr }, localActive).present, true);
  assert.equal(tokenState({ ...remoteOnly, error: netErr }, emptyAccounts).present, false);
});

test('canManageAccountDevices and showUnlistedAccount allow local management alongside a ready remote backend', () => {
  const hybrid = { ready: true, logged_in: true, login_supported: true, remote: { active: true, ready: true, regions: ['us'] } };
  assert.equal(canManageAccountDevices(hybrid, { id: 'jp', state: 'active', locked: false }), true);
  assert.equal(canManageAccountDevices({ ...hybrid, login_supported: false }, { id: 'jp', state: 'active' }), false);
  assert.equal(canManageAccountDevices(hybrid, { id: 'jp', state: 'active', locked: true }), false);
  assert.equal(canManageAccountDevices(hybrid, { id: 'wrapper', state: 'active' }), false);
  assert.equal(showUnlistedAccount(hybrid), false);
  assert.equal(showUnlistedAccount({ ready: true, logged_in: true, login_supported: true }), true);
});

test('account domain and wrapperErrorText surface sanitized remote errors while preserving HTTP errors and storefronts', () => {
  const ctx = { now: 1000, simulate: false };
  const secretErr = 'Get "https://tok:sec@10.0.0.9:8443/status": upstream status 401 unauthorized';
  const remErr = domainView('account', { wrapper: { data: { ready: false, logged_in: false, remote: { active: true, ready: false, error: secretErr } } } }, ctx);
  assert.equal(remErr.tag.label, 'Remote unavailable');
  assert.doesNotMatch(`${remErr.note.text} ${remErr.detail} ${remErr.summary.text}`, /10\.0\.0\.9|tok:sec/);

  const unauth = new ApiError(401, 'wrapper_unauthorized', secretErr);
  assert.equal(wrapperErrorText(unauth, 'status').detail, '');
  assert.equal(wrapperErrorText(new ApiError(502, 'upstream_error', 'keep this'), 'status').detail, 'keep this');
  assert.equal(domainView('account', { wrapper: { data: { ready: true, logged_in: true }, error: unauth } }, ctx).tag.label, 'Remote unavailable');

  const notReady = domainView('account', { wrapper: { data: { ready: false, logged_in: false, remote: { active: true, ready: false } } } }, ctx);
  assert.equal(notReady.tag.label, 'Remote not ready');
  const noRegions = domainView('account', { wrapper: { data: { ready: false, logged_in: false, regions: [], remote: { active: true, ready: true } } } }, ctx);
  assert.equal(noRegions.tag.label, 'No regions');

  const http500 = domainView('account', { wrapper: { data: { ready: true, logged_in: true, regions: ['jp'] }, error: new ApiError(500, 'internal_error', 'boom') } }, ctx);
  assert.equal(http500.state, 'failed');
  assert.notEqual(http500.tag?.label, 'Ready');

  const multi = domainView('account', { wrapper: { data: { ready: true, logged_in: true, regions: ['jp', 'us'] } } }, ctx);
  assert.deepEqual(multi.figure, { value: '2', unit: 'storefronts' });
  const down = domainView('account', { wrapper: { error: new ApiError(503, 'wrapper_unavailable', 'dial tcp 127.0.0.1:9999: connect: connection refused') } }, ctx);
  assert.equal(down.tag.label, 'Unreachable');
  assert.match(down.note.title, /127\.0\.0\.1:9999/);
  assert.equal(remoteErrorView('dial tcp 10.1.2.3:8080: i/o timeout').detail, 'timed out');
});
