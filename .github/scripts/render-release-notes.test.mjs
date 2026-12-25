import test from 'node:test';
import assert from 'node:assert/strict';

import {
  AUTO_CHANGELOG_MARKER,
  FOOTER_MARKER,
  RELEASE_META_PREFIX,
  hasAutoChangelog,
  hasDownloadsFooter,
  parseReleaseMetadataComment,
  renderDownloadsFooter,
  renderDownloadsSection,
  renderReleaseNotes,
  stripAutoChangelog,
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
  assert.doesNotMatch(body, /^# v3\.0\.0/m, 'strips redundant top version heading for clean social cards');
  assert.ok(
    body.startsWith('Removes legacy config keys.\n\n## English'),
    `expected English summary lead at top of rendered body, got:\n${body.slice(0, 120)}`
  );
  assert.match(body, /## 简体中文\n\n移除旧版配置项。\n\n### 破坏性改动/);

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

test('renderReleaseNotes leads with concise English summary for curated notes and omits version H1 for RC changelogs', () => {
  const curatedNoH1 = [
    '---',
    'level: standard',
    'summary:',
    '  en: Faster downloads and smoother desktop playback.',
    '  zh-Hans: 下载提速并优化桌面端播放流畅度。',
    '---',
    '[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/v2.7.1...v2.7.2)',
    '',
    '## English',
    '',
    '### Fixes',
    '',
    '- Fixed stall on stream switch (#710).',
    '',
    '---',
    '',
    '## 简体中文',
    '',
    '### 问题修复',
    '',
    '- 修复切换音质时的卡顿问题（#710）。',
  ].join('\n');

  const rendered = renderReleaseNotes({
    version: 'v2.7.2',
    prerelease: false,
    docker: true,
    notesText: curatedNoH1,
    notesDir: '/nonexistent-notes-dir',
    repo: 'AMDL-Web/apple-music-downloader',
  });
  const { body } = parseReleaseMetadataComment(rendered);
  assert.ok(
    body.startsWith('Faster downloads and smoother desktop playback.\n\n[English](#english)'),
    'top lead placed immediately before nav bar for OpenGraph preview'
  );
  assert.match(body, /## 简体中文\n\n下载提速并优化桌面端播放流畅度。\n\n### 问题修复/);
  assert.equal(
    renderReleaseNotes({
      version: 'v2.7.2',
      prerelease: false,
      docker: true,
      notesText: rendered,
      notesDir: '/nonexistent-notes-dir',
      repo: 'AMDL-Web/apple-music-downloader',
    }),
    rendered,
    're-rendering curated social-lead output must be idempotent'
  );

  // Auto-generated RC changelog omits `# vX.Y.Z` and starts directly with sections.
  const rcRendered = renderReleaseNotes({
    version: 'v2.7.2-rc.1',
    baseTag: 'v2.7.1',
    prerelease: true,
    docker: false,
    notesDir: '/nonexistent-notes-dir',
    repo: 'AMDL-Web/apple-music-downloader',
    commits: [
      {
        hash: 'abcdef1234567890',
        author: 'LYJW131',
        email: '1+LYJW131@users.noreply.github.com',
        message: 'fix(desktop): prevent queue stutter (#711)',
        trailers: '',
        body: '',
        coAuthors: [],
      },
    ],
  });
  const { body: rcBody } = parseReleaseMetadataComment(rcRendered);
  assert.doesNotMatch(rcBody, /^# v2\.7\.2-rc\.1/m);
  assert.ok(rcBody.startsWith('## Fixes\n\n- **desktop**: prevent queue stutter (#711)'));
  assert.ok(rcBody.includes('[Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/v2.7.1...v2.7.2-rc.1)'));
  assert.equal(hasAutoChangelog(rcRendered), false, 'pure auto-generated RC must not append a duplicate auto-changelog');
});

test('renderReleaseNotes appends collapsed RC-style auto-generated changelog at bottom of curated notes', () => {
  const curated = [
    '---',
    'level: standard',
    'summary:',
    '  en: Curated summary for v2.8.0.',
    '  zh-Hans: v2.8.0 手写摘要。',
    '---',
    '[English](#english) · [简体中文](#简体中文) · [Full Changelog](https://github.com/AMDL-Web/apple-music-downloader/compare/v2.7.2...v2.8.0)',
    '',
    '## English',
    '',
    '### New Features',
    '',
    '- Cloud upload (#715).',
    '',
    '---',
    '',
    '## 简体中文',
    '',
    '### 新功能',
    '',
    '- 云端上传（#715）。',
  ].join('\n');

  const sampleCommits = [
    {
      hash: '1111111111111111',
      author: 'LYJW131',
      email: '1+LYJW131@users.noreply.github.com',
      message: 'feat(cloud)!: add cloud library upload (#715)',
      trailers: '',
      body: '',
      coAuthors: [],
    },
    {
      hash: '2222222222222222',
      author: 'LYJW131',
      email: '1+LYJW131@users.noreply.github.com',
      message: 'fix(desktop): fix queue flicker (#713)',
      trailers: '',
      body: '',
      coAuthors: [],
    },
  ];

  const rendered = renderReleaseNotes({
    version: 'v2.8.0',
    baseTag: 'v2.7.2',
    prerelease: false,
    docker: true,
    notesText: curated,
    notesDir: '/nonexistent-notes-dir',
    repo: 'AMDL-Web/apple-music-downloader',
    commits: sampleCommits,
  });

  const { meta, body } = parseReleaseMetadataComment(rendered);
  assert.equal(meta.level, 'standard', 'curated level is not overridden by raw commits in auto-changelog');
  assert.equal(meta.auto_install, true);
  assert.equal(hasAutoChangelog(rendered), true);

  const zhDownloadsIdx = body.indexOf('### 安装包与说明');
  const autoIdx = body.indexOf(AUTO_CHANGELOG_MARKER);
  assert.ok(zhDownloadsIdx > 0 && autoIdx > zhDownloadsIdx, 'auto-changelog is placed after Chinese section and downloads table');
  assert.match(
    body.slice(autoIdx),
    /<!-- amdl-auto-changelog -->\n---\n\n<details>\n<summary>Auto-generated changelog \/ 自动生成变更记录 \(v2\.7\.2\.\.\.v2\.8\.0 · 2 entries\)<\/summary>\n\n## Breaking Changes\n\n- \*\*cloud\*\*: add cloud library upload \(#715\)\n\n## Fixes\n\n- \*\*desktop\*\*: fix queue flicker \(#713\)\n\n\[Full Changelog\]\(https:\/\/github\.com\/AMDL-Web\/apple-music-downloader\/compare\/v2\.7\.2\.\.\.v2\.8\.0\)\n\n\*\*Contributors:\*\* @LYJW131\n\n<\/details>\n$/,
  );

  // Re-rendering already-rendered output (even with baseTag & commits) must be idempotent.
  const rerendered = renderReleaseNotes({
    version: 'v2.8.0',
    baseTag: 'v2.7.2',
    prerelease: false,
    docker: true,
    notesText: rendered,
    notesDir: '/nonexistent-notes-dir',
    repo: 'AMDL-Web/apple-music-downloader',
    commits: sampleCommits,
  });
  assert.equal(rerendered, rendered);

  // stripAutoChangelog drops the appended block cleanly and ignores fenced examples.
  const stripped = stripAutoChangelog(rendered);
  assert.equal(hasAutoChangelog(stripped), false);
  assert.ok(stripped.includes('### 安装包与说明'));
  const fencedExample = 'Intro\n\n```md\n<!-- amdl-auto-changelog -->\n```\n\nBody';
  assert.equal(stripAutoChangelog(fencedExample), fencedExample);
});

test('renderReleaseNotes truncates oversized auto-generated changelog within maxBodyChars', () => {
  const curated = [
    '---',
    'level: standard',
    'summary:',
    '  en: Big release.',
    '  zh-Hans: 大版本。',
    '---',
    '## English',
    '',
    '### Fixes',
    '',
    '- Core fix.',
    '',
    '---',
    '',
    '## 简体中文',
    '',
    '### 问题修复',
    '',
    '- 核心修复。',
  ].join('\n');

  const manyCommits = Array.from({ length: 40 }, (_, i) => ({
    hash: String(i).padStart(16, '0'),
    author: 'LYJW131',
    email: '1+LYJW131@users.noreply.github.com',
    message: `fix(core): fix issue number ${i} with a descriptive summary line (#${800 + i})`,
    trailers: '',
    body: '',
    coAuthors: [],
  }));

  const maxBodyChars = 3200;
  const rendered = renderReleaseNotes({
    version: 'v2.8.0',
    baseTag: 'v2.7.2',
    prerelease: false,
    docker: true,
    notesText: curated,
    notesDir: '/nonexistent-notes-dir',
    repo: 'AMDL-Web/apple-music-downloader',
    commits: manyCommits,
    maxBodyChars,
  });

  assert.ok(rendered.length <= maxBodyChars, `expected rendered length ${rendered.length} <= ${maxBodyChars}`);
  assert.ok(rendered.includes(AUTO_CHANGELOG_MARKER));
  assert.ok(rendered.includes('truncated to stay within GitHub Release size limits'));
  assert.ok(rendered.includes('</details>\n'));
});
