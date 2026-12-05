// Pure rules for the Queue's Clear menu, confirmation copy, and result toast.
// Mirrors Desktop's QueueClearCounts / clearMenuButton so both UIs stay aligned.
// No DOM.

import { count } from './format.js';

/**
 * Counts driving the Clear menu from QueueFacts + feed counts:
 * { queued, running, pending, done, failed, history }.
 */
export function clearCounts({ summary, counts, stations, feed }) {
  const queued = (feed && feed.queued) || 0;
  const running = (feed && feed.running) || 0;
  const pending = (summary && summary.pending && summary.pending.pending) || 0;
  const done = (counts && counts.done) || 0;
  const failed = (counts && counts.failed) || 0;
  const recTotal =
    ((summary && summary.albums && summary.albums.total) || 0) +
    ((summary && summary.playlists && summary.playlists.total) || 0);
  const stTerm = stations ? (stations.completed || 0) + (stations.failed || 0) + (stations.cancelled || 0) : 0;
  const failedPending = (summary && summary.pending && summary.pending.failed) || 0;
  const rawHistory = Math.max(0, recTotal + stTerm + failedPending - (queued + running));
  const history = Math.max(rawHistory, done, failed);
  return { queued, running, pending, done, failed, history };
}

/**
 * Menu entries for MenuButton: [{ id, label } | { separator: true }].
 * Empty array when nothing can be cleared.
 */
export function clearMenuItems(c) {
  if (!c) return [];
  const items = [];
  if (c.done > 0) items.push({ id: 'completed', label: `Clear completed (${count(c.done)})` });
  if (c.failed > 0) items.push({ id: 'failed', label: `Clear failed (${count(c.failed)})` });
  const queuedTotal = (c.queued || 0) + (c.pending || 0);
  if (queuedTotal > 0) items.push({ id: 'queue', label: `Clear queue (${count(queuedTotal)})` });
  else if (c.running > 0) items.push({ id: 'stop', label: `Stop active downloads (${count(c.running)})` });
  if (c.history > 0) {
    if (items.length > 0) items.push({ separator: true });
    items.push({ id: 'all', label: `Clear all history (${count(c.history)})` });
  }
  return items;
}

const plural = (n, one, many) => (n === 1 ? one : many);

/** Dialog title, body and button labels for a chosen clear action. */
export function clearConfirmCopy(kind, n) {
  switch (kind) {
    case 'queue':
      return {
        title: `Clear ${count(n)} queued ${plural(n, 'download', 'downloads')}?`,
        body: 'Queued items with no finished tracks leave amdl; partially downloaded ones stay paused. Files already saved stay on disk.',
        confirmLabel: 'Clear queue',
        busyLabel: 'Clearing queue…',
      };
    case 'stop':
      return {
        title: `Stop ${count(n)} active ${plural(n, 'download', 'downloads')}?`,
        body: 'Unstarted items leave amdl; partially downloaded ones stay paused. Files already saved stay on disk.',
        confirmLabel: 'Stop downloads',
        busyLabel: 'Stopping…',
      };
    case 'completed':
      return {
        title: `Clear ${count(n)} completed ${plural(n, 'record', 'records')}?`,
        body: 'Records and their run history leave amdl; active downloads are skipped and files on disk stay. Removed albums will not be re-added automatically by Library Sync.',
        confirmLabel: `Clear ${count(n)}`,
        busyLabel: 'Clearing…',
      };
    case 'failed':
      return {
        title: `Clear ${count(n)} failed ${plural(n, 'record', 'records')}?`,
        body: 'Records and their run history leave amdl; active downloads are skipped and files on disk stay. Removed albums will not be re-added automatically by Library Sync.',
        confirmLabel: `Clear ${count(n)}`,
        busyLabel: 'Clearing…',
      };
    default:
      return {
        title: `Clear all ${count(n)} download ${plural(n, 'record', 'records')}?`,
        body: 'Records and their run history leave amdl; active downloads are skipped and files on disk stay. Removed albums will not be re-added automatically by Library Sync.',
        confirmLabel: `Clear ${count(n)}`,
        busyLabel: 'Clearing…',
      };
  }
}

/** Summary toast for POST /downloads/clear-queue or POST /downloads/clear. */
export function clearResultToast(kind, res) {
  if (!res) return { message: 'Cleared', role: 'success' };
  if (kind === 'queue' || kind === 'stop') {
    const total = (res.cancelled_runs || 0) + (res.removed_pending || 0) || (res.removed_records || 0) + (res.paused_records || 0);
    if (!total) return { message: 'Nothing to clear', role: 'neutral' };
    return { message: `Cleared ${count(total)} from the queue`, role: 'success' };
  }
  const removed = (res.removed_records || 0) + (res.removed_runs || 0) + (res.removed_pending || 0);
  if (!removed) return { message: 'Nothing to clear', role: 'neutral' };
  const skipped = res.skipped_active || 0;
  return {
    message: skipped > 0 ? `Cleared ${count(removed)} ${plural(removed, 'record', 'records')} (${count(skipped)} active skipped)` : `Cleared ${count(removed)} ${plural(removed, 'record', 'records')}`,
    role: 'success',
  };
}
