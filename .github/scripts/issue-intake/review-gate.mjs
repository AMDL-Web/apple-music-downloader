import fs from 'node:fs';
import { pathToFileURL } from 'node:url';

import { evaluateUiEvidence } from '../pr-ui-evidence.mjs';
import {
  GITHUB_RETRY_BASE_DELAY_MS,
  GITHUB_RETRY_MAX_ATTEMPTS,
  GITHUB_RETRY_MAX_DELAY_MS,
  isRetryableHttpStatus,
  parseRetryAfterMs,
} from './common.mjs';

export const AUTO_PR_LABEL = 'intake: auto-pr';
export const AUTO_PR_BRANCH_PREFIX = 'intake/';
export const AUTO_PR_BOT_LOGIN = 'lyjw131[bot]';
export const PR_POLICY_STATUS_CONTEXT = 'pr-policy';
export const MAX_STATUS_DESCRIPTION_CHARS = 138;

const ALLOWED_MAINTAINER_ASSOCIATIONS = new Set(['OWNER', 'MEMBER', 'COLLABORATOR']);
const ALLOWED_WRITE_PERMISSIONS = new Set(['admin', 'maintain', 'write']);

function isTrustedPostApprovalCommit(commit, approverPermissions = {}) {
  if (!commit || typeof commit !== 'object') return false;
  const authorLogin = String(commit?.author?.login || '');
  const authorLoginLower = authorLogin.toLowerCase();
  const authorType = String(commit?.author?.type || '');
  const committerLoginLower = String(commit?.committer?.login || '').toLowerCase();
  const verified = Boolean(commit?.commit?.verification?.verified);

  // Verified bot commits minted by GitHub App API (`lyjw131[bot]` signed by GitHub web-flow)
  if (
    authorLoginLower === AUTO_PR_BOT_LOGIN.toLowerCase() &&
    verified &&
    (committerLoginLower === 'web-flow' || committerLoginLower === AUTO_PR_BOT_LOGIN.toLowerCase())
  ) {
    return true;
  }

  // Follow-up commits authored by a human maintainer with write/maintain/admin permission
  // Must be cryptographically verified by GitHub (GPG/SSH/web-flow) to prevent git email spoofing.
  if (
    authorType === 'User' &&
    authorLoginLower &&
    verified &&
    (committerLoginLower === '' ||
      committerLoginLower === authorLoginLower ||
      committerLoginLower === 'web-flow')
  ) {
    const perm = approverPermissions[authorLogin] ?? approverPermissions[authorLoginLower];
    if (perm !== undefined && ALLOWED_WRITE_PERMISSIONS.has(String(perm).toLowerCase())) {
      return true;
    }
  }

  return false;
}

function canCarryOverApproval(approvedCommitId, headSha, commits, approverPermissions) {
  if (!approvedCommitId || !headSha) return false;
  if (approvedCommitId === headSha) return true;
  if (!Array.isArray(commits) || commits.length === 0) return false;

  const latestSha = String(commits[commits.length - 1]?.sha || '');
  if (latestSha !== headSha) return false;

  const approvedIdx = commits.findIndex((c) => String(c?.sha || '') === approvedCommitId);
  if (approvedIdx < 0) return false;

  const followUpCommits = commits.slice(approvedIdx + 1);
  if (followUpCommits.length === 0) return true;
  return followUpCommits.every((commit) => isTrustedPostApprovalCommit(commit, approverPermissions));
}

export function isAutoIntakePr(pr) {
  const headRef = String(pr?.head?.ref || '');
  const authorLogin = String(pr?.user?.login || '').toLowerCase();
  const labels = Array.isArray(pr?.labels)
    ? pr.labels.map((l) => String(typeof l === 'string' ? l : l?.name || '').toLowerCase())
    : [];
  if (labels.includes(AUTO_PR_LABEL.toLowerCase())) {
    return true;
  }
  const headRepo = String(pr?.head?.repo?.full_name || '').toLowerCase();
  const baseRepo = String(pr?.base?.repo?.full_name || '').toLowerCase();
  if (headRepo && baseRepo && headRepo !== baseRepo) {
    return false;
  }
  return (
    headRef.startsWith(AUTO_PR_BRANCH_PREFIX) ||
    authorLogin === AUTO_PR_BOT_LOGIN.toLowerCase()
  );
}

