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
import {
  computeCommitUiGpuFingerprint,
  computeUiGpuFingerprintFromEntries,
  computeWorkingTreeUiGpuFingerprint,
  gitBlobSha1,
  isUiGpuStampFile,
  readUiGpuVerificationStamps,
  recordUiGpuVerificationStamp,
  removeUiGpuVerificationStamp,
  UI_GPU_STAMP_FILENAME,
  UI_GPU_STAMP_PATTERNS,
} from './gpu-visual-gate.mjs';
import {
  computeVerifyGpuSnapshot,
  invalidateVerifiedGpuCacheEntry,
  parseGpuBandingResult,
  readVerifiedGpuCacheEntry,
  resolveDefaultBaseRef,
  resolveVerifyGpuCacheDir,
  VERIFY_GPU_CACHE_SCHEMA,
  writeVerifiedGpuCacheEntry,
} from './verify-gpu-cache.mjs';

export {
  computeCommitUiGpuFingerprint,
  computeUiGpuFingerprintFromEntries,
  computeWorkingTreeUiGpuFingerprint,
  gitBlobSha1,
  isUiGpuStampFile,
  readUiGpuVerificationStamps,
  recordUiGpuVerificationStamp,
  UI_GPU_STAMP_FILENAME,
  UI_GPU_STAMP_PATTERNS,
};

const MODULE_PATH = 'amdl';
const STATICCHECK_VERSION = process.env.STATICCHECK_VERSION || 'v0.8.2';
const ACTIONLINT_VERSION = process.env.ACTIONLINT_VERSION || 'v1.7.12';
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
  /^\.github\/scripts\/gpu-visual-diff\.mjs$/,
  /^\.github\/scripts\/gpu-visual-gate\.mjs$/,
  /^\.github\/scripts\/test-ui-split\.sh$/,
  /^\.github\/scripts\/verify-changed\.mjs$/,
  /^\.github\/scripts\/verify-gpu-cache\.mjs$/,
];

// Heavy desktop hardware-GPU pixel/golden test packages. We always
// compile-check their tests (`go test -run ^$`) when reverse dependencies reach
// them, and only execute them when changes touch UI/rendering/theme/locale
// inputs covered by `isUiGpuStampFile`.
export const HEAVY_UI_RENDER_PKGS = new Set([
  'amdl/apps/desktop/internal/ui',
  'amdl/apps/desktop/internal/golden',
]);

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
    triggers: [
      /^apps\/site\//, /^internal\/capability\//, /^docs\/assets\/desktop-[^/]+\.webp$/,
      /^README(?:\.zh-CN)?\.md$/, /^workers\/web\/profiles\/demo\.json$/,
    ],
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

function isWorkflowLintFile(f) {
  return /^\.github\/(workflows|actions)\//.test(f) || /^\.github\/actionlint\.ya?ml$/.test(f);
}

