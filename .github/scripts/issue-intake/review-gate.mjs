import fs from 'node:fs';
import { pathToFileURL } from 'node:url';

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

const ALLOWED_MAINTAINER_ASSOCIATIONS = new Set(['OWNER', 'MEMBER', 'COLLABORATOR']);
const ALLOWED_WRITE_PERMISSIONS = new Set(['admin', 'maintain', 'write']);

export function isAutoIntakePr(pr) {
  const headRef = String(pr?.head?.ref || '');
  const authorLogin = String(pr?.user?.login || '').toLowerCase();
  const labels = Array.isArray(pr?.labels)
    ? pr.labels.map((l) => String(typeof l === 'string' ? l : l?.name || '').toLowerCase())
    : [];
  return (
    headRef.startsWith(AUTO_PR_BRANCH_PREFIX) ||
    authorLogin === AUTO_PR_BOT_LOGIN.toLowerCase() ||
    labels.includes(AUTO_PR_LABEL.toLowerCase())
  );
}

export function evaluateReviewGate({ pr, reviews = [], expectedHeadSha = '', approverPermissions = {} }) {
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
      if (entry.commitId === headSha) {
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
        message: `Auto-opened intake/bot PR approval(s) from ${staleApprovers.join(', ')} are stale for head commit ${headSha.slice(0, 12)}. A human maintainer must re-approve the latest commit.`,
        approvers: [],
      };
    }
    return {
      ok: false,
      reasonCode: 'AUTO_PR_REVIEW_REQUIRED',
      message: `Auto-opened intake/bot PR requires at least 1 human maintainer APPROVED review on head commit ${headSha.slice(0, 12)} before merging.`,
      approvers: [],
    };
  }

  return {
    ok: true,
    reasonCode: 'AUTO_PR_APPROVED',
    message: `Auto-opened intake/bot PR approved on ${headSha.slice(0, 12)} by human maintainer(s): ${currentApprovers.join(', ')}.`,
    approvers: currentApprovers,
  };
}

export async function ghApi(
  url,
  {
    method = 'GET',
    token,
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
      const res = await fetchImpl(url, {
        method,
        redirect: 'error',
        signal: AbortSignal.timeout(timeoutMs),
        headers: {
          Authorization: `Bearer ${token}`,
          Accept: 'application/vnd.github+json',
          'X-GitHub-Api-Version': '2022-11-28',
          'User-Agent': 'amdl-review-gate/1.0',
        },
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

async function runCheckCli() {
  const repo = process.env.GITHUB_REPOSITORY || '';
  const token = process.env.GITHUB_TOKEN || '';
  const eventPath = process.env.GITHUB_EVENT_PATH || '';
  if (!repo || !token || !eventPath) {
    throw new Error('Missing GITHUB_REPOSITORY, GITHUB_TOKEN, or GITHUB_EVENT_PATH.');
  }
  const event = JSON.parse(fs.readFileSync(eventPath, 'utf8'));
  const eventPr = event?.pull_request;
  const prNumber = Number(eventPr?.number);
  const expectedHeadSha = String(eventPr?.head?.sha || '');
  if (!Number.isInteger(prNumber) || prNumber <= 0) {
    throw new Error('Invalid pull_request.number in event payload.');
  }

  const prRes = await ghApi(`https://api.github.com/repos/${repo}/pulls/${prNumber}`, { token });
  if (!prRes.ok || !prRes.data) {
    throw new Error(`Failed to fetch PR #${prNumber} (HTTP ${prRes.status}).`);
  }
  const pr = prRes.data;

  let reviews = [];
  const approverPermissions = {};
  if (isAutoIntakePr(pr)) {
    reviews = await listAllReviews(repo, prNumber, token);
    const candidateLogins = new Set(
      reviews
        .filter((r) => r?.user?.type === 'User' && ALLOWED_MAINTAINER_ASSOCIATIONS.has(String(r?.author_association || '').toUpperCase()))
        .map((r) => String(r.user.login || ''))
        .filter(Boolean),
    );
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

  const result = evaluateReviewGate({ pr, reviews, expectedHeadSha, approverPermissions });
  console.log(`[review-gate] pr=#${prNumber} code=${result.reasonCode} ok=${result.ok} message=${result.message}`);
  if (!result.ok) {
    console.log(`::error::${result.message}`);
    process.exit(1);
  }
}

function sleep(ms) {
  return new Promise((resolve) => setTimeout(resolve, ms));
}

async function runSyncCli() {
  const repo = process.env.GITHUB_REPOSITORY || '';
  const token = process.env.GITHUB_TOKEN || '';
  const eventPath = process.env.GITHUB_EVENT_PATH || '';
  if (!repo || !token || !eventPath) {
    throw new Error('Missing GITHUB_REPOSITORY, GITHUB_TOKEN, or GITHUB_EVENT_PATH.');
  }
  const event = JSON.parse(fs.readFileSync(eventPath, 'utf8'));
  const pr = event?.pull_request;
  if (!pr || !isAutoIntakePr(pr)) {
    console.log('[review-gate-sync] Not an auto-intake/bot PR; skipping rerun.');
    return;
  }

  const headSha = String(pr?.head?.sha || '');
  if (!headSha) {
    console.log('[review-gate-sync] Missing pull_request.head.sha; skipping.');
    return;
  }

  for (let attempt = 1; attempt <= 9; attempt += 1) {
    const runsRes = await ghApi(
      `https://api.github.com/repos/${repo}/actions/workflows/do-not-merge.yml/runs?head_sha=${encodeURIComponent(headSha)}&event=pull_request&per_page=5`,
      { token },
    );
    if (!runsRes.ok) {
      throw new Error(`Failed to list do-not-merge runs for ${headSha} (HTTP ${runsRes.status}).`);
    }
    const runs = Array.isArray(runsRes.data?.workflow_runs) ? runsRes.data.workflow_runs : [];
    const latest = runs[0];
    if (!latest) {
      console.log(`[review-gate-sync] No do-not-merge run found for ${headSha.slice(0, 12)} (attempt ${attempt}).`);
      if (attempt < 9) {
        await sleep(5000);
        continue;
      }
      return;
    }

    if (latest.status === 'completed') {
      const rerun = await ghApi(
        `https://api.github.com/repos/${repo}/actions/runs/${latest.id}/rerun`,
        { method: 'POST', token },
      );
      if (!rerun.ok) {
        throw new Error(`Failed to rerun do-not-merge run ${latest.id} (HTTP ${rerun.status}).`);
      }
      console.log(`[review-gate-sync] Triggered rerun of do-not-merge run ${latest.id} for PR #${pr.number} (${headSha.slice(0, 12)}).`);
      return;
    }

    console.log(`[review-gate-sync] Run ${latest.id} is ${latest.status}; waiting 5s before rerun check (attempt ${attempt}/9).`);
    await sleep(5000);
  }
}

const isMain = process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href;
if (isMain) {
  const mode = process.argv[2] || 'check';
  const runner = mode === 'sync' ? runSyncCli : runCheckCli;
  runner().catch((err) => {
    console.error(`[review-gate] ${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  });
}
