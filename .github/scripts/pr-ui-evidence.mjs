// Checks that Ready PRs touching visible UI surfaces (Desktop, Console, Site)
// embed real visual evidence in the PR body (or declare an explicit
// `<!-- no-visual-change: <reason> -->` waiver for non-visual internal edits).
import { readFileSync } from 'node:fs';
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
  if (/^apps\/desktop\/internal\/ui\/.+\.go$/i.test(path)) {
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

export function stripHtmlComments(text) {
  return String(text || '').replace(/<!--[\s\S]*?-->/g, '');
}

export function extractNoVisualChangeReason(body) {
  const match = NO_VISUAL_CHANGE_RE.exec(String(body || ''));
  if (!match) return null;
  const reason = match[1].trim();
  return reason.length > 0 ? reason : null;
}

export function hasVisualEvidence(body) {
  const visible = stripHtmlComments(body);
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
    body: pr?.body ?? event?.pull_request?.body ?? '',
    draft: Boolean(pr?.draft ?? event?.pull_request?.draft),
  });

  if (result.ok) {
    console.log(`[pr-ui-evidence] OK (${result.status}): ${result.message}`);
    return;
  }

  console.error(`::error::${result.message}`);
  process.exit(1);
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  main().catch((err) => {
    console.error(`::error::pr-ui-evidence failed: ${err?.message || err}`);
    process.exit(1);
  });
}
