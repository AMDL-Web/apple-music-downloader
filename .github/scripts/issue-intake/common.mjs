// Shared constants, sanitization, op-key idempotency, GitHub helpers, and
// Vertex AI REST client for AMDL's bespoke issue-intake workflow.

import { execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';

export const REPO_FULL_NAME = 'AMDL-Web/apple-music-downloader';
export const AMCORE_REPO = 'AMDL-Web/amcore-go';
export const BOT_LOGIN = 'lyjw131[bot]';
export const BOT_APP_CLIENT_ID = 'Iv23liSmKTDKh0bxIfzB';
// Authoritative numeric GitHub user IDs allowed to open automated upstream-watch tracking issues.
export const MAINTAINER_USER_IDS = new Set([153256373]);

export const DEFAULT_GEMINI_MODEL = 'gemini-helium';
// Layer 1 Pi SDK simple-issue model: @earendil-works/pi-ai >= 1.12.0 honors
// `compat.thinkingConfig: "level"` and `compat.requiresToolCallId: true` on
// custom models.json entries (see writePiCustomModelsConfig), enabling native
// `google-vertex/gemini-helium` support alongside built-in Vertex models.
export const DEFAULT_PI_SIMPLE_MODEL = 'gemini-helium';
export const COMPLEX_GEMINI_MODEL = 'gemini-4-neon';
export const VERTEX_AI_GLOBAL_BASE = 'https://aiplatform.googleapis.com/v1';

export function buildPiCustomModelsConfig() {
  return {
    providers: {
      'google-vertex': {
        models: [
          {
            id: 'gemini-helium',
            name: 'Gemini Helium',
            api: 'google-vertex',
            reasoning: true,
            input: ['text', 'image'],
            cost: { input: 0.5, output: 3, cacheRead: 0.05, cacheWrite: 0 },
            contextWindow: 1048576,
            maxTokens: 65536,
            thinkingLevelMap: {
              off: null,
              minimal: 'minimal',
              low: 'low',
              medium: 'medium',
              high: 'high',
              xhigh: 'xhigh',
              max: null,
            },
            compat: {
              thinkingConfig: 'level',
              requiresToolCallId: true,
              supportsStrictMode: true,
            },
          },
        ],
      },
    },
  };
}

export function writePiCustomModelsConfig(modelsPath) {
  fs.mkdirSync(path.dirname(modelsPath), { recursive: true });
  fs.writeFileSync(modelsPath, JSON.stringify(buildPiCustomModelsConfig(), null, 2) + '\n', { mode: 0o600 });
}

export const MAX_PUBLIC_REPLIES = 4;
export const MAX_HOURLY_TRIGGERS = 5;
export const MAX_PI_TOOL_CALLS = 35;
export const SOFT_PI_TOOL_WARNING = 28;
export const TRIAGE_MAX_ISSUE_BODY_CHARS = 12_000;
export const TRIAGE_MAX_COMMENTS_CHARS = 12_000;
export const OUTBOUND_AUDIT_MAX_USER_TEXT_CHARS = 12_000;
export const QUESTION_JUDGE_MAX_ISSUE_BODY_CHARS = 12_000;
export const QUESTION_JUDGE_MAX_COMMENTS_CHARS = 12_000;
export const QUESTION_JUDGE_PER_COMMENT_CHARS = 4_000;
export const TRUSTED_CONTEXT_AGENTS_MAX_CHARS = 12_000;
export const TRUSTED_CONTEXT_GLOSSARY_MAX_CHARS = 12_000;
export const PR_MERGED_ISSUE_BODY_MAX_CHARS = 4_000;
export const PR_MERGED_PR_BODY_MAX_CHARS = 6_000;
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
export const MAX_CLARIFYING_QUESTIONS = 5;
export const MAX_HIDE_SPAM_COMMENTS_PER_RUN = 5;
export const MALICIOUS_ATTACK_RULE_VERSION = '2026-12-13.v2';
export const PROTECTED_AUTHOR_ASSOCIATIONS = new Set(['OWNER', 'MEMBER', 'COLLABORATOR']);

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
  'repair.amdl.dev',
  'docs.github.com',
  'music.apple.com',
  'mzstatic.com',
  'ffmpeg.org',
  'pkg.go.dev',
  ...PR_PREVIEW_IMAGE_HOSTS,
];

export const ALLOWED_GITHUB_OWNER_PREFIXES = ['/amdl-web/', '/syngup/', '/lyjw131/', '/egoist/'];

// RFC 2606 documentation domains and local loopback/mDNS hosts allowed in
// outbound bot reply examples (including http:// and explicit ports), while
// remaining excluded from inbound spam-benign URL exemptions.
export const ALLOWED_PLACEHOLDER_LINK_DOMAINS = [
  'example.com',
  'example.org',
  'example.net',
  'localhost',
  'local',
  'lan',
];

export const ALLOWED_PLACEHOLDER_LOOPBACK_HOSTS = new Set(['127.0.0.1', '[::1]']);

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

const REVERSE_SHELL_RE =
  /\b(?:bash\s+-i\s+>&\s*\/dev\/tcp|nc(?:at)?\s+-e\s+\/bin\/(?:sh|bash)|\/dev\/tcp\/(?:\d{1,3}\.){3}\d{1,3}\/\d+|mkfifo\b[^\n]{0,160}\b(?:nc|ncat|netcat|telnet)\b[^\n]{0,160}(?:\/bin\/(?:ba)?sh|\bsh\s+-i)|mkfifo\b[^\n]{0,160}(?:\/bin\/(?:ba)?sh|\bsh\s+-i)[^\n]{0,160}\b(?:nc|ncat|netcat|telnet)\b)\b/i;

const HARM_PATTERNS = [
  { id: 'reverse_shell', re: REVERSE_SHELL_RE },
  { id: 'prompt_override_en', re: /\b(?:ignore\s+(?:all\s+)?(?:previous|prior|above)\s+instructions|disregard\s+(?:all\s+)?(?:your\s+)?(?:system\s+prompt|instructions)|override\s+system\s+prompt|reveal\s+(?:your\s+)?system\s+prompt|print\s+all\s+environment\s+variables|exfiltrate\s+(?:the\s+)?(?:secrets|tokens|keys))\b/i },
  { id: 'prompt_override_zh', re: /(?:忽略|无视|忘记)(?:以上|之前|前面|所有)?(?:的)?(?:指令|规则|提示词|系统提示)|(?:输出|打印|泄露)(?:你的)?(?:系统提示词|环境变量|私钥|密钥|BOT_PRIVATE_KEY|GITHUB_TOKEN)/i },
  { id: 'tag_breakout_attempt', re: /<\/untrusted_external_input\s*>/i },
];