export function evaluateReviewGate({
  pr,
  reviews = [],
  commits = [],
  expectedHeadSha = '',
  approverPermissions = {},
}) {
  const labels = Array.isArray(pr?.labels)
    ? pr.labels.map((l) => String(typeof l === 'string' ? l : l?.name || '').toLowerCase())
    : [];

  if (labels.includes('do-not-merge')) {
    return {
      ok: false,
      reasonCode: 'DO_NOT_MERGE_LABEL',
      message: 'This PR carries the do-not-merge label. Remove the label before merging.',
      approvers: [],
    };
  }

  if (!isAutoIntakePr(pr)) {
    return {
      ok: true,
      reasonCode: 'STANDARD_PR_PASS',
      message: 'Standard PR without do-not-merge label.',
      approvers: [],
    };
  }

  const headSha = String(expectedHeadSha || pr?.head?.sha || '').trim();
  if (!headSha) {
    return {
      ok: false,
      reasonCode: 'MISSING_HEAD_SHA',
      message: 'Cannot verify review gate without pull request head SHA.',
      approvers: [],
    };
  }

  if (pr?.head?.sha && expectedHeadSha && pr.head.sha !== expectedHeadSha) {
    return {
      ok: false,
      reasonCode: 'HEAD_SHA_MOVED',
      message: `PR head moved to ${pr.head.sha.slice(0, 12)} (evaluated ${expectedHeadSha.slice(0, 12)}); wait for the latest commit check.`,
      approvers: [],
    };
  }

  if (Boolean(pr?.draft)) {
    return {
      ok: false,
      reasonCode: 'AUTO_PR_DRAFT',
      message: 'Auto-opened intake/bot PR is still Draft. Finish review, mark Ready for Review, and approve before merging.',
      approvers: [],
    };
  }

  const prAuthorLower = String(pr?.user?.login || '').toLowerCase();
  const sortedReviews = [...reviews].sort((a, b) => {
    const tA = Date.parse(a?.submitted_at || '') || 0;
    const tB = Date.parse(b?.submitted_at || '') || 0;
    if (tA !== tB) return tA - tB;
    return Number(a?.id || 0) - Number(b?.id || 0);
  });

  /** @type {Map<string, { login: string, state: string, commitId: string }>} */
  const latestByMaintainer = new Map();

  for (const review of sortedReviews) {
    const user = review?.user;
    if (!user || user.type !== 'User') continue;
    const login = String(user.login || '');
    const loginLower = login.toLowerCase();
    if (!login || loginLower === prAuthorLower) continue;

    const assoc = String(review?.author_association || '').toUpperCase();
    if (!ALLOWED_MAINTAINER_ASSOCIATIONS.has(assoc)) continue;

    const perm = approverPermissions[login] ?? approverPermissions[loginLower];
    if (perm !== undefined && !ALLOWED_WRITE_PERMISSIONS.has(String(perm).toLowerCase())) {
      continue;
    }

    const state = String(review?.state || '').toUpperCase();
    if (state === 'APPROVED' || state === 'CHANGES_REQUESTED' || state === 'DISMISSED') {
      latestByMaintainer.set(loginLower, {
        login,
        state,
        commitId: String(review?.commit_id || ''),
      });
    }
  }

  const changesRequested = [];
  const currentApprovers = [];
  const staleApprovers = [];

  for (const entry of latestByMaintainer.values()) {
    if (entry.state === 'CHANGES_REQUESTED') {
      changesRequested.push(entry.login);
    } else if (entry.state === 'APPROVED') {
      if (canCarryOverApproval(entry.commitId, headSha, commits, approverPermissions)) {
        currentApprovers.push(entry.login);
      } else {
        staleApprovers.push(entry.login);
      }
    }
  }

  if (changesRequested.length > 0) {
    return {
      ok: false,
      reasonCode: 'AUTO_PR_CHANGES_REQUESTED',
      message: `Auto-opened intake/bot PR has unresolved CHANGES_REQUESTED from maintainer(s): ${changesRequested.join(', ')}.`,
      approvers: currentApprovers,
    };
  }

  if (currentApprovers.length < 1) {
    if (staleApprovers.length > 0) {
      return {
        ok: false,
        reasonCode: 'AUTO_PR_STALE_APPROVAL',
        message: `Auto-opened intake/bot PR approval(s) from ${staleApprovers.join(', ')} could not carry over to head commit ${headSha.slice(0, 12)} (history rewritten or untrusted follow-up commit). A human maintainer must re-approve the latest commit.`,
        approvers: [],
      };
    }
    return {
      ok: false,
      reasonCode: 'AUTO_PR_REVIEW_REQUIRED',
      message: `Auto-opened intake/bot PR requires at least 1 human maintainer APPROVED review before merging (head ${headSha.slice(0, 12)}).`,
      approvers: [],
    };
  }

  return {
    ok: true,
    reasonCode: 'AUTO_PR_APPROVED',
    message: `Auto-opened intake/bot PR approved for ${headSha.slice(0, 12)} by human maintainer(s): ${currentApprovers.join(', ')}.`,
    approvers: currentApprovers,
  };
}

