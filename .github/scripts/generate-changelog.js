#!/usr/bin/env node
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const changelogPath = path.join(__dirname, '..', '..', 'CHANGELOG.md');

const SECTIONS = [
  { key: 'breaking', title: 'Breaking Changes' },
  { key: 'feat', title: 'New Features' },
  { key: 'fix', title: 'Fixes' },
  { key: 'improved', title: 'Improvements' },
  { key: 'docs', title: 'Documentation' },
  { key: 'maintenance', title: 'Maintenance & CI' },
];

const typeMap = {
  feat: 'feat',
  fix: 'fix',
  refactor: 'improved',
  perf: 'improved',
  rft: 'improved',
  docs: 'docs',
  doc: 'docs',
  ci: 'maintenance',
  test: 'maintenance',
  chore: 'maintenance',
  style: 'maintenance',
  build: 'maintenance',
};

// Commits without a Conventional Commits prefix are classified by keyword.
const chineseKeywords = {
  '新增': 'feat',
  '修复': 'fix',
  '更新': 'improved',
  '改进': 'improved',
  '优化': 'improved',
  '重构': 'improved',
  '文档': 'docs',
};

const IGNORE_PREFIXES = /^(?:build|style|debug)\s*(?:\([^)]*\))*!?:\s*/;
const RELEASE_TRIGGER_SUBJECT = /^release:\s+v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?(?:\s+\(#\d+\))?$/;

// type, optional (scope), optional "!" marking a breaking change.
const CONVENTIONAL_PREFIX = /^(?<prefix>\w+)(?:\((?<scope>[^)]+)\))?(?<breaking>!)?:\s*/;
const BREAKING_TRAILER = /^BREAKING[ -]CHANGE:\s*/im;

const USAGE = `
Usage: node generate-changelog.js [options]

Options:
  --tag, -t <tag>                release tag name
  --base, --latest, -b <tag>     base tag to compare from
  -wh, --with-hash               append short commit hash links
  -wc, --with-commitizen         keep the Conventional Commits prefix
  --output-only                  print the changelog to stdout without writing CHANGELOG.md
  --skeleton                     generate a structured bilingual release-notes drafting skeleton
  --out <path>                   write --skeleton or changelog output to <path>
  --force                        allow --out to overwrite an existing file
  -h, --help                     show this help
`;

class UsageError extends Error {}

// An unknown flag or a flag without its value is an error, never a silent
// default: a mistyped --tag would otherwise write the notes for another range.
function parseArgs(args) {
  let tagName = null;
  let latest = null;
  let withHash = false;
  let withCommitizen = false;
  let outputOnly = false;
  let skeleton = false;
  let outPath = null;
  let force = false;
  let help = false;

  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    const value = () => {
      const v = args[++i];
      if (v === undefined || v.startsWith('-')) throw new UsageError(`${arg} needs a value`);
      return v;
    };
    if (arg === '--tag' || arg === '-t') {
      tagName = value();
    } else if (arg === '--base' || arg === '--latest' || arg === '-b') {
      latest = value();
    } else if (arg === '-wh' || arg === '--with-hash') {
      withHash = true;
    } else if (arg === '-wc' || arg === '--with-commitizen') {
      withCommitizen = true;
    } else if (arg === '--output-only') {
      outputOnly = true;
    } else if (arg === '--skeleton') {
      skeleton = true;
    } else if (arg === '--out') {
      outPath = value();
    } else if (arg === '--force') {
      force = true;
    } else if (arg === '--help' || arg === '-h') {
      help = true;
    } else {
      throw new UsageError(`unknown argument: ${arg}`);
    }
  }

  return { tagName, latest, withHash, withCommitizen, outputOnly, skeleton, outPath, force, help };
}

function callGit(args, trim = true, cwd = undefined) {
  try {
    const output = execFileSync('git', args, {
      encoding: 'utf-8',
      stdio: ['pipe', 'pipe', 'pipe'],
      maxBuffer: 10 * 1024 * 1024,
      ...(cwd ? { cwd } : {}),
    });
    return trim ? output.trim() : output;
  } catch {
    return '';
  }
}

