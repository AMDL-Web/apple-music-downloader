// Pure helpers for Library disk checks (Activity -> Done) and Apple Music
// library bulk downloads (Library -> Apple Music).

import { count } from './format.js';

const plural = (n, one, many) => `${count(n)} ${n === 1 ? one : many}`;

/** Whether a library disk check run is currently in progress. */
export function isCheckRunning(check) {
  return Boolean(check && !check.finished_at);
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
  if (check && check.aborted_reason === 'too_many_missing') {
    return {
      role: 'warning',
      running: false,
      aborted: true,
      text: 'More than half of files look missing (unmounted storage?); nothing was marked.',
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
