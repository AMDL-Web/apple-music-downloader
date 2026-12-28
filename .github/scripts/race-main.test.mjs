import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

test('main runs both halves of DB once and keeps the other packages unfiltered', {
  skip: process.platform !== 'linux',
}, t => {
  const cwd = mkdtempSync(join(tmpdir(), 'race-main-'));
  t.after(() => rmSync(cwd, { recursive: true, force: true }));
  writeFileSync(join(cwd, 'go.mod'), 'module amdl\n');
  const scripts = join(cwd, '.github/scripts');
  mkdirSync(scripts, { recursive: true });
  for (const name of ['race-packages.mjs', 'go-test-rerun.mjs', 'race-main.sh']) {
    copyFileSync(new URL(name, import.meta.url), join(scripts, name));
  }

  // A matching name in a peer package must run even on the -skip runner.
  const pkgs = ['db', 'jobs', 'api', 'server', 'cloudupload', 'media'];
  for (const pkg of pkgs) {
    const dir = join(cwd, 'internal', pkg);
    mkdirSync(dir, { recursive: true });
    writeFileSync(join(dir, 'example_test.go'), `package example
import ("os"; "testing")
func record(t *testing.T) {
  f, err := os.OpenFile("ran", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0600)
  if err != nil { t.Fatal(err) }
  defer f.Close()
  if _, err := f.WriteString(os.Getenv("RACE_SHARD")+" "+t.Name()+"\\n"); err != nil { t.Fatal(err) }
  if os.Getenv("FAIL") == "${pkg}/"+t.Name() { t.Fatal("injected failure") }
}
func TestMigrate(t *testing.T) { t.Run("old", record) }
func TestMigration(t *testing.T) { record(t) }
func TestOrdinary(t *testing.T) { record(t) }
`);
  }

  function run(shard, fail = '') {
    const r = spawnSync('make', ['-f', fileURLToPath(new URL('../../Makefile', import.meta.url)),
      'race', 'GO_TEST=bash .github/scripts/race-main.sh', `RACE_SHARD=${shard}/3`], {
      cwd, encoding: 'utf8', env: { ...process.env, GOWORK: 'off', FAIL: fail, GORACE: 'atexit_sleep_ms=0' },
    });
    const log = r.stdout + r.stderr;
    assert.equal(r.status === 0, !fail, log);
    if (fail) assert.match(log, /injected failure/, log);
  }

  for (const i of [1, 2, 3]) run(i);
  for (const pkg of pkgs) {
    const lines = readFileSync(join(cwd, 'internal', pkg, 'ran'), 'utf8').trim().split('\n');
    assert.deepEqual(lines.map(line => line.split(' ')[1]).sort(), ['TestMigrate/old', 'TestMigration', 'TestOrdinary']);
    if (pkg === 'db') assert.deepEqual(lines.sort(), ['1/3 TestOrdinary', '2/3 TestMigrate/old', '2/3 TestMigration']);
    if (pkg === 'cloudupload') assert.ok(lines.every(line => line.startsWith('1/3 ')));
  }
  run(2, 'db/TestMigrate/old');
  run(2, 'jobs/TestOrdinary');
});
