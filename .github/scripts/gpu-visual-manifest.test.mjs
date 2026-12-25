import assert from 'node:assert/strict';
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

import * as gvd from './gpu-visual-diff.mjs';

const makePNG = ([r, g, b]) => {
  const data = Buffer.alloc(16 * 12 * 4);
  for (let i = 0; i < data.length; i += 4) data.set([r, g, b, 255], i);
  return gvd.encodePNG(16, 12, data);
};

const makeScene = (id, over = {}) => ({
  id, baseId: over.baseId ?? id, group: 'desktop', kind: 'screen', tags: ['settings', 'modals'],
  description: `Scene ${id}`, width: 1280, height: 800, scale: 1, theme: 'dark', locale: 'en',
  renderMs: 10, png: `${id}.png`,
  access: [{ role: 'heading', name: `H ${id}`, bounds: { x: 20, y: 20, w: 120, h: 24 } }],
  texts: [`H ${id}`], keyTextBoxes: [{ text: `H ${id}`, bounds: { x: 20, y: 20, w: 120, h: 24 } }],
  untracked: 0, ...over,
});

const copyMeta = (rec) => ({
  access: structuredClone(rec.access),
  texts: [...rec.texts],
  keyTextBoxes: structuredClone(rec.keyTextBoxes),
});

const rtScene = (id, peer, over = {}) => makeScene(id, { kind: 'roundtrip', parityPeer: peer, ...over });
const manifest = (scenes, over = {}) => ({ schemaVersion: 2, scale: 1, locale: 'en', theme: 'dark', totalMs: 30, scenes, ...over });
const PROFILE_SWAPS = [
  ['group', { group: 'mobile' }], ['theme', { theme: 'light' }], ['locale', { locale: 'ja' }],
  ['scale', { scale: 2 }], ['width', { width: 1048 }], ['height', { height: 900 }],
];

function withDirs(fn) {
  const root = mkdtempSync(path.join(os.tmpdir(), 'amdl-lightmanifest-'));
  const [baseOut, headOut, diffOut] = ['base', 'head', 'diffs'].map((d) => path.join(root, d));
  for (const d of [baseOut, headOut, diffOut]) mkdirSync(d, { recursive: true });
  try {
    return fn({ baseOut, headOut, diffOut });
  } finally {
    rmSync(root, { recursive: true, force: true });
  }
}

test('validateManifestStructure enforces empty, ID, duplicate, profile, header, and parityPeer invariants', () => {
  const negCases = [
    ['empty', { scenes: [] }, 'manifest-empty'],
    ['missing id', manifest([makeScene('')]), 'missing-scene-id'],
    ['whitespace id', manifest([makeScene(' home ')]), 'missing-scene-id'],
    ['duplicate id', manifest([makeScene('dup'), makeScene('dup')]), 'duplicate-scene-id'],
    ['bad dims', manifest([makeScene('s', { width: 0, height: -1 })]), 'scene-profile-invalid'],
    ['bad group', manifest([makeScene('s', { group: '' })]), 'scene-profile-invalid'],
    ['header locale', manifest([makeScene('s', { locale: 'ja' })]), 'manifest-scene-profile-mismatch'],
    ['header scale', manifest([makeScene('s', { scale: 2 })]), 'manifest-scene-profile-mismatch'],
    ['header theme', manifest([makeScene('s', { theme: 'light' })]), 'manifest-scene-profile-mismatch'],
    ['roundtrip no peer', manifest([rtScene('rt', '')]), 'roundtrip-missing-parity-peer'],
    ['invalid peer', manifest([rtScene('rt', ' p ')]), 'parity-peer-invalid'],
    ['self peer', manifest([rtScene('rt', 'rt')]), 'parity-peer-self'],
    ['missing peer', manifest([rtScene('rt', 'gone')]), 'parity-peer-missing'],
    ['ambiguous peer', manifest([makeScene('p'), makeScene('p'), rtScene('rt', 'p')]), 'parity-peer-ambiguous'],
    ['2-cycle', manifest([rtScene('a', 'b'), rtScene('b', 'a')]), 'parity-peer-cycle'],
    ['tail + 3-cycle', manifest([rtScene('t', 'c1'), rtScene('c1', 'c2'), rtScene('c2', 'c3'), rtScene('c3', 'c1')]), 'parity-peer-cycle'],
  ];
  for (const [label, m, kind] of negCases) {
    const res = gvd.validateManifestStructure(m, { side: 'head' });
    assert.equal(res.valid, false, label);
    assert.ok(res.issues.some((i) => i.kind === kind), `${label}: ${kind}`);
  }

  for (const [field, patch] of PROFILE_SWAPS) {
    const m = manifest([makeScene('ref'), rtScene('rt', 'ref', patch)], { theme: 'dark,light', locale: undefined, scale: undefined });
    const res = gvd.validateManifestStructure(m);
    assert.ok(res.issues.some((i) => i.kind === 'parity-peer-profile-mismatch' && i.fields.includes(field)), field);
  }

  const ok = gvd.validateManifestStructure(manifest([
    rtScene('rt2-dark', 'rt1-dark', { baseId: 'rt2', theme: 'dark' }),
    rtScene('rt1-dark', 'ref-dark', { baseId: 'rt1', theme: 'dark' }),
    rtScene('rt3-dark', 'ref-dark', { baseId: 'rt3', theme: 'dark' }),
    makeScene('ref-dark', { baseId: 'ref', theme: 'dark' }),
    makeScene('ref-light', { baseId: 'ref', theme: 'light' }),
    rtScene('rt1-light', 'ref-light', { baseId: 'rt1', theme: 'light' }),
  ], { theme: 'dark,light' }));
  assert.equal(ok.valid, true);
  assert.deepEqual(ok.issues, []);
});

