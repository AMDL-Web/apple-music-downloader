import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import { classifyCommits } from './generate-changelog.js';
import {
  assertMonotonicReleaseVersion,
  checkReleaseNotesPolicy,
  parseAllowedActors,
  parseReleaseSubject,
  parseTrailers,
  resolveAutoRelease,
} from './auto-release.mjs';

const SHA = '1'.repeat(40);
const withNotes = (entries) => (filePath) => entries[filePath] ?? null;
const readNormalizedUtf8 = (url) => readFileSync(url, 'utf8').replace(/\r\n/g, '\n');

test('parseReleaseSubject strictly matches stable, RC, and squash PR suffix only', () => {
  assert.deepEqual(parseReleaseSubject('release: v2.6.7'), { version: 'v2.6.7', prNumber: null });
  assert.deepEqual(parseReleaseSubject('release: v2.6.7-rc.1'), { version: 'v2.6.7-rc.1', prNumber: null });
  assert.deepEqual(parseReleaseSubject('release: v2.6.7 (#605)'), { version: 'v2.6.7', prNumber: 605 });
  assert.deepEqual(parseReleaseSubject('release: v2.6.7-rc.2 (#608)\n\nbody'), { version: 'v2.6.7-rc.2', prNumber: 608 });

  for (const bad of [
    'docs(release): add curated bilingual release notes for v2.6.6',
    'Release: v2.6.7',
    'release: 2.6.7',
    'release: v2.6.7 extra words',
    'feat: release: v2.6.7',
    'release: v2.6',
    '',
  ]) {
    assert.equal(parseReleaseSubject(bad), null, `expected non-match for: ${bad}`);
  }
});

test('parseTrailers supports all five overrides, ignores fenced code & HTML comments, and rejects invalid values', () => {
  const body = [
    '<!-- Release-Draft: true -->',
    '<!<!---->-- Release-Docker: true -->',
    '```',
    'Release-Docker: false',
    'Release-Base: v0.0.1',
    '```',
    '~~~md',
    'Release-Gates: false',
    '~~~',
    '- `Release-Draft: true` is an inline mention, not a trailer',
    'Release-Base: v2.6.5',
    'Release-Docker: false',
    'Release-Full-Matrix: true',
    'Release-Gates: false',
    'Release-Draft: true',
    '<!-- unclosed comment',
    'Release-Draft: false',
    'Signed-off-by: Yangjunwei Liang <153256373+LYJW131@users.noreply.github.com>',
  ].join('\n');

  assert.deepEqual(parseTrailers(body), {
    base_tag: 'v2.6.5',
    publish_docker: 'false',
    full_desktop_matrix: 'true',
    run_gates: 'false',
    draft: true,
  });

  assert.throws(() => parseTrailers('Release-Draft: yes'), /Invalid Release-Draft/);
  assert.throws(() => parseTrailers('Release-Base: 2.6.5'), /Invalid Release-Base/);
  assert.throws(() => parseTrailers('Release-Docker: skip'), /Invalid Release-Docker/);
  assert.throws(() => parseTrailers('Release-Full-Matrix: full'), /Invalid Release-Full-Matrix/);
  assert.throws(() => parseTrailers('Release-Gates: skip'), /Invalid Release-Gates/);
});

const sampleStructuredNotes = (ver = 'v2.6.7', level = 'standard') => `---
level: ${level}
summary:
  en: Routine maintenance release.
  zh-Hans: 常规维护更新。
---
# ${ver}

## English

### Fixes

- Minor fix.

---

## 简体中文

### 问题修复

- 小修复。
`;

