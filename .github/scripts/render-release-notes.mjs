#!/usr/bin/env node
// Renders the final GitHub Release body in a single pass during
// release.yml's prepare job:
//   1. Uses .github/release-notes/<version>.md when present and non-empty,
//      else uses an explicit --notes override when provided,
//      else falls back to generate-changelog.js for the commit range.
//   2. Parses and validates optional structured YAML frontmatter (`level`,
//      optional `auto_install`, optional `summary`) and emits a machine-
//      readable `<!-- amdl-release: {...} -->` header comment so desktop
//      clients can render structured notes and enforce breaking-update rules
//      (such as disabling automatic installation).
//   3. Injects cleanly separated English and Simplified Chinese Packages &
//      Install sections (skipped if already present): inside `## English` and
//      `## 简体中文` when both headings exist, or appended as standalone
//      sections at the bottom otherwise. Omit the image row when --docker
//      false is passed (drafts or prereleases that opt out).
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  classifyCommits,
  generateMd,
  getCommits,
} from './generate-changelog.js';

const FOOTER_MARKER = '<!-- amdl-downloads-footer -->';
const AUTO_CHANGELOG_MARKER = '<!-- amdl-auto-changelog -->';
const MAX_RELEASE_BODY_CHARS = 120000; // safe margin under GitHub Releases' 125,000-char body limit
const RELEASE_META_PREFIX = '<!-- amdl-release: ';
const RELEASE_META_RE = /^<!--\s*amdl-release:\s*(\{[^\n]*\})\s*-->\s*\n?/;
const LEADING_VERSION_H1_RE = /^#\s+v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?\s*$/;
const NAV_BAR_LINE_RE = /^(?:\[(?:English|简体中文|Full Changelog)\]\([^)]+\)(?:\s*·\s*)?)+$/i;
const DEFAULT_REPO = 'AMDL-Web/apple-music-downloader';
const VALID_LEVELS = new Set(['standard', 'important', 'breaking']);

