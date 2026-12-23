import test from 'node:test';
import assert from 'node:assert/strict';

import {
  localAccountMissing,
  supportsClassic,
  supportsMusicVideo,
  supportsDRMPool,
  supportsDRMKind,
} from '../static/js/lib/settings.js';

test('missing wrapper data with known unusable/empty accounts fails closed', () => {
  for (const accounts of [
    [],
    [{ id: 'locked', state: 'active', enabled: true, locked: true }],
    [{ id: 'disabled', state: 'active', enabled: false }],
  ]) {
    const st = { wrapper: null, accounts: { data: { accounts } } };
    assert.equal(localAccountMissing(st), true);
    assert.equal(supportsClassic(st), false);
    assert.equal(supportsMusicVideo(st), false);
    assert.equal(supportsDRMPool(st), false);
    assert.equal(supportsDRMKind(st, 'widevine'), false);
    assert.equal(supportsDRMKind(st, 'playready'), false);
  }
});

test('supportsDRMKind filters PlayReady vs Widevine per remote license_drm_types', () => {
  const wvOnly = {
    wrapper: {
      data: {
        logged_in: true,
        remote: {
          active: true,
          ready: true,
          capabilities: {
            key: true,
            web_playback: true,
            license: true,
            license_drm_types: ['wv'],
          },
        },
      },
    },
    accounts: { data: { accounts: [] } },
  };
  assert.equal(supportsDRMPool(wvOnly), true);
  assert.equal(supportsDRMKind(wvOnly, 'widevine'), true);
  assert.equal(supportsDRMKind(wvOnly, 'playready'), false);

  const licenseOff = {
    wrapper: {
      data: {
        logged_in: true,
        remote: {
          active: true,
          ready: true,
          capabilities: {
            key: true,
            web_playback: true,
            license: false,
            mv_fairplay_key: true,
            classic: true,
          },
        },
      },
    },
    accounts: { data: { accounts: [] } },
  };
  assert.equal(supportsDRMKind(licenseOff, 'widevine'), false);
  assert.equal(supportsDRMKind(licenseOff, 'playready'), false);
});
