#!/usr/bin/env node
// Shared hardware-GPU visual verification fingerprinting, local stamp storage,
// GitHub Commit Status publishing ("GPU Visual Gate"), pull-request cloud gate
// verification, and main-branch squash-merge status carry-over.
//
// CLI modes:
//   node .github/scripts/gpu-visual-gate.mjs --publish [sha]
//   node .github/scripts/gpu-visual-gate.mjs --verify-pr
//   node .github/scripts/gpu-visual-gate.mjs --carry-over-main
import { execFileSync, spawnSync } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import { existsSync, lstatSync, readFileSync, renameSync, writeFileSync } from 'node:fs';
import path from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

import { parseAllowedActors } from './auto-release.mjs';

export const GPU_VISUAL_STATUS_CONTEXT = 'GPU Visual Gate';
export const UI_GPU_STAMP_FILENAME = 'amdl-ui-visual-stamps.json';
export const DEFAULT_AMDL_REPO = 'AMDL-Web/apple-music-downloader';

// Paths whose visual rendering, pixel probes, golden stills, motion curves, or
// spatial banding checks require hardware GPU execution locally (skipped on
// headless cloud runners via AMDL_SKIP_GPU_TESTS=1).
export const UI_GPU_STAMP_PATTERNS = [
  /^apps\/desktop\/internal\/(ui|golden|widgets|motion|artwork|testkit)\//,
  /^apps\/desktop\/internal\/app\/(?:preview[^/]*|gpu_motion_test)\.go$/,
  /^apps\/desktop\/locales\//,
  /^apps\/desktop\/internal\/mode\//,
  /^internal\/(themes|demo|fontpack)\//,
];

