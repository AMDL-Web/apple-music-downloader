import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { test } from 'node:test';
import { report, splitVet } from './ci-benchmark.mjs';

function timing(name, start, end, conclusion = 'success') {
  const date = seconds => new Date(seconds * 1000).toISOString();
  return { name, started_at: date(start), completed_at: date(end), conclusion };
}

test('image comparison charges startup to the first run, but not warm repeat or teardown', () => {
  const jobs = [
    { ...timing('console / image-build', 2, 100), steps: [
      timing('Initialize containers', 3, 23),
      timing('Go setup', 24, 34),
      timing('First run', 40, 70),
      timing('Warm repeat', 71, 91),
    ] },
    { ...timing('console / build', 5, 90), steps: [
      timing('Go setup', 6, 16),
      timing('Install Chromium', 20, 33),
      timing('First run', 35, 65),
      timing('Warm repeat', 66, 86),
    ] },
    timing('report', 100, 102),
  ];
  const rows = report(jobs, 'console', 'abc').split('\n').filter(line => line.startsWith('| console'));
  assert.deepEqual(rows, [
    '| console / image-build | success | 10.0 | 20.0 | 30.0 | 68.0 | 20.0 | 98.0 |',
    '| console / build | success | 10.0 | 13.0 | 30.0 | 60.0 | 20.0 | 85.0 |',
  ]);
});

test('failed runs cannot look like fast samples; skipped jobs are not measurements', () => {
  const jobs = [
    { ...timing('cover / module', 5, 20, 'failure'), steps: [
      timing('First run', 10, 19, 'failure'),
      timing('Warm repeat', 19, 19, 'skipped'),
    ] },
    timing('console / image-build', 0, 0, 'skipped'),
  ];
  assert.match(report(jobs, 'cover', 'abc'), /cover \/ module \| failure \| — \| — \| — \| — \| — \| 15\.0/);
  assert.throws(() => report(jobs, 'console', 'abc'), /No benchmark jobs/);
});

test('split vet redirects all three cross targets but neither native tool', { skip: process.platform !== 'linux' }, () => {
  // Exercise the real recursive make, substituting only the Go executable.
  const output = execFileSync('make', ['-s', '--no-print-directory', splitVet, 'vet',
    `GO=sh -c 'echo "$$GOOS:$$GOCACHE"'`], {
    cwd: new URL('../../', import.meta.url),
    env: { ...process.env, GOOS: 'linux', MAKEFLAGS: '', GOCACHE: '/plain', BENCH_CROSS: '/disposable' },
    encoding: 'utf8',
  });
  assert.deepEqual(output.trim().split('\n').sort(), [
    'darwin:/disposable', 'js:/disposable', 'linux:/plain', 'linux:/plain', 'windows:/disposable',
  ]);
});
