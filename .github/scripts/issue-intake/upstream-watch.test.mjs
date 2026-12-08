import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import test from 'node:test';
import { fileURLToPath } from 'node:url';

import {
  BOT_LOGIN,
  IGNORE_LABELS,
  INTAKE_LABEL_SPECS,
  PROGRESS_LABELS,
  REPO_FULL_NAME,
  countBotReplies,
  hasExistingOpComment,
  renderPublicComment,
} from './common.mjs';
import { runDeterministicOutboundGate } from './outbound-guard.mjs';
import { runTriage } from './triage.mjs';
import {
  UPSTREAM_BUG_LABEL,
  UPSTREAM_FIXED_LABEL,
  UPSTREAM_TRACKING_LABEL,
  buildUpstreamOpId,
  compareSemver,
  computeItemDeadlineMs,
  computeUpstreamPayloadDigest,
  computeUpstreamSpecDigest,
  createUpstreamEvidenceTracker,
  discoverUpstreamWork,
  enforceUpstreamOutcomeAudit,
  isEligibleUpstreamTrackingIssue,
  isFormalReleaseTag,
  parseSemver,
  parseUpstreamTrackingIssue,
  publishUpstreamOutcomes,
  sanitizeUpstreamVerdict,
  selectLatestFormalRelease,
  validateSubmittedUpstreamVerdict,
  validateUpstreamDiffPath,
} from './upstream-watch.mjs';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const repoRoot = path.resolve(__dirname, '..', '..', '..');

const SAMPLE_ISSUE_BODY = [
  '### Upstream repository',
  '',
  'egoist/mygo',
  '',
  '### Confirmed affected upstream version (baseline tag)',
  '',
  'v1.0.0-beta.2',
  '',
  '### Upstream files, symbols, or links',
  '',
  '- `ui/virtual.go` (`scrollBy`, `sync`, `rowHeights.clear`)',
  '',
  '### Root cause & affected AMDL surface',
  '',
  'When `setItems` marks `v.stale = true`, `scrollBy` runs `v.sync()` which calls `v.hs.clear()` and falls back to ~26 DIP `hs.def`, causing 6-8 row jumps in AMDL #304.',
  '',
  '### Fix verification criteria',
  '',
  '`scrollBy` must no longer step `v.anchor` against cleared `hs.def` after `v.sync()`, or `sync()` preserves measured row heights.',
].join('\n');

function jsonResponse(data, status = 200) {
  return new Response(JSON.stringify(data), {
    status,
    headers: { 'content-type': 'application/json' },
  });
}

test('upstream-watch: SemVer parsing, strict formal release filtering, and beta-to-GA precedence', () => {
  assert.equal(isFormalReleaseTag('v1.0.0'), true);
  assert.equal(isFormalReleaseTag('v0.11.1'), true);
  assert.equal(isFormalReleaseTag('v1.0.0-beta.6'), false);
  assert.equal(isFormalReleaseTag('v1.0.0-rc.1'), false);
  assert.equal(isFormalReleaseTag('native-sqlitecore'), false);
  assert.equal(parseSemver('v1.0.0-beta.2')?.prerelease.join('.'), 'beta.2');

  // SemVer 2.0.0: GA > beta > older GA
  assert.ok(compareSemver('v1.0.0', 'v1.0.0-beta.6') > 0);
  assert.ok(compareSemver('v1.0.0-beta.6', 'v1.0.0-beta.2') > 0);
  assert.ok(compareSemver('v1.0.0-beta.10', 'v1.0.0-beta.2') > 0);
  assert.ok(compareSemver('v0.11.1', 'v1.0.0-beta.2') < 0);
  assert.equal(compareSemver('v1.0.0', 'v1.0.0'), 0);

  // Real egoist/mygo release list shape: beta releases marked prerelease=false + asset release
  const selectedBeforeGa = selectLatestFormalRelease([
    { tag_name: 'v1.0.0-beta.6', draft: false, prerelease: false, html_url: 'https://github.com/egoist/mygo/releases/tag/v1.0.0-beta.6' },
    { tag_name: 'v1.0.0-beta.5', draft: false, prerelease: false },
    { tag_name: 'v0.11.1', draft: false, prerelease: false, html_url: 'https://github.com/egoist/mygo/releases/tag/v0.11.1' },
    { tag_name: 'v0.11.0', draft: false, prerelease: false },
    { tag_name: 'native-sqlitecore', draft: false, prerelease: false },
    { tag_name: 'v2.0.0', draft: true, prerelease: false },
    { tag_name: 'v1.2.0', draft: false, prerelease: true },
  ]);
  assert.equal(selectedBeforeGa?.tagName, 'v0.11.1');

  // Once v1.0.0 GA is published (even if listed out of order), it wins over v0.11.1 and skips betas
  const selectedWithGa = selectLatestFormalRelease([
    { tag_name: 'v0.11.2', draft: false, prerelease: false },
    { tag_name: 'v1.0.0', draft: false, prerelease: false, html_url: 'https://github.com/egoist/mygo/releases/tag/v1.0.0' },
    { tag_name: 'v1.0.0-beta.6', draft: false, prerelease: false },
  ]);
  assert.equal(selectedWithGa?.tagName, 'v1.0.0');
});

