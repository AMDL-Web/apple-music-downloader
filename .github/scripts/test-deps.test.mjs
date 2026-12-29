import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

const installer = fileURLToPath(new URL('../actions/test-deps/install.sh', import.meta.url));
const linux = { skip: process.platform !== 'linux' };

// Run the real worker. The sudo stand-in reads apt's selected sources at
// download time and simulates a timeout without touching the host or network.
function install(t, pkg, { legacy = false, failAll = false } = {}) {
  const root = mkdtempSync(join(tmpdir(), 'amdl-test-apt-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  mkdirSync(join(root, 'sources.list.d'));
  const src = join(root, legacy ? 'sources.list' : 'sources.list.d/ubuntu.sources');
  const original = legacy
    ? 'deb http://azure.archive.ubuntu.com/ubuntu/ noble main\ndeb http://security.ubuntu.com/ubuntu/ noble-security main\n'
    : 'URIs: mirror+file:/etc/apt/apt-mirrors.txt\nSuites: resolute\n\nURIs: http://security.ubuntu.com/ubuntu/\nSuites: resolute-security\n';
  writeFileSync(src, original);
  writeFileSync(join(root, 'sudo'), `#!/usr/bin/env bash
set -eu
[[ " $* " == *" install "* ]] || exit 0
for arg in "$@"; do
  case "$arg" in
    Dir::Etc::sourceparts=/*) src="\${arg#*=}/ubuntu.sources" ;;
    Dir::Etc::sourcelist=/*/sources.list) src="\${arg#*=}" ;;
  esac
done
grep -q 'security.ubuntu.com' "$src"
head -1 "$src" >> "$RUNNER_TEMP/downloads"
if [[ "$FAIL_ALL" == true ]] || grep -qE 'mirror[+]file|azure[.]archive' "$src"; then
  exit 124
fi
`, { mode: 0o755 });
  const result = spawnSync('bash', [installer, pkg, root], {
    env: { ...process.env, PATH: root + ':' + process.env.PATH, RUNNER_TEMP: root, FAIL_ALL: String(failAll) },
    encoding: 'utf8',
    timeout: 10_000,
  });
  assert.ifError(result.error);
  assert.equal(readFileSync(src, 'utf8'), original);
  assert.equal(result.status, failAll ? 1 : 0, result.stdout + result.stderr);
  assert.equal(readFileSync(join(root, pkg + '.rc'), 'utf8').trim(), String(result.status));
  return readFileSync(join(root, 'downloads'), 'utf8').trim().split('\n');
}

test('a stalled CJK download retries on a different Ubuntu mirror before reporting success', linux, t => {
  const attempts = install(t, 'fonts-noto-cjk');
  assert.equal(attempts.length, 2);
  assert.match(attempts[0], /mirror\+file/);
  assert.match(attempts[1], /\/\/archive\.ubuntu\.com\//);
});

test('exhausted font mirrors report a failed install to the waiting job', linux, t => {
  const attempts = install(t, 'fonts-noto-cjk', { failAll: true });
  assert.equal(attempts.length, 3);
  assert.match(attempts[2], /\/\/us\.archive\.ubuntu\.com\//);
});

test('the ffmpeg oracle still recovers on runners using sources.list', linux, t => {
  const attempts = install(t, 'ffmpeg', { legacy: true });
  assert.equal(attempts.length, 2);
  assert.match(attempts[1], /^deb http:\/\/archive\.ubuntu\.com\/ubuntu\/ noble main$/);
});
