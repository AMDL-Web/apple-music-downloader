// The updater compares SemVer and ignores build metadata. Keep snapshots
// after their published base but before the next RC or final release.
import { execFileSync } from 'node:child_process';
import { appendFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';
import { compareSemver } from './inject-manifest-notes.mjs';
import { RELEASE_TAG_RE } from './desktop-release-matrix.mjs';

export function mainVersion(tags, sha, sequence) {
  if (!/^[a-f0-9]{40}$/.test(sha) || !Number.isSafeInteger(sequence) || sequence <= 0) {
    throw new Error('Invalid Main build identity');
  }
  const base = tags.filter(tag => RELEASE_TAG_RE.test(tag)).sort(compareSemver).at(-1);
  if (!base) throw new Error('No published stable or RC ancestor of this commit');
  const [, major, minor, patch, rc] = base.match(RELEASE_TAG_RE);
  const prefix = rc ? base + '.' : `v${major}.${minor}.${Number(patch) + 1}-`;
  return `${prefix}main.${sequence}.g${sha.slice(0, 8)}`;
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const run = (cmd, ...args) => execFileSync(cmd, args, { encoding: 'utf8' }).trim();
  const sha = run('git', 'rev-parse', 'HEAD');
  if (sha !== process.env.GITHUB_SHA) throw new Error('Wrong Main checkout');
  const ancestors = new Set(run('git', 'tag', '--merged', 'HEAD', '--list', 'v*').split('\n'));
  const published = run('gh', 'release', 'list', '--exclude-drafts', '--limit', '100',
    '--json', 'tagName', '--jq', '.[].tagName').split('\n').filter(tag => ancestors.has(tag));
  const sequence = Number(run('git', 'rev-list', '--count', '--first-parent', 'HEAD'));
  const version = mainVersion(published, sha, sequence);
  const date = new Date(run('git', 'show', '-s', '--format=%cI', 'HEAD')).toISOString().replace('.000Z', 'Z');
  const result = `version=${version}\nbuild_date=${date}\nrevision=${sequence}\n`;
  if (process.env.GITHUB_OUTPUT) appendFileSync(process.env.GITHUB_OUTPUT, result);
  process.stdout.write(result);
}
