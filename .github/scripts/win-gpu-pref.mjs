#!/usr/bin/env node
// Temporary per-executable Windows DXGI GPU preference helper for AMDL's
// hardware GPU verification scripts.
//
// On Windows laptops with Optimus / hybrid graphics, MyGo's D3D11 device
// selector defaults to the adapter wired to the primary display (typically the
// integrated GPU) unless `HKCU\Software\Microsoft\DirectX\UserGpuPreferences`
// contains a non-zero `GpuPreference` entry for the exact executable path.
// When `DXGI_GPU_PREFERENCE=high-performance` (or `minimum-power`) is set on
// Windows, this module registers the preference for the target binary right
// before execution and cleanly removes (or restores) it in `finally`.
//
// CLI mode (usable directly or via a space-free `.cmd` trampoline for `go test -exec`):
//   node .github/scripts/win-gpu-pref.mjs <exe-path> [args...]
import { spawn, spawnSync } from 'node:child_process';
import { realpathSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

export const WINDOWS_GPU_PREF_REG_KEY = 'HKCU\\Software\\Microsoft\\DirectX\\UserGpuPreferences';

export function resolveWindowsGpuPrefValue(env = process.env) {
  const raw = String(env?.DXGI_GPU_PREFERENCE ?? env?.dxgi_gpu_preference ?? '').trim().toLowerCase();
  if (raw === 'high-performance' || raw === '2') return 'GpuPreference=2;';
  if (raw === 'minimum-power' || raw === '1') return 'GpuPreference=1;';
  return null;
}

export function normalizeWindowsExePath(exePath, { platform = process.platform, realpathFn = realpathSync } = {}) {
  const raw = String(exePath || '').trim();
  if (!raw) return '';
  let resolved = path.resolve(raw);
  try {
    resolved = realpathFn(resolved);
  } catch {}
  return platform === 'win32' ? resolved.replaceAll('/', '\\') : resolved;
}

function queryRegValue(regKey, valueName, runReg) {
  const res = runReg('reg.exe', ['query', regKey, '/v', valueName]);
  if (res.status !== 0) return null;
  const line = String(res.stdout || '')
    .split(/\r?\n/)
    .map((l) => l.trim())
    .find((l) => l.includes('REG_SZ'));
  if (!line) return null;
  const idx = line.indexOf('REG_SZ');
  return idx === -1 ? null : line.slice(idx + 'REG_SZ'.length).trim();
}

export async function withWindowsGpuPreference(
  exePath,
  fn,
  {
    env = process.env,
    platform = process.platform,
    runReg = (cmd, args) => spawnSync(cmd, args, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'], timeout: 5000 }),
    realpathFn = realpathSync,
  } = {},
) {
  const prefVal = platform === 'win32' ? resolveWindowsGpuPrefValue(env) : null;
  const normExe = prefVal ? normalizeWindowsExePath(exePath, { platform, realpathFn }) : '';
  if (!prefVal || !normExe) {
    return await fn();
  }

  const prevVal = queryRegValue(WINDOWS_GPU_PREF_REG_KEY, normExe, runReg);
  const addRes = runReg('reg.exe', ['add', WINDOWS_GPU_PREF_REG_KEY, '/v', normExe, '/t', 'REG_SZ', '/d', prefVal, '/f']);
  const registered = addRes.status === 0;
  try {
    return await fn();
  } finally {
    if (registered) {
      if (prevVal !== null) {
        runReg('reg.exe', ['add', WINDOWS_GPU_PREF_REG_KEY, '/v', normExe, '/t', 'REG_SZ', '/d', prevVal, '/f']);
      } else {
        runReg('reg.exe', ['delete', WINDOWS_GPU_PREF_REG_KEY, '/v', normExe, '/f']);
      }
    }
  }
}

async function runCli() {
  const [exePath, ...args] = process.argv.slice(2);
  if (!exePath) {
    console.error('Usage: win-gpu-pref.mjs <exe-path> [args...]');
    process.exit(2);
  }
  const code = await withWindowsGpuPreference(exePath, () => new Promise((resolve) => {
    const child = spawn(exePath, args, { stdio: 'inherit' });
    child.on('error', (err) => {
      console.error(`win-gpu-pref: failed to spawn ${exePath}: ${err.message}`);
      resolve(1);
    });
    child.on('close', (status, signal) => {
      resolve(status ?? (signal ? 1 : 0));
    });
  }));
  process.exit(code);
}

function isMain() {
  if (!process.argv[1]) return false;
  try {
    const a = realpathSync(path.resolve(process.argv[1]));
    const b = realpathSync(fileURLToPath(import.meta.url));
    return process.platform === 'win32' ? a.toLowerCase() === b.toLowerCase() : a === b;
  } catch {
    return false;
  }
}

if (isMain()) {
  void runCli();
}
