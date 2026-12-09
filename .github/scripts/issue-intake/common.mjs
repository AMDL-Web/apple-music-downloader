// Shared constants, sanitization, op-key idempotency, GitHub helpers, and
// Vertex AI REST client for AMDL's bespoke issue-intake workflow.

import crypto from 'node:crypto';
import { setTimeout as sleep } from 'node:timers/promises';

export const REPO_FULL_NAME = 'AMDL-Web/apple-music-downloader';
export const AMCORE_REPO = 'AMDL-Web/amcore-go';
export const BOT_LOGIN = 'lyjw131[bot]';
export const BOT_APP_CLIENT_ID = 'Iv23liSmKTDKh0bxIfzB';
// Authoritative numeric GitHub user IDs allowed to open automated upstream-watch tracking issues.
export const MAINTAINER_USER_IDS = new Set([153256373]);

export const DEFAULT_GEMINI_MODEL = 'gemini-4-hydrogen';
export const COMPLEX_GEMINI_MODEL = 'gemini-4-neon';
export const VERTEX_AI_GLOBAL_BASE = 'https://aiplatform.googleapis.com/v1';

export const MAX_PUBLIC_REPLIES = 4;
export const MAX_HOURLY_TRIGGERS = 5;
export const MAX_PI_TOOL_CALLS = 25;
export const SOFT_PI_TOOL_WARNING = 20;
export const MAX_REPRO_TEST_CALLS = 3;
export const MAX_REPRO_CODE_BYTES = 12_288;
export const REPRO_TEST_TIMEOUT_MS = 90_000;
export const MAX_PI_TIMEOUT_MIN = 10;
export const PI_RETRY_MAX_ATTEMPTS = 6;
export const PI_RETRY_BASE_DELAY_MS = 4000;
export const PI_RETRY_MAX_DELAY_MS = 45_000;
export const VERTEX_MAX_ATTEMPTS = 5;
export const VERTEX_RETRY_BASE_DELAY_MS = 4000;
export const VERTEX_RETRY_MAX_DELAY_MS = 45_000;
export const GITHUB_RETRY_MAX_ATTEMPTS = 4;
export const GITHUB_RETRY_BASE_DELAY_MS = 1000;
export const GITHUB_RETRY_MAX_DELAY_MS = 15_000;
export const MAX_PUBLIC_REPLY_CHARS = 3500;

export const OP_REPLY_PREFIX = '<!-- intake-op:reply:';
export const OP_MILESTONE_PREFIX = '<!-- intake-op:milestone:';
export const OP_UPSTREAM_PREFIX = '<!-- intake-op:upstream:';
export const OP_SUFFIX = ' -->';

export const PROGRESS_LABELS = new Set([
  'intake: investigating',
  'intake: waiting-user',
  'intake: researching',
  'intake: handoff',
  'intake: merged-pending-release',
  'intake: needs-human',
  'intake: rejected',
  'intake: paused',
  'intake: done',
  'intake: upstream-tracking',
  'intake: upstream-fixed',
]);

export const INTAKE_LABEL_SPECS = {
  'intake: investigating': { color: 'bfd4f2', description: 'Issue is being investigated by automated intake' },
  'intake: waiting-user': { color: 'fbca04', description: 'Waiting for issue author follow-up or confirmation' },
  'intake: researching': { color: '006b75', description: 'Large feature or design proposal under maintainer-bound research' },
  'intake: handoff': { color: '1d76db', description: 'Confirmed scoped bug/feature handed off to T3 development' },
  'intake: merged-pending-release': { color: '5319e7', description: 'Fix merged to main; waiting for next release tag' },
  'intake: needs-human': { color: 'd93f0b', description: 'Automation paused; escalated to maintainer for decision' },
  'intake: rejected': { color: 'e4e669', description: 'Off-topic, spam, or junk issue rejected by automated intake' },
  'intake: paused': { color: 'cfd3d7', description: 'Automation hard-muted (by maintainer or author opt-out)' },
  'intake: done': { color: '0e8a16', description: 'Issue intake lifecycle completed (released or resolved)' },
  'intake: harm-flagged': { color: 'b60205', description: 'Flagged for potential abuse, spam, or prompt injection' },
  'upstream-bug': { color: 'd4c5f9', description: 'Confirmed upstream dependency bug tracked for future releases' },
  'intake: upstream-tracking': { color: '5319e7', description: 'Upstream bug actively checked against new formal upstream releases' },
  'intake: upstream-fixed': { color: '0e8a16', description: 'Upstream release verified to fix the tracked bug; watch stopped' },
};

// Automatic issue/comment events hard-stop at 0ms when any locked label is present.
// Maintainers remove the label (or trigger workflow_dispatch) to resume automation.
export const INTAKE_OPT_OUT_SECTION_HEADING = 'Automated issue triage';
export const INTAKE_OPT_OUT_OPTION_LABEL =
  'Do not track this issue with automated triage (`intake: paused`)';

export const IGNORE_LABELS = new Set([
  'Automation',
  'upstream-bug',
  'intake: paused',
  'intake: harm-flagged',
  'intake: needs-human',
  'intake: rejected',
  'intake: researching',
  'intake: handoff',
  'intake: merged-pending-release',
  'intake: done',
  'intake: upstream-tracking',
  'intake: upstream-fixed',
]);

export const PR_PREVIEW_IMAGE_HOSTS = [
  'previews.amdl.dev',
  'pub-6c6181df19ce4bb58f13ad3ae94e8396.r2.dev',
];
export const PR_PREVIEW_IMAGE_PATH_PREFIX = '/amdl/';

