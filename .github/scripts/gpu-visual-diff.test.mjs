import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

import {
  compareRGBAImages,
  compileProbeBinary,
  createPinnedFontconfig,
  decodePNG,
  diffSceneMetadata,
  encodePNG,
  evaluateDiffCoverageGate,
  evaluateStrictDesktopIgnoreBypass,
  matchSceneIgnore,
  parseArgs,
  parseCoverProfile,
  probePinnedFontEnv,
  resolveCompilePair,
} from './gpu-visual-diff.mjs';

const REPO_ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '../..');
const hasHostLinuxCjk = () => process.platform === 'linux' && probePinnedFontEnv({ repoDir: REPO_ROOT, locale: 'en' }).ok;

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

  // A one-decimal display rounds 100/501 up to 20.0. Policy uses counts.
  assert.equal(evaluateDiffCoverageGate(
    { executableTouched: 501, coveredTouched: 100, pct: 20 },
    { minDiffCoverage: 20, minDiffStmts: 20 },
  ).failed, true);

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
  const singleBypassErr = evaluateStrictDesktopIgnoreBypass([scenes[0]], new Set(['home']), { strictDesktop: true });
  assert.match(singleBypassErr || '', /match all 1 desktop scene\b/);
  assert.equal(evaluateStrictDesktopIgnoreBypass(scenes, new Set(['home', 'album']), { strictDesktop: false }), null);
});

test('createPinnedFontconfig isolates repo JetBrains Mono + CJK sans, respects locale order, and binds real file bytes', {
  skip: !hasHostLinuxCjk(),
}, (t) => {
  const tmp = mkdtempSync(path.join(tmpdir(), 'amdl-pinned-fc-'));
  t.after(() => rmSync(tmp, { recursive: true, force: true }));

  const en1 = createPinnedFontconfig(REPO_ROOT, path.join(tmp, 'en1'), { locale: 'en' });
  const en2 = createPinnedFontconfig(REPO_ROOT, path.join(tmp, 'en2'), { locale: 'en' });
  const ja = createPinnedFontconfig(REPO_ROOT, path.join(tmp, 'ja'), { locale: 'ja' });
  assert.ok(en1 && existsSync(en1.confPath));
  assert.equal(en1.fingerprint, en2.fingerprint, 'identical inputs must yield identical pinned font fingerprint');
  assert.notEqual(en1.fingerprint, ja.fingerprint, 'locale ordering must change font fingerprint');

  const fc = (cfg, cmd, args) =>
    execFileSync(cmd, args, {
      env: { ...process.env, FONTCONFIG_FILE: cfg.confPath, FONTCONFIG_PATH: cfg.fcDir, LC_ALL: 'C', LANG: 'C' },
      encoding: 'utf8',
    }).trim();

  // Only staged pinned files are visible — zero host font leakage.
  const listed = [...new Set(fc(en1, 'fc-list', ['--format=%{file}\n']).split('\n').filter(Boolean))];
  assert.ok(listed.length >= 3);
  for (const f of listed) assert.ok(f.startsWith(en1.stagedFontsDir + path.sep), `leaked host font: ${f}`);

  // Even for locale=en, Latin + SC + TC + JA glyphs resolve to real faces.
  for (const cp of ['41', '7b80 4f53', '7e41 9ad4', '3042 30a2 65e5']) {
    assert.ok(fc(en1, 'fc-list', [`:charset=${cp}`, '--format=%{file}\n']).length > 0, `missing U+${cp}`);
  }
  assert.match(fc(en1, 'fc-match', ['--format=%{family}', ':family=sans-serif']), new RegExp(en1.sansFamilies[0]));
  assert.match(fc(en1, 'fc-match', ['--format=%{family}', ':family=system-ui']), new RegExp(en1.sansFamilies[0]));
  assert.match(fc(en1, 'fc-match', ['--format=%{family}', ':family=monospace']), /JetBrains Mono/);
  assert.notEqual(en1.sansFamilies[0], ja.sansFamilies[0], 'ja locale must lead with JP region family');

  // Different CJK weight sets produce different fingerprints (prevents cross-env cache hits).
  const cjkFiles = en1.files.filter((f) => f.role === 'cjk');
  if (cjkFiles.length >= 2) {
    const subDir = path.join(tmp, 'subset-fonts');
    const subCache = path.join(tmp, 'subset-cache');
    mkdirSync(subDir, { recursive: true });
    mkdirSync(subCache, { recursive: true });
    symlinkSync(cjkFiles[0].realPath, path.join(subDir, cjkFiles[0].basename));
    const subConf = path.join(tmp, 'subset.conf');
    writeFileSync(subConf, `<?xml version="1.0"?><!DOCTYPE fontconfig SYSTEM "fonts.dtd"><fontconfig><dir>${subDir}</dir><cachedir>${subCache}</cachedir></fontconfig>\n`);
    const subProbe = probePinnedFontEnv({ repoDir: REPO_ROOT, locale: 'en', env: { ...process.env, FONTCONFIG_FILE: subConf, FONTCONFIG_PATH: tmp } });
    assert.equal(subProbe.ok, true, subProbe.reason);
    assert.notEqual(subProbe.fingerprint, en1.fingerprint);
  }
  assert.equal(createPinnedFontconfig(REPO_ROOT, tmp, { platform: 'darwin' }), null);
});