test('upstream-watch: parses upstream_bug.yml template, rejects unsupported repos, and validates diff paths', () => {
  const tplPath = path.join(repoRoot, '.github', 'ISSUE_TEMPLATE', 'upstream_bug.yml');
  const tpl = fs.readFileSync(tplPath, 'utf8');
  assert.ok(tpl.includes('labels: ["upstream-bug", "intake: upstream-tracking"]'));
  assert.ok(tpl.includes('egoist/mygo'));

  const parsed = parseUpstreamTrackingIssue(SAMPLE_ISSUE_BODY);
  assert.equal(parsed.ok, true);
  assert.equal(parsed.spec.upstreamRepo, 'egoist/mygo');
  assert.equal(parsed.spec.baselineVersion, 'v1.0.0-beta.2');
  assert.ok(parsed.spec.upstreamRefs.includes('ui/virtual.go'));

  const unknownRepo = parseUpstreamTrackingIssue(SAMPLE_ISSUE_BODY.replace('egoist/mygo', 'evil/arbitrary-repo'));
  assert.equal(unknownRepo.ok, false);

  const badBaseline = parseUpstreamTrackingIssue(SAMPLE_ISSUE_BODY.replace('v1.0.0-beta.2', 'main'));
  assert.equal(badBaseline.ok, false);

  assert.equal(validateUpstreamDiffPath('ui/virtual.go').ok, true);
  assert.equal(validateUpstreamDiffPath('').ok, true);
  assert.equal(validateUpstreamDiffPath('../secret').ok, false);
  assert.equal(validateUpstreamDiffPath('--exec=sh').ok, false);
  assert.equal(validateUpstreamDiffPath('/etc/passwd').ok, false);
});

test('upstream-watch: normal issue-intake ignores upstream tracking issues at 0ms and opKind upstream is budget-exempt', async () => {
  assert.equal(IGNORE_LABELS.has(UPSTREAM_TRACKING_LABEL), true);
  assert.equal(IGNORE_LABELS.has(UPSTREAM_FIXED_LABEL), true);
  assert.equal(IGNORE_LABELS.has(UPSTREAM_BUG_LABEL), true);
  assert.equal(PROGRESS_LABELS.has(UPSTREAM_TRACKING_LABEL), true);
  assert.equal(PROGRESS_LABELS.has(UPSTREAM_FIXED_LABEL), true);
  assert.ok(INTAKE_LABEL_SPECS[UPSTREAM_TRACKING_LABEL]);
  assert.ok(INTAKE_LABEL_SPECS[UPSTREAM_FIXED_LABEL]);

  const fetchImpl = async (url) => {
    if (String(url).endsWith('/issues/401')) {
      return jsonResponse({
        number: 401,
        state: 'open',
        title: '[Upstream]: mygo virtual list scroll jump (#304)',
        body: SAMPLE_ISSUE_BODY,
        user: { login: 'LYJW131', id: 153256373 },
        labels: [{ name: UPSTREAM_BUG_LABEL }, { name: UPSTREAM_TRACKING_LABEL }],
      });
    }
    throw new Error(`Unexpected fetch: ${url}`);
  };

  const triageRes = await runTriage({
    issueNumber: 401,
    eventName: 'issues',
    eventPayload: { action: 'opened', sender: { login: 'LYJW131' }, issue: { number: 401 } },
    githubToken: 'tok',
    skipModel: true,
    fetchImpl,
  });
  assert.equal(triageRes.verdict, 'ignore');
  assert.equal(triageRes.shouldAnalyze, false);
  assert.equal(triageRes.shouldPublish, false);

  // opKind='upstream' does NOT consume conversational reply budget and bypasses MAX_PUBLIC_REPLIES=4
  const opId = buildUpstreamOpId({ issueNumber: 401, upstreamRepo: 'egoist/mygo', targetTag: 'v1.0.0' });
  const commentBody = renderPublicComment('### 上游版本核查：`egoist/mygo` `v1.0.0` — 尚未修复', 'upstream', opId);
  const comments = [
    { id: 1, user: { login: BOT_LOGIN }, body: commentBody },
    { id: 2, user: { login: BOT_LOGIN }, body: renderPublicComment('r1', 'reply', 'r1') },
  ];
  assert.equal(countBotReplies(comments), 1);
  assert.equal(hasExistingOpComment(comments, 'upstream', opId), true);
  assert.equal(hasExistingOpComment(comments, 'reply', opId), false);

  const gate = runDeterministicOutboundGate({
    replyMarkdown: '### 上游版本核查：`egoist/mygo` `v1.0.1` — 尚未修复',
    opKind: 'upstream',
    opId: 'abcd1234',
    existingLabels: [UPSTREAM_TRACKING_LABEL],
    botReplyCount: 10,
  });
  assert.equal(gate.passed, true);
});

