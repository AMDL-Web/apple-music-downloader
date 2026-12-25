// Checks that Ready PRs touching visible UI surfaces (Desktop, Console, Site)
// embed real visual evidence in the PR body (or declare an explicit
// `<!-- no-visual-change: <reason> -->` waiver for non-visual internal edits).
import { readFileSync, realpathSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const TEST_OR_FIXTURE_RE = /(?:^|\/)(?:testdata\/|.*_test\.go$|.*\.(?:test|spec)\.[cm]?[jt]sx?$)/i;
const MARKDOWN_IMAGE_RE = /!\[[^\]]*\]\(\s*https?:\/\/[^)\s]+/i;
const HTML_MEDIA_RE = /<(?:img|video)\b[^>]*\bsrc\s*=\s*(?:"https?:\/\/[^"\s]+"|'https?:\/\/[^'\s]+')/i;
const GITHUB_ATTACHMENT_RE = /https:\/\/github\.com\/user-attachments\/assets\/[0-9a-f-]+/i;
const NO_VISUAL_CHANGE_RE = /<!--\s*no-visual-change\s*:\s*([\s\S]*?)-->/i;

export function classifyUiSurface(filename) {
  const path = String(filename || '').trim().replace(/^\/+/, '');
  if (!path || TEST_OR_FIXTURE_RE.test(path)) {
    return null;
  }
  if (/^apps\/desktop\/internal\/ui\/.+\.(?:go|ttf|otf|woff2?|svg|png)$/i.test(path)) {
    return 'Desktop';
  }
  if (/^apps\/desktop\/internal\/widgets\/.+\.go$/i.test(path)) {
    return 'Desktop';
  }
  if (/^apps\/desktop\/locales\/.+\.(?:json|go)$/i.test(path)) {
    return 'Desktop';
  }
  if (/^apps\/console\/static\//i.test(path) && !/\.md$/i.test(path)) {
    return 'Console';
  }
  if (/^apps\/site\//i.test(path) && !/(?:^|\/)(?:serve\.mjs|[^/]+\.md)$/i.test(path)) {
    return 'Site';
  }
  return null;
}