test('createPinnedFontconfig and probePinnedFontEnv fail closed with actionable hints and deduplicate host fonts', (t) => {
  const tmp = mkdtempSync(path.join(tmpdir(), 'amdl-pinned-fc-neg-'));
  const emptyDir = path.join(tmp, 'empty');
  const emptyConf = path.join(tmp, 'empty.conf');
  mkdirSync(emptyDir, { recursive: true });
  writeFileSync(emptyConf, `<?xml version="1.0"?><!DOCTYPE fontconfig SYSTEM "fonts.dtd"><fontconfig><dir>${emptyDir}</dir><cachedir>${tmp}</cachedir></fontconfig>\n`);
  t.after(() => rmSync(tmp, { recursive: true, force: true }));

  assert.throws(
    () => createPinnedFontconfig(REPO_ROOT, tmp, { platform: 'linux', env: { PATH: '/nonexistent' } }),
    /fontconfig.*fc-list.*noto-fonts-cjk|fonts-noto-cjk/is,
  );
  assert.equal(probePinnedFontEnv({ repoDir: REPO_ROOT, platform: 'linux', env: { PATH: '/nonexistent' } }).ok, false);

  const noCjk = (cmd) => (cmd === 'fc-list' ? '/usr/share/fonts/liberation/LiberationSans-Regular.ttf\tLiberation Sans\t80\tFalse\n' : '');
  assert.throws(() => createPinnedFontconfig(REPO_ROOT, tmp, { platform: 'linux', runFc: noCjk }), /Noto Sans CJK.*noto-fonts-cjk.*fonts-noto-cjk/is);
  assert.equal(probePinnedFontEnv({ repoDir: REPO_ROOT, platform: 'linux', runFc: noCjk }).ok, false);

  // Partial CJK coverage (missing JA script) and host pollution (PingFang/Serif/Thin) handling.
  const reg = path.join(REPO_ROOT, 'apps/desktop/internal/ui/fonts/JetBrainsMono-Medium.ttf');
  const bold = path.join(REPO_ROOT, 'apps/desktop/internal/ui/fonts/JetBrainsMono-SemiBold.ttf');
  const makeStubFc = (allowJa) => (cmd, args, env) => {
    if (cmd === 'fc-list' && args[0] === ':slant=0') {
      return [
        `${bold}\tPingFang SC\t80\tFalse`,
        `${bold}\tNoto Serif CJK SC\t80\tFalse`,
        `${bold}\tNoto Sans CJK SC\t0\tFalse`,
        `${reg}\tNoto Sans CJK SC\t80\tFalse`,
        `${bold}\tNoto Sans CJK SC\t80\tFalse`,
        `${reg}\tNoto Sans CJK JP\t80\tFalse`,
        `${bold}\tNoto Sans CJK JP\t200\tFalse`,
      ].join('\n');
    }
    const staged = path.join(env.FONTCONFIG_PATH, 'fonts', '00-JetBrainsMono-Medium.ttf');
    if (cmd === 'fc-list' && args[0] === '--format=%{file}\n') return `${staged}\n`;
    if (cmd === 'fc-list' && args[0].startsWith(':charset=')) {
      if (!allowJa && args[0].includes('3042')) return '';
      return `${staged}\n`;
    }
    if (cmd === 'fc-match') {
      const fam = args[1] === ':family=monospace' ? 'JetBrains Mono' : 'Noto Sans CJK JP';
      return `${fam}\t${staged}\n`;
    }
    throw new Error(`unexpected ${cmd} ${args.join(' ')}`);
  };

  assert.throws(
    () => createPinnedFontconfig(REPO_ROOT, path.join(tmp, 'partial'), { platform: 'linux', locale: 'ja', runFc: makeStubFc(false) }),
    /missing required glyph coverage: JA/is,
  );
  const ok = createPinnedFontconfig(REPO_ROOT, path.join(tmp, 'dedup'), { platform: 'linux', locale: 'ja', runFc: makeStubFc(true) });
  assert.equal(ok.tier, 'noto-sans-cjk');
  assert.deepEqual(ok.sansFamilies, ['Noto Sans CJK JP', 'Noto Sans CJK SC']);
  assert.deepEqual(ok.cjkFiles, [reg, bold].sort());

  if (process.platform === 'linux') {
    const emptyProbe = probePinnedFontEnv({ repoDir: REPO_ROOT, env: { ...process.env, FONTCONFIG_FILE: emptyConf, FONTCONFIG_PATH: tmp } });
    assert.equal(emptyProbe.ok, false);
    assert.match(emptyProbe.reason, /Noto Sans CJK|fc-list/i);
  }
  const darwinProbe = probePinnedFontEnv({ repoDir: REPO_ROOT, platform: 'darwin' });
  assert.equal(darwinProbe.ok, true);
  assert.equal(darwinProbe.enabled, false);
});