test('upstream-watch: discover enforces maintainer-only gate, skips pre-GA beta releases, and deduplicates already-checked tags', async () => {
  const opV100 = buildUpstreamOpId({ issueNumber: 402, upstreamRepo: 'egoist/mygo', targetTag: 'v1.0.0' });

  const makeFetch = (releases) => async (url) => {
    const s = String(url);
    if (s.includes('/issues?state=open')) {
      return jsonResponse([
        {
          number: 401,
          state: 'open',
          title: '[Upstream]: mygo scroll jump',
          body: SAMPLE_ISSUE_BODY,
          user: { login: 'LYJW131', id: 153256373 },
          labels: [{ name: UPSTREAM_TRACKING_LABEL }],
        },
        {
          number: 402,
          state: 'open',
          title: '[Upstream]: already checked for v1.0.0',
          body: SAMPLE_ISSUE_BODY,
          user: { login: 'LYJW131', id: 153256373 },
          labels: [{ name: UPSTREAM_TRACKING_LABEL }],
        },
        {
          number: 403,
          state: 'open',
          title: '[Upstream]: external user attempt',
          body: SAMPLE_ISSUE_BODY,
          user: { login: 'random-user', id: 999999 },
          labels: [{ name: UPSTREAM_TRACKING_LABEL }],
        },
      ]);
    }
    if (s.includes('/repos/egoist/mygo/releases?')) {
      return jsonResponse(releases);
    }
    if (s.includes('/issues/401/comments')) {
      return jsonResponse([]);
    }
    if (s.includes('/issues/402/comments')) {
      return jsonResponse([
        { id: 10, user: { login: BOT_LOGIN }, body: renderPublicComment('checked v1.0.0', 'upstream', opV100) },
      ]);
    }
    throw new Error(`Unexpected fetch: ${s}`);
  };

  // Before v1.0.0 GA: only v0.11.1 (older than baseline v1.0.0-beta.2) and v1.0.0-beta.6 exist -> 0 work
  const beforeGa = await discoverUpstreamWork({
    githubToken: 'tok',
    fetchImpl: makeFetch([
      { tag_name: 'v1.0.0-beta.6', draft: false, prerelease: false },
      { tag_name: 'v0.11.1', draft: false, prerelease: false },
    ]),
  });
  assert.equal(beforeGa.items.length, 0);
  assert.ok(beforeGa.skipped.some((s) => s.issueNumber === 401 && s.reason.includes('not_newer_than_baseline')));
  assert.ok(beforeGa.skipped.some((s) => s.issueNumber === 403 && s.reason.startsWith('non_maintainer_author')));

  // After v1.0.0 GA ships: #401 queued, #402 skipped as already_checked, #403 blocked by maintainer gate
  const afterGa = await discoverUpstreamWork({
    githubToken: 'tok',
    fetchImpl: makeFetch([
      { tag_name: 'v1.0.0', draft: false, prerelease: false, html_url: 'https://github.com/egoist/mygo/releases/tag/v1.0.0' },
      { tag_name: 'v1.0.0-beta.6', draft: false, prerelease: false },
      { tag_name: 'v0.11.1', draft: false, prerelease: false },
    ]),
  });
  assert.equal(afterGa.items.length, 1);
  assert.equal(afterGa.items[0].issueNumber, 401);
  assert.equal(afterGa.items[0].targetRelease.tagName, 'v1.0.0');
  assert.ok(afterGa.skipped.some((s) => s.issueNumber === 402 && s.reason.includes('already_checked')));
  assert.ok(afterGa.skipped.some((s) => s.issueNumber === 403 && s.reason.startsWith('non_maintainer_author')));
});