function getLatestTag() {
  return callGit(['describe', '--tags', '--match', 'v*', '--abbrev=0']) || null;
}

function getCurrentTag() {
  return callGit(['describe', '--tags', '--match', 'v*']) || null;
}

function parseCategory(message, trailers = '', body = '') {
  const m = message.match(CONVENTIONAL_PREFIX);
  // A breaking change is listed whatever its type, build! included.
  if ((m && m.groups.breaking) || BREAKING_TRAILER.test(trailers || '') || BREAKING_TRAILER.test(body || '')) {
    return 'breaking';
  }
  if (IGNORE_PREFIXES.test(message) || RELEASE_TRIGGER_SUBJECT.test(message.trim())) {
    return null;
  }

  if (m) {
    const prefix = m.groups.prefix.toLowerCase();
    return typeMap[prefix] || 'maintenance';
  }

  for (const [keyword, category] of Object.entries(chineseKeywords)) {
    if (message.includes(keyword)) {
      return category;
    }
  }

  return 'maintenance';
}

function parseCoAuthors(trailers = '') {
  const coAuthors = [];
  const trailerPattern = /^Co-authored-by:\s*(.+?)\s*<([^<>]+)>\s*$/gim;

  for (const match of trailers.matchAll(trailerPattern)) {
    coAuthors.push({
      author: match[1].trim(),
      email: match[2].trim(),
    });
  }

  return coAuthors;
}

function parseGitLog(output) {
  if (!output) return [];

  const commits = [];
  const fields = output.split('\0');
  if (fields.at(-1) === '') fields.pop();

  for (let i = 0; i + 4 < fields.length; i += 5) {
    const [trailers, body = ''] = fields[i + 4].split('\x1f');
    commits.push({
      hash: fields[i],
      author: fields[i + 1],
      email: fields[i + 2],
      message: fields[i + 3],
      trailers,
      body,
      coAuthors: parseCoAuthors(trailers),
    });
  }

  return commits;
}

function getCommits(latest = null, cwd = undefined) {
  const args = [
    'log',
    '--no-show-signature',
    '-z',
    // Keep Git's parsed Co-authored-by trailers separate from the raw body via
    // ASCII unit separator (\x1f) so space-separated `BREAKING CHANGE:` footers
    // (which Git's trailer parser omits) are still detected cleanly.
    '--format=%H%x00%aN%x00%aE%x00%s%x00%(trailers:key=Co-authored-by,key=BREAKING-CHANGE)%x1f%b',
  ];

  if (latest) {
    args.push(`${latest}..HEAD`);
  } else {
    args.push('-n', '50', 'HEAD');
  }

  return parseGitLog(callGit(args, false, cwd));
}