test('pinned font fingerprint is portable across worktrees while binding repo font bytes and external CJK paths/bytes', (t) => {
  const tmp = mkdtempSync(path.join(tmpdir(), 'amdl-pinned-fc-wt-'));
  t.after(() => rmSync(tmp, { recursive: true, force: true }));

  const seedWorktree = (name, monoBytes) => {
    const wt = path.join(tmp, name);
    const fontDir = path.join(wt, 'apps/desktop/internal/ui/fonts');
    mkdirSync(fontDir, { recursive: true });
    writeFileSync(path.join(fontDir, 'JetBrainsMono-Medium.ttf'), monoBytes);
    writeFileSync(path.join(fontDir, 'JetBrainsMono-SemiBold.ttf'), Buffer.from('mono-semibold-v1'));
    return wt;
  };

  const cjkDirA = path.join(tmp, 'sys-fonts-a');
  const cjkDirB = path.join(tmp, 'sys-fonts-b');
  mkdirSync(cjkDirA, { recursive: true });
  mkdirSync(cjkDirB, { recursive: true });
  const cjkA = path.join(cjkDirA, 'NotoSansCJK-Regular.ttc');
  const cjkB = path.join(cjkDirB, 'NotoSansCJK-Regular.ttc');
  writeFileSync(cjkA, Buffer.from('cjk-bytes-v1'));
  writeFileSync(cjkB, Buffer.from('cjk-bytes-v1'));

  const makeRunFc = (cjkPath) => (cmd, args, env) => {
    if (cmd === 'fc-list' && args[0] === ':slant=0') {
      return `${cjkPath}\tNoto Sans CJK SC\t80\tFalse\n`;
    }
    const staged = path.join(env.FONTCONFIG_PATH, 'fonts', '00-JetBrainsMono-Medium.ttf');
    if (cmd === 'fc-list' && (args[0] === '--format=%{file}\n' || args[0].startsWith(':charset='))) {
      return `${staged}\n`;
    }
    if (cmd === 'fc-match') {
      const fam = args[1] === ':family=monospace' ? 'JetBrains Mono' : 'Noto Sans CJK SC';
      return `${fam}\t${staged}\n`;
    }
    throw new Error(`unexpected ${cmd} ${args.join(' ')}`);
  };

  const wt1 = seedWorktree('worktree-one', Buffer.from('mono-medium-v1'));
  const wt2 = seedWorktree('worktree-two', Buffer.from('mono-medium-v1'));
  const wtDiffBytes = seedWorktree('worktree-three', Buffer.from('mono-medium-v2'));

  const p1 = probePinnedFontEnv({ repoDir: wt1, platform: 'linux', locale: 'en', runFc: makeRunFc(cjkA) });
  const p2 = probePinnedFontEnv({ repoDir: wt2, platform: 'linux', locale: 'en', runFc: makeRunFc(cjkA) });
  assert.equal(p1.ok, true, p1.reason);
  assert.equal(p2.ok, true, p2.reason);
  assert.equal(p1.fingerprint, p2.fingerprint, 'identical repo font bytes in separate worktrees must share fingerprint');
  assert.notEqual(
    p1.files.find((f) => f.role === 'repo-mono').realPath,
    p2.files.find((f) => f.role === 'repo-mono').realPath,
    'diagnostic files[].realPath should still report each worktree real path',
  );

  // Changing repo-mono file bytes must invalidate fingerprint.
  const pDiffMono = probePinnedFontEnv({ repoDir: wtDiffBytes, platform: 'linux', locale: 'en', runFc: makeRunFc(cjkA) });
  assert.equal(pDiffMono.ok, true, pDiffMono.reason);
  assert.notEqual(pDiffMono.fingerprint, p1.fingerprint, 'changed repo-mono bytes must change fingerprint');

  // Moving external system CJK font to another path (same bytes) must invalidate fingerprint.
  const pMovedCjk = probePinnedFontEnv({ repoDir: wt1, platform: 'linux', locale: 'en', runFc: makeRunFc(cjkB) });
  assert.equal(pMovedCjk.ok, true, pMovedCjk.reason);
  assert.notEqual(pMovedCjk.fingerprint, p1.fingerprint, 'changed external CJK path must change fingerprint');

  // Changing external system CJK font bytes at the same path must invalidate fingerprint.
  writeFileSync(cjkA, Buffer.from('cjk-bytes-v2'));
  const pDiffCjkBytes = probePinnedFontEnv({ repoDir: wt1, platform: 'linux', locale: 'en', runFc: makeRunFc(cjkA) });
  assert.equal(pDiffCjkBytes.ok, true, pDiffCjkBytes.reason);
  assert.notEqual(pDiffCjkBytes.fingerprint, p1.fingerprint, 'changed external CJK bytes must change fingerprint');

  // Real Linux fontconfig cross-worktree check when Noto Sans CJK is installed.
  if (hasHostLinuxCjk()) {
    const [realWt1, realWt2] = [path.join(tmp, 'real-wt1'), path.join(tmp, 'real-wt2')];
    for (const w of [realWt1, realWt2]) {
      const dst = path.join(w, 'apps/desktop/internal/ui/fonts');
      mkdirSync(dst, { recursive: true });
      for (const name of ['JetBrainsMono-Medium.ttf', 'JetBrainsMono-SemiBold.ttf']) {
        writeFileSync(path.join(dst, name), readFileSync(path.join(REPO_ROOT, 'apps/desktop/internal/ui/fonts', name)));
      }
    }
    const r1 = probePinnedFontEnv({ repoDir: realWt1, locale: 'en' });
    const r2 = probePinnedFontEnv({ repoDir: realWt2, locale: 'en' });
    assert.equal(r1.ok, true, r1.reason);
    assert.equal(r2.ok, true, r2.reason);
    assert.equal(r1.fingerprint, r2.fingerprint, 'real host fontconfig fingerprint must match across worktrees');
  }
});

