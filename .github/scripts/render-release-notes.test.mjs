import test from 'node:test';
import assert from 'node:assert/strict';

import {
  FOOTER_MARKER,
  RELEASE_META_PREFIX,
  hasDownloadsFooter,
  parseReleaseMetadataComment,
  renderDownloadsFooter,
  renderDownloadsSection,
  renderReleaseNotes,
  stripDownloadsFooter,
  validateStructuredNotes,
} from './render-release-notes.mjs';

const CJK_RE = /[\u4e00-\u9fff]/;

test('renderDownloadsFooter lists full 6-platform desktop targets and separates English and Chinese for stable releases', () => {
  const footer = renderDownloadsFooter({
    version: 'v2.5.4',
    prerelease: false,
    docker: true,
    repo: 'AMDL-Web/apple-music-downloader',
  });
  const [enPart, zhPart] = footer.split('\n---\n\n## 安装包与说明');
  assert.ok(zhPart, 'expected separate Chinese section');
  assert.doesNotMatch(enPart, CJK_RE, 'English section must not mix in Chinese text');

  assert.match(enPart, /^## Packages & Install$/m);
  assert.match(enPart, /`amdl-desktop-\*\.dmg` \(Apple Silicon `arm64` \/ Intel `amd64`\)/);
  assert.match(enPart, /`amdl-desktop-setup-\*\.exe`, portable `\.tar\.gz` \(`amd64` \/ `arm64`\)/);
  assert.match(enPart, /`amdl-desktop_\*\.deb`, `\.tar\.gz` \(`amd64` \/ `arm64`\)/);
  assert.match(enPart, /\| \*\*Docker\*\* \| `ghcr\.io\/amdl-web\/apple-music-downloader:2\.5\.4` \|/);
  assert.doesNotMatch(enPart, /Prerelease CLI install/);
  assert.doesNotMatch(enPart, /RC scope/);

  assert.match(zhPart, /`amdl-desktop-\*\.dmg`（Apple Silicon `arm64` \/ Intel `amd64`）/);
  assert.match(zhPart, /\| \*\*Docker\*\* \| `ghcr\.io\/amdl-web\/apple-music-downloader:2\.5\.4` \|/);
  assert.doesNotMatch(zhPart, /预发布安装脚本/);
  assert.doesNotMatch(zhPart, /RC 范围/);
});

test('renderDownloadsFooter narrows desktop targets to darwin/arm64, windows/amd64, linux/amd64 for prereleases', () => {
  const footer = renderDownloadsFooter({
    version: 'v2.6.1-rc.1',
    prerelease: true,
    docker: false,
    repo: 'AMDL-Web/apple-music-downloader',
  });
  const [enPart, zhPart] = footer.split('\n---\n\n## 安装包与说明');
  assert.ok(zhPart, 'expected separate Chinese section');
  assert.doesNotMatch(enPart, CJK_RE, 'English section must not mix in Chinese text');

  assert.match(enPart, /`amdl-desktop-\*\.dmg` \(Apple Silicon `arm64`\)/);
  assert.match(enPart, /`amdl-desktop-setup-\*\.exe`, portable `\.tar\.gz` \(`amd64`\)/);
  assert.match(enPart, /`amdl-desktop_\*\.deb`, `\.tar\.gz` \(`amd64`\)/);
  assert.match(enPart, /Requires GTK 4\.14\+/);
  assert.match(enPart, /Intel macOS \(`amd64`\) and `arm64` Windows\/Linux desktop packages are built for stable releases only/);
  assert.doesNotMatch(enPart, /ghcr\.io/);
  assert.match(enPart, /Prerelease CLI install/);
  assert.match(enPart, /--version v2\.6\.1-rc\.1/);

  assert.match(zhPart, /RC 范围/);
  assert.match(zhPart, /预发布安装脚本/);
  assert.match(zhPart, /--version v2\.6\.1-rc\.1/);
});

test('renderDownloadsFooter lists full 6-platform desktop targets for RC when fullDesktopMatrix=true', () => {
  const footer = renderDownloadsFooter({
    version: 'v2.5.4-rc.1',
    prerelease: true,
    docker: true,
    fullDesktopMatrix: true,
    repo: 'AMDL-Web/apple-music-downloader',
  });
  assert.match(footer, /Apple Silicon `arm64` \/ Intel `amd64`/);
  assert.match(footer, /`amdl-desktop-setup-\*\.exe`, portable `\.tar\.gz` \(`amd64` \/ `arm64`\)/);
  assert.match(footer, /`amdl-desktop_\*\.deb`, `\.tar\.gz` \(`amd64` \/ `arm64`\)/);
  assert.doesNotMatch(footer, /built for stable releases/);
  assert.doesNotMatch(footer, /RC 范围/);
  assert.match(footer, /`ghcr\.io\/amdl-web\/apple-music-downloader:2\.5\.4-rc\.1`/);
  assert.match(footer, /Prerelease CLI install/);
  assert.match(footer, /预发布安装脚本/);
});

test('renderReleaseNotes places English and Chinese download sections inside curated bilingual notes', () => {
  const curated = [
    '# v2.6.1',
    '',
    '## English',
    '',
    'English summary.',
    '',
    '---',
    '',
    '## 简体中文',
    '',
    '中文摘要。',
  ].join('\n');

  const rendered = renderReleaseNotes({
    version: 'v2.6.1',
    prerelease: false,
    docker: true,
    notesText: curated,
    notesDir: '/nonexistent-notes-dir',
    repo: 'AMDL-Web/apple-music-downloader',
  });

  const enStart = rendered.indexOf('## English');
  const enDownloads = rendered.indexOf('### Packages & Install');
  const divider = rendered.indexOf('\n---\n');
  const zhStart = rendered.indexOf('## 简体中文');
  const zhDownloads = rendered.indexOf('### 安装包与说明');

  assert.ok(enStart >= 0 && enDownloads > enStart, 'English downloads placed inside English section');
  assert.ok(divider > enDownloads && zhStart > divider, 'divider stays between English and Chinese sections');
  assert.ok(zhDownloads > zhStart, 'Chinese downloads placed inside Chinese section');
  assert.doesNotMatch(rendered.slice(enStart, divider), CJK_RE, 'English half remains free of Chinese text');
  assert.ok(rendered.includes(FOOTER_MARKER));

  // Re-rendering already-rendered notes is idempotent.
  const rerendered = renderReleaseNotes({
    version: 'v2.6.1',
    prerelease: false,
    docker: true,
    notesText: rendered,
    notesDir: '/nonexistent-notes-dir',
    repo: 'AMDL-Web/apple-music-downloader',
  });
  assert.equal(rerendered, rendered);
});

test('renderReleaseNotes appends standalone separated footer to auto-generated single-language notes', () => {
  const rendered = renderReleaseNotes({
    version: 'v2.6.1-rc.1',
    prerelease: true,
    docker: false,
    notesText: '# v2.6.1-rc.1\n\n## Fixes\n\n- **desktop**: polish layout (#501)',
    notesDir: '/nonexistent-notes-dir',
    repo: 'AMDL-Web/apple-music-downloader',
  });

  assert.match(rendered, /<!-- amdl-downloads-footer -->\n---\n\n## Packages & Install\n/);
  assert.match(rendered, /\n---\n\n## 安装包与说明\n/);
});

test('hasDownloadsFooter detects marker, legacy headings, and split headings', () => {
  assert.equal(hasDownloadsFooter(`${FOOTER_MARKER}\ntext`), true);
  assert.equal(hasDownloadsFooter('## Packages & Install · 安装包与说明\n'), true);
  assert.equal(hasDownloadsFooter('## Packages & Install\n'), true);
  assert.equal(hasDownloadsFooter('### 安装包与说明\n'), true);
  assert.equal(hasDownloadsFooter('## Desktop app\n'), true);
  assert.equal(hasDownloadsFooter('## Fixes\n'), false);
  assert.equal(
    renderDownloadsSection('en', {
      version: 'v2.6.1',
      prerelease: false,
      repo: 'AMDL-Web/apple-music-downloader',
      headingLevel: 3,
    }).startsWith('### Packages & Install\n'),
    true,
  );
});

test('renderReleaseNotes parses YAML frontmatter, emits machine-readable metadata, and enforces breaking policy', () => {
  const breakingCurated = [
    '---',
    'level: breaking',
    'summary:',
    '  en: Removes legacy config keys.',
    '  zh-Hans: 移除旧版配置项。',
    '---',
    '# v3.0.0',
    '',
    '## English',
    '',
    '### Breaking Changes',
    '',
    '- Removed legacy `wrapper.token` key.',
    '',
    '---',
    '',
    '## 简体中文',
    '',
    '### 破坏性改动',
    '',
    '- 移除旧版 `wrapper.token` 配置项。',
  ].join('\n');

  const rendered = renderReleaseNotes({
    version: 'v3.0.0',
    prerelease: false,
    docker: true,
    notesText: breakingCurated,
    notesDir: '/nonexistent-notes-dir',
    repo: 'AMDL-Web/apple-music-downloader',
  });

  assert.ok(rendered.startsWith(RELEASE_META_PREFIX), 'emits amdl-release metadata header');
  assert.doesNotMatch(rendered, /^level:\s*breaking/m, 'strips raw YAML frontmatter from GitHub Release body');

  const { meta, body } = parseReleaseMetadataComment(rendered);
  assert.deepEqual(meta, {
    schema: 1,
    version: 'v3.0.0',
    level: 'breaking',
    auto_install: false,
    summary: {
      en: 'Removes legacy config keys.',
      'zh-Hans': '移除旧版配置项。',
    },
  });
  assert.ok(body.includes('### Breaking Changes'));
  assert.ok(body.includes('### Packages & Install'));

  // Stripping downloads footer preserves structured sections & metadata.
  const stripped = stripDownloadsFooter(rendered);
  assert.ok(stripped.startsWith(RELEASE_META_PREFIX));
  assert.ok(stripped.includes('### Breaking Changes'));
  assert.ok(stripped.includes('### 破坏性改动'));
  assert.ok(!stripped.includes('### Packages & Install'));
  assert.ok(!stripped.includes('### 安装包与说明'));

  // Re-rendering already-rendered output is idempotent.
  const rerendered = renderReleaseNotes({
    version: 'v3.0.0',
    prerelease: false,
    docker: true,
    notesText: rendered,
    notesDir: '/nonexistent-notes-dir',
    repo: 'AMDL-Web/apple-music-downloader',
  });
  assert.equal(rerendered, rendered);
});

test('validateStructuredNotes rejects inconsistent breaking metadata and auto-elevates RC changelogs', () => {
  // Breaking without Breaking Changes section is rejected.
  assert.throws(
    () => validateStructuredNotes('---\nlevel: breaking\n---\n## English\n\n### Fixes\n\n- Fixed a typo.\n\n---\n\n## 简体中文\n\n### 问题修复\n\n- 修复拼写。\n'),
    /Breaking Changes/
  );
  // Breaking section declared as standard is rejected.
  assert.throws(
    () => validateStructuredNotes('---\nlevel: standard\n---\n## English\n\n### Breaking Changes\n\n- Dropped v1 API.\n'),
    /must be `breaking`/
  );
  // Breaking with auto_install: true is rejected.
  assert.throws(
    () => validateStructuredNotes('---\nlevel: breaking\nauto_install: true\n---\n## English\n\n### Breaking Changes\n\n- Dropped v1 API.\n'),
    /cannot set `auto_install: true`/
  );
  // Auto-generated RC changelog with Breaking Changes automatically elevates to breaking + auto_install=false.
  const rc = validateStructuredNotes('# v2.8.0-rc.1\n\n## Breaking Changes\n\n- **api**: drop legacy endpoint (#700)\n');
  assert.equal(rc.level, 'breaking');
  assert.equal(rc.autoInstall, false);
});