test('evaluateDiffPhase handles unordered scenes, exact --allow-removed, profile swaps, peer weakening, and duplicates', () => {
  withDirs(({ baseOut, headOut, diffOut }) => {
    const sheet = makeScene('settings-rule-sheet-1280', { kind: 'action' });
    const editor = makeScene('settings-rule-editor-1280', { kind: 'action' });
    const rt = rtScene('roundtrip-rule-editor-1048-to-1280', editor.id, { tags: ['settings', 'modals', 'roundtrip'], ...copyMeta(editor) });
    const img = makePNG([50, 70, 110]);
    for (const s of [sheet, editor, rt]) {
      writeFileSync(path.join(baseOut, s.png), img);
      writeFileSync(path.join(headOut, s.png), img);
    }
    const base = manifest([sheet, editor, rt]);
    const run = (headManifest, opts = { strictDesktop: true }, baseManifest = base) =>
      gvd.evaluateDiffPhase({ headManifest, baseManifest, headOut, baseOut, diffOut, opts });

    assert.equal(run(manifest([rt, editor, sheet])).shouldFail, false);
    const retired = run(manifest([editor, rt]), { strictDesktop: true, allowRemoved: [sheet.id] });
    assert.equal(retired.shouldFail, false);
    assert.deepEqual(retired.retiredScenes.map((s) => s.id), [sheet.id]);
    assert.equal(run(manifest([sheet]), { strictDesktop: true, allowRemoved: [editor.id, rt.id] }).shouldFail, false);
    const sheetAsEditor = makeScene(sheet.id, { kind: 'action', ...copyMeta(editor) });
    assert.equal(run(manifest([rtScene(sheet.id, editor.id, copyMeta(editor)), editor]), { strictDesktop: true }, manifest([sheetAsEditor, editor])).shouldFail, false);

    const dualBase = manifest([
      makeScene('keep-dark', { baseId: 'keep', theme: 'dark' }), makeScene('keep-light', { baseId: 'keep', theme: 'light' }),
      makeScene('old-dark', { baseId: 'old', theme: 'dark' }), makeScene('old-light', { baseId: 'old', theme: 'light' }),
    ], { theme: 'dark,light' });
    const dualHead = manifest(dualBase.scenes.slice(0, 2), { theme: 'dark,light' });
    assert.equal(gvd.evaluateDiffPhase({ headManifest: dualHead, baseManifest: dualBase, opts: { allowRemoved: ['old'] } }).shouldFail, false);
    const oneTheme = gvd.evaluateDiffPhase({ headManifest: dualHead, baseManifest: dualBase, opts: { allowRemoved: ['old-dark'] } });
    assert.ok(oneTheme.shouldFail && oneTheme.manifestIssues.some((i) => i.kind === 'missing-base-scene' && i.sceneId === 'old-light'));

    const negCases = [
      ['dropped non-strict', manifest([editor, rt]), { strict: false, strictDesktop: false }, base, 'missing-base-scene'],
      ['dropped + --ignore', manifest([editor, rt]), { ignore: [sheet.id, 'modals', 'desktop', '*'] }, base, 'missing-base-scene'],
      ['dropped + tag allow', manifest([editor, rt]), { strictDesktop: true, allowRemoved: ['modals'] }, base, 'missing-base-scene'],
      ['wildcard/blanket allow', base, { strictDesktop: true, allowRemoved: ['*', 'settings-*', 'a?b', 'desktop', 'all', 'core'] }, base, 'invalid-allow-removed'],
      ['retired peer referenced', manifest([sheet, rt]), { strictDesktop: true, allowRemoved: [editor.id] }, base, 'parity-peer-missing'],
      ['removed peer', manifest([sheet, editor, makeScene(rt.id, { kind: 'screen', parityPeer: '', ...copyMeta(editor) })]), { strictDesktop: true, ignore: [rt.id] }, base, 'parity-peer-removed'],
      ['redirected peer', manifest([sheetAsEditor, editor, rtScene(rt.id, sheet.id, copyMeta(editor))]), { strictDesktop: true, ignore: [rt.id] }, base, 'parity-peer-changed'],
      ['head duplicate', manifest([sheet, structuredClone(sheet), editor, rt]), { strictDesktop: true, ignore: [sheet.id] }, base, 'duplicate-scene-id'],
      ['base duplicate', base, { strictDesktop: true, ignore: [sheet.id] }, manifest([sheet, structuredClone(sheet), editor, rt]), 'duplicate-scene-id'],
      ['base self-peer', manifest([editor, rt]), { strictDesktop: true }, manifest([editor, rtScene(rt.id, rt.id, copyMeta(editor))]), 'parity-peer-self'],
      ['header locale mismatch', manifest([makeScene(sheet.id, { locale: 'ja' })], { locale: 'ja' }), { strictDesktop: true }, manifest([sheet]), 'manifest-profile-mismatch'],
    ];
    for (const [label, headM, opts, baseM, kind] of negCases) {
      const res = run(headM, opts, baseM);
      assert.equal(res.shouldFail, true, label);
      assert.ok(res.manifestIssues.some((i) => i.kind === kind), `${label}: ${kind}`);
    }

    for (const [field, patch] of [...PROFILE_SWAPS, ['baseId', { baseId: 'other' }]]) {
      const headM = manifest([makeScene(sheet.id, patch)], { theme: patch.theme ?? 'dark', locale: patch.locale ?? 'en', scale: patch.scale ?? 1 });
      const res = run(headM, { strictDesktop: true, ignore: [sheet.id, 'mobile', 'other'] }, manifest([sheet]));
      assert.ok(res.shouldFail && res.sceneResults[0].issues.some((i) => i.kind === 'scene-profile-changed'), field);
    }
  });
});