test('checkReleaseNotesPolicy requires structured frontmatter for stable and forbids non-empty notes for RC', () => {
  const stableNotes = withNotes({ '.github/release-notes/v2.6.7.md': sampleStructuredNotes('v2.6.7') });
  assert.doesNotThrow(() => checkReleaseNotesPolicy({ version: 'v2.6.7', readNotes: stableNotes }));
  assert.doesNotThrow(() =>
    checkReleaseNotesPolicy({ version: 'v2.6.7', notesDir: '.github\\release-notes', readNotes: stableNotes })
  );
  assert.throws(
    () => checkReleaseNotesPolicy({ version: 'v2.6.7', readNotes: withNotes({ '.github/release-notes/v2.6.7.md': '## English\nHi\n' }) }),
    /YAML frontmatter/
  );
  assert.throws(
    () =>
      checkReleaseNotesPolicy({
        version: 'v2.6.7',
        readNotes: withNotes({ '.github/release-notes/v2.6.7.md': sampleStructuredNotes('v2.6.7', 'breaking') }),
      }),
    /Breaking Changes/
  );
  assert.throws(
    () =>
      checkReleaseNotesPolicy({
        version: 'v2.6.7',
        readNotes: withNotes({
          '.github/release-notes/v2.6.7.md': sampleStructuredNotes('v2.6.7').replace('### Fixes', '### Random Theme'),
        }),
      }),
    /disallowed section heading/i
  );
  assert.throws(() => checkReleaseNotesPolicy({ version: 'v2.6.7', readNotes: withNotes({}) }), /requires non-empty/);
  assert.throws(
    () => checkReleaseNotesPolicy({ version: 'v2.6.7', readNotes: withNotes({ '.github/release-notes/v2.6.7.md': '   \n' }) }),
    /requires non-empty/
  );

  assert.doesNotThrow(() => checkReleaseNotesPolicy({ version: 'v2.6.7-rc.1', readNotes: withNotes({}) }));
  assert.throws(
    () => checkReleaseNotesPolicy({ version: 'v2.6.7-rc.1', readNotes: withNotes({ '.github/release-notes/v2.6.7-rc.1.md': 'curated' }) }),
    /forbids non-empty/
  );
});

test('direct release commits trigger stable and RC releases and ignore normal pushes', () => {
  assert.equal(
    resolveAutoRelease({
      sha: SHA,
      headCommitMessage: 'docs(release): add curated bilingual release notes for v2.6.7',
      actor: 'LYJW131',
    }).shouldRelease,
    false
  );

  const rc = resolveAutoRelease({
    sha: SHA,
    headCommitMessage: 'release: v2.6.7-rc.1\n\nRelease-Docker: false\nRelease-Gates: false\n',
    actor: 'lyjw131',
    fetchPullsForCommit: () => [],
    readNotes: withNotes({}),
  });
  assert.deepEqual(rc, {
    shouldRelease: true,
    version: 'v2.6.7-rc.1',
    prerelease: true,
    base_tag: '',
    run_gates: 'false',
    publish_docker: 'false',
    full_desktop_matrix: 'auto',
    draft: false,
    force_full_ci: false,
    source: 'commit',
    prNumber: null,
  });

  const defaultRc = resolveAutoRelease({
    sha: SHA,
    headCommitMessage: 'release: v2.6.7-rc.2',
    actor: 'LYJW131',
    fetchPullsForCommit: () => [],
    readNotes: withNotes({}),
  });
  assert.equal(defaultRc.force_full_ci, true);
});

