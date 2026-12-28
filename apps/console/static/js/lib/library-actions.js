// Pure helpers for Library disk checks (Activity -> Done) and Apple Music
// library bulk downloads (Library -> Apple Music).

import { count } from './format.js';

const plural = (n, one, many) => `${count(n)} ${n === 1 ? one : many}`;

/** A server that stopped mid-check reports an interruption without a finish time. */
export function isCheckFinished(check) {
  return Boolean(check && (check.finished_at || check.aborted_reason));
}

export function isCheckRunning(check) {
  return Boolean(check && !isCheckFinished(check));
}

// A bare {force: true} checks the entire library. Only offer that request
// when the original scope explicitly covered the entire library.
function forceCheck(scope) {
  if (scope === 'all') {
    return { body: { force: true }, title: 'Mark missing files in the library?' };
  }
  const match = typeof scope === 'string' && /^(album|playlist|music-video):(.+)$/.exec(scope);
  if (!match || !match[2].trim()) return null;
  const [, kind, id] = match;
  return {
    body: { kind: `${kind}s`, id, force: true },
    title: kind === 'music-video' ? 'Mark this music video as missing?' : `Mark missing files in this ${kind}?`,
  };
}

/** Concise one-line status view for the Activity -> Done disk check bar. */
export function diskCheckView({ check, missingCount = 0 }) {
  if (isCheckRunning(check)) {
    const checked = check.checked || 0;
    return {
      role: 'info',
      running: true,
      aborted: false,
      text: checked > 0 ? `Checking files on disk · ${plural(checked, 'file', 'files')} checked` : 'Checking files on disk…',
    };
  }
  if (check && check.aborted_reason) {
    const guarded = check.aborted_reason === 'too_many_missing';
    let text = check.aborted_reason === 'interrupted' ? 'Disk check interrupted' : 'Disk check failed';
    if (guarded) text = 'More than half the files appear to be missing. Nothing was marked.';
    return {
      role: 'warning',
      running: false,
      aborted: true,
      force: guarded ? forceCheck(check.scope) : null,
      text,
    };
  }
  if (missingCount > 0) {
    return {
      role: 'warning',
      running: false,
      aborted: false,
      text: `${plural(missingCount, 'record has', 'records have')} files missing on disk`,
    };
  }
  if (check && check.finished_at) {
    return {
      role: 'success',
      running: false,
      aborted: false,
      finishedAt: check.finished_at,
      checked: check.checked || 0,
      text: `Checked ${plural(check.checked || 0, 'file', 'files')} on disk`,
    };
  }
  return {
    role: 'neutral',
    running: false,
    aborted: false,
    text: 'Verify downloaded files still exist on disk',
  };
}

/** Button label for Apple Music library bulk download. */
export function appleBulkButtonLabel(kind, q = '') {
  if (String(q).trim()) return 'Download filtered';
  switch (kind) {
    case 'songs':
      return 'Download all songs';
    case 'playlists':
      return 'Download all playlists';
    case 'music-videos':
      return 'Download all music videos';
    default:
      return 'Download all albums';
  }
}

/** Dialog title for Apple Music library bulk download. */
export function appleBulkTitle(kind) {
  switch (kind) {
    case 'songs':
      return 'Download songs from Apple Music';
    case 'playlists':
      return 'Download playlists from Apple Music';
    case 'music-videos':
      return 'Download music videos from Apple Music';
    default:
      return 'Download albums from Apple Music';
  }
}

/** Pluralized item count for one Apple Music library kind. */
export function appleKindCount(kind, n) {
  const one = kind === 'songs' ? 'song' : kind === 'playlists' ? 'playlist' : kind === 'music-videos' ? 'music video' : 'album';
  const many = `${one}s`;
  return plural(n, one, many);
}

/** Toast summary after confirming an Apple Music library bulk download. */
export function appleBulkToast(kind, res) {
  const queued = (res && res.queued) || 0;
  const failed = (res && res.failed) || 0;
  if (queued === 0 && failed === 0) {
    return { message: 'Nothing new to queue', role: 'info' };
  }
  if (failed > 0) {
    return {
      message: `Queued ${appleKindCount(kind, queued)} · ${count(failed)} could not be submitted`,
      role: queued > 0 ? 'warning' : 'danger',
    };
  }
  return { message: `Queued ${appleKindCount(kind, queued)}`, role: 'success' };
}