function isReleaseNotesLintFile(f) {
  return /^\.github\/release-notes\//.test(f) || /^\.github\/scripts\/(?:lint|render)-release-notes\.mjs$/.test(f);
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
  const lintWorkflows = files.some(isWorkflowLintFile);
  const lintShellFiles = files.filter((f) => f.endsWith('.sh'));
  const lintReleaseNotes = files.some(isReleaseNotesLintFile);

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
      lintWorkflows,
      lintShellFiles,
      lintReleaseNotes,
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
  const runHeavyUI = files.some((f) => isUiGpuStampFile(f));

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
    lintWorkflows,
    lintShellFiles,
    lintReleaseNotes,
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

  // 7. Workflow and shell linting.
  const existingShell = (plan.lintShellFiles || []).filter((f) => existsSync(f));
  if (plan.lintWorkflows || existingShell.length > 0) {
    const scCheck = await runCommand('shellcheck-check', 'sh', ['-c', 'command -v shellcheck >/dev/null 2>&1'], { capture: true });
    if (scCheck.code !== 0) {
      console.error('verify-changed: shellcheck is not installed; install shellcheck (e.g. brew install shellcheck or apt-get install shellcheck)');
      return 1;
    }
  }
  if (plan.lintWorkflows) {
    const r = await runCommand('lint-workflows', GO_BIN, ['run', `github.com/rhysd/actionlint/cmd/actionlint@${ACTIONLINT_VERSION}`], { capture: true });
    if (r.code !== 0) {
      console.error(`FAIL lint-workflows (${(r.ms / 1000).toFixed(2)}s):`);
      if (r.output.trim()) console.error(r.output.trim());
      return 1;
    }
    console.log(`  ok lint-workflows (${(r.ms / 1000).toFixed(2)}s)`);
  }
  if (existingShell.length > 0) {
    const r = await runCommand('lint-shell', 'shellcheck', ['--severity=style', ...existingShell], { capture: true });
    if (r.code !== 0) {
      console.error(`FAIL lint-shell (${(r.ms / 1000).toFixed(2)}s):`);
      if (r.output.trim()) console.error(r.output.trim());
      return 1;
    }
    console.log(`  ok lint-shell (${existingShell.length} files, ${(r.ms / 1000).toFixed(2)}s)`);
  }
  if (plan.lintReleaseNotes) {
    const r = await runCommand('lint-release-notes', 'node', ['.github/scripts/lint-release-notes.mjs'], { capture: true });
    if (r.code !== 0) {
      console.error(`FAIL lint-release-notes (${(r.ms / 1000).toFixed(2)}s):`);
      if (r.output.trim()) console.error(r.output.trim());
      return 1;
    }
    console.log(`  ok lint-release-notes (${(r.ms / 1000).toFixed(2)}s)`);
  }

  console.log(`verify-changed: passed in ${((performance.now() - start) / 1000).toFixed(2)}s`);
  return 0;
}

export const DEFAULT_GPU_DIFF_MIN_COVERAGE = 20;
export const DEFAULT_GPU_DIFF_MIN_STMTS = 20;

const FORBIDDEN_GPU_DIFF_ALLOW_PATTERNS = new Set([
  'desktop',
  'mobile',
  'all',
  '*',
  'screen',
  'action',
  'settings-auto',
  'roundtrip',
  'core',
]);

export function parseGpuDiffAllowList(raw) {
  const items = String(raw || '')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
  for (const item of items) {
    if (FORBIDDEN_GPU_DIFF_ALLOW_PATTERNS.has(item.toLowerCase())) {
      throw new Error(
        `AMDL_GPU_DIFF_ALLOW cannot use blanket pattern "${item}"; list only the specific desktop scene IDs or feature tags intentionally changed by this PR`,
      );
    }
  }
  return items;
}

export function buildGpuVisualDiffArgs(diffScript, {
  baseRef = null,
  minDiffCoverage = DEFAULT_GPU_DIFF_MIN_COVERAGE,
  minDiffStmts = DEFAULT_GPU_DIFF_MIN_STMTS,
  strictDesktop = true,
  allowDesktopDiff = [],
} = {}) {
  const diffArgs = [diffScript, '--scenes', 'desktop'];
  if (baseRef) {
    diffArgs.push('--base', baseRef);
    if (strictDesktop) {
      diffArgs.push('--strict-desktop');
    }
    if (Array.isArray(allowDesktopDiff) && allowDesktopDiff.length > 0) {
      diffArgs.push('--ignore', allowDesktopDiff.join(','));
    }
    if (Number.isFinite(minDiffCoverage) && minDiffCoverage > 0) {
      diffArgs.push('--min-diff-coverage', String(minDiffCoverage));
      if (Number.isFinite(minDiffStmts) && minDiffStmts > 0) {
        diffArgs.push('--min-diff-stmts', String(minDiffStmts));
      }
    }
  } else {
    diffArgs.push('--self-only');
  }
  return diffArgs;
}

