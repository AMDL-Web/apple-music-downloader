import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

import {
  LEGACY_BASELINE,
  isLegacyReleaseVersion,
  lintReleaseNotesContent,
  lintReleaseNotesDir,
} from './lint-release-notes.mjs';

const VALID_BREAKING = `---
level: breaking
summary:
  en: Config v2 schema and in-app structured release notes.
  zh-Hans: 升级配置 v2 结构并内置结构化发版日志。
---
# v2.8.0

[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/v2.7.0...v2.8.0)

## English

AMDL 2.8.0 upgrades the configuration format and renders structured release notes directly inside Desktop.

### Breaking Changes

- Removed legacy \`config.v1\` keys (#700).

### Upgrade & Migration

- Back up \`config.yaml\` before upgrading (#701).

### New Features

- In-app structured release notes viewer (#702).

### Fixes

- Fixed tray icon scaling (#703).

---

## 简体中文

AMDL 2.8.0 升级了配置格式，并在桌面端内置结构化发版日志渲染。

### 破坏性改动

- 移除旧版 \`config.v1\` 配置项（#700）。

### 升级与迁移

- 升级前请先备份 \`config.yaml\`（#701）。

### 新功能

- 桌面端内置结构化发版日志查看器（#702）。

### 问题修复

- 修复托盘图标缩放异常（#703）。
`;

test('lintReleaseNotesContent accepts valid structured breaking, important, and standard notes', () => {
  const breaking = lintReleaseNotesContent(VALID_BREAKING, { version: 'v2.8.0' });
  assert.equal(breaking.ok, true, breaking.errors.join('\n'));
  assert.equal(breaking.meta.level, 'breaking');
  assert.equal(breaking.meta.autoInstall, false);

  const important = `---
level: important
summary:
  en: Automatic SQLite v18 migration with backup.
  zh-Hans: 自动备份并迁移至 SQLite v18。
---
# v2.8.1

## English

### Upgrade & Migration

- Automatic database backup before upgrading.

### Improvements

- Faster startup.

---

## 简体中文

### 升级与迁移说明

- 升级前自动备份数据库。

### 优化与改进

- 启动速度提升。
`;
  const impRes = lintReleaseNotesContent(important, { version: 'v2.8.1' });
  assert.equal(impRes.ok, true, impRes.errors.join('\n'));
  assert.equal(impRes.meta.level, 'important');
  assert.equal(impRes.meta.autoInstall, true);

  // New canonical format omits `# vX.Y.Z` (GitHub Release title shows `AMDL vX.Y.Z`).
  const noH1 = `---
level: standard
summary:
  en: Faster downloads and smoother desktop playback.
  zh-Hans: 下载提速并优化桌面端播放体验。
---
[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/v2.8.1...v2.8.2)

## English

### Fixes

- Fixed stream switch stall.

---

## 简体中文

### 问题修复

- 修复切换音质卡顿。
`;
  const noH1Res = lintReleaseNotesContent(noH1, { version: 'v2.8.2' });
  assert.equal(noH1Res.ok, true, noH1Res.errors.join('\n'));

  // Overly long summary.en is rejected so OpenGraph social cards stay readable.
  const longSummary = noH1.replace(
    'Faster downloads and smoother desktop playback.',
    'A'.repeat(245)
  );
  const longRes = lintReleaseNotesContent(longSummary, { version: 'v2.8.2' });
  assert.equal(longRes.ok, false);
  assert.match(longRes.errors.join('\n'), /summary\.en.*too long/i);
});

