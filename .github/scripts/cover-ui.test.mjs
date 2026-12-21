import assert from 'node:assert/strict';
import { execFileSync, spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';
import { parseGoTestJson } from './go-test-rerun.mjs';

test('UI cover splits one real binary without losing JSON failures or expanding retries', {
  skip: process.platform === 'win32',
}, t => {
  const root = mkdtempSync(join(tmpdir(), 'cover-ui-'));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  const cwd = join(root, 'apps/desktop/internal/ui');
  mkdirSync(cwd, { recursive: true });
  const data = join(root, 'data');
  mkdirSync(data);
  writeFileSync(join(root, 'go.mod'), 'module fixture\n');
  writeFileSync(join(cwd, 'ui.go'), `package ui
func album() int { return 1 }
func queue() int { return 2 }
`);
  writeFileSync(join(cwd, 'ui_test.go'), `package ui
import ("flag"; "os"; "strings"; "testing")
func probe(t *testing.T) {
    t.Logf("pid=%d", os.Getpid())
    dir := flag.Lookup("test.gocoverdir").Value.String()
    if err := os.WriteFile(t.Name()+".dir", []byte(dir), 0600); err != nil { t.Fatal(err) }
    if os.Getenv("CRASH") == t.Name() { os.Exit(2) }
    if strings.Contains(os.Getenv("FAIL_TESTS"), t.Name()) {
        t.Run("nested", func(t *testing.T) { t.Error("failed") })
    }
}
func TestAlbum(t *testing.T) { album(); probe(t) }
func TestQueue(t *testing.T) { queue(); probe(t) }
`);
  const wrapper = fileURLToPath(new URL('./cover-ui.sh', import.meta.url));
  const env = { ...process.env, GOWORK: 'off' };
  function run(fail, crash = '', ...args) {
    const r = spawnSync('go', ['test', '-count=1', '-json', '-covermode=set', `-exec=sh "${wrapper}"`,
      ...args, '.', '-args', `-test.gocoverdir=${data}`], {
      cwd, encoding: 'utf8', env: { ...env, FAIL_TESTS: fail, CRASH: crash },
    });
    assert.equal(r.status, fail || crash ? 1 : 0, r.stderr || r.stdout);
    const parsed = parseGoTestJson(r.stdout, r.stderr);
    if (!crash) assert.deepEqual(parsed.unrerunnablePackages, [], r.stderr || r.stdout);
    return { ...parsed, pids: r.stdout.match(/pid=\d+/g) };
  }
  const names = ['TestAlbum', 'TestQueue'];
  const { pids } = run('');
  assert.equal(pids.length, 2);
  assert.equal(new Set(pids).size, 2);
  // Both children emit the same metadata hash. Check isolation directly,
  // without relying on an occasional collision of Go's temporary names.
  const dirs = names.map(name => readFileSync(join(cwd, `${name}.dir`), 'utf8'));
  assert.notEqual(dirs[0], dirs[1], 'UI shards must have separate coverage directories');
  assert.equal(readdirSync(data).filter(name => name.startsWith('covcounters.')).length, 2);
  // Each child covers only one function. Only the merged data can reach 100%.
  assert.match(execFileSync('go', ['tool', 'covdata', 'percent', `-i=${data}`], { cwd, env, encoding: 'utf8' }), /100\.0%/);
  for (const failed of [[names[0]], [names[1]], names]) {
    assert.deepEqual(run(failed.join(',')).rerunPlan.map(r => r.tests), [failed]);
  }
  const retry = run(names.join(','), '', '-run', '^TestQueue$');
  assert.equal(retry.pids.length, 1);
  assert.deepEqual(retry.rerunPlan[0].tests, ['TestQueue']);
  assert.equal(run('TestAlbum', 'TestQueue').unrerunnablePackages.length, 1);
});
