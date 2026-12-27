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
import { createHash } from 'node:crypto';
import { closeSync, existsSync, lstatSync, openSync, readFileSync, readlinkSync, realpathSync, renameSync, rmSync, writeFileSync } from 'node:fs';
import path from 'node:path';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

import { parseAllowedActors } from './auto-release.mjs';

export const GPU_VISUAL_STATUS_CONTEXT = 'GPU Visual Gate';
export const UI_GPU_STAMP_FILENAME = 'amdl-ui-visual-stamps.json';
export const UI_GPU_STAMP_VERSION = 2;
export const DEFAULT_AMDL_REPO = 'AMDL-Web/apple-music-downloader';
export const DEFAULT_GPU_DIFF_MIN_COVERAGE = 20;
export const DEFAULT_GPU_DIFF_MIN_STMTS = 20;

const FORBIDDEN_GPU_DIFF_ALLOW_PATTERNS = new Set([
  'desktop', 'mobile', 'all', '*', 'screen', 'action', 'settings-auto', 'roundtrip', 'core',
]);

// Single source of truth for hardware GPU renderer classification across
// verify-changed, verify-gpu-cache, and gpu-visual-gate.
export function isHardwareRenderer(r) {
  if (typeof r !== 'string') return false;
  const trimmed = r.trim();
  if (!trimmed || /^(?:none|unknown)$/i.test(trimmed)) return false;
  if (/^(?:vulkan|metal|direct3d(?:\s*11)?|d3d11|opengl|gl)\s*\(\s*\)$/i.test(trimmed)) return false;
  return !/\b(?:cpu|warp|software|basic render driver|mesa offscreen|osmesa)\b|llvmpipe|lavapipe|swiftshader|softpipe/i.test(trimmed);
}

export function isValidMinDiffCoverage(n) {
  return typeof n === 'number' && Number.isFinite(n) && n >= 1 && n <= 100;
}

export function parseGpuDiffAllowList(raw) {
  const items = String(raw || '').split(',').map((s) => s.trim()).filter(Boolean);
  for (const item of items) {
    if (FORBIDDEN_GPU_DIFF_ALLOW_PATTERNS.has(item.toLowerCase())) {
      throw new Error(
        `AMDL_GPU_DIFF_ALLOW cannot use blanket pattern "${item}"; list only the specific desktop scene IDs or feature tags intentionally changed by this PR`,
      );
    }
  }
  return items;
}

export function canonicalizeGpuDiffAllowList(items) {
  return Array.from(new Set((items || []).map((s) => String(s || '').trim()).filter(Boolean))).sort();
}

export function normalizeStoredAllowList(items) {
  if (!Array.isArray(items)) return null;
  for (const item of items) {
    if (typeof item !== 'string' || !item.trim() || item.includes(',')) return null;
  }
  try {
    return canonicalizeGpuDiffAllowList(parseGpuDiffAllowList(items.join(',')));
  } catch {
    return null;
  }
}

export function parseGpuDiffMinCoverage(raw, { allowZero = false } = {}) {
  if (raw === undefined || raw === null || raw === '') {
    return { value: DEFAULT_GPU_DIFF_MIN_COVERAGE, degraded: false };
  }
  const text = String(raw);
  const trimmed = text.trim();
  const value = trimmed && /^\d+(?:\.\d+)?$/.test(trimmed) ? Number(trimmed) : Number.NaN;
  if (value === 0) {
    if (allowZero) return { value: 0, degraded: true };
    throw new Error('AMDL_GPU_DIFF_MIN_COV=0 disables diff coverage and is not allowed in strict verification/publish mode; expected a number in [1, 100]');
  }
  if (!isValidMinDiffCoverage(value)) {
    throw new Error(`Invalid AMDL_GPU_DIFF_MIN_COV=${JSON.stringify(text)}; expected a number in [1, 100] (or omit for default ${DEFAULT_GPU_DIFF_MIN_COVERAGE})`);
  }
  return { value, degraded: false };
}

export function sameStringArray(a, b) {
  return Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((v, i) => v === b[i]);
}

