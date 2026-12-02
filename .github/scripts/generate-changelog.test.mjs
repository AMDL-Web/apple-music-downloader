import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';

import {
  classifyCommits,
  formatAuthor,
  formatAuthors,
  generateMd,
  generateSkeletonMd,
  getCommits,
  parseCoAuthors,
  parseCategory,
  parseGitLog,
  parseArgs,
  UsageError,
} from './generate-changelog.js';

test('parseCategory keeps breaking commits (bang or trailer) and drops plain build/style', () => {
  assert.equal(parseCategory('build!: ship one amdl binary'), 'breaking');
  assert.equal(parseCategory('build(docker)!: rename the image'), 'breaking');
  assert.equal(parseCategory('feat(api): change schema', 'BREAKING CHANGE: old field removed'), 'breaking');
  assert.equal(parseCategory('fix(db): migrate rows', 'BREAKING-CHANGE: drop v1 table'), 'breaking');
  assert.equal(parseCategory('build: bump the Go toolchain'), null);
  assert.equal(parseCategory('style: gofmt'), null);
});

test('parseCoAuthors extracts every Co-authored-by trailer', () => {
  const trailers = `Co-authored-by: Bob Example <123+Bob@users.noreply.github.com>
co-authored-by: Codex <codex@openai.com>
`;

  assert.deepEqual(parseCoAuthors(trailers), [
    { author: 'Bob Example', email: '123+Bob@users.noreply.github.com' },
    { author: 'Codex', email: 'codex@openai.com' },
  ]);
});

test('parseGitLog keeps the primary author, trailers, and parsed co-authors', () => {
  const output = [
    '0123456789abcdef',
    'Alice',
    'Alice@users.noreply.github.com',
    'feat: add release notes',
    'Co-authored-by: Bob <Bob@users.noreply.github.com>\n',
    '',
  ].join('\0');

  assert.deepEqual(parseGitLog(output), [{
    hash: '0123456789abcdef',
    author: 'Alice',
    email: 'Alice@users.noreply.github.com',
    message: 'feat: add release notes',
    trailers: 'Co-authored-by: Bob <Bob@users.noreply.github.com>\n',
    body: '',
    coAuthors: [{ author: 'Bob', email: 'Bob@users.noreply.github.com' }],
  }]);
});

test('getCommits detects space-separated BREAKING CHANGE footers from a real git commit', (t) => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-gitlog-'));
  t.after(() => fs.rmSync(dir, { recursive: true, force: true }));
  const git = (args) => execFileSync('git', args, { cwd: dir, stdio: 'pipe' });
  git(['init', '-q']);
  git(['config', 'user.name', 'Alice']);
  git(['config', 'user.email', 'Alice@users.noreply.github.com']);
  git(['config', 'commit.gpgsign', 'false']);
  fs.writeFileSync(path.join(dir, 'a.txt'), 'hello\n');
  git(['add', 'a.txt']);
  git(['commit', '-q', '-m', 'feat(api): remove old field', '-m', 'BREAKING CHANGE: clients must migrate\n\nCo-authored-by: Codex <codex@openai.com>']);

  const commits = getCommits(null, dir);
  assert.equal(commits.length, 1);
  const classified = classifyCommits(commits);
  assert.equal(classified.categories.breaking.length, 1);
  assert.equal(classified.categories.feat.length, 0);
  assert.deepEqual(classified.contributors, ['@Alice', '@codex']);
});

test('formatAuthors maps GitHub users, Codex, Claude, and bot identities cleanly', () => {
  assert.equal(formatAuthors([
    { author: 'Alice', email: 'Alice@users.noreply.github.com' },
    { author: 'Alice Duplicate', email: '123+Alice@users.noreply.github.com' },
    { author: 'Bob Example', email: 'bob@example.com' },
    { author: 'Codex', email: 'noreply@openai.com' },
    { author: 'gpt-6.2-astra', email: 'codex@openai.com' },
    { author: 'Claude Opus 5.5', email: 'noreply@anthropic.com' },
    { author: 'Gemini 4 Neon', email: '341015624+lyjw-antigravity[bot]@users.noreply.github.com' },
    { author: 'lyjw131[bot]', email: '338272049+lyjw131[bot]@users.noreply.github.com' },
  ]), '@Alice, Bob Example, @codex, @claude, Gemini 4 Neon, lyjw131[bot]');
  assert.equal(formatAuthor('renovate[bot]', '29139614+renovate[bot]@users.noreply.github.com'), 'renovate[bot]');
});

