// Downloads and strictly verifies the latest trusted `intake-session-<N>`
// Actions artifact (`case-summary.json` ONLY — no raw Pi session or transcript
// logs are uploaded or restored in public repositories).

import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';

import {
  REPO_FULL_NAME,
  cleanText,
  cut,
  detectMaliciousAttackComment,
  detectSecrets,
  githubRest,
  verifyTrustedSessionArtifact,
} from './common.mjs';

const MAX_ARTIFACT_ZIP_BYTES = 256 * 1024;
const ALLOWED_ARCHIVE_ENTRIES = new Set(['case-summary.json']);

export function sessionArtifactName(issueNumber) {
  return `intake-session-${issueNumber}`;
}

export function validateCaseSummarySchema(raw, expectedRepo, expectedIssueNumber) {
  if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
  if (raw.version !== 1) return null;
  if (String(raw.repo ?? '').toLowerCase() !== String(expectedRepo).toLowerCase()) return null;
  if (Number(raw.issueNumber) !== Number(expectedIssueNumber)) return null;

  const turnCount = Number(raw.turnCount);
  const lastProcessedCommentId = Number(raw.lastProcessedCommentId);
  if (!Number.isInteger(turnCount) || turnCount < 0 || turnCount > 100) return null;
  if (!Number.isInteger(lastProcessedCommentId) || lastProcessedCommentId < 0) return null;

  const rawReproCalls = raw.reproCallsUsed === undefined ? 0 : Number(raw.reproCallsUsed);
  const reproCallsUsed = Number.isInteger(rawReproCalls) && rawReproCalls >= 0 && rawReproCalls <= 100
    ? rawReproCalls
    : 0;

  const rawSummary = typeof raw.summary === 'string' ? cut(cleanText(raw.summary).trim(), 400) : '';
  const safeSummary =
    rawSummary &&
    (detectMaliciousAttackComment(rawSummary, { stripBlockquotes: false }).length > 0 || detectSecrets(rawSummary).length > 0)
      ? ''
      : rawSummary;

  return {
    version: 1,
    repo: expectedRepo,
    issueNumber: Number(expectedIssueNumber),
    turnCount,
    lastProcessedCommentId,
    reproCallsUsed,
    lastHeadSha: typeof raw.lastHeadSha === 'string' && /^[0-9a-f]{7,40}$/i.test(raw.lastHeadSha) ? raw.lastHeadSha : null,
    latestReleaseTag: typeof raw.latestReleaseTag === 'string' && /^v[0-9A-Za-z._-]{1,40}$/.test(raw.latestReleaseTag) ? raw.latestReleaseTag : null,
    amcoreVersion: typeof raw.amcoreVersion === 'string' && /^v[0-9A-Za-z._-]{1,40}$/.test(raw.amcoreVersion) ? raw.amcoreVersion : null,
    summary: safeSummary,
    lastOutcomeKind: ['reply', 'handoff', 'needs_human'].includes(raw.lastOutcomeKind) ? raw.lastOutcomeKind : 'needs_human',
    updatedAt: typeof raw.updatedAt === 'string' ? cut(raw.updatedAt, 40) : '',
  };
}

export function inspectArchiveEntries(zipPath) {
  const listOut = execFileSync('unzip', ['-Z1', zipPath], { encoding: 'utf8', timeout: 10_000 });
  const entries = listOut.split('\n').map((s) => s.trim()).filter(Boolean);
  if (entries.length === 0 || entries.length > 2) return { ok: false, reason: 'unexpected_entry_count' };
  for (const entry of entries) {
    if (entry.includes('..') || entry.startsWith('/') || !ALLOWED_ARCHIVE_ENTRIES.has(entry)) {
      return { ok: false, reason: `disallowed_entry:${entry}` };
    }
  }
  // Reject symlinks in zip metadata (`unzip -Z` mode starts with 'l')
  const metaOut = execFileSync('unzip', ['-Z', zipPath], { encoding: 'utf8', timeout: 10_000 });
  for (const line of metaOut.split('\n')) {
    if (/^l[rwx-]{9}\s/.test(line.trim())) {
      return { ok: false, reason: 'symlink_entry_rejected' };
    }
  }
  return { ok: true, entries };
}

export async function restoreTrustedIssueSession({
  repoFullName = REPO_FULL_NAME,
  issueNumber,
  token,
  destDir,
  defaultBranch = 'main',
  workflowPath = '.github/workflows/issue-intake.yml',
  fetchImpl = globalThis.fetch,
}) {
  const empty = { restored: false, caseSummary: null, sourceRunId: null };
  if (!token) return empty;

  const artifactName = sessionArtifactName(issueNumber);
  const listRes = await githubRest(
    `/repos/${repoFullName}/actions/artifacts?name=${encodeURIComponent(artifactName)}&per_page=10`,
    { token, fetchImpl },
  );
  if (!listRes.ok || !Array.isArray(listRes.json?.artifacts)) {
    return empty;
  }

  for (const artifact of listRes.json.artifacts) {
    if (artifact.expired || !artifact.workflow_run?.id) continue;
    if (typeof artifact.size_in_bytes === 'number' && artifact.size_in_bytes > MAX_ARTIFACT_ZIP_BYTES) continue;

    const runId = artifact.workflow_run.id;
    const runRes = await githubRest(`/repos/${repoFullName}/actions/runs/${runId}`, { token, fetchImpl });
    if (!runRes.ok || !runRes.json) continue;
    if (!verifyTrustedSessionArtifact(artifact, runRes.json, { repoFullName, defaultBranch, workflowPath })) {
      continue;
    }

    const zipRes = await fetchImpl(artifact.archive_download_url, {
      headers: {
        accept: 'application/vnd.github+json',
        authorization: `Bearer ${token}`,
        'x-github-api-version': '2022-11-28',
        'user-agent': 'amdl-issue-intake',
      },
      redirect: 'follow',
      signal: AbortSignal.timeout(30_000),
    });
    if (!zipRes.ok) continue;

    const buf = Buffer.from(await zipRes.arrayBuffer());
    if (buf.length > MAX_ARTIFACT_ZIP_BYTES) continue;

    fs.mkdirSync(destDir, { recursive: true });
    const zipPath = path.join(destDir, 'session.zip');
    fs.writeFileSync(zipPath, buf);
    try {
      const check = inspectArchiveEntries(zipPath);
      if (!check.ok) continue;
      execFileSync('unzip', ['-qo', zipPath, 'case-summary.json', '-d', destDir], { stdio: 'ignore', timeout: 15_000 });
    } catch {
      continue;
    } finally {
      fs.rmSync(zipPath, { force: true });
    }

    const summaryFile = path.join(destDir, 'case-summary.json');
    if (!fs.existsSync(summaryFile)) continue;
    const stat = fs.lstatSync(summaryFile);
    if (stat.isSymbolicLink() || stat.size > 32 * 1024) continue;

    try {
      const parsed = JSON.parse(fs.readFileSync(summaryFile, 'utf8'));
      const validated = validateCaseSummarySchema(parsed, repoFullName, issueNumber);
      if (!validated) continue;
      return { restored: true, caseSummary: validated, sourceRunId: runId };
    } catch {
      continue;
    }
  }

  return empty;
}