const BREAKING_HEADING_RE = /^(?:breaking changes?|破坏性改动|破坏性变更)$/i;
const MIGRATION_HEADING_RE = /^(?:upgrade\s*(?:&|and)\s*migration|upgrade notes?|before you upgrade|升级与迁移|升级说明|升级前请注意)$/i;
const LEGACY_UPGRADE_QUOTE_RE = /^>\s*\*\*(?:Upgrade notes|Before you upgrade|从\s+`?v?\d|升级说明|升级前请注意)/m;

class UsageError extends Error {}

function parseBoolFlag(flag, raw) {
  const v = String(raw).toLowerCase();
  if (v !== 'true' && v !== 'false') {
    throw new UsageError(`${flag} must be true or false, got ${raw}`);
  }
  return v === 'true';
}

function parseArgs(args) {
  let version = null;
  let baseTag = null;
  let prerelease = null;
  let docker = true;
  let fullDesktopMatrix = null;
  let notesText = '';
  let repo = DEFAULT_REPO;
  let notesDir = '.github/release-notes';
  let outFile = null;

  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    const value = () => {
      const v = args[++i];
      if (v === undefined || v.startsWith('-')) throw new UsageError(`${arg} needs a value`);
      return v;
    };
    if (arg === '--version') version = value();
    else if (arg === '--base') baseTag = value();
    else if (arg === '--prerelease') prerelease = parseBoolFlag('--prerelease', value());
    else if (arg === '--docker') docker = parseBoolFlag('--docker', value());
    else if (arg === '--full-desktop-matrix') fullDesktopMatrix = parseBoolFlag('--full-desktop-matrix', value());
    else if (arg === '--notes') {
      const v = args[++i];
      if (v === undefined) throw new UsageError('--notes needs a value');
      notesText = v;
    } else if (arg === '--repo') repo = value();
    else if (arg === '--notes-dir') notesDir = value();
    else if (arg === '--out') outFile = value();
    else throw new UsageError(`unknown argument: ${arg}`);
  }

  if (!version) throw new UsageError('--version is required');
  if (!/^v\d+\.\d+\.\d+(-[0-9A-Za-z.-]+)?$/.test(version)) {
    throw new UsageError(`invalid release version: ${version}`);
  }
  if (prerelease === null) {
    prerelease = version.includes('-');
  }
  if (fullDesktopMatrix === null) {
    fullDesktopMatrix = !prerelease;
  }
  return { version, baseTag, prerelease, docker, fullDesktopMatrix, notesText, repo, notesDir, outFile };
}

function unquoteYamlScalar(raw) {
  const s = String(raw || '').trim();
  if (!s) return '';
  if (s.startsWith('"') && s.endsWith('"') && s.length >= 2) {
    try {
      return JSON.parse(s);
    } catch {
      return s.slice(1, -1);
    }
  }
  if (s.startsWith("'") && s.endsWith("'") && s.length >= 2) {
    return s.slice(1, -1).replace(/''/g, "'");
  }
  // Strip trailing inline YAML comments (` # ...`) on unquoted scalars.
  return s.replace(/\s+#.*$/, '').trim();
}

function parseFrontmatter(rawText) {
  const normalized = String(rawText || '').replace(/\r\n/g, '\n');
  if (!normalized.startsWith('---\n')) {
    return { hasFrontmatter: false, meta: null, body: normalized };
  }
  const endIdx = normalized.indexOf('\n---', 4);
  if (endIdx === -1) {
    throw new Error('Malformed release-notes frontmatter: missing closing "---" fence.');
  }
  const afterClose = normalized.slice(endIdx + 4);
  if (afterClose !== '' && !/^[ \t]*(?:\n|$)/.test(afterClose)) {
    throw new Error('Malformed release-notes frontmatter: unexpected trailing content on closing "---" line.');
  }
  const fmText = normalized.slice(4, endIdx);
  const body = afterClose.replace(/^[ \t]*\n?/, '');

  const meta = {};
  let currentMap = null;
  for (const rawLine of fmText.split('\n')) {
    const trimmed = rawLine.trim();
    if (!trimmed || trimmed.startsWith('#')) continue;
    const indent = rawLine.length - rawLine.trimStart().length;
    if (indent > 0) {
      if (!currentMap) {
        throw new Error(`Unexpected indented frontmatter line: ${rawLine}`);
      }
      const nested = /^([A-Za-z0-9_-]+):\s*(.*)$/.exec(trimmed);
      if (!nested) {
        throw new Error(`Invalid frontmatter entry: ${rawLine}`);
      }
      meta[currentMap][nested[1]] = unquoteYamlScalar(nested[2]);
      continue;
    }
    currentMap = null;
    const match = /^([A-Za-z0-9_-]+):\s*(.*)$/.exec(trimmed);
    if (!match) {
      throw new Error(`Invalid frontmatter entry: ${rawLine}`);
    }
    const key = match[1];
    const val = match[2].trim();
    if (key === 'summary' && (val === '' || val.startsWith('#'))) {
      meta.summary = {};
      currentMap = 'summary';
      continue;
    }
    if (key === 'auto_install') {
      const clean = unquoteYamlScalar(val).toLowerCase();
      if (clean !== 'true' && clean !== 'false') {
        throw new Error(`Invalid frontmatter auto_install "${val}": expected true or false.`);
      }
      meta.auto_install = clean === 'true';
      continue;
    }
    if (key === 'level') {
      const clean = unquoteYamlScalar(val).toLowerCase();
      if (!VALID_LEVELS.has(clean)) {
        throw new Error(`Invalid frontmatter level "${val}": expected standard, important, or breaking.`);
      }
      meta.level = clean;
      continue;
    }
    meta[key] = unquoteYamlScalar(val);
  }

  return { hasFrontmatter: true, meta, body };
}

function parseReleaseMetadataComment(rawText) {
  const normalized = String(rawText || '').replace(/\r\n/g, '\n');
  const match = RELEASE_META_RE.exec(normalized);
  if (!match) {
    return { meta: null, body: normalized };
  }
  let parsed;
  try {
    parsed = JSON.parse(match[1]);
  } catch (err) {
    throw new Error(`Invalid amdl-release metadata comment JSON: ${err.message}`);
  }
  return {
    meta: parsed,
    body: normalized.slice(match[0].length),
  };
}

function findHeadings(lines) {
  const headings = [];
  let fence = null;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const fenceMatch = line.match(/^\s*(`{3,}|~{3,})(.*)$/);
    if (fenceMatch) {
      const marker = fenceMatch[1];
      const rest = fenceMatch[2];
      if (!fence) {
        if (!(marker[0] === '`' && rest.includes('`'))) {
          fence = { char: marker[0], len: marker.length };
        }
      } else if (marker[0] === fence.char && marker.length >= fence.len && /^\s*$/.test(rest)) {
        fence = null;
      }
      continue;
    }
    if (fence) continue;
    const hMatch = line.match(/^(#{2,3}) (.+?)\s*$/);
    if (hMatch) {
      headings.push({ index: i, level: hMatch[1].length, title: hMatch[2].trim() });
    }
  }
  return headings;
}

function sectionContentNotEmpty(lines, startLine, endLine) {
  let inComment = false;
  for (let i = startLine; i < endLine; i++) {
    let text = lines[i].trim();
    if (!text) continue;
    if (inComment) {
      const end = text.indexOf('-->');
      if (end === -1) continue;
      inComment = false;
      text = text.slice(end + 3).trim();
      if (!text) continue;
    }
    while (text.includes('<!--')) {
      const s = text.indexOf('<!--');
      const e = text.indexOf('-->', s + 4);
      if (e === -1) {
        text = text.slice(0, s).trim();
        inComment = true;
        break;
      }
      text = (text.slice(0, s) + text.slice(e + 3)).trim();
    }
    if (text && !/^---+$/.test(text)) {
      return true;
    }
  }
  return false;
}

function inspectStructuredBody(body) {
  const lines = String(body || '').replace(/\r\n/g, '\n').split('\n');
  const headings = findHeadings(lines);
  const topH2 = headings.filter((h) => h.level === 2);
  const enH2 = topH2.find((h) => h.title === 'English');
  const zhH2 = topH2.find((h) => h.title === '简体中文');
  const bilingual = Boolean(enH2 && zhH2);

  let hasBreaking = false;
  let hasBreakingEn = false;
  let hasBreakingZh = false;
  let hasMigration = LEGACY_UPGRADE_QUOTE_RE.test(body);

  for (let i = 0; i < headings.length; i++) {
    const h = headings[i];
    let end = lines.length;
    for (let j = i + 1; j < headings.length; j++) {
      if (headings[j].level <= h.level) {
        end = headings[j].index;
        break;
      }
    }
    const nonEmpty = sectionContentNotEmpty(lines, h.index + 1, end);
    if (!nonEmpty) continue;
    if (BREAKING_HEADING_RE.test(h.title)) {
      hasBreaking = true;
      if (bilingual) {
        const inEn = h.index > enH2.index && (zhH2.index < enH2.index || h.index < zhH2.index);
        const inZh = h.index > zhH2.index && (enH2.index < zhH2.index || h.index < enH2.index);
        if (inEn) hasBreakingEn = true;
        if (inZh) hasBreakingZh = true;
      }
    } else if (MIGRATION_HEADING_RE.test(h.title)) {
      hasMigration = true;
    }
  }

  return { bilingual, hasBreaking, hasBreakingEn, hasBreakingZh, hasMigration };
}

function validateStructuredNotes(rawText, { requireFrontmatter = false } = {}) {
  const { meta: commentMeta, body: afterComment } = parseReleaseMetadataComment(rawText);
  const { hasFrontmatter, meta: fmMeta, body } = parseFrontmatter(afterComment);
  if (requireFrontmatter && !hasFrontmatter) {
    throw new Error(
      'Curated stable release notes must start with YAML frontmatter declaring `level: standard | important | breaking`.'
    );
  }
  const declared = fmMeta || commentMeta;
  if (hasFrontmatter && (!declared || !declared.level)) {
    throw new Error('Release-notes frontmatter must declare `level: standard | important | breaking`.');
  }
  if (declared?.level && !VALID_LEVELS.has(declared.level)) {
    throw new Error(`Invalid release level "${declared.level}": expected standard, important, or breaking.`);
  }

  const info = inspectStructuredBody(stripAutoChangelog(body));

  let level = declared?.level || null;
  if (level) {
    if (level === 'breaking' && declared.auto_install === true) {
      throw new Error('Breaking releases cannot set `auto_install: true`; breaking updates always require manual installation.');
    }
    if (level === 'breaking') {
      if (info.bilingual && (!info.hasBreakingEn || !info.hasBreakingZh)) {
        throw new Error(
          'Bilingual breaking releases must include non-empty `### Breaking Changes` and `### 破坏性改动` sections.'
        );
      }
      if (!info.bilingual && !info.hasBreaking) {
        throw new Error('Breaking releases must include a non-empty `### Breaking Changes` (or `## Breaking Changes`) section.');
      }
    } else if (info.hasBreaking) {
      throw new Error(
        `Release notes include a Breaking Changes section, so frontmatter \`level\` must be \`breaking\` (got \`${level}\`).`
      );
    }
  } else if (info.hasBreaking) {
    level = 'breaking';
  } else if (info.hasMigration) {
    level = 'important';
  } else {
    level = 'standard';
  }

  const autoInstall = level === 'breaking' ? false : (declared?.auto_install ?? true);
  const summary = {};
  if (declared?.summary && typeof declared.summary === 'object') {
    for (const [k, v] of Object.entries(declared.summary)) {
      if (typeof v === 'string' && v.trim()) {
        summary[k] = v.trim();
      }
    }
  }

  return {
    hasFrontmatter,
    level,
    autoInstall,
    summary: Object.keys(summary).length > 0 ? summary : null,
    body: body.trim(),
    info,
  };
}

