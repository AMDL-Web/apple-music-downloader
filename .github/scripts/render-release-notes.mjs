#!/usr/bin/env node
// Renders the final GitHub Release body in a single pass during
// release.yml's prepare job:
//   1. Uses .github/release-notes/<version>.md when present and non-empty,
//      else uses an explicit --notes override when provided,
//      else falls back to generate-changelog.js for the commit range.
//   2. Injects cleanly separated English and Simplified Chinese Packages &
//      Install sections (skipped if already present): inside `## English` and
//      `## 简体中文` when both headings exist, or appended as standalone
//      sections at the bottom otherwise. When --docker false is passed (for
//      example RC fast-track releases that skip Docker publishing), the Docker
//      image row is omitted.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  classifyCommits,
  generateMd,
  getCommits,
} from './generate-changelog.js';

const FOOTER_MARKER = '<!-- amdl-downloads-footer -->';
const DEFAULT_REPO = 'AMDL-Web/apple-music-downloader';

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

function hasDownloadsFooter(body, { checkLegacyHeadings = true } = {}) {
  if (body.includes(FOOTER_MARKER)) return true;
  if (!checkLegacyHeadings) return false;
  return /^#{2,3} (?:Desktop app|Packages & Install(?:\s*·.*)?|安装包与说明)\s*$/m.test(body);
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
      '- **可选播放器：** 桌面端默认不带播放器，请在「设置」中按需安装 `amdl-player-*`，无需单独运行。',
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
    '- **Optional player:** Desktop does not bundle a player; install `amdl-player-*` from **Settings** (do not run it directly).',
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
    const h2Match = line.match(/^## (.+?)\s*$/);
    if (h2Match) {
      headings.push({ index: i, title: h2Match[1] });
    }
  }
  return headings;
}

function sectionInsertIndex(lines, headingPos, headings) {
  const nextHeading = headings[headingPos + 1];
  let end = nextHeading ? nextHeading.index : lines.length;
  // Walk back past blank lines and an optional `---` divider before the next H2.
  let cursor = end - 1;
  while (cursor > headings[headingPos].index && lines[cursor].trim() === '') {
    cursor--;
  }
  if (nextHeading && /^---+\s*$/.test(lines[cursor])) {
    end = cursor;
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
}) {
  const notesPath = path.join(notesDir, `${version}.md`);
  let body = '';
  let fromRepoFile = false;
  if (fs.existsSync(notesPath)) {
    body = fs.readFileSync(notesPath, 'utf8').trim();
    fromRepoFile = Boolean(body);
  }

  if (!body && notesText && notesText.trim()) {
    body = notesText.trim();
  }

  if (!body) {
    const resolvedCommits = commits ?? getCommits(baseTag || null);
    const classified = classifyCommits(resolvedCommits, false);
    body = generateMd(classified, version, baseTag || null, false, `https://github.com/${repo}`).trim();
  }

  if (hasDownloadsFooter(body, { checkLegacyHeadings: fromRepoFile })) {
    return body + '\n';
  }

  const footerOpts = { version, prerelease, docker, fullDesktopMatrix, repo };
  const injected = injectBilingualDownloads(body, footerOpts);
  if (injected) {
    return injected;
  }

  const footer = renderDownloadsFooter(footerOpts);
  return `${body}\n\n${footer}`;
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
  FOOTER_MARKER,
  UsageError,
  hasDownloadsFooter,
  parseArgs,
  renderDownloadsFooter,
  renderDownloadsSection,
  renderReleaseNotes,
};
