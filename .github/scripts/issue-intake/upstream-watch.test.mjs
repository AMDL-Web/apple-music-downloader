import assert from 'node:assert/strict';
import fs from 'node:fs';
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
  computeUpstreamPayloadDigest,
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
      spec: { upstreamRepo: 'egoist/mygo', baselineVersion: 'v1.0.0-beta.2', bugSummary: 'scroll jump', fixCriteria: 'keep heights' },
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
        user: { login: 'LYJW131', id: 153256373 },
        labels: [{ name: UPSTREAM_BUG_LABEL }, { name: UPSTREAM_TRACKING_LABEL }],
      });
    }
    if (method === 'GET' && s.endsWith('/issues/402')) {
      return jsonResponse({
        number: 402,
        state: 'open',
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