test('squash-merged and merge-commit Release PRs merge trailers with commit precedence', () => {
  const pr = {
    number: 610,
    title: 'release: v2.6.7',
    body: 'Release-Draft: true\nRelease-Base: v2.6.5\n',
    merged_at: '2026-12-21T02:00:00Z',
    merge_commit_sha: SHA,
    merged_by: { login: 'LYJW131' },
  };
  const notes = withNotes({ '.github/release-notes/v2.6.7.md': sampleStructuredNotes('v2.6.7') });

  const squashed = resolveAutoRelease({
    sha: SHA,
    headCommitMessage: 'release: v2.6.7 (#610)\n\nRelease-Draft: false\n',
    actor: 'LYJW131',
    fetchPull: (n) => (n === 610 ? pr : null),
    readNotes: notes,
  });
  assert.equal(squashed.shouldRelease, true);
  assert.equal(squashed.version, 'v2.6.7');
  assert.equal(squashed.draft, false); // commit trailer overrides PR body
  assert.equal(squashed.base_tag, 'v2.6.5'); // inherited from PR body
  assert.equal(squashed.prNumber, 610);

  const merged = resolveAutoRelease({
    sha: SHA,
    headCommitMessage: 'Merge pull request #610 from AMDL-Web/release/v2.6.7\n\nrelease: v2.6.7',
    actor: 'LYJW131',
    fetchPull: (n) => (n === 610 ? pr : null),
    readNotes: notes,
  });
  assert.equal(merged.shouldRelease, true);
  assert.equal(merged.source, 'pull_request');
  assert.equal(merged.draft, true);
  assert.equal(merged.base_tag, 'v2.6.5');

  const normalMerge = resolveAutoRelease({
    sha: SHA,
    headCommitMessage: 'Merge pull request #611 from AMDL-Web/fix/foo\n\nfix: something',
    actor: 'LYJW131',
    fetchPull: () => ({ ...pr, number: 611, title: 'fix: something' }),
    readNotes: notes,
  });
  assert.equal(normalMerge.shouldRelease, false);
});

test('enforces maintainer whitelist, duplicate tag rejection, and forced push ignore', () => {
  const notes = withNotes({ '.github/release-notes/v2.6.7.md': sampleStructuredNotes('v2.6.7') });
  assert.deepEqual([...parseAllowedActors('')], ['lyjw131']);
  assert.deepEqual([...parseAllowedActors('LYJW131, alice')], ['lyjw131', 'alice']);

  assert.throws(
    () =>
      resolveAutoRelease({
        sha: SHA,
        headCommitMessage: 'release: v2.6.7',
        actor: 'lyjw131[bot]',
        readNotes: notes,
      }),
    /Unauthorized auto-release trigger/
  );

  assert.throws(
    () =>
      resolveAutoRelease({
        sha: SHA,
        headCommitMessage: 'Merge pull request #610 from AMDL-Web/release/v2.6.7',
        actor: 'LYJW131',
        fetchPull: () => ({
          number: 610,
          title: 'release: v2.6.7',
          body: '',
          merged_at: '2026-12-21T02:00:00Z',
          merge_commit_sha: SHA,
          merged_by: { login: 'other-user' },
        }),
        readNotes: notes,
      }),
    /merged_by "other-user"/
  );

  assert.throws(
    () =>
      resolveAutoRelease({
        sha: SHA,
        headCommitMessage: 'release: v2.6.7',
        actor: 'LYJW131',
        tagExists: () => true,
        readNotes: notes,
      }),
    /already exists/
  );

  assert.equal(
    resolveAutoRelease({
      sha: SHA,
      headCommitMessage: 'release: v2.6.7',
      actor: 'LYJW131',
      forced: true,
      readNotes: notes,
    }).shouldRelease,
    false
  );
});

test('assertMonotonicReleaseVersion blocks older, duplicate, and non-RC prerelease versions', () => {
  const existing = ['v2.8.0', 'v2.8.1-rc.1', 'v2.8.1', 'v2.8.2-rc.1'];

  assert.deepEqual(assertMonotonicReleaseVersion('v2.8.2-rc.2', existing), {
    version: 'v2.8.2-rc.2',
    highestExisting: 'v2.8.2-rc.1',
  });
  assert.deepEqual(assertMonotonicReleaseVersion('v2.8.2', existing), {
    version: 'v2.8.2',
    highestExisting: 'v2.8.2-rc.1',
  });
  assert.deepEqual(assertMonotonicReleaseVersion('v2.9.0-rc.1', existing), {
    version: 'v2.9.0-rc.1',
    highestExisting: 'v2.8.2-rc.1',
  });

  // Lower or duplicate versions are rejected (prevents e.g. v2.8.1-rc.2 after v2.8.1 / v2.8.2-rc.1).
  for (const bad of ['v2.8.1-rc.2', 'v2.8.1', 'v2.8.2-rc.1', 'v2.8.0']) {
    assert.throws(() => assertMonotonicReleaseVersion(bad, existing), /strictly greater/);
  }

  // Non-RC prereleases (which can sort below vX.Y.Z-main.<N>) and leading zeros are rejected.
  for (const bad of ['v2.8.3-alpha.1', 'v2.8.3-beta.1', 'v2.8.2-rc.02', 'v2.8.2-main.805.g12345678']) {
    assert.throws(() => assertMonotonicReleaseVersion(bad, existing), /Invalid release version/);
  }

  assert.throws(
    () =>
      resolveAutoRelease({
        sha: SHA,
        headCommitMessage: 'release: v2.8.1-rc.2',
        actor: 'LYJW131',
        listTags: () => existing,
        readNotes: withNotes({}),
      }),
    /strictly greater than the highest existing release tag v2\.8\.2-rc\.1/
  );
});