export function isUiGpuStampFile(file) {
  const rel = String(file || '').trim().replaceAll('\\', '/').replace(/^\.\//, '');
  if (!rel || rel.endsWith('.md')) return false;
  if (rel.startsWith('internal/') && rel.endsWith('_test.go')) {
    return false;
  }
  return UI_GPU_STAMP_PATTERNS.some((re) => re.test(rel));
}

export function gitBlobSha1(buf) {
  return createHash('sha1')
    .update(`blob ${buf.length}\0`)
    .update(buf)
    .digest('hex');
}

export function computeUiGpuFingerprintFromEntries(entries) {
  const sorted = [...entries].sort((a, b) => (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));
  const h = createHash('sha256');
  for (const { path: rel, blobSha } of sorted) {
    h.update(`${rel}\0${blobSha}\n`);
  }
  return h.digest('hex');
}

export function shortUiTree(fingerprint) {
  return String(fingerprint || '').trim().toLowerCase().slice(0, 16);
}

export function computeWorkingTreeUiGpuFingerprint(cwd = process.cwd()) {
  let raw = '';
  try {
    raw = execFileSync('git', ['ls-files', '-z', '--cached', '--others', '--exclude-standard'], {
      cwd,
      encoding: 'utf8',
      maxBuffer: 16 * 1024 * 1024,
      stdio: ['ignore', 'pipe', 'ignore'],
    });
  } catch {
    return null;
  }
  const files = raw.split('\0').filter((f) => isUiGpuStampFile(f));
  const entries = [];
  for (const rel of files) {
    const abs = path.join(cwd, rel);
    if (!existsSync(abs)) continue;
    try {
      const st = lstatSync(abs);
      if (!st.isFile()) continue;
      entries.push({ path: rel, blobSha: gitBlobSha1(readFileSync(abs)) });
    } catch {
      return null;
    }
  }
  return computeUiGpuFingerprintFromEntries(entries);
}

export function computeCommitUiGpuFingerprint(commitSha = 'HEAD', cwd = process.cwd()) {
  let raw = '';
  try {
    raw = execFileSync('git', ['ls-tree', '-r', '-z', commitSha], {
      cwd,
      encoding: 'utf8',
      maxBuffer: 16 * 1024 * 1024,
      stdio: ['ignore', 'pipe', 'ignore'],
    });
  } catch {
    return null;
  }
  const entries = [];
  for (const rec of raw.split('\0')) {
    if (!rec) continue;
    const tab = rec.indexOf('\t');
    if (tab === -1) continue;
    const meta = rec.slice(0, tab).split(' ');
    const rel = rec.slice(tab + 1);
    if (meta[1] === 'blob' && isUiGpuStampFile(rel)) {
      entries.push({ path: rel, blobSha: meta[2] });
    }
  }
  return computeUiGpuFingerprintFromEntries(entries);
}

export function readUiGpuVerificationStamps(cwd = process.cwd()) {
  try {
    const commonDirRaw = execFileSync('git', ['rev-parse', '--git-common-dir'], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
    if (!commonDirRaw) return [];
    const stampPath = path.resolve(cwd, commonDirRaw, UI_GPU_STAMP_FILENAME);
    if (!existsSync(stampPath)) return [];
    const parsed = JSON.parse(readFileSync(stampPath, 'utf8'));
    return Array.isArray(parsed?.stamps) ? parsed.stamps : [];
  } catch {
    return [];
  }
}

export function recordUiGpuVerificationStamp(mode, cwdOrOpts = process.cwd()) {
  const opts = typeof cwdOrOpts === 'string' ? { cwd: cwdOrOpts } : (cwdOrOpts || {});
  const cwd = opts.cwd || process.cwd();
  const gpu = String(opts.gpu || '').replace(/\s+/g, ' ').trim();
  try {
    const fingerprint = computeWorkingTreeUiGpuFingerprint(cwd);
    if (!fingerprint || (opts.expectedFingerprint && opts.expectedFingerprint !== fingerprint)) return false;
    const commonDirRaw = execFileSync('git', ['rev-parse', '--git-common-dir'], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
    if (!commonDirRaw) return false;
    const stampPath = path.resolve(cwd, commonDirRaw, UI_GPU_STAMP_FILENAME);
    let stamps = [];
    if (existsSync(stampPath)) {
      try {
        const parsed = JSON.parse(readFileSync(stampPath, 'utf8'));
        if (Array.isArray(parsed?.stamps)) stamps = parsed.stamps;
      } catch {}
    }
    const prev = stamps.find((s) => s && s.fingerprint === fingerprint);
    const entry = {
      fingerprint,
      gpu: gpu || prev?.gpu || '',
      mode,
      at: new Date().toISOString(),
    };
    const next = [
      entry,
      ...stamps.filter((s) => s && s.fingerprint && s.fingerprint !== fingerprint),
    ].slice(0, 32);
    const tmpPath = `${stampPath}.tmp-${process.pid}-${randomBytes(6).toString('hex')}`;
    writeFileSync(tmpPath, JSON.stringify({ version: 1, stamps: next }, null, 2) + '\n', 'utf8');
    renameSync(tmpPath, stampPath);
    return true;
  } catch {
    return false;
  }
}

export function removeUiGpuVerificationStamp(fingerprint, cwd = process.cwd()) {
  if (!fingerprint) return false;
  try {
    const commonDirRaw = execFileSync('git', ['rev-parse', '--git-common-dir'], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim();
    if (!commonDirRaw) return false;
    const stampPath = path.resolve(cwd, commonDirRaw, UI_GPU_STAMP_FILENAME);
    if (!existsSync(stampPath)) return false;
    const parsed = JSON.parse(readFileSync(stampPath, 'utf8'));
    const stamps = Array.isArray(parsed?.stamps) ? parsed.stamps : [];
    const next = stamps.filter((s) => s && s.fingerprint && s.fingerprint !== fingerprint);
    if (next.length === stamps.length) return false;
    const tmpPath = `${stampPath}.tmp-${process.pid}-${randomBytes(6).toString('hex')}`;
    writeFileSync(tmpPath, JSON.stringify({ version: 1, stamps: next }, null, 2) + '\n', 'utf8');
    renameSync(tmpPath, stampPath);
    return true;
  } catch {
    return false;
  }
}

// GitHub Commit Status descriptions have a hard 140-character limit.
export function formatGpuVisualStatusDescription({ gpu = '', fingerprint, prNumber = null } = {}) {
  const fp16 = shortUiTree(fingerprint);
  if (!/^[0-9a-f]{16}$/.test(fp16)) {
    throw new Error(`Invalid UI/GPU tree fingerprint "${fingerprint}"`);
  }
  const cleanGpu = String(gpu || '').replace(/\s+/g, ' ').trim() || 'local hardware GPU';
  const prefix = 'Verified on ';
  const suffix = prNumber != null ? ` (ui-tree=${fp16}, PR #${prNumber})` : ` (ui-tree=${fp16})`;
  const maxGpuLen = 140 - prefix.length - suffix.length;
  const boundedGpu = cleanGpu.length > maxGpuLen
    ? `${cleanGpu.slice(0, Math.max(1, maxGpuLen - 3))}...`
    : cleanGpu;
  return `${prefix}${boundedGpu}${suffix}`;
}

export function parseGpuVisualStatusDescription(description) {
  const text = String(description || '').trim();
  const full = /^Verified on (.+?) \(ui-tree=([0-9a-f]{16})(?:, PR #(\d+))?\)$/i.exec(text);
  if (full) {
    return {
      gpu: full[1].trim(),
      fp16: full[2].toLowerCase(),
      prNumber: full[3] ? Number.parseInt(full[3], 10) : null,
    };
  }
  const fpOnly = /\bui-tree=([0-9a-f]{16})\b/i.exec(text);
  if (!fpOnly) return null;
  return {
    gpu: '',
    fp16: fpOnly[1].toLowerCase(),
    prNumber: null,
  };
}

export function findTrustedGpuVisualStatus(statuses, { expectedFp16 = null, allowedActors } = {}) {
  if (!Array.isArray(statuses) || statuses.length === 0) {
    return { ok: false, reason: 'no commit statuses found' };
  }
  const allowed = allowedActors instanceof Set
    ? allowedActors
    : parseAllowedActors(String(allowedActors || ''));

  const matching = statuses
    .filter((s) => {
      if (!s || s.context !== GPU_VISUAL_STATUS_CONTEXT) return false;
      const login = String(s.creator?.login || '').trim().toLowerCase();
      return Boolean(login && allowed.has(login));
    })
    .sort((a, b) => {
      const ta = Date.parse(a.updated_at || a.created_at || '') || 0;
      const tb = Date.parse(b.updated_at || b.created_at || '') || 0;
      if (tb !== ta) return tb - ta;
      return (Number(b.id) || 0) - (Number(a.id) || 0);
    });

  if (matching.length === 0) {
    return { ok: false, reason: `missing trusted "${GPU_VISUAL_STATUS_CONTEXT}" status` };
  }

  const latest = matching[0];
  if (latest.state !== 'success') {
    return { ok: false, reason: `latest trusted "${GPU_VISUAL_STATUS_CONTEXT}" state is "${latest.state}"` };
  }
  const parsed = parseGpuVisualStatusDescription(latest.description);
  if (!parsed) {
    return { ok: false, reason: `"${GPU_VISUAL_STATUS_CONTEXT}" status lacks ui-tree=<16-hex> fingerprint` };
  }
  const want = expectedFp16 ? shortUiTree(expectedFp16) : '';
  if (want && parsed.fp16 !== want) {
    return {
      ok: false,
      reason: `ui-tree fingerprint mismatch (status=${parsed.fp16}, expected=${want})`,
    };
  }
  return {
    ok: true,
    status: latest,
    fp16: parsed.fp16,
    gpu: parsed.gpu,
    prNumber: parsed.prNumber,
  };
}

export async function verifyPullRequestGpuGate({
  repo,
  headSha,
  prNumber = '',
  expectedFp16,
  allowedActorsRaw = '',
  fetchStatuses,
  pollTimeoutMs = 60000,
  pollIntervalMs = 5000,
  sleep = delay,
}) {
  if (!repo || !headSha) {
    throw new Error('Missing repository or pull request head SHA for GPU visual gate');
  }
  if (!/^[0-9a-f]{16}$/.test(expectedFp16 || '')) {
    throw new Error(`Invalid expected ui-tree fingerprint "${expectedFp16}"`);
  }
  const allowed = parseAllowedActors(allowedActorsRaw);
  allowed.add('lyjw131[bot]');

  const deadline = Date.now() + Math.max(0, pollTimeoutMs);
  let lastReason;
  let attempt = 0;

  while (true) {
    attempt++;
    try {
      const statuses = await fetchStatuses(headSha);
      const verdict = findTrustedGpuVisualStatus(statuses, {
        expectedFp16,
        allowedActors: allowed,
      });
      if (verdict.ok) {
        return verdict;
      }
      lastReason = verdict.reason;
    } catch (err) {
      lastReason = `GitHub API error: ${err.message}`;
    }

    if (Date.now() >= deadline || pollTimeoutMs <= 0) {
      break;
    }
    const waitMs = Math.min(pollIntervalMs, Math.max(1, deadline - Date.now()));
    console.log(
      `Waiting for "${GPU_VISUAL_STATUS_CONTEXT}" on ${headSha.slice(0, 8)} (attempt ${attempt}: ${lastReason}; retrying in ${Math.ceil(waitMs / 1000)}s)...`,
    );
    await sleep(waitMs);
  }

  const checkoutHint = prNumber ? `gh pr checkout ${prNumber} && make verify-gpu-publish` : `make verify-gpu-publish`;
  throw new Error(
    `GPU Visual Gate not verified for${prNumber ? ` PR #${prNumber}` : ''} commit ${headSha.slice(0, 12)} (expected ui-tree=${expectedFp16}; ${lastReason}). ` +
      `Desktop UI/motion/rendering changes require local hardware GPU verification — run on a GPU workstation: ${checkoutHint}`,
  );
}

export async function carryOverMainGpuStatus({
  repo,
  headSha,
  changedFiles,
  changedFilesComplete = true,
  mainFp16,
  allowedActorsRaw = '',
  fetchStatuses,
  fetchPullsForCommit,
  computePrHeadFp16 = null,
  postStatus,
}) {
  const touchesUi = !changedFilesComplete || changedFiles.some((f) => isUiGpuStampFile(f));
  if (!touchesUi) {
    return { action: 'skipped', reason: 'no desktop UI/GPU path changed' };
  }
  if (!/^[0-9a-f]{16}$/.test(mainFp16 || '')) {
    throw new Error(`Invalid main ui-tree fingerprint "${mainFp16}"`);
  }

  const allowedMaintainers = parseAllowedActors(allowedActorsRaw);
  allowedMaintainers.add('lyjw131[bot]');
  const allowedMainCreators = new Set([...allowedMaintainers, 'github-actions[bot]']);

  const existing = findTrustedGpuVisualStatus(await fetchStatuses(headSha), {
    expectedFp16: mainFp16,
    allowedActors: allowedMainCreators,
  });
  if (existing.ok) {
    return { action: 'already-present', status: existing.status };
  }

  const pulls = (await fetchPullsForCommit(headSha)) || [];
  const mergedPr = pulls.find(
    (pr) => pr && pr.merged_at && (!pr.merge_commit_sha || pr.merge_commit_sha === headSha),
  );
  if (!mergedPr || !mergedPr.head?.sha) {
    return { action: 'missing-pr', reason: 'no merged pull request found for commit' };
  }

  const prHeadSha = mergedPr.head.sha;
  const prVerdict = findTrustedGpuVisualStatus(await fetchStatuses(prHeadSha), {
    expectedFp16: null,
    allowedActors: allowedMaintainers,
  });
  if (!prVerdict.ok) {
    return {
      action: 'missing-pr-status',
      prNumber: mergedPr.number,
      reason: prVerdict.reason,
    };
  }

  let verified = prVerdict.fp16 === mainFp16;
  if (!verified && computePrHeadFp16) {
    const prHeadFp16 = await computePrHeadFp16(prHeadSha);
    verified = Boolean(prHeadFp16 && prVerdict.fp16 === prHeadFp16);
  }
  if (!verified) {
    return {
      action: 'fingerprint-mismatch',
      prNumber: mergedPr.number,
      reason: `PR #${mergedPr.number} status ui-tree=${prVerdict.fp16} does not match ${mainFp16}`,
    };
  }

  const description = formatGpuVisualStatusDescription({
    gpu: prVerdict.gpu,
    fingerprint: mainFp16,
    prNumber: mergedPr.number,
  });
  await postStatus(headSha, {
    state: 'success',
    context: GPU_VISUAL_STATUS_CONTEXT,
    target_url: mergedPr.html_url || undefined,
    description,
  });
  return {
    action: 'carried-over',
    prNumber: mergedPr.number,
    description,
  };
}

function ghApiJson(args) {
  const out = execFileSync('gh', ['api', ...args], {
    encoding: 'utf8',
    timeout: 30000,
    maxBuffer: 8 * 1024 * 1024,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  return out.trim() ? JSON.parse(out) : null;
}

function postCommitStatus(repo, sha, payload) {
  const body = {
    state: payload.state,
    context: payload.context,
    description: payload.description,
    ...(payload.target_url ? { target_url: payload.target_url } : {}),
  };
  const res = spawnSync('gh', ['api', '-X', 'POST', `repos/${repo}/statuses/${sha}`, '--input', '-'], {
    input: JSON.stringify(body),
    encoding: 'utf8',
    timeout: 30000,
    stdio: ['pipe', 'pipe', 'pipe'],
  });
  if (res.status !== 0) {
    throw new Error((res.stderr || res.stdout || `gh api exited ${res.status}`).trim());
  }
}

export function parseGitHubRepoSlug(remoteUrl) {
  const m = /(?:github\.com[/:])([A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+?)(?:\.git)?\/?$/.exec(
    String(remoteUrl || '').trim(),
  );
  return m ? m[1] : null;
}

function resolveTargetRepoSlug(cwd = process.cwd()) {
  if (process.env.REPO) return process.env.REPO;
  if (process.env.GITHUB_REPOSITORY) return process.env.GITHUB_REPOSITORY;
  const slugs = [];
  for (const remote of ['upstream', 'origin']) {
    const res = spawnSync('git', ['remote', 'get-url', remote], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    });
    if (res.status === 0) {
      const slug = parseGitHubRepoSlug(res.stdout);
      if (slug) slugs.push(slug);
    }
  }
  const canonical = slugs.find((s) => s.toLowerCase() === DEFAULT_AMDL_REPO.toLowerCase());
  return canonical || slugs[0] || DEFAULT_AMDL_REPO;
}

function fetchPushChangedFiles(repo, beforeSha, headSha) {
  try {
    if (beforeSha && !/^0+$/.test(beforeSha)) {
      const out = execFileSync(
        'gh',
        [
          'api',
          '--paginate',
          `repos/${repo}/compare/${beforeSha}...${headSha}?per_page=100`,
          '--jq',
          '.files[] | .filename, (.previous_filename // empty)',
        ],
        { encoding: 'utf8', timeout: 30000, maxBuffer: 8 * 1024 * 1024, stdio: ['ignore', 'pipe', 'pipe'] },
      );
      const files = out.split('\n').map((s) => s.trim()).filter(Boolean);
      return { files, complete: files.length > 0 && files.length < 300 };
    }
    const out = execFileSync(
      'gh',
      [
        'api',
        `repos/${repo}/commits/${headSha}`,
        '--jq',
        '.files[] | .filename, (.previous_filename // empty)',
      ],
      { encoding: 'utf8', timeout: 30000, maxBuffer: 8 * 1024 * 1024, stdio: ['ignore', 'pipe', 'pipe'] },
    );
    const files = out.split('\n').map((s) => s.trim()).filter(Boolean);
    return { files, complete: files.length > 0 && files.length < 300 };
  } catch {
    return { files: [], complete: false };
  }
}

async function runCliPublish(shaArg) {
  const cwd = process.cwd();
  const targetSha = execFileSync('git', ['rev-parse', shaArg || 'HEAD'], {
    cwd,
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
  const headSha = execFileSync('git', ['rev-parse', 'HEAD'], {
    cwd,
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();

  const commitFp = computeCommitUiGpuFingerprint(targetSha, cwd);
  if (!commitFp) {
    throw new Error(`Unable to compute UI/GPU tree fingerprint for ${targetSha}`);
  }
  const fp16 = shortUiTree(commitFp);

  let stamp = readUiGpuVerificationStamps(cwd).find((s) => s && s.fingerprint === commitFp);
  if (!stamp) {
    const workingFp = computeWorkingTreeUiGpuFingerprint(cwd);
    if (targetSha !== headSha || workingFp !== commitFp) {
      throw new Error(
        `No local GPU verification stamp found for ${targetSha.slice(0, 12)} (ui-tree=${fp16}), and working tree does not match that commit. Checkout ${targetSha.slice(0, 12)} cleanly and re-run make verify-gpu-publish.`,
      );
    }
    console.log(`No local GPU stamp yet for ${targetSha.slice(0, 8)} (ui-tree=${fp16}); running hardware GPU verification now...`);
    const verifyScript = fileURLToPath(new URL('./verify-changed.mjs', import.meta.url));
    const changed = spawnSync(process.execPath, [verifyScript], { cwd, stdio: 'inherit' });
    if (changed.status !== 0) {
      process.exit(changed.status ?? 1);
    }
    stamp = readUiGpuVerificationStamps(cwd).find((s) => s && s.fingerprint === commitFp);
    if (!stamp) {
      const forcedGpu = spawnSync(process.execPath, [verifyScript, '--gpu'], { cwd, stdio: 'inherit' });
      if (forcedGpu.status !== 0) {
        process.exit(forcedGpu.status ?? 1);
      }
      stamp = readUiGpuVerificationStamps(cwd).find((s) => s && s.fingerprint === commitFp);
    }
    if (!stamp) {
      throw new Error(`Hardware GPU verification finished, but no matching stamp was recorded for ui-tree=${fp16}.`);
    }
  }

  const repo = resolveTargetRepoSlug(cwd);
  const description = formatGpuVisualStatusDescription({
    gpu: stamp.gpu,
    fingerprint: commitFp,
  });
  postCommitStatus(repo, targetSha, {
    state: 'success',
    context: GPU_VISUAL_STATUS_CONTEXT,
    description,
  });
  console.log(`Published "${GPU_VISUAL_STATUS_CONTEXT}" on ${repo}@${targetSha.slice(0, 12)}: ${description}`);

  // If an open PR run failed waiting on GPU Visual Gate, rerun failed jobs automatically.
  try {
    const runs = ghApiJson([`repos/${repo}/actions/workflows/ci.yml/runs?head_sha=${targetSha}&per_page=5`]);
    const failedPrRun = (runs?.workflow_runs || []).find(
      (r) => r && r.event === 'pull_request' && r.status === 'completed' && r.conclusion === 'failure',
    );
    if (failedPrRun) {
      const rerun = spawnSync('gh', ['run', 'rerun', String(failedPrRun.id), '--failed', '-R', repo], {
        encoding: 'utf8',
        timeout: 30000,
        stdio: ['ignore', 'pipe', 'pipe'],
      });
      if (rerun.status === 0) {
        console.log(`Triggered rerun of failed CI jobs for run #${failedPrRun.id} (${failedPrRun.html_url || repo}).`);
      }
    }
  } catch {
    // Non-fatal convenience step.
  }
}

async function runCliVerifyPr() {
  const repo = process.env.REPO || process.env.GITHUB_REPOSITORY;
  const headSha = process.env.HEAD_SHA || '';
  const prNumber = process.env.PR_NUMBER || '';
  const checkedOutSha = execFileSync('git', ['rev-parse', 'HEAD'], {
    encoding: 'utf8',
    stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
  const targetSha = headSha || checkedOutSha;
  let fp = computeCommitUiGpuFingerprint(targetSha);
  if (!fp && headSha) {
    spawnSync('git', ['fetch', '--no-tags', '--depth=1', 'origin', headSha], {
      stdio: 'ignore',
      timeout: 30000,
    });
    fp = computeCommitUiGpuFingerprint(targetSha);
  }
  if (!fp) {
    throw new Error(`Failed to compute ui-tree fingerprint for ${targetSha}`);
  }
  const expectedFp16 = shortUiTree(fp);
  const verdict = await verifyPullRequestGpuGate({
    repo,
    headSha: targetSha,
    prNumber,
    expectedFp16,
    allowedActorsRaw: process.env.AUTO_RELEASE_ACTORS || '',
    pollTimeoutMs: Number(process.env.GPU_GATE_POLL_TIMEOUT_MS ?? 60000),
    pollIntervalMs: Number(process.env.GPU_GATE_POLL_INTERVAL_MS ?? 5000),
    fetchStatuses: (sha) => ghApiJson(['--paginate', `repos/${repo}/commits/${sha}/statuses?per_page=100`]) || [],
  });
  console.log(
    `Verified "${GPU_VISUAL_STATUS_CONTEXT}" for ${targetSha.slice(0, 12)} by @${verdict.status.creator.login}: ${verdict.status.description}`,
  );
}

async function runCliCarryOverMain() {
  const repo = process.env.REPO || process.env.GITHUB_REPOSITORY;
  const headSha = process.env.HEAD_SHA || process.env.GITHUB_SHA;
  let beforeSha = process.env.BEFORE_SHA || '';
  if (!beforeSha && process.env.GITHUB_EVENT_PATH && existsSync(process.env.GITHUB_EVENT_PATH)) {
    try {
      const ev = JSON.parse(readFileSync(process.env.GITHUB_EVENT_PATH, 'utf8'));
      beforeSha = ev.before || '';
    } catch {}
  }
  const fp = computeCommitUiGpuFingerprint('HEAD');
  if (!fp) {
    throw new Error(`Failed to compute ui-tree fingerprint for HEAD (${headSha})`);
  }
  const diff = fetchPushChangedFiles(repo, beforeSha, headSha);
  const res = await carryOverMainGpuStatus({
    repo,
    headSha,
    changedFiles: diff.files,
    changedFilesComplete: diff.complete,
    mainFp16: shortUiTree(fp),
    allowedActorsRaw: process.env.AUTO_RELEASE_ACTORS || '',
    fetchStatuses: (sha) => ghApiJson(['--paginate', `repos/${repo}/commits/${sha}/statuses?per_page=100`]) || [],
    fetchPullsForCommit: (sha) => ghApiJson([`repos/${repo}/commits/${sha}/pulls`]) || [],
    computePrHeadFp16: (prHeadSha) => {
      const fetched = spawnSync('git', ['fetch', '--no-tags', '--depth=1', 'origin', prHeadSha], {
        stdio: 'ignore',
        timeout: 30000,
      });
      if (fetched.status !== 0) return null;
      const prFp = computeCommitUiGpuFingerprint(prHeadSha);
      return prFp ? shortUiTree(prFp) : null;
    },
    postStatus: (sha, payload) => postCommitStatus(repo, sha, payload),
  });
  if (res.action === 'carried-over') {
    console.log(`Carried over "${GPU_VISUAL_STATUS_CONTEXT}" onto ${headSha.slice(0, 12)} from PR #${res.prNumber}: ${res.description}`);
  } else if (res.action === 'already-present' || res.action === 'skipped') {
    console.log(`GPU Visual Gate carry-over (${res.action}): ${res.reason || headSha.slice(0, 12)}`);
  } else {
    console.log(`::notice::GPU Visual Gate carry-over skipped (${res.action}): ${res.reason || ''}`);
  }
}

if (process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url)) {
  const mode = process.argv[2];
  try {
    if (mode === '--publish') {
      await runCliPublish(process.argv[3]);
    } else if (mode === '--verify-pr') {
      await runCliVerifyPr();
    } else if (mode === '--carry-over-main') {
      await runCliCarryOverMain();
    } else {
      throw new Error(`Usage: gpu-visual-gate.mjs <--publish [sha] | --verify-pr | --carry-over-main>`);
    }
  } catch (err) {
    console.error(`::error::${err.message}`);
    process.exit(1);
  }
}
