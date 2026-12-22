#!/usr/bin/env node
// Strict linter for curated structured release notes in .github/release-notes/.
//
// Historical files up to and including LEGACY_BASELINE (v2.7.0) are exempt by
// default when scanning the directory so published history stays untouched.
// Every new curated release note (> v2.7.0, or any file passed explicitly on
// the CLI) must pass all structural rules:
//   - Valid YAML frontmatter declaring `level: standard | important | breaking`
//     and concise bilingual `summary.en` + `summary.zh-Hans`.
//   - Optional top heading `# vX.Y.Z` (if present, must match filename version;
//     omitted by default because GitHub Release title displays `AMDL vX.Y.Z`).
//   - Both `## English` and `## 简体中文` blocks (and no extra H2 blocks).
//   - Every `###` subsection strictly within the 6 canonical tiered headings,
//     in severity order, without duplicates, and matching across EN and ZH.
//   - Consistency between `level`, `auto_install`, and section contents.
//   - No empty sections, hand-written download tables, or leftover draft
//     comments / placeholders (TODO, TBD, FIXME, vX.Y.Z).
//
// Usage:
//   node .github/scripts/lint-release-notes.mjs [--dir <dir>] [--strict-all] [file ...]
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  hasDownloadsFooter,
  parseFrontmatter,
  validateStructuredNotes,
} from './render-release-notes.mjs';

const LEGACY_BASELINE = '2.7.0';
const VERSION_FILE_RE = /^v(\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)\.md$/;

// Canonical tiered subsections in display/severity order.
const CANONICAL_SECTIONS = [
  { kind: 'breaking', en: ['Breaking Changes'], zh: ['破坏性改动'] },
  { kind: 'migration', en: ['Upgrade & Migration'], zh: ['升级与迁移', '升级与迁移说明'] },
  { kind: 'security', en: ['Security'], zh: ['安全更新', '安全修复'] },
  { kind: 'features', en: ['New Features'], zh: ['新功能'] },
  { kind: 'improvements', en: ['Improvements'], zh: ['优化与改进'] },
  { kind: 'fixes', en: ['Fixes'], zh: ['问题修复'] },
];

const PLACEHOLDER_SUMMARIES = new Set([
  'one-line summary of this release.',
  '一句话概括本版本的核心变化。',
]);

const MAX_SUMMARY_EN_CHARS = 240;
const MAX_SUMMARY_ZH_CHARS = 120;

const PLACEHOLDER_TOKEN_RE = /\b(?:TODO|TBD|FIXME)\b|vX\.Y\.Z/;

function parseSemver(ver) {
  const clean = String(ver || '').trim().replace(/^v/, '').split('+')[0];
  const [core, pre = ''] = clean.split('-', 2);
  const parts = core.split('.').map((n) => Number.parseInt(n, 10));
  if (parts.length !== 3 || parts.some((n) => Number.isNaN(n))) return null;
  return { major: parts[0], minor: parts[1], patch: parts[2], pre };
}

function compareSemver(a, b) {
  const pa = parseSemver(a);
  const pb = parseSemver(b);
  if (!pa || !pb) return 0;
  for (const key of ['major', 'minor', 'patch']) {
    if (pa[key] !== pb[key]) return pa[key] < pb[key] ? -1 : 1;
  }
  if (!pa.pre && !pb.pre) return 0;
  if (!pa.pre) return 1;
  if (!pb.pre) return -1;
  const ap = pa.pre.split('.');
  const bp = pb.pre.split('.');
  for (let i = 0; i < Math.max(ap.length, bp.length); i++) {
    const x = ap[i] ?? '';
    const y = bp[i] ?? '';
    if (x === y) continue;
    const xi = /^\d+$/.test(x) ? Number(x) : null;
    const yi = /^\d+$/.test(y) ? Number(y) : null;
    if (xi !== null && yi !== null) return xi < yi ? -1 : 1;
    return x < y ? -1 : 1;
  }
  return 0;
}