test('auto-release trigger commits are excluded from generated changelogs', () => {
  const { categories } = classifyCommits([
    { hash: 'a'.repeat(40), author: 'LYJW131', email: '153256373+LYJW131@users.noreply.github.com', message: 'release: v2.6.7-rc.1', trailers: '', body: '', coAuthors: [] },
    { hash: 'b'.repeat(40), author: 'LYJW131', email: '153256373+LYJW131@users.noreply.github.com', message: 'release: v2.6.7 (#610)', trailers: '', body: '', coAuthors: [] },
    { hash: 'c'.repeat(40), author: 'LYJW131', email: '153256373+LYJW131@users.noreply.github.com', message: 'fix(player): handle stalled probe', trailers: '', body: '', coAuthors: [] },
  ]);
  assert.equal(categories.fix.length, 1);
  assert.equal(categories.maintenance.length, 0);
});

test('main.yml, ci.yml, and release.yml keep the unified main pipeline contracts in sync', () => {
  const mainYml = readNormalizedUtf8(new URL('../workflows/main.yml', import.meta.url));
  const ciYml = readNormalizedUtf8(new URL('../workflows/ci.yml', import.meta.url));
  const releaseYml = readNormalizedUtf8(new URL('../workflows/release.yml', import.meta.url));

  const publisher = readNormalizedUtf8(new URL('../workflows/publish-release.yml', import.meta.url));
  const demo = readNormalizedUtf8(new URL('../workflows/publish-web.yml', import.meta.url));
  const desktop = readNormalizedUtf8(new URL('../workflows/publish-desktop.yml', import.meta.url));
  assert.match(mainYml, /uses:\s*\.\/\.github\/workflows\/ci\.yml/);
  assert.match(mainYml, /uses:\s*\.\/\.github\/workflows\/publish-release\.yml/);
  assert.doesNotMatch(mainYml, /secrets:\s*inherit/, 'main.yml must not use secrets: inherit');
  assert.doesNotMatch(mainYml, /^\s+contents:\s*write\b/m, 'main.yml must not grant contents: write');
  assert.match(demo, /group:\s*amdl-web-demo-r2/);
  assert.match(mainYml, /name:\s*github-pages/);
  assert.match(demo, /context:\s*"Web Demo \/ demo\.amdl\.dev"/);
  assert.match(mainYml, /context:\s*"Pages \/ amdl\.dev"/);
  for (const perm of ['contents: read', 'actions: write', 'packages: write', 'deployments: write', 'statuses: write']) {
    assert.ok(mainYml.includes(perm), `main.yml missing caller permission: ${perm}`);
  }

  assert.doesNotMatch(ciYml, /^\s*push:\s*$/m, 'ci.yml should not duplicate push: main now orchestrated by main.yml');
  assert.match(ciYml, /^\s*force_full:/m, 'ci.yml must expose workflow_call input force_full');

  assert.match(mainYml, /^\s*workflow_call:/m);
  assert.match(releaseYml, /^\s*workflow_dispatch:/m);
  assert.match(releaseYml, /uses: \.\/\.github\/workflows\/main\.yml/);
  assert.doesNotMatch(releaseYml + mainYml, /parallel_ci|PARALLEL_CI/);
  assert.doesNotMatch(releaseYml, /runs-on:|secrets:\s*inherit/);
  assert.match(publisher, /context:\s*"Release \/ GitHub Release"/);
  assert.match(publisher, /needs\.publish\.result == 'success' && inputs\.draft != 'true'/);
  assert.match(publisher, /inputs\.signed_updates && !\(inputs\.prerelease == 'true' && inputs\.run_gates == 'false'\)/);
  for (const body of [publisher, desktop, demo]) {
    assert.match(body, /queue: max/);
    assert.doesNotMatch(body, /^\s+contents:\s*write\b|secrets:\s*inherit/m);
  }
  assert.match(desktop, /group: amdl-desktop-main-r2/);
  assert.match(desktop, /pattern: main-desktop-\*/);
  assert.match(mainYml, /force_full: .*needs\.plan\.outputs\.desktop_main == 'true'/);
  const publishMain = mainYml.slice(mainYml.indexOf('\n  publish_main:\n'), mainYml.indexOf('\n  web_demo_build:\n'));
  assert.match(publishMain, /needs\.desktop_main\.result == 'success'/);
  assert.match(publishMain, /needs\.ci\.outputs\.full_passed == 'true' && needs\.ci\.outputs\.passed_sha == github\.sha/);
  assert.match(publishMain, /uses: .*publish-desktop\.yml/);

  // Build and packaging jobs run in parallel with CI after plan, while every
  // external publish remains gated on CI succeeding.
  const webBuildIdx = mainYml.indexOf('\n  web_demo_build:\n');
  const webPublishIdx = mainYml.indexOf('\n  web_demo:\n');
  const pagesBuildIdx = mainYml.indexOf('\n  pages_build:\n');
  const pagesDeployIdx = mainYml.indexOf('\n  pages_deploy:\n');
  const releaseIdx = mainYml.indexOf('\n  release:\n');
  assert.ok(webBuildIdx > 0 && webPublishIdx > webBuildIdx && pagesBuildIdx > webPublishIdx && pagesDeployIdx > pagesBuildIdx && releaseIdx > pagesDeployIdx);

  const webBuildBlock = mainYml.slice(webBuildIdx, webPublishIdx);
  const webPublishBlock = mainYml.slice(webPublishIdx, pagesBuildIdx);
  const pagesBuildBlock = mainYml.slice(pagesBuildIdx, pagesDeployIdx);
  const pagesDeployBlock = mainYml.slice(pagesDeployIdx, releaseIdx);
  const releaseBlock = mainYml.slice(releaseIdx);

  assert.match(webBuildBlock, /needs:\s*\[plan\]/);
  const webBuildGoStep = webBuildBlock.match(/uses:\s*\.\/\.github\/actions\/go[\s\S]*?(?=\n\s+- name:|$)/)?.[0] ?? '';
  assert.ok(webBuildGoStep, 'web_demo_build must use ./.github/actions/go');
  assert.match(
    webBuildGoStep,
    /^\s+save:\s*'false'\s*$/m,
    "web_demo_build must pass save: 'false' to ./.github/actions/go so it does not claim the daily dist cache key"
  );
  assert.match(webPublishBlock, /needs:\s*\[plan,\s*ci,\s*web_demo_build\]/);
  assert.match(webPublishBlock, /needs\.ci\.result == 'success'/);
  assert.match(pagesBuildBlock, /needs:\s*\[plan\]/);
  assert.match(pagesDeployBlock, /needs:\s*\[ci,\s*pages_build\]/);
  assert.match(pagesDeployBlock, /needs\.ci\.result == 'success'/);
  assert.match(releaseBlock, /needs:\s*\[prepare, reuse, ci, binaries, desktop\]/);
  assert.match(releaseBlock, /needs\.ci\.outputs\.full_passed == 'true'/);
  assert.match(releaseBlock, /needs\.ci\.outputs\.passed_sha == github\.sha/);
  assert.match(releaseBlock, /needs\.reuse\.outputs\.run_gates == 'false'/);
  assert.match(ciYml, /uses: .*actions\/release-files/);
});
