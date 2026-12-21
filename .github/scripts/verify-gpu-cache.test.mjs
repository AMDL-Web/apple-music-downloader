import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';

import {
  readUiGpuVerificationStamps,
  recordUiGpuVerificationStamp,
  UI_GPU_STAMP_FILENAME,
} from './gpu-visual-gate.mjs';
import {
  computeVerifyGpuSnapshot,
  probeLocalGpuDriverEnv,
  probeLocalToolsEnv,
  readVerifiedGpuCacheEntry,
  resolveVerifyGpuCacheDir,
  VERIFY_GPU_CACHE_SCHEMA,
  writeVerifiedGpuCacheEntry,
} from './verify-gpu-cache.mjs';
import { runVerifyGpu } from './verify-changed.mjs';

function git(cwd, args) {
  return execFileSync('git', args, {
    cwd,
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
}

function createFakeRepo(t) {
  const root = mkdtempSync(join(tmpdir(), 'amdl-gpu-cache-repo-'));
  const externalDir = mkdtempSync(join(tmpdir(), 'amdl-gpu-cache-ext-'));
  const binDir = mkdtempSync(join(tmpdir(), 'amdl-gpu-cache-bin-'));
  t.after(() => {
    rmSync(root, { recursive: true, force: true });
    rmSync(externalDir, { recursive: true, force: true });
    rmSync(binDir, { recursive: true, force: true });
  });

  git(root, ['init', '-q', '-b', 'main']);
  git(root, ['config', 'user.name', 'Test']);
  git(root, ['config', 'user.email', 'test@example.com']);
  git(root, ['config', 'commit.gpgsign', 'false']);

  const files = {
    'go.mod': 'module amdl\n\ngo 1.25\n',
    'go.sum': 'example.com/dep v1.0.0 h1:abc=\n',
    'Makefile': 'verify:\n\t@true\n',
    'README.md': '# AMDL\n',
    'scripts/ui-preview.sh': '#!/usr/bin/env bash\necho ok\n',
    '.github/scripts/verify-changed.mjs': '// verify-changed\n',
    '.github/scripts/verify-gpu-cache.mjs': '// verify-gpu-cache\n',
    '.github/scripts/gpu-visual-diff.mjs': '// gpu-visual-diff\n',
    '.github/scripts/gpu-visual-gate.mjs': '// gpu-visual-gate\n',
    '.github/scripts/changed-paths.mjs': '// changed-paths\n',
    '.github/scripts/auto-release.mjs': '// auto-release\n',
    'apps/desktop/mygo.config.ts': 'export default {}\n',
    'apps/desktop/main.go': 'package main\n',
    'apps/desktop/internal/app/gpu_motion_test.go': 'package app\n',
    'apps/desktop/internal/ui/home.go': 'package ui\n',
    'apps/desktop/internal/ui/gpu_visual_diff_test.go': 'package ui\n',
    'apps/desktop/locales/en.json': '{"ok":"OK"}\n',
    'internal/themes/palette.go': 'package themes\n',
    'internal/dep/dep.go': 'package dep\n',
  };
  for (const [rel, content] of Object.entries(files)) {
    const abs = join(root, rel);
    mkdirSync(join(abs, '..'), { recursive: true });
    writeFileSync(abs, content, 'utf8');
  }
  git(root, ['add', '.']);
  git(root, ['commit', '-q', '-m', 'base commit']);
  const baseSha = git(root, ['rev-parse', 'HEAD']);
  git(root, ['update-ref', 'refs/remotes/origin/main', baseSha]);

  // External local module fixture (simulates local replace / GOWORK checkout)
  writeFileSync(join(externalDir, 'go.mod'), 'module example.com/localmygo\n\ngo 1.25\n');
  writeFileSync(join(externalDir, 'render.go'), 'package localmygo\nconst V = 1\n');

  // Fake motion-lint wrapper + motion-lint-src sibling directory
  const motionLintSrc = join(binDir, 'motion-lint-src');
  mkdirSync(motionLintSrc, { recursive: true });
  writeFileSync(join(motionLintSrc, 'main.go'), 'package main\nconst ver = 1\n');
  const motionLintBin = join(binDir, 'motion-lint');
  writeFileSync(motionLintBin, '#!/bin/sh\nexit 0\n');
  chmodSync(motionLintBin, 0o755);

  const defaultProbes = {
    listGoDeps: () => ({
      ok: true,
      goEnv: {
        GOOS: 'linux',
        GOARCH: 'amd64',
        CGO_ENABLED: '1',
        GOWORK: 'off',
        GOVERSION: 'go1.27.5',
        GOMODCACHE: '/nonexistent/gomodcache',
        GOROOT: '/nonexistent/goroot',
        GOEXPERIMENT: '',
        GOTOOLCHAIN: 'local',
        GOFLAGS: '',
      },
      packages: [
        { ImportPath: 'amdl/apps/desktop', Dir: join(root, 'apps/desktop') },
        { ImportPath: 'amdl/apps/desktop/internal/app', Dir: join(root, 'apps/desktop/internal/app') },
        { ImportPath: 'amdl/apps/desktop/internal/ui', Dir: join(root, 'apps/desktop/internal/ui') },
        { ImportPath: 'amdl/internal/themes', Dir: join(root, 'internal/themes') },
        { ImportPath: 'amdl/internal/dep', Dir: join(root, 'internal/dep') },
        {
          ImportPath: 'example.com/localmygo',
          Dir: externalDir,
          GoFiles: ['render.go'],
          Module: { Path: 'example.com/localmygo', Dir: externalDir, Replace: { Path: externalDir, Dir: externalDir } },
        },
      ],
    }),
    probeGpuEnv: () => ({
      ok: true,
      fingerprint: 'gpu:nvidia-rtx-5080:driver-615.78.08:vk-1.4.351',
    }),
    probeTools: ({ env }) => {
      const src = readFileSync(join(motionLintSrc, 'main.go'), 'utf8');
      const bin = readFileSync(motionLintBin, 'utf8');
      return {
        ok: true,
        fingerprint: `go=1.27.5|node=v26|flags=${env.GO_BUILD_FLAGS || '-trimpath'}|ml=${bin.length}:${src}`,
      };
    },
  };

  return { root, externalDir, binDir, motionLintSrc, motionLintBin, baseSha, defaultProbes };
}

function makeStubRunners({
  motionOk = true,
  motionGpu = 'Vulkan (NVIDIA GeForce RTX 5080)',
  motionSkipped = false,
  bandingOk = true,
  bandingOutput = 'ui-preview [DONE] total=100ms (build=10ms, capture=80ms, player=0ms, lint=10ms, lint_failures=0)\n',
  diffOk = true,
  diffMode = 'base-vs-head',
  diffDegraded = false,
  diffFailCount = 0,
  diffTotal = 20,
  onStep = null,
} = {}) {
  const calls = [];
  const runCmd = async (label, cmd, args) => {
    calls.push({ label, cmd, args });
    if (onStep) await onStep(label, cmd, args);
    if (label === 'gpu-motion') {
      if (!motionOk) return { label, code: 1, ms: 10, output: 'FAIL TestGPUMotion' };
      const events = motionSkipped
        ? [{ Action: 'skip', Test: 'TestGPUMotion' }]
        : [
            { Action: 'output', Test: 'TestGPUMotion', Output: `    gpu_motion_test.go:38: gpu-renderer: ${motionGpu}\n` },
            { Action: 'pass', Test: 'TestGPUMotion' },
          ];
      return { label, code: 0, ms: 15, output: events.map((e) => JSON.stringify(e)).join('\n') + '\n' };
    }
    if (label === 'gpu-banding') {
      return { label, code: bandingOk ? 0 : 1, ms: 20, output: bandingOutput };
    }
    if (label === 'gpu-visual-diff') {
      const lines = [
        `gpu-visual-diff (${diffMode}) · Base: origin/main (deadbeef) · Head: working-tree · theme=dark scale=1x locale=en`,
        '  Timings: compile(parallel)=1.00s · GPU head=100ms base=100ms · diff=20ms · total=1.20s',
        `  Scenes:  total=${diffTotal} (PASS=${diffTotal - diffFailCount}, NEW=0, IGNORED=0, CHANGED=0, FAIL=${diffFailCount})`,
      ];
      if (diffDegraded) {
        lines.push('  warn: base origin/main failed to compile with current GPU probe; degraded to Head-only invariants + self-parity.');
      }
      return { label, code: diffOk ? 0 : 1, ms: 25, output: lines.join('\n') + '\n' };
    }
    throw new Error(`unexpected command label: ${label}`);
  };
  return { calls, runCmd };
}

test('auto GPU verification reuses exact verified pass on second run while explicit --gpu forces full hardware run', async (t) => {
  const { root, defaultProbes } = createFakeRepo(t);
  const logs = [];
  const stubs = makeStubRunners();
  const baseOpts = {
    cwd: root,
    env: { ...process.env, AMDL_SKIP_GPU_TESTS: '', AMDL_SKIP_GPU_BANDING: '' },
    hasLocalGpuEnv: () => ({ ok: true }),
    runCmd: stubs.runCmd,
    snapshotOpts: defaultProbes,
    log: (msg) => logs.push(msg),
    error: (msg) => logs.push(`ERR: ${msg}`),
  };

  // Run 1: --gpu-auto misses cache and executes all 3 GPU checks.
  assert.equal(await runVerifyGpu(false, baseOpts), 0);
  assert.deepEqual(stubs.calls.map((c) => c.label), ['gpu-motion', 'gpu-banding', 'gpu-visual-diff']);

  // Run 2: --gpu-auto hits cache with zero GPU command executions and logs explicit hit.
  stubs.calls.length = 0;
  logs.length = 0;
  assert.equal(await runVerifyGpu(false, baseOpts), 0);
  assert.deepEqual(stubs.calls, [], 'cache hit must not execute gpu-motion/gpu-banding/gpu-visual-diff');
  const hitOutput = logs.join('\n');
  assert.doesNotMatch(hitOutput, /ok (gpu-motion|gpu-banding|gpu-visual-diff) \(/);
  assert.match(hitOutput.toLowerCase(), /reus|cache|hit|unchanged/);

  // Run 3: explicit --gpu (make verify-gpu) must bypass cache and run full hardware checks.
  stubs.calls.length = 0;
  logs.length = 0;
  assert.equal(await runVerifyGpu(true, baseOpts), 0);
  assert.deepEqual(stubs.calls.map((c) => c.label), ['gpu-motion', 'gpu-banding', 'gpu-visual-diff']);
  const forcedOutput = logs.join('\n');
  assert.match(forcedOutput, /ok gpu-motion \(/);
  assert.match(forcedOutput, /ok gpu-banding \(/);
  assert.match(forcedOutput, /ok gpu-visual-diff \(/);
});

test('cache key invalidates on tracked source, untracked input, dependency, gate/probe/config, baseline commit, GPU/driver, and tool env changes', async (t) => {
  const { root, externalDir, motionLintSrc, defaultProbes } = createFakeRepo(t);
  const env = { ...process.env, GO_BUILD_FLAGS: '-trimpath' };

  const snap = async (overrides = {}) => {
    const res = await computeVerifyGpuSnapshot({
      cwd: root,
      env,
      ...defaultProbes,
      ...overrides,
    });
    assert.equal(res.ok, true, res.reason);
    return res.key;
  };

  const k0 = await snap();
  // Editing unrelated docs does NOT needlessly invalidate the key.
  writeFileSync(join(root, 'README.md'), '# AMDL updated docs\n');
  assert.equal(await snap(), k0, 'unrelated README edit should preserve cache key');

  // 1. Tracked UI source edit
  writeFileSync(join(root, 'apps/desktop/internal/ui/home.go'), 'package ui // changed\n');
  const k1 = await snap();
  assert.notEqual(k1, k0, 'tracked UI source edit must change cache key');

  // 2. Untracked file in UI dir and transitive dependency dir
  writeFileSync(join(root, 'apps/desktop/internal/ui/untracked_probe_test.go'), 'package ui\n');
  const k2 = await snap();
  assert.notEqual(k2, k1, 'untracked UI file must change cache key');
  writeFileSync(join(root, 'internal/dep/untracked.go'), 'package dep\n');
  const k2b = await snap();
  assert.notEqual(k2b, k2, 'untracked transitive dependency file must change cache key');

  // 3. Dependency change (go.mod & local replace/GOWORK external dir)
  writeFileSync(join(root, 'go.mod'), 'module amdl\n\ngo 1.25\n// dep bump\n');
  const k3 = await snap();
  assert.notEqual(k3, k2b, 'go.mod change must change cache key');
  writeFileSync(join(externalDir, 'render.go'), 'package localmygo\nconst V = 2\n');
  const k3b = await snap();
  assert.notEqual(k3b, k3, 'local replace/GOWORK module change must change cache key');

  // 4. Gate / probe / config file changes
  for (const rel of [
    'Makefile',
    'scripts/ui-preview.sh',
    '.github/scripts/gpu-visual-diff.mjs',
    '.github/scripts/verify-changed.mjs',
    '.github/scripts/gpu-visual-gate.mjs',
    'apps/desktop/mygo.config.ts',
  ]) {
    const before = await snap();
    writeFileSync(join(root, rel), `${readFileSync(join(root, rel), 'utf8')}\n// touch\n`);
    const after = await snap();
    assert.notEqual(after, before, `editing ${rel} must invalidate cache key`);
  }

  // 5. Baseline commit change (origin/main moves)
  const beforeBase = await snap();
  git(root, ['commit', '--allow-empty', '-q', '-m', 'new origin/main']);
  const newBaseSha = git(root, ['rev-parse', 'HEAD']);
  git(root, ['update-ref', 'refs/remotes/origin/main', newBaseSha]);
  const afterBase = await snap();
  assert.notEqual(afterBase, beforeBase, 'moving origin/main must invalidate cache key');

  // 6. GPU / driver environment change
  const beforeGpu = await snap();
  const afterGpuDriver = await snap({
    probeGpuEnv: () => ({ ok: true, fingerprint: 'gpu:nvidia-rtx-5080:driver-620.00.00:vk-1.4.351' }),
  });
  assert.notEqual(afterGpuDriver, beforeGpu, 'GPU driver change must invalidate cache key');
  const afterVkEnv = await snap({
    env: { ...env, VK_ICD_FILENAMES: '/etc/vulkan/icd.d/custom.json' },
  });
  assert.notEqual(afterVkEnv, beforeGpu, 'Vulkan ICD env change must invalidate cache key');

  // 7. Tool environment change (motion-lint-src and GO_BUILD_FLAGS)
  const beforeTool = await snap();
  // Explicit default GO=go / GO_BUILD_FLAGS=-trimpath (as Makefile passes) matches unset defaults.
  const unsetEnv = { ...env };
  delete unsetEnv.GO;
  delete unsetEnv.GO_BUILD_FLAGS;
  assert.equal(
    await snap({ env: { ...unsetEnv, GO: 'go', GO_BUILD_FLAGS: '-trimpath' } }),
    await snap({ env: unsetEnv }),
    'default GO and GO_BUILD_FLAGS should match unset defaults',
  );
  writeFileSync(join(motionLintSrc, 'main.go'), 'package main\nconst ver = 2\n');
  const afterMotionLint = await snap();
  assert.notEqual(afterMotionLint, beforeTool, 'motion-lint-src change must invalidate cache key');
  const afterFlags = await snap({ env: { ...env, GO_BUILD_FLAGS: '-trimpath -tags=foo' } });
  assert.notEqual(afterFlags, afterMotionLint, 'GO_BUILD_FLAGS change must invalidate cache key');
});

test('missing, failed, skipped, incomplete, degraded, unknown-input, or missing-stamp states never count as a full cached pass', async (t) => {
  const { root, defaultProbes } = createFakeRepo(t);
  const env = { ...process.env, AMDL_SKIP_GPU_TESTS: '', AMDL_SKIP_GPU_BANDING: '' };

  // 1. Skipped run via AMDL_SKIP_GPU_TESTS=1 writes neither cache nor stamp.
  {
    const stubs = makeStubRunners();
    assert.equal(
      await runVerifyGpu(false, {
        cwd: root,
        env: { ...env, AMDL_SKIP_GPU_TESTS: '1' },
        hasLocalGpuEnv: () => ({ ok: true }),
        runCmd: stubs.runCmd,
        snapshotOpts: defaultProbes,
        log: () => {},
        error: () => {},
      }),
      0,
    );
    assert.equal(stubs.calls.length, 0);
    assert.equal(readUiGpuVerificationStamps(root).length, 0, 'skipped run must not write UI GPU stamp');
    const cacheDir = resolveVerifyGpuCacheDir(root, env);
    assert.equal(existsSync(cacheDir), false, 'skipped run must not create cache dir');
    const snap = await computeVerifyGpuSnapshot({ cwd: root, env, ...defaultProbes });
    assert.equal(readVerifiedGpuCacheEntry(cacheDir, snap), null, 'skipped run must not write cache');
  }

  // 2. Failed run writes neither cache nor stamp.
  {
    const stubs = makeStubRunners({ bandingOk: false });
    assert.equal(
      await runVerifyGpu(false, {
        cwd: root,
        env,
        hasLocalGpuEnv: () => ({ ok: true }),
        runCmd: stubs.runCmd,
        snapshotOpts: defaultProbes,
        log: () => {},
        error: () => {},
      }),
      1,
    );
    assert.equal(readUiGpuVerificationStamps(root).length, 0);
    const snap = await computeVerifyGpuSnapshot({ cwd: root, env, ...defaultProbes });
    assert.equal(readVerifiedGpuCacheEntry(resolveVerifyGpuCacheDir(root, env), snap), null);
  }

  // 3. Degraded gpu-visual-diff (self-only-fallback) passes exit 0 but MUST NOT write cache.
  {
    const stubs = makeStubRunners({ diffMode: 'self-only-fallback', diffDegraded: true });
    assert.equal(
      await runVerifyGpu(false, {
        cwd: root,
        env,
        hasLocalGpuEnv: () => ({ ok: true }),
        runCmd: stubs.runCmd,
        snapshotOpts: defaultProbes,
        log: () => {},
        error: () => {},
      }),
      0,
    );
    const snap = await computeVerifyGpuSnapshot({ cwd: root, env, ...defaultProbes });
    assert.equal(readVerifiedGpuCacheEntry(resolveVerifyGpuCacheDir(root, env), snap), null, 'degraded run must not cache');
  }

  // 4. Corrupted / incomplete / non-passed cache files are rejected (fail-closed).
  {
    const snap = await computeVerifyGpuSnapshot({ cwd: root, env, ...defaultProbes });
    assert.equal(snap.ok, true);
    const cacheDir = resolveVerifyGpuCacheDir(root, env);
    mkdirSync(cacheDir, { recursive: true });
    const entryPath = join(cacheDir, `${snap.key}.json`);

    writeFileSync(entryPath, '{not valid json', 'utf8');
    assert.equal(readVerifiedGpuCacheEntry(cacheDir, snap), null, 'corrupt JSON must miss');

    const badPayloads = [
      { version: 1, schema: VERIFY_GPU_CACHE_SCHEMA, key: snap.key, status: 'failed', complete: true, degraded: false, skipped: false },
      { version: 1, schema: VERIFY_GPU_CACHE_SCHEMA, key: snap.key, status: 'passed', complete: false, degraded: false, skipped: false },
      { version: 1, schema: VERIFY_GPU_CACHE_SCHEMA, key: snap.key, status: 'passed', complete: true, degraded: true, skipped: false },
      { version: 1, schema: VERIFY_GPU_CACHE_SCHEMA, key: snap.key, status: 'passed', complete: true, degraded: false, skipped: true },
      {
        version: 1,
        schema: VERIFY_GPU_CACHE_SCHEMA,
        key: snap.key,
        status: 'passed',
        complete: true,
        degraded: false,
        skipped: false,
        gpu: 'CPU',
        baseRef: snap.baseRef,
        baseSha: snap.baseSha,
        uiTreeFingerprint: snap.uiTreeFingerprint,
        checks: { gpuMotion: 'passed', gpuBanding: 'passed', gpuVisualDiff: 'passed', gpuVisualDiffMode: 'base-vs-head', gpuVisualDiffScenes: 20, gpuVisualDiffFail: 0 },
      },
      {
        version: 1,
        schema: VERIFY_GPU_CACHE_SCHEMA,
        key: snap.key,
        status: 'passed',
        complete: true,
        degraded: false,
        skipped: false,
        gpu: 'Vulkan (NVIDIA GeForce RTX 5080)',
        baseRef: snap.baseRef,
        baseSha: snap.baseSha,
        uiTreeFingerprint: snap.uiTreeFingerprint,
        checks: { gpuMotion: 'passed', gpuBanding: 'passed', gpuVisualDiff: 'passed', gpuVisualDiffMode: 'self-only', gpuVisualDiffScenes: 20, gpuVisualDiffFail: 0 },
      },
    ];
    for (const bad of badPayloads) {
      writeFileSync(entryPath, JSON.stringify(bad), 'utf8');
      assert.equal(readVerifiedGpuCacheEntry(cacheDir, snap), null, `invalid entry must miss: ${JSON.stringify(bad)}`);
    }
    rmSync(entryPath, { force: true });
  }

  // 5. Missing ui-tree stamp invalidates cache reuse (never relaxes pre-push/release stamp semantics).
  {
    const stubs = makeStubRunners();
    assert.equal(
      await runVerifyGpu(false, {
        cwd: root,
        env,
        hasLocalGpuEnv: () => ({ ok: true }),
        runCmd: stubs.runCmd,
        snapshotOpts: defaultProbes,
        log: () => {},
        error: () => {},
      }),
      0,
    );
    // Delete amdl-ui-visual-stamps.json -> next --gpu-auto must re-verify on hardware!
    const stampPath = join(root, '.git', UI_GPU_STAMP_FILENAME);
    rmSync(stampPath, { force: true });
    stubs.calls.length = 0;
    assert.equal(
      await runVerifyGpu(false, {
        cwd: root,
        env,
        hasLocalGpuEnv: () => ({ ok: true }),
        runCmd: stubs.runCmd,
        snapshotOpts: defaultProbes,
        log: () => {},
        error: () => {},
      }),
      0,
    );
    assert.deepEqual(stubs.calls.map((c) => c.label), ['gpu-motion', 'gpu-banding', 'gpu-visual-diff']);
  }

  // 6. Unknown input (probeGpuEnv failure) fails closed: neither reads nor writes cache.
  {
    const stubs = makeStubRunners();
    assert.equal(
      await runVerifyGpu(false, {
        cwd: root,
        env,
        hasLocalGpuEnv: () => ({ ok: true }),
        runCmd: stubs.runCmd,
        snapshotOpts: { ...defaultProbes, probeGpuEnv: () => ({ ok: false, reason: 'vulkaninfo failed' }) },
        log: () => {},
        error: () => {},
      }),
      0,
    );
    assert.deepEqual(stubs.calls.map((c) => c.label), ['gpu-motion', 'gpu-banding', 'gpu-visual-diff']);
  }
});

test('concurrent working-tree modification mid-run prevents polluting cache or stamp', async (t) => {
  const { root, defaultProbes } = createFakeRepo(t);
  const env = { ...process.env, AMDL_SKIP_GPU_TESTS: '', AMDL_SKIP_GPU_BANDING: '' };

  const stubs = makeStubRunners({
    onStep: async (label) => {
      if (label === 'gpu-banding') {
        // Simulate concurrent edit while GPU verification is in flight!
        writeFileSync(join(root, 'apps/desktop/internal/ui/home.go'), 'package ui // mutated mid-run\n');
      }
    },
  });

  assert.equal(
    await runVerifyGpu(false, {
      cwd: root,
      env,
      hasLocalGpuEnv: () => ({ ok: true }),
      runCmd: stubs.runCmd,
      snapshotOpts: defaultProbes,
      log: () => {},
      error: () => {},
    }),
    0,
  );
  assert.equal(readUiGpuVerificationStamps(root).length, 0, 'mid-run mutation must not record torn UI stamp');
  const postSnap = await computeVerifyGpuSnapshot({ cwd: root, env, ...defaultProbes });
  assert.equal(readVerifiedGpuCacheEntry(resolveVerifyGpuCacheDir(root, env), postSnap), null, 'mid-run mutation must not pollute cache');

  // Next run on the settled tree must run full GPU checks, then subsequent run hits cache.
  const stubs2 = makeStubRunners();
  assert.equal(
    await runVerifyGpu(false, {
      cwd: root,
      env,
      hasLocalGpuEnv: () => ({ ok: true }),
      runCmd: stubs2.runCmd,
      snapshotOpts: defaultProbes,
      log: () => {},
      error: () => {},
    }),
    0,
  );
  assert.deepEqual(stubs2.calls.map((c) => c.label), ['gpu-motion', 'gpu-banding', 'gpu-visual-diff']);

  stubs2.calls.length = 0;
  assert.equal(
    await runVerifyGpu(false, {
      cwd: root,
      env,
      hasLocalGpuEnv: () => ({ ok: true }),
      runCmd: stubs2.runCmd,
      snapshotOpts: defaultProbes,
      log: () => {},
      error: () => {},
    }),
    0,
  );
  assert.deepEqual(stubs2.calls, []);
});

test('mid-run baseline ref change prevents caching, and missing baseline ref fails closed', async (t) => {
  const { root, defaultProbes } = createFakeRepo(t);
  const env = { ...process.env, AMDL_SKIP_GPU_TESTS: '', AMDL_SKIP_GPU_BANDING: '' };

  // Move origin/main while gpu-visual-diff is running.
  const stubs = makeStubRunners({
    onStep: async (label) => {
      if (label === 'gpu-visual-diff') {
        git(root, ['commit', '--allow-empty', '-q', '-m', 'moved base mid-run']);
        const sha = git(root, ['rev-parse', 'HEAD']);
        git(root, ['update-ref', 'refs/remotes/origin/main', sha]);
      }
    },
  });
  assert.equal(
    await runVerifyGpu(false, {
      cwd: root,
      env,
      hasLocalGpuEnv: () => ({ ok: true }),
      runCmd: stubs.runCmd,
      snapshotOpts: defaultProbes,
      log: () => {},
      error: () => {},
    }),
    0,
  );
  const postSnap = await computeVerifyGpuSnapshot({ cwd: root, env, ...defaultProbes });
  assert.equal(readVerifiedGpuCacheEntry(resolveVerifyGpuCacheDir(root, env), postSnap), null);

  // Missing baseline ref -> snapshot fails closed (ok=false) and run does not cache.
  const noBaseSnap = await computeVerifyGpuSnapshot({ cwd: root, env, baseRef: null, ...defaultProbes });
  assert.equal(noBaseSnap.ok, false);
});

test('incomplete gpu-motion (CPU/empty renderer) or incomplete gpu-banding output never caches', async (t) => {
  const { root, defaultProbes } = createFakeRepo(t);
  const env = { ...process.env, AMDL_SKIP_GPU_TESTS: '', AMDL_SKIP_GPU_BANDING: '' };

  const cpuStubs = makeStubRunners({ motionGpu: 'CPU' });
  assert.equal(
    await runVerifyGpu(false, {
      cwd: root,
      env,
      hasLocalGpuEnv: () => ({ ok: true }),
      runCmd: cpuStubs.runCmd,
      snapshotOpts: defaultProbes,
      log: () => {},
      error: () => {},
    }),
    0,
  );
  const snap = await computeVerifyGpuSnapshot({ cwd: root, env, ...defaultProbes });
  assert.equal(readVerifiedGpuCacheEntry(resolveVerifyGpuCacheDir(root, env), snap), null);

  const partialBanding = makeStubRunners({ bandingOutput: 'partial output without DONE marker\n' });
  assert.equal(
    await runVerifyGpu(false, {
      cwd: root,
      env,
      hasLocalGpuEnv: () => ({ ok: true }),
      runCmd: partialBanding.runCmd,
      snapshotOpts: defaultProbes,
      log: () => {},
      error: () => {},
    }),
    0,
  );
  assert.equal(readVerifiedGpuCacheEntry(resolveVerifyGpuCacheDir(root, env), snap), null);
});

test('probeLocalToolsEnv tracks motion-lint wrapper and motion-lint-src contents and fails closed when missing', {
  skip: process.platform === 'win32',
}, async (t) => {
  const { binDir, motionLintBin, motionLintSrc } = createFakeRepo(t);
  const envWithBin = { ...process.env, PATH: `${binDir}:${process.env.PATH}` };

  const t1 = await probeLocalToolsEnv({ goBin: 'go', goBuildFlags: ['-trimpath'], env: envWithBin });
  assert.equal(t1.ok, true, t1.reason);
  const t1Again = await probeLocalToolsEnv({ goBin: 'go', goBuildFlags: ['-trimpath'], env: envWithBin });
  assert.equal(t1Again.fingerprint, t1.fingerprint);

  writeFileSync(join(motionLintSrc, 'main.go'), 'package main\nconst ver = 99\n');
  const t2 = await probeLocalToolsEnv({ goBin: 'go', goBuildFlags: ['-trimpath'], env: envWithBin });
  assert.equal(t2.ok, true);
  assert.notEqual(t2.fingerprint, t1.fingerprint, 'motion-lint-src change must change tool fingerprint');

  writeFileSync(motionLintBin, '#!/bin/sh\n# changed wrapper\nexit 0\n');
  chmodSync(motionLintBin, 0o755);
  const t3 = await probeLocalToolsEnv({ goBin: 'go', goBuildFlags: ['-trimpath'], env: envWithBin });
  assert.equal(t3.ok, true);
  assert.notEqual(t3.fingerprint, t2.fingerprint, 'motion-lint wrapper change must change tool fingerprint');

  const missing = await probeLocalToolsEnv({ goBin: 'go', goBuildFlags: ['-trimpath'], env: { PATH: '/nonexistent' } });
  assert.equal(missing.ok, false);
});

test('probeLocalGpuDriverEnv is deterministic on a hardware GPU host and reacts to VK_ICD_FILENAMES', {
  skip: process.platform !== 'linux' || !existsSync('/dev/dri/renderD128'),
}, async () => {
  const g1 = await probeLocalGpuDriverEnv({ env: process.env });
  const g2 = await probeLocalGpuDriverEnv({ env: process.env });
  assert.equal(g1.ok, true, g1.reason);
  assert.equal(g1.fingerprint, g2.fingerprint);

  const g3 = await probeLocalGpuDriverEnv({
    env: { ...process.env, VK_ICD_FILENAMES: '/nonexistent/custom_icd.json' },
  });
  // Either fails closed (vulkaninfo rejects bad ICD) or produces a different fingerprint.
  assert.ok(!g3.ok || g3.fingerprint !== g1.fingerprint);
});

test('writeVerifiedGpuCacheEntry writes atomically and preserves valid entries under concurrent writes', async (t) => {
  const { root, defaultProbes } = createFakeRepo(t);
  const env = { ...process.env };
  const snap = await computeVerifyGpuSnapshot({ cwd: root, env, ...defaultProbes });
  assert.equal(snap.ok, true);
  assert.equal(recordUiGpuVerificationStamp('verify-auto', { cwd: root, gpu: 'Vulkan (NVIDIA GeForce RTX 5080)' }), true);
  const cacheDir = resolveVerifyGpuCacheDir(root, env);

  const entry = {
    version: 1,
    schema: VERIFY_GPU_CACHE_SCHEMA,
    key: snap.key,
    status: 'passed',
    complete: true,
    degraded: false,
    skipped: false,
    gpu: 'Vulkan (NVIDIA GeForce RTX 5080)',
    baseRef: snap.baseRef,
    baseSha: snap.baseSha,
    uiTreeFingerprint: snap.uiTreeFingerprint,
    verifiedAt: new Date().toISOString(),
    checks: {
      gpuMotion: 'passed',
      gpuBanding: 'passed',
      gpuVisualDiff: 'passed',
      gpuVisualDiffMode: 'base-vs-head',
      gpuVisualDiffScenes: 20,
      gpuVisualDiffFail: 0,
    },
    diffSummary: 'total=20',
    diffWarnings: [],
    diffChanged: [],
  };
  await Promise.all(Array.from({ length: 8 }, () => Promise.resolve(writeVerifiedGpuCacheEntry(cacheDir, entry))));
  const loaded = readVerifiedGpuCacheEntry(cacheDir, snap);
  assert.ok(loaded);
  assert.equal(loaded.key, snap.key);
  assert.equal(loaded.gpu, 'Vulkan (NVIDIA GeForce RTX 5080)');
});
