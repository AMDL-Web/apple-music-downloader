import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

import {
  cleanNotesForManifest,
  injectManifestFiles,
  loadReleaseHistory,
} from './inject-manifest-notes.mjs';
import { renderReleaseNotes } from './render-release-notes.mjs';

test('injectManifestFiles embeds cleaned structured notes and prior changelog history without touching signatures', () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-manifest-notes-'));
  try {
    const notesDir = path.join(tmp, 'release-notes');
    fs.mkdirSync(notesDir, { recursive: true });
    fs.writeFileSync(
      path.join(notesDir, 'v2.7.0.md'),
      [
        '---',
        'level: breaking',
        '---',
        '## English',
        '',
        '### Breaking Changes',
        '',
        '- Removed old API.',
        '',
        '---',
        '',
        '## 简体中文',
        '',
        '### 破坏性改动',
        '',
        '- 移除旧版 API。',
      ].join('\n'),
      'utf8'
    );
    fs.writeFileSync(
      path.join(notesDir, 'v2.7.1-rc.1.md'),
      '## English\n\n### Fixes\n\n- RC only.\n',
      'utf8'
    );

    const targetRaw = [
      '---',
      'level: standard',
      '---',
      '# v2.7.1',
      '',
      '## English',
      '',
      '### Fixes',
      '',
      '- Fixed crash.',
      '',
      '---',
      '',
      '## 简体中文',
      '',
      '### 问题修复',
      '',
      '- 修复崩溃。',
    ].join('\n');
    const rendered = renderReleaseNotes({
      version: 'v2.7.1',
      baseTag: 'v2.7.0',
      prerelease: false,
      docker: true,
      notesText: targetRaw,
      notesDir: '/nonexistent',
      commits: [
        {
          hash: 'abcdef1234567890',
          author: 'LYJW131',
          email: '1+LYJW131@users.noreply.github.com',
          message: 'feat(api)!: internal change that must not leak into manifest (#701)',
          trailers: '',
          body: '',
          coAuthors: [],
        },
      ],
    });
    assert.ok(rendered.includes('<!-- amdl-auto-changelog -->'));

    const manifestPath = path.join(tmp, 'update-darwin-arm64.json');
    const original = {
      version: '2.7.1',
      url: 'https://github.com/AMDL-Web/apple-music-downloader/releases/download/v2.7.1/amdl-desktop-2.7.1-darwin-arm64.tar.gz',
      size: 123456,
      signature: 'sig1',
      signature2: 'sig2',
      deltas: [{ from: '2.7.0', url: 'https://example.test/d.delta', size: 100, signature: 'ds1', signature2: 'ds2' }],
    };
    fs.writeFileSync(manifestPath, JSON.stringify(original, null, 2) + '\n', 'utf8');

    const res = injectManifestFiles({
      version: 'v2.7.1',
      notesText: rendered,
      manifestPaths: [manifestPath],
      notesDir,
      revision: 719,
      commit: '3c9cc5c7',
    });
    assert.equal(res.updated.length, 1);
    assert.equal(res.historyCount, 1); // v2.7.0 included, v2.7.1-rc.1 skipped for stable target

    const updated = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
    assert.equal(updated.signature, original.signature);
    assert.equal(updated.signature2, original.signature2);
    assert.deepEqual(updated.deltas, original.deltas);
    assert.equal(updated.revision, 719);
    assert.equal(updated.commit, '3c9cc5c7');
    assert.match(updated.notes, /^<!-- amdl-release: \{"schema":1,"version":"v2\.7\.1","level":"standard","auto_install":true\} -->/);
    assert.ok(!updated.notes.includes('Packages & Install'));
    assert.ok(!updated.notes.includes('安装包与说明'));
    assert.ok(!updated.notes.includes('amdl-auto-changelog'));
    assert.ok(!updated.notes.includes('internal change that must not leak into manifest'));
    assert.equal(updated.changelog.length, 1);
    assert.equal(updated.changelog[0].version, '2.7.0');
    assert.match(updated.changelog[0].notes, /"level":"breaking","auto_install":false/);

    // Prerelease target includes prereleases in history.
    const rcHistory = loadReleaseHistory('v2.7.1-rc.2', notesDir);
    assert.deepEqual(
      rcHistory.map((h) => h.version),
      ['2.7.1-rc.1', '2.7.0']
    );
    assert.ok(cleanNotesForManifest('v2.7.1', rendered).includes('### Fixes'));
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});