test('upstream-watch: programmatic anti-hallucination gate blocks verdict=fixed without upstream file reads', () => {
  const rawFixed = {
    verdict: 'fixed',
    language: 'zh',
    summary: 'Fixed in v1.0.0',
    evidence: 'Looks fixed.',
    replyMarkdown: '### 上游版本核查：`egoist/mygo` `v1.0.0` — 已修复',
  };

  const rejected = validateSubmittedUpstreamVerdict(rawFixed, { observedUpstreamRefs: [] });
  assert.equal(rejected.ok, false);

  const downgraded = sanitizeUpstreamVerdict(rawFixed, { observedUpstreamRefs: [] });
  assert.equal(downgraded?.verdict, 'partial_or_uncertain');
  assert.equal(downgraded?.downgradedNoUpstreamRead, true);

  const accepted = validateSubmittedUpstreamVerdict(rawFixed, { observedUpstreamRefs: ['egoist/mygo:ui/virtual.go'] });
  assert.equal(accepted.ok, true);
  assert.equal(accepted.sanitized.verdict, 'fixed');
});

test('upstream-watch: publish verifies digest, keeps tracking on not_fixed, and stops tracking on fixed without closing issue', async () => {
  const opNotFixed = buildUpstreamOpId({ issueNumber: 401, upstreamRepo: 'egoist/mygo', targetTag: 'v1.0.0' });
  const opFixed = buildUpstreamOpId({ issueNumber: 402, upstreamRepo: 'egoist/mygo', targetTag: 'v1.0.1' });

  const notFixedBody = '### 上游版本核查：`egoist/mygo` `v1.0.0` — 尚未修复\n\n- `ui/virtual.go` 仍清空 `v.hs`。';
  const fixedBody = '### 上游版本核查：`egoist/mygo` `v1.0.1` — 已修复\n\n- `ui/virtual.go` 已在 `scrollBy` 前保留已测行高；自动跟踪已停止（`intake: upstream-fixed`）。';

  const auditNotFixed = await enforceUpstreamOutcomeAudit({
    candidate: { verdict: 'not_fixed', replyMarkdown: notFixedBody },
    item: {
      repo: REPO_FULL_NAME,
      issueNumber: 401,
      issueTitle: '[Upstream]: mygo scroll jump',
      issueLabels: [UPSTREAM_BUG_LABEL, UPSTREAM_TRACKING_LABEL],
      botReplyCount: 0,
      opId: opNotFixed,
      spec: parseUpstreamTrackingIssue(SAMPLE_ISSUE_BODY).spec,
      targetRelease: { tagName: 'v1.0.0' },
    },
    verifiedToolRefs: ['egoist/mygo:ui/virtual.go'],
    baseline: { defaultBranch: 'main', headSha: 'abcdef123456' },
    skipModel: true,
  });
  assert.equal(auditNotFixed.ok, true);

  const fixedDigest = computeUpstreamPayloadDigest({
    repo: REPO_FULL_NAME,
    issueNumber: 402,
    upstreamRepo: 'egoist/mygo',
    targetTag: 'v1.0.1',
    specDigest: computeUpstreamSpecDigest(parseUpstreamTrackingIssue(SAMPLE_ISSUE_BODY).spec),
    verdict: 'fixed',
    opId: opFixed,
    replyMarkdown: fixedBody,
  });

  const postedComments = [];
  const labelAdds = [];
  const labelRemoves = [];
  const issuePatches = [];

  const fetchImpl = async (url, init = {}) => {
    const s = String(url);
    const method = (init.method ?? 'GET').toUpperCase();
    if (method === 'GET' && s.endsWith('/issues/401')) {
      return jsonResponse({
        number: 401,
        state: 'open',
        body: SAMPLE_ISSUE_BODY,
        user: { login: 'LYJW131', id: 153256373 },
        labels: [{ name: UPSTREAM_BUG_LABEL }, { name: UPSTREAM_TRACKING_LABEL }],
      });
    }
    if (method === 'GET' && s.endsWith('/issues/402')) {
      return jsonResponse({
        number: 402,
        state: 'open',
        body: SAMPLE_ISSUE_BODY,
        user: { login: 'LYJW131', id: 153256373 },
        labels: [{ name: UPSTREAM_BUG_LABEL }, { name: UPSTREAM_TRACKING_LABEL }],
      });
    }
    if (method === 'GET' && s.includes('/comments')) {
      return jsonResponse([]);
    }
    if (method === 'POST' && s.includes('/comments')) {
      postedComments.push({ url: s, body: JSON.parse(init.body).body });
      return jsonResponse({ id: 500 + postedComments.length }, 201);
    }
    if (method === 'POST' && s.endsWith('/repos/AMDL-Web/apple-music-downloader/labels')) {
      return jsonResponse({}, 201);
    }
    if (method === 'POST' && s.includes('/labels')) {
      labelAdds.push({ url: s, labels: JSON.parse(init.body).labels });
      return jsonResponse([], 200);
    }
    if (method === 'DELETE' && s.includes('/labels/')) {
      labelRemoves.push(s);
      return jsonResponse({}, 200);
    }
    if (method === 'PATCH' && s.includes('/issues/')) {
      issuePatches.push(s);
      return jsonResponse({}, 200);
    }
    throw new Error(`Unexpected fetch: ${method} ${s}`);
  };

  const sampleSpecDigest = computeUpstreamSpecDigest(parseUpstreamTrackingIssue(SAMPLE_ISSUE_BODY).spec);

  const results = await publishUpstreamOutcomes({
    token: 'tok',
    runId: '123456',
    fetchImpl,
    outcomes: [
      {
        repo: REPO_FULL_NAME,
        issueNumber: 401,
        upstreamRepo: 'egoist/mygo',
        targetTag: 'v1.0.0',
        specDigest: sampleSpecDigest,
        opId: opNotFixed,
        status: 'ready',
        verdict: 'not_fixed',
        language: 'zh',
        replyMarkdown: notFixedBody,
        payloadDigest: auditNotFixed.payloadDigest,
      },
      {
        repo: REPO_FULL_NAME,
        issueNumber: 402,
        upstreamRepo: 'egoist/mygo',
        targetTag: 'v1.0.1',
        specDigest: sampleSpecDigest,
        opId: opFixed,
        status: 'ready',
        verdict: 'fixed',
        language: 'zh',
        replyMarkdown: fixedBody,
        payloadDigest: fixedDigest,
      },
      {
        repo: REPO_FULL_NAME,
        issueNumber: 402,
        upstreamRepo: 'egoist/mygo',
        targetTag: 'v1.0.1',
        specDigest: sampleSpecDigest,
        opId: opFixed,
        status: 'ready',
        verdict: 'fixed',
        language: 'zh',
        replyMarkdown: fixedBody,
        payloadDigest: 'tampered-digest',
      },
    ],
  });

  assert.equal(results[0].action, 'published_tracking_continues');
  assert.deepEqual(results[0].labels, { added: [], removed: [] });

  assert.equal(results[1].action, 'published_fixed_stopped');
  assert.deepEqual(results[1].labels.added, [UPSTREAM_FIXED_LABEL]);
  assert.deepEqual(results[1].labels.removed, [UPSTREAM_TRACKING_LABEL]);

  assert.equal(results[2].action, 'aborted_digest_mismatch');

  assert.equal(postedComments.length, 2);
  assert.ok(postedComments[0].body.includes(`<!-- intake-op:upstream:${opNotFixed} -->`));
  assert.ok(postedComments[1].body.includes(`<!-- intake-op:upstream:${opFixed} -->`));
  assert.equal(labelAdds.length, 1);
  assert.equal(labelRemoves.length, 1);
  // Must NEVER close or mutate the issue itself
  assert.equal(issuePatches.length, 0);
});

