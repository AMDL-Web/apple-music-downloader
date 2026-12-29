#!/usr/bin/env node
// Injects structured release notes (and recent prior release history for
// multi-version upgrade jumps) into MyGo's update-<target>.json manifests
// without altering archive/delta signatures or URLs.
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import {
  formatReleaseMetadataComment,
  stripAutoChangelog,
  stripDownloadsFooter,
  validateStructuredNotes,
} from './render-release-notes.mjs';

const MAX_MANIFEST_BYTES = 1 << 20; // 1 MiB (mygo internal/update.MaxManifestSize)
const MAX_HISTORY_BYTES = 64 << 10; // 64 KiB budget for prior release history
const MAX_HISTORY_ENTRIES = 12;

function parseSemver(raw) {
  const v = String(raw || '').trim().replace(/^v/, '').split('+', 1)[0];
  const [core, pre = ''] = v.split('-', 2);
  const parts = core.split('.');
  if (parts.length !== 3 || parts.some((p) => !/^\d+$/.test(p))) {
    return null;
  }
  return {
    major: Number.parseInt(parts[0], 10),
    minor: Number.parseInt(parts[1], 10),
    patch: Number.parseInt(parts[2], 10),
    pre,
    raw: v,
  };
}

function compareSemver(aRaw, bRaw) {
  const a = parseSemver(aRaw);
  const b = parseSemver(bRaw);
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

function cleanNotesForManifest(version, rawNotes) {
  const stripped = stripDownloadsFooter(stripAutoChangelog(rawNotes)).trim();
  if (!stripped) return '';
  const structured = validateStructuredNotes(stripped);
  const tag = version.startsWith('v') ? version : `v${version}`;
  const header = formatReleaseMetadataComment({
    version: tag,
    level: structured.level,
    autoInstall: structured.autoInstall,
    summary: structured.summary,
  });
  return `${header}\n${structured.body}`.trim();
}

function loadReleaseHistory(targetVersion, notesDir) {
  if (!notesDir || !fs.existsSync(notesDir)) return [];
  const target = parseSemver(targetVersion);
  if (!target) return [];
  const includePrereleases = Boolean(target.pre);

  const entries = [];
  for (const name of fs.readdirSync(notesDir)) {
    const match = /^(v\d+\.\d+\.\d+(?:-[0-9A-Za-z.-]+)?)\.md$/.exec(name);
    if (!match) continue;
    const ver = parseSemver(match[1]);
    if (!ver) continue;
    if (!includePrereleases && ver.pre) continue;
    if (compareSemver(ver.raw, target.raw) >= 0) continue;

    const fullPath = path.join(notesDir, name);
    const raw = fs.readFileSync(fullPath, 'utf8').trim();
    if (!raw) continue;
    try {
      const cleaned = cleanNotesForManifest(match[1], raw);
      if (cleaned) {
        entries.push({ version: ver.raw, notes: cleaned });
      }
    } catch {
      // Skip unparseable historical notes rather than breaking a release upload.
    }
  }

  entries.sort((a, b) => compareSemver(b.version, a.version));
  return entries.slice(0, MAX_HISTORY_ENTRIES);
}

function normalizeRevision(raw) {
  if (raw === undefined || raw === null || raw === '') return 0;
  const n = typeof raw === 'number' ? raw : Number.parseInt(String(raw).trim(), 10);
  if (!Number.isSafeInteger(n) || n <= 0 || String(n) !== String(raw).trim()) {
    throw new Error(`Invalid manifest revision: ${String(raw)}`);
  }
  return n;
}

function normalizeCommit(raw) {
  if (raw === undefined || raw === null || raw === '') return '';
  const c = String(raw).trim().toLowerCase();
  if (!/^[a-f0-9]{7,40}$/.test(c)) {
    throw new Error(`Invalid manifest commit: ${String(raw)}`);
  }
  return c;
}

function injectNotesIntoManifestObject(manifest, notes, history = [], meta = {}) {
  const base = { ...manifest };
  delete base.changelog;
  if (notes) {
    base.notes = notes;
  }
  const rev = normalizeRevision(meta?.revision);
  if (rev > 0) {
    base.revision = rev;
  }
  const commit = normalizeCommit(meta?.commit);
  if (commit) {
    base.commit = commit;
  }

  const baseBytes = Buffer.byteLength(JSON.stringify(base, null, 2) + '\n', 'utf8');
  if (baseBytes > MAX_MANIFEST_BYTES) {
    throw new Error(`Manifest for ${manifest.version} exceeds ${MAX_MANIFEST_BYTES} bytes (${baseBytes} bytes).`);
  }

  const budget = Math.min(MAX_MANIFEST_BYTES - baseBytes, MAX_HISTORY_BYTES);
  const kept = [];
  let used = 0;
  for (const entry of history) {
    const est = Buffer.byteLength(entry.version, 'utf8') + Buffer.byteLength(entry.notes, 'utf8') + 64;
    if (used + est > budget) break;
    kept.push(entry);
    used += est;
  }

  while (kept.length > 0) {
    const candidate = { ...base, changelog: kept };
    const encoded = JSON.stringify(candidate, null, 2) + '\n';
    if (Buffer.byteLength(encoded, 'utf8') <= MAX_MANIFEST_BYTES &&
        Buffer.byteLength(encoded, 'utf8') - baseBytes <= MAX_HISTORY_BYTES) {
      return candidate;
    }
    kept.pop();
  }
  return base;
}

function injectManifestFiles({
  version,
  notesText,
  manifestPaths,
  notesDir = '.github/release-notes',
  revision = '',
  commit = '',
}) {
  const cleaned = cleanNotesForManifest(version, notesText);
  const history = loadReleaseHistory(version, notesDir);
  const meta = { revision: normalizeRevision(revision), commit: normalizeCommit(commit) };
  const updated = [];

  for (const manifestPath of manifestPaths) {
    const manifest = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
    const next = injectNotesIntoManifestObject(manifest, cleaned, history, meta);
    fs.writeFileSync(manifestPath, JSON.stringify(next, null, 2) + '\n', 'utf8');
    updated.push(manifestPath);
  }
  return { updated, notes: cleaned, historyCount: history.length, revision: meta.revision, commit: meta.commit };
}

function parseArgs(args) {
  let version = '';
  let notesFile = '';
  let notesDir = '.github/release-notes';
  let revision = '';
  let commit = '';
  const manifestPaths = [];

  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    const value = () => {
      const v = args[++i];
      if (v === undefined || v.startsWith('-')) throw new Error(`${arg} needs a value`);
      return v;
    };
    if (arg === '--version') version = value();
    else if (arg === '--notes-file') notesFile = value();
    else if (arg === '--notes-dir') notesDir = value();
    else if (arg === '--revision') revision = value();
    else if (arg === '--commit') commit = value();
    else if (arg === '--manifest') manifestPaths.push(value());
    else if (arg === '--manifests-dir') {
      const dir = value();
      for (const name of fs.readdirSync(dir)) {
        if (/^update-.*\.json$/.test(name)) {
          manifestPaths.push(path.join(dir, name));
        }
      }
    } else {
      throw new Error(`unknown argument: ${arg}`);
    }
  }
  if (!version) throw new Error('--version is required');
  if (!notesFile) throw new Error('--notes-file is required');
  return { version, notesFile, notesDir, revision, commit, manifestPaths };
}

function main() {
  const opts = parseArgs(process.argv.slice(2));
  const notesText = fs.readFileSync(opts.notesFile, 'utf8');
  if (opts.manifestPaths.length === 0) {
    console.log('No update manifests found to enrich.');
    return;
  }
  const res = injectManifestFiles({
    version: opts.version,
    notesText,
    manifestPaths: opts.manifestPaths,
    notesDir: opts.notesDir,
    revision: opts.revision,
    commit: opts.commit,
  });
  console.log(`Injected structured release notes into ${res.updated.length} manifest(s) (history=${res.historyCount}, revision=${res.revision || 'none'}).`);
}

const isMain = process.argv[1] && path.resolve(process.argv[1]) === fileURLToPath(import.meta.url);
if (isMain) main();

export {
  cleanNotesForManifest,
  compareSemver,
  injectManifestFiles,
  injectNotesIntoManifestObject,
  loadReleaseHistory,
};
