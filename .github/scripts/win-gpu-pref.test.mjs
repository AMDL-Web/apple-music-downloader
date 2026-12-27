import assert from 'node:assert/strict';
import test from 'node:test';

import {
  resolveWindowsGpuPrefValue,
  WINDOWS_GPU_PREF_REG_KEY,
  withWindowsGpuPreference,
} from './win-gpu-pref.mjs';

test('resolveWindowsGpuPrefValue maps high-performance and minimum-power preferences', () => {
  assert.equal(resolveWindowsGpuPrefValue({ DXGI_GPU_PREFERENCE: 'high-performance' }), 'GpuPreference=2;');
  assert.equal(resolveWindowsGpuPrefValue({ DXGI_GPU_PREFERENCE: 'minimum-power' }), 'GpuPreference=1;');
  assert.equal(resolveWindowsGpuPrefValue({ DXGI_GPU_PREFERENCE: '' }), null);
  assert.equal(resolveWindowsGpuPrefValue({}), null);
});

test('withWindowsGpuPreference is a no-op outside win32 or when DXGI_GPU_PREFERENCE is unset', async () => {
  const regCalls = [];
  const res1 = await withWindowsGpuPreference(
    '/tmp/test.bin',
    async () => 'ok-linux',
    { platform: 'linux', env: { DXGI_GPU_PREFERENCE: 'high-performance' }, runReg: (...a) => { regCalls.push(a); return { status: 0 }; } },
  );
  assert.equal(res1, 'ok-linux');
  const res2 = await withWindowsGpuPreference(
    'C:\\Temp\\app.exe',
    async () => 'ok-unset',
    { platform: 'win32', env: {}, runReg: (...a) => { regCalls.push(a); return { status: 0 }; } },
  );
  assert.equal(res2, 'ok-unset');
  assert.equal(regCalls.length, 0);
});

test('withWindowsGpuPreference sets and cleans up new UserGpuPreferences entry on win32 even on failure', async () => {
  const calls = [];
  const runReg = (cmd, args) => {
    calls.push([cmd, ...args]);
    if (args[0] === 'query') return { status: 1, stdout: '' };
    return { status: 0, stdout: '' };
  };
  await assert.rejects(
    () => withWindowsGpuPreference(
      'C:/Temp/ui-head.test',
      async () => { throw new Error('boom'); },
      { platform: 'win32', env: { DXGI_GPU_PREFERENCE: 'high-performance' }, runReg, realpathFn: (p) => p },
    ),
    /boom/,
  );
  assert.equal(calls.length, 3);
  assert.equal(calls[0][1], 'query');
  assert.deepEqual(calls[1].slice(0, 4), ['reg.exe', 'add', WINDOWS_GPU_PREF_REG_KEY, '/v']);
  assert.ok(calls[1].includes('GpuPreference=2;'));
  assert.equal(calls[2][1], 'delete');
});

test('withWindowsGpuPreference restores pre-existing UserGpuPreferences value on exit', async () => {
  const calls = [];
  const runReg = (cmd, args) => {
    calls.push([cmd, ...args]);
    if (args[0] === 'query') {
      return { status: 0, stdout: '    C:\\Temp\\app.exe    REG_SZ    GpuPreference=1;\r\n' };
    }
    return { status: 0, stdout: '' };
  };
  const out = await withWindowsGpuPreference(
    'C:\\Temp\\app.exe',
    async () => 42,
    { platform: 'win32', env: { DXGI_GPU_PREFERENCE: 'high-performance' }, runReg, realpathFn: (p) => p },
  );
  assert.equal(out, 42);
  assert.equal(calls.length, 3);
  assert.equal(calls[2][1], 'add');
  assert.ok(calls[2].includes('GpuPreference=1;'));
});
