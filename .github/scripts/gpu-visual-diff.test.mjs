import assert from 'node:assert/strict';
import test from 'node:test';

import {
  compareRGBAImages,
  decodePNG,
  diffSceneMetadata,
  encodePNG,
  evaluateDiffCoverageGate,
  evaluateStrictDesktopIgnoreBypass,
  matchSceneIgnore,
  parseArgs,
  parseCoverProfile,
  resolveCompilePair,
} from './gpu-visual-diff.mjs';

function makeSolidImage(w, h, [r, g, b, a = 255]) {
  const data = Buffer.alloc(w * h * 4);
  for (let i = 0; i < data.length; i += 4) {
    data[i] = r;
    data[i + 1] = g;
    data[i + 2] = b;
    data[i + 3] = a;
  }
  return { width: w, height: h, data };
}

test('PNG encode/decode roundtrip preserves RGBA pixels exactly', () => {
  const w = 16;
  const h = 12;
  const data = Buffer.alloc(w * h * 4);
  for (let y = 0; y < h; y++) {
    for (let x = 0; x < w; x++) {
      const i = (y * w + x) * 4;
      data[i] = (x * 17) & 255;
      data[i + 1] = (y * 23) & 255;
      data[i + 2] = ((x + y) * 11) & 255;
      data[i + 3] = 255;
    }
  }
  const encoded = encodePNG(w, h, data);
  const decoded = decodePNG(encoded);
  assert.equal(decoded.width, w);
  assert.equal(decoded.height, h);
  assert.ok(decoded.data.equals(data));
});

test('compareRGBAImages absorbs small AA jitter and catches real layout shifts with 3-up diff', () => {
  const base = makeSolidImage(40, 30, [20, 30, 40, 255]);
  const near = makeSolidImage(40, 30, [24, 30, 40, 255]); // delta 4 <= slack 8
  const r1 = compareRGBAImages(base, near, { channelSlack: 8, pixelSlack: 0.0005 });
  assert.equal(r1.changed, false);
  assert.equal(r1.diffPixels, 0);
  assert.equal(r1.triptychPNG, null);

  const shifted = makeSolidImage(40, 30, [20, 30, 40, 255]);
  for (let y = 10; y < 16; y++) {
    for (let x = 12; x < 22; x++) {
      const i = (y * 40 + x) * 4;
      shifted.data[i] = 240;
      shifted.data[i + 1] = 240;
      shifted.data[i + 2] = 240;
    }
  }
  const r2 = compareRGBAImages(base, shifted, { channelSlack: 8, pixelSlack: 0.0005 });
  assert.equal(r2.changed, true);
  assert.equal(r2.diffPixels, 60);
  assert.deepEqual(r2.diffBBox, { x: 12, y: 10, w: 10, h: 6 });
  assert.ok(r2.triptychPNG instanceof Buffer);
  const triptych = decodePNG(r2.triptychPNG);
  assert.equal(triptych.width, 40 * 3 + 16);
  assert.equal(triptych.height, 30);
});

test('diffSceneMetadata catches moved controls, resized sliders, and dropped a11y nodes', () => {
  const base = {
    access: [
      { role: 'slider', name: 'Seek', bounds: { x: 100, y: 620, w: 400, h: 20 } },
      { role: 'button', name: 'Obj 1', bounds: { x: 320, y: 700, w: 32, h: 32 } },
      { role: 'text', name: 'MyGO!!!!!', bounds: { x: 80, y: 200, w: 90, h: 16 } },
    ],
    texts: ['Meisekiha', 'MyGO!!!!!', 'Ready'],
    keyTextBoxes: [{ text: 'Meisekiha', bounds: { x: 80, y: 180, w: 100, h: 18 } }],
  };
  const head = {
    access: [
      { role: 'slider', name: 'Seek', bounds: { x: 100, y: 620, w: 400, h: 36 } },
      { role: 'button', name: 'Obj 1', bounds: { x: 24, y: 700, w: 32, h: 32 } },
    ],
    texts: ['Meisekiha', 'Ready'],
    keyTextBoxes: [{ text: 'Meisekiha', bounds: { x: 78, y: 180, w: 100, h: 18 } }],
  };

  const diff = diffSceneMetadata(base, head, { rectTol: 0.5 });
  assert.equal(diff.changed, true);
  assert.equal(diff.maxRectDelta, 296);
  assert.equal(diff.movedNodes.length, 2);
  assert.equal(diff.removedNodes.length, 1);
  assert.equal(diff.removedNodes[0].name, 'MyGO!!!!!');
  assert.equal(diff.textBoxDiffs.length, 1);
  assert.equal(diff.textBoxDiffs[0].dx, -2);
  assert.deepEqual(diff.removedTexts, ['MyGO!!!!!']);
});