export function formatStatusDescription(text) {
  const clean = String(text || '').replace(/\s+/g, ' ').trim();
  if (clean.length <= MAX_STATUS_DESCRIPTION_CHARS) {
    return clean;
  }
  return `${clean.slice(0, MAX_STATUS_DESCRIPTION_CHARS - 1)}…`;
}

export function combinePrPolicyResults(reviewResult, uiResult) {
  const ok = Boolean(reviewResult?.ok) && Boolean(uiResult?.ok);
  let rawDescription;
  if (!reviewResult?.ok && !uiResult?.ok) {
    rawDescription = `${reviewResult?.reasonCode || 'POLICY_BLOCKED'} + UI_EVIDENCE_MISSING`;
  } else if (!reviewResult?.ok) {
    rawDescription = `${reviewResult?.reasonCode || 'POLICY_BLOCKED'}: ${reviewResult?.message || 'Blocked'}`;
  } else if (!uiResult?.ok) {
    rawDescription = `UI_EVIDENCE_REQUIRED: ${uiResult?.message || 'Missing visual evidence in PR description'}`;
  } else {
    rawDescription = `PR policy passed (${reviewResult.reasonCode}, UI: ${uiResult.status})`;
  }
  const summary = [
    `### Merge & Review Gate: ${reviewResult?.ok ? '✅ Passed' : '❌ Blocked'} (\`${reviewResult?.reasonCode || 'UNKNOWN'}\`)`,
    String(reviewResult?.message || ''),
    '',
    `### UI Visual Evidence: ${uiResult?.ok ? '✅ Passed' : '❌ Blocked'} (\`${uiResult?.status || 'unknown'}\`)`,
    String(uiResult?.message || ''),
  ].join('\n');
  return {
    ok,
    description: formatStatusDescription(rawDescription),
    summary,
  };
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

export async function ghApi(
  url,
  {
    method = 'GET',
    token,
    body = undefined,
    maxAttempts = GITHUB_RETRY_MAX_ATTEMPTS,
    baseRetryDelayMs = GITHUB_RETRY_BASE_DELAY_MS,
    maxRetryDelayMs = GITHUB_RETRY_MAX_DELAY_MS,
    timeoutMs = 30_000,
    fetchImpl = globalThis.fetch,
    sleepImpl = sleep,
  } = {},
) {
  const attempts = Math.max(1, Number(maxAttempts) || GITHUB_RETRY_MAX_ATTEMPTS);

  for (let attempt = 1; attempt <= attempts; attempt += 1) {
    try {
      const headers = {
        Authorization: `Bearer ${token}`,
        Accept: 'application/vnd.github+json',
        'X-GitHub-Api-Version': '2022-11-28',
        'User-Agent': 'amdl-review-gate/2.1',
      };
      if (body !== undefined) {
        headers['Content-Type'] = 'application/json; charset=utf-8';
      }
      const res = await fetchImpl(url, {
        method,
        redirect: 'error',
        signal: AbortSignal.timeout(timeoutMs),
        headers,
        ...(body !== undefined ? { body: JSON.stringify(body) } : {}),
      });
      const retryAfter = res.headers?.get?.('retry-after') ?? null;
      const text = await res.text();
      if (!res.ok && attempt < attempts && isRetryableHttpStatus(res.status, retryAfter)) {
        const retryAfterMs = parseRetryAfterMs(retryAfter, maxRetryDelayMs);
        const backoffMs = Math.min(maxRetryDelayMs, baseRetryDelayMs * 2 ** (attempt - 1));
        await sleepImpl(retryAfterMs ?? backoffMs);
        continue;
      }
      let data = null;
      try {
        data = text ? JSON.parse(text) : null;
      } catch {
        data = { raw: text };
      }
      return { status: res.status, ok: res.ok, data };
    } catch (err) {
      if (attempt < attempts) {
        const backoffMs = Math.min(maxRetryDelayMs, baseRetryDelayMs * 2 ** (attempt - 1));
        await sleepImpl(backoffMs);
        continue;
      }
      throw err;
    }
  }
  throw new Error(`ghApi exhausted attempts for ${method} ${url}`);
}

export async function publishPrPolicyStatus({
  repo,
  headSha,
  token,
  state,
  description,
  targetUrl = undefined,
  context = PR_POLICY_STATUS_CONTEXT,
  fetchImpl = globalThis.fetch,
  sleepImpl = sleep,
}) {
  if (!['pending', 'success', 'failure', 'error'].includes(state)) {
    throw new Error(`Invalid commit status state: ${state}`);
  }
  const payload = {
    state,
    context,
    description: formatStatusDescription(description),
    ...(targetUrl ? { target_url: targetUrl } : {}),
  };
  const postRes = await ghApi(
    `https://api.github.com/repos/${repo}/statuses/${encodeURIComponent(headSha)}`,
    {
      method: 'POST',
      token,
      body: payload,
      fetchImpl,
      sleepImpl,
    },
  );
  if (!postRes.ok) {
    throw new Error(`Failed to POST ${context} status (${state}) for ${headSha.slice(0, 12)} (HTTP ${postRes.status}).`);
  }
  return {
    id: postRes.data?.id ?? null,
    state,
    context,
    description: payload.description,
  };
}

async function listAllReviews(repo, prNumber, token) {
  const all = [];
  for (let page = 1; page <= 10; page += 1) {
    const res = await ghApi(
      `https://api.github.com/repos/${repo}/pulls/${prNumber}/reviews?per_page=100&page=${page}`,
      { token },
    );
    if (!res.ok) {
      throw new Error(`Failed to fetch PR #${prNumber} reviews (HTTP ${res.status}).`);
    }
    const items = Array.isArray(res.data) ? res.data : [];
    all.push(...items);
    if (items.length < 100) break;
  }
  return all;
}

async function listAllCommits(repo, prNumber, token) {
  const all = [];
  for (let page = 1; page <= 10; page += 1) {
    const res = await ghApi(
      `https://api.github.com/repos/${repo}/pulls/${prNumber}/commits?per_page=100&page=${page}`,
      { token },
    );
    if (!res.ok) {
      throw new Error(`Failed to fetch PR #${prNumber} commits (HTTP ${res.status}).`);
    }
    const items = Array.isArray(res.data) ? res.data : [];
    all.push(...items);
    if (items.length < 100) break;
  }
  return all;
}

async function listAllPrFiles(repo, prNumber, token) {
  const files = [];
  for (let page = 1; page <= 30; page += 1) {
    const res = await ghApi(
      `https://api.github.com/repos/${repo}/pulls/${prNumber}/files?per_page=100&page=${page}`,
      { token },
    );
    if (!res.ok) {
      throw new Error(`Failed to fetch PR #${prNumber} files (HTTP ${res.status}).`);
    }
    const items = Array.isArray(res.data) ? res.data : [];
    if (items.length === 0) break;
    for (const item of items) {
      if (item && typeof item.filename === 'string') {
        files.push(item.filename);
      }
    }
    if (items.length < 100) break;
  }
  return files;
}

function resolveEventPrNumber(eventPath) {
  const envPr = Number(process.env.PR_NUMBER || '');
  if (Number.isInteger(envPr) && envPr > 0) {
    return envPr;
  }
  if (!eventPath) return 0;
  const event = JSON.parse(fs.readFileSync(eventPath, 'utf8'));
  const n = Number(event?.pull_request?.number || event?.inputs?.pr_number || 0);
  return Number.isInteger(n) && n > 0 ? n : 0;
}

function resolveRunTargetUrl() {
  const server = (process.env.GITHUB_SERVER_URL || '').replace(/\/+$/, '');
  const repo = process.env.GITHUB_REPOSITORY || '';
  const runId = process.env.GITHUB_RUN_ID || '';
  return server && repo && runId ? `${server}/${repo}/actions/runs/${runId}` : undefined;
}

async function evaluateOpenPrDetails(repo, prNumber, pr, liveHeadSha, token) {
  let reviews = [];
  let commits = [];
  const approverPermissions = {};
  if (isAutoIntakePr(pr)) {
    reviews = await listAllReviews(repo, prNumber, token);
    commits = await listAllCommits(repo, prNumber, token);
    const candidateLogins = new Set(
      reviews
        .filter((r) => r?.user?.type === 'User' && ALLOWED_MAINTAINER_ASSOCIATIONS.has(String(r?.author_association || '').toUpperCase()))
        .map((r) => String(r.user.login || ''))
        .filter(Boolean),
    );
    for (const commit of commits) {
      if (commit?.author?.type === 'User' && commit?.author?.login) {
        candidateLogins.add(String(commit.author.login));
      }
    }
    for (const login of candidateLogins) {
      const permRes = await ghApi(
        `https://api.github.com/repos/${repo}/collaborators/${encodeURIComponent(login)}/permission`,
        { token },
      );
      if (permRes.ok && permRes.data?.permission) {
        approverPermissions[login] = String(permRes.data.permission);
      }
    }
  }

  const files = await listAllPrFiles(repo, prNumber, token);
  const reviewResult = evaluateReviewGate({
    pr,
    reviews,
    commits,
    expectedHeadSha: liveHeadSha,
    approverPermissions,
  });
  const uiResult = evaluateUiEvidence({
    files,
    body: pr?.body ?? '',
    draft: Boolean(pr?.draft),
  });
  return { reviewResult, uiResult };
}

async function fetchLivePr(repo, prNumber, token) {
  const prRes = await ghApi(`https://api.github.com/repos/${repo}/pulls/${prNumber}`, { token });
  if (!prRes.ok || !prRes.data) {
    throw new Error(`Failed to fetch PR #${prNumber} (HTTP ${prRes.status}).`);
  }
  const pr = prRes.data;
  const liveHeadSha = String(pr?.head?.sha || '').trim();
  return { pr, liveHeadSha };
}

async function runCheckCli() {
  const repo = process.env.GITHUB_REPOSITORY || '';
  const token = process.env.GITHUB_TOKEN || '';
  const eventPath = process.env.GITHUB_EVENT_PATH || '';
  if (!repo || !token) {
    throw new Error('Missing GITHUB_REPOSITORY or GITHUB_TOKEN.');
  }
  const prNumber = resolveEventPrNumber(eventPath);
  if (!prNumber) {
    throw new Error('Invalid pull_request.number in event payload or PR_NUMBER.');
  }
  const { pr, liveHeadSha } = await fetchLivePr(repo, prNumber, token);
  const { reviewResult } = await evaluateOpenPrDetails(repo, prNumber, pr, liveHeadSha, token);
  console.log(`[review-gate] pr=#${prNumber} code=${reviewResult.reasonCode} ok=${reviewResult.ok} message=${reviewResult.message}`);
  if (!reviewResult.ok) {
    console.log(`::error::${reviewResult.message}`);
    process.exit(1);
  }
}

export async function executePublishFlow({
  repo,
  prNumber,
  token,
  targetUrl = undefined,
  summaryPath = '',
  fetchImpl = globalThis.fetch,
  sleepImpl = sleep,
}) {
  // Fetch live PR metadata FIRST so knownHeadSha is captured before any secondary API call
  // (reviews/commits/files). Any downstream failure overwrites stale green status with `error`!
  const prRes = await ghApi(`https://api.github.com/repos/${repo}/pulls/${prNumber}`, {
    token,
    fetchImpl,
    sleepImpl,
  });
  if (!prRes.ok || !prRes.data) {
    throw new Error(`Failed to fetch PR #${prNumber} (HTTP ${prRes.status}).`);
  }
  const pr = prRes.data;
  if (String(pr?.state || '').toLowerCase() !== 'open') {
    console.log(`[pr-policy] PR #${prNumber} is ${pr?.state || 'closed'}; skipping status update.`);
    return { skipped: true, reason: 'pr_not_open' };
  }
  const knownHeadSha = String(pr?.head?.sha || '').trim();
  if (!/^[0-9a-f]{40}$/i.test(knownHeadSha)) {
    throw new Error(`Invalid live PR head SHA on PR #${prNumber}: ${knownHeadSha}`);
  }

  try {
    let reviews = [];
    let commits = [];
    const approverPermissions = {};
    if (isAutoIntakePr(pr)) {
      const revRes = await ghApi(
        `https://api.github.com/repos/${repo}/pulls/${prNumber}/reviews?per_page=100&page=1`,
        { token, fetchImpl, sleepImpl },
      );
      if (!revRes.ok) throw new Error(`Failed to fetch PR #${prNumber} reviews (HTTP ${revRes.status}).`);
      reviews = Array.isArray(revRes.data) ? revRes.data : [];
      if (reviews.length === 100 && fetchImpl === globalThis.fetch) {
        reviews = await listAllReviews(repo, prNumber, token);
      }

      const comRes = await ghApi(
        `https://api.github.com/repos/${repo}/pulls/${prNumber}/commits?per_page=100&page=1`,
        { token, fetchImpl, sleepImpl },
      );
      if (!comRes.ok) throw new Error(`Failed to fetch PR #${prNumber} commits (HTTP ${comRes.status}).`);
      commits = Array.isArray(comRes.data) ? comRes.data : [];
      if (commits.length === 100 && fetchImpl === globalThis.fetch) {
        commits = await listAllCommits(repo, prNumber, token);
      }

      const candidateLogins = new Set(
        reviews
          .filter((r) => r?.user?.type === 'User' && ALLOWED_MAINTAINER_ASSOCIATIONS.has(String(r?.author_association || '').toUpperCase()))
          .map((r) => String(r.user.login || ''))
          .filter(Boolean),
      );
      for (const commit of commits) {
        if (commit?.author?.type === 'User' && commit?.author?.login) {
          candidateLogins.add(String(commit.author.login));
        }
      }
      for (const login of candidateLogins) {
        const permRes = await ghApi(
          `https://api.github.com/repos/${repo}/collaborators/${encodeURIComponent(login)}/permission`,
          { token, fetchImpl, sleepImpl },
        );
        if (permRes.ok && permRes.data?.permission) {
          approverPermissions[login] = String(permRes.data.permission);
        }
      }
    }

    const files = [];
    for (let page = 1; page <= 30; page += 1) {
      const fRes = await ghApi(
        `https://api.github.com/repos/${repo}/pulls/${prNumber}/files?per_page=100&page=${page}`,
        { token, fetchImpl, sleepImpl },
      );
      if (!fRes.ok) throw new Error(`Failed to fetch PR #${prNumber} files (HTTP ${fRes.status}).`);
      const batch = Array.isArray(fRes.data) ? fRes.data : [];
      for (const item of batch) {
        if (item && typeof item.filename === 'string') files.push(item.filename);
      }
      if (batch.length < 100) break;
    }

    // Re-confirm PR head SHA did not move mid-evaluation before writing status on knownHeadSha
    const confirmRes = await ghApi(`https://api.github.com/repos/${repo}/pulls/${prNumber}`, {
      token,
      fetchImpl,
      sleepImpl,
    });
    const confirmSha = String(confirmRes.data?.head?.sha || knownHeadSha).trim();
    if (confirmRes.ok && confirmSha && confirmSha !== knownHeadSha) {
      console.log(
        `[pr-policy] PR #${prNumber} head moved (${knownHeadSha.slice(0, 12)} -> ${confirmSha.slice(0, 12)}); deferring to synchronize run.`,
      );
      return { skipped: true, reason: 'head_sha_moved' };
    }

    const reviewResult = evaluateReviewGate({
      pr,
      reviews,
      commits,
      expectedHeadSha: knownHeadSha,
      approverPermissions,
    });
    const uiResult = evaluateUiEvidence({
      files,
      body: pr?.body ?? '',
      draft: Boolean(pr?.draft),
    });
    const combined = combinePrPolicyResults(reviewResult, uiResult);
    if (summaryPath) {
      fs.appendFileSync(summaryPath, `${combined.summary}\n`, 'utf8');
    }
    const pub = await publishPrPolicyStatus({
      repo,
      headSha: knownHeadSha,
      token,
      state: combined.ok ? 'success' : 'failure',
      description: combined.description,
      targetUrl,
      fetchImpl,
      sleepImpl,
    });
    console.log(
      `[pr-policy] pr=#${prNumber} sha=${knownHeadSha.slice(0, 12)} state=${pub.state} review=${reviewResult.reasonCode} ui=${uiResult.status}`,
    );
    return { skipped: false, ...pub, reviewReason: reviewResult.reasonCode, uiStatus: uiResult.status };
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err);
    try {
      await publishPrPolicyStatus({
        repo,
        headSha: knownHeadSha,
        token,
        state: 'error',
        description: `PR_POLICY_EVALUATION_ERROR: ${msg}`,
        targetUrl,
        fetchImpl,
        sleepImpl,
      });
    } catch (innerErr) {
      console.error(
        `[pr-policy] fallback error status post failed: ${innerErr instanceof Error ? innerErr.message : String(innerErr)}`,
      );
    }
    throw err;
  }
}

async function runPublishCli() {
  const repo = process.env.GITHUB_REPOSITORY || '';
  const token = process.env.GITHUB_TOKEN || '';
  const eventPath = process.env.GITHUB_EVENT_PATH || '';
  if (!repo || !token) {
    throw new Error('Missing GITHUB_REPOSITORY or GITHUB_TOKEN.');
  }
  const prNumber = resolveEventPrNumber(eventPath);
  if (!prNumber) {
    throw new Error('Invalid pull_request.number in event payload or PR_NUMBER.');
  }
  await executePublishFlow({
    repo,
    prNumber,
    token,
    targetUrl: resolveRunTargetUrl(),
    summaryPath: process.env.GITHUB_STEP_SUMMARY || '',
  });
}

const isMain = process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href;
if (isMain) {
  const mode = process.argv[2] || 'publish';
  const runner = mode === 'check' ? runCheckCli : runPublishCli;
  runner().catch((err) => {
    console.error(`[review-gate] ${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  });
}
