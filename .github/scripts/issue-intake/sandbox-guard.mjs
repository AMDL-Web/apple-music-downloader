// Read-only repository boundary guard and bubblewrap Go test / `-overlay` repro
// runner for AMDL's Layer 1 Pi analyzer. Prevents reading host/runner credentials,
// mutating the checkout, or making outbound network requests.

import { execFileSync, spawn } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

import {
  MAX_REPRO_CODE_BYTES,
  REPRO_TEST_TIMEOUT_MS,
  cut,
} from './common.mjs';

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
const ALLOWED_REPRO_FILTER_RE = /^\^?TestRepro[A-Za-z0-9_/-]{0,100}\$?$/;

const REPRO_TEST_FILENAME = 'amdl_intake_repro_test.go';
const REPRO_TMPFS_BYTES = 1536 * 1024 * 1024;
const REPRO_PRLIMIT_CPU_SEC = 90;
const REPRO_PRLIMIT_FSIZE_BYTES = 256 * 1024 * 1024;
const REPRO_PRLIMIT_AS_BYTES = 4 * 1024 * 1024 * 1024;
const REPRO_PRLIMIT_NOFILE = 512;
const REPRO_SYSTEMD_MEMORY_MAX = '2G';
const REPRO_SYSTEMD_TASKS_MAX = '128';
const REPRO_GO_TEST_TIMEOUT = '25s';

export const REPRO_RESOURCE_CAPS = Object.freeze({
  tmpfsBytes: REPRO_TMPFS_BYTES,
  cpuSec: REPRO_PRLIMIT_CPU_SEC,
  fsizeBytes: REPRO_PRLIMIT_FSIZE_BYTES,
  asBytes: REPRO_PRLIMIT_AS_BYTES,
  memoryMax: REPRO_SYSTEMD_MEMORY_MAX,
});

