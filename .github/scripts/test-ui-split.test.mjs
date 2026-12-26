import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const REPO_ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '../..');

function createFixture(t, { includeUi = true, includeExternal = true } = {}) {
  const root = mkdtempSync(join(tmpdir(), 'amdl-test-ui-split-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));

  copyFileSync(join(REPO_ROOT, 'Makefile'), join(root, 'Makefile'));
  mkdirSync(join(root, '.github/scripts'), { recursive: true });
  copyFileSync(join(REPO_ROOT, '.github/scripts/test-ui-split.sh'), join(root, '.github/scripts/test-ui-split.sh'));
  writeFileSync(join(root, 'go.mod'), 'module amdl\n\ngo 1.25\n');

  if (includeUi) {
    const uiDir = join(root, 'apps/desktop/internal/ui');
    mkdirSync(uiDir, { recursive: true });
    writeFileSync(join(uiDir, 'check_test.go'), `package ui

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func record(t *testing.T) {
	t.Helper()
	_ = os.Getenv("TEST_RUN_NONCE")
	if out := os.Getenv("PROBE_OUT"); out != "" {
		f, err := os.OpenFile(out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(f, t.Name(), os.Getpid())
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if os.Getenv("CRASH_TEST") == t.Name() {
		fmt.Fprintln(os.Stderr, "forced crash in", t.Name())
		os.Exit(2)
	}
	for _, name := range strings.Split(os.Getenv("FAIL_TESTS"), ",") {
		if name != "" && name == t.Name() {
			t.Fatalf("forced failure in %s", t.Name())
		}
	}
}

// Shard 1: ^Test(GPUDiffSettings|TransitionGate|Settings(Narrow|Wheel|Nav|Scroll)|Rule|RemoteWrapper)
func TestGPUDiffSettingsLayout(t *testing.T) {
	record(t)
	t.Run("Sub", func(t *testing.T) { record(t) })
}

func TestTransitionGateMatrix(t *testing.T) { record(t) }

// Shard 2: ^TestGPUDiff[^S]
func TestGPUDiffInventory(t *testing.T) {
	record(t)
	t.Run("Sub", func(t *testing.T) { record(t) })
}

// Shard 3: ^Test(GPUVisual|[A-FH-N])
func TestGPUVisualHome(t *testing.T) { record(t) }

func TestAlbum(t *testing.T) {
	record(t)
	t.Run("Zebra", func(t *testing.T) { record(t) })
	t.Run("TestApple", func(t *testing.T) { record(t) })
}

func TestNew(t *testing.T) { record(t) }

// Shard 4: catch-all -skip union of Shards 1-3 (including bare TestGPUDiff,
// TestGPUDiffS* non-Settings, TestO-Z, Test_under, Example, and FuzzSeed).
func TestGPUDiff(t *testing.T) { record(t) }

func TestGPUDiffSomething(t *testing.T) { record(t) }

func TestOpen(t *testing.T) {
	record(t)
	t.Run("Album", func(t *testing.T) { record(t) })
	t.Run("TestApple", func(t *testing.T) { record(t) })
}

func TestZebra(t *testing.T) { record(t) }

func Test_under(t *testing.T) { record(t) }

func Example() {
	_ = os.Getenv("TEST_RUN_NONCE")
	if out := os.Getenv("PROBE_OUT"); out != "" {
		if f, err := os.OpenFile(out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); err == nil {
			fmt.Fprintln(f, "Example", os.Getpid())
			_ = f.Close()
		}
	}
	fmt.Println("ok")
	// Output: ok
}

func FuzzSeed(f *testing.F) {
	f.Add("seed")
	f.Fuzz(func(t *testing.T, _ string) { record(t) })
}
`);
  }

  if (includeExternal) {
    const extDir = join(root, 'internal/probe');
    mkdirSync(extDir, { recursive: true });
    writeFileSync(join(extDir, 'probe_test.go'), `package probe

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestExternal(t *testing.T) {
	_ = os.Getenv("TEST_RUN_NONCE")
	if out := os.Getenv("PROBE_OUT"); out != "" {
		f, err := os.OpenFile(out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintln(f, t.Name(), os.Getpid())
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range strings.Split(os.Getenv("FAIL_TESTS"), ",") {
		if name != "" && name == t.Name() {
			t.Fatalf("forced failure in %s", t.Name())
		}
	}
}
`);
  }

  return root;
}

// Reuse the host Go build cache while isolating test-result cache entries via
// TEST_RUN_NONCE so tests avoid cold stdlib rebuilds. On CI where Script tests
// run with a cold GOCACHE in parallel with cover-ui.test.mjs, pre-warming
// stdlib once avoids redundant parallel stdlib compilation under CPU contention.
let stdlibWarmed = false;
function warmStdlibOnce(root) {
  if (stdlibWarmed) return;
  const res = spawnSync('go', ['build', '-trimpath', 'testing', 'fmt', 'os', 'strings'], {
    cwd: root,
    encoding: 'utf8',
    timeout: 180000,
    env: { ...process.env, GOWORK: 'off' },
  });
  assert.equal(res.error, undefined, `stdlib warm-up errored/timed out: ${res.error}`);
  assert.equal(res.status, 0, `${res.stdout}\n${res.stderr}`);
  stdlibWarmed = true;
}

function runMakeTest(root, extraEnv = {}, makeArgs = []) {
  warmStdlibOnce(root);
  return spawnSync('make', ['test', ...makeArgs], {
    cwd: root,
    encoding: 'utf8',
    timeout: 180000,
    env: { ...process.env, GOWORK: 'off', ...extraEnv },
  });
}

test('make test splits apps/desktop/internal/ui into four processes, covers all tests/subtests/examples/fuzz seeds, and preserves Go test cache', {
  skip: process.platform === 'win32',
}, (t) => {
  const root = createFixture(t);
  const nonce = randomBytes(8).toString('hex');
  const probeOut = join(root, 'probe.out');

  const run1 = runMakeTest(root, { TEST_RUN_NONCE: `${nonce}-probe`, PROBE_OUT: probeOut });
  assert.equal(run1.error, undefined);
  assert.equal(run1.signal, null);
  assert.equal(run1.status, 0, `${run1.stdout}\n${run1.stderr}`);

  const expectedTests = [
    'Example',
    'FuzzSeed/seed#0',
    'TestAlbum',
    'TestAlbum/TestApple',
    'TestAlbum/Zebra',
    'TestExternal',
    'TestGPUDiff',
    'TestGPUDiffInventory',
    'TestGPUDiffInventory/Sub',
    'TestGPUDiffSettingsLayout',
    'TestGPUDiffSettingsLayout/Sub',
    'TestGPUDiffSomething',
    'TestGPUVisualHome',
    'TestNew',
    'TestOpen',
    'TestOpen/Album',
    'TestOpen/TestApple',
    'TestTransitionGateMatrix',
    'TestZebra',
    'Test_under',
  ];

  const records = readFileSync(probeOut, 'utf8').trim().split('\n').filter(Boolean).map((l) => l.split(' '));
  assert.deepEqual(records.map(([name]) => name).sort(), expectedTests);

  const pidByName = new Map(records);
  const uiPids = new Set(records.filter(([name]) => name !== 'TestExternal').map(([, pid]) => pid));
  assert.equal(uiPids.size, 4, `expected exactly 4 UI processes, got ${[...uiPids].join(', ')}`);

  // Verify exact shard ownership across all 4 shards.
  const shard1Pid = pidByName.get('TestGPUDiffSettingsLayout');
  const shard2Pid = pidByName.get('TestGPUDiffInventory');
  const shard3Pid = pidByName.get('TestGPUVisualHome');
  const shard4Pid = pidByName.get('TestGPUDiff');
  assert.equal(new Set([shard1Pid, shard2Pid, shard3Pid, shard4Pid]).size, 4);
  assert.equal(pidByName.get('TestTransitionGateMatrix'), shard1Pid);
  assert.equal(pidByName.get('TestAlbum'), shard3Pid);
  assert.equal(pidByName.get('TestNew'), shard3Pid);
  assert.equal(pidByName.get('TestGPUDiffSomething'), shard4Pid);
  assert.equal(pidByName.get('TestOpen'), shard4Pid);
  assert.equal(pidByName.get('TestZebra'), shard4Pid);
  assert.equal(pidByName.get('Test_under'), shard4Pid);
  assert.equal(pidByName.get('Example'), shard4Pid);
  assert.equal(pidByName.get('FuzzSeed/seed#0'), shard4Pid);

  // First clean run with fresh nonce must execute uncached; identical rerun hits Go test cache.
  const cacheNonce = `${nonce}-cache`;
  const warm = runMakeTest(root, { TEST_RUN_NONCE: cacheNonce, PROBE_OUT: '' });
  assert.equal(warm.status, 0, `${warm.stdout}\n${warm.stderr}`);
  assert.doesNotMatch(warm.stdout, /\(cached\)/, `fresh nonce should run uncached:\n${warm.stdout}`);

  const cached = runMakeTest(root, { TEST_RUN_NONCE: cacheNonce, PROBE_OUT: '' });
  assert.equal(cached.status, 0, `${cached.stdout}\n${cached.stderr}`);
  const cachedUiLines = cached.stdout.split('\n').filter((l) => l.includes('apps/desktop/internal/ui') && l.includes('(cached)'));
  assert.equal(cachedUiLines.length, 4, `expected 4 cached UI lines:\n${cached.stdout}`);
  assert.match(cached.stdout, /internal\/probe.*\(cached\)/);

  // Propagate exact failures and crashes from any of the 4 UI shards or non-UI packages.
  for (const [label, extraEnv, expectedPattern] of [
    ['UI shard 1 subtest failure', { FAIL_TESTS: 'TestGPUDiffSettingsLayout/Sub' }, /--- FAIL: TestGPUDiffSettingsLayout\/Sub[\s\S]*forced failure in TestGPUDiffSettingsLayout\/Sub/],
    ['UI shard 2 subtest failure', { FAIL_TESTS: 'TestGPUDiffInventory/Sub' }, /--- FAIL: TestGPUDiffInventory\/Sub[\s\S]*forced failure in TestGPUDiffInventory\/Sub/],
    ['UI shard 2 crash', { CRASH_TEST: 'TestGPUDiffInventory' }, /forced crash in TestGPUDiffInventory[\s\S]*FAIL\tamdl\/apps\/desktop\/internal\/ui/],
    ['UI shard 3 subtest failure', { FAIL_TESTS: 'TestAlbum/Zebra' }, /--- FAIL: TestAlbum\/Zebra[\s\S]*forced failure in TestAlbum\/Zebra/],
    ['UI shard 4 subtest failure', { FAIL_TESTS: 'TestOpen/TestApple' }, /--- FAIL: TestOpen\/TestApple[\s\S]*forced failure in TestOpen\/TestApple/],
    ['UI shard 4 crash', { CRASH_TEST: 'TestGPUDiff' }, /forced crash in TestGPUDiff[\s\S]*FAIL\tamdl\/apps\/desktop\/internal\/ui/],
    ['non-UI failure', { FAIL_TESTS: 'TestExternal' }, /--- FAIL: TestExternal[\s\S]*forced failure in TestExternal/],
  ]) {
    const res = runMakeTest(root, { TEST_RUN_NONCE: `${nonce}-${label}`, ...extraEnv });
    assert.equal(res.error, undefined, `${label} errored/timed out: ${res.error}`);
    assert.equal(res.signal, null, `${label} killed by signal ${res.signal}`);
    assert.equal(res.status, 2, `${label} must fail make test with recipe exit status 2`);
    const combined = `${res.stdout}\n${res.stderr}`;
    assert.doesNotMatch(combined, /\[build failed\]/, `${label} hit build failure instead of test failure`);
    assert.match(combined, expectedPattern, `${label} missing expected failure output:\n${combined}`);
  }

  // TEST_UI_SPLIT=0 single-process baseline on the same fixture.
  const baselineOut = join(root, 'baseline.out');
  const base = runMakeTest(root, { TEST_RUN_NONCE: `${nonce}-base`, PROBE_OUT: baselineOut }, ['TEST_UI_SPLIT=0']);
  assert.equal(base.status, 0, `${base.stdout}\n${base.stderr}`);
  const baseRecords = readFileSync(baselineOut, 'utf8').trim().split('\n').filter(Boolean).map((l) => l.split(' '));
  assert.deepEqual(baseRecords.map(([name]) => name).sort(), expectedTests);
  const basePids = new Set(baseRecords.filter(([n]) => n !== 'TestExternal').map(([, p]) => p));
  assert.equal(basePids.size, 1);
});

test('make test handles UI-only and non-UI-only modules cleanly', {
  skip: process.platform === 'win32',
}, (t) => {
  const nonce = randomBytes(8).toString('hex');

  const uiOnly = createFixture(t, { includeUi: true, includeExternal: false });
  const uiOut = join(uiOnly, 'probe.out');
  const r1 = runMakeTest(uiOnly, { TEST_RUN_NONCE: `${nonce}-ui`, PROBE_OUT: uiOut });
  assert.equal(r1.status, 0, `${r1.stdout}\n${r1.stderr}`);
  assert.equal(new Set(readFileSync(uiOut, 'utf8').trim().split('\n').map((l) => l.split(' ')[1])).size, 4);

  const extOnly = createFixture(t, { includeUi: false, includeExternal: true });
  const extOut = join(extOnly, 'probe.out');
  const r2 = runMakeTest(extOnly, { TEST_RUN_NONCE: `${nonce}-ext`, PROBE_OUT: extOut });
  assert.equal(r2.status, 0, `${r2.stdout}\n${r2.stderr}`);
  assert.match(readFileSync(extOut, 'utf8'), /^TestExternal \d+/m);
});