test('upstream-watch: eligibility rejects closed, paused, already-fixed, PRs, and non-maintainer issues', () => {
  const base = {
    number: 500,
    state: 'open',
    user: { login: 'LYJW131', id: 153256373 },
    labels: [{ name: UPSTREAM_TRACKING_LABEL }],
  };
  assert.equal(isEligibleUpstreamTrackingIssue(base).ok, true);
  assert.equal(isEligibleUpstreamTrackingIssue({ ...base, state: 'closed' }).ok, false);
  assert.equal(isEligibleUpstreamTrackingIssue({ ...base, pull_request: {} }).ok, false);
  assert.equal(isEligibleUpstreamTrackingIssue({ ...base, labels: [{ name: UPSTREAM_TRACKING_LABEL }, { name: 'intake: paused' }] }).ok, false);
  assert.equal(isEligibleUpstreamTrackingIssue({ ...base, labels: [{ name: UPSTREAM_TRACKING_LABEL }, { name: UPSTREAM_FIXED_LABEL }] }).ok, false);
  assert.equal(isEligibleUpstreamTrackingIssue({ ...base, user: { login: 'LYJW131', id: 1 } }).ok, false);
});

test('upstream-watch: Markdown ### subheadings inside textareas do not truncate fix_criteria or bug_summary', () => {
  const bodyWithHeadings = [
    '### Upstream repository',
    '',
    'egoist/mygo',
    '',
    '### Confirmed affected upstream version (baseline tag)',
    '',
    'v1.0.0-beta.2',
    '',
    '### Upstream files, symbols, or links',
    '',
    '- `ui/virtual.go`',
    '',
    '### Root cause & affected AMDL surface',
    '',
    '### Background',
    'Root cause detail under a level-3 heading.',
    '',
    '### Fix verification criteria',
    '',
    '### Scrolling after resize',
    'Must preserve measured row heights across sync() and resize.',
  ].join('\n');

  const parsed = parseUpstreamTrackingIssue(bodyWithHeadings);
  assert.equal(parsed.ok, true);
  assert.ok(parsed.spec.bugSummary.includes('### Background'));
  assert.ok(parsed.spec.bugSummary.includes('Root cause detail'));
  assert.ok(parsed.spec.fixCriteria.includes('### Scrolling after resize'));
  assert.ok(parsed.spec.fixCriteria.includes('preserve measured row heights'));
});