export function stripMarkdownCode(text) {
  const lines = String(text || '').split(/\r?\n/);
  const kept = [];
  let fenceChar = '';
  let fenceLen = 0;

  for (const line of lines) {
    const trimmed = line.replace(/^ {0,3}/, '');
    if (!fenceChar) {
      const open = /^(`{3,}|~{3,})/.exec(trimmed);
      if (open && !(open[1][0] === '`' && trimmed.slice(open[1].length).includes('`'))) {
        fenceChar = open[1][0];
        fenceLen = open[1].length;
        continue;
      }
      kept.push(line);
    } else {
      const close = new RegExp(`^${fenceChar}{${fenceLen},}[ \\t]*$`);
      if (close.test(trimmed)) {
        fenceChar = '';
        fenceLen = 0;
      }
    }
  }

  // Strip inline backtick code spans without crossing paragraph breaks.
  const joined = kept.join('\n');
  let out = '';
  let i = 0;
  while (i < joined.length) {
    if (joined[i] !== '`') {
      out += joined[i];
      i += 1;
      continue;
    }
    let ticks = 0;
    while (i + ticks < joined.length && joined[i + ticks] === '`') {
      ticks += 1;
    }
    const paraEnd = joined.indexOf('\n\n', i + ticks);
    const limit = paraEnd === -1 ? joined.length : paraEnd;
    let closeAt = -1;
    let j = i + ticks;
    while (j < limit) {
      if (joined[j] !== '`') {
        j += 1;
        continue;
      }
      let run = 0;
      while (j + run < limit && joined[j + run] === '`') {
        run += 1;
      }
      if (run === ticks) {
        closeAt = j;
        break;
      }
      j += run;
    }
    if (closeAt !== -1) {
      out += ' ';
      i = closeAt + ticks;
    } else {
      out += joined.slice(i, i + ticks);
      i += ticks;
    }
  }
  return out;
}

export function stripHtmlComments(text) {
  const input = String(text || '');
  let out = '';
  let cursor = 0;
  while (cursor < input.length) {
    const start = input.indexOf('<!--', cursor);
    if (start === -1) {
      out += input.slice(cursor);
      break;
    }
    out += input.slice(cursor, start);
    const end = input.indexOf('-->', start + 4);
    if (end === -1) {
      break;
    }
    cursor = end + 3;
  }
  return out;
}

export function extractNoVisualChangeReason(body) {
  const match = NO_VISUAL_CHANGE_RE.exec(stripMarkdownCode(body));
  if (!match) return null;
  const reason = match[1].trim();
  return reason.length > 0 ? reason : null;
}

export function hasVisualEvidence(body) {
  const visible = stripHtmlComments(stripMarkdownCode(body));
  return (
    MARKDOWN_IMAGE_RE.test(visible) ||
    HTML_MEDIA_RE.test(visible) ||
    GITHUB_ATTACHMENT_RE.test(visible)
  );
}

export function evaluateUiEvidence({ files = [], body = '', draft = false }) {
  const touched = [];
  const surfaces = [];
  const seenSurfaces = new Set();

  for (const rawFile of files) {
    const surface = classifyUiSurface(rawFile);
    if (!surface) continue;
    touched.push(rawFile);
    if (!seenSurfaces.has(surface)) {
      seenSurfaces.add(surface);
      surfaces.push(surface);
    }
  }

  if (touched.length === 0) {
    return {
      ok: true,
      status: 'not_applicable',
      surfaces,
      touched,
      message: 'No visible UI surface files changed.',
    };
  }

  if (draft) {
    return {
      ok: true,
      status: 'deferred_draft',
      surfaces,
      touched,
      message: `Draft PR touches ${surfaces.join(', ')} (${touched.length} file(s)); visual evidence check deferred until Ready for Review.`,
    };
  }

  const waiver = extractNoVisualChangeReason(body);
  if (waiver) {
    return {
      ok: true,
      status: 'waived',
      surfaces,
      touched,
      waiver,
      message: `Visual evidence waived for ${surfaces.join(', ')}: ${waiver}`,
    };
  }

  if (hasVisualEvidence(body)) {
    return {
      ok: true,
      status: 'verified',
      surfaces,
      touched,
      message: `Visual evidence found in PR description for ${surfaces.join(', ')} (${touched.length} UI file(s)).`,
    };
  }

  const sample = touched.slice(0, 8).join(', ') + (touched.length > 8 ? `, +${touched.length - 8} more` : '');
  return {
    ok: false,
    status: 'missing_evidence',
    surfaces,
    touched,
    message: [
      `PR touches visible UI (${surfaces.join(', ')}: ${sample}) but its description has no embedded screenshot/video.`,
      'Embed real-data visual evidence in `## UI / Visual Evidence` (e.g. Markdown image `![alt](https://...)` or `<img>`/`<video>`),',
      'or add `<!-- no-visual-change: <reason> -->` if the edit does not change visible UI.',
    ].join(' '),
  };
}

async function fetchJson(url, token) {
  const res = await fetch(url, {
    headers: {
      Accept: 'application/vnd.github+json',
      Authorization: `Bearer ${token}`,
      'X-GitHub-Api-Version': '2022-11-28',
      'User-Agent': 'amdl-pr-ui-evidence',
    },
  });
  if (!res.ok) {
    const text = await res.text();
    throw new Error(`GitHub API ${res.status} for ${url}: ${text.slice(0, 300)}`);
  }
  return res.json();
}

async function fetchPrFiles(apiBase, repo, prNumber, token) {
  const files = [];
  for (let page = 1; page <= 30; page += 1) {
    const url = `${apiBase}/repos/${repo}/pulls/${prNumber}/files?per_page=100&page=${page}`;
    const batch = await fetchJson(url, token);
    if (!Array.isArray(batch) || batch.length === 0) break;
    for (const item of batch) {
      if (item && typeof item.filename === 'string') {
        files.push(item.filename);
      }
    }
    if (batch.length < 100) break;
  }
  return files;
}

async function main() {
  const token = process.env.GITHUB_TOKEN || '';
  const eventPath = process.env.GITHUB_EVENT_PATH || '';
  const apiBase = (process.env.GITHUB_API_URL || 'https://api.github.com').replace(/\/+$/, '');
  if (!token) throw new Error('GITHUB_TOKEN is required');
  if (!eventPath) throw new Error('GITHUB_EVENT_PATH is required');

  const event = JSON.parse(readFileSync(eventPath, 'utf8'));
  const prNumber = Number(event?.pull_request?.number);
  const repo = String(event?.repository?.full_name || process.env.GITHUB_REPOSITORY || '').trim();
  if (!Number.isInteger(prNumber) || prNumber <= 0 || !repo) {
    throw new Error('Missing pull_request.number or repository.full_name in event payload');
  }

  // Re-fetch live PR metadata so manual re-runs always evaluate the latest body and draft state.
  const [pr, files] = await Promise.all([
    fetchJson(`${apiBase}/repos/${repo}/pulls/${prNumber}`, token),
    fetchPrFiles(apiBase, repo, prNumber, token),
  ]);

  const result = evaluateUiEvidence({
    files,
    body: pr?.body ?? '',
    draft: Boolean(pr?.draft),
  });

  if (result.ok) {
    console.log(`[pr-ui-evidence] OK (${result.status}): ${result.message}`);
    return;
  }

  console.error(`::error::${result.message}`);
  process.exit(1);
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
  main().catch((err) => {
    console.error(`::error::pr-ui-evidence failed: ${err?.message || err}`);
    process.exit(1);
  });
}
