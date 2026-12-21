#!/usr/bin/env node
// Runs a fast, change-scoped local verification gate before a commit or PR.
//
// Compared to full `make verify`, `make verify-changed` inspects the files
// touched relative to the base branch (default: origin/main) plus working-tree
// changes, reuses changed-paths.mjs for light-only paths, and uses `go list`
// reverse dependencies to run only affected Go vet/staticcheck/test packages
// and relevant Node test suites while keeping cheap repo-wide invariants
// (gofmt on touched files, tools/repocheck, cross-OS/WASM vet, i18n-check,
// and compile-only verification of heavy desktop UI test suites).
//
// Usage:
//   node .github/scripts/verify-changed.mjs [--base <ref>] [--dry-run] [--all]
//   node .github/scripts/verify-changed.mjs --files a.go,b.md --dry-run
import { execFileSync, spawn } from 'node:child_process';
import { createHash } from 'node:crypto';
import { existsSync, globSync, lstatSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { classify } from './changed-paths.mjs';

const MODULE_PATH = 'amdl';
const STATICCHECK_VERSION = process.env.STATICCHECK_VERSION || 'v0.8.2';
const GO_BIN = process.env.GO || 'go';
const GO_BUILD_FLAGS = (process.env.GO_BUILD_FLAGS ?? '-trimpath').trim().split(/\s+/).filter(Boolean);

// Files whose edits can affect the entire build/test/lint matrix; fall back to
// full `make verify` whenever any of them change.
const FULL_VERIFY_PATTERNS = [
  /^go\.(mod|sum)$/,
  /^Makefile$/,
  /^staticcheck\.conf$/,
  /^\.github\/workflows\/ci\.yml$/,
  /^\.github\/workflows\/main\.yml$/,
  /^\.github\/scripts\/changed-paths\.mjs$/,
  /^\.github\/scripts\/verify-changed\.mjs$/,
];

// Heavy desktop software-rasterization test packages (~45s + ~11s). We always
// compile-check their tests (`go test -run ^$`) when reverse dependencies reach
// them, and only execute them when changes touch UI/rendering/theme/locale
// inputs that actually affect desktop visual behavior.
export const HEAVY_UI_RENDER_PKGS = new Set([
  'amdl/apps/desktop/internal/ui',
  'amdl/apps/desktop/internal/golden',
]);

const UI_RENDER_TRIGGER_PATTERNS = [
  /^apps\/desktop\/internal\/(ui|golden|widgets|motion|artwork|testkit)\//,
  /^apps\/desktop\/internal\/app\/(?:preview[^/]*|gpu_motion_test)\.go$/,
  /^apps\/desktop\/locales\//,
  /^apps\/desktop\/internal\/mode\//,
  /^internal\/(themes|demo|fontpack)\//,
];

// Production UI / motion / rendering / theme / preview paths (plus the hardware
// GPU motion test itself) covered by the local pre-push GPU verification stamp.
export const UI_GPU_STAMP_PATTERNS = [
  /^apps\/desktop\/internal\/(ui|widgets|motion|artwork|testkit|mode)\//,
  /^apps\/desktop\/internal\/app\/(?:preview[^/]*|gpu_motion_test)\.go$/,
  /^apps\/desktop\/locales\//,
  /^internal\/themes\//,
];

export const UI_GPU_STAMP_FILENAME = 'amdl-ui-visual-stamps.json';

export function isUiGpuStampFile(file) {
  const rel = String(file || '').trim().replaceAll('\\', '/').replace(/^\.\//, '');
  if (!rel) return false;
  if (rel.endsWith('_test.go') && rel !== 'apps/desktop/internal/app/gpu_motion_test.go') {
    return false;
  }
  return UI_GPU_STAMP_PATTERNS.some((re) => re.test(rel));
}

export function gitBlobSha1(buf) {
  return createHash('sha1')
    .update(`blob ${buf.length}\0`)
    .update(buf)
    .digest('hex');
}

export function computeUiGpuFingerprintFromEntries(entries) {
  const sorted = [...entries].sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
  const h = createHash('sha256');
  for (const { path: rel, blobSha } of sorted) {
    h.update(`${rel}\0${blobSha}\n`);
  }
  return h.digest('hex');
}

export function computeWorkingTreeUiGpuFingerprint(cwd = process.cwd()) {
  let raw = '';
  try {
    raw = execFileSync('git', ['ls-files', '-z', '--cached', '--others', '--exclude-standard'], {
      cwd,
      encoding: 'utf8',
      maxBuffer: 16 * 1024 * 1024,
      stdio: ['ignore', 'pipe', 'ignore'],
    });
  } catch {
    return null;
  }
  const files = raw.split('\0').filter((f) => isUiGpuStampFile(f));
  const entries = [];
  for (const rel of files) {
    const abs = path.join(cwd, rel);
    if (!existsSync(abs)) continue;
    try {
      const st = lstatSync(abs);
      if (!st.isFile()) continue;
      entries.push({ path: rel, blobSha: gitBlobSha1(readFileSync(abs)) });
    } catch {
      return null;
    }
  }
  return computeUiGpuFingerprintFromEntries(entries);
}

export function recordUiGpuVerificationStamp(mode, cwd = process.cwd()) {
  try {
    const fingerprint = computeWorkingTreeUiGpuFingerprint(cwd);
    if (!fingerprint) return false;
    const commonDirRaw = execFileSync('git', ['rev-parse', '--git-common-dir'], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
    if (!commonDirRaw) return false;
    const stampPath = path.resolve(cwd, commonDirRaw, UI_GPU_STAMP_FILENAME);
    let stamps = [];
    if (existsSync(stampPath)) {
      try {
        const parsed = JSON.parse(readFileSync(stampPath, 'utf8'));
        if (Array.isArray(parsed?.stamps)) stamps = parsed.stamps;
      } catch {}
    }
    const next = [
      { fingerprint, mode, at: new Date().toISOString() },
      ...stamps.filter((s) => s && s.fingerprint && s.fingerprint !== fingerprint),
    ].slice(0, 32);
    writeFileSync(stampPath, JSON.stringify({ version: 1, stamps: next }, null, 2) + '\n', 'utf8');
    return true;
  } catch {
    return false;
  }
}

// Non-Go / cross-package data files mapped directly to the Go packages that
// load or validate them.
const EXTRA_PACKAGE_MAPPINGS = [
  { pattern: /^internal\/api\/openapi\.yaml$/, pkgs: ['amdl/internal/api', 'amdl/internal/capability'] },
  { pattern: /^configs\//, pkgs: ['amdl/internal/config', 'amdl/internal/hooks', 'amdl/tools/repocheck'] },
  { pattern: /^apps\/amdl\/skill\//, pkgs: ['amdl/apps/amdl/skill', 'amdl/apps/amdl'] },
  { pattern: /^apps\/desktop\/locales\//, pkgs: ['amdl/apps/desktop/locales', 'amdl/apps/desktop/internal/ui', 'amdl/apps/desktop/internal/golden'] },
  { pattern: /^apps\/desktop\/web\//, pkgs: ['amdl/apps/desktop/web/build', 'amdl/apps/desktop'] },
];

// Node test suites keyed by the path patterns that affect them.
const NODE_TEST_SUITES = [
  {
    name: 'issue-intake',
    triggers: [
      /^\.github\/scripts\/issue-intake\//,
      /^\.github\/workflows\/issue-intake\.yml$/,
      /^\.github\/workflows\/upstream-watch\.yml$/,
      /^\.github\/workflows\/do-not-merge.*\.yml$/,
      /^\.github\/ISSUE_TEMPLATE\//,
    ],
    glob: '.github/scripts/issue-intake/*.test.mjs',
    env: { AMDL_SANDBOX_BWRAP_TEST: '1' },
  },
  {
    name: 'github-scripts',
    triggers: [
      /^\.github\/scripts\/[^/]+\.(mjs|js|sh)$/,
      /^\.github\/workflows\//,
      /^deploy\/server\/Dockerfile/,
    ],
    glob: '.github/scripts/*.test.mjs',
  },
  {
    name: 'claude-hooks',
    triggers: [/^\.claude\//],
    glob: '.claude/hooks/*.test.mjs',
  },
  {
    name: 'desktop-config',
    triggers: [/^apps\/desktop\/mygo\.config\./],
    glob: 'apps/desktop/*.test.mjs',
  },
  {
    name: 'console-js',
    triggers: [/^apps\/console\//],
    glob: 'apps/console/jstest/*.test.mjs',
  },
  {
    name: 'site',
    triggers: [/^apps\/site\//, /^internal\/capability\//],
    glob: 'apps/site/*.test.mjs',
  },
  {
    name: 'install',
    triggers: [/^deploy\/install\//],
    glob: 'deploy/install/*.test.mjs',
  },
  {
    name: 'packaging',
    triggers: [/^deploy\/packaging\//],
    glob: 'deploy/packaging/*.test.mjs',
  },
];

function toPosix(p) {
  return String(p || '').replaceAll('\\', '/').replace(/^\.\//, '').trim();
}

export function normalizeFiles(files) {
  return Array.from(new Set(files.map(toPosix).filter(Boolean))).sort();
}

// Parse concatenated JSON objects printed by `go list -json ./...`.
export function parseGoListJson(text) {
  const pkgs = [];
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
          pkgs.push(JSON.parse(text.slice(start, i + 1)));
          i++;
          break;
        }
      }
    }
  }
  return pkgs;
}

export function buildPackageGraph(goListEntries, rootDir = '') {
  const normalizedRoot = toPosix(rootDir).replace(/\/$/, '');
  const byImport = new Map();
  const byDir = new Map();

  for (const entry of goListEntries) {
    const importPath = entry.ImportPath;
    if (!importPath) continue;
    let relDir = '';
    if (importPath === MODULE_PATH) {
      relDir = '';
    } else if (importPath.startsWith(`${MODULE_PATH}/`)) {
      relDir = importPath.slice(MODULE_PATH.length + 1);
    } else if (entry.Dir && normalizedRoot) {
      const d = toPosix(entry.Dir);
      relDir = d.startsWith(`${normalizedRoot}/`) ? d.slice(normalizedRoot.length + 1) : '';
    }
    const deps = new Set([
      ...(entry.Imports || []),
      ...(entry.TestImports || []),
      ...(entry.XTestImports || []),
    ]);
    const hasTests = (entry.TestGoFiles?.length || 0) + (entry.XTestGoFiles?.length || 0) > 0;
    const info = { importPath, relDir, deps, hasTests };
    byImport.set(importPath, info);
    byDir.set(relDir, info);
  }

  const reverseDeps = new Map();
  for (const ip of byImport.keys()) reverseDeps.set(ip, new Set());
  for (const [ip, info] of byImport.entries()) {
    for (const dep of info.deps) {
      if (reverseDeps.has(dep)) reverseDeps.get(dep).add(ip);
    }
  }

  return { byImport, byDir, reverseDeps };
}

function importPathToRelSpec(importPath) {
  if (importPath === MODULE_PATH) return '.';
  if (importPath.startsWith(`${MODULE_PATH}/`)) return `./${importPath.slice(MODULE_PATH.length + 1)}`;
  return importPath;
}

function findOwningPackage(file, graph) {
  let dir = path.posix.dirname(file);
  while (true) {
    const key = dir === '.' ? '' : dir;
    if (graph.byDir.has(key)) return graph.byDir.get(key).importPath;
    if (!key) return null;
    const parent = path.posix.dirname(key);
    if (parent === key) return null;
    dir = parent;
  }
}

function computeReverseClosure(seeds, graph) {
  const seen = new Set(seeds);
  const queue = [...seeds];
  while (queue.length > 0) {
    const cur = queue.pop();
    for (const parent of graph.reverseDeps.get(cur) || []) {
      if (!seen.has(parent)) {
        seen.add(parent);
        queue.push(parent);
      }
    }
  }
  return seen;
}

function selectNodeSuites(files, resolveGlob) {
  const testFiles = new Set();
  const env = {};
  for (const f of files) {
    if (f.endsWith('.test.mjs')) testFiles.add(f);
  }
  for (const suite of NODE_TEST_SUITES) {
    if (files.some((f) => suite.triggers.some((re) => re.test(f)))) {
      for (const matched of resolveGlob(suite.glob)) testFiles.add(toPosix(matched));
      if (suite.env) Object.assign(env, suite.env);
    }
  }
  return { files: Array.from(testFiles).sort(), env };
}

// Pure planning function: returns an explicit verification plan for `files`.
export function planVerification(rawFiles, graph, opts = {}) {
  const files = normalizeFiles(rawFiles);
  const resolveGlob = opts.resolveGlob || ((pattern) => globSync(pattern));

  if (opts.forceFull) {
    return { mode: 'full', reason: '--all requested', files };
  }
  if (opts.unknownChanges) {
    return { mode: 'full', reason: 'changed files could not be determined', files };
  }
  if (files.length === 0) {
    return { mode: 'noop', reason: 'no changed files relative to base', files };
  }

  for (const f of files) {
    if (FULL_VERIFY_PATTERNS.some((re) => re.test(f))) {
      return { mode: 'full', reason: `global build/gate file changed: ${f}`, files };
    }
  }

  const nodeSelection = selectNodeSuites(files, resolveGlob);
  const ciClass = classify(files);

  // Pure light-only changes (docs, website, console, issue-intake, .claude).
  if (!ciClass.go) {
    const runRepocheck = files.some((f) =>
      f.endsWith('.md') ||
      f.startsWith('docs/') ||
      f.startsWith('apps/console/') ||
      f.startsWith('.github/') ||
      f === 'LICENSE',
    );
    const goTestPkgs = [];
    if (runRepocheck) goTestPkgs.push('./tools/repocheck');
    if (files.some((f) => f.startsWith('apps/console/'))) goTestPkgs.push('./apps/console/...');

    return {
      mode: 'light',
      reason: 'only light paths touched (docs/site/console/scripts)',
      files,
      fmtFiles: [],
      vetHostPkgs: [],
      vetCrossOS: false,
      vetWasm: false,
      mygoVet: false,
      i18nCheck: false,
      gpuVisual: false,
      lintPkgs: [],
      testRunPkgs: goTestPkgs,
      testCompileOnlyPkgs: [],
      nodeTestFiles: nodeSelection.files,
      nodeTestEnv: nodeSelection.env,
    };
  }

  // Go-affecting changes: resolve directly touched Go packages.
  const seedPkgs = new Set();
  const unmappedGoAffecting = [];
  for (const f of files) {
    if (!classify([f]).go) continue; // light file alongside Go changes
    let mapped = false;
    for (const extra of EXTRA_PACKAGE_MAPPINGS) {
      if (extra.pattern.test(f)) {
        for (const p of extra.pkgs) {
          if (graph.byImport.has(p)) seedPkgs.add(p);
        }
        mapped = true;
      }
    }
    const owner = findOwningPackage(f, graph);
    if (owner) {
      seedPkgs.add(owner);
      mapped = true;
    }
    if (!mapped) {
      unmappedGoAffecting.push(f);
    }
  }

  if (unmappedGoAffecting.length > 0 || seedPkgs.size === 0) {
    return {
      mode: 'full',
      reason: `unmapped non-light file(s): ${unmappedGoAffecting.join(', ') || 'none'}`,
      files,
    };
  }

  const affected = computeReverseClosure(seedPkgs, graph);
  const runHeavyUI = files.some((f) => UI_RENDER_TRIGGER_PATTERNS.some((re) => re.test(f)));

  const affectedList = Array.from(affected).sort();
  const affectedSpecs = affectedList.map(importPathToRelSpec);
  const affectedBackendSpecs = affectedList
    .filter((ip) => ip.startsWith(`${MODULE_PATH}/internal/`) || ip === `${MODULE_PATH}/apps/amdl` || ip.startsWith(`${MODULE_PATH}/apps/amdl/`))
    .map(importPathToRelSpec);
  const affectedDesktopSpecs = affectedList
    .filter((ip) => ip === `${MODULE_PATH}/apps/desktop` || ip.startsWith(`${MODULE_PATH}/apps/desktop/`))
    .map(importPathToRelSpec);

  const testRunSet = new Set();
  const testCompileOnlySet = new Set();
  for (const ip of affectedList) {
    const info = graph.byImport.get(ip);
    if (!info?.hasTests) continue;
    if (HEAVY_UI_RENDER_PKGS.has(ip) && !runHeavyUI) {
      testCompileOnlySet.add(importPathToRelSpec(ip));
    } else {
      testRunSet.add(importPathToRelSpec(ip));
    }
  }
  if (graph.byImport.has(`${MODULE_PATH}/tools/repocheck`)) {
    testRunSet.add('./tools/repocheck');
  }

  const fmtFiles = files.filter((f) => f.endsWith('.go'));
  const touchesDesktop = affectedDesktopSpecs.length > 0;
  const touchesBackend = affectedBackendSpecs.length > 0;

  return {
    mode: 'scoped',
    reason: `scoped to ${seedPkgs.size} touched package(s) -> ${affectedList.length} affected (${runHeavyUI ? 'including' : 'compile-only'} heavy UI render tests)`,
    files,
    touchedPkgs: Array.from(seedPkgs).map(importPathToRelSpec).sort(),
    fmtFiles,
    vetHostPkgs: affectedSpecs,
    vetCrossOS: touchesBackend,
    vetWasm: touchesDesktop,
    mygoVet: touchesDesktop,
    i18nCheck: touchesDesktop,
    gpuVisual: runHeavyUI,
    lintPkgs: affectedSpecs,
    testRunPkgs: Array.from(testRunSet).sort(),
    testCompileOnlyPkgs: Array.from(testCompileOnlySet).sort(),
    nodeTestFiles: nodeSelection.files,
    nodeTestEnv: nodeSelection.env,
  };
}

function gitLines(args) {
  const out = execFileSync('git', args, { encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] });
  return out.split('\n').map((s) => s.trim()).filter(Boolean);
}

function resolveDefaultBase() {
  for (const ref of ['origin/main', 'main', 'HEAD~1']) {
    try {
      execFileSync('git', ['rev-parse', '--verify', '--quiet', ref], { stdio: 'ignore' });
      return ref;
    } catch {
      // try next candidate
    }
  }
  return null;
}

function collectChangedFiles(baseRef) {
  const base = baseRef || resolveDefaultBase();
  if (!base) return { unknown: true, base: null, files: [] };
  try {
    const committed = gitLines(['diff', '--name-only', `${base}...HEAD`]);
    const unstaged = gitLines(['diff', '--name-only']);
    const staged = gitLines(['diff', '--name-only', '--cached']);
    const untracked = gitLines(['ls-files', '--others', '--exclude-standard']);
    return { unknown: false, base, untracked, files: normalizeFiles([...committed, ...unstaged, ...staged, ...untracked]) };
  } catch {
    return { unknown: true, base, files: [] };
  }
}

// A local hint, not a lint rule. Prefer silence for mixed virtual-clock files.
export function needsWaitExample(source, additions = source) {
  return !/"testing\/synctest"/.test(source) && /^[ \t]*time\.Sleep\s*\(/m.test(additions);
}

function suggestWaitExample({ base, files, untracked }) {
  try {
    for (const file of files) {
      if (!file.endsWith('_test.go') || !lstatSync(file, { throwIfNoEntry: false })?.isFile()) continue;
      const source = readFileSync(file, 'utf8');
      if (!needsWaitExample(source)) continue;
      if (!untracked.includes(file)) {
        const added = gitLines(['diff', '--merge-base', base, '--no-color', '--no-ext-diff', '-U0', '--', file])
          .filter(line => line.startsWith('+')).map(line => line.slice(1)).join('\n');
        if (!needsWaitExample(source, added)) continue;
      }
      console.warn(`Tip: new time.Sleep in ${file}. Waiting for state? See CONTRIBUTING.md#test-examples (channels, virtual time, testwait.Until).`);
      return;
    }
  } catch (err) {
    console.warn(`Test example hint unavailable: ${err.message}`);
  }
}

function loadRepoGraph() {
  const rootDir = execFileSync('git', ['rev-parse', '--show-toplevel'], { encoding: 'utf8' }).trim();
  const out = execFileSync(GO_BIN, ['list', '-json', './...'], { encoding: 'utf8', maxBuffer: 32 * 1024 * 1024 });
  return buildPackageGraph(parseGoListJson(out), rootDir);
}

function runCommand(label, cmd, args, { cwd, env, capture = false } = {}) {
  const t0 = performance.now();
  return new Promise((resolve) => {
    const child = spawn(cmd, args, {
      cwd,
      env: env ? { ...process.env, ...env } : process.env,
      stdio: capture ? ['ignore', 'pipe', 'pipe'] : 'inherit',
    });
    let output = '';
    if (capture) {
      child.stdout.on('data', (d) => { output += d.toString(); });
      child.stderr.on('data', (d) => { output += d.toString(); });
    }
    child.on('error', (err) => {
      resolve({ label, code: 1, ms: performance.now() - t0, output: `${output}\n${err.message}`.trim() });
    });
    child.on('close', (code) => {
      resolve({ label, code: code ?? 1, ms: performance.now() - t0, output });
    });
  });
}

async function runPlan(plan) {
  const start = performance.now();
  console.log(`verify-changed: mode=${plan.mode} (${plan.reason})`);

  if (plan.mode === 'noop') return 0;
  if (plan.mode === 'full') {
    const res = await runCommand('make verify', 'make', ['verify']);
    return res.code;
  }

  let failed = false;

  // 1. Format check on existing touched .go files.
  const existingGo = plan.fmtFiles.filter((f) => existsSync(f));
  if (existingGo.length > 0) {
    const r = await runCommand('fmt-check', 'gofmt', ['-l', ...existingGo], { capture: true });
    if (r.code !== 0 || r.output.trim().length > 0) {
      console.error('These files are not gofmt-formatted; run make fmt:');
      console.error(r.output.trim());
      return 1;
    }
    console.log(`  ok fmt-check (${existingGo.length} files, ${(r.ms / 1000).toFixed(2)}s)`);
  }

  // 2. Parallel vet + i18n-check.
  // Cross-OS and js/wasm vets keep the wildcard trees (`./internal/...`,
  // `./apps/desktop/...`) so packages excluded by build constraints under a
  // foreign GOOS/GOARCH are skipped cleanly by `go vet`.
  const vetJobs = [];
  if (plan.vetHostPkgs.length > 0) {
    vetJobs.push(runCommand('vet:host', GO_BIN, ['vet', ...GO_BUILD_FLAGS, ...plan.vetHostPkgs], { capture: true }));
  }
  if (plan.vetCrossOS) {
    vetJobs.push(runCommand('vet:windows', GO_BIN, ['vet', ...GO_BUILD_FLAGS, './internal/...', './apps/amdl/...'], { env: { GOOS: 'windows' }, capture: true }));
    vetJobs.push(runCommand('vet:darwin', GO_BIN, ['vet', ...GO_BUILD_FLAGS, './internal/...', './apps/amdl/...'], { env: { GOOS: 'darwin' }, capture: true }));
  }
  if (plan.vetWasm) {
    vetJobs.push(runCommand('vet:wasm', GO_BIN, ['vet', ...GO_BUILD_FLAGS, './apps/desktop/...'], { env: { GOOS: 'js', GOARCH: 'wasm' }, capture: true }));
  }
  if (plan.mygoVet) {
    vetJobs.push(runCommand('vet:mygo', GO_BIN, ['tool', 'mygo', 'vet', './apps/desktop'], { capture: true }));
  }
  if (plan.i18nCheck) {
    vetJobs.push(runCommand('i18n-check', GO_BIN, ['tool', 'mygo', 'i18n', 'check'], { cwd: 'apps/desktop', capture: true }));
  }
  if (vetJobs.length > 0) {
    const results = await Promise.all(vetJobs);
    for (const r of results) {
      if (r.code !== 0) {
        failed = true;
        console.error(`FAIL ${r.label} (${(r.ms / 1000).toFixed(2)}s):`);
        if (r.output.trim()) console.error(r.output.trim());
      } else {
        console.log(`  ok ${r.label} (${(r.ms / 1000).toFixed(2)}s)`);
      }
    }
    if (failed) return 1;
  }

  // 3. Scoped staticcheck.
  if (plan.lintPkgs.length > 0) {
    const r = await runCommand('lint', GO_BIN, ['run', `honnef.co/go/tools/cmd/staticcheck@${STATICCHECK_VERSION}`, ...plan.lintPkgs], { capture: true });
    if (r.code !== 0) {
      console.error(`FAIL lint (${(r.ms / 1000).toFixed(2)}s):`);
      if (r.output.trim()) console.error(r.output.trim());
      return 1;
    }
    console.log(`  ok lint (${plan.lintPkgs.length} pkgs, ${(r.ms / 1000).toFixed(2)}s)`);
  }

  // 4. Scoped Go tests (+ compile-only check on skipped heavy UI render tests).
  if (plan.testRunPkgs.length > 0) {
    const r = await runCommand('go test', GO_BIN, ['test', ...GO_BUILD_FLAGS, ...plan.testRunPkgs]);
    if (r.code !== 0) return r.code;
    console.log(`  ok go test (${plan.testRunPkgs.length} pkgs, ${(r.ms / 1000).toFixed(2)}s)`);
  }
  if (plan.testCompileOnlyPkgs.length > 0) {
    const r = await runCommand('go test (compile-only)', GO_BIN, ['test', ...GO_BUILD_FLAGS, '-run', '^$', ...plan.testCompileOnlyPkgs], { capture: true });
    if (r.code !== 0) {
      console.error(`FAIL go test compile-only (${(r.ms / 1000).toFixed(2)}s):`);
      if (r.output.trim()) console.error(r.output.trim());
      return 1;
    }
    console.log(`  ok go test compile-only (${plan.testCompileOnlyPkgs.join(' ')}, ${(r.ms / 1000).toFixed(2)}s)`);
  }

  if (plan.gpuVisual && await verifyGPU(false)) return 1;

  // 6. Relevant Node tests.
  const existingNode = plan.nodeTestFiles.filter((f) => existsSync(f));
  if (existingNode.length > 0) {
    const r = await runCommand('node-test', 'node', ['--test', ...existingNode], { env: plan.nodeTestEnv });
    if (r.code !== 0) return r.code;
    console.log(`  ok node-test (${existingNode.length} files, ${(r.ms / 1000).toFixed(2)}s)`);
  }

  console.log(`verify-changed: passed in ${((performance.now() - start) / 1000).toFixed(2)}s`);
  return 0;
}

// A full local verify and a scoped visual edit use the same strict hardware
// GPU gate (no silent CPU fallback or silent skip). Cloud CI explicitly sets
// AMDL_SKIP_GPU_TESTS=1; local runs fail loudly when no hardware GPU is found.
async function verifyGPU(required) {
  if (!required && (process.env.AMDL_SKIP_GPU_TESTS === '1' || process.env.AMDL_SKIP_GPU_BANDING === '1')) {
    console.log('  skip verify-gpu (explicitly skipped via AMDL_SKIP_GPU_TESTS=1)');
    return 0;
  }
  const canRun = hasLocalGPUEnv();
  if (!canRun.ok) {
    console.error(`FAIL verify-gpu: hardware GPU required (${canRun.reason})`);
    return 1;
  }

  const motion = await runCommand('gpu-motion', GO_BIN, [
    'test', ...GO_BUILD_FLAGS, '-count=1', '-json', '-run', '^TestGPUMotion$', './apps/desktop/internal/app',
  ], { capture: true });
  // A skip or an empty -run selection also exits zero.
  const passed = motion.output.split('\n').some(line => {
    if (!line.startsWith('{')) return false;
    const event = JSON.parse(line);
    return event.Action === 'pass' && event.Test === 'TestGPUMotion';
  });
  if (motion.code !== 0 || !passed) {
    console.error('FAIL gpu-motion: expected TestGPUMotion to run and pass');
    console.error(motion.output.trim());
    return 1;
  }
  console.log(`  ok gpu-motion (5 transitions, ${(motion.ms / 1000).toFixed(2)}s)`);

  const outDir = mkdtempSync(path.join(os.tmpdir(), 'amdl-gpu-banding-'));
  const r = await runCommand('gpu-banding', 'bash', [
    'scripts/ui-preview.sh', '--demo', '--data', path.join(outDir, 'data'),
    '--scenes', 'banding', '--frames', '1', '--trigger', '0', '--scale', '2',
    '--renderer', 'gpu', '--no-player', '--lint', '--out', outDir,
  ], { capture: true });
  if (r.code !== 0) {
    console.error(`FAIL gpu-banding (${(r.ms / 1000).toFixed(2)}s) — artifacts kept at ${outDir}:`);
    if (r.output.trim()) console.error(r.output.trim());
    return 1;
  }
  rmSync(outDir, { recursive: true, force: true });
  console.log(`  ok gpu-banding (8 GPU scenes @2x, ${(r.ms / 1000).toFixed(2)}s)`);
  recordUiGpuVerificationStamp(required ? 'verify-gpu' : 'verify-auto');
  return 0;
}

function hasLocalGPUEnv() {
  if (!existsSync('scripts/ui-preview.sh')) {
    return { ok: false, reason: 'scripts/ui-preview.sh missing' };
  }
  try {
    execFileSync('which', ['motion-lint'], { stdio: 'ignore' });
  } catch {
    return { ok: false, reason: 'motion-lint not in PATH' };
  }
  if (process.platform === 'linux' && globSync('/dev/dri/renderD*').length === 0) {
    return { ok: false, reason: 'no /dev/dri/renderD* GPU device' };
  }
  return { ok: true };
}

function parseCliArgs(argv) {
  const opts = { base: null, dryRun: false, all: false, files: null };
  for (let i = 0; i < argv.length; i++) {
    const a = argv[i];
    if (a === '--base') opts.base = argv[++i] || null;
    else if (a === '--dry-run') opts.dryRun = true;
    else if (a === '--all') opts.all = true;
    else if (a === '--files') opts.files = (argv[++i] || '').split(',').filter(Boolean);
    else throw new Error(`unknown argument: ${a}`);
  }
  return opts;
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const mode = process.argv[2];
  if (mode === '--gpu' || mode === '--gpu-auto') process.exit(await verifyGPU(mode === '--gpu'));
  const cli = parseCliArgs(process.argv.slice(2));
  const graph = loadRepoGraph();
  const changed = cli.files !== null
    ? { unknown: false, base: 'explicit', files: normalizeFiles(cli.files) }
    : collectChangedFiles(cli.base);
  const plan = planVerification(changed.files, graph, {
    forceFull: cli.all,
    unknownChanges: changed.unknown,
  });
  if (cli.dryRun) {
    console.log(JSON.stringify(plan, null, 2));
    process.exit(0);
  }
  if (changed.untracked) suggestWaitExample(changed);
  const code = await runPlan(plan);
  process.exit(code);
}