// Paths whose visual rendering, pixel probes, golden stills, motion curves, or
// spatial banding checks require hardware GPU execution locally (skipped on
// headless cloud runners via AMDL_SKIP_GPU_TESTS=1).
export const UI_GPU_STAMP_PATTERNS = [
  /^apps\/desktop\/internal\/(ui|golden|widgets|motion|artwork|brand|testkit)\//,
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

function resolveGitTopLevel(cwd) {
  try {
    return execFileSync('git', ['rev-parse', '--show-toplevel'], {
      cwd,
      encoding: 'utf8',
      stdio: ['ignore', 'pipe', 'ignore'],
    }).trim() || null;
  } catch {
    return null;
  }
}

export function computeWorkingTreeUiGpuFingerprint(cwd = process.cwd()) {
  const root = resolveGitTopLevel(cwd);
  if (!root) return null;
  let raw = '';
  try {
    raw = execFileSync('git', ['ls-files', '-z', '--cached', '--others', '--exclude-standard'], {
      cwd: root,
      encoding: 'utf8',
      maxBuffer: 16 * 1024 * 1024,
      stdio: ['ignore', 'pipe', 'ignore'],
    });
  } catch {
    return null;
  }
  const files = Array.from(new Set(raw.split('\0').filter((f) => isUiGpuStampFile(f))));
  const entries = [];
  for (const rel of files) {
    const abs = path.join(root, rel);
    let st;
    try {
      st = lstatSync(abs);
    } catch (err) {
      if (err?.code === 'ENOENT') continue;
      return null;
    }
    try {
      if (st.isSymbolicLink()) {
        entries.push({ path: rel, blobSha: gitBlobSha1(readlinkSync(abs, 'buffer')) });
      } else if (st.isFile()) {
        entries.push({ path: rel, blobSha: gitBlobSha1(readFileSync(abs)) });
      }
    } catch {
      return null;
    }
  }
  if (entries.length === 0) return null;
  return computeUiGpuFingerprintFromEntries(entries);
}

export function computeCommitUiGpuFingerprint(commitSha = 'HEAD', cwd = process.cwd()) {
  let raw = '';
  try {
    raw = execFileSync('git', ['ls-tree', '-r', '-z', '--full-tree', commitSha], {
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
  if (entries.length === 0) return null;
  return computeUiGpuFingerprintFromEntries(entries);
}

function uiStampPath(cwd) {
  const dir = execFileSync('git', ['rev-parse', '--git-common-dir'], {
    cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'ignore'],
  }).trim();
  return path.resolve(cwd, dir, UI_GPU_STAMP_FILENAME);
}

function readStamps(file) {
  try {
    const parsed = JSON.parse(readFileSync(file, 'utf8'));
    return Array.isArray(parsed?.stamps) ? parsed.stamps : [];
  } catch (err) {
    if (err.code === 'ENOENT' || err instanceof SyntaxError) return [];
    throw err;
  }
}

export function readUiGpuVerificationStamps(cwd = process.cwd()) {
  try {
    return readStamps(uiStampPath(cwd));
  } catch {
    return [];
  }
}

const SYNC_WAIT_BUFFER = new Int32Array(new SharedArrayBuffer(4));
export const TRANSIENT_RENAME_ERROR_CODES = new Set(['EPERM', 'EACCES', 'EBUSY']);

function sleepSync(ms) {
  if (!(ms > 0)) return;
  Atomics.wait(SYNC_WAIT_BUFFER, 0, 0, ms);
}

// Windows MoveFileExW (fs.renameSync) can transiently fail with EPERM/EACCES/EBUSY
// under concurrent writers, readers, or AV scans touching the destination path.
export function renameReplaceSync(
  srcPath,
  destPath,
  {
    maxAttempts = 20,
    baseDelayMs = 5,
    maxDelayMs = 50,
    rename = renameSync,
    sleep = sleepSync,
  } = {},
) {
  const attempts = Math.max(1, Math.trunc(maxAttempts));
  for (let attempt = 1; ; attempt++) {
    try {
      rename(srcPath, destPath);
      return;
    } catch (err) {
      if (!TRANSIENT_RENAME_ERROR_CODES.has(err?.code) || attempt >= attempts) {
        throw err;
      }
      const backoff = Math.min(maxDelayMs, baseDelayMs * attempt);
      const jitter = Math.floor(Math.random() * Math.max(1, Math.min(baseDelayMs, 5)));
      sleep(backoff + jitter);
    }
  }
}

// All worktrees share this list. Hold the lock from the read through the
// atomic rename so a concurrent writer cannot restore a revoked stamp.
function updateStamps(cwd, update) {
  const file = uiStampPath(cwd);
  const lock = file + '.lock';
  let fd;
  for (let attempt = 0; ; attempt++) {
    try {
      fd = openSync(lock, 'wx');
      break;
    } catch (err) {
      const retryable = err.code === 'EEXIST' || (process.platform === 'win32' && TRANSIENT_RENAME_ERROR_CODES.has(err.code));
      if (!retryable || attempt >= 500) throw err;
      sleepSync(10);
    }
  }

  let published = false;
  try {
    try {
      const stamps = update(readStamps(file));
      if (!stamps) return false;
      writeFileSync(fd, JSON.stringify({ version: 1, stamps }, null, 2) + '\n', 'utf8');
    } finally {
      closeSync(fd);
    }
    renameReplaceSync(lock, file);
    published = true;
    return true;
  } finally {
    if (!published) rmSync(lock, { force: true });
  }
}

export function isValidUiGpuStamp(stamp) {
  if (!stamp || typeof stamp !== 'object' || stamp.version !== UI_GPU_STAMP_VERSION) return false;
  if (typeof stamp.fingerprint !== 'string' || !/^[0-9a-f]{64}$/i.test(stamp.fingerprint)) return false;
  if (typeof stamp.snapshotKey !== 'string' || !/^[0-9a-f]{64}$/i.test(stamp.snapshotKey)) return false;
  if (typeof stamp.baseRef !== 'string' || !stamp.baseRef.trim()) return false;
  if (typeof stamp.baseSha !== 'string' || !/^[0-9a-f]{40}$/i.test(stamp.baseSha)) return false;
  if (!isHardwareRenderer(stamp.gpu) || typeof stamp.mode !== 'string' || !stamp.mode.trim()) return false;
  if (!isValidMinDiffCoverage(stamp.minDiffCoverage) || normalizeStoredAllowList(stamp.allowDesktopDiff) === null) return false;
  return typeof stamp.at === 'string' && Boolean(stamp.at.trim());
}

export function stampMatchesVerifySnapshot(stamp, snapshot, { expectedGpu = null, expectedVerifiedAt = null } = {}) {
  if (!isValidUiGpuStamp(stamp) || !snapshot?.ok) return false;
  if (stamp.fingerprint !== snapshot.uiTreeFingerprint || stamp.snapshotKey !== snapshot.key) return false;
  if (stamp.baseRef !== snapshot.baseRef || stamp.baseSha !== snapshot.baseSha) return false;
  if (snapshot.minDiffCoverage !== undefined && stamp.minDiffCoverage !== snapshot.minDiffCoverage) return false;
  if (Array.isArray(snapshot.allowDesktopDiff) &&
      !sameStringArray(canonicalizeGpuDiffAllowList(stamp.allowDesktopDiff), canonicalizeGpuDiffAllowList(snapshot.allowDesktopDiff))) {
    return false;
  }
  if (expectedGpu !== null && (!isHardwareRenderer(expectedGpu) || stamp.gpu.trim() !== expectedGpu.trim())) return false;
  if (expectedVerifiedAt !== null && (typeof expectedVerifiedAt !== 'string' || !expectedVerifiedAt.trim() || stamp.at !== expectedVerifiedAt)) {
    return false;
  }
  return true;
}

export function recordUiGpuVerificationStamp(mode, cwdOrOpts = process.cwd()) {
  const opts = typeof cwdOrOpts === 'string' ? { cwd: cwdOrOpts } : (cwdOrOpts || {});
  const cwd = opts.cwd || process.cwd();
  const gpu = String(opts.gpu || '').replace(/\s+/g, ' ').trim();
  if (!isHardwareRenderer(gpu)) return false;
  const fingerprint = computeWorkingTreeUiGpuFingerprint(cwd);
  if (!fingerprint || (opts.expectedFingerprint && opts.expectedFingerprint !== fingerprint)) return false;
  const at = typeof opts.at === 'string' && opts.at.trim() ? opts.at.trim() : new Date().toISOString();
  const hasBinding = ['snapshotKey', 'baseRef', 'baseSha', 'minDiffCoverage', 'allowDesktopDiff'].some((k) => opts[k] !== undefined);
  let entry;
  if (hasBinding) {
    const rawAllow = Array.isArray(opts.allowDesktopDiff)
      ? opts.allowDesktopDiff
      : String(opts.allowDesktopDiff || '').split(',').map((s) => s.trim()).filter(Boolean);
    const allowDesktopDiff = normalizeStoredAllowList(rawAllow);
    if (allowDesktopDiff === null) return false;
    entry = {
      version: UI_GPU_STAMP_VERSION,
      fingerprint,
      snapshotKey: typeof opts.snapshotKey === 'string' ? opts.snapshotKey.trim().toLowerCase() : '',
      baseRef: typeof opts.baseRef === 'string' ? opts.baseRef.trim() : '',
      baseSha: typeof opts.baseSha === 'string' ? opts.baseSha.trim().toLowerCase() : '',
      gpu,
      mode: String(mode || '').trim(),
      minDiffCoverage: opts.minDiffCoverage,
      allowDesktopDiff,
      at,
    };
    if (!isValidUiGpuStamp(entry)) return false;
  } else {
    entry = { version: 1, fingerprint, gpu, mode: String(mode || '').trim(), at };
  }
  return updateStamps(cwd, (stamps) => [
    entry,
    ...stamps.filter((s) => s && s.fingerprint && s.fingerprint !== fingerprint),
  ].slice(0, 32));
}

export function removeUiGpuVerificationStamp(fingerprint, cwd = process.cwd()) {
  if (!fingerprint) return false;
  return updateStamps(cwd, (stamps) => {
    const next = stamps.filter((s) => s && s.fingerprint && s.fingerprint !== fingerprint);
    return next.length === stamps.length ? null : next;
  });
}

// GitHub Commit Status descriptions have a hard 140-character limit.
export function formatGpuVisualStatusDescription({ gpu = '', fingerprint, prNumber = null } = {}) {
  const fp16 = shortUiTree(fingerprint);
  if (!/^[0-9a-f]{16}$/.test(fp16)) {
    throw new Error(`Invalid UI/GPU tree fingerprint "${fingerprint}"`);
  }
  const trimmedGpu = String(gpu || '').replace(/\s+/g, ' ').trim();
  if (trimmedGpu && !isHardwareRenderer(trimmedGpu)) {
    throw new Error(`Refusing to format GPU Visual Gate status for non-hardware renderer "${trimmedGpu}"`);
  }
  const cleanGpu = trimmedGpu || 'local hardware GPU';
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
  const fpOnly = /^ui-tree=([0-9a-f]{16})$/i.exec(text);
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
  if (parsed.gpu && !isHardwareRenderer(parsed.gpu)) {
    return {
      ok: false,
      reason: `"${GPU_VISUAL_STATUS_CONTEXT}" status names non-hardware renderer "${parsed.gpu}"`,
    };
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
  allowed.add('github-actions[bot]');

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
    allowedActors: allowedMainCreators,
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

export function resolvePublishPolicy(env = process.env) {
  const allowDesktopDiff = canonicalizeGpuDiffAllowList(parseGpuDiffAllowList(env.AMDL_GPU_DIFF_ALLOW || ''));
  const { value: minDiffCoverage } = parseGpuDiffMinCoverage(env.AMDL_GPU_DIFF_MIN_COV, { allowZero: false });
  return { allowDesktopDiff, minDiffCoverage };
}

export async function publishGpuVisualStatus({
  shaArg = '',
  cwd = process.cwd(),
  env = process.env,
  repo = null,
  baseRef = undefined,
  snapshotOpts = null,
  cacheMod = null,
  runForcedVerify = null,
  postStatus = null,
  rerunFailedCi = null,
  log = console.log,
} = {}) {
  const policy = resolvePublishPolicy(env);
  const targetSha = execFileSync('git', ['rev-parse', shaArg || 'HEAD'], {
    cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
  const headSha = execFileSync('git', ['rev-parse', 'HEAD'], {
    cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
  const commitFp = computeCommitUiGpuFingerprint(targetSha, cwd);
  if (!commitFp) throw new Error(`Unable to compute UI/GPU tree fingerprint for ${targetSha}`);
  const fp16 = shortUiTree(commitFp);

  let loadedCacheMod = cacheMod;
  const loadCacheMod = async () => {
    if (loadedCacheMod) return loadedCacheMod;
    try { loadedCacheMod = await import('./verify-gpu-cache.mjs'); return loadedCacheMod; } catch { return null; }
  };

  const findVerifiedStamp = async () => {
    const workingFp = computeWorkingTreeUiGpuFingerprint(cwd);
    if (targetSha !== headSha || workingFp !== commitFp) {
      return { stamp: null, workingFp, reason: 'working tree does not match target commit' };
    }
    const stamps = readUiGpuVerificationStamps(cwd);
    const anyForFp = stamps.find((s) => s && s.fingerprint === commitFp);
    const candidate = stamps.find((s) =>
      isValidUiGpuStamp(s) &&
      s.fingerprint === commitFp &&
      s.minDiffCoverage === policy.minDiffCoverage &&
      sameStringArray(canonicalizeGpuDiffAllowList(s.allowDesktopDiff), policy.allowDesktopDiff),
    );
    if (!candidate) {
      return {
        stamp: null,
        workingFp,
        reason: anyForFp ? 'existing stamp is legacy, invalid, or used a different verification policy' : 'no local stamp yet',
      };
    }
    const cacheApi = await loadCacheMod();
    if (!cacheApi?.computeVerifyGpuSnapshot || !cacheApi?.readVerifiedGpuCacheEntry || !cacheApi?.resolveVerifyGpuCacheDir) {
      return { stamp: null, workingFp, reason: 'verify-gpu-cache.mjs unavailable to verify snapshot' };
    }
    const snap = await cacheApi.computeVerifyGpuSnapshot({
      cwd, env, ...(baseRef !== undefined ? { baseRef } : {}), ...(snapshotOpts || {}),
    });
    if (!snap?.ok) return { stamp: null, workingFp, reason: `unable to verify current snapshot (${snap?.reason || 'unknown'})` };
    if (snap.uiTreeFingerprint !== commitFp || !stampMatchesVerifySnapshot(candidate, snap)) {
      return { stamp: null, workingFp, reason: 'existing stamp does not match current scripts, dependencies, or baseline' };
    }
    const cached = cacheApi.readVerifiedGpuCacheEntry(cacheApi.resolveVerifyGpuCacheDir(cwd, env), snap, { stamps: [candidate] });
    if (!cached) return { stamp: null, workingFp, reason: 'matching verified GPU cache entry is missing or invalid' };
    return { stamp: candidate, workingFp, reason: null };
  };

  let verified = await findVerifiedStamp();
  if (!verified.stamp) {
    if (targetSha !== headSha || verified.workingFp !== commitFp) {
      throw new Error(
        `No valid local GPU verification stamp found for ${targetSha.slice(0, 12)} (ui-tree=${fp16}), and working tree does not match that commit. Checkout ${targetSha.slice(0, 12)} cleanly and re-run make verify-gpu-publish.`,
      );
    }
    log(`No valid local GPU stamp for ${targetSha.slice(0, 8)} (ui-tree=${fp16}; ${verified.reason}); running hardware GPU verification now...`);
    const verifyScript = fileURLToPath(new URL('./verify-changed.mjs', import.meta.url));
    const verifyArgs = [verifyScript, '--gpu', ...(baseRef ? ['--base', baseRef] : [])];
    const forcedGpu = runForcedVerify
      ? await runForcedVerify({ cwd, env, verifyScript, verifyArgs })
      : spawnSync(process.execPath, verifyArgs, { cwd, env, stdio: 'inherit' });
    if (forcedGpu?.error) throw forcedGpu.error;
    const exitCode = forcedGpu?.status ?? 1;
    if (exitCode !== 0) return { published: false, exitCode };
    verified = await findVerifiedStamp();
    if (!verified.stamp) {
      throw new Error(`Hardware GPU verification finished, but no valid matching stamp/cache entry was verified for ui-tree=${fp16} (${verified.reason || 'verification mismatch'}).`);
    }
  }

  if (!isHardwareRenderer(verified.stamp.gpu)) {
    throw new Error(`Refusing to publish GPU Visual Gate for non-hardware renderer "${verified.stamp.gpu || ''}".`);
  }
  const targetRepo = repo || resolveTargetRepoSlug(cwd);
  const description = formatGpuVisualStatusDescription({ gpu: verified.stamp.gpu, fingerprint: commitFp });
  await (postStatus || postCommitStatus)(targetRepo, targetSha, {
    state: 'success', context: GPU_VISUAL_STATUS_CONTEXT, description,
  });
  log(`Published "${GPU_VISUAL_STATUS_CONTEXT}" on ${targetRepo}@${targetSha.slice(0, 12)}: ${description}`);

  if (rerunFailedCi) {
    await rerunFailedCi(targetRepo, targetSha);
  } else {
    try {
      const runs = ghApiJson([`repos/${targetRepo}/actions/workflows/ci.yml/runs?head_sha=${targetSha}&per_page=5`]);
      const failedPrRun = (runs?.workflow_runs || []).find(
        (r) => r && r.event === 'pull_request' && r.status === 'completed' && r.conclusion === 'failure',
      );
      if (failedPrRun) {
        const rerun = spawnSync('gh', ['run', 'rerun', String(failedPrRun.id), '--failed', '-R', targetRepo], {
          encoding: 'utf8', timeout: 30000, stdio: ['ignore', 'pipe', 'pipe'],
        });
        if (rerun.status === 0) log(`Triggered rerun of failed CI jobs for run #${failedPrRun.id} (${failedPrRun.html_url || targetRepo}).`);
      }
    } catch {}
  }
  return { published: true, exitCode: 0, repo: targetRepo, sha: targetSha, description, stamp: verified.stamp };
}

async function runCliPublish(shaArg) {
  const res = await publishGpuVisualStatus({ shaArg });
  if (!res.published) process.exit(res.exitCode ?? 1);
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

export async function exportLocalGpuStamp({
  shaArg = '',
  outPath = '',
  cwd = process.cwd(),
  env = process.env,
  baseRef = undefined,
  snapshotOpts = null,
  cacheMod = null,
} = {}) {
  if (!outPath) throw new Error('Missing output path for --export-stamp');
  const policy = resolvePublishPolicy(env);
  const targetSha = execFileSync('git', ['rev-parse', shaArg || 'HEAD'], {
    cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
  const headSha = execFileSync('git', ['rev-parse', 'HEAD'], {
    cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
  const commitFp = computeCommitUiGpuFingerprint(targetSha, cwd);
  if (!commitFp) throw new Error(`Unable to compute UI/GPU tree fingerprint for ${targetSha}`);
  const workingFp = computeWorkingTreeUiGpuFingerprint(cwd);
  if (targetSha !== headSha || workingFp !== commitFp) {
    throw new Error(`Working tree does not match target commit ${targetSha.slice(0, 12)}`);
  }
  const stamps = readUiGpuVerificationStamps(cwd);
  const candidate = stamps.find((s) =>
    isValidUiGpuStamp(s) &&
    s.fingerprint === commitFp &&
    s.minDiffCoverage === policy.minDiffCoverage &&
    sameStringArray(canonicalizeGpuDiffAllowList(s.allowDesktopDiff), policy.allowDesktopDiff),
  );
  if (!candidate) {
    throw new Error(`No valid local GPU verification stamp found for ${targetSha.slice(0, 12)} (ui-tree=${shortUiTree(commitFp)})`);
  }
  const cacheApi = cacheMod || await import('./verify-gpu-cache.mjs');
  const snap = await cacheApi.computeVerifyGpuSnapshot({
    cwd, env, ...(baseRef !== undefined ? { baseRef } : {}), ...(snapshotOpts || {}),
  });
  if (!snap?.ok || snap.uiTreeFingerprint !== commitFp || !stampMatchesVerifySnapshot(candidate, snap)) {
    throw new Error(`Local GPU stamp does not match current verification snapshot (${snap?.reason || 'mismatch'})`);
  }
  const cached = cacheApi.readVerifiedGpuCacheEntry(cacheApi.resolveVerifyGpuCacheDir(cwd, env), snap, { stamps: [candidate] });
  if (!cached) {
    throw new Error(`Verified GPU cache entry missing or invalid for ${targetSha.slice(0, 12)}`);
  }
  if (!isHardwareRenderer(candidate.gpu)) {
    throw new Error(`Refusing to export GPU stamp for non-hardware renderer "${candidate.gpu || ''}"`);
  }
  const payload = {
    version: 1,
    sha: targetSha,
    uiTreeFp16: shortUiTree(commitFp),
    gpu: candidate.gpu,
    verifiedAt: candidate.at,
  };
  writeFileSync(outPath, `${JSON.stringify(payload, null, 2)}\n`, 'utf8');
  return payload;
}

export async function publishGpuStatusFromArtifact({
  artifactPath = '',
  repo = '',
  headSha = '',
  prNumber = null,
  expectedFp16 = '',
  postStatus = null,
} = {}) {
  if (!artifactPath || !existsSync(artifactPath)) {
    throw new Error(`GPU gate artifact missing: ${artifactPath}`);
  }
  if (!repo || !headSha) {
    throw new Error('Missing repository or PR head SHA for --publish-from-artifact');
  }
  if (!/^[0-9a-f]{16}$/.test(expectedFp16 || '')) {
    throw new Error(`Invalid expected ui-tree fingerprint "${expectedFp16}"`);
  }
  const parsed = JSON.parse(readFileSync(artifactPath, 'utf8'));
  const artSha = String(parsed?.sha || '').trim().toLowerCase();
  const artFp16 = shortUiTree(parsed?.uiTreeFp16);
  const artGpu = String(parsed?.gpu || '').trim();
  if (artSha !== headSha.toLowerCase()) {
    throw new Error(`GPU gate artifact SHA mismatch (artifact=${artSha.slice(0, 12)}, expected=${headSha.slice(0, 12)})`);
  }
  if (artFp16 !== expectedFp16) {
    throw new Error(`GPU gate artifact ui-tree mismatch (artifact=${artFp16}, expected=${expectedFp16})`);
  }
  if (!isHardwareRenderer(artGpu)) {
    throw new Error(`Refusing to publish GPU Visual Gate for non-hardware renderer "${artGpu}"`);
  }
  const description = formatGpuVisualStatusDescription({
    gpu: artGpu,
    fingerprint: expectedFp16,
    prNumber: prNumber != null && prNumber !== '' ? Number.parseInt(String(prNumber), 10) : null,
  });
  await (postStatus || postCommitStatus)(repo, headSha, {
    state: 'success',
    context: GPU_VISUAL_STATUS_CONTEXT,
    description,
  });
  return { repo, sha: headSha, gpu: artGpu, fp16: expectedFp16, description };
}

async function runCliExportStamp(outPath) {
  const payload = await exportLocalGpuStamp({
    outPath,
    baseRef: process.env.VERIFY_BASE || undefined,
  });
  console.log(`Exported GPU Visual Gate stamp for ${payload.sha.slice(0, 12)} on ${payload.gpu} (ui-tree=${payload.uiTreeFp16}) -> ${outPath}`);
}

async function runCliPublishFromArtifact(artifactPath) {
  const repo = process.env.REPO || process.env.GITHUB_REPOSITORY;
  const headSha = process.env.HEAD_SHA || '';
  const prNumber = process.env.PR_NUMBER || '';
  const targetSha = headSha || execFileSync('git', ['rev-parse', 'HEAD'], {
    encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
  }).trim();
  let fp = computeCommitUiGpuFingerprint(targetSha);
  if (!fp && headSha) {
    spawnSync('git', ['fetch', '--no-tags', '--depth=1', 'origin', headSha], {
      stdio: 'ignore', timeout: 30000,
    });
    fp = computeCommitUiGpuFingerprint(targetSha);
  }
  if (!fp) throw new Error(`Failed to compute ui-tree fingerprint for ${targetSha}`);
  const res = await publishGpuStatusFromArtifact({
    artifactPath,
    repo,
    headSha: targetSha,
    prNumber: prNumber || null,
    expectedFp16: shortUiTree(fp),
  });
  console.log(`Published "${GPU_VISUAL_STATUS_CONTEXT}" from runner artifact on ${res.repo}@${res.sha.slice(0, 12)}: ${res.description}`);
}

async function runCliCheckPrSigned() {
  const repo = process.env.REPO || process.env.GITHUB_REPOSITORY;
  const headSha = process.env.HEAD_SHA || '';
  if (!repo || !headSha) {
    console.log('false');
    return;
  }
  const allowed = parseAllowedActors(process.env.AUTO_RELEASE_ACTORS || '');
  allowed.add('lyjw131[bot]');
  allowed.add('github-actions[bot]');
  try {
    const statuses = ghApiJson(['--paginate', `repos/${repo}/commits/${headSha}/statuses?per_page=100`]) || [];
    const verdict = findTrustedGpuVisualStatus(statuses, { expectedFp16: null, allowedActors: allowed });
    console.log(verdict.ok ? 'true' : 'false');
  } catch {
    console.log('false');
  }
}

async function runCliMain() {
  const mode = process.argv[2];
  try {
    if (mode === '--publish') {
      await runCliPublish(process.argv[3]);
    } else if (mode === '--verify-pr') {
      await runCliVerifyPr();
    } else if (mode === '--carry-over-main') {
      await runCliCarryOverMain();
    } else if (mode === '--export-stamp') {
      await runCliExportStamp(process.argv[3]);
    } else if (mode === '--publish-from-artifact') {
      await runCliPublishFromArtifact(process.argv[3]);
    } else if (mode === '--check-pr-signed') {
      await runCliCheckPrSigned();
    } else {
      throw new Error(`Usage: gpu-visual-gate.mjs <--publish [sha] | --verify-pr | --carry-over-main | --export-stamp <path> | --publish-from-artifact <path> | --check-pr-signed>`);
    }
  } catch (err) {
    console.error(`::error::${err.message}`);
    process.exit(1);
  }
}

function resolveCanonicalPath(filePath) {
  const abs = path.resolve(filePath);
  try {
    return realpathSync(abs);
  } catch {
    return abs;
  }
}

export function isMainModule(entryArg = process.argv[1], moduleUrl = import.meta.url) {
  if (!entryArg) return false;
  const entryPath = resolveCanonicalPath(entryArg);
  const modulePath = resolveCanonicalPath(fileURLToPath(moduleUrl));
  return process.platform === 'win32'
    ? entryPath.toLowerCase() === modulePath.toLowerCase()
    : entryPath === modulePath;
}

// Avoid top-level await: runCliPublish dynamically imports ./verify-gpu-cache.mjs
// which statically imports this module; top-level await deadlocks ESM with exit 13.
if (isMainModule(process.argv[1], import.meta.url)) {
  void runCliMain();
}
