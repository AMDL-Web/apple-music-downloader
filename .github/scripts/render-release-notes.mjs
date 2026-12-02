#!/usr/bin/env node
// Renders the final bilingual GitHub Release body in a single pass during
// release.yml's prepare job:
//   1. Uses .github/release-notes/<version>.md when present and non-empty,
//      else uses an explicit --notes override when provided,
//      else falls back to generate-changelog.js for the commit range.
//   2. Appends a concise bilingual Packages & Install footer whose bundled
//      FFmpeg version, license, and source link are read dynamically from
//      apps/desktop/ffmpeg-pin.json (skipped if already present). When
//      --docker false is passed (for example RC fast-track releases that skip
//      Docker publishing), the Docker image reference is omitted.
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
  let notesText = '';
  let repo = DEFAULT_REPO;
  let notesDir = '.github/release-notes';
  let ffmpegPinPath = 'apps/desktop/ffmpeg-pin.json';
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
    else if (arg === '--notes') {
      const v = args[++i];
      if (v === undefined) throw new UsageError('--notes needs a value');
      notesText = v;
    } else if (arg === '--repo') repo = value();
    else if (arg === '--notes-dir') notesDir = value();
    else if (arg === '--ffmpeg-pin') ffmpegPinPath = value();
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
  return { version, baseTag, prerelease, docker, notesText, repo, notesDir, ffmpegPinPath, outFile };
}

function loadFfmpegPin(pinPath) {
  const raw = fs.readFileSync(pinPath, 'utf8');
  const pin = JSON.parse(raw);
  if (!pin?.version || !pin?.release || !pin?.source_url) {
    throw new Error(`invalid ffmpeg pin file: ${pinPath}`);
  }
  return {
    version: String(pin.version),
    release: String(pin.release),
    license: String(pin.license || 'LGPL-2.1-or-later'),
    sourceUrl: String(pin.source_url),
  };
}

function hasDownloadsFooter(body, { checkLegacyHeadings = true } = {}) {
  if (body.includes(FOOTER_MARKER)) return true;
  if (!checkLegacyHeadings) return false;
  return /^## (?:Desktop app|Packages & Install(?:\s*·.*)?)\s*$/m.test(body);
}

function renderDownloadsFooter({ version, prerelease, docker = true, repo, ffmpeg }) {
  const dockerTag = version.replace(/^v/, '');
  const installDoc = `https://github.com/${repo}/blob/${version}/docs/install.md#the-desktop-app`;
  const imageRef = `ghcr.io/${repo.toLowerCase()}:${dockerTag}`;

  const cliParts = [
    `\`amdl_${version}_*\` archives with \`SHA256SUMS\`, \`amdl.rb\`, and \`amdl.json\``,
  ];
  if (docker) {
    cliParts.push(`Docker: \`${imageRef}\``);
  }
  cliParts.push(`[Install guide / 安装文档](${installDoc})`);

  const lines = [
    FOOTER_MARKER,
    '---',
    '',
    '## Packages & Install · 安装包与说明',
    '',
    `- **Desktop app / 桌面端**: \`amdl-desktop-*\` for macOS (\`.dmg\`, Apple Silicon \`arm64\` / Intel \`amd64\`), Windows (\`-setup-*.exe\`), and Linux (\`.deb\`, \`.tar.gz\`). Bundles minimal LGPL-2.1+ FFmpeg ${ffmpeg.version} ([source & build info](${ffmpeg.sourceUrl})). Packages are not yet code-signed, so the OS prompts once on first launch:`,
    '  - **macOS**: drag **AMDL** to Applications and open it. If Gatekeeper blocks it, allow it in *System Settings › Privacy & Security › Open Anyway*, or run `xattr -dr com.apple.quarantine /Applications/AMDL.app`.（首次打开若被拦，请在「系统设置 › 隐私与安全性」点击「仍要打开」，或执行上述 `xattr` 命令。）',
    '  - **Windows**: click *More info › Run anyway* when SmartScreen prompts.（SmartScreen 提示时点「更多信息 › 仍要运行」。）',
    `- **CLI & Server / 命令行与服务端**: ${cliParts.join(' · ')}`,
  ];

  if (prerelease) {
    lines.push(
      `- **Prerelease install / 预发布安装**: \`curl -fsSL https://raw.githubusercontent.com/${repo}/main/deploy/install/install.sh | sh -s -- --version ${version}\` (does not move \`latest\` / 不会覆盖正式版 \`latest\` 标签).`,
    );
  }

  return lines.join('\n') + '\n';
}

function renderReleaseNotes({
  version,
  baseTag = null,
  prerelease = version.includes('-'),
  docker = true,
  notesText = '',
  repo = DEFAULT_REPO,
  notesDir = '.github/release-notes',
  ffmpegPinPath = 'apps/desktop/ffmpeg-pin.json',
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

  const ffmpeg = loadFfmpegPin(ffmpegPinPath);
  const footer = renderDownloadsFooter({ version, prerelease, docker, repo, ffmpeg });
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
  loadFfmpegPin,
  parseArgs,
  renderDownloadsFooter,
  renderReleaseNotes,
};
