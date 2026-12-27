import test from 'node:test';
import assert from 'node:assert/strict';
import { classify } from './changed-paths.mjs';

test('large or mixed pushes and shared runtime changes preserve desktop coverage', () => {
  for (const files of [
    Array.from({ length: 300 }, (_, i) => 'docs/' + i + '.md'),
    ['internal/api/server_test.go', 'internal/sysproc/exec_linux.go'],
    ['apps/desktop/internal/ui/fonts/JetBrainsMono-Medium.ttf'],
    ['apps/desktop/internal/brand/assets/dock-dark.png'], ['internal/outputrule/guide.md.tmpl'],
    ['.github/actions/desktop-darwin-linux/prepare.sh'], ['apps/desktop/mygo.config.ts'],
  ]) assert.equal(classify(files, 'push').desktop_main, true, files[0]);
  assert.equal(classify(['docs/x.md', 'workers/web/public/demo.js', 'apps/desktop/internal/ui/testdata/case.json'], 'push').desktop_main, false);
});
