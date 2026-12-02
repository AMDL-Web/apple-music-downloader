// Read-only repository boundary guard and bubblewrap Go test runner for
// AMDL's Layer 1 Pi analyzer. Prevents reading host/runner credentials or
// running untrusted external code.

import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';

import { cut } from './common.mjs';

export function inside(dir, target) {
  const rel = path.relative(dir, target);
  return rel === '' || (!rel.startsWith('..') && !path.isAbsolute(rel));
}

const FORBIDDEN_READ_PATTERNS = [
  /^\/proc(\/|$)/,
  /^\/sys(\/|$)/,
  /\/\.git(\/|$)/,
  /\/\.config\/gh(\/|$)/,
  /\/\.config\/cloudflare(\/|$)/,
  /\/\.ssh(\/|$)/,
  /\/\.claude(\/|$)/,
  /\/\.mcp-auth(\/|$)/,
  /\/\.git-credentials$/,
  /\/\.env(\.[^/]*)?$/,
  /\/\.dev\.vars$/,
  /\/gha-creds-[^/]+\.json$/,
];

export function realPath(target, depth = 0) {
  try {
    return fs.realpathSync(target);
  } catch {
    if (depth > 40) return target;
    const link = fs.lstatSync(target, { throwIfNoEntry: false });
    if (link?.isSymbolicLink()) {
      return realPath(path.resolve(path.dirname(target), fs.readlinkSync(target)), depth + 1);
    }
    const parent = path.dirname(target);
    return parent === target ? target : path.join(realPath(parent, depth + 1), path.basename(target));
  }
}

export function forbiddenRead(target) {
  const normalized = path.resolve(target);
  const resolved = realPath(normalized);
  return [normalized, resolved].some((candidate) =>
    FORBIDDEN_READ_PATTERNS.some((pattern) => pattern.test(candidate)),
  );
}

export function realInside(dir, target) {
  return inside(dir, target) && inside(realPath(dir), realPath(target));
}

export function readAllowed(roots, target) {
  return roots.some((root) => realInside(root, target)) && !forbiddenRead(target);
}

export function filterGrepOutput(text, searchDir) {
  let dropped = 0;
  const kept = String(text ?? '').split('\n').filter((line) => {
    const prefixes = [...line.matchAll(/[:-]\d+[:-]/g)].map((match) => line.slice(0, match.index));
    if (!prefixes.some((prefix) => prefix && forbiddenRead(path.resolve(searchDir, prefix)))) return true;
    dropped += 1;
    return false;
  });
  return { text: kept.join('\n'), dropped };
}

const ALLOWED_GO_PKG_RE = /^\.\/(internal|apps|tools)(?:\/[A-Za-z0-9_-]+)*$/;
const ALLOWED_TEST_FILTER_RE = /^[A-Za-z0-9_/^$|.-]{1,120}$/;

export function validateGoTestArgs(pkg, runFilter = '') {
  const p = String(pkg ?? '').trim();
  if (!ALLOWED_GO_PKG_RE.test(p) || p.includes('..')) {
    return { ok: false, error: `Disallowed Go package path: ${JSON.stringify(p)}` };
  }
  const rf = String(runFilter ?? '').trim();
  if (rf && !ALLOWED_TEST_FILTER_RE.test(rf)) {
    return { ok: false, error: `Disallowed -run filter pattern: ${JSON.stringify(rf)}` };
  }
  return { ok: true, pkg: p, runFilter: rf };
}

export function hasWorkingBwrap() {
  try {
    execFileSync('bwrap', ['--ro-bind', '/', '/', '--dev', '/dev', '--proc', '/proc', '--unshare-net', '--clearenv', '/bin/true'], {
      stdio: 'ignore',
      timeout: 5_000,
    });
    return true;
  } catch {
    return false;
  }
}

function resolveGoEnv() {
  try {
    const goroot = fs.realpathSync(execFileSync('go', ['env', 'GOROOT'], { encoding: 'utf8' }).trim());
    const goBin = path.join(goroot, 'bin', 'go');
    if (!fs.existsSync(goBin)) return null;
    const rawModCache = execFileSync(goBin, ['env', 'GOMODCACHE'], { encoding: 'utf8' }).trim();
    const gomodcache = rawModCache && fs.existsSync(rawModCache) ? fs.realpathSync(rawModCache) : '';
    return { goBin, goroot, gomodcache };
  } catch {
    return null;
  }
}