test('generateMd renders bilingual English and Chinese sections with compare link, hashes, and contributors', () => {
  const classified = classifyCommits([{
    hash: '0123456789abcdef',
    author: 'Alice',
    email: 'Alice@users.noreply.github.com',
    message: 'feat(desktop): add automatic updates (#143)',
    coAuthors: [
      { author: 'Bob', email: 'Bob@users.noreply.github.com' },
      { author: 'gpt-6.2-astra', email: 'codex@openai.com' },
    ],
  }]);

  const markdown = generateMd(classified, 'v2.2.0-pre.1', 'v2.1.2', true, 'https://github.com/AMDL-Web/apple-music-downloader');
  assert.match(markdown, /^# v2\.2\.0-pre\.1/m);
  assert.match(markdown, /\[English\]\(#english\) · \[简体中文\]\(#简体中文\) · \[Full Changelog\]\(https:\/\/github\.com\/AMDL-Web\/apple-music-downloader\/compare\/v2\.1\.2\.\.\.v2\.2\.0-pre\.1\)/);
  assert.match(markdown, /## English[\s\S]*### New Features[\s\S]*- \*\*desktop\*\*: add automatic updates \(#143\) \(\[01234567\]\(https:\/\/github\.com\/AMDL-Web\/apple-music-downloader\/commit\/01234567\)\)/);
  assert.match(markdown, /\*\*Contributors:\*\* @Alice, @Bob, @codex/);
  assert.match(markdown, /## 简体中文[\s\S]*### 新增功能[\s\S]*\*\*贡献者：\*\* @Alice、@Bob、@codex/);
});

test('classifyCommits deduplicates multiple commits sharing the same PR number', () => {
  const classified = classifyCommits([
    { hash: '1111111111111111', author: 'Alice', email: 'Alice@users.noreply.github.com', message: 'feat(ci): speed up caches (#175)', coAuthors: [] },
    { hash: '2222222222222222', author: 'Alice', email: 'Alice@users.noreply.github.com', message: 'fix(ci): polish cache key (#175)', coAuthors: [] },
  ]);
  assert.equal(classified.categories.feat.length, 1);
  assert.equal(classified.categories.fix.length, 0);
});

test('breaking commits come first in both English and Chinese sections', () => {
  const classified = classifyCommits([
    { hash: 'a'.repeat(16), author: 'Alice', email: 'Alice@users.noreply.github.com', message: 'feat(api)!: switch errors to an envelope', coAuthors: [] },
    { hash: 'b'.repeat(16), author: 'Alice', email: 'Alice@users.noreply.github.com', message: 'fix(db): keep rows', coAuthors: [] },
  ]);
  const markdown = generateMd(classified, 'v2.0.0', null, false, null);
  const enBreaking = markdown.indexOf('### Breaking Changes');
  const enFix = markdown.indexOf('### Fixes');
  assert.ok(enBreaking >= 0 && enBreaking < enFix);
  const zhBreaking = markdown.indexOf('### 破坏性变更');
  const zhFix = markdown.indexOf('### 问题修复');
  assert.ok(zhBreaking >= 0 && zhBreaking < zhFix);
});

test('generateSkeletonMd emits a bilingual drafting template', () => {
  const classified = classifyCommits([
    { hash: 'a'.repeat(16), author: 'Alice', email: 'Alice@users.noreply.github.com', message: 'feat: add feature (#10)', coAuthors: [] },
  ]);
  const md = generateSkeletonMd(classified, 'v2.2.0-pre.1', 'v2.1.2', 'https://github.com/AMDL-Web/apple-music-downloader');
  assert.match(md, /## English/);
  assert.match(md, /## 简体中文/);
  assert.match(md, /compare\/v2\.1\.2\.\.\.v2\.2\.0-pre\.1/);
});

test('parseArgs reads the flags the release workflow passes', () => {
  assert.deepEqual(parseArgs(['--tag', 'v2.0.0', '--with-hash', '--base', 'v1.9.0', '--output-only']), {
    tagName: 'v2.0.0',
    latest: 'v1.9.0',
    withHash: true,
    withCommitizen: false,
    outputOnly: true,
    skeleton: false,
    help: false,
  });
  assert.equal(parseArgs(['--skeleton']).skeleton, true);
});

test('parseArgs rejects an unknown flag or a flag without a value', () => {
  for (const args of [['--taq', 'v2.0.0'], ['--tag'], ['-b'], ['--tag', '--with-hash'], ['v2.0.0']]) {
    assert.throws(() => parseArgs(args), UsageError, args.join(' '));
  }
});