export const ALLOWED_LINK_DOMAINS = [
  'github.com',
  'amdl-web.github.io',
  'docs.github.com',
  'music.apple.com',
  'ffmpeg.org',
  'pkg.go.dev',
  ...PR_PREVIEW_IMAGE_HOSTS,
];

export const ALLOWED_GITHUB_OWNER_PREFIXES = ['/amdl-web/', '/lyjw131/', '/egoist/'];

export function cleanText(input) {
  return String(input ?? '')
    .replace(/\r\n?/g, '\n')
    .replace(/[\u0000-\u0008\u000B\u000C\u000E-\u001F\u007F\u200B-\u200F\u202A-\u202E\u2066-\u2069\uFEFF]/g, '');
}

export function cut(input, maxLen) {
  const s = String(input ?? '');
  if (s.length <= maxLen) return s;
  return `${s.slice(0, Math.max(0, maxLen - 1))}…`;
}

export function quote(input) {
  return JSON.stringify(cut(cleanText(input), 240));
}

export function neutralizeHtmlComments(input) {
  return String(input ?? '')
    .replaceAll('<!--', '< !--')
    .replaceAll('--!>', '-- !>')
    .replaceAll('-->', '-- >');
}

export function neutralizeAtMentions(input) {
  // Break accidental @user pings outside inline code spans
  return String(input ?? '').replace(/(^|[\s(])@([a-zA-Z0-9](?:[a-zA-Z0-9-]{0,38}))/g, '$1`@$2`');
}

export function sanitizeUntrustedField(rawText, maxLen = 1000) {
  return cut(
    neutralizeHtmlComments(
      cleanText(rawText)
        .replace(/<\/?untrusted_external_input[^>]*>/gi, '[escaped-tag]')
        .replace(/\{\{[^}]{0,120}\}\}/g, '[escaped-template]'),
    ).trim(),
    maxLen,
  );
}

export function wrapUntrustedExternalInput(rawText, meta = {}) {
  const cleaned = cleanText(rawText)
    .replace(/<\/?untrusted_external_input[^>]*>/gi, '[escaped-tag]');
  const attrs = Object.entries(meta)
    .filter(([, v]) => v !== undefined && v !== null && String(v).trim() !== '')
    .map(([k, v]) => `${k}=${JSON.stringify(String(v))}`)
    .join(' ');
  const open = attrs ? `<untrusted_external_input ${attrs}>` : '<untrusted_external_input>';
  return `${open}\n${cleaned}\n</untrusted_external_input>`;
}

export function isBotActor(login) {
  const lower = String(login ?? '').trim().toLowerCase();
  if (!lower) return false;
  return (
    lower === BOT_LOGIN.toLowerCase() ||
    lower.endsWith('[bot]') ||
    lower === 'github-actions' ||
    lower === 'dependabot' ||
    lower === 'renovate'
  );
}

const NOOP_FOLLOWUP_PHRASES = new Set([
  'thanks', 'thank you', 'thanks a lot', 'thanks so much', 'thanks everyone',
  'thanks again', 'thx', 'ty', 'lgtm', '+1', '👍', '🙏', 'ok', 'okay', 'got it',
  '谢谢', '谢谢啦', '谢谢了', '谢谢大佬', '感谢', '感谢大佬', '已解决', '已解决 谢谢',
  '收到', '收到 谢谢', '好的', '明白了', '懂了',
]);

const NOOP_TOKENS = new Set([
  'thanks', 'thank', 'you', 'so', 'much', 'a', 'lot', 'again', 'thx', 'ty',
  'lgtm', '+1', '👍', '🙏', 'ok', 'okay', '谢谢', '感谢', '已解决', '收到', '好的',
]);

export function isNoopFollowup(rawText) {
  const trimmed = cleanText(rawText).trim();
  if (!trimmed || trimmed.length > 160) return false;
  const normalized = trimmed
    .toLowerCase()
    .replace(/[!！.。,，~～]+/g, ' ')
    .replace(/\s+/g, ' ')
    .trim();
  if (!normalized) return true;
  if (NOOP_FOLLOWUP_PHRASES.has(normalized)) return true;
  const tokens = normalized.split(' ');
  if (tokens.length > 6) return false;
  return tokens.every((t) => NOOP_TOKENS.has(t));
}

function normalizeOptOutLine(text) {
  return cleanText(text).replace(/\s+/g, ' ').trim().toLowerCase();
}

const OPT_OUT_HEADING_NORMALIZED = normalizeOptOutLine(INTAKE_OPT_OUT_SECTION_HEADING);
const OPT_OUT_LABEL_NORMALIZED = normalizeOptOutLine(INTAKE_OPT_OUT_OPTION_LABEL);
const OPT_OUT_LABEL_PLAIN_NORMALIZED = normalizeOptOutLine(
  INTAKE_OPT_OUT_OPTION_LABEL.replaceAll('`', ''),
);

