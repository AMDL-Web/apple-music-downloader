import test from 'node:test';
import assert from 'node:assert/strict';
import {
  buildConfig,
  resolveLinuxFormats,
  resolveUpdaterURL,
} from './mygo.config.ts';

const DUMMY_PUB_KEY = Buffer.alloc(32, 9).toString('base64');
const DUMMY_PRIV_KEY = Buffer.concat([Buffer.alloc(32, 1), Buffer.alloc(32, 9)]).toString('base64');
const SHA = '560fe9bf3f716754e86d02e66f9d1f2c15f402c6';
const MAIN_URL = `https://amdl.dev/updates/desktop/builds/${SHA}`;

test('buildConfig switches updates to updates.url with deltas=0 when MYGO_UPDATER_URL is set', () => {
  for (const version of ['2.8.2-main.763.g4da745a4', '2.8.2-rc.1.main.766.g560fe9bf']) {
    const cfg = buildConfig({
      DESKTOP_VERSION: version,
      MYGO_UPDATER_PRIVATE_KEY: DUMMY_PRIV_KEY,
      MYGO_UPDATER_URL: MAIN_URL,
      MYGO_LINUX_FORMATS: 'none',
    });
    assert.deepEqual(cfg.updates, {
      publicKey: DUMMY_PUB_KEY,
      url: MAIN_URL,
      deltas: 0,
    });
    assert.equal('github' in cfg.updates, false);
    assert.deepEqual(cfg.linux.formats, []);
  }
});

test('MYGO_UPDATER_URL fails when updater keys are missing or URL is invalid', () => {
  assert.throws(
    () => buildConfig({
      DESKTOP_VERSION: '2.8.2-main.763.g4da745a4',
      MYGO_UPDATER_URL: MAIN_URL,
    }),
    /MYGO_UPDATER_URL.*KEY/,
  );

  for (const bad of [
    'http://amdl.dev/updates/desktop/builds/' + SHA,
    MAIN_URL + '?foo=1',
    MAIN_URL + '#frag',
    'not-a-url',
  ]) {
    assert.throws(
      () => resolveUpdaterURL({ MYGO_UPDATER_URL: bad }),
      /MYGO_UPDATER_URL/,
      bad,
    );
  }
});

test('MYGO_UPDATER_URL strips trailing slashes and keeps RC/Stable default github untouched', () => {
  assert.equal(resolveUpdaterURL({ MYGO_UPDATER_URL: `${MAIN_URL}/` }), MAIN_URL);
  assert.equal(resolveUpdaterURL({}), '');

  const rc = buildConfig({
    DESKTOP_VERSION: '2.8.2-rc.1',
    MYGO_UPDATER_PUBLIC_KEY: DUMMY_PUB_KEY,
  });
  assert.deepEqual(rc.updates, {
    publicKey: DUMMY_PUB_KEY,
    github: 'AMDL-Web/apple-music-downloader',
    deltas: 0,
  });
  assert.deepEqual(rc.linux.formats, ['deb']);
});

test('resolveLinuxFormats supports default deb, none for tarball-only main builds, and rejects unknown formats', () => {
  assert.deepEqual(resolveLinuxFormats({}), ['deb']);
  assert.deepEqual(resolveLinuxFormats({ MYGO_LINUX_FORMATS: '' }), ['deb']);
  assert.deepEqual(resolveLinuxFormats({ MYGO_LINUX_FORMATS: 'none' }), []);
  assert.deepEqual(resolveLinuxFormats({ MYGO_LINUX_FORMATS: 'deb' }), ['deb']);
  assert.throws(
    () => resolveLinuxFormats({ MYGO_LINUX_FORMATS: 'msi' }),
    /MYGO_LINUX_FORMATS/,
  );
  assert.throws(
    () => resolveLinuxFormats({ MYGO_LINUX_FORMATS: 'none,deb' }),
    /MYGO_LINUX_FORMATS/,
  );
});