test('parseArgs handles flags and defaults cleanly', () => {
  const def = parseArgs([]);
  assert.equal(def.base, 'origin/main');
  assert.equal(def.selfOnly, false);
  assert.equal(def.scale, 1);

  const custom = parseArgs([
    '--base', '27e93a0c',
    '--head', '2325d395',
    '--strict-desktop',
    '--scenes', 'desktop',
    '--ignore', 'settings-cdn-1048,mobile',
    '--theme', 'both',
    '--locale', 'zh-Hans',
    '--scale', '2',
    '--no-coverage',
    '--list-scenes',
    '--json',
  ]);
  assert.equal(custom.base, '27e93a0c');
  assert.equal(custom.head, '2325d395');
  assert.equal(custom.strictDesktop, true);
  assert.equal(custom.scenes, 'desktop');
  assert.deepEqual(custom.ignore, ['settings-cdn-1048', 'mobile']);
  assert.equal(custom.theme, 'both');
  assert.equal(custom.locale, 'zh-Hans');
  assert.equal(custom.scale, 2);
  assert.equal(custom.coverage, false);
  assert.equal(custom.listScenes, true);
  assert.equal(custom.json, true);
});

test('parseCoverProfile aggregates statement coverage accurately', () => {
  const cov = parseCoverProfile([
    'mode: set',
    'amdl/apps/desktop/internal/ui/a.go:10.1,15.2 4 1',
    'amdl/apps/desktop/internal/ui/a.go:20.1,25.2 6 0',
    'amdl/apps/desktop/internal/ui/b.go:5.1,9.2 10 2',
  ].join('\n'));
  assert.equal(cov.totalStmts, 20);
  assert.equal(cov.coveredStmts, 14);
  assert.equal(cov.pct, 70);
  assert.equal(cov.files[0].file, 'apps/desktop/internal/ui/a.go');
  assert.equal(cov.files[0].uncovered, 6);
});

test('matchSceneIgnore matches canonical baseId and stripped dual-theme IDs, and ignores group/kind under strictDesktop', () => {
  const ignoreSet = new Set(['settings-cdn-1048', 'nonexistent-scene', 'screen', 'desktop']);
  const matched = new Set();
  assert.equal(
    matchSceneIgnore({ id: 'settings-cdn-1048-dark', baseId: 'settings-cdn-1048', group: 'desktop', kind: 'screen', tags: ['network'] }, ignoreSet, matched, { strictDesktop: true }),
    true,
  );
  assert.equal(
    matchSceneIgnore({ id: 'settings-cdn-1048-light', group: 'desktop', kind: 'screen', tags: ['network'] }, ignoreSet, matched, { strictDesktop: true }),
    true,
  );
  assert.equal(
    matchSceneIgnore({ id: 'player-deck-1280-dark', baseId: 'player-deck-1280', group: 'desktop', kind: 'screen', tags: ['player'] }, ignoreSet, matched, { strictDesktop: true }),
    false,
  );
  assert.equal(
    matchSceneIgnore({ id: 'player-deck-1280-dark', baseId: 'player-deck-1280', group: 'desktop', kind: 'screen', tags: ['player'] }, new Set(['screen']), new Set(), { strictDesktop: false }),
    true,
  );
  assert.deepEqual([...matched], ['settings-cdn-1048']);
});