const FORBIDDEN_REPRO_DIRECTIVES = [
  { id: 'go_directive', re: /^\s*\/\/\s*go:(?:embed|linkname|cgo_\w+|generate|wasmimport|wasmexport)\b/m },
  { id: 'cgo_pragma', re: /^\s*\/\/\s*#cgo\b/m },
];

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

function importsCgo(code) {
  if (/\bimport\s+(?:[A-Za-z_.]\s+)?"C"/.test(code)) return true;
  for (const match of code.matchAll(/\bimport\s*\(([\s\S]*?)\)/g)) {
    if (/(?:^|[\s;])(?:[A-Za-z_.]\s+)?"C"(?:\s|;|$|\/\/)/m.test(match[1])) {
      return true;
    }
  }
  return false;
}

export function validateReproTestInput({ pkg, code, runFilter = '^TestRepro' } = {}) {
  const pkgCheck = validateGoTestArgs(pkg, '');
  if (!pkgCheck.ok) return pkgCheck;

  const rawFilter = String(runFilter ?? '').trim() || '^TestRepro';
  if (!ALLOWED_REPRO_FILTER_RE.test(rawFilter)) {
    return {
      ok: false,
      error: `Disallowed repro -run filter ${JSON.stringify(rawFilter)}; must match ^TestRepro[A-Za-z0-9_/-]*$`,
    };
  }
  const normalizedFilter = rawFilter.startsWith('^') ? rawFilter : `^${rawFilter}`;

  if (typeof code !== 'string' || !code.trim()) {
    return { ok: false, error: 'Repro test code must be a non-empty Go source string.' };
  }
  if (code.includes('\0')) {
    return { ok: false, error: 'Repro test code contains NUL bytes.' };
  }
  const bytes = Buffer.byteLength(code, 'utf8');
  if (bytes > MAX_REPRO_CODE_BYTES) {
    return {
      ok: false,
      error: `Repro test code exceeds ${MAX_REPRO_CODE_BYTES} bytes (${bytes} bytes).`,
    };
  }
  if (!/^\s*package\s+[A-Za-z_][A-Za-z0-9_]*\b/m.test(code)) {
    return { ok: false, error: 'Repro test code must start with a valid Go `package <name>` declaration.' };
  }
  if (!/\bfunc\s+TestRepro[A-Za-z0-9_]*\s*\(/.test(code)) {
    return { ok: false, error: 'Repro test code must define at least one `func TestRepro...(t *testing.T)` function.' };
  }
  for (const rule of FORBIDDEN_REPRO_DIRECTIVES) {
    if (rule.re.test(code)) {
      return { ok: false, error: `Repro test code contains disallowed compiler directive (${rule.id}).` };
    }
  }
  if (importsCgo(code)) {
    return { ok: false, error: 'Repro test code must not import "C" (CGO is disabled in the sandbox).' };
  }

  return { ok: true, pkg: pkgCheck.pkg, runFilter: normalizedFilter, code };
}

export function classifyReproTestStatus({ timedOut = false, exitCode = -1, output = '' } = {}) {
  const text = String(output ?? '');
  if (timedOut || /panic:\s*test timed out after\b/i.test(text)) return 'timed_out';
  if (exitCode === 0) {
    if (/\[no tests to run\]|testing:\s*warning:\s*no tests to run/i.test(text)) {
      return 'no_tests';
    }
    if (/--- SKIP:\s+TestRepro/.test(text) && !/--- PASS:\s+TestRepro/.test(text)) {
      return 'skipped';
    }
    return 'passed';
  }
  if (/\[build failed\]|\[setup failed\]/i.test(text)) {
    return 'compile_error';
  }
  if (/=== RUN\s+TestRepro|--- FAIL:\s+TestRepro|^panic:/m.test(text)) {
    return 'failed';
  }
  return 'error';
}

let cachedSystemdUserScope = null;

export function hasWorkingSystemdUserScope() {
  if (cachedSystemdUserScope !== null) return cachedSystemdUserScope;
  try {
    execFileSync(
      'systemd-run',
      [
        '--user',
        '--scope',
        '-q',
        '-p', `MemoryMax=${REPRO_SYSTEMD_MEMORY_MAX}`,
        '-p', `TasksMax=${REPRO_SYSTEMD_TASKS_MAX}`,
        '--',
        '/bin/true',
      ],
      { stdio: 'ignore', timeout: 5_000 },
    );
    cachedSystemdUserScope = true;
  } catch {
    cachedSystemdUserScope = false;
  }
  return cachedSystemdUserScope;
}

function collectRepoMaskBinds(resolvedRepo, maskRoot) {
  const binds = [];
  const emptyDir = path.join(maskRoot, 'empty-dir');
  const emptyFile = path.join(maskRoot, 'empty-file');
  let entries = [];
  try {
    entries = fs.readdirSync(resolvedRepo, { withFileTypes: true });
  } catch {
    return binds;
  }

  let createdDir = false;
  let createdFile = false;
  for (const entry of entries) {
    const full = path.join(resolvedRepo, entry.name);
    if (!FORBIDDEN_READ_PATTERNS.some((re) => re.test(full))) continue;
    let stat;
    try {
      stat = fs.lstatSync(full);
    } catch {
      continue;
    }
    const target = `/work/amdl/${entry.name}`;
    if (stat.isDirectory()) {
      if (!createdDir) {
        fs.mkdirSync(emptyDir, { mode: 0o555 });
        createdDir = true;
      }
      binds.push('--ro-bind', emptyDir, target);
    } else {
      if (!createdFile) {
        fs.writeFileSync(emptyFile, '', { mode: 0o444 });
        createdFile = true;
      }
      binds.push('--ro-bind', emptyFile, target);
    }
  }
  return binds;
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

function runBwrapGoCommand({
  amdlRoot,
  goEnv,
  goArgs,
  extraBwrapArgs = [],
  useResourceCaps = false,
  timeoutMs = REPRO_TEST_TIMEOUT_MS,
}) {
  const resolvedRepo = path.resolve(amdlRoot);
  const maskRoot = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-bwrap-mask-'));
  fs.chmodSync(maskRoot, 0o700);
  const cleanupMask = () => fs.rmSync(maskRoot, { recursive: true, force: true });

  const bwrapArgs = [
    '--unshare-all',
    '--unshare-net',
    '--clearenv',
    '--die-with-parent',
    '--dev', '/dev',
    '--proc', '/proc',
    '--size', String(REPRO_TMPFS_BYTES),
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
  // Mask `.git` and any forbidden dotfiles/creds in the checkout so sandboxed
  // Go tests obey the exact same file boundary as `readAllowed`.
  bwrapArgs.push(...collectRepoMaskBinds(resolvedRepo, maskRoot));
  bwrapArgs.push(...extraBwrapArgs);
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
    '--setenv', 'GOMAXPROCS', '2',
    '--setenv', 'GOMEMLIMIT', '768MiB',
  );

  const cmdArgs = useResourceCaps && fs.existsSync('/usr/bin/prlimit')
    ? [
        '/usr/bin/prlimit',
        `--cpu=${REPRO_PRLIMIT_CPU_SEC}`,
        `--fsize=${REPRO_PRLIMIT_FSIZE_BYTES}`,
        `--as=${REPRO_PRLIMIT_AS_BYTES}`,
        `--nofile=${REPRO_PRLIMIT_NOFILE}`,
        '--',
        ...goArgs,
      ]
    : goArgs;

  const useCgroupScope = useResourceCaps && hasWorkingSystemdUserScope();
  const spawnBin = useCgroupScope ? 'systemd-run' : 'bwrap';
  const spawnArgs = useCgroupScope
    ? [
        '--user',
        '--scope',
        '-q',
        '-p', `MemoryMax=${REPRO_SYSTEMD_MEMORY_MAX}`,
        '-p', `TasksMax=${REPRO_SYSTEMD_TASKS_MAX}`,
        '--',
        'bwrap',
        ...bwrapArgs,
        ...cmdArgs,
      ]
    : [...bwrapArgs, ...cmdArgs];

  return new Promise((resolve) => {
    const child = spawn(spawnBin, spawnArgs, { stdio: ['ignore', 'pipe', 'pipe'] });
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
      cleanupMask();
      resolve({
        ok: false,
        timedOut: false,
        exitCode: -1,
        output: `bwrap failed: ${err.message}`,
        sandboxed: true,
      });
    });

    child.on('close', (code) => {
      clearTimeout(timer);
      cleanupMask();
      const output = cut(Buffer.concat(chunks).toString('utf8').trim(), 4000);
      resolve({
        ok: !timedOut && code === 0,
        timedOut,
        exitCode: timedOut ? 124 : (code ?? -1),
        output: timedOut ? `${output}\n[timed out after ${timeoutMs}ms]`.trim() : output,
        sandboxed: true,
      });
    });
  });
}

/**
 * Runs `go test` on a vetted AMDL default-branch package inside an offline,
 * credential-free bubblewrap sandbox (`--unshare-net --clearenv`).
 */
export async function runSandboxedGoTest({ amdlRoot, pkg, runFilter = '', timeoutMs = REPRO_TEST_TIMEOUT_MS }) {
  const validated = validateGoTestArgs(pkg, runFilter);
  if (!validated.ok) {
    return { ok: false, pkg: null, exitCode: -1, output: validated.error, sandboxed: true };
  }
  if (!hasWorkingBwrap()) {
    return { ok: false, pkg: validated.pkg, exitCode: -1, output: 'bubblewrap (bwrap) sandbox is unavailable on this runner.', sandboxed: false };
  }
  const goEnv = resolveGoEnv();
  if (!goEnv) {
    return { ok: false, pkg: validated.pkg, exitCode: -1, output: 'Go toolchain is unavailable on this runner.', sandboxed: true };
  }

  const goArgs = [goEnv.goBin, 'test', '-count=1'];
  if (validated.runFilter) goArgs.push('-run', validated.runFilter);
  goArgs.push(validated.pkg);

  const res = await runBwrapGoCommand({ amdlRoot, goEnv, goArgs, timeoutMs });
  return { ok: res.ok, pkg: validated.pkg, exitCode: res.exitCode, output: res.output, sandboxed: res.sandboxed };
}

/**
 * Runs a temporary single-file Go reproduction test injected via `go test -overlay`
 * while keeping the AMDL repository checkout strictly read-only (`--ro-bind`),
 * offline (`--unshare-net`, loopback-only), credential-free (`--clearenv`),
 * pure Go (`CGO_ENABLED=0`), and bounded by cgroup/prlimit + tmpfs + wall-clock caps.
 */
export async function runSandboxedReproTest({
  amdlRoot,
  pkg,
  code,
  runFilter = '^TestRepro',
  timeoutMs = REPRO_TEST_TIMEOUT_MS,
}) {
  const validated = validateReproTestInput({ pkg, code, runFilter });
  if (!validated.ok) {
    return {
      ok: false,
      pkg: null,
      exitCode: -1,
      status: 'rejected',
      output: validated.error,
      sandboxed: true,
    };
  }

  const resolvedRepo = path.resolve(amdlRoot);
  const relPkg = validated.pkg.replace(/^\.\//, '');
  const hostPkgDir = path.resolve(resolvedRepo, relPkg);
  if (!realInside(resolvedRepo, hostPkgDir) || !fs.existsSync(hostPkgDir) || !fs.statSync(hostPkgDir).isDirectory()) {
    return {
      ok: false,
      pkg: null,
      exitCode: -1,
      status: 'rejected',
      output: `Target Go package directory does not exist in AMDL checkout: ${validated.pkg}`,
      sandboxed: true,
    };
  }
  if (fs.existsSync(path.join(hostPkgDir, REPRO_TEST_FILENAME))) {
    return {
      ok: false,
      pkg: null,
      exitCode: -1,
      status: 'rejected',
      output: `Refusing to shadow existing repository file ${validated.pkg}/${REPRO_TEST_FILENAME}.`,
      sandboxed: true,
    };
  }

  if (!hasWorkingBwrap()) {
    return {
      ok: false,
      pkg: validated.pkg,
      exitCode: -1,
      status: 'infra_error',
      output: 'bubblewrap (bwrap) sandbox is unavailable on this runner.',
      sandboxed: false,
    };
  }
  const goEnv = resolveGoEnv();
  if (!goEnv) {
    return {
      ok: false,
      pkg: validated.pkg,
      exitCode: -1,
      status: 'infra_error',
      output: 'Go toolchain is unavailable on this runner.',
      sandboxed: true,
    };
  }

  const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-intake-repro-'));
  try {
    fs.chmodSync(tmpDir, 0o700);
    const reproFileHost = path.join(tmpDir, REPRO_TEST_FILENAME);
    const overlayFileHost = path.join(tmpDir, 'overlay.json');
    const virtualTarget = `/work/amdl/${relPkg.split(path.sep).join('/')}/${REPRO_TEST_FILENAME}`;
    fs.writeFileSync(reproFileHost, validated.code, { encoding: 'utf8', mode: 0o600 });
    fs.writeFileSync(
      overlayFileHost,
      JSON.stringify({ Replace: { [virtualTarget]: `/repro/${REPRO_TEST_FILENAME}` } }),
      { encoding: 'utf8', mode: 0o600 },
    );

    const goArgs = [
      goEnv.goBin,
      'test',
      '-overlay=/repro/overlay.json',
      '-count=1',
      '-v',
      `-timeout=${REPRO_GO_TEST_TIMEOUT}`,
      '-run',
      validated.runFilter,
      validated.pkg,
    ];

    const res = await runBwrapGoCommand({
      amdlRoot: resolvedRepo,
      goEnv,
      goArgs,
      extraBwrapArgs: ['--ro-bind', tmpDir, '/repro'],
      useResourceCaps: true,
      timeoutMs,
    });
    const status = classifyReproTestStatus({
      timedOut: res.timedOut,
      exitCode: res.exitCode,
      output: res.output,
    });
    return {
      ok: status === 'passed',
      pkg: validated.pkg,
      exitCode: res.exitCode,
      status,
      output: res.output,
      sandboxed: res.sandboxed,
    };
  } finally {
    fs.rmSync(tmpDir, { recursive: true, force: true });
  }
}