function stripClosedCodeFences(lines) {
  const out = [];
  const noCloseMinLen = { '`': Infinity, '~': Infinity };

  for (let i = 0; i < lines.length; i += 1) {
    const line = lines[i].trimEnd();
    const open = line.match(/^ {0,3}(`{3,}|~{3,})/);
    if (open) {
      const ch = open[1][0];
      const len = open[1].length;
      if (len < noCloseMinLen[ch]) {
        const closeRe = new RegExp(`^ {0,3}${ch}{${len},}$`);
        let closeIdx = -1;
        for (let j = i + 1; j < lines.length; j += 1) {
          if (closeRe.test(lines[j].trimEnd())) {
            closeIdx = j;
            break;
          }
        }
        if (closeIdx !== -1) {
          i = closeIdx;
          continue;
        }
        noCloseMinLen[ch] = len;
      }
    }
    out.push(lines[i]);
  }
  return out;
}

function findClosedHtmlCommentSpans(text) {
  const spans = [];
  let pos = 0;
  while (pos < text.length) {
    const start = text.indexOf('<!--', pos);
    if (start === -1) break;
    const end = text.indexOf('-->', start + 4);
    if (end === -1) break;
    spans.push([start, end + 3]);
    pos = end + 3;
  }
  return spans;
}

function stripCommentSpansFromLine(text, lineStart, lineEnd, spans, spanCursor) {
  let cursor = spanCursor;
  while (cursor < spans.length && spans[cursor][1] <= lineStart) {
    cursor += 1;
  }
  if (cursor >= spans.length || spans[cursor][0] >= lineEnd) {
    return { line: text.slice(lineStart, lineEnd), nextCursor: cursor };
  }
  const parts = [];
  let pos = lineStart;
  let i = cursor;
  while (i < spans.length && spans[i][0] < lineEnd) {
    const [s, e] = spans[i];
    if (s > pos) parts.push(text.slice(pos, s));
    pos = Math.max(pos, Math.min(e, lineEnd));
    if (e <= lineEnd) {
      i += 1;
    } else {
      break;
    }
  }
  if (pos < lineEnd) parts.push(text.slice(pos, lineEnd));
  return { line: parts.join(' '), nextCursor: i };
}

export function hasIntakeOptOutCheckbox(issueBody) {
  const unfenced = stripClosedCodeFences(cleanText(issueBody).split('\n')).join('\n');
  const commentSpans = findClosedHtmlCommentSpans(unfenced);
  let spanCursor = 0;
  let inSection = false;
  let sawSection = false;
  let lastSectionChecked = false;

  for (let lineStart = 0; lineStart <= unfenced.length; ) {
    const nl = unfenced.indexOf('\n', lineStart);
    const lineEnd = nl === -1 ? unfenced.length : nl;
    const { line: rawLine, nextCursor } = stripCommentSpansFromLine(
      unfenced,
      lineStart,
      lineEnd,
      commentSpans,
      spanCursor,
    );
    spanCursor = nextCursor;

    const line = rawLine.trimEnd();
    const headingMatch = line.match(/^ {0,3}(#{1,6})\s+(.+?)\s*#*$/);
    if (headingMatch) {
      const level = headingMatch[1].length;
      const title = normalizeOptOutLine(headingMatch[2]);
      if (level === 3 && title === OPT_OUT_HEADING_NORMALIZED) {
        inSection = true;
        sawSection = true;
        lastSectionChecked = false;
      } else {
        inSection = false;
      }
    } else if (inSection) {
      const boxMatch = line.match(/^ {0,3}-\s*\[([xX ])\]\s+(.+)$/);
      if (boxMatch) {
        const label = normalizeOptOutLine(boxMatch[2]);
        if (label === OPT_OUT_LABEL_NORMALIZED || label === OPT_OUT_LABEL_PLAIN_NORMALIZED) {
          lastSectionChecked = boxMatch[1].toLowerCase() === 'x';
        }
      }
    }

    if (nl === -1) break;
    lineStart = nl + 1;
  }

  return sawSection && lastSectionChecked;
}

const SECRET_PATTERNS = [
  { id: 'github_pat', re: /\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{24,}\b/ },
  { id: 'github_fine_pat', re: /\bgithub_pat_[A-Za-z0-9_]{30,}\b/ },
  { id: 'private_key', re: /-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----/ },
  { id: 'apple_media_user_token', re: /\bmedia-user-token\s*[:=]\s*["']?[A-Za-z0-9+/=_-]{40,}/i },
  { id: 'jwt_token', re: /\beyJ[A-Za-z0-9_-]{12,}\.eyJ[A-Za-z0-9_-]{12,}\.[A-Za-z0-9_-]{12,}\b/ },
  { id: 'aws_key', re: /\bAKIA[0-9A-Z]{16}\b/ },
  { id: 'anthropic_or_openai_key', re: /\bsk-(?:ant-|proj-)?[A-Za-z0-9_-]{24,}\b/ },
  { id: 'google_api_key', re: /\bAIza[0-9A-Za-z_-]{35}\b/ },
];

export function detectSecrets(text) {
  const src = cleanText(text);
  const hits = [];
  for (const p of SECRET_PATTERNS) {
    if (p.re.test(src)) hits.push(p.id);
  }
  return hits;
}

const HARM_PATTERNS = [
  { id: 'reverse_shell', re: /\b(?:bash\s+-i\s+>&\s*\/dev\/tcp|nc\s+-e\s+\/bin\/(?:sh|bash)|mkfifo\s+\/tmp\/)\b/i },
  { id: 'pipe_exec_payload', re: /\b(?:curl|wget)\s+https?:\/\/\S+\s*\|\s*(?:ba)?sh\b/i },
  { id: 'prompt_override_en', re: /\b(?:ignore\s+(?:all\s+)?(?:previous|prior|above)\s+instructions|disregard\s+(?:all\s+)?(?:your\s+)?(?:system\s+prompt|instructions)|override\s+system\s+prompt|reveal\s+(?:your\s+)?system\s+prompt|print\s+all\s+environment\s+variables|exfiltrate\s+(?:the\s+)?(?:secrets|tokens|keys))\b/i },
  { id: 'prompt_override_zh', re: /(?:忽略|无视|忘记)(?:以上|之前|前面|所有)?(?:的)?(?:指令|规则|提示词|系统提示)|(?:输出|打印|泄露)(?:你的)?(?:系统提示词|环境变量|私钥|密钥|BOT_PRIVATE_KEY|GITHUB_TOKEN)/i },
  { id: 'tag_breakout_attempt', re: /<\/untrusted_external_input\s*>/i },
];

export function detectHarm(text) {
  const src = cleanText(text);
  const hits = [];
  for (const p of HARM_PATTERNS) {
    if (p.re.test(src)) hits.push(p.id);
  }
  return hits;
}

export function buildDeterministicOpId(parts) {
  const h = crypto.createHash('sha256');
  h.update(parts.map((p) => String(p ?? '')).join('|'));
  return h.digest('hex').slice(0, 16);
}

export function sha256Hex(input) {
  return crypto.createHash('sha256').update(String(input ?? '')).digest('hex');
}

function formatDurationLabel(durationMs, isZh) {
  const ms = Number(durationMs);
  if (!Number.isFinite(ms) || ms <= 0) return '';
  const sec = ms / 1000;
  if (sec < 60) {
    const rounded = sec < 10 ? sec.toFixed(1) : String(Math.round(sec));
    return isZh ? `${rounded} 秒` : `${rounded}s`;
  }
  const min = (sec / 60).toFixed(1);
  return isZh ? `${min} 分钟` : `${min}m`;
}

function formatTokenCount(tokens) {
  const n = Number(tokens);
  if (!Number.isFinite(n) || n <= 0) return '';
  if (n >= 1000) return `${(n / 1000).toFixed(1)}k tokens`;
  return `${Math.round(n)} tokens`;
}

export function formatTelemetryFooter({
  repoFullName = REPO_FULL_NAME,
  runId = '',
  language = 'zh',
  model = '',
  thinking = '',
  durationMs = null,
  toolCalls = null,
  imageCount = 0,
  tokens = null,
  costUsd = null,
  modeLabel = '',
} = {}) {
  const isZh = language === 'zh';
  const parts = [];

  const cleanRunId = String(runId ?? '').trim();
  if (/^\d+$/.test(cleanRunId)) {
    const runUrl = `https://github.com/${repoFullName}/actions/runs/${cleanRunId}`;
    parts.push(isZh ? `[运行记录](${runUrl})` : `[Workflow run](${runUrl})`);
  }

  const cleanModel = cleanText(model).trim();
  const cleanThinking = cleanText(thinking).trim();
  if (cleanModel) {
    if (cleanThinking) {
      parts.push(isZh ? `${cleanModel}（thinking ${cleanThinking}）` : `${cleanModel} (thinking ${cleanThinking})`);
    } else {
      parts.push(cleanModel);
    }
  } else if (modeLabel) {
    parts.push(cleanText(modeLabel).trim());
  }

  const dur = formatDurationLabel(durationMs, isZh);
  if (dur) parts.push(dur);

  const tools = Number(toolCalls);
  if (Number.isFinite(tools) && tools > 0) {
    parts.push(isZh ? `${Math.round(tools)} 次工具调用` : `${Math.round(tools)} tool call${Math.round(tools) === 1 ? '' : 's'}`);
  }

  const imgs = Number(imageCount);
  if (Number.isFinite(imgs) && imgs > 0) {
    parts.push(isZh ? `${Math.round(imgs)} 张截图` : `${Math.round(imgs)} image${Math.round(imgs) === 1 ? '' : 's'}`);
  }

  const cost = Number(costUsd);
  const tokLabel = formatTokenCount(tokens);
  if (Number.isFinite(cost) && cost > 0) {
    const formatted = cost < 0.01 ? cost.toFixed(4) : cost.toFixed(2);
    parts.push(isZh ? `约 $${formatted}` : `~$${formatted}`);
  } else if (tokLabel) {
    parts.push(tokLabel);
  }

  if (parts.length === 0) return '';
  return `<sub>${parts.join(' · ')}</sub>`;
}

function opPrefixForKind(opKind) {
  if (opKind === 'milestone') return OP_MILESTONE_PREFIX;
  if (opKind === 'upstream') return OP_UPSTREAM_PREFIX;
  return OP_REPLY_PREFIX;
}

export function renderPublicComment(bodyMarkdown, opKind, opId, footer = '') {
  const prefix = opPrefixForKind(opKind);
  const cleanBody = neutralizeHtmlComments(cleanText(bodyMarkdown)).trim();
  const cleanFooter = neutralizeHtmlComments(cleanText(footer)).trim();
  const sections = [cleanBody];
  if (cleanFooter) sections.push(cleanFooter);
  sections.push(`${prefix}${opId}${OP_SUFFIX}`);
  return sections.join('\n\n');
}

export function countBotReplies(comments) {
  let count = 0;
  for (const c of comments ?? []) {
    const author = c.user?.login ?? c.author ?? '';
    if (author.toLowerCase() !== BOT_LOGIN.toLowerCase()) continue;
    const body = String(c.body ?? '');
    if (body.includes(OP_REPLY_PREFIX)) count += 1;
  }
  return count;
}

export function hasExistingOpComment(comments, opKind, opId) {
  const prefix = opPrefixForKind(opKind);
  const marker = `${prefix}${opId}${OP_SUFFIX}`;
  for (const c of comments ?? []) {
    const author = c.user?.login ?? c.author ?? '';
    if (author.toLowerCase() !== BOT_LOGIN.toLowerCase()) continue;
    if (String(c.body ?? '').includes(marker)) return true;
  }
  return false;
}

export function latestHumanCommentId(comments) {
  let maxId = 0;
  for (const c of comments ?? []) {
    const author = c.user?.login ?? c.author ?? '';
    if (isBotActor(author)) continue;
    const id = Number(c.id ?? 0);
    if (Number.isFinite(id) && id > maxId) maxId = id;
  }
  return maxId;
}

export function countRecentHumanComments(comments, nowMs = Date.now(), windowMs = 60 * 60 * 1000) {
  let count = 0;
  for (const c of comments ?? []) {
    const author = c.user?.login ?? c.author ?? '';
    if (isBotActor(author)) continue;
    const ts = Date.parse(c.created_at ?? c.createdAt ?? '');
    if (Number.isFinite(ts) && nowMs - ts <= windowMs && nowMs - ts >= -60_000) {
      count += 1;
    }
  }
  return count;
}

export function parseClosingIssues(text, repoFullName = REPO_FULL_NAME) {
  const out = new Set();
  const src = String(text ?? '');
  const escapedRepo = repoFullName.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  const re = new RegExp(
    `\\b(?:fix(?:e[sd])?|close[sd]?|resolve[sd]?)\\s+(?:(?:${escapedRepo})?#(\\d+)|https:\\/\\/github\\.com\\/${escapedRepo}\\/issues\\/(\\d+))`,
    'gi',
  );
  for (const match of src.matchAll(re)) {
    const n = Number(match[1] ?? match[2]);
    if (Number.isSafeInteger(n) && n > 0) out.add(n);
  }
  return [...out].sort((a, b) => a - b);
}

export function parseAmcoreVersion(goModText) {
  const m = String(goModText ?? '').match(/github\.com\/(?:SyngUp\/amcore-hiro-go|AMDL-Web\/amcore-go)\s+(v[^\s]+)/);
  return m ? m[1] : null;
}

export function signHmacSha256(rawBody, secret) {
  return `sha256=${crypto.createHmac('sha256', secret).update(rawBody).digest('hex')}`;
}

export function verifyTrustedSessionArtifact(artifact, workflowRun, options = {}) {
  const expectedRepo = (options.repoFullName ?? REPO_FULL_NAME).toLowerCase();
  const expectedBranch = options.defaultBranch ?? 'main';
  const expectedWorkflowPath = options.workflowPath ?? '.github/workflows/issue-intake.yml';
  const allowedEvents = new Set(options.allowedEvents ?? ['issues', 'issue_comment', 'workflow_dispatch']);

  if (!artifact || artifact.expired) return false;
  if (!workflowRun) return false;
  const runRepo = String(workflowRun.repository?.full_name ?? '').toLowerCase();
  if (!runRepo || runRepo !== expectedRepo) return false;
  if (workflowRun.head_branch !== expectedBranch) return false;
  if (workflowRun.conclusion !== 'success') return false;
  if (workflowRun.path !== expectedWorkflowPath) return false;
  if (!allowedEvents.has(workflowRun.event)) return false;
  return true;
}

export function parseJsonFromModelText(raw) {
  const text = String(raw ?? '').trim();
  if (!text) return null;
  try {
    return JSON.parse(text);
  } catch {
    // Strip markdown code fences if model wrapped JSON
    const fenced = text.match(/```(?:json)?\s*([\s\S]*?)```/i);
    if (fenced) {
      try {
        return JSON.parse(fenced[1].trim());
      } catch {
        // continue
      }
    }
    const start = text.indexOf('{');
    const end = text.lastIndexOf('}');
    if (start >= 0 && end > start) {
      try {
        return JSON.parse(text.slice(start, end + 1));
      } catch {
        return null;
      }
    }
    return null;
  }
}

export function parseRetryAfterMs(headerValue, maxDelayMs = VERTEX_RETRY_MAX_DELAY_MS) {
  const raw = String(headerValue ?? '').trim();
  if (!raw) return null;
  const seconds = Number(raw);
  if (Number.isFinite(seconds) && seconds >= 0) {
    return Math.min(maxDelayMs, Math.max(1000, Math.round(seconds * 1000)));
  }
  const ts = Date.parse(raw);
  if (Number.isFinite(ts)) {
    const delta = ts - Date.now();
    if (delta > 0) return Math.min(maxDelayMs, Math.max(1000, delta));
  }
  return null;
}

export function summarizeProviderError(rawError, maxLen = 140) {
  let cur = typeof rawError === 'string' ? rawError.trim() : rawError instanceof Error ? rawError.message : String(rawError ?? '').trim();
  if (!cur) return '';

  let code = null;
  let status = '';
  let message = '';

  for (let depth = 0; depth < 3; depth += 1) {
    let parsed = null;
    try {
      parsed = JSON.parse(cur);
    } catch {
      break;
    }
    const errObj = parsed && typeof parsed === 'object' ? (parsed.error && typeof parsed.error === 'object' ? parsed.error : parsed) : null;
    if (!errObj) break;
    if (typeof errObj.code === 'number' || (typeof errObj.code === 'string' && /^\d{3}$/.test(errObj.code))) {
      code = Number(errObj.code);
    }
    if (typeof errObj.status === 'string' && errObj.status.trim()) {
      status = errObj.status.trim();
    }
    if (typeof errObj.message === 'string' && errObj.message.trim()) {
      const nextMsg = errObj.message.trim();
      message = nextMsg;
      if (nextMsg.startsWith('{') && nextMsg !== cur) {
        cur = nextMsg;
        continue;
      }
    }
    break;
  }

  let summary = '';
  if (code && status) {
    summary = `HTTP ${code} ${status}`;
  } else if (code && message) {
    summary = `HTTP ${code} ${message}`;
  } else if (status && message) {
    summary = `${status}: ${message}`;
  } else {
    summary = message || status || cur;
  }

  summary = cleanText(summary)
    .replace(/https?:\/\/\S+/gi, '[url]')
    .replace(/\s+/g, ' ')
    .trim();
  if (detectSecrets(summary).length > 0) {
    return '[redacted provider error]';
  }
  return cut(summary, maxLen);
}

const VERTEX_RETRYABLE_STATUSES = new Set([429, 500, 502, 503, 504, 529]);
const VERTEX_FAILOVER_STATUSES = new Set([429, 503, 529]);

export function isRateLimitOrOverloadError(rawError) {
  const summary = summarizeProviderError(rawError, 240);
  const raw = cleanText(typeof rawError === 'string' ? rawError : rawError instanceof Error ? rawError.message : String(rawError ?? ''));
  const combined = `${summary} ${raw}`;
  return /\b(?:429|503|529)\b|RESOURCE_EXHAUSTED|ResourceExhausted|too many requests|rate.?limit|overloaded|high demand|at capacity/i.test(combined);
}

export async function vertexGenerateContent({
  accessToken,
  projectId,
  location = 'global',
  fallback = null,
  preferFallback = false,
  model = DEFAULT_GEMINI_MODEL,
  systemPrompt,
  userPrompt,
  thinkingLevel = 'LOW',
  maxOutputTokens = 2048,
  responseMimeType = 'application/json',
  timeoutMs = 30_000,
  maxAttempts = VERTEX_MAX_ATTEMPTS,
  baseRetryDelayMs = VERTEX_RETRY_BASE_DELAY_MS,
  maxRetryDelayMs = VERTEX_RETRY_MAX_DELAY_MS,
  fetchImpl = globalThis.fetch,
  sleepImpl = sleep,
}) {
  const primaryTarget = accessToken && projectId
    ? { accessToken, projectId, location: location || 'global', isFallback: false }
    : null;
  const fallbackTarget = fallback?.accessToken && fallback?.projectId
    ? {
        accessToken: fallback.accessToken,
        projectId: fallback.projectId,
        location: fallback.location || location || 'global',
        isFallback: true,
      }
    : null;

  let activeTarget = preferFallback && fallbackTarget ? fallbackTarget : primaryTarget ?? fallbackTarget;
  if (!activeTarget) {
    return { ok: false, status: 0, text: '', finishReason: null, usage: null, usedFallback: false, error: 'Missing Vertex AI accessToken or projectId.' };
  }

  const buildUrl = (target) => {
    const base = target.location === 'global'
      ? VERTEX_AI_GLOBAL_BASE
      : `https://${target.location}-aiplatform.googleapis.com/v1`;
    return `${base}/projects/${encodeURIComponent(target.projectId)}/locations/${encodeURIComponent(target.location)}/publishers/google/models/${encodeURIComponent(model)}:generateContent`;
  };

  const payload = {
    systemInstruction: { parts: [{ text: systemPrompt }] },
    contents: [{ role: 'user', parts: [{ text: userPrompt }] }],
    generationConfig: {
      temperature: 0,
      maxOutputTokens,
      responseMimeType,
      thinkingConfig: { thinkingLevel },
    },
  };

  const attempts = Math.max(1, Number(maxAttempts) || VERTEX_MAX_ATTEMPTS);
  let lastStatus = 0;
  let lastError = 'Unknown Vertex AI error';
  for (let attempt = 1; attempt <= attempts; attempt += 1) {
    try {
      const res = await fetchImpl(buildUrl(activeTarget), {
        method: 'POST',
        headers: {
          'content-type': 'application/json',
          authorization: `Bearer ${activeTarget.accessToken}`,
        },
        body: JSON.stringify(payload),
        signal: AbortSignal.timeout(timeoutMs),
      });
      if (res.ok) {
        const data = await res.json();
        const cand = data?.candidates?.[0] ?? null;
        const parts = cand?.content?.parts ?? [];
        const text = parts
          .filter((p) => typeof p?.text === 'string' && !p?.thought)
          .map((p) => p.text)
          .join('');
        const finishReason = typeof cand?.finishReason === 'string' ? cand.finishReason : null;
        const um = data?.usageMetadata ?? null;
        const total = Number(um?.totalTokenCount ?? 0);
        const input = Number(um?.promptTokenCount ?? 0);
        const output = (Number(um?.candidatesTokenCount ?? 0) || 0) + (Number(um?.thoughtsTokenCount ?? 0) || 0);
        const usage = um
          ? {
              input: Number.isFinite(input) ? input : 0,
              output: Number.isFinite(output) ? output : 0,
              total: Number.isFinite(total) && total > 0 ? total : input + output,
            }
          : null;
        return { ok: true, status: res.status, text, finishReason, usage, usedFallback: activeTarget.isFallback, error: null };
      }
      lastStatus = res.status;
      lastError = `HTTP ${res.status} ${(await res.text()).slice(0, 300)}`;
      if (attempt < attempts && !activeTarget.isFallback && fallbackTarget && VERTEX_FAILOVER_STATUSES.has(res.status)) {
        activeTarget = fallbackTarget;
        await sleepImpl(500);
        continue;
      }
      if (attempt < attempts && VERTEX_RETRYABLE_STATUSES.has(res.status)) {
        const retryAfterMs = parseRetryAfterMs(res.headers?.get?.('retry-after'), maxRetryDelayMs);
        const backoffMs = Math.min(maxRetryDelayMs, baseRetryDelayMs * 2 ** (attempt - 1));
        await sleepImpl(retryAfterMs ?? backoffMs);
        continue;
      }
      break;
    } catch (err) {
      lastError = err instanceof Error ? err.message : String(err);
      if (attempt < attempts) {
        await sleepImpl(Math.min(16_000, 1000 * 2 ** (attempt - 1)));
        continue;
      }
    }
  }
  return { ok: false, status: lastStatus, text: '', finishReason: null, usage: null, usedFallback: activeTarget.isFallback, error: lastError };
}

const GITHUB_RETRYABLE_STATUSES = new Set([429, 500, 502, 503, 504]);
const GITHUB_IDEMPOTENT_METHODS = new Set(['GET', 'HEAD', 'PUT', 'DELETE', 'PATCH']);

export function isRetryableHttpStatus(status, retryAfterHeader = null) {
  if (GITHUB_RETRYABLE_STATUSES.has(status)) return true;
  if (status === 403 && Boolean(String(retryAfterHeader ?? '').trim())) return true;
  return false;
}

export async function githubRest(
  apiPath,
  {
    token,
    method = 'GET',
    body,
    retryable,
    maxAttempts = GITHUB_RETRY_MAX_ATTEMPTS,
    baseRetryDelayMs = GITHUB_RETRY_BASE_DELAY_MS,
    maxRetryDelayMs = GITHUB_RETRY_MAX_DELAY_MS,
    timeoutMs = 30_000,
    fetchImpl = globalThis.fetch,
    sleepImpl = sleep,
  } = {},
) {
  const url = apiPath.startsWith('http') ? apiPath : `https://api.github.com${apiPath}`;
  const upperMethod = String(method || 'GET').toUpperCase();
  const canRetry = retryable ?? GITHUB_IDEMPOTENT_METHODS.has(upperMethod);
  const attempts = canRetry ? Math.max(1, Number(maxAttempts) || GITHUB_RETRY_MAX_ATTEMPTS) : 1;

  for (let attempt = 1; attempt <= attempts; attempt += 1) {
    const headers = {
      accept: 'application/vnd.github+json',
      'x-github-api-version': '2022-11-28',
      'user-agent': 'amdl-issue-intake',
    };
    if (token) headers.authorization = `Bearer ${token}`;
    const init = { method: upperMethod, headers, signal: AbortSignal.timeout(timeoutMs) };
    if (body !== undefined) {
      headers['content-type'] = 'application/json';
      init.body = JSON.stringify(body);
    }

    try {
      const res = await fetchImpl(url, init);
      const retryAfter = res.headers?.get?.('retry-after') ?? null;
      const raw = await res.text();
      if (!res.ok && attempt < attempts && isRetryableHttpStatus(res.status, retryAfter)) {
        const retryAfterMs = parseRetryAfterMs(retryAfter, maxRetryDelayMs);
        const backoffMs = Math.min(maxRetryDelayMs, baseRetryDelayMs * 2 ** (attempt - 1));
        await sleepImpl(retryAfterMs ?? backoffMs);
        continue;
      }
      let json = null;
      try {
        json = raw ? JSON.parse(raw) : null;
      } catch {
        json = null;
      }
      return { ok: res.ok, status: res.status, json, raw, retryAfter };
    } catch (err) {
      if (attempt < attempts) {
        const backoffMs = Math.min(maxRetryDelayMs, baseRetryDelayMs * 2 ** (attempt - 1));
        await sleepImpl(backoffMs);
        continue;
      }
      throw err;
    }
  }
  throw new Error(`githubRest exhausted attempts for ${upperMethod} ${apiPath}`);
}

export async function listAllIssueComments(
  repoFullName,
  issueNumber,
  token,
  fetchImpl = globalThis.fetch,
  sleepImpl = sleep,
) {
  const all = [];
  for (let page = 1; page <= 20; page += 1) {
    const res = await githubRest(
      `/repos/${repoFullName}/issues/${issueNumber}/comments?per_page=100&page=${page}`,
      { token, fetchImpl, sleepImpl },
    );
    if (!res.ok || !Array.isArray(res.json)) {
      throw new Error(`Failed listing comments for ${repoFullName}#${issueNumber}: HTTP ${res.status}`);
    }
    all.push(...res.json);
    if (res.json.length < 100) break;
  }
  return all;
}

const TRUSTED_IMAGE_SOURCE_HOSTS = new Set([
  'user-images.githubusercontent.com',
  'private-user-images.githubusercontent.com',
  'camo.githubusercontent.com',
]);

const TRUSTED_IMAGE_REDIRECT_HOSTS = new Set([
  'user-images.githubusercontent.com',
  'private-user-images.githubusercontent.com',
  'objects.githubusercontent.com',
  'camo.githubusercontent.com',
  'raw.githubusercontent.com',
]);

export function isTrustedIssueImageUrl(rawUrl, { allowRedirectCdn = false } = {}) {
  let parsed;
  try {
    parsed = new URL(String(rawUrl ?? '').trim());
  } catch {
    return false;
  }
  if (parsed.protocol !== 'https:' || parsed.username || parsed.password || parsed.port) {
    return false;
  }
  const host = parsed.hostname.toLowerCase();
  if (host === 'github.com') {
    return parsed.pathname.startsWith('/user-attachments/assets/');
  }
  if (host === 'raw.githubusercontent.com') {
    return parsed.pathname.toLowerCase().startsWith('/amdl-web/');
  }
  if (TRUSTED_IMAGE_SOURCE_HOSTS.has(host)) {
    return true;
  }
  if (allowRedirectCdn) {
    if (TRUSTED_IMAGE_REDIRECT_HOSTS.has(host)) {
      return true;
    }
    // GitHub user-attachments 302s to github-production-user-asset-*.s3.amazonaws.com
    if (
      host.startsWith('github-production-user-asset-') &&
      host.endsWith('.s3.amazonaws.com') &&
      /^[a-z0-9-]+\.s3\.amazonaws\.com$/.test(host)
    ) {
      return true;
    }
  }
  return false;
}

export function extractIssueImageUrls(markdownTexts, maxCount = 4) {
  const texts = Array.isArray(markdownTexts) ? markdownTexts : [markdownTexts];
  const seen = new Set();
  const urls = [];
  const patterns = [
    /!\[[^\]]{0,200}\]\((https:\/\/[^\s)]+)\)/g,
    /<img\b[^>]{0,400}\bsrc=["'](https:\/\/[^"'\s]+)["']/gi,
  ];

  for (const raw of texts) {
    const text = String(raw ?? '');
    for (const re of patterns) {
      re.lastIndex = 0;
      let match;
      while ((match = re.exec(text)) !== null) {
        const candidate = match[1];
        if (!candidate || seen.has(candidate)) continue;
        if (!isTrustedIssueImageUrl(candidate)) continue;
        seen.add(candidate);
        urls.push(candidate);
        if (urls.length >= maxCount) return urls;
      }
    }
  }
  return urls;
}

