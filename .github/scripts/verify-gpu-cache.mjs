#!/usr/bin/env node
// Fail-closed local cache for automatic hardware-GPU verification (`make verify`
// / `verify-changed.mjs --gpu-auto`).
//
// A cache entry is keyed by a SHA-256 digest of every input that can affect
// `gpu-motion`, `gpu-banding`, or `gpu-visual-diff`:
//   - All tracked and untracked files in the transitive Go dependency closure
//     of `./apps/desktop`, `./apps/desktop/internal/app`, and
//     `./apps/desktop/internal/ui`, plus all `apps/desktop/**`, UI/GPU stamp
//     paths, local `replace`/`GOWORK` external packages, and gate/probe/config
//     files (`go.mod`, `go.sum`, `go.work`, `Makefile`, `scripts/ui-preview.sh`,
//     `.github/scripts/*`).
//   - The resolved baseline ref AND commit SHA (`baseRef`, `baseSha`).
//   - The local hardware GPU / driver / Vulkan ICD state and relevant render
//     and Go environment variables.
//   - The local tool binaries (`go`, `node`, `bash`, `motion-lint` and its
//     `motion-lint-src` source tree when present).
//
// Any missing, unreadable, degraded, skipped, failed, or concurrently mutated
// state fails closed (never reuses or writes a cached pass).
import { execFile, execFileSync } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import {
  accessSync,
  constants as fsConstants,
  existsSync,
  lstatSync,
  mkdirSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  realpathSync,
  renameSync,
  rmSync,
  statSync,
  writeFileSync,
} from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { promisify } from 'node:util';

import {
  computeWorkingTreeUiGpuFingerprint,
  isUiGpuStampFile,
} from './gpu-visual-gate.mjs';

const execFileAsync = promisify(execFile);

export const VERIFY_GPU_CACHE_SCHEMA = 'amdl-verify-gpu-cache-v1';
export const VERIFY_GPU_CACHE_DIRNAME = 'amdl-verify-gpu-cache';
const MAX_CACHED_ENTRIES = 32;

const GATE_PROBE_CONFIG_FILES = new Set([
  'go.mod',
  'go.sum',
  'go.work',
  'go.work.sum',
  'Makefile',
  'scripts/ui-preview.sh',
  '.github/scripts/verify-changed.mjs',
  '.github/scripts/verify-gpu-cache.mjs',
  '.github/scripts/gpu-visual-diff.mjs',
  '.github/scripts/gpu-visual-gate.mjs',
  '.github/scripts/changed-paths.mjs',
  '.github/scripts/auto-release.mjs',
]);

export const GPU_CACHE_ENV_KEYS = [
  'AMDL_GPU_DIFF_LOCALE',
  'AMDL_GPU_DIFF_SCALE',
  'AMDL_GPU_DIFF_SCENES',
  'AMDL_GPU_DIFF_THEME',
  'AMDL_SKIP_GPU_BANDING',
  'AMDL_SKIP_GPU_TESTS',
  'AMDL_VERIFY_UI_REGIONS',
  'CGO_CFLAGS',
  'CGO_ENABLED',
  'CGO_LDFLAGS',
  'CUDA_VISIBLE_DEVICES',
  'DRI_PRIME',
  'FONTCONFIG_FILE',
  'FONTCONFIG_PATH',
  'GALLIUM_DRIVER',
  'GOARCH',
  'GOEXPERIMENT',
  'GOFLAGS',
  'GOOS',
  'GOTOOLCHAIN',
  'GOWORK',
  'LIBGL_ALWAYS_SOFTWARE',
  'MESA_LOADER_DRIVER_OVERRIDE',
  'MESA_VK_DEVICE_SELECT',
  'MYGO_GPU',
  'MYGO_LOCALE',
  'MYGO_RENDERER',
  'NVIDIA_DRIVER_CAPABILITIES',
  'VK_ADD_LAYER_PATH',
  'VK_DRIVER_FILES',
  'VK_ICD_FILENAMES',
  'VK_INSTANCE_LAYERS',
  'VK_LAYER_PATH',
  'VK_LOADER_DRIVERS_DISABLE',
  'VK_LOADER_DRIVERS_SELECT',
  'VK_LOADER_LAYERS_DISABLE',
  'VK_LOADER_LAYERS_ENABLE',
  '__NV_PRIME_RENDER_OFFLOAD',
  '__VK_LAYER_NV_optimus',
];

const GO_ENV_FINGERPRINT_KEYS = [
  'GOOS',
  'GOARCH',
  'CGO_ENABLED',
  'GOWORK',
  'GOVERSION',
  'GOEXPERIMENT',
  'GOTOOLCHAIN',
  'GOFLAGS',
];

