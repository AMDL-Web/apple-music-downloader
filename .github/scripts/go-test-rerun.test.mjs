import test from 'node:test';
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';
import {
  parseGoTestJson,
  runGoTestWithRerun,
  splitGoTestArgs,
} from './go-test-rerun.mjs';

test('CLI flushes the original assertion even when a large failing package passes on retry', t => {
  const cwd = mkdtempSync(join(tmpdir(), 'go-test-rerun-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  // Use Node as the go binary so `go test` runs this fixture with the real
  // CLI's piped stdout/stderr. A short write can lose the entire failure.
  writeFileSync(join(cwd, 'test'), `
    const Package = 'example/ui', Test = 'TestLate';
    if (process.argv.includes('-run')) {
      console.log(JSON.stringify({ Package, Test, Action: 'pass' }));
      console.log(JSON.stringify({ Package, Action: 'pass' }));
    } else {
      console.log(JSON.stringify({ Package, Action: 'output', Output: 'x'.repeat(2 ** 20) }));
      console.log(JSON.stringify({ Package, Test, Action: 'output', Output: 'detail.go:12: missing row\\n' }));
      console.log(JSON.stringify({ Package, Test, Action: 'fail' }));
      console.log(JSON.stringify({ Package, Action: 'fail' }));
      process.exitCode = 1;
    }
  `);
  const cli = fileURLToPath(new URL('./go-test-rerun.mjs', import.meta.url));
  const result = spawnSync(process.execPath, [cli, '--rerun-fails=1', '--', process.execPath, 'test'], {
    cwd, encoding: 'utf8', maxBuffer: 4 * 1024 * 1024,
  });
  assert.ifError(result.error);
  assert.equal(result.status, 0);
  assert.match(result.stdout, /Reran flaky test\(s\) passed: example\/ui:TestLate/);
  assert.match(result.stderr.slice(-80), /detail\.go:12: missing row/);
});

test('splitGoTestArgs preserves coverage and race flags while stripping -run/-count/-json and keeping -args at end', () => {
  const cover = splitGoTestArgs([
    '-cover',
    '-covermode=set',
    '-coverpkg=./...',
    './...',
    '-args',
    '-test.gocoverdir=/tmp/cover',
  ]);
  assert.deepEqual(cover.initialArgs, [
    '-json',
    '-cover',
    '-covermode=set',
    '-coverpkg=./...',
    './...',
    '-args',
    '-test.gocoverdir=/tmp/cover',
  ]);
  assert.deepEqual(cover.preArgs, ['-cover', '-covermode=set', '-coverpkg=./...']);
  assert.deepEqual(cover.postArgs, ['-args', '-test.gocoverdir=/tmp/cover']);

  const shard = splitGoTestArgs([
    '-race',
    '-run',
    '^(TestA|TestB)$',
    '-count=1',
    'amdl/internal/api',
  ]);
  assert.deepEqual(shard.preArgs, ['-race']);
  assert.deepEqual(shard.postArgs, []);
});

test('parseGoTestJson separates test-level failures from package-level build/TestMain failures', () => {
  const events = [
    JSON.stringify({ Action: 'pass', Package: 'amdl/internal/ok', Elapsed: 0.5 }),
    JSON.stringify({ Action: 'output', Package: 'amdl/internal/media', Test: 'TestFlaky/sub', Output: 'fail sub\n' }),
    JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media', Test: 'TestFlaky/sub' }),
    JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media', Test: 'TestFlaky' }),
    JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media' }),
    JSON.stringify({ Action: 'output', Package: 'amdl/internal/broken', Output: 'compile error\n' }),
    JSON.stringify({ Action: 'fail', Package: 'amdl/internal/broken' }),
  ].join('\n');

  const parsed = parseGoTestJson(events);
  assert.deepEqual(parsed.passedPackages, [{ pkg: 'amdl/internal/ok', elapsed: 0.5 }]);
  assert.deepEqual(parsed.unrerunnablePackages, ['amdl/internal/broken']);
  assert.deepEqual(parsed.rerunPlan, [
    { pkg: 'amdl/internal/media', tests: ['TestFlaky'], regex: '^(TestFlaky)$', required: ['TestFlaky', 'TestFlaky/sub'] },
  ]);
});

test('runGoTestWithRerun recovers a flaky test with ::warning:: and fails on persistent or build failures', () => {
  // 1. Flaky test passes on rerun -> exit 0 + ::warning::
  const calls = [];
  let out = '';
  let err = '';
  const rc1 = runGoTestWithRerun(
    ['--rerun-fails=1', '--', 'go', 'test', '-race', '-run', '^(TestA|TestB)$', 'amdl/internal/media'],
    {
      writeOut: (s) => { out += s; },
      writeErr: (s) => { err += s; },
      exec: (_cmd, args) => {
        calls.push(args);
        if (calls.length === 1) {
          return {
            status: 1,
            stdout: [
              JSON.stringify({ Action: 'output', Package: 'amdl/internal/media', Test: 'TestFlaky', Output: 'boom\n' }),
              JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media', Test: 'TestFlaky' }),
              JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media' }),
            ].join('\n'),
            stderr: '',
          };
        }
        return {
          status: 0,
          stdout: [
            JSON.stringify({ Action: 'pass', Package: 'amdl/internal/media', Test: 'TestFlaky' }),
            JSON.stringify({ Action: 'pass', Package: 'amdl/internal/media' }),
          ].join('\n'),
          stderr: '',
        };
      },
    }
  );
  assert.equal(rc1, 0);
  assert.equal(calls.length, 2);
  assert.deepEqual(calls[1], ['test', '-json', '-race', '-count=1', '-run', '^(TestFlaky)$', 'amdl/internal/media']);
  assert.match(out, /::warning title=Flaky test on main::Reran flaky test\(s\) passed: amdl\/internal\/media:TestFlaky/);
  assert.match(err, /boom/);

  // 2. Persistent failure -> still fails with exit 1
  const rc2 = runGoTestWithRerun(
    ['--rerun-fails=1', '--', 'go', 'test', '-race', './...'],
    {
      writeOut: () => {},
      writeErr: () => {},
      exec: (_cmd, args) => {
        if (!args.includes('-run')) {
          return {
            status: 1,
            stdout: [
              JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media', Test: 'TestAlwaysRed' }),
              JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media' }),
            ].join('\n'),
            stderr: '',
          };
        }
        return { status: 1, stdout: 'FAIL\n', stderr: '' };
      },
    }
  );
  assert.equal(rc2, 1);

  // 3. Package-level build failure without Test name -> refuses rerun
  let buildExecs = 0;
  const rc3 = runGoTestWithRerun(
    ['--rerun-fails=1', '--', 'go', 'test', './...'],
    {
      writeOut: () => {},
      writeErr: () => {},
      exec: () => {
        buildExecs++;
        return {
          status: 1,
          stdout: JSON.stringify({ Action: 'fail', Package: 'amdl/internal/broken' }),
          stderr: '',
        };
      },
    }
  );
  assert.equal(rc3, 1);
  assert.equal(buildExecs, 1);
});

test('a zero exit only recovers tests that passed again in their original package', () => {
  const pkg = 'amdl/internal/queue';
  const event = (Action, Test, Package = pkg) => JSON.stringify({ Package, Action, Test });
  const leaf = 'TestQueue/priority/move,up';
  const initial = [leaf, 'TestQueue/priority', 'TestQueue', undefined].map(name => event('fail', name));
  const other = event('pass', 'TestQueue/priority/other');
  const parent = [event('pass', 'TestQueue/priority'), event('pass', 'TestQueue')];
  const ok = event('pass');
  for (const [name, events, expected] of [
    ['skipped', [event('skip', leaf), ...parent, ok], 1],
    ['replaced by sibling', [other, ...parent, ok], 1],
    ['wrong package', [event('pass', leaf, 'unrelated'), ...parent, ok], 1],
    ['no matches', [ok], 1],
    ['no JSON events', ['ok amdl/internal/queue 0.1s'], 1],
    ['incomplete package', [event('pass', leaf), ...parent], 1],
    ['optional sibling skipped', [event('skip', 'TestQueue/optional'), event('pass', leaf), ...parent, ok], 0],
  ]) {
    let output = '';
    const runs = [{ status: 1, stdout: initial.join('\n') }, { status: 0, stdout: events.join('\n') }];
    const rc = runGoTestWithRerun(['--rerun-fails=1', '--', 'go', 'test', './...'], {
      exec: () => runs.shift(),
      writeOut: s => { output += s; },
      writeErr: s => { output += s; },
    });
    assert.equal(rc, expected, name);
    assert.equal(output.includes('::warning'), expected === 0, name);
    if (name === 'skipped' || name === 'replaced by sibling') assert.ok(output.includes(leaf), output);
  }
});

test('examples and fuzz seeds can recover without an unrelated Test function', () => {
  for (const names of [['ExampleQueue'], ['FuzzQueue/seed#0', 'FuzzQueue']]) {
    const events = Action => [...names, undefined].map(Test =>
      JSON.stringify({ Package: 'amdl/internal/queue', Test, Action })).join('\n');
    const runs = [{ status: 1, stdout: events('fail') }, { status: 0, stdout: events('pass') }];
    const rc = runGoTestWithRerun(['--rerun-fails=1', '--', 'go', 'test', './...'], {
      exec: () => runs.shift(),
      writeOut: () => {},
      writeErr: () => {},
    });
    assert.equal(rc, 0);
    assert.equal(runs.length, 0);
  }
});

test('a named test ending in a panic is a crash, not a retryable assertion', () => {
  const Package = 'amdl/apps/desktop/internal/ui';
  const events = [
    { Action: 'output', Package, Output: 'panic: runtime error: invalid memory address or nil pointer dereference\n' },
    { Action: 'fail', Package, Test: 'TestTheOverviewKeepsEachGroupToItsRows' },
    { Action: 'fail', Package },
  ];
  const result = parseGoTestJson(events.map(event => JSON.stringify(event)).join('\n'));
  assert.deepEqual(result.unrerunnablePackages, [Package]);
  assert.deepEqual(result.rerunPlan, []);
});

test('runGoTestWithRerun refuses rerun on detected data races even when retry would pass', () => {
  let execCount = 0;
  let err = '';
  const rc = runGoTestWithRerun(
    ['--rerun-fails=1', '--', 'go', 'test', '-race', 'amdl/internal/media'],
    {
      writeOut: () => {},
      writeErr: (s) => { err += s; },
      exec: () => {
        execCount++;
        if (execCount === 1) {
          return {
            status: 1,
            stdout: [
              JSON.stringify({ Action: 'run', Package: 'amdl/internal/media', Test: 'TestRacy' }),
              JSON.stringify({ Action: 'output', Package: 'amdl/internal/media', Test: 'TestRacy', Output: '==================\nWARNING: DATA RACE\nWrite at 0x00c000 by goroutine 7:\n' }),
              JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media', Test: 'TestRacy' }),
              JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media' }),
            ].join('\n'),
            stderr: '',
          };
        }
        return { status: 0, stdout: 'ok amdl/internal/media 0.1s\n', stderr: '' };
      },
    }
  );
  assert.equal(rc, 1);
  assert.equal(execCount, 1);
  assert.match(err, /refusing rerun.*DATA RACE/i);
});

test('runGoTestWithRerun refuses rerun when a package times out or leaves a started test without terminal status after a named failure', () => {
  // 1. Named failure + hung TestB + timeout panic
  let execCount = 0;
  let err = '';
  const rc1 = runGoTestWithRerun(
    ['--rerun-fails=1', '--', 'go', 'test', 'amdl/internal/media'],
    {
      writeOut: () => {},
      writeErr: (s) => { err += s; },
      exec: () => {
        execCount++;
        if (execCount === 1) {
          return {
            status: 1,
            stdout: [
              JSON.stringify({ Action: 'run', Package: 'amdl/internal/media', Test: 'TestA' }),
              JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media', Test: 'TestA' }),
              JSON.stringify({ Action: 'run', Package: 'amdl/internal/media', Test: 'TestB' }),
              JSON.stringify({ Action: 'output', Package: 'amdl/internal/media', Output: 'panic: test timed out after 10m0s\n' }),
              JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media' }),
            ].join('\n'),
            stderr: '',
          };
        }
        return { status: 0, stdout: 'ok amdl/internal/media 0.1s\n', stderr: '' };
      },
    }
  );
  assert.equal(rc1, 1);
  assert.equal(execCount, 1);
  assert.match(err, /refusing rerun/);

  // 2. Named failure + started TestC with no terminal event (even without panic text)
  let execCount2 = 0;
  let err2 = '';
  const rc2 = runGoTestWithRerun(
    ['--rerun-fails=1', '--', 'go', 'test', 'amdl/internal/media'],
    {
      writeOut: () => {},
      writeErr: (s) => { err2 += s; },
      exec: () => {
        execCount2++;
        if (execCount2 === 1) {
          return {
            status: 1,
            stdout: [
              JSON.stringify({ Action: 'run', Package: 'amdl/internal/media', Test: 'TestA' }),
              JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media', Test: 'TestA' }),
              JSON.stringify({ Action: 'run', Package: 'amdl/internal/media', Test: 'TestC' }),
              JSON.stringify({ Action: 'fail', Package: 'amdl/internal/media' }),
            ].join('\n'),
            stderr: '',
          };
        }
        return { status: 0, stdout: 'ok amdl/internal/media 0.1s\n', stderr: '' };
      },
    }
  );
  assert.equal(rc2, 1);
  assert.equal(execCount2, 1);
  assert.match(err2, /incomplete\/hung test\(s\): TestC/);
});
