import assert from 'node:assert/strict';
import test from 'node:test';
import { classify } from './changed-paths.mjs';
import { resolveDesktopReleasePlan } from './desktop-release-matrix.mjs';

test('main desktop delivery covers embedded inputs and skips unrelated pushes', () => {
  for (const path of ['apps/desktop/internal/ui/home.go', 'internal/jobs/jobs.go', 'go.sum',
    'apps/amdl/skill/SKILL.md', 'apps/console/static/js/api.js', 'configs/hooks.example.yaml',
    'apps/desktop/locales/ja.json', 'apps/desktop/macos/entitlements.plist', 'internal/api/openapi.yaml']) {
    assert.equal(classify(['README.md', path], 'push').desktop_main, true, path);
  }
  assert.equal(classify([], 'push').desktop_main, true);
  assert.equal(classify(['README.md', 'apps/site/build.mjs', 'apps/desktop/internal/ui/home_test.go',
    'apps/desktop/web/build/main.go', 'internal/sysproc/exe_windows.go'], 'push').desktop_main, false);
});

test('main ships two signed update archives, independent of the RC and stable matrices', () => {
  for (const version of ['v2.8.2-main.763.g4da745a4', 'v2.8.2-rc.1.main.766.g560fe9bf']) {
    const plan = resolveDesktopReleasePlan(version, { main: true });
    assert.deepEqual(plan.updateTargets.toSorted(), ['darwin-arm64', 'linux-amd64']);
    assert.equal(plan.macosOnLinux, true);
    assert.deepEqual(plan.buildMatrix.include.map(row => row.platforms), ['linux/amd64']);
    assert.equal(plan.expectedCounts.dmg, 0);
    assert.equal(plan.expectedCounts.manifests, 2);
  }
  assert.equal(resolveDesktopReleasePlan('v2.8.2-rc.1').updateTargets.length, 3);
  assert.equal(resolveDesktopReleasePlan('v2.8.2').updateTargets.length, 6);
});
