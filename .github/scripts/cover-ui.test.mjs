import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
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
  writeFileSync(join(root, 'go.mod'), 'module fixture\n');
  writeFileSync(join(cwd, 'ui_test.go'), `package ui
import ("os"; "strings"; "testing")
func probe(t *testing.T) {
    t.Logf("pid=%d", os.Getpid())
    if os.Getenv("CRASH") == t.Name() { os.Exit(2) }
    if strings.Contains(os.Getenv("FAIL_TESTS"), t.Name()) {
        t.Run("nested", func(t *testing.T) { t.Error("failed") })
    }
}
func TestAlbum(t *testing.T) { probe(t) }
func TestQueue(t *testing.T) { probe(t) }
`);
  const wrapper = fileURLToPath(new URL('./cover-ui.sh', import.meta.url));
  function run(fail, crash = '', ...args) {
    const r = spawnSync('go', ['test', '-count=1', '-json', `-exec=sh "${wrapper}"`, ...args, '.'], {
      cwd, encoding: 'utf8', env: { ...process.env, GOWORK: 'off', FAIL_TESTS: fail, CRASH: crash },
    });
    assert.equal(r.status, fail || crash ? 1 : 0, r.stderr || r.stdout);
    return { ...parseGoTestJson(r.stdout, r.stderr), pids: r.stdout.match(/pid=\d+/g) };
  }
  const names = ['TestAlbum', 'TestQueue'];
  const { pids } = run('');
  assert.equal(pids.length, 2);
  assert.equal(new Set(pids).size, 2);
  for (const failed of [[names[0]], [names[1]], names]) {
    assert.deepEqual(run(failed.join(',')).rerunPlan.map(r => r.tests), [failed]);
  }
  const retry = run(names.join(','), '', '-run', '^TestQueue$');
  assert.equal(retry.pids.length, 1);
  assert.deepEqual(retry.rerunPlan[0].tests, ['TestQueue']);
  assert.equal(run('TestAlbum', 'TestQueue').unrerunnablePackages.length, 1);
});