test('resolveCompilePair gracefully degrades to Head-only when old Base fails to compile injected probe', () => {
  const ok = { status: 'fulfilled', value: { compileMs: 1200, injected: true } };
  const baseFail = {
    status: 'rejected',
    reason: new Error('Compile GPU probe failed in /tmp/wt-base (2.10s):\napps/desktop/internal/ui/gpu_visual_diff_test.go:120:10: a.OpenRuleSheet undefined'),
  };
  const degraded = resolveCompilePair(ok, baseFail);
  assert.equal(degraded.hasBase, false);
  assert.ok(degraded.baseFallback);
  assert.match(degraded.baseFallback.summary, /a\.OpenRuleSheet undefined/);

  const bothOk = resolveCompilePair(ok, ok);
  assert.equal(bothOk.hasBase, true);
  assert.equal(bothOk.baseFallback, null);

  const headFail = { status: 'rejected', reason: new Error('Head syntax error') };
  assert.equal(headFail.status, 'rejected');
  assert.throws(() => resolveCompilePair(headFail, ok), /Head syntax error/);
});

test('evaluateDiffCoverageGate blocks unexercised new UI dialogs while ignoring tiny edits below minDiffStmts', () => {
  // Negative example: new 250-statement dialog with 0% GPU coverage fails.
  const missedDialog = evaluateDiffCoverageGate(
    { executableTouched: 250, coveredTouched: 0, pct: 0 },
    { minDiffCoverage: 20, minDiffStmts: 20 },
  );
  assert.equal(missedDialog.failed, true);
  assert.match(missedDialog.reason, /gpu_visual_diff_suites_test\.go/);

  // Small 8-statement error-path edit below minDiffStmts does not false-positive.
  const tinyEdit = evaluateDiffCoverageGate(
    { executableTouched: 8, coveredTouched: 0, pct: 0 },
    { minDiffCoverage: 20, minDiffStmts: 20 },
  );
  assert.equal(tinyEdit.failed, false);

  // Adequately covered UI change passes.
  const covered = evaluateDiffCoverageGate(
    { executableTouched: 250, coveredTouched: 180, pct: 72 },
    { minDiffCoverage: 20, minDiffStmts: 20 },
  );
  assert.equal(covered.failed, false);

  // Disabled gate (0 or null) passes.
  assert.equal(
    evaluateDiffCoverageGate({ executableTouched: 250, coveredTouched: 0, pct: 0 }, { minDiffCoverage: 0, minDiffStmts: 20 }).failed,
    false,
  );
});

test('evaluateStrictDesktopIgnoreBypass rejects allowlists that cover every desktop scene', () => {
  const scenes = [
    { id: 'home-1280-dark', baseId: 'home-1280', group: 'desktop', kind: 'screen', tags: ['home'] },
    { id: 'album-1280-dark', baseId: 'album-1280', group: 'desktop', kind: 'screen', tags: ['album'] },
    { id: 'mobile-home-dark', baseId: 'mobile-home', group: 'mobile', kind: 'screen', tags: ['home'] },
  ];
  assert.equal(evaluateStrictDesktopIgnoreBypass(scenes, new Set(['album']), { strictDesktop: true }), null);
  assert.equal(evaluateStrictDesktopIgnoreBypass(scenes, new Set(['screen']), { strictDesktop: true }), null);
  const bypassErr = evaluateStrictDesktopIgnoreBypass(scenes, new Set(['home', 'album']), { strictDesktop: true });
  assert.match(bypassErr || '', /match all 2 desktop scenes/);
  assert.equal(evaluateStrictDesktopIgnoreBypass(scenes, new Set(['home', 'album']), { strictDesktop: false }), null);
});