// Turns a git identity into a changelog credit. "@" is added only when the
// identity maps reliably to a GitHub user account: prefixing a display name
// such as "Yangjunwei Liang" or a "[bot]" login would produce broken or
// unrelated mentions.
function formatAuthor(author, email) {
  const name = (author || '').trim();
  const mail = (email || '').trim().toLowerCase();

  if ((name.toLowerCase() === 'codex' || mail === 'codex@openai.com') &&
      (mail === 'noreply@openai.com' || mail === 'codex@openai.com')) {
    return '@codex';
  }
  // Any Claude model name ("Claude Opus 5.5", "Claude") credits @claude.
  if (/^claude\b/i.test(name) && mail === 'noreply@anthropic.com') {
    return '@claude';
  }

  // GitHub App bot noreply addresses (e.g. "341015624+lyjw-antigravity[bot]@users.noreply.github.com").
  // Keep a human-readable model display name when present (e.g. "Gemini 4 Neon");
  // otherwise keep the plain bot login without an invalid "@...[bot]" mention.
  const botNoreply = /^(?:\d+\+)?([A-Za-z0-9-]+)\[bot\]@users\.noreply\.github\.com$/i.exec(mail);
  if (botNoreply) {
    if (name && !/\[bot\]$/i.test(name)) {
      return name;
    }
    return `${botNoreply[1]}[bot]`;
  }

  // GitHub user noreply addresses carry the login: "123+LOGIN@users.noreply.github.com"
  // or the older "LOGIN@users.noreply.github.com".
  const noreply = /^(?:\d+\+)?([A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?)@users\.noreply\.github\.com$/.exec(email || '');
  if (noreply) {
    return `@${noreply[1]}`;
  }
  // A name shaped like a GitHub login, from a non-bot address, is assumed to
  // be that login.
  if (/^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$/.test(name) && !/^no-?reply@/i.test(mail)) {
    return `@${name}`;
  }
  return name;
}

function formatAuthors(authors = []) {
  const formattedAuthors = [];
  const seen = new Set();

  for (const identity of authors) {
    if (!identity?.author || identity.author === 'web-flow') continue;

    const formatted = formatAuthor(identity.author, identity.email);
    const key = formatted.toLowerCase();
    if (!key || seen.has(key)) continue;

    seen.add(key);
    formattedAuthors.push(formatted);
  }

  return formattedAuthors.join(', ');
}

function extractPrNumber(message) {
  const m = /\(#(\d+)\)\s*$/.exec(message || '');
  return m ? m[1] : null;
}

function classifyCommits(commits, withCommitizen = false) {
  const categories = Object.fromEntries(SECTIONS.map((s) => [s.key, []]));
  const contributorMap = new Map();
  const prIndex = new Map();

  for (const commit of commits) {
    if (commit.message.includes('[skip changelog]')) continue;

    // Version-bump commits made by CI are not release content.
    if (/^chore:\s*update\s+version\s+to\s+.+/i.test(commit.message)) continue;

    const category = parseCategory(commit.message, commit.trailers, commit.body);
    if (!category) continue;

    const match = commit.message.match(CONVENTIONAL_PREFIX);
    const scope = match?.groups?.scope?.trim() || null;
    let message = commit.message;
    if (!withCommitizen) {
      message = message.replace(CONVENTIONAL_PREFIX, '');
    }

    const authors = [
      { author: commit.author, email: commit.email },
      ...(commit.coAuthors || []),
    ];

    for (const identity of authors) {
      if (identity.author && identity.author !== 'web-flow') {
        const formatted = formatAuthor(identity.author, identity.email);
        const key = formatted.toLowerCase();
        if (key && !contributorMap.has(key)) {
          contributorMap.set(key, formatted);
        }
      }
    }

    const pr = extractPrNumber(commit.message);
    const shortHash = (commit.hash || '').slice(0, 8);
    if (pr && prIndex.has(pr)) {
      const existing = prIndex.get(pr);
      existing.hashes.push(shortHash);
      existing.authors.push(...authors);
      continue;
    }

    const entry = {
      message,
      scope,
      pr,
      authors,
      hash: shortHash,
      hashes: shortHash ? [shortHash] : [],
    };
    if (pr) prIndex.set(pr, entry);
    categories[category].push(entry);
  }

  return { categories, contributors: Array.from(contributorMap.values()) };
}

function getGitHubRepoUrl() {
  const remoteUrl = callGit(['remote', 'get-url', 'origin']);
  if (!remoteUrl) return null;

  let repoPath = remoteUrl;
  if (repoPath.startsWith('git@github.com:')) {
    repoPath = repoPath.replace('git@github.com:', 'https://github.com/');
  }
  return repoPath.replace(/\.git$/, '');
}

function formatEntryLine(item, { withHash = false, repoUrl = null } = {}) {
  let text = item.message;
  if (item.scope && !text.startsWith(`${item.scope}:`)) {
    text = `**${item.scope}**: ${text}`;
  }
  let line = `- ${text}`;
  if (withHash && item.hash) {
    if (repoUrl) {
      line += ` ([${item.hash}](${repoUrl}/commit/${item.hash}))`;
    } else {
      line += ` (${item.hash})`;
    }
  }
  return line;
}

function generateMd(
  classifiedData,
  tagName,
  latest,
  withHash = false,
  repoUrl = getGitHubRepoUrl(),
  { includeTitle = true } = {},
) {
  const { categories, contributors } = classifiedData;
  const now = new Date().toISOString().slice(0, 10);
  const lines = [];

  if (includeTitle) {
    lines.push(tagName ? `# ${tagName}` : `# Changelog (${now})`);
    lines.push('');

    if (latest && repoUrl) {
      const endTag = tagName || 'HEAD';
      lines.push(`[Full Changelog](${repoUrl}/compare/${latest}...${endTag})`);
      lines.push('');
    } else if (latest) {
      lines.push(`\`${latest}...${tagName || 'HEAD'}\``);
      lines.push('');
    }
  }

  for (const section of SECTIONS) {
    const items = categories[section.key] || [];
    if (items.length === 0) continue;
    lines.push(`## ${section.title}`);
    lines.push('');
    for (const item of items) {
      lines.push(formatEntryLine(item, { withHash, repoUrl }));
    }
    lines.push('');
  }
  if (!includeTitle) {
    if (latest && repoUrl) {
      const endTag = tagName || 'HEAD';
      lines.push(`[Full Changelog](${repoUrl}/compare/${latest}...${endTag})`);
      lines.push('');
    } else if (latest) {
      lines.push(`\`${latest}...${tagName || 'HEAD'}\``);
      lines.push('');
    }
  }
  if (contributors.length > 0) {
    lines.push(`**Contributors:** ${contributors.join(', ')}`);
    lines.push('');
  }

  return lines.join('\n').trimEnd() + '\n';
}

function generateSkeletonMd(classifiedData, tagName, latest, repoUrl = getGitHubRepoUrl()) {
  const { categories, contributors } = classifiedData;
  const endTag = tagName || 'vX.Y.Z';
  const compare = latest && repoUrl
    ? ` · [Full Changelog](${repoUrl}/compare/${latest}...${endTag})`
    : '';
  const hasBreaking = (categories.breaking || []).length > 0;
  const level = hasBreaking ? 'breaking' : 'standard';

  const renderTier = (keys, heading, placeholder) => {
    const items = keys.flatMap((k) => (categories[k] || []).map((item) => ({ section: k, ...item })));
    if (items.length === 0 && !placeholder) return [];
    const bullets = items.length > 0
      ? items.map((i) => `- <!-- [${i.section}] --> ${i.message}`)
      : [placeholder];
    return [`### ${heading}`, '', ...bullets, ''];
  };

  const enSections = [
    ...renderTier(['breaking'], 'Breaking Changes', hasBreaking ? '- <!-- Describe what broke and required user action -->' : null),
    ...renderTier([], 'Upgrade & Migration', null),
    ...renderTier([], 'Security', null),
    ...renderTier(['feat'], 'New Features', !hasBreaking && (categories.feat || []).length === 0 ? '- <!-- Summarize key new capabilities -->' : null),
    ...renderTier(['improved'], 'Improvements', null),
    ...renderTier(['fix'], 'Fixes', null),
  ];

  const zhSections = [
    ...renderTier(['breaking'], '破坏性改动', hasBreaking ? '- <!-- 说明破坏性改动及用户需要采取的操作 -->' : null),
    ...renderTier([], '升级与迁移', null),
    ...renderTier([], '安全更新', null),
    ...renderTier(['feat'], '新功能', !hasBreaking && (categories.feat || []).length === 0 ? '- <!-- 概括本版本核心新功能 -->' : null),
    ...renderTier(['improved'], '优化与改进', null),
    ...renderTier(['fix'], '问题修复', null),
  ];

  return [
    '---',
    `level: ${level} # standard | important | breaking`,
    'summary:',
    '  en: "One-line summary of this release."',
    '  zh-Hans: "一句话概括本版本的核心变化。"',
    '---',
    '<!-- DRAFT CHECKLIST (remove this comment before committing):',
    '  1. Replace summary.en (plain English, ideally <= 180 chars — rendered as the top social-preview lead) and summary.zh-Hans, and set level: standard | important | breaking.',
    '  2. Do not add a top `# vX.Y.Z` heading (GitHub Release title already displays `AMDL vX.Y.Z`).',
    '  3. Use ONLY canonical headings in order: Breaking Changes / Upgrade & Migration / Security / New Features / Improvements / Fixes (and Chinese counterparts).',
    '  4. Keep EN and ZH section tiers aligned, remove all draft comments, and run `make lint-release-notes`. -->',
    '',
    `[English](#english) · [简体中文](#简体中文)${compare}`,
    '',
    '## English',
    '',
    ...enSections,
    contributors.length > 0 ? `**Contributors:** ${contributors.join(', ')}` : '',
    '',
    '---',
    '',
    '## 简体中文',
    '',
    ...zhSections,
    contributors.length > 0 ? `**贡献者：** ${contributors.join('、')}` : '',
    '',
  ].filter((line, idx, arr) => !(line === '' && arr[idx - 1] === '')).join('\n');
}

function writeToFile(content, append = false) {
  if (append) {
    fs.appendFileSync(changelogPath, '\n' + content, 'utf8');
  } else {
    fs.writeFileSync(changelogPath, content, 'utf8');
  }
}

function main() {
  let options;
  try {
    options = parseArgs(process.argv.slice(2));
  } catch (e) {
    if (!(e instanceof UsageError)) throw e;
    console.error(`${e.message}\n${USAGE}`);
    process.exit(2);
  }
  if (options.help) {
    console.log(USAGE);
    return;
  }
  const { tagName, latest, withHash, withCommitizen, outputOnly, skeleton, outPath, force } = options;

  const resolvedLatest = latest || getLatestTag();
  const resolvedTagName = tagName || getCurrentTag();

  if (!outputOnly && !skeleton) {
    console.log('📊 Generating changelog...');
    if (resolvedLatest) console.log(`📌 From: ${resolvedLatest}`);
    if (resolvedTagName) console.log(`🏷️  To: ${resolvedTagName}`);
    console.log('');
  }

  const commits = getCommits(resolvedLatest);
  if (commits.length === 0) {
    if (!outputOnly && !skeleton) {
      console.log('⚠️  No commits found');
    }
    if (!skeleton) return;
  }

  const grouped = classifyCommits(commits, withCommitizen);
  const markdown = skeleton
    ? generateSkeletonMd(grouped, resolvedTagName, resolvedLatest)
    : generateMd(grouped, resolvedTagName, resolvedLatest, withHash);

  if (outPath) {
    if (fs.existsSync(outPath) && !force) {
      console.error(`Refusing to overwrite existing file: ${outPath} (pass --force to overwrite)`);
      process.exit(1);
    }
    fs.mkdirSync(path.dirname(outPath), { recursive: true });
    fs.writeFileSync(outPath, markdown, 'utf8');
    console.log(`Wrote release notes draft to ${outPath}`);
    console.log('Next: edit the draft, remove all <!-- ... --> comments, then run `make lint-release-notes`.');
    return;
  }

  if (outputOnly || skeleton) {
    process.stdout.write(markdown);
    return;
  }

  writeToFile(markdown, !!resolvedLatest);
  console.log('✅ Changelog updated: CHANGELOG.md');
  console.log('\n' + markdown);
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) main();

export {
  SECTIONS,
  UsageError,
  classifyCommits,
  extractPrNumber,
  parseArgs,
  parseCategory,
  formatAuthor,
  formatAuthors,
  generateMd,
  generateSkeletonMd,
  getCommits,
  getGitHubRepoUrl,
  parseCoAuthors,
  parseGitLog,
};