test('upstream-watch: triage bootstraps tracking labels when maintainer opens upstream template on repo without labels', async () => {
  const fetchImpl = async (url) => {
    const s = String(url);
    if (s.endsWith('/issues/410')) {
      return jsonResponse({
        number: 410,
        state: 'open',
        title: '[Upstream]: mygo scroll jump',
        body: SAMPLE_ISSUE_BODY,
        user: { login: 'LYJW131', id: 153256373 },
        labels: [],
      });
    }
    if (s.includes('/issues/410/comments')) {
      return jsonResponse([]);
    }
    throw new Error(`Unexpected fetch: ${s}`);
  };

  const triageRes = await runTriage({
    issueNumber: 410,
    eventName: 'issues',
    eventPayload: { action: 'opened', sender: { login: 'LYJW131' }, issue: { number: 410 } },
    githubToken: 'tok',
    skipModel: true,
    fetchImpl,
  });
  assert.equal(triageRes.verdict, 'upstream_tracking_bootstrap');
  assert.equal(triageRes.shouldAnalyze, false);
  assert.equal(triageRes.shouldPublish, true);
  assert.equal(triageRes.targetLabel, UPSTREAM_TRACKING_LABEL);
  assert.deepEqual(triageRes.addFlags, [UPSTREAM_BUG_LABEL]);
});