export function parseGpuVisualDiffSummary(output) {
  const text = String(output || '');
  const lines = text.split('\n');
  const modeMatch = /^gpu-visual-diff \(([^)]+)\)/m.exec(text);
  const mode = modeMatch ? modeMatch[1].trim() : '';
  const timings = lines.find((l) => l.includes('Timings:') || l.includes('GPU render:'))?.trim() || '';
  const scenes = lines.find((l) => l.trim().startsWith('Scenes:'))?.trim() || '';
  const countsMatch = /Scenes:\s*total=(\d+)\s*\(PASS=(\d+),\s*NEW=(\d+),\s*IGNORED=(\d+),\s*CHANGED=(\d+),\s*FAIL=(\d+)\)/.exec(scenes);
  const counts = countsMatch
    ? {
        total: Number(countsMatch[1]),
        pass: Number(countsMatch[2]),
        new: Number(countsMatch[3]),
        ignored: Number(countsMatch[4]),
        changed: Number(countsMatch[5]),
        fail: Number(countsMatch[6]),
      }
    : null;
  const warnings = lines.filter((l) => l.trim().startsWith('warn:')).map((l) => l.trim());
  const changed = lines.filter((l) => l.trim().startsWith('[CHANGED]')).map((l) => l.trim());
  const degraded =
    (Boolean(mode) && mode !== 'base-vs-head') ||
    /degraded to Head-only/i.test(text) ||
    /failed to compile with current GPU probe/i.test(text);
  const summary = [
    timings.replace(/^Timings:\s*/, ''),
    scenes.replace(/^Scenes:\s*/, ''),
  ].filter(Boolean).join(' | ');
  return { summary, timings, scenes, warnings, changed, mode, counts, degraded };
}