test('lintReleaseNotesContent rejects custom non-canonical headings, wrong order, and bilingual drift', () => {
  const customHeading = VALID_BREAKING
    .replace('### New Features', '### Cool Stuff')
    .replace('### 新功能', '### 酷炫功能');
  const r1 = lintReleaseNotesContent(customHeading, { version: 'v2.8.0' });
  assert.equal(r1.ok, false);
  assert.match(r1.errors.join('\n'), /disallowed section heading "### Cool Stuff"/i);
  assert.match(r1.errors.join('\n'), /disallowed section heading "### 酷炫功能"/i);

  const wrongOrder = `---
level: standard
summary:
  en: Patch fixes and improvements.
  zh-Hans: 常规修复与优化。
---
# v2.8.2

## English

### Fixes

- Fixed a crash.

### New Features

- Added a toggle.

---

## 简体中文

### 问题修复

- 修复崩溃。

### 新功能

- 新增开关。
`;
  const r2 = lintReleaseNotesContent(wrongOrder, { version: 'v2.8.2' });
  assert.equal(r2.ok, false);
  assert.match(r2.errors.join('\n'), /out of canonical severity order/i);

  const zhMissingFixes = VALID_BREAKING.replace(/\n### 问题修复[\s\S]*$/, '\n');
  const r3 = lintReleaseNotesContent(zhMissingFixes, { version: 'v2.8.0' });
  assert.equal(r3.ok, false);
  assert.match(r3.errors.join('\n'), /Bilingual mismatch.*问题修复/);
});

test('lintReleaseNotesContent rejects placeholders, draft comments, empty sections, and unjustified important level', () => {
  const withDraftComment = VALID_BREAKING.replace('### Fixes', '<!-- TODO: check -->\n### Fixes');
  const r1 = lintReleaseNotesContent(withDraftComment, { version: 'v2.8.0' });
  assert.equal(r1.ok, false);
  assert.match(r1.errors.join('\n'), /remove draft HTML comment/i);
  assert.match(r1.errors.join('\n'), /remove placeholder marker/i);

  const withMultilineCommentOnlySection = VALID_BREAKING.replace(
    '- Fixed tray icon scaling (#703).',
    '<!--\n  draft note spanning\n  multiple lines\n-->'
  );
  const rMulti = lintReleaseNotesContent(withMultilineCommentOnlySection, { version: 'v2.8.0' });
  assert.equal(rMulti.ok, false);
  assert.match(rMulti.errors.join('\n'), /remove draft HTML comment/i);
  assert.match(rMulti.errors.join('\n'), /section "### Fixes".*is empty/i);

  const badImportant = `---
level: important
summary:
  en: One-line summary of this release.
  zh-Hans: 一句话概括本版本的核心变化。
---
# v2.8.3

## English

### Fixes

- Minor fix.

---

## 简体中文

### 问题修复

- 小修复。
`;
  const r2 = lintReleaseNotesContent(badImportant, { version: 'v2.8.3' });
  assert.equal(r2.ok, false);
  assert.match(r2.errors.join('\n'), /placeholder/);
  assert.match(r2.errors.join('\n'), /level: important.*requires/);
});

test('lintReleaseNotesDir exempts legacy <= v2.7.0 and enforces new files > v2.7.0', () => {
  assert.equal(isLegacyReleaseVersion(`v${LEGACY_BASELINE}`), true);
  assert.equal(isLegacyReleaseVersion('v2.6.7'), true);
  assert.equal(isLegacyReleaseVersion('v2.7.1'), false);
  assert.equal(isLegacyReleaseVersion('v2.8.0-rc.1'), false);

  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-lint-notes-'));
  try {
    fs.writeFileSync(path.join(tmp, 'v2.7.0.md'), '# v2.7.0\n\nLegacy prose without frontmatter.\n');
    fs.writeFileSync(path.join(tmp, 'v2.8.0.md'), VALID_BREAKING);
    const pass = lintReleaseNotesDir(tmp);
    assert.equal(pass.skipped.length, 1);
    assert.equal(pass.checked.length, 1);
    assert.equal(pass.failures.length, 0);

    fs.writeFileSync(path.join(tmp, 'v2.8.1.md'), '# v2.8.1\n\nUnstructured draft.\n');
    const fail = lintReleaseNotesDir(tmp);
    assert.equal(fail.failures.length, 1);
    assert.equal(fail.failures[0].version, 'v2.8.1');
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});