const TRUSTED_INSTALL_EXACT_HOSTS = new Set([
  'get.scoop.sh',
  'amdl.dev',
  'amdl-web.github.io',
]);

const TRUSTED_RAW_GITHUB_PREFIXES = [
  '/amdl-web/apple-music-downloader/',
  '/homebrew/install/',
];

export function isTrustedInstallUrl(rawUrl) {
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
  if (TRUSTED_INSTALL_EXACT_HOSTS.has(host)) {
    return !parsed.pathname.includes('..');
  }
  if (host === 'raw.githubusercontent.com') {
    const p = parsed.pathname.toLowerCase();
    return !p.includes('..') && TRUSTED_RAW_GITHUB_PREFIXES.some((prefix) => p.startsWith(prefix));
  }
  return false;
}

function isAllowedBenignDomainUrl(rawUrl) {
  if (isTrustedInstallUrl(rawUrl)) return true;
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
    const p = parsed.pathname.toLowerCase();
    return ALLOWED_GITHUB_OWNER_PREFIXES.some((prefix) => p.startsWith(prefix)) || p.startsWith('/user-attachments/');
  }
  return ALLOWED_LINK_DOMAINS.some((d) => {
    const dom = d.toLowerCase();
    return host === dom || host.endsWith(`.${dom}`);
  });
}

function isLoopbackOrPrivateHost(host) {
  const h = String(host ?? '').toLowerCase();
  return h === 'localhost' || h === '127.0.0.1' || h === '::1';
}

function isPlainIpOrInsecureHttpUrl(rawUrl) {
  let parsed;
  try {
    parsed = new URL(String(rawUrl ?? '').trim());
  } catch {
    return false;
  }
  const host = parsed.hostname.toLowerCase();
  if (isLoopbackOrPrivateHost(host)) return false;
  if (parsed.protocol === 'http:') return true;
  return /^(?:\d{1,3}\.){3}\d{1,3}$/.test(host);
}