// A full local verify and a scoped visual edit use the same strict hardware
// GPU gate (no silent CPU fallback or silent skip). Cloud CI explicitly sets
// AMDL_SKIP_GPU_TESTS=1; local runs fail loudly when no hardware GPU is found.
// Automatic `--gpu-auto` runs may reuse a verified complete hardware-GPU pass
// on the exact same inputs/baseline/GPU/driver/tool environment; explicit
// `--gpu` (`make verify-gpu`) always runs every hardware check in full.
export async function runVerifyGpu(required, opts = {}) {
  const cwd = opts.cwd || process.cwd();
  const env = opts.env || process.env;
  const goBin = opts.goBin || env.GO || GO_BIN;
  const goBuildFlags = opts.goBuildFlags || (env.GO_BUILD_FLAGS ?? '-trimpath').trim().split(/\s+/).filter(Boolean);
  const log = opts.log || console.log;
  const logError = opts.error || console.error;
  const runCmd = opts.runCmd || ((label, cmd, args, cmdOpts = {}) => runCommand(label, cmd, args, { cwd, env, ...cmdOpts }));
  const checkLocalGpuEnv = opts.hasLocalGpuEnv || (() => hasLocalGPUEnv(cwd, env));

  if (!required && (env.AMDL_SKIP_GPU_TESTS === '1' || env.AMDL_SKIP_GPU_BANDING === '1')) {
    log('  skip verify-gpu (explicitly skipped via AMDL_SKIP_GPU_TESTS=1)');
    return 0;
  }
  // Revoke the old stamp before an explicit run can fail or be interrupted,
  // including when a tool or the GPU itself is unavailable.
  const preUiFp = computeWorkingTreeUiGpuFingerprint(cwd);
  if (required && preUiFp) removeUiGpuVerificationStamp(preUiFp, cwd);
  let allowDesktopDiff = [];
  try {
    allowDesktopDiff = parseGpuDiffAllowList(env.AMDL_GPU_DIFF_ALLOW || '');
  } catch (err) {
    if (preUiFp) removeUiGpuVerificationStamp(preUiFp, cwd);
    logError(`FAIL verify-gpu: ${err.message}`);
    return 1;
  }

  const canRun = checkLocalGpuEnv();
  if (!canRun.ok) {
    if (!required && preUiFp) removeUiGpuVerificationStamp(preUiFp, cwd);
    logError(`FAIL verify-gpu: hardware GPU required (${canRun.reason})`);
    return 1;
  }

  const baseRef = opts.baseRef !== undefined ? opts.baseRef : resolveDefaultBaseRef(cwd);
  const cacheDir = opts.cacheDir !== undefined ? opts.cacheDir : resolveVerifyGpuCacheDir(cwd, env);
  const snapshotBaseOpts = {
    cwd,
    goBin,
    goBuildFlags,
    env,
    baseRef,
    ...(opts.snapshotOpts || {}),
  };
  const preSnap = await computeVerifyGpuSnapshot(snapshotBaseOpts);

  const invalidatePriorPass = () => {
    if (preSnap.ok && cacheDir) {
      invalidateVerifiedGpuCacheEntry(cacheDir, preSnap.key);
    }
  };

  if (!required && preSnap.ok && cacheDir) {
    const stamps = readUiGpuVerificationStamps(cwd);
    const cached = readVerifiedGpuCacheEntry(cacheDir, preSnap, { stamps });
    if (cached) {
      log(
        `  ok verify-gpu (cache hit: reused verified hardware GPU pass on ${cached.gpu}, key=${preSnap.key.slice(0, 12)}, base=${preSnap.baseRef}@${preSnap.baseSha.slice(0, 8)}, verified=${cached.verifiedAt})`,
      );
      for (const w of cached.diffWarnings || []) {
        log(`  ${w}`);
      }
      if (Array.isArray(cached.diffChanged) && cached.diffChanged.length > 0) {
        log(
          `  info gpu-visual-diff: ${cached.diffChanged.length} desktop scene(s) changed vs ${preSnap.baseRef} (run \`make gpu-diff\` to inspect visual diffs; \`STRICT_DESKTOP=1 make gpu-diff\` to enforce zero desktop diff):`,
        );
        for (const line of cached.diffChanged.slice(0, 6)) {
          log(`    ${line}`);
        }
      }
      return 0;
    }
  } else if (required && preSnap.ok && cacheDir) {
    // Explicit forced verification invalidates any prior cached pass for this
    // key up front so a failed, interrupted, degraded, or incomplete re-run
    // can never fall back to a stale cache hit.
    invalidateVerifiedGpuCacheEntry(cacheDir, preSnap.key);
  }

  // The publish gate uses the narrower UI fingerprint. Even a dependency-only
  // cache miss must revoke that stamp before a real rerun can fail or abort.
  if (!required && preUiFp) removeUiGpuVerificationStamp(preUiFp, cwd);

  const motion = await runCmd('gpu-motion', goBin, [
    'test', ...goBuildFlags, '-count=1', '-json', '-run', '^TestGPUMotion$', './apps/desktop/internal/app',
  ], { capture: true });
  // A skip or an empty -run selection also exits zero.
  let passed = false;
  let motionSkipped = false;
  let gpuRenderer = '';
  for (const line of motion.output.split('\n')) {
    if (!line.startsWith('{')) continue;
    let event;
    try {
      event = JSON.parse(line);
    } catch {
      // Combined output may include driver diagnostics. A pass event and
      // renderer are still mandatory, and on failure we print the raw log.
      continue;
    }
    if (event.Action === 'pass' && event.Test === 'TestGPUMotion') {
      passed = true;
    } else if (event.Action === 'skip' && event.Test === 'TestGPUMotion') {
      motionSkipped = true;
    } else if (event.Action === 'output' && typeof event.Output === 'string') {
      const m = /gpu-renderer:\s*(.+)/.exec(event.Output);
      if (m) gpuRenderer = m[1].trim();
    }
  }
  if (motion.code !== 0 || !passed || motionSkipped || !gpuRenderer || gpuRenderer.toUpperCase() === 'CPU') {
    invalidatePriorPass();
    logError('FAIL gpu-motion: expected TestGPUMotion to run and pass on a hardware GPU');
    logError(motion.output.trim());
    return 1;
  }
  log(`  ok gpu-motion (8 transitions${gpuRenderer ? ` on ${gpuRenderer}` : ''}, ${(motion.ms / 1000).toFixed(2)}s)`);

  const outDir = mkdtempSync(path.join(os.tmpdir(), 'amdl-gpu-banding-'));
  const r = await runCmd('gpu-banding', 'bash', [
    'scripts/ui-preview.sh', '--demo', '--data', path.join(outDir, 'data'),
    '--scenes', 'banding', '--frames', '1', '--trigger', '0', '--scale', '2',
    '--renderer', 'gpu', '--no-player', '--lint', '--out', outDir,
  ], { capture: true });
  const bandingCheck = parseGpuBandingResult(r.output, outDir, { requireArtifacts: true });
  if (r.code !== 0 || !bandingCheck.ok) {
    invalidatePriorPass();
    logError(`FAIL gpu-banding (${bandingCheck.reason || `exit ${r.code}`}) — artifacts kept at ${outDir}`);
    if (r.output.trim()) logError(r.output.trim());
    return 1;
  }
  rmSync(outDir, { recursive: true, force: true });
  log(`  ok gpu-banding (${bandingCheck.scenesCount} GPU scenes @2x, ${(r.ms / 1000).toFixed(2)}s)`);

  const diffScript = opts.diffScript !== undefined
    ? opts.diffScript
    : fileURLToPath(new URL('./gpu-visual-diff.mjs', import.meta.url));
  let diffComplete = false;
  let diffParsed = null;
  if (diffScript && existsSync(diffScript)) {
    const minCovEnv = env.AMDL_GPU_DIFF_MIN_COV;
    const minDiffCoverage = minCovEnv !== undefined && minCovEnv !== ''
      ? Number(minCovEnv)
      : DEFAULT_GPU_DIFF_MIN_COVERAGE;
    const diffArgs = buildGpuVisualDiffArgs(diffScript, {
      baseRef,
      minDiffCoverage,
      minDiffStmts: DEFAULT_GPU_DIFF_MIN_STMTS,
      strictDesktop: true,
      allowDesktopDiff,
    });
    const gd = await runCmd('gpu-visual-diff', process.execPath, diffArgs, { capture: true });
    diffParsed = parseGpuVisualDiffSummary(gd.output);
    if (gd.code !== 0) {
      invalidatePriorPass();
      logError(`FAIL gpu-visual-diff (${(gd.ms / 1000).toFixed(2)}s):`);
      if (gd.output.trim()) logError(gd.output.trim());
      if (diffParsed.changed.length > 0 && baseRef) {
        logError(
          `Hint: verify-gpu blocks unexpected desktop visual drift against ${baseRef} (${diffParsed.changed.length} changed scene(s)).\n` +
          `  - Inspect report.html or run \`SCENES=<id> SCALE=2 make gpu-diff\` to check for unintended desktop regressions.\n` +
          `  - For intentional, scoped desktop UI changes only, re-run with:\n` +
          `      AMDL_GPU_DIFF_ALLOW=<scene-id-or-tag,...> make verify-gpu`,
        );
      }
      return 1;
    }
    const counts = diffParsed.counts;
    if (!counts || counts.total === 0 || counts.fail !== 0 ||
        counts.total !== counts.pass + counts.new + counts.ignored + counts.changed) {
      invalidatePriorPass();
      logError(`FAIL gpu-visual-diff: incomplete or failed scenes (${diffParsed.scenes || 'missing summary'})`);
      return 1;
    }
    log(`  ok gpu-visual-diff (${diffParsed.summary || `${(gd.ms / 1000).toFixed(2)}s`})`);
    for (const w of diffParsed.warnings) {
      log(`  ${w}`);
    }
    if (diffParsed.changed.length > 0) {
      log(`  info gpu-visual-diff: ${diffParsed.changed.length} desktop scene(s) changed vs ${baseRef} (run \`make gpu-diff\` to inspect visual diffs; \`STRICT_DESKTOP=1 make gpu-diff\` to enforce zero desktop diff):`);
      for (const line of diffParsed.changed.slice(0, 6)) {
        log(`    ${line}`);
      }
    }
    diffComplete = Boolean(baseRef && diffParsed.mode === 'base-vs-head' && !diffParsed.degraded);
  } else {
    invalidatePriorPass();
    logError('FAIL gpu-visual-diff: script missing');
    return 1;
  }

  // The visual comparison supports a self-only fallback when the base cannot
  // be built. Keep its result visible but never reuse it for another run.
  if (!diffComplete) {
    invalidatePriorPass();
    if (required) {
      logError('FAIL verify-gpu: a complete base-vs-head comparison is required. Check the base ref and GPU probe compatibility.');
      return 1;
    }
    log('  note verify-gpu: no complete base-vs-head comparison, skipping stamp and cache write');
    return 0;
  }

  // Compare pre/post snapshots BEFORE recording any new stamp or cache entry.
  const postUiFp = computeWorkingTreeUiGpuFingerprint(cwd);
  const postBaseRef = opts.baseRef !== undefined ? opts.baseRef : resolveDefaultBaseRef(cwd);
  const postSnap = preSnap.ok
    ? await computeVerifyGpuSnapshot({ ...snapshotBaseOpts, baseRef: postBaseRef })
    : null;
  const uiTreeStable = Boolean(preUiFp && postUiFp && preUiFp === postUiFp);
  const snapshotStable = !preSnap.ok || Boolean(postSnap?.ok && postSnap.key === preSnap.key);
  if (!uiTreeStable || !snapshotStable) {
    if (required) invalidatePriorPass();
    log('  note verify-gpu: inputs changed during verification; skipping stamp and cache write');
    return 0;
  }

  const stampRecorded = recordUiGpuVerificationStamp(required ? 'verify-gpu' : 'verify-auto', {
    cwd,
    gpu: gpuRenderer,
    expectedFingerprint: preUiFp,
  });

  if (preSnap.ok && cacheDir && stampRecorded) {
    writeVerifiedGpuCacheEntry(cacheDir, {
      version: 1,
      schema: VERIFY_GPU_CACHE_SCHEMA,
      key: preSnap.key,
      status: 'passed',
      complete: true,
      degraded: false,
      skipped: false,
      gpu: gpuRenderer,
      baseRef: preSnap.baseRef,
      baseSha: preSnap.baseSha,
      uiTreeFingerprint: preSnap.uiTreeFingerprint,
      verifiedAt: new Date().toISOString(),
      checks: {
        gpuMotion: 'passed',
        gpuBanding: 'passed',
        gpuBandingScenes: bandingCheck.scenesCount,
        gpuVisualDiff: 'passed',
        gpuVisualDiffMode: diffParsed.mode,
        gpuVisualDiffScenes: diffParsed.counts.total,
        gpuVisualDiffFail: diffParsed.counts.fail,
      },
      diffSummary: diffParsed.summary || '',
      diffWarnings: diffParsed.warnings || [],
      diffChanged: diffParsed.changed || [],
    });
  }

  return 0;
}

async function verifyGPU(required) {
  return runVerifyGpu(required);
}

function hasLocalGPUEnv(cwd = process.cwd(), env = process.env) {
  if (!existsSync(path.join(cwd, 'scripts/ui-preview.sh'))) {
    return { ok: false, reason: 'scripts/ui-preview.sh missing' };
  }
  try {
    execFileSync('which', ['motion-lint'], { cwd, env, stdio: 'ignore' });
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
  if (mode === '--publish-gpu-status') {
    const gateScript = fileURLToPath(new URL('./gpu-visual-gate.mjs', import.meta.url));
    const res = await runCommand('publish-gpu-status', process.execPath, [gateScript, '--publish', ...(process.argv.slice(3))]);
    process.exit(res.code);
  }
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
