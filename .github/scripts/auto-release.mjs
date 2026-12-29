#!/usr/bin/env node
// Decides whether a push to `main` (in `.github/workflows/main.yml`) should
// trigger a release in the same run, enforces maintainer authorization
// and release-notes policy, and parses optional `Release-*` trailers from the
// commit or merged PR body.
import { execFileSync } from 'node:child_process';
import { appendFileSync, existsSync, readFileSync, realpathSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { lintReleaseNotesContent } from './lint-release-notes.mjs';

export const VERSION_RE = /^v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?$/;
export const STRICT_RELEASE_TAG_RE = /^v(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(?:-rc\.(0|[1-9]\d*))?$/;
export const SUBJECT_RE = /^release:\s+(v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)(?:\s+\(#(\d+)\))?$/;
export const MERGE_PR_RE = /^Merge pull request #(\d+) from /;
export const DEFAULT_ALLOWED_ACTORS = ['LYJW131'];

const TRI_STATE = new Set(['auto', 'true', 'false']);
const BOOL_STATE = new Set(['true', 'false']);
const TRAILER_RE = /^Release-(Draft|Base|Docker|Full-Matrix|Gates):\s*(.+?)\s*$/i;

export function parseReleaseSubject(subject) {
  const firstLine = String(subject || '').split(/\r?\n/, 1)[0].trim();
  const match = SUBJECT_RE.exec(firstLine);
  if (!match) return null;
  return {
    version: match[1],
    prNumber: match[2] ? Number.parseInt(match[2], 10) : null,
  };
}

export function parseAllowedActors(raw) {
  const items = String(raw || '')
    .split(/[\s,]+/)
    .map((s) => s.trim())
    .filter(Boolean);
  const list = items.length > 0 ? items : DEFAULT_ALLOWED_ACTORS;
  return new Set(list.map((s) => s.toLowerCase()));
}

function stripHtmlComments(text) {
  let current = String(text || '');
  while (current.includes('<!--')) {
    let next = '';
    let i = 0;
    while (i < current.length) {
      const start = current.indexOf('<!--', i);
      if (start === -1) {
        next += current.slice(i);
        break;
      }
      next += current.slice(i, start);
      const end = current.indexOf('-->', start + 4);
      if (end === -1) break;
      i = end + 3;
    }
    if (next.length >= current.length) break;
    current = next;
  }
  return current;
}

function stripNonTrailerMarkdown(text) {
  // Remove HTML comments and fenced code blocks so examples or templates in PR
  // descriptions cannot accidentally flip release flags.
  const withoutComments = stripHtmlComments(text);
  const lines = withoutComments.split(/\r?\n/);
  const kept = [];
  let fence = null;
  for (const line of lines) {
    const trimmed = line.trimStart();
    if (!fence) {
      const open = /^(`{3,}|~{3,})/.exec(trimmed);
      if (open) {
        fence = open[1][0].repeat(open[1].length);
        continue;
      }
      kept.push(line);
    } else if (trimmed.startsWith(fence) && trimmed.slice(fence.length).trim() === '') {
      fence = null;
    }
  }
  return kept;
}

export function parseTrailers(text) {
  const result = {};
  for (const rawLine of stripNonTrailerMarkdown(text)) {
    const line = rawLine.trimEnd();
    const match = TRAILER_RE.exec(line);
    if (!match) continue;
    const key = match[1].toLowerCase();
    const value = match[2].trim();
    if (key === 'draft') {
      const normalized = value.toLowerCase();
      if (!BOOL_STATE.has(normalized)) {
        throw new Error(`Invalid Release-Draft trailer "${value}": expected true or false.`);
      }
      result.draft = normalized === 'true';
    } else if (key === 'base') {
      if (!VERSION_RE.test(value)) {
        throw new Error(`Invalid Release-Base trailer "${value}": expected vX.Y.Z (optional prerelease suffix).`);
      }
      result.base_tag = value;
    } else if (key === 'docker') {
      const normalized = value.toLowerCase();
      if (!TRI_STATE.has(normalized)) {
        throw new Error(`Invalid Release-Docker trailer "${value}": expected auto, true, or false.`);
      }
      result.publish_docker = normalized;
    } else if (key === 'full-matrix') {
      const normalized = value.toLowerCase();
      if (!TRI_STATE.has(normalized)) {
        throw new Error(`Invalid Release-Full-Matrix trailer "${value}": expected auto, true, or false.`);
      }
      result.full_desktop_matrix = normalized;
    } else if (key === 'gates') {
      const normalized = value.toLowerCase();
      if (!TRI_STATE.has(normalized)) {
        throw new Error(`Invalid Release-Gates trailer "${value}": expected auto, true, or false.`);
      }
      result.run_gates = normalized;
    }
  }
  return result;
}

function defaultReadNotes(filePath) {
  if (!existsSync(filePath)) return null;
  return readFileSync(filePath, 'utf8');
}

export function checkReleaseNotesPolicy({
  version,
  notesDir = '.github/release-notes',
  readNotes = defaultReadNotes,
}) {
  const prerelease = version.includes('-');
  const notesPath = path.posix.join(String(notesDir).replaceAll('\\', '/'), `${version}.md`);
  const content = readNotes(notesPath);
  const hasNonEmptyNotes = typeof content === 'string' && content.trim().length > 0;

  if (!prerelease && !hasNonEmptyNotes) {
    throw new Error(
      `Stable auto-release ${version} requires non-empty ${notesPath}; add curated bilingual release notes first or use manual workflow_dispatch.`
    );
  }
  if (!prerelease && hasNonEmptyNotes) {
    const lint = lintReleaseNotesContent(content, { version, filePath: notesPath });
    if (!lint.ok) {
      throw new Error(
        `Stable auto-release ${version} failed structured release-notes lint (${notesPath}):\n- ${lint.errors.join('\n- ')}`
      );
    }
  }
  if (prerelease && hasNonEmptyNotes) {
    throw new Error(
      `RC auto-release ${version} forbids non-empty ${notesPath} because it replaces the generated changelog; remove the file or use manual workflow_dispatch for curated RC notes.`
    );
  }
}

function findMatchingMergedPR(pulls, sha, expectedNumber = null) {
  if (!Array.isArray(pulls)) return null;
  const merged = pulls.filter(
    (pr) => pr && pr.merged_at && (!sha || !pr.merge_commit_sha || pr.merge_commit_sha === sha)
  );
  if (expectedNumber != null) {
    return merged.find((pr) => pr.number === expectedNumber) || null;
  }
  return merged[0] || null;
}

function compareSemver(aRaw, bRaw) {
  const parse = (raw) => {
    const v = String(raw || '').trim().replace(/^v/, '').split('+', 1)[0];
    const [core, pre = ''] = v.split('-', 2);
    const parts = core.split('.');
    if (parts.length !== 3 || parts.some((p) => !/^\d+$/.test(p))) return null;
    return {
      major: Number.parseInt(parts[0], 10),
      minor: Number.parseInt(parts[1], 10),
      patch: Number.parseInt(parts[2], 10),
      pre,
    };
  };
  const a = parse(aRaw);
  const b = parse(bRaw);
  if (!a || !b) return String(aRaw).localeCompare(String(bRaw));
  if (a.major !== b.major) return a.major - b.major;
  if (a.minor !== b.minor) return a.minor - b.minor;
  if (a.patch !== b.patch) return a.patch - b.patch;
  if (!a.pre && !b.pre) return 0;
  if (!a.pre) return 1;
  if (!b.pre) return -1;
  const ap = a.pre.split('.');
  const bp = b.pre.split('.');
  const n = Math.max(ap.length, bp.length);
  for (let i = 0; i < n; i++) {
    const x = ap[i] ?? '';
    const y = bp[i] ?? '';
    if (x === y) continue;
    if (x === '') return -1;
    if (y === '') return 1;
    const xi = /^\d+$/.test(x) ? Number.parseInt(x, 10) : null;
    const yi = /^\d+$/.test(y) ? Number.parseInt(y, 10) : null;
    if (xi !== null && yi !== null) return xi - yi;
    if (xi !== null) return -1;
    if (yi !== null) return 1;
    return x < y ? -1 : 1;
  }
  return 0;
}

export function assertMonotonicReleaseVersion(version, existingTags = []) {
  const v = String(version || '').trim();
  if (!STRICT_RELEASE_TAG_RE.test(v)) {
    throw new Error(
      `Invalid release version "${v}": expected vX.Y.Z or vX.Y.Z-rc.N (no leading zeros or arbitrary prerelease labels).`
    );
  }
  const semverTags = existingTags
    .map((t) => String(t || '').trim())
    .filter((t) => VERSION_RE.test(t));
  let highest = '';
  for (const tag of semverTags) {
    if (!highest || compareSemver(tag, highest) > 0) {
      highest = tag;
    }
  }
  if (highest && compareSemver(v, highest) <= 0) {
    throw new Error(
      `Refusing to release ${v}: version must be strictly greater than the highest existing release tag ${highest}.`
    );
  }
  return { version: v, highestExisting: highest };
}

export function resolveAutoRelease({
  sha,
  headCommitMessage,
  actor,
  forced = false,
  allowedActorsRaw = '',
  notesDir = '.github/release-notes',
  fetchPull = null,
  fetchPullsForCommit = null,
  tagExists = () => false,
  listTags = null,
  readNotes = defaultReadNotes,
}) {
  if (forced) {
    return { shouldRelease: false, reason: 'forced push ignored' };
  }

  const message = String(headCommitMessage || '');
  const firstNewline = message.indexOf('\n');
  const subject = (firstNewline === -1 ? message : message.slice(0, firstNewline)).replace(/\r$/, '').trim();
  const commitBody = firstNewline === -1 ? '' : message.slice(firstNewline + 1);

  let version = null;
  let source = null;
  let prNumber = null;
  let pr = null;

  const subjectMatch = parseReleaseSubject(subject);
  if (subjectMatch) {
    version = subjectMatch.version;
    source = 'commit';
    prNumber = subjectMatch.prNumber;
    if (prNumber != null && fetchPull) {
      const candidate = fetchPull(prNumber);
      if (candidate && candidate.merged_at && (!sha || !candidate.merge_commit_sha || candidate.merge_commit_sha === sha)) {
        pr = candidate;
      }
    } else if (fetchPullsForCommit && sha) {
      pr = findMatchingMergedPR(fetchPullsForCommit(sha), sha, prNumber);
      if (pr) prNumber = pr.number;
    }
  } else {
    const mergeMatch = MERGE_PR_RE.exec(subject);
    if (!mergeMatch) {
      return { shouldRelease: false, reason: 'head commit is not a release trigger' };
    }
    const mergedNum = Number.parseInt(mergeMatch[1], 10);
    if (fetchPull) {
      const candidate = fetchPull(mergedNum);
      if (candidate && candidate.merged_at && (!sha || !candidate.merge_commit_sha || candidate.merge_commit_sha === sha)) {
        pr = candidate;
      }
    } else if (fetchPullsForCommit && sha) {
      pr = findMatchingMergedPR(fetchPullsForCommit(sha), sha, mergedNum);
    }
    if (!pr) {
      return { shouldRelease: false, reason: `merge commit PR #${mergedNum} not found for commit` };
    }
    const titleMatch = parseReleaseSubject(pr.title);
    if (!titleMatch) {
      return { shouldRelease: false, reason: `merged PR #${pr.number} title is not a release trigger` };
    }
    version = titleMatch.version;
    source = 'pull_request';
    prNumber = pr.number;
  }

  const allowed = parseAllowedActors(allowedActorsRaw);
  const actorLogin = String(actor || '').trim();
  if (!actorLogin || !allowed.has(actorLogin.toLowerCase())) {
    throw new Error(
      `Unauthorized auto-release trigger for ${version}: actor "${actorLogin || 'unknown'}" is not in allowed maintainers.`
    );
  }
  const mergedBy = pr?.merged_by?.login ? String(pr.merged_by.login).trim() : '';
  if (pr && (!mergedBy || !allowed.has(mergedBy.toLowerCase()))) {
    throw new Error(
      `Unauthorized auto-release trigger for ${version}: PR #${pr.number} merged_by "${mergedBy || 'unknown'}" is not in allowed maintainers.`
    );
  }

  const prTrailers = pr?.body ? parseTrailers(pr.body) : {};
  const commitTrailers = parseTrailers(commitBody);
  const mergedTrailers = { ...prTrailers, ...commitTrailers };

  if (tagExists(version)) {
    throw new Error(`Tag ${version} already exists; refusing duplicate auto-release.`);
  }
  assertMonotonicReleaseVersion(version, listTags ? listTags() : []);

  checkReleaseNotesPolicy({ version, notesDir, readNotes });

  const prerelease = version.includes('-');
  const run_gates = mergedTrailers.run_gates ?? 'auto';
  return {
    shouldRelease: true,
    version,
    prerelease,
    base_tag: mergedTrailers.base_tag ?? '',
    run_gates,
    publish_docker: mergedTrailers.publish_docker ?? 'auto',
    full_desktop_matrix: mergedTrailers.full_desktop_matrix ?? 'auto',
    draft: mergedTrailers.draft ?? false,
    force_full_ci: !(prerelease && run_gates === 'false'),
    source,
    prNumber,
  };
}

function ghApiJson(endpoint) {
  return JSON.parse(
    execFileSync('gh', ['api', endpoint], {
      encoding: 'utf8',
      timeout: 20000,
      maxBuffer: 4 * 1024 * 1024,
      stdio: ['ignore', 'pipe', 'pipe'],
    })
  );
}

function gitTagExists(version) {
  try {
    execFileSync('git', ['ls-remote', '--exit-code', '--tags', 'origin', `refs/tags/${version}`], {
      stdio: ['ignore', 'ignore', 'ignore'],
      timeout: 20000,
    });
    return true;
  } catch (err) {
    if (err && err.status === 2) return false;
    throw new Error(`Failed to check remote tag refs/tags/${version}: ${err.message}`);
  }
}

function listRemoteReleaseTags() {
  const stdout = execFileSync('git', ['ls-remote', '--tags', '--refs', 'origin', 'refs/tags/v*'], {
    encoding: 'utf8',
    timeout: 20000,
    maxBuffer: 4 * 1024 * 1024,
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  const tags = [];
  for (const line of stdout.split(/\r?\n/)) {
    const tab = line.indexOf('\t');
    if (tab === -1) continue;
    const ref = line.slice(tab + 1).trim();
    if (ref.startsWith('refs/tags/')) {
      tags.push(ref.slice('refs/tags/'.length));
    }
  }
  return tags;
}

function formatOutputs(res) {
  if (!res.shouldRelease) {
    return 'should_release=false\nforce_full_ci=false\n';
  }
  return [
    'should_release=true',
    `version=${res.version}`,
    `prerelease=${res.prerelease}`,
    `base_tag=${res.base_tag}`,
    `run_gates=${res.run_gates}`,
    `publish_docker=${res.publish_docker}`,
    `full_desktop_matrix=${res.full_desktop_matrix}`,
    `draft=${res.draft}`,
    `force_full_ci=${res.force_full_ci}`,
  ].join('\n') + '\n';
}

function isMainModule(metaUrl) {
  if (!process.argv[1]) return false;
  const normalize = (p) => (process.platform === 'win32' ? p.toLowerCase() : p);
  try {
    return normalize(realpathSync(process.argv[1])) === normalize(realpathSync(fileURLToPath(metaUrl)));
  } catch {
    return normalize(path.resolve(process.argv[1])) === normalize(fileURLToPath(metaUrl));
  }
}

if (isMainModule(import.meta.url)) {
  const args = process.argv.slice(2);
  if (args[0] === '--check-version') {
    const version = args[1] ?? '';
    try {
      const { highestExisting } = assertMonotonicReleaseVersion(version, listRemoteReleaseTags());
      console.log(
        highestExisting
          ? `Verified monotonic release version ${version} (> ${highestExisting}).`
          : `Verified release version ${version} (no prior tags).`
      );
      process.exit(0);
    } catch (err) {
      console.error(`::error::${err.message}`);
      process.exit(1);
    }
  }

  const repo = process.env.GITHUB_REPOSITORY;
  const sha = process.env.GITHUB_SHA;
  const eventPath = process.env.GITHUB_EVENT_PATH;
  const event = eventPath ? JSON.parse(readFileSync(eventPath, 'utf8')) : {};
  const headCommitMessage = process.env.HEAD_COMMIT_MESSAGE ?? event.head_commit?.message ?? '';
  const forced = process.env.PUSH_FORCED === 'true' || Boolean(event.forced);
  const actor = process.env.GITHUB_ACTOR ?? '';
  const allowedActorsRaw = process.env.AUTO_RELEASE_ACTORS ?? '';

  try {
    const res = resolveAutoRelease({
      sha,
      headCommitMessage,
      actor,
      forced,
      allowedActorsRaw,
      fetchPull: repo ? (num) => ghApiJson(`repos/${repo}/pulls/${num}`) : null,
      fetchPullsForCommit: repo ? (commitSha) => ghApiJson(`repos/${repo}/commits/${commitSha}/pulls`) : null,
      tagExists: gitTagExists,
      listTags: listRemoteReleaseTags,
    });
    const out = formatOutputs(res);
    if (process.env.GITHUB_OUTPUT) {
      appendFileSync(process.env.GITHUB_OUTPUT, out);
    }
    if (res.shouldRelease) {
      console.log(
        `Auto-release matched ${res.version} (source=${res.source}${res.prNumber ? ` #${res.prNumber}` : ''}, prerelease=${res.prerelease}, draft=${res.draft}, base_tag=${res.base_tag || 'auto'}, docker=${res.publish_docker}, full_matrix=${res.full_desktop_matrix}, gates=${res.run_gates})`
      );
    } else {
      console.log(`Skipping auto-release: ${res.reason}`);
    }
    process.stdout.write(out);
  } catch (err) {
    console.error(`::error::${err.message}`);
    process.exit(1);
  }
}
