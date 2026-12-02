import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

import {
  FOOTER_MARKER,
  UsageError,
  parseArgs,
  renderReleaseNotes,
} from './render-release-notes.mjs';

function makeTempFixture(t) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-notes-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const notesDir = path.join(dir, 'release-notes');
  fs.mkdirSync(notesDir, { recursive: true });
  const pinPath = path.join(dir, 'ffmpeg-pin.json');
  fs.writeFileSync(pinPath, JSON.stringify({
    version: '8.1.4',
    release: 'ffmpeg-8.1.4-amdl.1',
    license: 'LGPL-2.1-or-later',
    source_url: 'https://github.com/AMDL-Web/ffmpeg-builds/releases/tag/ffmpeg-8.1.4-amdl.1',
  }));
  return { dir, notesDir, pinPath };
}

test('renderReleaseNotes uses hand-written notes and appends dynamic bilingual footer', (t) => {
  const { notesDir, pinPath } = makeTempFixture(t);
  fs.writeFileSync(path.join(notesDir, 'v2.2.0-rc.1.md'), '# v2.2.0-rc.1\n\n## English\n\nHello.\n\n## 简体中文\n\n你好。\n');

  const out = renderReleaseNotes({
    version: 'v2.2.0-rc.1',
    baseTag: 'v2.1.2',
    prerelease: true,
    docker: true,
    notesDir,
    ffmpegPinPath: pinPath,
  });

  assert.match(out, /^# v2\.2\.0-rc\.1/);
  assert.match(out, new RegExp(FOOTER_MARKER));
  assert.match(out, /FFmpeg 8\.1\.4/);
  assert.match(out, /ffmpeg-8\.1\.4-amdl\.1/);
  assert.match(out, /ghcr\.io\/amdl-web\/apple-music-downloader:2\.2\.0-rc\.1/);
  assert.match(out, /--version v2\.2\.0-rc\.1/);
});

test('renderReleaseNotes omits Docker reference when docker=false and supports inline notes override', (t) => {
  const { notesDir, pinPath } = makeTempFixture(t);
  const out = renderReleaseNotes({
    version: 'v2.2.0-rc.3',
    baseTag: 'v2.2.0-rc.2',
    prerelease: true,
    docker: false,
    notesText: '# v2.2.0-rc.3\n\n## Desktop app improvements\n\nQuick desktop polish build.',
    notesDir,
    ffmpegPinPath: pinPath,
  });

  assert.match(out, /## Desktop app improvements/);
  assert.match(out, /Quick desktop polish build\./);
  assert.match(out, new RegExp(FOOTER_MARKER));
  assert.match(out, /## Packages & Install · 安装包与说明/);
  assert.doesNotMatch(out, /ghcr\.io/);
  assert.match(out, /--version v2\.2\.0-rc\.3/);
});

test('renderReleaseNotes falls back to bilingual generated changelog when notes file is missing', (t) => {
  const { notesDir, pinPath } = makeTempFixture(t);
  const out = renderReleaseNotes({
    version: 'v2.2.0',
    baseTag: 'v2.1.2',
    prerelease: false,
    notesDir,
    ffmpegPinPath: pinPath,
    commits: [
      { hash: 'abcdef1234567890', author: 'LYJW131', email: '153256373+LYJW131@users.noreply.github.com', message: 'feat(desktop): add updates (#143)', trailers: '', body: '', coAuthors: [] },
    ],
  });

  assert.match(out, /## English[\s\S]*### New Features[\s\S]*add updates \(#143\)/);
  assert.match(out, /## 简体中文[\s\S]*### 新增功能/);
  assert.match(out, /## Packages & Install · 安装包与说明/);
  assert.doesNotMatch(out, /Prerelease install/);
});

test('renderReleaseNotes does not duplicate footer if notes already contain one', (t) => {
  const { notesDir, pinPath } = makeTempFixture(t);
  fs.writeFileSync(path.join(notesDir, 'v2.2.0.md'), `# v2.2.0\n\nBody.\n\n${FOOTER_MARKER}\nCustom footer.\n`);

  const out = renderReleaseNotes({
    version: 'v2.2.0',
    notesDir,
    ffmpegPinPath: pinPath,
  });

  assert.equal(out.split(FOOTER_MARKER).length - 1, 1);
  assert.doesNotMatch(out, /## Packages & Install/);
});

test('parseArgs validates required version, booleans, and optional notes', () => {
  assert.throws(() => parseArgs([]), UsageError);
  assert.throws(() => parseArgs(['--version', '2.2.0']), UsageError);
  assert.throws(() => parseArgs(['--version', 'v2.2.0', '--prerelease', 'maybe']), UsageError);
  assert.throws(() => parseArgs(['--version', 'v2.2.0', '--docker', 'maybe']), UsageError);
  assert.deepEqual(parseArgs(['--version', 'v2.2.0-rc.3', '--base', 'v2.2.0-rc.2', '--docker', 'false', '--notes', 'Quick RC']), {
    version: 'v2.2.0-rc.3',
    baseTag: 'v2.2.0-rc.2',
    prerelease: true,
    docker: false,
    notesText: 'Quick RC',
    repo: 'AMDL-Web/apple-music-downloader',
    notesDir: '.github/release-notes',
    ffmpegPinPath: 'apps/desktop/ffmpeg-pin.json',
    outFile: null,
  });
});