function isLegacyReleaseVersion(version) {
  const parsed = parseSemver(version);
  if (!parsed) return false;
  return compareSemver(version, LEGACY_BASELINE) <= 0;
}

function stripFencedBlocks(lines) {
  const kept = [];
  let fence = null;
  for (let i = 0; i < lines.length; i++) {
    const line = lines[i];
    const m = line.match(/^\s*(`{3,}|~{3,})(.*)$/);
    if (m) {
      const marker = m[1];
      const rest = m[2];
      if (!fence) {
        if (!(marker[0] === '`' && rest.includes('`'))) {
          fence = { char: marker[0], len: marker.length };
          continue;
        }
      } else if (marker[0] === fence.char && marker.length >= fence.len && /^\s*$/.test(rest)) {
        fence = null;
        continue;
      }
    }
    if (!fence) kept.push({ line, index: i });
  }
  return kept;
}

function matchCanonicalHeading(locale, title) {
  const clean = String(title || '').trim();
  for (let rank = 0; rank < CANONICAL_SECTIONS.length; rank++) {
    const entry = CANONICAL_SECTIONS[rank];
    const allowed = locale === 'en' ? entry.en : entry.zh;
    if (allowed.includes(clean)) {
      return { kind: entry.kind, rank, title: clean };
    }
  }
  return null;
}

function allowedHeadingsList(locale) {
  return CANONICAL_SECTIONS.map((s) => (locale === 'en' ? s.en[0] : s.zh[0])).join(', ');
}

function hasNonEmptyContent(lines, start, end) {
  let inComment = false;
  for (let i = start; i < end; i++) {
    let text = lines[i].trim();
    if (!text) continue;
    if (inComment) {
      const closeIdx = text.indexOf('-->');
      if (closeIdx === -1) continue;
      inComment = false;
      text = text.slice(closeIdx + 3).trim();
      if (!text) continue;
    }
    while (text.includes('<!--')) {
      const openIdx = text.indexOf('<!--');
      const closeIdx = text.indexOf('-->', openIdx + 4);
      if (closeIdx === -1) {
        text = text.slice(0, openIdx).trim();
        inComment = true;
        break;
      }
      text = (text.slice(0, openIdx) + text.slice(closeIdx + 3)).trim();
    }
    if (text && !/^---+$/.test(text)) {
      return true;
    }
  }
  return false;
}

function isAllowedSystemComment(trimmedFromOpen) {
  const inner = trimmedFromOpen.slice(4).trimStart();
  return inner.startsWith('amdl-release:') || inner.startsWith('amdl-downloads-footer');
}

/**
 * Strictly validates curated release-note markdown content.
 * Returns `{ ok, errors, meta, sections }` (never throws on validation errors).
 */
function lintReleaseNotesContent(rawText, { version = '', filePath = '' } = {}) {
  const errors = [];
  const normalized = String(rawText || '').replace(/\r\n/g, '\n');

  if (!normalized.trim()) {
    return { ok: false, errors: ['Release notes file is empty.'], meta: null, sections: null };
  }

  let parsedFm;
  try {
    parsedFm = parseFrontmatter(normalized);
  } catch (err) {
    return { ok: false, errors: [err.message], meta: null, sections: null };
  }

  if (!parsedFm.hasFrontmatter) {
    errors.push('Missing required YAML frontmatter (`---\\nlevel: standard | important | breaking\\n...\\n---`).');
  }

  let validated = null;
  try {
    validated = validateStructuredNotes(normalized, { requireFrontmatter: true });
  } catch (err) {
    errors.push(err.message);
  }

  const meta = parsedFm.meta || {};
  const body = parsedFm.body;

  // Frontmatter bilingual summary checks (summary.en is rendered as the top
  // social-preview lead on GitHub Releases, so keep it concise plain prose).
  const enSum = String(meta?.summary?.en || '').trim();
  const zhSum = String(meta?.summary?.['zh-Hans'] || '').trim();
  if (!enSum) {
    errors.push('Frontmatter must include non-empty `summary.en`.');
  } else if (PLACEHOLDER_SUMMARIES.has(enSum.toLowerCase())) {
    errors.push('Frontmatter `summary.en` still contains the default skeleton placeholder.');
  } else {
    if (enSum.length > MAX_SUMMARY_EN_CHARS) {
      errors.push(`Frontmatter \`summary.en\` is too long (${enSum.length} chars; keep <= ${MAX_SUMMARY_EN_CHARS} chars, ideally <= 180 for clean social preview cards).`);
    }
    if (/^#/.test(enSum)) {
      errors.push('Frontmatter `summary.en` must be plain prose, not a Markdown heading.');
    }
  }
  if (!zhSum) {
    errors.push('Frontmatter must include non-empty `summary.zh-Hans`.');
  } else if (PLACEHOLDER_SUMMARIES.has(zhSum.toLowerCase())) {
    errors.push('Frontmatter `summary.zh-Hans` still contains the default skeleton placeholder.');
  } else if (zhSum.length > MAX_SUMMARY_ZH_CHARS) {
    errors.push(`Frontmatter \`summary.zh-Hans\` is too long (${zhSum.length} chars; keep <= ${MAX_SUMMARY_ZH_CHARS} chars).`);
  }

  // Reject hand-written downloads footer (CI appends it automatically).
  if (hasDownloadsFooter(body, { checkLegacyHeadings: true })) {
    errors.push('Do not include `Packages & Install` / `安装包与说明` download tables in source notes; CI appends them automatically.');
  }

  const lines = body.split('\n');
  const unfenced = stripFencedBlocks(lines);

  // Reject leftover single- or multi-line HTML draft comments and placeholder
  // tokens outside fenced code blocks (without regex-based HTML matching).
  let inDraftComment = false;
  for (const { line, index } of unfenced) {
    let cursor = 0;
    while (cursor < line.length) {
      if (inDraftComment) {
        const closeIdx = line.indexOf('-->', cursor);
        if (closeIdx === -1) break;
        inDraftComment = false;
        cursor = closeIdx + 3;
        continue;
      }
      const openIdx = line.indexOf('<!--', cursor);
      if (openIdx === -1) break;
      const fromOpen = line.slice(openIdx);
      if (!isAllowedSystemComment(fromOpen)) {
        errors.push(`Line ${index + 1}: remove draft HTML comment before committing (${line.trim().slice(0, 60)}).`);
      }
      const closeIdx = line.indexOf('-->', openIdx + 4);
      if (closeIdx === -1) {
        inDraftComment = true;
        break;
      }
      cursor = closeIdx + 3;
    }
    if (PLACEHOLDER_TOKEN_RE.test(line)) {
      errors.push(`Line ${index + 1}: remove placeholder marker (${line.trim().slice(0, 60)}).`);
    }
  }

  // Optional top-level `# vX.Y.Z` heading: omitted by default (GitHub Release
  // title already shows `AMDL vX.Y.Z`), but validated when present.
  const expectedVer = version ? (version.startsWith('v') ? version : `v${version}`) : '';
  const h1 = unfenced.find(({ line }) => /^# /.test(line));
  if (h1 && expectedVer && h1.line.trim() !== `# ${expectedVer}`) {
    errors.push(`Top-level heading "${h1.line.trim()}" does not match filename version "# ${expectedVer}".`);
  }

  // Inspect H2 / H3 / H4+ headings outside fenced code blocks.
  const h2s = [];
  const h3s = [];
  for (const { line, index } of unfenced) {
    const m = line.match(/^(#{2,6})\s+(.+?)\s*#*\s*$/);
    if (!m) continue;
    const depth = m[1].length;
    const title = m[2].trim();
    if (depth === 2) {
      h2s.push({ index, title });
    } else if (depth === 3) {
      h3s.push({ index, title });
    } else {
      errors.push(`Line ${index + 1}: avoid H${depth} heading "${title}"; use flat bullet items inside canonical H3 sections.`);
    }
  }

  const enH2 = h2s.find((h) => h.title === 'English');
  const zhH2 = h2s.find((h) => h.title === '简体中文');
  if (!enH2) errors.push('Missing required `## English` section.');
  if (!zhH2) errors.push('Missing required `## 简体中文` section.');
  for (const h of h2s) {
    if (h.title !== 'English' && h.title !== '简体中文') {
      errors.push(`Line ${h.index + 1}: unexpected H2 heading "## ${h.title}". Only \`## English\` and \`## 简体中文\` are allowed.`);
    }
  }
  if (enH2 && zhH2 && enH2.index > zhH2.index) {
    errors.push('`## English` must appear before `## 简体中文`.');
  }

  const localeSections = { en: [], zh: [] };
  if (enH2 && zhH2 && enH2.index < zhH2.index) {
    const ranges = [
      { locale: 'en', label: 'English', start: enH2.index, end: zhH2.index },
      { locale: 'zh', label: '简体中文', start: zhH2.index, end: lines.length },
    ];

    for (const r of ranges) {
      const localH3s = h3s.filter((h) => h.index > r.start && h.index < r.end);
      if (localH3s.length === 0) {
        errors.push(`\`## ${r.label}\` must contain at least one canonical \`###\` section (${allowedHeadingsList(r.locale)}).`);
        continue;
      }

      const seenKinds = new Set();
      let prevRank = -1;
      for (let i = 0; i < localH3s.length; i++) {
        const h = localH3s[i];
        const nextLine = i + 1 < localH3s.length ? localH3s[i + 1].index : r.end;
        const matched = matchCanonicalHeading(r.locale, h.title);
        if (!matched) {
          errors.push(
            `Line ${h.index + 1}: disallowed section heading "### ${h.title}" under \`## ${r.label}\`. Use only canonical tiered headings: ${allowedHeadingsList(r.locale)}.`
          );
          continue;
        }
        if (seenKinds.has(matched.kind)) {
          errors.push(`Line ${h.index + 1}: duplicate "${h.title}" section under \`## ${r.label}\`.`);
        } else {
          seenKinds.add(matched.kind);
        }
        if (matched.rank < prevRank) {
          errors.push(
            `Line ${h.index + 1}: section "### ${h.title}" is out of canonical severity order under \`## ${r.label}\` (${allowedHeadingsList(r.locale)}).`
          );
        }
        prevRank = Math.max(prevRank, matched.rank);

        if (!hasNonEmptyContent(lines, h.index + 1, nextLine)) {
          errors.push(`Line ${h.index + 1}: section "### ${h.title}" under \`## ${r.label}\` is empty; remove unused sections or add bullet items.`);
        }
        localeSections[r.locale].push(matched.kind);
      }
    }

    // Bilingual tier parity: EN and ZH must expose the exact same set of change tiers.
    const enSet = new Set(localeSections.en);
    const zhSet = new Set(localeSections.zh);
    for (const kind of enSet) {
      if (!zhSet.has(kind)) {
        const zhName = CANONICAL_SECTIONS.find((s) => s.kind === kind)?.zh[0] || kind;
        errors.push(`Bilingual mismatch: \`## English\` has "${kind}" section, but \`## 简体中文\` is missing \`### ${zhName}\`.`);
      }
    }
    for (const kind of zhSet) {
      if (!enSet.has(kind)) {
        const enName = CANONICAL_SECTIONS.find((s) => s.kind === kind)?.en[0] || kind;
        errors.push(`Bilingual mismatch: \`## 简体中文\` has "${kind}" section, but \`## English\` is missing \`### ${enName}\`.`);
      }
    }

    // Level <-> section consistency: `important` must justify elevation with Upgrade & Migration, Security, or auto_install: false.
    if (meta.level === 'important') {
      const hasImportantReason =
        enSet.has('migration') ||
        enSet.has('security') ||
        meta.auto_install === false;
      if (!hasImportantReason) {
        errors.push(
          '`level: important` requires `### Upgrade & Migration` / `### 升级与迁移`, `### Security` / `### 安全更新`, or `auto_install: false`; otherwise use `level: standard`.'
        );
      }
    }
  }

  return {
    ok: errors.length === 0,
    errors,
    filePath,
    meta: validated
      ? { level: validated.level, autoInstall: validated.autoInstall, summary: validated.summary }
      : null,
    sections: localeSections,
  };
}

function lintReleaseNotesDir(dir = '.github/release-notes', { strictAll = false } = {}) {
  if (!fs.existsSync(dir)) {
    return { checked: [], skipped: [], failures: [] };
  }
  const entries = fs.readdirSync(dir).sort();
  const checked = [];
  const skipped = [];
  const failures = [];

  for (const name of entries) {
    const m = VERSION_FILE_RE.exec(name);
    if (!m) continue;
    const version = `v${m[1]}`;
    const fullPath = path.join(dir, name);
    if (!strictAll && isLegacyReleaseVersion(version)) {
      skipped.push(fullPath);
      continue;
    }
    const content = fs.readFileSync(fullPath, 'utf8');
    const res = lintReleaseNotesContent(content, { version, filePath: fullPath });
    checked.push(fullPath);
    if (!res.ok) {
      failures.push({ filePath: fullPath, version, errors: res.errors });
    }
  }

  return { checked, skipped, failures };
}

function parseCliArgs(args) {
  let dir = '.github/release-notes';
  let strictAll = false;
  const files = [];
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (arg === '--dir') {
      dir = args[++i];
      if (!dir) throw new Error('--dir requires a path');
    } else if (arg === '--strict-all') {
      strictAll = true;
    } else if (arg === '--help' || arg === '-h') {
      return { help: true };
    } else if (arg.startsWith('-')) {
      throw new Error(`Unknown flag: ${arg}`);
    } else {
      files.push(arg);
    }
  }
  return { dir, strictAll, files, help: false };
}

function main() {
  let opts;
  try {
    opts = parseCliArgs(process.argv.slice(2));
  } catch (err) {
    console.error(`lint-release-notes: ${err.message}`);
    process.exit(2);
  }
  if (opts.help) {
    console.log('Usage: node .github/scripts/lint-release-notes.mjs [--dir <dir>] [--strict-all] [file ...]');
    return;
  }

  if (opts.files.length > 0) {
    let failed = 0;
    for (const f of opts.files) {
      const base = path.basename(f);
      const m = VERSION_FILE_RE.exec(base);
      const version = m ? `v${m[1]}` : '';
      const content = fs.readFileSync(f, 'utf8');
      const res = lintReleaseNotesContent(content, { version, filePath: f });
      if (!res.ok) {
        failed++;
        console.error(`FAIL ${f}:`);
        for (const e of res.errors) console.error(`  - ${e}`);
      } else {
        console.log(`ok ${f} (level=${res.meta.level}, auto_install=${res.meta.autoInstall})`);
      }
    }
    if (failed > 0) process.exit(1);
    return;
  }

  const { checked, skipped, failures } = lintReleaseNotesDir(opts.dir, { strictAll: opts.strictAll });
  if (failures.length > 0) {
    for (const f of failures) {
      console.error(`FAIL ${f.filePath}:`);
      for (const e of f.errors) console.error(`  - ${e}`);
    }
    process.exit(1);
  }
  console.log(
    `lint-release-notes: ${checked.length} structured file(s) passed (${skipped.length} legacy <= v${LEGACY_BASELINE} exempted)`
  );
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) main();

export {
  CANONICAL_SECTIONS,
  LEGACY_BASELINE,
  compareSemver,
  isLegacyReleaseVersion,
  lintReleaseNotesContent,
  lintReleaseNotesDir,
};