test('upstream-watch: evidence tracker ignores ls/find/log/failed reads/empty diffs and requires real upstream source evidence', () => {
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-up-ev-'));
  const amdlRoot = path.join(tmp, 'amdl');
  const upstreamRoot = path.join(tmp, 'mygo');
  fs.mkdirSync(path.join(upstreamRoot, 'ui'), { recursive: true });
  fs.mkdirSync(amdlRoot, { recursive: true });
  const virtualGo = path.join(upstreamRoot, 'ui', 'virtual.go');
  const amdlGo = path.join(amdlRoot, 'main.go');
  fs.writeFileSync(virtualGo, 'package ui\nfunc scrollBy() {}\n');
  fs.writeFileSync(amdlGo, 'package main\n');

  try {
    const tracker = createUpstreamEvidenceTracker({ upstreamRoot, amdlRoot, upstreamRepo: 'egoist/mygo' });

    // Non-qualifying calls: attempts, directory listings, AMDL reads, failed reads, commit logs, empty diffs
    tracker.recordAttempt('egoist/mygo:ls:.');
    assert.equal(tracker.recordToolResult({ toolName: 'ls', targetPath: upstreamRoot, isError: false, outputText: 'ui/' }), false);
    assert.equal(tracker.recordToolResult({ toolName: 'find', targetPath: upstreamRoot, isError: false, outputText: 'ui/virtual.go' }), false);
    assert.equal(tracker.recordToolResult({ toolName: 'read', targetPath: path.join(upstreamRoot, 'ui'), isError: false, outputText: 'dir' }), false);
    assert.equal(tracker.recordToolResult({ toolName: 'read', targetPath: path.join(upstreamRoot, 'ui', 'missing.go'), isError: true, outputText: 'ENOENT' }), false);
    assert.equal(tracker.recordToolResult({ toolName: 'read', targetPath: amdlGo, isError: false, outputText: 'package main' }), false);
    assert.equal(tracker.recordToolResult({ toolName: 'grep', targetPath: upstreamRoot, isError: false, outputText: '   ' }), false);
    assert.equal(tracker.recordUpstreamDiffResult({ mode: 'log', diffPath: 'ui/virtual.go', ok: true, outputText: 'abc123 fix scroll' }), false);
    assert.equal(tracker.recordUpstreamDiffResult({ mode: 'diff', diffPath: 'ui/virtual.go', ok: true, outputText: '' }), false);
    assert.equal(tracker.recordUpstreamDiffResult({ mode: 'diff', diffPath: 'ui/virtual.go', ok: false, outputText: 'fatal' }), false);

    assert.equal(tracker.getVerifiedUpstreamRefs().length, 0);
    const rejected = validateSubmittedUpstreamVerdict(
      {
        verdict: 'fixed',
        language: 'zh',
        summary: 'Fixed',
        evidence: 'Release notes say fixed.',
        replyMarkdown: '### 上游版本核查：`egoist/mygo` `v1.0.0` — 已修复',
      },
      { observedUpstreamRefs: tracker.getVerifiedUpstreamRefs() },
    );
    assert.equal(rejected.ok, false);

    // Qualifying call: successful read of a real upstream source file
    assert.equal(tracker.recordToolResult({ toolName: 'read', targetPath: virtualGo, isError: false, outputText: 'package ui' }), true);
    assert.deepEqual(tracker.getVerifiedUpstreamRefs(), ['egoist/mygo:ui/virtual.go']);

    // Qualifying call: non-empty upstream diff
    assert.equal(tracker.recordUpstreamDiffResult({ mode: 'diff', diffPath: 'ui/virtual.go', ok: true, outputText: '+func keepHeights() {}' }), true);
    assert.ok(tracker.getVerifiedUpstreamRefs().includes('upstream_git_diff:ui/virtual.go'));
  } finally {
    fs.rmSync(tmp, { recursive: true, force: true });
  }
});