function formatReleaseMetadataComment({ version, level, autoInstall, summary = null }) {
  const payload = {
    schema: 1,
    version,
    level,
    auto_install: Boolean(autoInstall && level !== 'breaking'),
  };
  if (summary && Object.keys(summary).length > 0) {
    payload.summary = summary;
  }
  return `${RELEASE_META_PREFIX}${JSON.stringify(payload)} -->`;
}

function hasDownloadsFooter(body, { checkLegacyHeadings = true } = {}) {
  if (body.includes(FOOTER_MARKER)) return true;
  if (!checkLegacyHeadings) return false;
  return /^#{2,3} (?:Desktop app|Packages & Install(?:\s*·.*)?|安装包与说明)\s*$/m.test(body);
}

function hasAutoChangelog(body) {
  return String(body || '').includes(AUTO_CHANGELOG_MARKER);
}

function stripAutoChangelog(rawText) {
  const normalized = String(rawText || '').replace(/\r\n/g, '\n');
  const lines = normalized.split('\n');
  let fence = null;
  let cut = lines.length;

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const fenceMatch = line.match(/^\s*(`{3,}|~{3,})(.*)$/);
    if (fenceMatch) {
      const marker = fenceMatch[1];
      const rest = fenceMatch[2];
      if (!fence) {
        if (!(marker[0] === '`' && rest.includes('`'))) {
          fence = { char: marker[0], len: marker.length };
        }
      } else if (marker[0] === fence.char && marker.length >= fence.len && /^\s*$/.test(rest)) {
        fence = null;
      }
      continue;
    }
    if (!fence && line.trim() === AUTO_CHANGELOG_MARKER) {
      cut = i;
      while (cut > 0 && lines[cut - 1].trim() === '') cut--;
      if (cut > 0 && /^---+\s*$/.test(lines[cut - 1].trim())) {
        cut--;
        while (cut > 0 && lines[cut - 1].trim() === '') cut--;
      }
      break;
    }
  }

  return lines.slice(0, cut).join('\n').trimEnd();
}

function renderAutoChangelogSection({
  version,
  baseTag = null,
  repo = DEFAULT_REPO,
  commits = null,
  maxChars = MAX_RELEASE_BODY_CHARS,
}) {
  const resolvedCommits = commits ?? getCommits(baseTag || null);
  if (!Array.isArray(resolvedCommits) || resolvedCommits.length === 0) {
    return '';
  }
  const classified = classifyCommits(resolvedCommits, false);
  const entryCount = Object.values(classified.categories).reduce((sum, list) => sum + list.length, 0);
  if (entryCount === 0) {
    return '';
  }

  const repoUrl = `https://github.com/${repo}`;
  const generated = generateMd(
    classified,
    version,
    baseTag || null,
    false,
    repoUrl,
    { includeTitle: false },
  ).trim();
  if (!generated) {
    return '';
  }

  const rangeMeta = baseTag ? `${baseTag}...${version} · ${entryCount} entries` : `${entryCount} entries`;
  const prefix = [
    AUTO_CHANGELOG_MARKER,
    '---',
    '',
    '<details>',
    `<summary>Auto-generated changelog / 自动生成变更记录 (${rangeMeta})</summary>`,
    '',
  ].join('\n');
  const suffix = '\n\n</details>';
  const full = `${prefix}\n${generated}${suffix}`;
  if (full.length <= maxChars) {
    return full;
  }

  const compareLine = baseTag
    ? `[Full Changelog](${repoUrl}/compare/${baseTag}...${version})`
    : '';
  const truncNotice = compareLine
    ? `\n\n_Auto-generated changelog truncated to stay within GitHub Release size limits. See ${compareLine}._`
    : '\n\n_Auto-generated changelog truncated to stay within GitHub Release size limits._';
  const avail = maxChars - prefix.length - 1 - truncNotice.length - suffix.length;
  if (avail <= 0) {
    return '';
  }
  let clipped = generated.slice(0, avail);
  const lastNewline = clipped.lastIndexOf('\n');
  if (lastNewline > 0) {
    clipped = clipped.slice(0, lastNewline);
  }
  clipped = clipped.trimEnd();
  if (!clipped) {
    return '';
  }
  return `${prefix}\n${clipped}${truncNotice}${suffix}`;
}

function stripDownloadsFooter(rawText) {
  const normalized = String(rawText || '').replace(/\r\n/g, '\n');
  const lines = normalized.split('\n');
  const out = [];
  let fence = null;
  let skippingLevel = 0;

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const trimmed = line.trim();

    if (trimmed === FOOTER_MARKER) {
      // Check whether the next non-blank line is a standalone `---` footer block
      // (used for single-language notes) or an in-section heading (`### Packages & Install`).
      let j = i + 1;
      while (j < lines.length && lines[j].trim() === '') j++;
      if (j < lines.length && /^---+\s*$/.test(lines[j].trim())) {
        // Standalone footer at the bottom of single-language notes: drop everything from here.
        break;
      }
      continue;
    }

    const fenceMatch = line.match(/^\s*(`{3,}|~{3,})(.*)$/);
    if (fenceMatch) {
      const marker = fenceMatch[1];
      const rest = fenceMatch[2];
      if (!fence) {
        if (!(marker[0] === '`' && rest.includes('`'))) {
          fence = { char: marker[0], len: marker.length };
        }
      } else if (marker[0] === fence.char && marker.length >= fence.len && /^\s*$/.test(rest)) {
        fence = null;
      }
      if (!skippingLevel) out.push(line);
      continue;
    }

    if (!fence) {
      const hMatch = line.match(/^(#{2,3}) (.+?)\s*$/);
      if (hMatch) {
        const level = hMatch[1].length;
        const title = hMatch[2].trim();
        if (/^(?:Desktop app|Packages & Install(?:\s*·.*)?|安装包与说明)$/.test(title)) {
          skippingLevel = level;
          continue;
        }
        if (skippingLevel && level <= skippingLevel) {
          skippingLevel = 0;
        }
      } else if (skippingLevel && /^---+\s*$/.test(trimmed)) {
        skippingLevel = 0;
      }
    }

    if (!skippingLevel) {
      out.push(line);
    }
  }

  return out
    .join('\n')
    .replace(/\n{3,}/g, '\n\n')
    .trimEnd() + '\n';
}

function renderDownloadsSection(locale, {
  version,
  prerelease,
  docker = true,
  fullDesktopMatrix = !prerelease,
  repo,
  headingLevel = 2,
}) {
  const hashes = '#'.repeat(headingLevel);
  const dockerTag = version.replace(/^v/, '');
  const installDoc = `https://github.com/${repo}/blob/${version}/docs/install.md#the-desktop-app`;
  const imageRef = `ghcr.io/${repo.toLowerCase()}:${dockerTag}`;
  const installCmd = `curl -fsSL https://raw.githubusercontent.com/${repo}/main/deploy/install/install.sh | sh -s -- --version ${version}`;
  const narrowRc = prerelease && !fullDesktopMatrix;

  if (locale === 'zh-Hans') {
    const macArch = narrowRc ? 'Apple Silicon `arm64`' : 'Apple Silicon `arm64` / Intel `amd64`';
    const winLinuxArch = narrowRc ? '`amd64`' : '`amd64` / `arm64`';
    const rows = [
      `| **macOS** | \`amdl-desktop-*.dmg\`（${macArch}） | 已通过 Apple Developer ID 签名与公证，拖入「应用程序」直接打开，支持 Ed25519 应用内更新 |`,
      `| **Windows** | \`amdl-desktop-setup-*.exe\`、便携版 \`.tar.gz\`（${winLinuxArch}） | 暂未代码签名，SmartScreen 提示时点击「更多信息 › 仍要运行」 |`,
      `| **Linux** | \`amdl-desktop_*.deb\`、\`.tar.gz\`（${winLinuxArch}） | 需要 GTK 4.14+ |`,
      `| **命令行与服务端** | \`amdl_${version}_*\`、\`SHA256SUMS\`、\`amdl.rb\`、\`amdl.json\` | 独立 CLI、TUI、MCP 与 HTTP/SSE 服务端 |`,
    ];
    if (docker) {
      rows.push(`| **Docker** | \`${imageRef}\` | 多架构（\`amd64\` / \`arm64\`）服务端镜像 |`);
    }

    const notes = [
      '- **播放：** 桌面端本机与远程模式均内置播放器。按需安装的 `/wasm/` 控制台使用同一套播放引擎。',
    ];
    if (narrowRc) {
      notes.push('- **RC 范围：** Intel macOS（`amd64`）以及 Windows / Linux `arm64` 桌面安装包仅在正式版提供。');
    }
    if (prerelease) {
      notes.push(
        '- **预发布安装脚本**（不会覆盖正式版 `latest` 标签）：',
        '  ```sh',
        `  ${installCmd}`,
        '  ```',
      );
    }

    return [
      `${hashes} 安装包与说明`,
      '',
      `无需安装 FFmpeg 等外部依赖，完整步骤见[安装文档](${installDoc})。`,
      '',
      '| 平台 / 组件 | 安装包 | 说明 |',
      '| --- | --- | --- |',
      ...rows,
      '',
      ...notes,
    ].join('\n');
  }

  const macArch = narrowRc ? 'Apple Silicon `arm64`' : 'Apple Silicon `arm64` / Intel `amd64`';
  const winLinuxArch = narrowRc ? '`amd64`' : '`amd64` / `arm64`';
  const rows = [
    `| **macOS** | \`amdl-desktop-*.dmg\` (${macArch}) | Apple Developer ID signed & notarized — drag **AMDL** to Applications; Ed25519 in-app updates |`,
    `| **Windows** | \`amdl-desktop-setup-*.exe\`, portable \`.tar.gz\` (${winLinuxArch}) | Not code-signed yet — click *More info › Run anyway* on SmartScreen |`,
    `| **Linux** | \`amdl-desktop_*.deb\`, \`.tar.gz\` (${winLinuxArch}) | Requires GTK 4.14+ |`,
    `| **CLI & Server** | \`amdl_${version}_*\`, \`SHA256SUMS\`, \`amdl.rb\`, \`amdl.json\` | Standalone CLI, TUI, MCP, and HTTP/SSE server |`,
  ];
  if (docker) {
    rows.push(`| **Docker** | \`${imageRef}\` | Multi-arch (\`amd64\` / \`arm64\`) server image |`);
  }

  const notes = [
    '- **Playback:** Built into Desktop in both local and remote modes. The optional `/wasm/` console uses the same engine.',
  ];
  if (narrowRc) {
    notes.push('- **RC scope:** Intel macOS (`amd64`) and `arm64` Windows/Linux desktop packages are built for stable releases only.');
  }
  if (prerelease) {
    notes.push(
      '- **Prerelease CLI install** (does not move `latest`):',
      '  ```sh',
      `  ${installCmd}`,
      '  ```',
    );
  }

  return [
    `${hashes} Packages & Install`,
    '',
    `No external runtime tools (such as FFmpeg) are required. See the [Install Guide](${installDoc}) for details.`,
    '',
    '| Target | Packages | Notes |',
    '| --- | --- | --- |',
    ...rows,
    '',
    ...notes,
  ].join('\n');
}

function renderDownloadsFooter({ version, prerelease, docker = true, fullDesktopMatrix = !prerelease, repo }) {
  const opts = { version, prerelease, docker, fullDesktopMatrix, repo, headingLevel: 2 };
  const en = renderDownloadsSection('en', opts);
  const zh = renderDownloadsSection('zh-Hans', opts);
  return [
    FOOTER_MARKER,
    '---',
    '',
    en,
    '',
    '---',
    '',
    zh,
    '',
  ].join('\n');
}

function findTopLevelHeadings(lines) {
  return findHeadings(lines).filter((h) => h.level === 2);
}

function sectionInsertIndex(lines, headingPos, headings) {
  const nextHeading = headings[headingPos + 1];
  const end = nextHeading ? nextHeading.index : lines.length;
  // Walk back past blank lines and an optional `---` divider before the next H2.
  let cursor = end - 1;
  while (cursor > headings[headingPos].index && lines[cursor].trim() === '') {
    cursor--;
  }
  if (nextHeading && /^---+\s*$/.test(lines[cursor])) {
    cursor--;
    while (cursor > headings[headingPos].index && lines[cursor].trim() === '') {
      cursor--;
    }
  }
  return cursor + 1;
}

function injectBilingualDownloads(body, footerOpts) {
  const lines = body.split('\n');
  const headings = findTopLevelHeadings(lines);
  const enPos = headings.findIndex((h) => h.title === 'English');
  const zhPos = headings.findIndex((h) => h.title === '简体中文');
  if (enPos === -1 || zhPos === -1) {
    return null;
  }

  const enSection = `${FOOTER_MARKER}\n${renderDownloadsSection('en', { ...footerOpts, headingLevel: 3 })}`;
  const zhSection = renderDownloadsSection('zh-Hans', { ...footerOpts, headingLevel: 3 });

  const insertions = [
    { at: sectionInsertIndex(lines, enPos, headings), lines: ['', ...enSection.split('\n')] },
    { at: sectionInsertIndex(lines, zhPos, headings), lines: ['', ...zhSection.split('\n')] },
  ].sort((a, b) => b.at - a.at);

  const out = [...lines];
  for (const ins of insertions) {
    out.splice(ins.at, 0, ...ins.lines);
  }
  return out.join('\n').trimEnd() + '\n';
}

function stripLeadingVersionHeading(body) {
  const lines = String(body || '').replace(/\r\n/g, '\n').split('\n');
  let i = 0;
  while (i < lines.length && lines[i].trim() === '') i++;
  if (i < lines.length && LEADING_VERSION_H1_RE.test(lines[i].trim())) {
    i++;
    while (i < lines.length && lines[i].trim() === '') i++;
    return lines.slice(i).join('\n').trim();
  }
  return lines.join('\n').trim();
}

function hasPreambleProse(lines, endLine) {
  let inComment = false;
  for (let i = 0; i < endLine; i++) {
    let text = lines[i].trim();
    if (!text) continue;
    if (inComment) {
      const end = text.indexOf('-->');
      if (end === -1) continue;
      inComment = false;
      text = text.slice(end + 3).trim();
      if (!text) continue;
    }
    while (text.includes('<!--')) {
      const s = text.indexOf('<!--');
      const e = text.indexOf('-->', s + 4);
      if (e === -1) {
        text = text.slice(0, s).trim();
        inComment = true;
        break;
      }
      text = (text.slice(0, s) + text.slice(e + 3)).trim();
    }
    if (!text || /^---+$/.test(text) || /^#/.test(text) || NAV_BAR_LINE_RE.test(text)) {
      continue;
    }
    return true;
  }
  return false;
}

function formatBodyForSocialPreview(rawBody, summary) {
  let body = stripLeadingVersionHeading(rawBody);
  if (!summary || typeof summary !== 'object') {
    return body;
  }

  let lines = body.split('\n');
  let headings = findHeadings(lines);
  const firstH2 = headings.find((h) => h.level === 2);

  // Place concise English summary at the very top of the rendered release body
  // so GitHub OpenGraph cards and social previews lead with real release info
  // instead of redundant headings or language jump bars.
  const enSummary = typeof summary.en === 'string' ? summary.en.trim() : '';
  if (enSummary) {
    const preambleEnd = firstH2 ? firstH2.index : lines.length;
    if (!hasPreambleProse(lines, preambleEnd)) {
      body = `${enSummary}\n\n${body}`.trim();
      lines = body.split('\n');
      headings = findHeadings(lines);
    }
  }

  // Mirror the concise Chinese summary under `## 简体中文` when the author did
  // not write a separate Chinese intro paragraph, avoiding duplicate authoring.
  const zhSummary = typeof summary['zh-Hans'] === 'string' ? summary['zh-Hans'].trim() : '';
  if (zhSummary) {
    const zhPos = headings.findIndex((h) => h.level === 2 && h.title === '简体中文');
    if (zhPos !== -1) {
      const zhHeading = headings[zhPos];
      const nextHeading = headings[zhPos + 1];
      const introEnd = nextHeading ? nextHeading.index : lines.length;
      if (!sectionContentNotEmpty(lines, zhHeading.index + 1, introEnd)) {
        const out = [...lines];
        out.splice(zhHeading.index + 1, 0, '', zhSummary);
        body = out.join('\n').replace(/\n{3,}/g, '\n\n').trim();
      }
    }
  }

  return body;
}

function renderReleaseNotes({
  version,
  baseTag = null,
  prerelease = version.includes('-'),
  docker = true,
  fullDesktopMatrix = !prerelease,
  notesText = '',
  repo = DEFAULT_REPO,
  notesDir = '.github/release-notes',
  commits = null,
  maxBodyChars = MAX_RELEASE_BODY_CHARS,
}) {
  const notesPath = path.join(notesDir, `${version}.md`);
  let raw = '';
  let fromRepoFile = false;
  if (fs.existsSync(notesPath)) {
    raw = fs.readFileSync(notesPath, 'utf8').trim();
    fromRepoFile = Boolean(raw);
  }

  if (!raw && notesText && notesText.trim()) {
    raw = notesText.trim();
  }

  const usedCurated = Boolean(raw);
  if (!raw) {
    const resolvedCommits = commits ?? getCommits(baseTag || null);
    const classified = classifyCommits(resolvedCommits, false);
    raw = generateMd(
      classified,
      version,
      baseTag || null,
      false,
      `https://github.com/${repo}`,
      { includeTitle: false },
    ).trim();
  }

  const structured = validateStructuredNotes(raw);
  const metaHeader = formatReleaseMetadataComment({
    version,
    level: structured.level,
    autoInstall: structured.autoInstall,
    summary: structured.summary,
  });

  let body = formatBodyForSocialPreview(structured.body, structured.summary);
  if (!hasDownloadsFooter(body, { checkLegacyHeadings: fromRepoFile })) {
    const footerOpts = { version, prerelease, docker, fullDesktopMatrix, repo };
    const injected = injectBilingualDownloads(body, footerOpts);
    if (injected) {
      body = injected.trimEnd();
    } else {
      const footer = renderDownloadsFooter(footerOpts).trimEnd();
      body = `${body}\n\n${footer}`;
    }
  }

  if (usedCurated && !hasAutoChangelog(body) && (commits !== null || Boolean(baseTag))) {
    const remaining = maxBodyChars - (metaHeader.length + 1 + body.length + 2 + 1);
    const autoBlock = renderAutoChangelogSection({
      version,
      baseTag,
      repo,
      commits,
      maxChars: remaining,
    });
    if (autoBlock) {
      body = `${body}\n\n${autoBlock}`;
    }
  }

  return `${metaHeader}\n${body}\n`;
}

function main() {
  let opts;
  try {
    opts = parseArgs(process.argv.slice(2));
  } catch (e) {
    if (!(e instanceof UsageError)) throw e;
    console.error(e.message);
    process.exit(2);
  }

  const rendered = renderReleaseNotes(opts);
  if (opts.outFile) {
    fs.writeFileSync(opts.outFile, rendered, 'utf8');
  } else {
    process.stdout.write(rendered);
  }
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) main();

export {
  AUTO_CHANGELOG_MARKER,
  FOOTER_MARKER,
  MAX_RELEASE_BODY_CHARS,
  RELEASE_META_PREFIX,
  VALID_LEVELS,
  UsageError,
  formatReleaseMetadataComment,
  hasAutoChangelog,
  hasDownloadsFooter,
  parseArgs,
  parseFrontmatter,
  parseReleaseMetadataComment,
  renderAutoChangelogSection,
  renderDownloadsFooter,
  renderDownloadsSection,
  renderReleaseNotes,
  stripAutoChangelog,
  stripDownloadsFooter,
  validateStructuredNotes,
};
