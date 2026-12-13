import test from 'node:test';
import assert from 'node:assert/strict';

import {
  wrapperErrorText,
  subscriptionBadgeView,
  isDeviceReauthError,
  deviceSlotTitle,
  deviceSlotMeta,
} from '../static/js/lib/settings-account.js';
import { accountRegions, appleLibraryOn, defaultAppleAccount } from '../static/js/lib/accounts.js';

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
