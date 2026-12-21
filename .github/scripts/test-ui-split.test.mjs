import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { copyFileSync, cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { dirname, join, resolve } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const REPO_ROOT = resolve(dirname(fileURLToPath(import.meta.url)), '../..');

function createFixture(t, { includeUi = true, includeExternal = true } = {}) {
  const root = mkdtempSync(join(tmpdir(), 'amdl-test-ui-split-'));
  const gocache = mkdtempSync(join(tmpdir(), 'amdl-test-ui-split-gocache-'));
  t.after(() => {
    rmSync(root, { recursive: true, force: true });
    rmSync(gocache, { recursive: true, force: true });
  });

  copyFileSync(join(REPO_ROOT, 'Makefile'), join(root, 'Makefile'));
  cpSync(join(REPO_ROOT, '.github/scripts'), join(root, '.github/scripts'), { recursive: true });
  cpSync(join(REPO_ROOT, 'scripts'), join(root, 'scripts'), { recursive: true });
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
	out := os.Getenv("PROBE_OUT")
	if out != "" {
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
		os.Exit(2)
	}
	for _, name := range strings.Split(os.Getenv("FAIL_TESTS"), ",") {
		if name != "" && name == t.Name() {
			t.Fatalf("forced failure in %s", t.Name())
		}
	}
}

func TestAlbum(t *testing.T) {
	record(t)
	t.Run("Zebra", func(t *testing.T) { record(t) })
	t.Run("TestApple", func(t *testing.T) { record(t) })
}

func TestNew(t *testing.T) { record(t) }

func TestOpen(t *testing.T) {
	record(t)
	t.Run("Album", func(t *testing.T) { record(t) })
	t.Run("TestApple", func(t *testing.T) { record(t) })
}

func TestZebra(t *testing.T) { record(t) }

func Test_under(t *testing.T) { record(t) }

func Example() {
	out := os.Getenv("PROBE_OUT")
	if out != "" {
		f, err := os.OpenFile(out, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err == nil {
			fmt.Fprintln(f, "Example", os.Getpid())
			_ = f.Close()
		}
	}
	fmt.Println("ok")
	// Output: ok
}

func FuzzSeed(f *testing.F) {
	f.Add("seed")
	f.Fuzz(func(t *testing.T, _ string) {
		record(t)
	})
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
	out := os.Getenv("PROBE_OUT")
	if out != "" {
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

  return { root, gocache };
}

function runMakeTest(root, gocache, extraEnv = {}, makeArgs = []) {
  return spawnSync('make', ['test', ...makeArgs], {
    cwd: root,
    encoding: 'utf8',
    timeout: 60000,
    env: {
      ...process.env,
      GOCACHE: gocache,
      GOWORK: 'off',
      ...extraEnv,
    },
  });
}

test('make test splits apps/desktop/internal/ui into two processes, covers all tests/subtests/examples/fuzz seeds, and preserves Go test result cache', {
  skip: process.platform === 'win32',
}, (t) => {
  const { root, gocache } = createFixture(t);
  const probeOut = join(root, 'probe.out');

  const run1 = runMakeTest(root, gocache, { PROBE_OUT: probeOut });
  assert.equal(run1.status, 0, `${run1.stdout}\n${run1.stderr}`);

  const records = readFileSync(probeOut, 'utf8')
    .trim()
    .split('\n')
    .filter(Boolean)
    .map((line) => line.split(' '));
  const names = records.map(([name]) => name);
  const expectedNames = [
    'Example',
    'FuzzSeed/seed#0',
    'TestAlbum',
    'TestAlbum/TestApple',
    'TestAlbum/Zebra',
    'TestExternal',
    'TestNew',
    'TestOpen',
    'TestOpen/Album',
    'TestOpen/TestApple',
    'TestZebra',
    'Test_under',
  ];
  assert.deepEqual([...names].sort(), expectedNames);

  const uiPids = new Set(records.filter(([name]) => name !== 'TestExternal').map(([, pid]) => pid));
  assert.equal(uiPids.size, 2, `expected exactly 2 UI processes, got ${[...uiPids].join(', ')}`);

  // Unchanged reruns without test-side file mutation must hit Go's native test
  // result cache for non-UI packages and both UI halves.
  const warm = runMakeTest(root, gocache, { PROBE_OUT: '' });
  assert.equal(warm.status, 0, `${warm.stdout}\n${warm.stderr}`);
  const cached = runMakeTest(root, gocache, { PROBE_OUT: '' });
  assert.equal(cached.status, 0, `${cached.stdout}\n${cached.stderr}`);
  const cachedUiLines = cached.stdout
    .split('\n')
    .filter((line) => line.includes('apps/desktop/internal/ui') && line.includes('(cached)'));
  assert.equal(cachedUiLines.length, 2, `expected 2 cached UI lines, got:\n${cached.stdout}`);
  assert.match(cached.stdout, /internal\/probe.*\(cached\)/);
});

test('make test propagates failures and crashes from either UI half or non-UI packages', {
  skip: process.platform === 'win32',
}, (t) => {
  const { root, gocache } = createFixture(t);

  for (const [label, extraEnv] of [
    ['UI half 1 subtest failure', { FAIL_TESTS: 'TestAlbum/Zebra' }],
    ['UI half 2 subtest failure', { FAIL_TESTS: 'TestOpen/TestApple' }],
    ['UI half 2 crash', { CRASH_TEST: 'TestZebra' }],
    ['non-UI failure', { FAIL_TESTS: 'TestExternal' }],
  ]) {
    const res = runMakeTest(root, gocache, extraEnv);
    assert.notEqual(res.status, 0, `${label} must fail make test`);
  }
});

test('make test handles UI-only modules, non-UI-only modules, and TEST_UI_SPLIT=0 baseline mode', {
  skip: process.platform === 'win32',
}, (t) => {
  // UI-only checkout (no non-UI packages)
  {
    const { root, gocache } = createFixture(t, { includeUi: true, includeExternal: false });
    const probeOut = join(root, 'probe.out');
    const res = runMakeTest(root, gocache, { PROBE_OUT: probeOut });
    assert.equal(res.status, 0, `${res.stdout}\n${res.stderr}`);
    const pids = new Set(readFileSync(probeOut, 'utf8').trim().split('\n').map((l) => l.split(' ')[1]));
    assert.equal(pids.size, 2);
  }

  // Non-UI-only checkout
  {
    const { root, gocache } = createFixture(t, { includeUi: false, includeExternal: true });
    const probeOut = join(root, 'probe.out');
    const res = runMakeTest(root, gocache, { PROBE_OUT: probeOut });
    assert.equal(res.status, 0, `${res.stdout}\n${res.stderr}`);
    assert.match(readFileSync(probeOut, 'utf8'), /TestExternal/);
  }

  // TEST_UI_SPLIT=0 single-process baseline
  {
    const { root, gocache } = createFixture(t, { includeUi: true, includeExternal: true });
    const probeOut = join(root, 'probe.out');
    const res = runMakeTest(root, gocache, { PROBE_OUT: probeOut }, ['TEST_UI_SPLIT=0']);
    assert.equal(res.status, 0, `${res.stdout}\n${res.stderr}`);
    const records = readFileSync(probeOut, 'utf8').trim().split('\n').map((l) => l.split(' '));
    const uiPids = new Set(records.filter(([name]) => name !== 'TestExternal').map(([, pid]) => pid));
    assert.equal(uiPids.size, 1);
  }
});