function toPosix(p) {
  return String(p || '').replaceAll('\\', '/').replace(/^\.\//, '').replace(/\/+$/, '');
}

function sha256Buffer(buf) {
  return createHash('sha256').update(buf).digest('hex');
}

function sha256Json(obj) {
  return createHash('sha256').update(JSON.stringify(obj)).digest('hex');
}

function isWithinDir(targetAbs, baseAbs) {
  const rel = path.relative(baseAbs, targetAbs);
  return rel === '' || (!rel.startsWith('..') && !path.isAbsolute(rel));
}

function parseConcatenatedJson(text) {
  const objs = [];
  let i = 0;
  const n = text.length;
  while (i < n) {
    while (i < n && text[i] !== '{') i++;
    if (i >= n) break;
    let depth = 0;
    let inStr = false;
    let esc = false;
    const start = i;
    for (; i < n; i++) {
      const ch = text[i];
      if (inStr) {
        if (esc) esc = false;
        else if (ch === '\\') esc = true;
        else if (ch === '"') inStr = false;
      } else if (ch === '"') {
        inStr = true;
      } else if (ch === '{') {
        depth++;
      } else if (ch === '}') {
        depth--;
        if (depth === 0) {
          objs.push(JSON.parse(text.slice(start, i + 1)));
          i++;
          break;
        }
      }
    }
  }
  return objs;
}

export function resolveDefaultBaseRef(cwd = process.cwd()) {
  for (const ref of ['origin/main', 'main', 'HEAD~1']) {
    try {
      execFileSync('git', ['rev-parse', '--verify', '--quiet', `${ref}^{commit}`], {
        cwd,
        stdio: 'ignore',
      });
      return ref;
    } catch {
      // try next candidate
    }
  }
  return null;
}

export function resolveVerifyGpuCacheDir(cwd = process.cwd(), env = process.env) {
  const override = String(env?.AMDL_VERIFY_GPU_CACHE_DIR || '').trim();
  if (override) {
    return path.resolve(cwd, override);
  }
  try {
    const commonDirRaw = execFileSync('git', ['rev-parse', '--git-common-dir'], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
    if (!commonDirRaw) return null;
    return path.resolve(cwd, commonDirRaw, VERIFY_GPU_CACHE_DIRNAME);
  } catch {
    return null;
  }
}

export function resolveExecutableInPath(cmd, env = process.env) {
  const name = String(cmd || '').trim();
  if (!name) return null;
  const check = (candidate) => {
    try {
      const st = statSync(candidate);
      if (!st.isFile()) return null;
      if (process.platform !== 'win32') {
        accessSync(candidate, fsConstants.X_OK);
      }
      return {
        resolvedPath: path.resolve(candidate),
        realPath: realpathSync(candidate),
      };
    } catch {
      return null;
    }
  };
  if (name.includes('/') || (process.platform === 'win32' && name.includes('\\'))) {
    return check(name);
  }
  const pathEnv = String(env?.PATH || '');
  for (const dir of pathEnv.split(path.delimiter)) {
    if (!dir) continue;
    const hit = check(path.join(dir, name));
    if (hit) return hit;
  }
  return null;
}

function hashFileEntry(absPath) {
  let lst;
  try {
    lst = lstatSync(absPath);
  } catch (err) {
    if (err && err.code === 'ENOENT') {
      return { ok: true, kind: 'deleted' };
    }
    return { ok: false, reason: `stat failed for ${absPath}: ${err.message}` };
  }
  if (lst.isSymbolicLink()) {
    try {
      const linkTarget = readlinkSync(absPath);
      const targetStat = statSync(absPath);
      if (!targetStat.isFile()) {
        return { ok: false, reason: `symlink ${absPath} does not resolve to regular file` };
      }
      return {
        ok: true,
        kind: 'symlink',
        target: linkTarget,
        exec: (targetStat.mode & 0o111) !== 0,
        sha256: sha256Buffer(readFileSync(absPath)),
      };
    } catch (err) {
      return { ok: false, reason: `unreadable symlink ${absPath}: ${err.message}` };
    }
  }
  if (lst.isFile()) {
    try {
      return {
        ok: true,
        kind: 'file',
        exec: (lst.mode & 0o111) !== 0,
        sha256: sha256Buffer(readFileSync(absPath)),
      };
    } catch (err) {
      return { ok: false, reason: `read failed for ${absPath}: ${err.message}` };
    }
  }
  return { ok: false, reason: `unsupported file type for ${absPath}` };
}

function hashDirectoryTree(rootDir, { skipDirs = new Set(['.git', 'node_modules']) } = {}) {
  const entries = [];
  const walk = (curDir, relPrefix) => {
    const dirents = readdirSync(curDir, { withFileTypes: true }).sort((a, b) =>
      a.name < b.name ? -1 : a.name > b.name ? 1 : 0,
    );
    for (const d of dirents) {
      if (d.isDirectory() && skipDirs.has(d.name)) continue;
      const abs = path.join(curDir, d.name);
      const rel = relPrefix ? `${relPrefix}/${d.name}` : d.name;
      if (d.isDirectory()) {
        walk(abs, rel);
      } else {
        const hashed = hashFileEntry(abs);
        if (!hashed.ok) return hashed;
        entries.push({ path: rel, ...hashed });
      }
    }
    return { ok: true };
  };
  const res = walk(rootDir, '');
  if (!res.ok) return res;
  return { ok: true, entries };
}

function readTrimmedFileIfExists(absPath) {
  try {
    if (!existsSync(absPath)) return null;
    return readFileSync(absPath, 'utf8').trim();
  } catch {
    return null;
  }
}

function extractStableVulkanSummary(stdout) {
  const lines = String(stdout || '').split(/\r?\n/);
  const kept = [];
  let section = '';
  for (const raw of lines) {
    const trimmed = raw.trim();
    if (!trimmed) continue;
    if (trimmed.startsWith('Vulkan Instance Version:')) {
      kept.push(trimmed);
      continue;
    }
    if (trimmed.startsWith('Instance Layers:')) {
      section = 'layers';
      kept.push(trimmed);
      continue;
    }
    if (trimmed === 'Devices:') {
      section = 'devices';
      kept.push(trimmed);
      continue;
    }
    if (trimmed.startsWith('Instance Extensions:') || trimmed.startsWith('Groups:') || trimmed.startsWith('Presentable Surfaces:')) {
      section = 'other';
      continue;
    }
    if (section === 'layers') {
      if (/^[-=]+$/.test(trimmed)) continue;
      kept.push(trimmed);
    } else if (section === 'devices') {
      if (/^[-=]+$/.test(trimmed)) continue;
      if (
        /^GPU\d+:$/.test(trimmed) ||
        /^(?:apiVersion|driverVersion|vendorID|deviceID|deviceType|deviceName|driverID|driverName|driverInfo|conformanceVersion|deviceUUID|driverUUID)\s*=/.test(trimmed)
      ) {
        kept.push(trimmed);
      }
    }
  }
  return kept;
}

export async function probeLocalGpuDriverEnv({ env = process.env } = {}) {
  const info = {
    platform: process.platform,
    arch: process.arch,
    release: os.release(),
  };

  if (process.platform === 'linux') {
    let renderNodes = [];
    try {
      if (existsSync('/dev/dri')) {
        renderNodes = readdirSync('/dev/dri')
          .filter((name) => /^renderD\d+$/.test(name))
          .sort();
      }
    } catch (err) {
      return { ok: false, reason: `unable to inspect /dev/dri: ${err.message}` };
    }
    if (renderNodes.length === 0) {
      return { ok: false, reason: 'no /dev/dri/renderD* device' };
    }

    const drmDevices = [];
    for (const node of renderNodes) {
      const devDir = `/sys/class/drm/${node}/device`;
      const fields = {};
      for (const f of ['vendor', 'device', 'subsystem_vendor', 'subsystem_device', 'revision', 'uevent']) {
        const val = readTrimmedFileIfExists(path.join(devDir, f));
        if (val !== null) fields[f] = val;
      }
      drmDevices.push({ node, fields });
    }
    info.drmDevices = drmDevices;

    const nvidiaVersion = readTrimmedFileIfExists('/proc/driver/nvidia/version');
    if (nvidiaVersion !== null) {
      info.nvidiaVersion = nvidiaVersion;
    }

    const icdEntries = [];
    const seenIcd = new Set();
    const recordIcdPath = (candidate) => {
      const abs = path.resolve(candidate);
      if (seenIcd.has(abs)) return;
      seenIcd.add(abs);
      if (!existsSync(abs)) {
        icdEntries.push({ path: abs, kind: 'missing' });
        return;
      }
      try {
        const st = statSync(abs);
        if (st.isDirectory()) {
          for (const name of readdirSync(abs).filter((n) => n.endsWith('.json')).sort()) {
            recordIcdPath(path.join(abs, name));
          }
        } else if (st.isFile()) {
          icdEntries.push({ path: abs, kind: 'file', sha256: sha256Buffer(readFileSync(abs)) });
        }
      } catch (err) {
        icdEntries.push({ path: abs, kind: 'error', message: err.message });
      }
    };
    const xdgDataHome = env.XDG_DATA_HOME || path.join(os.homedir(), '.local/share');
    for (const dir of ['/usr/share/vulkan/icd.d', '/etc/vulkan/icd.d', path.join(xdgDataHome, 'vulkan/icd.d')]) {
      if (existsSync(dir)) recordIcdPath(dir);
    }
    for (const key of ['VK_ICD_FILENAMES', 'VK_DRIVER_FILES']) {
      const raw = String(env[key] || '').trim();
      if (!raw) continue;
      for (const entry of raw.split(path.delimiter).filter(Boolean)) {
        recordIcdPath(entry);
      }
    }
    icdEntries.sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
    info.vulkanIcds = icdEntries;

    const vkInfoBin = resolveExecutableInPath('vulkaninfo', env);
    if (vkInfoBin) {
      try {
        const { stdout } = await execFileAsync(vkInfoBin.realPath, ['--summary'], {
          env,
          timeout: 5000,
          maxBuffer: 4 * 1024 * 1024,
        });
        const summary = extractStableVulkanSummary(stdout);
        const hasGpu = summary.some((line) => /^GPU\d+:$/.test(line));
        if (!hasGpu) {
          return { ok: false, reason: 'vulkaninfo --summary reported no GPU devices' };
        }
        info.vulkanSummary = summary;
      } catch (err) {
        return { ok: false, reason: `vulkaninfo --summary failed: ${err.message}` };
      }
    }

    const hasDrmMeta = drmDevices.some((d) => Object.keys(d.fields).length > 0);
    if (!hasDrmMeta && !info.vulkanSummary) {
      return { ok: false, reason: 'unable to fingerprint hardware GPU or driver state' };
    }
    return { ok: true, fingerprint: sha256Json(info) };
  }

  if (process.platform === 'darwin') {
    try {
      const [{ stdout: swVers }, { stdout: displays }] = await Promise.all([
        execFileAsync('sw_vers', [], { env, timeout: 5000 }),
        execFileAsync('system_profiler', ['SPDisplaysDataType'], { env, timeout: 10000, maxBuffer: 4 * 1024 * 1024 }),
      ]);
      if (!swVers.trim() || !displays.trim()) {
        return { ok: false, reason: 'empty macOS GPU/OS profile' };
      }
      info.swVers = swVers.trim();
      info.displays = displays.trim();
      return { ok: true, fingerprint: sha256Json(info) };
    } catch (err) {
      return { ok: false, reason: `macOS GPU probe failed: ${err.message}` };
    }
  }

  return { ok: false, reason: `unsupported platform for auto GPU cache: ${process.platform}` };
}

export async function probeLocalToolsEnv({ goBin = 'go', goBuildFlags = [], env = process.env } = {}) {
  const goResolved = resolveExecutableInPath(goBin, env);
  if (!goResolved) {
    return { ok: false, reason: `go binary not found: ${goBin}` };
  }
  let goVersion = '';
  try {
    const { stdout } = await execFileAsync(goResolved.realPath, ['version'], { env, timeout: 5000 });
    goVersion = stdout.trim();
  } catch (err) {
    return { ok: false, reason: `go version failed: ${err.message}` };
  }

  // `scripts/ui-preview.sh` invokes `go` from PATH directly, so track it too
  // whenever GO overrides the binary.
  let pathGo = null;
  if (goBin !== 'go') {
    const pathGoResolved = resolveExecutableInPath('go', env);
    if (!pathGoResolved) {
      return { ok: false, reason: 'go binary not found in PATH for ui-preview.sh' };
    }
    try {
      const { stdout } = await execFileAsync(pathGoResolved.realPath, ['version'], { env, timeout: 5000 });
      pathGo = { resolvedPath: pathGoResolved.resolvedPath, realPath: pathGoResolved.realPath, version: stdout.trim() };
    } catch (err) {
      return { ok: false, reason: `PATH go version failed: ${err.message}` };
    }
  }

  const bashResolved = resolveExecutableInPath('bash', env);
  if (!bashResolved) {
    return { ok: false, reason: 'bash not found in PATH' };
  }
  let bashVersion = '';
  try {
    const { stdout } = await execFileAsync(bashResolved.realPath, ['--version'], { env, timeout: 5000 });
    bashVersion = stdout.split(/\r?\n/)[0]?.trim() || '';
  } catch (err) {
    return { ok: false, reason: `bash --version failed: ${err.message}` };
  }

  const motionLintResolved = resolveExecutableInPath('motion-lint', env);
  if (!motionLintResolved) {
    return { ok: false, reason: 'motion-lint not found in PATH' };
  }
  const motionLintFile = hashFileEntry(motionLintResolved.realPath);
  if (!motionLintFile.ok) {
    return { ok: false, reason: `unable to hash motion-lint: ${motionLintFile.reason}` };
  }
  let motionLintSrcHash = null;
  const siblingSrcDir = path.join(path.dirname(motionLintResolved.realPath), 'motion-lint-src');
  if (existsSync(siblingSrcDir)) {
    try {
      if (statSync(siblingSrcDir).isDirectory()) {
        const tree = hashDirectoryTree(siblingSrcDir);
        if (!tree.ok) {
          return { ok: false, reason: `unable to hash motion-lint-src: ${tree.reason}` };
        }
        motionLintSrcHash = sha256Json(tree.entries);
      }
    } catch (err) {
      return { ok: false, reason: `unable to inspect motion-lint-src: ${err.message}` };
    }
  }

  let nodeRealPath = process.execPath;
  try {
    nodeRealPath = realpathSync(process.execPath);
  } catch {
    // keep execPath
  }

  const payload = {
    go: {
      resolvedPath: goResolved.resolvedPath,
      realPath: goResolved.realPath,
      version: goVersion,
      buildFlags: goBuildFlags,
    },
    pathGo,
    node: {
      realPath: nodeRealPath,
      version: process.version,
    },
    bash: {
      resolvedPath: bashResolved.resolvedPath,
      realPath: bashResolved.realPath,
      version: bashVersion,
    },
    motionLint: {
      resolvedPath: motionLintResolved.resolvedPath,
      realPath: motionLintResolved.realPath,
      file: motionLintFile,
      srcHash: motionLintSrcHash,
    },
  };
  return { ok: true, fingerprint: sha256Json(payload) };
}

export async function listVerifyGpuGoDeps({ cwd = process.cwd(), goBin = 'go', env = process.env } = {}) {
  try {
    const [envRes, listRes] = await Promise.all([
      execFileAsync(
        goBin,
        ['env', '-json', 'GOOS', 'GOARCH', 'CGO_ENABLED', 'GOWORK', 'GOVERSION', 'GOMODCACHE', 'GOROOT', 'GOEXPERIMENT', 'GOTOOLCHAIN', 'GOFLAGS'],
        { cwd, env, timeout: 15000, maxBuffer: 4 * 1024 * 1024 },
      ),
      execFileAsync(
        goBin,
        ['list', '-json', '-deps', '-test', './apps/desktop', './apps/desktop/internal/app', './apps/desktop/internal/ui'],
        { cwd, env, timeout: 30000, maxBuffer: 64 * 1024 * 1024 },
      ),
    ]);
    const goEnv = JSON.parse(envRes.stdout);
    const packages = parseConcatenatedJson(listRes.stdout);
    if (packages.length === 0) {
      return { ok: false, reason: 'go list returned no packages' };
    }
    return { ok: true, goEnv, packages };
  } catch (err) {
    return { ok: false, reason: `go list/env failed: ${err.message}` };
  }
}

function collectLocalExternalFileHashes(packages, { repoRootReal, goRootReal, goModCacheReal }) {
  const externalRecords = [];
  const localModuleDirs = new Set();
  const seenPkgDirs = new Set();

  for (const pkg of packages) {
    if (!pkg || !pkg.ImportPath) continue;
    let dirReal = '';
    if (pkg.Dir) {
      try {
        dirReal = realpathSync(pkg.Dir);
      } catch {
        return { ok: false, reason: `dependency package dir unreadable: ${pkg.Dir}` };
      }
    }
    if (dirReal && isWithinDir(dirReal, repoRootReal)) {
      continue;
    }
    if (dirReal && goRootReal && isWithinDir(dirReal, goRootReal)) {
      continue;
    }

    const mod = pkg.Module || null;
    externalRecords.push({
      importPath: pkg.ImportPath,
      modulePath: mod?.Path || '',
      moduleVersion: mod?.Version || '',
      replacePath: mod?.Replace?.Path || '',
      replaceVersion: mod?.Replace?.Version || '',
    });

    const inModCache = Boolean(dirReal && goModCacheReal && isWithinDir(dirReal, goModCacheReal));
    if (dirReal && !inModCache && !seenPkgDirs.has(dirReal)) {
      seenPkgDirs.add(dirReal);
      const fileFields = [
        'GoFiles',
        'CgoFiles',
        'TestGoFiles',
        'XTestGoFiles',
        'EmbedFiles',
        'SFiles',
        'HFiles',
        'CFiles',
        'CXXFiles',
        'MFiles',
        'SwigFiles',
        'SwigCXXFiles',
        'SysoFiles',
      ];
      const names = new Set();
      for (const field of fileFields) {
        for (const f of pkg[field] || []) names.add(f);
      }
      const hashedFiles = [];
      for (const name of [...names].sort()) {
        const hashed = hashFileEntry(path.join(dirReal, name));
        if (!hashed.ok) return hashed;
        hashedFiles.push({ name, ...hashed });
      }
      externalRecords.push({
        localPkgDir: dirReal,
        files: hashedFiles,
      });
      if (mod?.Dir) {
        try {
          localModuleDirs.add(realpathSync(mod.Dir));
        } catch {
          return { ok: false, reason: `local dependency module dir unreadable: ${mod.Dir}` };
        }
      }
    }
  }

  for (const modDir of [...localModuleDirs].sort()) {
    for (const meta of ['go.mod', 'go.sum']) {
      const abs = path.join(modDir, meta);
      if (existsSync(abs)) {
        const hashed = hashFileEntry(abs);
        if (!hashed.ok) return hashed;
        externalRecords.push({ localModFile: abs, ...hashed });
      }
    }
  }

  externalRecords.sort((a, b) => {
    const ka = JSON.stringify(a);
    const kb = JSON.stringify(b);
    return ka < kb ? -1 : ka > kb ? 1 : 0;
  });
  return { ok: true, records: externalRecords };
}

export async function computeVerifyGpuSnapshot({
  cwd = process.cwd(),
  goBin = undefined,
  goBuildFlags = undefined,
  env = process.env,
  baseRef = undefined,
  listGoDeps = listVerifyGpuGoDeps,
  probeGpuEnv = probeLocalGpuDriverEnv,
  probeTools = probeLocalToolsEnv,
} = {}) {
  const resolvedGoBin = goBin ?? (env.GO || 'go');
  const resolvedGoBuildFlags =
    goBuildFlags ?? String(env.GO_BUILD_FLAGS ?? '-trimpath').trim().split(/\s+/).filter(Boolean);
  let repoRootReal;
  try {
    const top = execFileSync('git', ['rev-parse', '--show-toplevel'], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
    if (!top) return { ok: false, reason: 'git top-level directory unavailable' };
    repoRootReal = realpathSync(top);
  } catch (err) {
    return { ok: false, reason: `git top-level unavailable: ${err.message}` };
  }

  const resolvedBaseRef = baseRef === undefined ? resolveDefaultBaseRef(cwd) : baseRef;
  if (!resolvedBaseRef) {
    return { ok: false, reason: 'no baseline ref available' };
  }
  let baseSha = '';
  try {
    baseSha = execFileSync('git', ['rev-parse', '--verify', `${resolvedBaseRef}^{commit}`], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
  } catch {
    return { ok: false, reason: `unable to resolve baseline ref ${resolvedBaseRef}` };
  }
  if (!/^[0-9a-f]{40}$/i.test(baseSha)) {
    return { ok: false, reason: `invalid baseline SHA for ${resolvedBaseRef}` };
  }

  const uiTreeFingerprint = computeWorkingTreeUiGpuFingerprint(cwd);
  if (!uiTreeFingerprint || !/^[0-9a-f]{64}$/i.test(uiTreeFingerprint)) {
    return { ok: false, reason: 'unable to compute ui-tree fingerprint' };
  }

  const [depsRes, gpuRes, toolsRes] = await Promise.all([
    Promise.resolve(listGoDeps({ cwd: repoRootReal, goBin: resolvedGoBin, env })),
    Promise.resolve(probeGpuEnv({ env })),
    Promise.resolve(probeTools({ goBin: resolvedGoBin, goBuildFlags: resolvedGoBuildFlags, env })),
  ]);

  if (!depsRes?.ok) return { ok: false, reason: depsRes?.reason || 'go dependency probe failed' };
  if (!gpuRes?.ok) return { ok: false, reason: gpuRes?.reason || 'GPU/driver probe failed' };
  if (!toolsRes?.ok) return { ok: false, reason: toolsRes?.reason || 'tool environment probe failed' };

  const inRepoPkgDirs = new Set();
  for (const pkg of depsRes.packages || []) {
    if (!pkg?.Dir) continue;
    let dirReal;
    try {
      dirReal = realpathSync(pkg.Dir);
    } catch {
      return { ok: false, reason: `package dir unreadable: ${pkg.Dir}` };
    }
    if (isWithinDir(dirReal, repoRootReal)) {
      const rel = toPosix(path.relative(repoRootReal, dirReal));
      inRepoPkgDirs.add(rel);
    }
  }

  let lsFilesRaw = '';
  try {
    lsFilesRaw = execFileSync('git', ['ls-files', '-z', '--cached', '--others', '--exclude-standard'], {
      cwd: repoRootReal,
      encoding: 'utf8',
      maxBuffer: 32 * 1024 * 1024,
      stdio: ['ignore', 'pipe', 'ignore'],
    });
  } catch (err) {
    return { ok: false, reason: `git ls-files failed: ${err.message}` };
  }

  const selectedRepoFiles = new Set();
  const matchesPkgDir = (rel) => {
    for (const dir of inRepoPkgDirs) {
      if (dir === '') {
        if (!rel.includes('/')) return true;
      } else if (rel.startsWith(`${dir}/`)) {
        return true;
      }
    }
    return false;
  };

  for (const rawRel of lsFilesRaw.split('\0')) {
    const rel = toPosix(rawRel);
    if (!rel) continue;
    if (
      rel.startsWith('apps/desktop/') ||
      isUiGpuStampFile(rel) ||
      GATE_PROBE_CONFIG_FILES.has(rel) ||
      matchesPkgDir(rel)
    ) {
      selectedRepoFiles.add(rel);
    }
  }

  // Explicitly check gitignored workspace/config files and pinned font files on disk.
  for (const extraRel of ['go.work', 'go.work.sum']) {
    if (existsSync(path.join(repoRootReal, extraRel))) {
      selectedRepoFiles.add(extraRel);
    }
  }
  const fontsDir = path.join(repoRootReal, 'apps/desktop/internal/ui/fonts');
  if (existsSync(fontsDir)) {
    try {
      const walkFonts = (dir, prefix) => {
        for (const d of readdirSync(dir, { withFileTypes: true })) {
          const abs = path.join(dir, d.name);
          const rel = `${prefix}/${d.name}`;
          if (d.isDirectory()) walkFonts(abs, rel);
          else selectedRepoFiles.add(rel);
        }
      };
      walkFonts(fontsDir, 'apps/desktop/internal/ui/fonts');
    } catch (err) {
      return { ok: false, reason: `unable to scan UI fonts dir: ${err.message}` };
    }
  }

  const repoFileEntries = [];
  for (const rel of [...selectedRepoFiles].sort()) {
    const hashed = hashFileEntry(path.join(repoRootReal, rel));
    if (!hashed.ok) return { ok: false, reason: hashed.reason };
    repoFileEntries.push({ path: rel, ...hashed });
  }

  // If GOWORK points to an external file, hash it explicitly.
  let externalGoWork = null;
  const goWorkPath = String(depsRes.goEnv?.GOWORK || '').trim();
  if (goWorkPath && goWorkPath !== 'off') {
    const absGoWork = path.resolve(repoRootReal, goWorkPath);
    if (!isWithinDir(absGoWork, repoRootReal)) {
      const hashed = hashFileEntry(absGoWork);
      if (!hashed.ok) return { ok: false, reason: `GOWORK unreadable: ${hashed.reason}` };
      const sumPath = `${absGoWork}.sum`;
      const sumHashed = existsSync(sumPath) ? hashFileEntry(sumPath) : null;
      if (sumHashed && !sumHashed.ok) return { ok: false, reason: sumHashed.reason };
      externalGoWork = { path: absGoWork, file: hashed, sum: sumHashed };
    }
  }

  const safeReal = (p) => {
    if (!p) return '';
    try {
      return realpathSync(p);
    } catch {
      return path.resolve(p);
    }
  };
  const externalDeps = collectLocalExternalFileHashes(depsRes.packages || [], {
    repoRootReal,
    goRootReal: safeReal(depsRes.goEnv?.GOROOT),
    goModCacheReal: safeReal(depsRes.goEnv?.GOMODCACHE),
  });
  if (!externalDeps.ok) {
    return { ok: false, reason: externalDeps.reason };
  }

  const filteredGoEnv = {};
  for (const k of GO_ENV_FINGERPRINT_KEYS) {
    filteredGoEnv[k] = depsRes.goEnv?.[k] ?? '';
  }

  const envSnapshot = {};
  for (const k of GPU_CACHE_ENV_KEYS) {
    envSnapshot[k] = Object.prototype.hasOwnProperty.call(env, k) ? String(env[k]) : null;
  }

  const key = sha256Json({
    schema: VERIFY_GPU_CACHE_SCHEMA,
    baseRef: resolvedBaseRef,
    baseSha,
    uiTreeFingerprint,
    goBuildFlags: resolvedGoBuildFlags,
    goEnv: filteredGoEnv,
    env: envSnapshot,
    gpuEnv: gpuRes.fingerprint,
    toolsEnv: toolsRes.fingerprint,
    repoFiles: repoFileEntries,
    externalGoWork,
    externalDeps: externalDeps.records,
  });

  return {
    ok: true,
    key,
    baseRef: resolvedBaseRef,
    baseSha,
    uiTreeFingerprint,
    repoRoot: repoRootReal,
  };
}

export function isValidVerifiedGpuCacheEntry(entry, expectedSnapshot = null) {
  if (!entry || typeof entry !== 'object') return false;
  if (entry.version !== 1) return false;
  if (entry.schema !== VERIFY_GPU_CACHE_SCHEMA) return false;
  if (typeof entry.key !== 'string' || !/^[0-9a-f]{64}$/.test(entry.key)) return false;
  if (entry.status !== 'passed') return false;
  if (entry.complete !== true) return false;
  if (entry.degraded !== false) return false;
  if (entry.skipped !== false) return false;
  if (typeof entry.gpu !== 'string' || !entry.gpu.trim() || entry.gpu.trim().toUpperCase() === 'CPU') return false;
  if (typeof entry.baseRef !== 'string' || !entry.baseRef.trim()) return false;
  if (typeof entry.baseSha !== 'string' || !/^[0-9a-f]{40}$/i.test(entry.baseSha)) return false;
  if (typeof entry.uiTreeFingerprint !== 'string' || !/^[0-9a-f]{64}$/i.test(entry.uiTreeFingerprint)) return false;
  if (typeof entry.verifiedAt !== 'string' || !entry.verifiedAt.trim()) return false;

  const checks = entry.checks;
  if (!checks || typeof checks !== 'object') return false;
  if (checks.gpuMotion !== 'passed') return false;
  if (checks.gpuBanding !== 'passed') return false;
  if (checks.gpuVisualDiff !== 'passed') return false;
  if (checks.gpuVisualDiffMode !== 'base-vs-head') return false;
  if (!Number.isInteger(checks.gpuVisualDiffScenes) || checks.gpuVisualDiffScenes <= 0) return false;
  if (checks.gpuVisualDiffFail !== 0) return false;

  if (expectedSnapshot) {
    if (!expectedSnapshot.ok) return false;
    if (entry.key !== expectedSnapshot.key) return false;
    if (entry.baseRef !== expectedSnapshot.baseRef) return false;
    if (entry.baseSha !== expectedSnapshot.baseSha) return false;
    if (entry.uiTreeFingerprint !== expectedSnapshot.uiTreeFingerprint) return false;
  }
  return true;
}

export function readVerifiedGpuCacheEntry(cacheDir, snapshot, { stamps = null } = {}) {
  if (!cacheDir || !snapshot?.ok || !snapshot.key) return null;
  const entryPath = path.join(cacheDir, `${snapshot.key}.json`);
  if (!existsSync(entryPath)) return null;
  let parsed;
  try {
    parsed = JSON.parse(readFileSync(entryPath, 'utf8'));
  } catch {
    return null;
  }
  if (!isValidVerifiedGpuCacheEntry(parsed, snapshot)) {
    return null;
  }
  if (Array.isArray(stamps)) {
    const matchingStamp = stamps.find(
      (s) =>
        s &&
        s.fingerprint === snapshot.uiTreeFingerprint &&
        typeof s.gpu === 'string' &&
        s.gpu.trim().length > 0 &&
        s.gpu.trim().toUpperCase() !== 'CPU' &&
        s.gpu.trim() === parsed.gpu.trim(),
    );
    if (!matchingStamp) {
      return null;
    }
  }
  return parsed;
}

export function writeVerifiedGpuCacheEntry(cacheDir, entry) {
  if (!cacheDir || !isValidVerifiedGpuCacheEntry(entry)) return false;
  try {
    mkdirSync(cacheDir, { recursive: true });
    const finalPath = path.join(cacheDir, `${entry.key}.json`);
    const tmpPath = path.join(
      cacheDir,
      `.tmp-${entry.key.slice(0, 16)}-${process.pid}-${randomBytes(6).toString('hex')}.json`,
    );
    writeFileSync(tmpPath, JSON.stringify(entry, null, 2) + '\n', 'utf8');
    renameSync(tmpPath, finalPath);
    pruneCacheDir(cacheDir);
    return true;
  } catch {
    return false;
  }
}

function pruneCacheDir(cacheDir) {
  try {
    const files = readdirSync(cacheDir)
      .filter((name) => /^[0-9a-f]{64}\.json$/.test(name))
      .map((name) => {
        const abs = path.join(cacheDir, name);
        try {
          return { abs, mtimeMs: statSync(abs).mtimeMs };
        } catch {
          return null;
        }
      })
      .filter(Boolean)
      .sort((a, b) => b.mtimeMs - a.mtimeMs);
    for (const stale of files.slice(MAX_CACHED_ENTRIES)) {
      rmSync(stale.abs, { force: true });
    }
  } catch {
    // best-effort cleanup
  }
}
