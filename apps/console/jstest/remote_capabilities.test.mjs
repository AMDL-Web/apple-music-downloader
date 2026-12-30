import test from 'node:test';
import assert from 'node:assert/strict';

import {
  FIELDS,
  FIELD_GROUP_LABELS,
  localAccountMissing,
  remoteCapabilities,
  supportsClassic,
  supportsMusicVideo,
  supportsDRMPool,
  fieldDisabled,
} from '../static/js/lib/settings.js';
import { wrapperErrorText } from '../static/js/lib/settings-account.js';
import { errorSummary } from '../static/js/lib/format.js';

function stateWith(remote, accounts = []) {
  return {
    wrapper: { data: { logged_in: Boolean(remote && remote.active && remote.ready), remote } },
    accounts: { data: { accounts } },
  };
}

test('progressive remote capability predicates unlock per advertised Hiro Manager capabilities', () => {
  const full = stateWith({
    active: true,
    ready: true,
    capabilities: {
      key: true,
      key_formats: ['aes128cbc'],
      web_playback: true,
      license: true,
      license_drm_types: ['wv', 'pr'],
      mv_fairplay_key: true,
      classic: true,
    },
  });
  assert.equal(localAccountMissing(full), true);
  assert.ok(remoteCapabilities(full));
  assert.equal(supportsClassic(full), true);
  assert.equal(supportsMusicVideo(full), true);
  assert.equal(supportsDRMPool(full), true);

  // Hiro Manager with license disabled: Classic + MV settings unlock, DRM pool stays locked.
  const noLicense = stateWith({
    active: true,
    ready: true,
    capabilities: {
      key: true,
      web_playback: true,
      license: false,
      mv_fairplay_key: true,
      classic: true,
    },
  });
  assert.equal(supportsClassic(noLicense), true);
  assert.equal(supportsMusicVideo(noLicense), true);
  assert.equal(supportsDRMPool(noLicense), false);

  // Relay-only (web_playback + license, no classic / mv_fairplay_key).
  const relayOnly = stateWith({
    active: true,
    ready: true,
    capabilities: {
      key: true,
      web_playback: true,
      license: true,
      license_drm_types: ['wv'],
      mv_fairplay_key: false,
      classic: false,
    },
  });
  assert.equal(supportsClassic(relayOnly), false);
  assert.equal(supportsMusicVideo(relayOnly), true);
  assert.equal(supportsDRMPool(relayOnly), true);

  // Classic-only remote.
  const classicOnly = stateWith({
    active: true,
    ready: true,
    capabilities: { key: true, classic: true },
  });
  assert.equal(supportsClassic(classicOnly), true);
  assert.equal(supportsMusicVideo(classicOnly), true);
  assert.equal(supportsDRMPool(classicOnly), false);

  // Legacy wrapper-lite (no capabilities) and ready:false fail closed.
  const legacy = stateWith({ active: true, ready: true });
  assert.equal(remoteCapabilities(legacy), null);
  assert.equal(supportsClassic(legacy), false);
  assert.equal(supportsMusicVideo(legacy), false);
  assert.equal(supportsDRMPool(legacy), false);

  const notReady = stateWith({
    active: true,
    ready: false,
    capabilities: { key: true, web_playback: true, license: true, license_drm_types: ['wv'], mv_fairplay_key: true, classic: true },
  });
  assert.equal(remoteCapabilities(notReady), null);
  assert.equal(supportsClassic(notReady), false);
  assert.equal(supportsMusicVideo(notReady), false);
  assert.equal(supportsDRMPool(notReady), false);
});

test('degraded local accounts do not count as usable local accounts', () => {
  const legacyRemote = { active: true, ready: true };
  for (const acct of [
    { id: 'a1', state: 'missing', enabled: true },
    { id: 'a2', state: 'active', enabled: true, locked: true },
    { id: 'a3', state: 'active', enabled: true, needs_login: true },
    { id: 'a4', state: 'active', enabled: true, device_limit_reached: true },
    { id: 'a5', state: 'active', enabled: false },
  ]) {
    const st = stateWith(legacyRemote, [acct]);
    assert.equal(localAccountMissing(st), true, `expected degraded account ${acct.id} to be treated as missing`);
    assert.equal(supportsClassic(st), false, acct.id);
    assert.equal(supportsMusicVideo(st), false, acct.id);
    assert.equal(supportsDRMPool(st), false, acct.id);
  }
});

test('fieldDisabled separates MUT-only fields from MV fields when mvSupported is true', () => {
  const v = (k) => (k === 'library_sync.enabled' ? true : undefined);
  const opts = { noLocalAccount: true, mvSupported: true, classicSupported: true, drmPoolSupported: false };
  // MUT & local-only fields remain disabled without a local account.
  for (const key of [
    'library_sync.enabled',
    'library_sync.interval_minutes',
    'apple_library.sync_interval_minutes',
    'apple_library.full_sync_hours',
    'download.radio_duration_seconds',
  ]) {
    assert.equal(fieldDisabled(key, v, opts), true, `${key} must stay disabled without local account`);
  }
  // MV fields unlock when mvSupported is true.
  for (const key of [
    'download.music_video_quality',
    'download.music_video_codec',
    'download.music_video_dynamic_range',
    'download.music_video_audio',
    'download.music_video_embed_subtitles',
    'download.music_video_subtitle_files',
  ]) {
    assert.equal(fieldDisabled(key, v, opts), false, `${key} should unlock when mvSupported is true`);
  }
  assert.equal(
    fieldDisabled('download.music_video_path_format', v, { noLocalAccount: true, mvSupported: false }),
    false,
    'music_video_path_format lives in Storage & files and stays enabled regardless of mvSupported',
  );
});

test('console user-facing copy unifies on remote decryption backend without decrypt-only wording', () => {
  assert.doesNotMatch(FIELD_GROUP_LABELS.wrapper, /wrapper/i);
  assert.match(FIELD_GROUP_LABELS.wrapper, /remote decryption backend/i);
  for (const key of ['wrapper.enabled', 'wrapper.address', 'wrapper.token', 'wrapper.max_requests_per_second']) {
    const f = FIELDS.find((x) => x.key === key);
    assert.ok(f, key);
    assert.doesNotMatch(f.label, /wrapper/i, key);
    if (f.help) {
      assert.doesNotMatch(f.help, /wrapper|decrypt-only/i, key);
    }
  }
  assert.doesNotMatch(wrapperErrorText({ status: 401, code: 'unauthorized' }, 'remote').message, /wrapper/i);
  assert.doesNotMatch(errorSummary('no playback slot became free'), /wrapper/i);
});