test('upstream-watch: publish aborts stale edited spec and reconciles fixed-label retries without reposting comment', async () => {
  const origSpec = parseUpstreamTrackingIssue(SAMPLE_ISSUE_BODY).spec;
  const origSpecDigest = computeUpstreamSpecDigest(origSpec);
  const opFixed = buildUpstreamOpId({ issueNumber: 420, upstreamRepo: 'egoist/mygo', targetTag: 'v1.0.1' });
  const fixedBody = '### 上游版本核查：`egoist/mygo` `v1.0.1` — 已修复\n\n- `ui/virtual.go` 已修复。';
  const digest = computeUpstreamPayloadDigest({
    repo: REPO_FULL_NAME,
    issueNumber: 420,
    upstreamRepo: 'egoist/mygo',
    targetTag: 'v1.0.1',
    specDigest: origSpecDigest,
    verdict: 'fixed',
    opId: opFixed,
    replyMarkdown: fixedBody,
  });

  // 1. Maintainer edited fix_criteria during analysis -> stale abort, zero comments/labels written
  let writeCount = 0;
  const staleRes = await publishUpstreamOutcomes({
    token: 'tok',
    outcomes: [{
      repo: REPO_FULL_NAME,
      issueNumber: 420,
      upstreamRepo: 'egoist/mygo',
      targetTag: 'v1.0.1',
      specDigest: origSpecDigest,
      opId: opFixed,
      status: 'ready',
      verdict: 'fixed',
      language: 'zh',
      replyMarkdown: fixedBody,
      payloadDigest: digest,
    }],
    fetchImpl: async (url, init = {}) => {
      const method = (init.method ?? 'GET').toUpperCase();
      if (method !== 'GET') writeCount += 1;
      if (String(url).endsWith('/issues/420')) {
        return jsonResponse({
          number: 420,
          state: 'open',
          body: SAMPLE_ISSUE_BODY.replace('preserves measured row heights.', 'preserves measured row heights AND handles window resize.'),
          user: { login: 'LYJW131', id: 153256373 },
          labels: [{ name: UPSTREAM_BUG_LABEL }, { name: UPSTREAM_TRACKING_LABEL }],
        });
      }
      throw new Error(`Unexpected fetch: ${method} ${url}`);
    },
  });
  assert.equal(staleRes[0].action, 'aborted_stale_spec');
  assert.equal(staleRes[0].reasonCode, 'STALE_TRACKING_SPEC');
  assert.equal(writeCount, 0);

  // 2. Partial failure recovery: fixed comment already posted on prior attempt,
  //    both tracking & fixed labels present (removal failed earlier) -> finishes label cleanup without reposting!
  let commentPosts = 0;
  const removedUrls = [];
  const retryRes = await publishUpstreamOutcomes({
    token: 'tok',
    outcomes: [{
      repo: REPO_FULL_NAME,
      issueNumber: 420,
      upstreamRepo: 'egoist/mygo',
      targetTag: 'v1.0.1',
      specDigest: origSpecDigest,
      opId: opFixed,
      status: 'ready',
      verdict: 'fixed',
      language: 'zh',
      replyMarkdown: fixedBody,
      payloadDigest: digest,
    }],
    fetchImpl: async (url, init = {}) => {
      const s = String(url);
      const method = (init.method ?? 'GET').toUpperCase();
      if (method === 'GET' && s.endsWith('/issues/420')) {
        return jsonResponse({
          number: 420,
          state: 'open',
          body: SAMPLE_ISSUE_BODY,
          user: { login: 'LYJW131', id: 153256373 },
          labels: [{ name: UPSTREAM_BUG_LABEL }, { name: UPSTREAM_TRACKING_LABEL }, { name: UPSTREAM_FIXED_LABEL }],
        });
      }
      if (method === 'GET' && s.includes('/comments')) {
        return jsonResponse([
          { id: 901, user: { login: BOT_LOGIN }, body: renderPublicComment(fixedBody, 'upstream', opFixed) },
        ]);
      }
      if (method === 'POST' && s.includes('/comments')) {
        commentPosts += 1;
        return jsonResponse({ id: 902 }, 201);
      }
      if (method === 'DELETE' && s.includes('/labels/')) {
        removedUrls.push(s);
        return jsonResponse({}, 200);
      }
      throw new Error(`Unexpected fetch: ${method} ${s}`);
    },
  });
  assert.equal(retryRes[0].action, 'published_fixed_stopped');
  assert.equal(retryRes[0].alreadyExists, true);
  assert.equal(commentPosts, 0);
  assert.deepEqual(retryRes[0].labels.removed, [UPSTREAM_TRACKING_LABEL]);
  assert.equal(removedUrls.length, 1);
});

test('upstream-watch: computeItemDeadlineMs caps items within shared batch deadline and defers when budget runs low', () => {
  const now = 1_000_000;
  const batchDeadline = now + 18 * 60_000;
  // Ample budget -> capped at 6 min
  assert.equal(computeItemDeadlineMs({ nowMs: now, batchDeadlineMs: batchDeadline }), now + 6 * 60_000);
  // 4 min left with 90s reserve -> 2.5 min item budget
  assert.equal(computeItemDeadlineMs({ nowMs: batchDeadline - 4 * 60_000, batchDeadlineMs: batchDeadline }), batchDeadline - 90_000);
  // 2 min left with 90s reserve (30s < 90s min) -> defers cleanly (null)
  assert.equal(computeItemDeadlineMs({ nowMs: batchDeadline - 2 * 60_000, batchDeadlineMs: batchDeadline }), null);
});
