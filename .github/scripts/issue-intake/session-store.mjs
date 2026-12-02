// Downloads and verifies the latest trusted `intake-session-<N>` Actions
// artifact (`pi-session.jsonl` + `case-summary.json`) for multi-turn continuity
// without storing internal diagnostics in public GitHub comments.

import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';

import { githubRest, verifyTrustedSessionArtifact } from './common.mjs';

export function sessionArtifactName(issueNumber) {
  return `intake-session-${issueNumber}`;
}

export async function restoreTrustedIssueSession({
  repoFullName,
  issueNumber,
  token,
  destDir,
  defaultBranch = 'main',
  workflowPath = '.github/workflows/issue-intake.yml',
  fetchImpl = globalThis.fetch,
}) {
  const empty = { restored: false, sessionFile: null, caseSummary: null, sourceRunId: null };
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
    const runId = artifact.workflow_run.id;
    const runRes = await githubRest(`/repos/${repoFullName}/actions/runs/${runId}`, { token, fetchImpl });
    if (!runRes.ok || !runRes.json) continue;
    if (!verifyTrustedSessionArtifact(artifact, runRes.json, { defaultBranch, workflowPath })) {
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

    fs.mkdirSync(destDir, { recursive: true });
    const zipPath = path.join(destDir, 'session.zip');
    fs.writeFileSync(zipPath, Buffer.from(await zipRes.arrayBuffer()));
    try {
      execFileSync('unzip', ['-qo', zipPath, '-d', destDir], { stdio: 'ignore', timeout: 15_000 });
    } catch {
      continue;
    } finally {
      fs.rmSync(zipPath, { force: true });
    }

    const sessionFile = path.join(destDir, 'pi-session.jsonl');
    const summaryFile = path.join(destDir, 'case-summary.json');
    let caseSummary = null;
    if (fs.existsSync(summaryFile)) {
      try {
        caseSummary = JSON.parse(fs.readFileSync(summaryFile, 'utf8'));
      } catch {
        caseSummary = null;
      }
    }
    return {
      restored: fs.existsSync(sessionFile) || caseSummary !== null,
      sessionFile: fs.existsSync(sessionFile) ? sessionFile : null,
      caseSummary,
      sourceRunId: runId,
    };
  }

  return empty;
}
