#!/usr/bin/env node
// Runs `go test` with `-json` and, when `--rerun-fails=N` (N > 0) is set,
// reruns only failing top-level tests per package up to N times. If every
// rerun passes, emits a GitHub Actions `::warning::` annotation so flaky tests
// remain visible without turning `main` red on transient runner jitter.
// Build failures, TestMain crashes, and package-level failures without a test
// name are never rerun and fail immediately.
//
// Usage:
//   node .github/scripts/go-test-rerun.mjs --rerun-fails=1 -- go test -race ./...
import { spawnSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

function escapeRegex(s) {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

// Parse a `go test ...` argument slice (everything after `go test`) into:
// - preArgs: flags to keep on rerun (excluding -json, -run, -count)
// - postArgs: everything from `-args` onward (e.g. -test.gocoverdir=...)
// - initialArgs: original args with `-json` injected before `-args`
export function splitGoTestArgs(testArgs) {
  const argsIdx = testArgs.indexOf('-args');
  const head = argsIdx === -1 ? [...testArgs] : testArgs.slice(0, argsIdx);
  const postArgs = argsIdx === -1 ? [] : testArgs.slice(argsIdx);

  const initialArgs = head.includes('-json') ? [...head, ...postArgs] : ['-json', ...head, ...postArgs];

  // Flags that take a separate value argument when written without `=`.
  const valueFlags = new Set([
    '-bench', '-benchtime', '-blockprofile', '-blockprofilerate', '-c',
    '-count', '-covermode', '-coverpkg', '-coverprofile', '-cpu', '-cpuprofile',
    '-exec', '-fuzz', '-fuzzminimizetime', '-fuzztime', '-gcflags', '-ldflags',
    '-list', '-memprofile', '-memprofilerate', '-mod', '-modfile', '-mutexprofile',
    '-mutexprofilefraction', '-o', '-outputdir', '-overlay', '-p', '-parallel',
    '-pkgdir', '-run', '-shuffle', '-skip', '-tags', '-timeout', '-trace', '-vet',
  ]);
  const stripFlags = new Set(['-json', '-run', '-count']);

  const preArgs = [];
  for (let i = 0; i < head.length; i++) {
    const tok = head[i];
    if (!tok.startsWith('-')) {
      // Package pattern (e.g. `./...` or `amdl/internal/api`); replaced per package on rerun.
      continue;
    }
    const eqIdx = tok.indexOf('=');
    const flagName = eqIdx === -1 ? tok : tok.slice(0, eqIdx);
    const normalized = flagName.startsWith('--') ? flagName.slice(1) : flagName;

    if (stripFlags.has(normalized)) {
      if (eqIdx === -1 && valueFlags.has(normalized) && i + 1 < head.length) {
        i++;
      }
      continue;
    }
    preArgs.push(tok);
    if (eqIdx === -1 && valueFlags.has(normalized) && i + 1 < head.length) {
      preArgs.push(head[++i]);
    }
  }

  return { initialArgs, preArgs, postArgs };
}

export function parseGoTestJson(stdoutText) {
  const failedPackages = new Set();
  const passedPackages = [];
  const failedTestsByPkg = new Map();
  const outputsByPkg = new Map();
  const nonJsonLines = [];

  for (const rawLine of String(stdoutText || '').split(/\r?\n/)) {
    const trimmed = rawLine.trim();
    if (!trimmed) continue;
    let ev;
    try {
      ev = JSON.parse(trimmed);
    } catch {
      nonJsonLines.push(rawLine);
      continue;
    }
    const pkg = ev.Package || '';
    const testName = ev.Test || '';
    const action = ev.Action || '';
    if (ev.Output && pkg) {
      let arr = outputsByPkg.get(pkg);
      if (!arr) {
        arr = [];
        outputsByPkg.set(pkg, arr);
      }
      arr.push(ev.Output);
    }
    if (action === 'pass' && !testName && pkg) {
      passedPackages.push({ pkg, elapsed: Number(ev.Elapsed || 0) });
    } else if (action === 'fail') {
      if (testName) {
        if (!testName.includes('/')) {
          let set = failedTestsByPkg.get(pkg);
          if (!set) {
            set = new Set();
            failedTestsByPkg.set(pkg, set);
          }
          set.add(testName);
        }
      } else if (pkg) {
        failedPackages.add(pkg);
      }
    }
  }

  const unrerunnablePackages = [];
  const rerunPlan = [];
  for (const pkg of [...failedPackages].sort()) {
    const tests = [...(failedTestsByPkg.get(pkg) || [])].sort();
    if (tests.length === 0) {
      unrerunnablePackages.push(pkg);
    } else {
      const regex = `^(${tests.map(escapeRegex).join('|')})$`;
      rerunPlan.push({ pkg, tests, regex });
    }
  }

  return {
    passedPackages,
    failedPackages: [...failedPackages].sort(),
    unrerunnablePackages,
    rerunPlan,
    outputsByPkg,
    nonJsonLines,
  };
}

export function runGoTestWithRerun(argv, options = {}) {
  const exec = options.exec ?? ((cmd, args) => spawnSync(cmd, args, { encoding: 'utf8', maxBuffer: 256 * 1024 * 1024 }));
  const writeOut = options.writeOut ?? ((s) => process.stdout.write(s));
  const writeErr = options.writeErr ?? ((s) => process.stderr.write(s));

  let rerunFails = 0;
  let sepIdx = argv.indexOf('--');
  if (sepIdx === -1) {
    throw new Error('usage: go-test-rerun.mjs --rerun-fails=N -- go test <args...>');
  }
  for (const opt of argv.slice(0, sepIdx)) {
    if (opt.startsWith('--rerun-fails=')) {
      rerunFails = Number.parseInt(opt.slice('--rerun-fails='.length), 10);
      if (!Number.isInteger(rerunFails) || rerunFails < 0) {
        throw new Error(`invalid --rerun-fails value: ${opt}`);
      }
    } else {
      throw new Error(`unknown option: ${opt}`);
    }
  }

  const cmdParts = argv.slice(sepIdx + 1);
  if (cmdParts.length < 2 || cmdParts[1] !== 'test') {
    throw new Error('expected command starting with `<go> test` after `--`');
  }
  const goBin = cmdParts[0];
  const testArgs = cmdParts.slice(2);

  if (rerunFails === 0) {
    const res = spawnSync(goBin, ['test', ...testArgs], { stdio: 'inherit' });
    return res.status ?? 1;
  }

  const { initialArgs, preArgs, postArgs } = splitGoTestArgs(testArgs);
  const initial = exec(goBin, ['test', ...initialArgs]);
  const parsed = parseGoTestJson(initial.stdout);

  for (const line of parsed.nonJsonLines) {
    writeOut(`${line}\n`);
  }
  if (initial.stderr) {
    writeErr(initial.stderr);
  }

  if ((initial.status ?? 1) === 0) {
    for (const { pkg, elapsed } of parsed.passedPackages) {
      writeOut(`ok  \t${pkg}\t${elapsed.toFixed(3)}s\n`);
    }
    return 0;
  }

  for (const pkg of parsed.failedPackages) {
    writeErr(`--- initial failure output: ${pkg} ---\n`);
    for (const chunk of parsed.outputsByPkg.get(pkg) || []) {
      writeErr(chunk);
    }
  }

  if (parsed.failedPackages.length === 0 || parsed.unrerunnablePackages.length > 0) {
    if (parsed.unrerunnablePackages.length > 0) {
      writeErr(
        `[go-test-rerun] package-level failure without test name in: ${parsed.unrerunnablePackages.join(', ')}; refusing rerun\n`
      );
    }
    return initial.status ?? 1;
  }

  const flakyRecovered = [];
  for (const item of parsed.rerunPlan) {
    let passed = false;
    for (let attempt = 1; attempt <= rerunFails; attempt++) {
      writeOut(
        `[go-test-rerun] rerunning failed test(s) in ${item.pkg} (attempt ${attempt}/${rerunFails}): ${item.tests.join(', ')}\n`
      );
      const rerunArgs = ['test', ...preArgs, '-count=1', '-run', item.regex, item.pkg, ...postArgs];
      const rerunRes = exec(goBin, rerunArgs);
      if (rerunRes.stdout) writeOut(rerunRes.stdout);
      if (rerunRes.stderr) writeErr(rerunRes.stderr);
      if ((rerunRes.status ?? 1) === 0) {
        passed = true;
        break;
      }
    }
    if (!passed) {
      writeErr(`[go-test-rerun] rerun still failed in ${item.pkg}: ${item.tests.join(', ')}\n`);
      return 1;
    }
    flakyRecovered.push(`${item.pkg}:${item.tests.join(',')}`);
  }

  if (flakyRecovered.length > 0) {
    writeOut(`::warning title=Flaky test on main::Reran flaky test(s) passed: ${flakyRecovered.join(', ')}\n`);
  }
  return 0;
}

if (process.argv[1] && fileURLToPath(import.meta.url) === process.argv[1]) {
  process.exit(runGoTestWithRerun(process.argv.slice(2)));
}