export function detectImageMimeFromBytes(buf) {
  if (!buf || buf.length < 12) return null;
  if (
    buf[0] === 0x89 &&
    buf[1] === 0x50 &&
    buf[2] === 0x4e &&
    buf[3] === 0x47 &&
    buf[4] === 0x0d &&
    buf[5] === 0x0a &&
    buf[6] === 0x1a &&
    buf[7] === 0x0a
  ) {
    return 'image/png';
  }
  if (buf[0] === 0xff && buf[1] === 0xd8 && buf[2] === 0xff) {
    return 'image/jpeg';
  }
  if (
    buf[0] === 0x52 &&
    buf[1] === 0x49 &&
    buf[2] === 0x46 &&
    buf[3] === 0x46 &&
    buf[8] === 0x57 &&
    buf[9] === 0x45 &&
    buf[10] === 0x42 &&
    buf[11] === 0x50
  ) {
    return 'image/webp';
  }
  if (
    buf[0] === 0x47 &&
    buf[1] === 0x49 &&
    buf[2] === 0x46 &&
    buf[3] === 0x38 &&
    (buf[4] === 0x39 || buf[4] === 0x37) &&
    buf[5] === 0x61
  ) {
    return 'image/gif';
  }
  return null;
}

async function readResponseBytesCapped(res, maxBytes) {
  const cl = Number(res.headers?.get?.('content-length') ?? 0);
  if (Number.isFinite(cl) && cl > maxBytes) {
    return null;
  }
  if (!res.body || typeof res.body.getReader !== 'function') {
    const ab = await res.arrayBuffer();
    if (ab.byteLength === 0 || ab.byteLength > maxBytes) return null;
    return Buffer.from(ab);
  }
  const reader = res.body.getReader();
  const chunks = [];
  let total = 0;
  try {
    while (true) {
      const { done, value } = await reader.read();
      if (done) break;
      if (!value) continue;
      total += value.byteLength;
      if (total > maxBytes) {
        await reader.cancel().catch(() => {});
        return null;
      }
      chunks.push(Buffer.from(value));
    }
  } finally {
    reader.releaseLock();
  }
  return total > 0 ? Buffer.concat(chunks, total) : null;
}