test('compileProbeBinary forces GOWORK=off when disableGoWork is true and preserves parent GOWORK otherwise', async () => {
  const tmp = mkdtempSync(path.join(tmpdir(), 'amdl-gpu-gowork-test-'));
  const prevGo = process.env.GO;
  const prevGoWork = process.env.GOWORK;
  try {
    const uiDir = path.join(tmp, 'apps/desktop/internal/ui');
    mkdirSync(uiDir, { recursive: true });
    writeFileSync(path.join(uiDir, 'gpu_visual_diff_test.go'), 'package ui\n');

    const logFile = path.join(tmp, 'gowork.log');
    const fakeGo = path.join(tmp, 'fake-go.sh');
    writeFileSync(fakeGo, `#!/bin/sh\nprintf '%s\\n' "$GOWORK" > "${logFile}"\nexit 0\n`);
    chmodSync(fakeGo, 0o755);

    process.env.GO = fakeGo;
    process.env.GOWORK = '/tmp/custom-cross-repo/go.work';

    await compileProbeBinary(tmp, path.join(tmp, 'base.test'), { disableGoWork: true });
    assert.equal(readFileSync(logFile, 'utf8').trim(), 'off');

    await compileProbeBinary(tmp, path.join(tmp, 'head.test'), { disableGoWork: false });
    assert.equal(readFileSync(logFile, 'utf8').trim(), '/tmp/custom-cross-repo/go.work');
  } finally {
    if (prevGo === undefined) delete process.env.GO;
    else process.env.GO = prevGo;
    if (prevGoWork === undefined) delete process.env.GOWORK;
    else process.env.GOWORK = prevGoWork;
    rmSync(tmp, { recursive: true, force: true });
  }
});