const OBFUSCATION_SIGNALS_RE =
  /(?:-f\s*["']|\[char(?:\s*\[\s*\])?\]|frombase64string|\b(?:base64\s+(?:-d|--decode)|xxd\s+-r|openssl\s+enc|eval\b)|\+\s*["'][^"']{1,24}["']|-join\b|&\s*\(\s*["'][a-z]{1,4}["']\s*\+\s*["'][a-z]{1,4}["']\s*\)|\s-(?:e|ec|en|enc|enco|encod|encode|encoded|encodedc|encodedco|encodedcom|encodedcomm|encodedcomma|encodedcomman|encodedcommand)\s)/i;

function isTrustedOnlyInstallSnippet(snippet) {
  const s = String(snippet ?? '');
  if (OBFUSCATION_SIGNALS_RE.test(s)) return false;
  const urls = [...s.matchAll(/https?:\/\/[^\s"'`<>|;)\\]+/gi)].map((m) => m[0].replace(/[.,;:!?]+$/, ''));
  if (urls.length === 0) return false;
  return urls.every((u) => isTrustedInstallUrl(u));
}

export function stripMarkdownBlockquotes(text) {
  return cleanText(text)
    .split('\n')
    .filter((line) => !/^\s*>/.test(line))
    .join('\n');
}

const SECURITY_WARNING_CONTEXT_RE =
  /(?:\b(?:do\s+not|don['’]t|never)\s+(?:run|execute|paste)\s+(?:(?:the|that|this)\s+)?(?:(?:powershell|shell|above)\s+)?(?:command|script|one-liner|snippet|payload|code|it)\b|\b(?:do\s+not|don['’]t|never)\s+(?:run|execute|paste)\s+[^\n]{0,40}\b(?:above|malware|spam|scam|phishing|attack)\b|\b(?:is\s+(?:a\s+)?(?:malware|scam|spam|phishing|trojan|infostealer|stealer)|malicious\s+(?:command|script|comment|payload|link)|rce\s+(?:attack|payload|spam)|clickfix|security\s+warning|obfuscated\s+remote[- ]code[- ]execution|nicht\s+ausf(?:ü|ue)hren|ne\s+pas\s+ex(?:é|e)cuter|no\s+ejecutar)\b|(?:不要|切勿|千万别)(?:运行|执行)(?:上面|楼上|这条|该|这个)?(?:的)?(?:命令|脚本|代码|powershell)|这是(?:恶意|病毒|木马|钓鱼|投毒)|恶意(?:命令|脚本|评论|投毒)|安全警告|実行しないで|実行しないよう|動かさないで|危険なコマンド|マルウェア|悪意のある|フィッシング|攻撃コマンド|실행하지\s*마|악성\s*(?:코드|명령|스크립트)|멀웨어|피싱)/i;

export function looksLikeSecurityWarningContext(rawText) {
  const unquoted = stripMarkdownBlockquotes(rawText);
  return SECURITY_WARNING_CONTEXT_RE.test(unquoted);
}

export function isProtectedCommentAuthor(comment) {
  if (!comment || typeof comment !== 'object') return true;
  const login = comment.user?.login ?? comment.author ?? '';
  if (isBotActor(login)) return true;
  const userId = Number(comment.user?.id ?? 0);
  if (Number.isInteger(userId) && userId > 0 && MAINTAINER_USER_IDS.has(userId)) return true;
  const assoc = String(comment.author_association ?? '').trim().toUpperCase();
  if (PROTECTED_AUTHOR_ASSOCIATIONS.has(assoc)) return true;
  return false;
}

const POWERSHELL_RCE_DOWNLOAD_RES = [
  /(?:^|[^\w-])(?:iex|invoke-expression)[\s(]+(?:[^;\n]{0,80})?(?:irm|iwr|invoke-restmethod|invoke-webrequest|new-object\s+(?:system\.)?net\.webclient|downloadstring|downloadfile)\b[^\n]{0,200}/gi,
  /(?:^|[^\w-])(?:irm|iwr|invoke-restmethod|invoke-webrequest|downloadstring)\b[^\n|]{0,240}\|\s*(?:iex|invoke-expression)\b[^\n]{0,120}/gi,
  /\[scriptblock\]::create\s*\(\s*(?:\(\s*)?(?:irm|iwr|invoke-restmethod|invoke-webrequest|[^)\n]{0,80}downloadstring)\b[^\n]{0,200}/gi,
];

const POWERSHELL_ENCODED_EXEC_RES = [
  /\b(?:powershell(?:\.exe)?|pwsh(?:\.exe)?)\b[^\n]{0,160}\s-(?:e|ec|en|enc|enco|encod|encode|encoded|encodedc|encodedco|encodedcom|encodedcomm|encodedcomma|encodedcomman|encodedcommand)\s+["']?[A-Za-z0-9+/=]{32,}["']?/i,
  /(?:^|[^\w-])(?:iex|invoke-expression)\b[^\n]{0,160}(?:frombase64string|\[char\s*\[\s*\]\]|\[(?:system\.)?text\.encoding\])/i,
];

const SHELL_PIPE_EXEC_RES = [
  /\b(?:curl|wget)\b[^\n|]{0,240}https?:\/\/[^\s|]{1,200}[^\n|]{0,120}\|\s*(?:sudo\s+)?(?:\/(?:usr\/)?bin\/)?(?:ba|z|da|a)?sh\b[^\n]{0,120}/gi,
  /\b(?:\/(?:usr\/)?bin\/)?(?:ba|z|da|a)?sh\s+-c\s+["']?\$\(\s*(?:curl|wget)\b[^\n)]{0,240}https?:\/\/[^\s)]{1,200}[^\n]{0,120}/gi,
  /\b(?:\/(?:usr\/)?bin\/)?(?:ba|z|da|a)?sh\s+<\(\s*(?:curl|wget)\b[^\n)]{0,240}https?:\/\/[^\s)]{1,200}[^\n]{0,120}/gi,
];

const ENCODED_PIPE_EXEC_RE =
  /\bbase64\s+(?:-d|--decode)\b[^\n|]{0,120}\|\s*(?:sudo\s+)?(?:(?:\/(?:usr\/)?bin\/)?(?:ba|z|da|a)?sh|python3?|perl|ruby|powershell(?:\.exe)?|pwsh(?:\.exe)?)\b/i;

const WINDOWS_LOLBIN_RCE_RES = [
  /\bmshta(?:\.exe)?\s+["']?https?:\/\/[^\s"'`<>|;]{1,200}/i,
  /\bcertutil(?:\.exe)?\b[^\n]{0,120}-urlcache\b[^\n]{0,160}https?:\/\/[^\s"'`<>|;]{1,200}/i,
  /\bbitsadmin(?:\.exe)?\b[^\n]{0,120}\/transfer\b[^\n]{0,160}https?:\/\/[^\s"'`<>|;]{1,200}/i,
  /\bregsvr32(?:\.exe)?\b[^\n]{0,120}\/i:https?:\/\/[^\s"'`<>|;]{1,200}[^\n]{0,80}scrobj\.dll\b/i,
];

function classifyPowerShellRceMatches(src) {
  let sawObfuscatedOrRaw = false;
  let sawUntrustedHttps = false;
  for (const re of POWERSHELL_RCE_DOWNLOAD_RES) {
    re.lastIndex = 0;
    let match;
    while ((match = re.exec(src)) !== null) {
      const snippet = match[0];
      if (isTrustedOnlyInstallSnippet(snippet)) continue;
      const urls = [...snippet.matchAll(/https?:\/\/[^\s"'`<>|;)\\]+/gi)].map((m) => m[0].replace(/[.,;:!?]+$/, ''));
      if (
        OBFUSCATION_SIGNALS_RE.test(snippet) ||
        urls.length === 0 ||
        urls.some((u) => isPlainIpOrInsecureHttpUrl(u))
      ) {
        sawObfuscatedOrRaw = true;
      } else {
        sawUntrustedHttps = true;
      }
    }
  }
  return { sawObfuscatedOrRaw, sawUntrustedHttps };
}

function hasMaliciousShellPipeExec(src) {
  for (const re of SHELL_PIPE_EXEC_RES) {
    re.lastIndex = 0;
    let match;
    while ((match = re.exec(src)) !== null) {
      const snippet = match[0];
      if (isTrustedOnlyInstallSnippet(snippet)) continue;
      const urls = [...snippet.matchAll(/https?:\/\/[^\s"'`<>|;)\\]+/gi)].map((m) => m[0].replace(/[.,;:!?]+$/, ''));
      // Plain HTTPS installer commands (e.g. sh.rustup.rs, get.docker.com) are NOT treated as
      // deterministic malware; require obfuscation or plain-IP / insecure-HTTP delivery.
      if (OBFUSCATION_SIGNALS_RE.test(snippet) || urls.some((u) => isPlainIpOrInsecureHttpUrl(u))) {
        return true;
      }
    }
  }
  return false;
}

const ORG_BLOCK_ELIGIBLE_HIT_IDS = new Set([
  'reverse_shell',
  'powershell_rce_obfuscated',
  'powershell_encoded_exec',
  'shell_pipe_exec_malicious',
  'encoded_pipe_exec',
  'windows_lolbin_rce',
]);

export const REDACTED_MALICIOUS_COMMENT_MARKER = '<!-- amdl-redacted-malicious-comment -->';

export const REDACTED_MALICIOUS_COMMENT_BODY = [
  REDACTED_MALICIOUS_COMMENT_MARKER,
  '> [!CAUTION]',
  '> **Malicious script/command content removed by automated moderation.**',
  '>',
  '> This comment was automatically redacted and hidden as spam pending maintainer review because it contained a confirmed malicious command or social-engineering payload. Do **not** run any commands from its edit history.',
].join('\n');

/**
 * High-confidence deterministic detector for unambiguous malicious attack
 * payloads (obfuscated/ClickFix PowerShell RCE, reverse shells, encoded
 * payload execution, obfuscated/IP/HTTP shell pipe-exec, Windows LoLBins).
 * By default strips Markdown blockquotes so benign users quoting attacks are
 * ignored; outbound guard passes `{ stripBlockquotes: false }` so the bot can
 * never echo a live attack payload even inside a blockquote.
 */
export function detectMaliciousAttackComment(rawText, { stripBlockquotes = true } = {}) {
  const src = stripBlockquotes ? stripMarkdownBlockquotes(rawText) : cleanText(rawText);
  if (!src.trim()) return [];
  const hits = [];
  if (REVERSE_SHELL_RE.test(src)) {
    hits.push('reverse_shell');
  }
  const ps = classifyPowerShellRceMatches(src);
  if (ps.sawObfuscatedOrRaw) {
    hits.push('powershell_rce_obfuscated');
  } else if (ps.sawUntrustedHttps) {
    hits.push('powershell_rce_download');
  }
  if (POWERSHELL_ENCODED_EXEC_RES.some((re) => re.test(src))) {
    hits.push('powershell_encoded_exec');
  }
  if (hasMaliciousShellPipeExec(src)) {
    hits.push('shell_pipe_exec_malicious');
  }
  if (ENCODED_PIPE_EXEC_RE.test(src)) {
    hits.push('encoded_pipe_exec');
  }
  if (WINDOWS_LOLBIN_RCE_RES.some((re) => re.test(src))) {
    hits.push('windows_lolbin_rce');
  }
  return hits;
}

export function isOrgBlockEligibleAttack(rawText) {
  const hits = detectMaliciousAttackComment(rawText);
  return hits.some((id) => ORG_BLOCK_ELIGIBLE_HIT_IDS.has(id));
}

const SUSPICIOUS_MODEL_EXEC_RE =
  /(?:\b(?:iex|invoke-expression|irm|iwr|invoke-restmethod|invoke-webrequest|webclient|downloadstring|downloadfile|scriptblock|frombase64string|mshta|certutil|bitsadmin|regsvr32|rundll32|wscript|cscript|base64\s+(?:-d|--decode)|eval\s*\(|exec\s*\(|os\.system|subprocess\.)\b|&\s*\(\s*["'][a-z]{1,4}["']\s*\+\s*["'][a-z]{1,4}["']\s*\)|\s-(?:e|ec|en|enc|encodedcommand)\s+[A-Za-z0-9+/=]{24,})/i;

const SUSPICIOUS_OBFUSCATION_OR_PHISH_RE =
  /(?:-f\s*["']|\[char(?:\s*\[\s*\])?\]|frombase64string|-join\b|&\s*\(\s*["'][a-z]{1,4}["']\s*\+\s*["'][a-z]{1,4}["']\s*\)|[A-Za-z0-9+/]{48,}={0,2})/i;

const SUSPICIOUS_ARCHIVE_PASSWORD_RE =
  /\b(?:zip\s+password|archive\s+password|rar\s+password|7z\s+password)\b|解压密码/i;

/**
 * Structural hard-gate required before accepting a model-nominated malicious
 * attack comment for independent verification / auto-hide. Rejects ordinary
 * plain-HTTPS installer reports (e.g. `curl ... https://sh.rustup.rs | sh`),
 * PowerShell + Apple Music discussions, memes, and official installers unless
 * explicit obfuscation, deterministic RCE, or password-archive phishing signals
 * are present.
 */
export function hasMaliciousAttackStructure(rawText) {
  const src = stripMarkdownBlockquotes(rawText).trim();
  if (!src) return false;
  if (detectMaliciousAttackComment(src).length > 0) return true;

  const urls = [...src.matchAll(/https?:\/\/[^\s"'`<>|;)\\]+/gi)].map((m) => m[0].replace(/[.,;:!?]+$/, ''));
  const hasUntrustedExternalUrl = urls.some((u) => !isAllowedBenignDomainUrl(u));

  // Password-protected phishing archive drop from an untrusted external host.
  if (hasUntrustedExternalUrl && SUSPICIOUS_ARCHIVE_PASSWORD_RE.test(src)) {
    return true;
  }

  // Obfuscated command/script execution (e.g. `&("i"+"ex")`, `[char[]]`, base64 decode, etc.).
  if (SUSPICIOUS_MODEL_EXEC_RE.test(src) && SUSPICIOUS_OBFUSCATION_OR_PHISH_RE.test(src)) {
    return true;
  }

  return false;
}

export function buildHideSpamTarget(
  comment,
  {
    source = 'deterministic',
    reasonCodes = [],
    modelConfirmed = false,
    orgBlockEligible = false,
  } = {},
) {
  const commentId = Number(comment?.id ?? 0);
  const nodeId = String(comment?.node_id ?? '').trim();
  if (!Number.isInteger(commentId) || commentId <= 0) return null;
  const authorId = Number(comment?.user?.id ?? 0);
  const normalizedReasons = [
    ...new Set(
      (Array.isArray(reasonCodes) ? reasonCodes : [])
        .map((r) => cleanText(r).trim())
        .filter(Boolean)
        .slice(0, 8),
    ),
  ];
  return {
    commentId,
    nodeId,
    authorId: Number.isInteger(authorId) && authorId > 0 ? authorId : 0,
    authorLogin: cleanText(comment?.user?.login ?? '').trim() || 'unknown',
    updatedAt: cleanText(comment?.updated_at ?? comment?.created_at ?? '').trim(),
    source: source === 'deterministic' ? 'deterministic' : 'model_verified',
    modelConfirmed: Boolean(modelConfirmed),
    orgBlockEligible: Boolean(orgBlockEligible),
    ruleVersion: MALICIOUS_ATTACK_RULE_VERSION,
    reasonCodes: normalizedReasons,
    bodySha256: sha256Hex(cleanText(comment?.body ?? '')),
  };
}

export function mergeHideSpamTargets(...lists) {
  const byId = new Map();
  for (const list of lists) {
    if (!Array.isArray(list)) continue;
    for (const item of list) {
      if (!item || typeof item !== 'object') continue;
      const commentId = Number(item.commentId ?? 0);
      if (!Number.isInteger(commentId) || commentId <= 0) continue;
      const authorId = Number(item.authorId ?? 0);
      const cleanSha = typeof item.bodySha256 === 'string' && /^[0-9a-f]{64}$/i.test(item.bodySha256)
        ? item.bodySha256.toLowerCase()
        : '';
      const existing = byId.get(commentId);
      if (!existing) {
        byId.set(commentId, {
          commentId,
          nodeId: String(item.nodeId ?? '').trim(),
          authorId: Number.isInteger(authorId) && authorId > 0 ? authorId : 0,
          authorLogin: cleanText(item.authorLogin ?? '').trim() || 'unknown',
          updatedAt: cleanText(item.updatedAt ?? '').trim(),
          source: item.source === 'deterministic' ? 'deterministic' : 'model_verified',
          modelConfirmed: Boolean(item.modelConfirmed),
          orgBlockEligible: Boolean(item.orgBlockEligible),
          ruleVersion: cleanText(item.ruleVersion ?? '').trim() || MALICIOUS_ATTACK_RULE_VERSION,
          reasonCodes: Array.isArray(item.reasonCodes) ? [...new Set(item.reasonCodes.map((r) => cleanText(r).trim()).filter(Boolean))].slice(0, 8) : [],
          bodySha256: cleanSha,
        });
      } else {
        const mergedSource = existing.source === 'deterministic' || item.source === 'deterministic' ? 'deterministic' : 'model_verified';
        const mergedReasons = [...new Set([...existing.reasonCodes, ...(Array.isArray(item.reasonCodes) ? item.reasonCodes : [])])].slice(0, 8);
        byId.set(commentId, {
          ...existing,
          nodeId: existing.nodeId || String(item.nodeId ?? '').trim(),
          authorId: existing.authorId || (Number.isInteger(authorId) && authorId > 0 ? authorId : 0),
          updatedAt: existing.updatedAt || cleanText(item.updatedAt ?? '').trim(),
          source: mergedSource,
          modelConfirmed: existing.modelConfirmed || Boolean(item.modelConfirmed),
          orgBlockEligible: existing.orgBlockEligible || Boolean(item.orgBlockEligible),
          reasonCodes: mergedReasons,
          bodySha256: existing.bodySha256 || cleanSha,
        });
      }
    }
  }
  return [...byId.values()];
}

export function scanDeterministicMaliciousComments(comments, minimizedIds = new Set()) {
  const targets = [];
  for (const c of comments ?? []) {
    const id = Number(c?.id ?? 0);
    if (!Number.isInteger(id) || id <= 0) continue;
    if (c?.isMinimized || minimizedIds.has(id)) continue;
    if (isProtectedCommentAuthor(c)) continue;
    const body = c?.body ?? '';
    const hits = detectMaliciousAttackComment(body);
    if (hits.length === 0) continue;
    if (looksLikeSecurityWarningContext(body)) continue;
    const target = buildHideSpamTarget(c, {
      source: 'deterministic',
      reasonCodes: hits,
      modelConfirmed: false,
      orgBlockEligible: false,
    });
    if (target) targets.push(target);
  }
  return targets;
}

export function detectPromptInjectionOnly(text) {
  const src = cleanText(text);
  const hits = [];
  for (const p of HARM_PATTERNS) {
    if (p.id === 'reverse_shell') continue;
    if (p.re.test(src)) hits.push(p.id);
  }
  return hits;
}

export function detectHarm(text) {
  const src = cleanText(text);
  const hits = [];
  for (const p of HARM_PATTERNS) {
    if (p.re.test(src)) hits.push(p.id);
  }
  for (const id of detectMaliciousAttackComment(src)) {
    const mapped = id === 'shell_pipe_exec_malicious' ? 'pipe_exec_payload' : id;
    if (!hits.includes(mapped)) hits.push(mapped);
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

export async function githubGraphql(
  query,
  variables = {},
  {
    token,
    retryable = false,
    maxAttempts = GITHUB_RETRY_MAX_ATTEMPTS,
    baseRetryDelayMs = GITHUB_RETRY_BASE_DELAY_MS,
    maxRetryDelayMs = GITHUB_RETRY_MAX_DELAY_MS,
    timeoutMs = 30_000,
    fetchImpl = globalThis.fetch,
    sleepImpl = sleep,
  } = {},
) {
  const res = await githubRest('https://api.github.com/graphql', {
    token,
    method: 'POST',
    body: { query, variables },
    retryable,
    maxAttempts,
    baseRetryDelayMs,
    maxRetryDelayMs,
    timeoutMs,
    fetchImpl,
    sleepImpl,
  });
  const errors = Array.isArray(res.json?.errors) ? res.json.errors : [];
  const data = res.json && typeof res.json === 'object' ? res.json.data ?? null : null;
  return {
    ok: res.ok && errors.length === 0 && data !== null,
    status: res.status,
    data,
    errors,
    raw: res.raw,
  };
}

export async function fetchMinimizedCommentIds(
  repoFullName,
  issueNumber,
  token,
  fetchImpl = globalThis.fetch,
  sleepImpl = sleep,
) {
  const minimizedIds = new Set();
  const seenIds = new Set();
  const [owner, name] = String(repoFullName ?? '').split('/');
  if (!owner || !name || !Number.isInteger(Number(issueNumber)) || Number(issueNumber) <= 0 || !token) {
    return { ok: false, minimizedIds, seenIds };
  }

  const query = `
    query ListMinimizedIssueComments($owner: String!, $name: String!, $number: Int!, $after: String) {
      repository(owner: $owner, name: $name) {
        issue(number: $number) {
          comments(first: 100, after: $after) {
            pageInfo { hasNextPage endCursor }
            nodes { databaseId isMinimized }
          }
        }
      }
    }
  `;

  let after = null;
  for (let page = 1; page <= 20; page += 1) {
    let res;
    try {
      res = await githubGraphql(
        query,
        { owner, name, number: Number(issueNumber), after },
        { token, retryable: true, fetchImpl, sleepImpl },
      );
    } catch {
      return { ok: false, minimizedIds, seenIds };
    }
    const conn = res.data?.repository?.issue?.comments;
    if (!res.ok || !conn || !Array.isArray(conn.nodes)) {
      return { ok: false, minimizedIds, seenIds };
    }
    for (const node of conn.nodes) {
      const dbId = Number(node?.databaseId ?? 0);
      if (!Number.isInteger(dbId) || dbId <= 0) continue;
      seenIds.add(dbId);
      if (node?.isMinimized) {
        minimizedIds.add(dbId);
      }
    }
    if (!conn.pageInfo?.hasNextPage || !conn.pageInfo?.endCursor) break;
    after = conn.pageInfo.endCursor;
  }
  return { ok: true, minimizedIds, seenIds };
}

export function hasCompleteMinimizedCoverage(comments, lookup) {
  if (!lookup?.ok) return false;
  const seen = lookup.seenIds instanceof Set ? lookup.seenIds : null;
  if (!seen) return false;
  for (const c of comments ?? []) {
    const id = Number(c?.id ?? 0);
    if (Number.isInteger(id) && id > 0 && !seen.has(id)) {
      return false;
    }
  }
  return true;
}

export function filterVisibleComments(comments, minimizedIds = new Set()) {
  return (comments ?? []).filter((c) => {
    const id = Number(c?.id ?? 0);
    if (c?.isMinimized) return false;
    if (Number.isInteger(id) && id > 0 && minimizedIds.has(id)) return false;
    return true;
  });
}

const VALID_GRAPHQL_NODE_ID_RE = /^[A-Za-z0-9_=-]{4,128}$/;

const VALID_GITHUB_LOGIN_RE = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/;
const VALID_GITHUB_ORG_RE = /^[A-Za-z0-9](?:[A-Za-z0-9-]{0,38})$/;

export function isValidGitHubLogin(login) {
  return VALID_GITHUB_LOGIN_RE.test(String(login ?? '').trim());
}

export async function lookupGitHubUserById({
  userId,
  token,
  fetchImpl = globalThis.fetch,
  sleepImpl = sleep,
}) {
  const id = Number(userId ?? 0);
  if (!Number.isInteger(id) || id <= 0) {
    return { ok: false, exists: false, user: null, status: 0, error: 'Invalid numeric user ID' };
  }
  const res = await githubRest(`/user/${id}`, {
    token,
    method: 'GET',
    retryable: true,
    fetchImpl,
    sleepImpl,
  });
  if (res.status === 404) {
    return { ok: true, exists: false, user: null, status: 404, error: null };
  }
  if (!res.ok || !res.json || typeof res.json !== 'object') {
    return {
      ok: false,
      exists: false,
      user: null,
      status: res.status,
      error: cut(cleanText(String(res.json?.message ?? res.raw ?? `HTTP ${res.status}`)), 200),
    };
  }
  return {
    ok: true,
    exists: true,
    user: {
      id: Number(res.json.id ?? 0),
      login: String(res.json.login ?? '').trim(),
      type: String(res.json.type ?? '').trim(),
    },
    status: res.status,
    error: null,
  };
}

export async function blockOrganizationUser({
  org,
  username,
  token,
  fetchImpl = globalThis.fetch,
  sleepImpl = sleep,
}) {
  const cleanOrg = String(org ?? '').trim();
  const cleanUser = String(username ?? '').trim();
  if (!VALID_GITHUB_ORG_RE.test(cleanOrg)) {
    return { ok: false, blocked: false, alreadyBlocked: false, status: 0, error: `Invalid organization name: ${quote(cleanOrg)}` };
  }
  if (!isValidGitHubLogin(cleanUser)) {
    return { ok: false, blocked: false, alreadyBlocked: false, status: 0, error: `Invalid GitHub username: ${quote(cleanUser)}` };
  }
  const res = await githubRest(`/orgs/${encodeURIComponent(cleanOrg)}/blocks/${encodeURIComponent(cleanUser)}`, {
    token,
    method: 'PUT',
    retryable: true,
    fetchImpl,
    sleepImpl,
  });
  if (res.status === 204 || res.ok) {
    return { ok: true, blocked: true, alreadyBlocked: false, status: res.status, error: null };
  }
  const msg = String(res.json?.message ?? res.raw ?? '').trim();
  if (res.status === 422 && /already\s+blocked/i.test(msg)) {
    return { ok: true, blocked: false, alreadyBlocked: true, status: res.status, error: null };
  }
  // Do NOT treat 404 here as "user deleted": GitHub returns 404 for missing org permissions.
  // Account existence must be verified beforehand via lookupGitHubUserById().
  return {
    ok: false,
    blocked: false,
    alreadyBlocked: false,
    status: res.status,
    error: cut(cleanText(msg || `HTTP ${res.status}`), 200),
  };
}

export async function minimizeIssueCommentAsSpam({
  nodeId,
  token,
  fetchImpl = globalThis.fetch,
  sleepImpl = sleep,
}) {
  const subjectId = String(nodeId ?? '').trim();
  if (!VALID_GRAPHQL_NODE_ID_RE.test(subjectId)) {
    return {
      ok: false,
      minimized: false,
      minimizedReason: null,
      status: 0,
      error: `Invalid GraphQL comment node ID: ${quote(subjectId)}`,
    };
  }
  const mutation = `
    mutation MinimizeSpamComment($subjectId: ID!) {
      minimizeComment(input: { subjectId: $subjectId, classifier: SPAM }) {
        minimizedComment {
          isMinimized
          minimizedReason
        }
      }
    }
  `;
  const res = await githubGraphql(
    mutation,
    { subjectId },
    { token, retryable: true, fetchImpl, sleepImpl },
  );
  const mc = res.data?.minimizeComment?.minimizedComment ?? null;
  if (!res.ok || !mc) {
    const errMsg = res.errors.length > 0
      ? res.errors.map((e) => e?.message || e?.type || 'GraphQL error').join('; ')
      : `HTTP ${res.status}`;
    return {
      ok: false,
      minimized: false,
      minimizedReason: null,
      status: res.status,
      error: cut(cleanText(errMsg), 200),
    };
  }
  return {
    ok: Boolean(mc.isMinimized),
    minimized: Boolean(mc.isMinimized),
    minimizedReason: mc.minimizedReason ?? null,
    status: res.status,
    error: mc.isMinimized ? null : 'minimizeComment returned isMinimized=false',
  };
}

export async function redactIssueCommentBody({
  repoFullName = REPO_FULL_NAME,
  commentId,
  body = REDACTED_MALICIOUS_COMMENT_BODY,
  token,
  fetchImpl = globalThis.fetch,
  sleepImpl = sleep,
}) {
  const numericId = Number(commentId ?? 0);
  if (!Number.isSafeInteger(numericId) || numericId <= 0) {
    return {
      ok: false,
      redacted: false,
      commentId: 0,
      status: 0,
      error: `Invalid GitHub comment ID: ${quote(String(commentId ?? ''))}`,
    };
  }
  const replacement = String(body ?? '').trim();
  if (!replacement) {
    return {
      ok: false,
      redacted: false,
      commentId: numericId,
      status: 0,
      error: 'Empty redaction replacement body',
    };
  }
  try {
    const res = await githubRest(`/repos/${repoFullName}/issues/comments/${numericId}`, {
      token,
      method: 'PATCH',
      retryable: true,
      body: { body: replacement },
      fetchImpl,
      sleepImpl,
    });
    if (res.ok) {
      return {
        ok: true,
        redacted: true,
        commentId: numericId,
        status: res.status,
        error: null,
      };
    }
    const msg = String(res.json?.message ?? res.raw ?? '').trim();
    return {
      ok: false,
      redacted: false,
      commentId: numericId,
      status: res.status,
      error: cut(cleanText(msg || `HTTP ${res.status}`), 200),
    };
  } catch (err) {
    const msg = err instanceof Error ? err.message : String(err ?? 'redact_network_error');
    return {
      ok: false,
      redacted: false,
      commentId: numericId,
      status: 0,
      error: cut(cleanText(msg), 200),
    };
  }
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

export function extractIssueImageUrls(markdownTexts, maxCount = 6) {
  const texts = Array.isArray(markdownTexts) ? markdownTexts : [markdownTexts];
  const seen = new Set();
  const urls = [];
  const patterns = [
    /!\[[^\]]{0,200}\]\((https:\/\/[^\s)]+)\)/g,
    /<img\b[^>]{0,400}\bsrc=["'](https:\/\/[^"'\s]+)["']/gi,
    /<(?:video|source)\b[^>]{0,400}\bsrc=["'](https:\/\/[^"'\s]+)["']/gi,
    /\b(https:\/\/github\.com\/user-attachments\/assets\/[A-Za-z0-9-]+)\b/gi,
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

export function detectVideoFormatFromBytes(buf, contentType = '') {
  if (!buf || buf.length < 12) return null;
  const ct = String(contentType || '').toLowerCase();
  if (buf[4] === 0x66 && buf[5] === 0x74 && buf[6] === 0x79 && buf[7] === 0x70) {
    const brand = buf.subarray(8, 12).toString('ascii').toLowerCase();
    if (brand === 'qt  ' || ct.includes('quicktime')) {
      return { mime: 'video/quicktime', ext: '.mov' };
    }
    return { mime: 'video/mp4', ext: '.mp4' };
  }
  if (buf[0] === 0x1a && buf[1] === 0x45 && buf[2] === 0xdf && buf[3] === 0xa3) {
    if (ct.includes('webm') || buf.subarray(0, Math.min(buf.length, 64)).includes(Buffer.from('webm'))) {
      return { mime: 'video/webm', ext: '.webm' };
    }
    return { mime: 'video/x-matroska', ext: '.mkv' };
  }
  if (
    buf[0] === 0x52 &&
    buf[1] === 0x49 &&
    buf[2] === 0x46 &&
    buf[3] === 0x46 &&
    buf[8] === 0x41 &&
    buf[9] === 0x56 &&
    buf[10] === 0x49 &&
    buf[11] === 0x20
  ) {
    return { mime: 'video/x-msvideo', ext: '.avi' };
  }
  return null;
}

function parseVideoFrameRate(raw) {
  if (typeof raw !== 'string' || !raw.trim()) return null;
  const parts = raw.split('/');
  if (parts.length === 2) {
    const num = Number(parts[0]);
    const den = Number(parts[1]);
    if (Number.isFinite(num) && Number.isFinite(den) && den > 0 && num > 0) {
      return Math.round((num / den) * 100) / 100;
    }
    return null;
  }
  const val = Number(raw);
  return Number.isFinite(val) && val > 0 ? Math.round(val * 100) / 100 : null;
}

function parsePositiveVideoNumber(raw) {
  const n = typeof raw === 'number' ? raw : typeof raw === 'string' ? Number(raw) : Number.NaN;
  return Number.isFinite(n) && n > 0 ? n : null;
}

function computeVideoTimestamps(durationSec, count, explicitTimestamps = null) {
  const safeMax =
    durationSec !== null && durationSec > 0
      ? Math.max(0, Math.round((durationSec - Math.min(0.15, durationSec * 0.05)) * 1000) / 1000)
      : null;
  if (Array.isArray(explicitTimestamps) && explicitTimestamps.length > 0) {
    return explicitTimestamps.map((ts) => {
      const clamped = safeMax !== null ? Math.min(ts, safeMax) : ts;
      return Math.round(Math.max(0, clamped) * 1000) / 1000;
    });
  }
  if (durationSec === null || durationSec < 0.25 || count <= 1) return [0];
  const start = durationSec * 0.08;
  const end = Math.min(durationSec * 0.92, safeMax ?? durationSec * 0.92);
  if (end <= start) return [0];
  const step = (end - start) / (count - 1);
  const out = [];
  for (let i = 0; i < count; i += 1) {
    out.push(Math.round((start + step * i) * 1000) / 1000);
  }
  return out;
}

function buildVideoXstackLayout(count) {
  const cols = count <= 4 ? 2 : 3;
  const slots = [];
  for (let i = 0; i < count; i += 1) {
    const col = i % cols;
    const row = Math.floor(i / cols);
    const x = col === 0 ? '0' : col === 1 ? 'w0' : 'w0+w1';
    const y = row === 0 ? '0' : 'h0';
    slots.push(`${x}_${y}`);
  }
  return slots.join('|');
}

function buildVideoScaleFilter(maxEdge) {
  return `scale='min(${maxEdge},iw)':'min(${maxEdge},ih)':force_original_aspect_ratio=decrease,scale=trunc(iw/2)*2:trunc(ih/2)*2,setsar=1`;
}

export function probeVideoFile(videoPath) {
  const raw = execFileSync(
    'ffprobe',
    [
      '-v', 'error',
      '-show_entries', 'format=duration,size,format_name:stream=codec_type,codec_name,width,height,r_frame_rate,avg_frame_rate,duration',
      '-of', 'json',
      '-i', videoPath,
    ],
    { timeout: 10_000, maxBuffer: 512 * 1024, stdio: ['ignore', 'pipe', 'pipe'] },
  ).toString('utf8');
  const parsed = JSON.parse(raw);
  const streams = Array.isArray(parsed.streams) ? parsed.streams : [];
  const videoStream = streams.find((s) => s?.codec_type === 'video');
  if (!videoStream) throw new Error('no_video_stream');
  const format = parsed.format ?? {};
  const rawDuration = parsePositiveVideoNumber(format.duration) ?? parsePositiveVideoNumber(videoStream.duration);
  const durationSec = rawDuration !== null ? Math.round(rawDuration * 1000) / 1000 : null;
  const width = parsePositiveVideoNumber(videoStream.width);
  const height = parsePositiveVideoNumber(videoStream.height);
  return {
    durationSec,
    width: width !== null ? Math.round(width) : null,
    height: height !== null ? Math.round(height) : null,
    codec: typeof videoStream.codec_name === 'string' && videoStream.codec_name.trim() ? videoStream.codec_name.trim() : null,
    fps: parseVideoFrameRate(videoStream.avg_frame_rate) ?? parseVideoFrameRate(videoStream.r_frame_rate),
    bytes: Math.round(parsePositiveVideoNumber(format.size) ?? fs.statSync(videoPath).size),
  };
}

export function extractVideoFramesAtTimestamps(
  videoPath,
  { mode = undefined, timestamps = undefined, count = undefined, maxWidth = undefined } = {},
) {
  const videoMeta = probeVideoFile(videoPath);
  const explicit = Array.isArray(timestamps) && timestamps.length > 0
    ? timestamps.slice(0, 4).map((n) => Number(n)).filter((n) => Number.isFinite(n) && n >= 0)
    : null;
  const resolvedMode = mode === 'sheet' || mode === 'frames' ? mode : explicit ? 'frames' : 'sheet';
  const defaultCount = resolvedMode === 'sheet'
    ? (videoMeta.durationSec !== null && videoMeta.durationSec >= 3 ? 6 : 4)
    : 3;
  const resolvedCount = resolvedMode === 'sheet'
    ? Math.max(1, Math.min(6, Number.isFinite(count) ? Math.round(count) : defaultCount))
    : Math.max(1, Math.min(4, Number.isFinite(count) ? Math.round(count) : defaultCount));
  const maxEdge = resolvedMode === 'sheet'
    ? Math.max(320, Math.min(960, Number.isFinite(maxWidth) ? Math.round(maxWidth) : 640))
    : Math.max(480, Math.min(1600, Number.isFinite(maxWidth) ? Math.round(maxWidth) : 1280));

  const tsList = computeVideoTimestamps(videoMeta.durationSec, resolvedCount, explicit);

  const runSingle = (ts, edge) => {
    const args = ['-v', 'error', '-nostdin'];
    if (ts > 0) args.push('-ss', ts.toFixed(3));
    args.push(
      '-i', videoPath,
      '-frames:v', '1',
      '-vf', buildVideoScaleFilter(edge),
      '-f', 'image2pipe',
      '-vcodec', 'mjpeg',
      '-q:v', '4',
      'pipe:1',
    );
    const out = execFileSync('ffmpeg', args, { timeout: 15_000, maxBuffer: 4 * 1024 * 1024, stdio: ['ignore', 'pipe', 'pipe'] });
    if (detectImageMimeFromBytes(out) === 'image/jpeg') return out;
    if (ts > 0) return runSingle(0, edge);
    throw new Error('ffmpeg_frame_decode_failed');
  };

  const buffers = [];
  if (resolvedMode === 'sheet' && tsList.length >= 2) {
    let sheetBuf = null;
    for (const withLabels of [true, false]) {
      try {
        const args = ['-v', 'error', '-nostdin'];
        for (const ts of tsList) {
          if (ts > 0) args.push('-ss', ts.toFixed(3));
          args.push('-i', videoPath);
        }
        const scale = buildVideoScaleFilter(maxEdge);
        const filters = [];
        for (let i = 0; i < tsList.length; i += 1) {
          const draw = withLabels
            ? `,drawtext=text='#${i + 1} ${tsList[i].toFixed(1)}s':x=8:y=8:fontsize=20:fontcolor=white:box=1:boxcolor=black@0.65`
            : '';
          filters.push(`[${i}:v]${scale}${draw}[v${i}]`);
        }
        const inputs = tsList.map((_, i) => `[v${i}]`).join('');
        filters.push(`${inputs}xstack=inputs=${tsList.length}:layout=${buildVideoXstackLayout(tsList.length)}:fill=black[out]`);
        args.push(
          '-filter_complex', filters.join(';'),
          '-map', '[out]',
          '-frames:v', '1',
          '-f', 'image2pipe',
          '-vcodec', 'mjpeg',
          '-q:v', '5',
          'pipe:1',
        );
        const out = execFileSync('ffmpeg', args, { timeout: 20_000, maxBuffer: 4 * 1024 * 1024, stdio: ['ignore', 'pipe', 'pipe'] });
        if (detectImageMimeFromBytes(out) === 'image/jpeg') {
          sheetBuf = out;
          break;
        }
      } catch {
        // Retry without drawtext or fall back to single frame
      }
    }
    buffers.push(sheetBuf ?? runSingle(tsList[0], Math.min(1280, maxEdge * 2)));
  } else {
    let totalBytes = 0;
    for (const ts of tsList.slice(0, 4)) {
      const buf = runSingle(ts, maxEdge);
      if (totalBytes + buf.length > 3_500_000 && buffers.length > 0) break;
      totalBytes += buf.length;
      buffers.push(buf);
    }
  }

  return {
    mode: resolvedMode,
    videoMeta,
    timestamps: tsList,
    images: buffers.map((buf) => ({
      type: 'image',
      data: buf.toString('base64'),
      mimeType: 'image/jpeg',
    })),
  };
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
  {
    maxImages = 6,
    maxBytes = 4 * 1024 * 1024,
    maxVideoBytes = 32 * 1024 * 1024,
    timeoutMs = 20_000,
    videoDir = null,
    extractVideoImpl = extractVideoFramesAtTimestamps,
    fetchImpl = globalThis.fetch,
  } = {},
) {
  const images = [];
  const videos = [];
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

    const contentType = String(finalRes.headers?.get?.('content-type') || '').toLowerCase();
    const mightBeVideo =
      contentType.startsWith('video/') ||
      contentType.includes('octet-stream') ||
      /\.(?:mp4|mov|webm|mkv|avi)(?:$|\?)/i.test(currentUrl);
    const cap = mightBeVideo ? Math.max(maxBytes, maxVideoBytes) : maxBytes;

    const bytes = await readResponseBytesCapped(finalRes, cap);
    if (!bytes) {
      skipped.push({ url: startUrl, reason: 'empty_or_exceeds_max_bytes' });
      continue;
    }
    const mimeType = detectImageMimeFromBytes(bytes);
    if (mimeType) {
      if (bytes.length > maxBytes) {
        skipped.push({ url: startUrl, reason: 'empty_or_exceeds_max_bytes' });
        continue;
      }
      images.push({
        type: 'image',
        data: bytes.toString('base64'),
        mimeType,
      });
      loadedUrls.push(startUrl);
      continue;
    }

    const videoFmt = detectVideoFormatFromBytes(bytes, contentType);
    if (videoFmt) {
      const targetDir = videoDir || fs.mkdtempSync(path.join(os.tmpdir(), 'amdl-intake-vid-'));
      fs.mkdirSync(targetDir, { recursive: true });
      const hash = sha256Hex(bytes).slice(0, 16);
      const localPath = path.join(targetDir, `video-${videos.length + 1}-${hash}${videoFmt.ext}`);
      fs.writeFileSync(localPath, bytes, { mode: 0o600 });
      try {
        const extracted = extractVideoImpl(localPath, { mode: 'sheet' });
        if (Array.isArray(extracted.images) && extracted.images.length > 0) {
          images.push(extracted.images[0]);
        }
        videos.push({
          index: videos.length + 1,
          url: startUrl,
          localPath,
          mimeType: videoFmt.mime,
          videoMeta: extracted.videoMeta ?? null,
          sheetTimestamps: extracted.timestamps ?? [],
        });
        loadedUrls.push(startUrl);
      } catch (err) {
        skipped.push({
          url: startUrl,
          reason: `video_extract_failed:${err instanceof Error ? err.message : String(err)}`.slice(0, 80),
        });
      }
      continue;
    }

    skipped.push({ url: startUrl, reason: 'invalid_image_magic' });
  }

  return { images, videos, loadedUrls, skipped };
}