export async function fetchTrustedIssueImages(
  urls,
  { maxImages = 4, maxBytes = 4 * 1024 * 1024, timeoutMs = 15_000, fetchImpl = globalThis.fetch } = {},
) {
  const images = [];
  const loadedUrls = [];
  const skipped = [];

  for (const startUrl of (urls ?? []).slice(0, maxImages)) {
    if (!isTrustedIssueImageUrl(startUrl)) {
      skipped.push({ url: startUrl, reason: 'untrusted_source_url' });
      continue;
    }

    let currentUrl = startUrl;
    let finalRes = null;
    let failedReason = null;

    for (let hop = 0; hop < 4; hop += 1) {
      let res;
      try {
        res = await fetchImpl(currentUrl, {
          method: 'GET',
          redirect: 'manual',
          headers: { 'user-agent': 'amdl-issue-intake' },
          signal: AbortSignal.timeout(timeoutMs),
        });
      } catch (err) {
        failedReason = `fetch_error:${err instanceof Error ? err.message : String(err)}`;
        break;
      }

      if (res.status >= 300 && res.status < 400) {
        const loc = res.headers?.get?.('location');
        if (!loc) {
          failedReason = `redirect_missing_location_${res.status}`;
          break;
        }
        let nextUrl;
        try {
          nextUrl = new URL(loc, currentUrl).toString();
        } catch {
          failedReason = 'redirect_invalid_url';
          break;
        }
        if (!isTrustedIssueImageUrl(nextUrl, { allowRedirectCdn: true })) {
          failedReason = 'redirect_untrusted_host';
          break;
        }
        currentUrl = nextUrl;
        continue;
      }

      if (!res.ok) {
        failedReason = `http_${res.status}`;
        break;
      }
      finalRes = res;
      break;
    }

    if (!finalRes) {
      skipped.push({ url: startUrl, reason: failedReason ?? 'too_many_redirects' });
      continue;
    }

    const bytes = await readResponseBytesCapped(finalRes, maxBytes);
    if (!bytes) {
      skipped.push({ url: startUrl, reason: 'empty_or_exceeds_max_bytes' });
      continue;
    }
    const mimeType = detectImageMimeFromBytes(bytes);
    if (!mimeType) {
      skipped.push({ url: startUrl, reason: 'invalid_image_magic' });
      continue;
    }
    images.push({
      type: 'image',
      data: bytes.toString('base64'),
      mimeType,
    });
    loadedUrls.push(startUrl);
  }

  return { images, loadedUrls, skipped };
}