/**
 * Runs `go test` on a vetted AMDL default-branch package inside an offline,
 * credential-free bubblewrap sandbox (`--unshare-net --clearenv`).
 */
export async function runSandboxedGoTest({ amdlRoot, pkg, runFilter = '', timeoutMs = 45_000 }) {
  const validated = validateGoTestArgs(pkg, runFilter);
  if (!validated.ok) {
    return { ok: false, exitCode: -1, output: validated.error, sandboxed: true };
  }
  if (!hasWorkingBwrap()) {
    return { ok: false, exitCode: -1, output: 'bubblewrap (bwrap) sandbox is unavailable on this runner.', sandboxed: false };
  }
  const goEnv = resolveGoEnv();
  if (!goEnv) {
    return { ok: false, exitCode: -1, output: 'Go toolchain is unavailable on this runner.', sandboxed: true };
  }

  const resolvedRepo = path.resolve(amdlRoot);
  const bwrapArgs = [
    '--unshare-all',
    '--unshare-net',
    '--clearenv',
    '--die-with-parent',
    '--dev', '/dev',
    '--proc', '/proc',
    '--tmpfs', '/tmp',
  ];

  // Minimal read-only OS mounts + Go toolchain + read-only AMDL checkout
  for (const sysDir of ['/usr', '/bin', '/lib', '/lib64', '/etc/alternatives']) {
    if (fs.existsSync(sysDir)) bwrapArgs.push('--ro-bind', sysDir, sysDir);
  }
  if (fs.existsSync(goEnv.goroot)) {
    bwrapArgs.push('--ro-bind', goEnv.goroot, goEnv.goroot);
  }
  if (goEnv.gomodcache && fs.existsSync(goEnv.gomodcache)) {
    bwrapArgs.push('--ro-bind', goEnv.gomodcache, '/gomodcache');
  }
  bwrapArgs.push('--ro-bind', resolvedRepo, '/work/amdl');
  bwrapArgs.push('--chdir', '/work/amdl');

  const pathDirs = [path.dirname(goEnv.goBin), '/usr/local/bin', '/usr/bin', '/bin'].join(':');
  bwrapArgs.push(
    '--setenv', 'HOME', '/tmp',
    '--setenv', 'TMPDIR', '/tmp',
    '--setenv', 'PATH', pathDirs,
    '--setenv', 'GOROOT', goEnv.goroot,
    '--setenv', 'GOCACHE', '/tmp/gocache',
    '--setenv', 'GOMODCACHE', '/gomodcache',
    '--setenv', 'GOPROXY', 'off',
    '--setenv', 'GOSUMDB', 'off',
    '--setenv', 'CGO_ENABLED', '0',
  );

  const goArgs = [goEnv.goBin, 'test', '-count=1'];
  if (validated.runFilter) goArgs.push('-run', validated.runFilter);
  goArgs.push(validated.pkg);

  return new Promise((resolve) => {
    const child = spawn('bwrap', [...bwrapArgs, ...goArgs], { stdio: ['ignore', 'pipe', 'pipe'] });
    const chunks = [];
    let total = 0;
    const cap = 16_384;
    const onData = (buf) => {
      if (total >= cap) return;
      const take = buf.subarray(0, cap - total);
      chunks.push(take);
      total += take.length;
    };
    child.stdout.on('data', onData);
    child.stderr.on('data', onData);

    let timedOut = false;
    const timer = setTimeout(() => {
      timedOut = true;
      child.kill('SIGKILL');
    }, timeoutMs);

    child.on('error', (err) => {
      clearTimeout(timer);
      resolve({ ok: false, exitCode: -1, output: `bwrap failed: ${err.message}`, sandboxed: true });
    });

    child.on('close', (code) => {
      clearTimeout(timer);
      const output = cut(Buffer.concat(chunks).toString('utf8').trim(), 4000);
      resolve({
        ok: !timedOut && code === 0,
        exitCode: timedOut ? 124 : (code ?? -1),
        output: timedOut ? `${output}\n[timed out after ${timeoutMs}ms]`.trim() : output,
        sandboxed: true,
      });
    });
  });
}