test('evaluateDiffPhase preserves NEW, pixel/layout diff, --ignore, self-parity, filtered runs, PNG safety, and reports', () => {
  withDirs(({ baseOut, headOut, diffOut }) => {
    const keep = makeScene('home-idle-1280', { tags: ['core'] });
    const mod = makeScene('album-detail-1280', { tags: ['album'] });
    const added = makeScene('new-screen-1280', { tags: ['feature'] });
    const addedRT = rtScene('roundtrip-new-1280', added.id, { tags: ['feature', 'roundtrip'], ...copyMeta(added) });
    const imgA = makePNG([20, 30, 40]);
    const imgRed = makePNG([220, 40, 40]);
    writeFileSync(path.join(baseOut, keep.png), imgA);
    writeFileSync(path.join(baseOut, mod.png), imgA);
    for (const [n, b] of [[keep.png, imgA], [mod.png, imgRed], [added.png, imgA], [addedRT.png, imgA], ['corrupt.png', Buffer.from('bad')]]) {
      writeFileSync(path.join(headOut, n), b);
    }
    const baseM = manifest([keep, mod]);
    const headM = manifest([keep, makeScene(mod.id, { tags: ['album'], texts: ['H album-detail-1280', 'Extra'] }), added, addedRT]);
    const evalHead = (hM, bM, opts = { strictDesktop: true }) =>
      gvd.evaluateDiffPhase({ headManifest: hM, baseManifest: bM, headOut, baseOut: bM ? baseOut : null, diffOut, opts });

    const strictRes = evalHead(headM, baseM);
    assert.equal(strictRes.shouldFail, true);
    assert.deepEqual(strictRes.counts, { total: 4, pass: 1, new: 2, ignored: 0, changed: 1, fail: 0 });
    assert.ok(existsSync(path.join(diffOut, `${mod.id}.diff.png`)));

    const ignRes = evalHead(headM, baseM, { strictDesktop: true, ignore: [mod.id] });
    assert.equal(ignRes.shouldFail, false);
    assert.deepEqual(ignRes.counts, { total: 4, pass: 1, new: 2, ignored: 1, changed: 0, fail: 0 });

    writeFileSync(path.join(headOut, addedRT.png), imgRed);
    const spFail = evalHead(headM, baseM, { strictDesktop: true, ignore: [mod.id, addedRT.id] });
    assert.ok(spFail.shouldFail && spFail.sceneResults.find((s) => s.id === addedRT.id).selfParity?.failed);
    assert.ok(existsSync(path.join(diffOut, `${addedRT.id}.self-parity.diff.png`)));

    writeFileSync(path.join(headOut, addedRT.png), imgA);
    assert.equal(evalHead(manifest([added, addedRT]), null).shouldFail, false);
    assert.equal(evalHead(manifest([addedRT]), null, { strictDesktop: true, ignore: [addedRT.id] }).shouldFail, true);
    const badRecs = evalHead(manifest([null, makeScene(''), keep]), null, { strictDesktop: true, ignore: [keep.id] });
    assert.deepEqual({ fail: badRecs.counts.fail, pass: badRecs.counts.pass }, { fail: 2, pass: 1 });
    assert.match(evalHead(manifest([keep]), manifest([keep]), { strictDesktop: true, ignore: [keep.id] }).ignoreBypassError || '', /match all 1 desktop scene/);

    for (const [label, hM, bM] of [
      ['self-only missing PNG', manifest([makeScene('ghost-1280')]), null],
      ['self-only corrupt PNG', manifest([makeScene('bad-png', { png: 'corrupt.png' })]), null],
      ['NEW missing PNG', manifest([keep, makeScene('new-ghost-1280')]), manifest([keep])],
      ['traversal PNG', manifest([makeScene(keep.id, { png: '../escape.png' })]), manifest([keep])],
      ['dot PNG', manifest([makeScene(keep.id, { png: '.' })]), manifest([keep])],
    ]) {
      const res = evalHead(hM, bM);
      assert.ok(res.shouldFail && res.manifestIssues.some((i) => i.kind === 'invalid-scene-png'), label);
    }

    assert.deepEqual(gvd.parseArgs(['--allow-removed', 'a,b', '--allow-removed', 'c']).allowRemoved, ['a', 'b', 'c']);
    const miss = evalHead(manifest([keep]), baseM, { strictDesktop: true, allowRemoved: ['stale'] });
    const summary = {
      mode: 'base-vs-head', baseLabel: 'base', headLabel: 'head', baseFallback: null, strictMode: true,
      scenesFilter: 'desktop', theme: 'dark', scale: 1, locale: 'en', unusedIgnores: [],
      unusedAllowRemoved: miss.unusedAllowRemoved, retiredScenes: [{ id: 'retired-1280', baseId: 'retired-1280' }],
      manifestIssues: miss.manifestIssues, elapsedMs: 500, timings: { compileMs: 100, gpuHeadMs: 100, gpuBaseMs: 100, diffMs: 10 },
      coverage: null, diffCovGate: { failed: false, reason: null }, ignoreBypassError: null, outDir: '/tmp/out',
      counts: miss.counts, scenes: miss.sceneResults,
    };
    const out = [];
    const origLog = console.log;
    console.log = (...args) => out.push(args.join(' '));
    try { gvd.printHumanSummary(summary); } finally { console.log = origLog; }
    const cli = out.join('\n');
    assert.match(cli, /Scenes:\s+total=2 \(PASS=1, NEW=0, IGNORED=0, CHANGED=0, FAIL=1\)/);
    assert.match(cli, /FAIL \[manifest\] 1 manifest integrity issue\(s\)/);
    assert.match(cli, /retired via --allow-removed: retired-1280/);
    assert.match(cli, /warn: unused --allow-removed/);
    assert.doesNotMatch(cli, /SCENES=album-detail-1280/);
    const html = gvd.buildHTMLReport(summary);
    assert.match(html, /Manifest integrity failures \(1\)/);
    assert.match(html, /missing-from-head/);
  });
});
