// A standalone video has one main file. A job, unlike a record, may
// describe an older copy: never borrow the current copy's quality for it.
import { bytes, codecLabel, trackLength } from './format.js';
import { isTerminal, isPausedRun } from './status.js';

export function videoSlot(record) {
  return record?.tracks?.[0]?.files?.find((f) => f.slot === 'main');
}

export function videoFile(record, job, item) {
  const slot = videoSlot(record);
  if (!job) return slot ? (slot.audio_state === 'done' ? slot : null) : record?.file;
  if (job.status !== 'completed') return null;
  if (slot?.audio_state === 'done' && slot.last_job_id === job.id) return slot;
  if (item?.status !== 'completed' && item?.status !== 'skipped_existing') return null;
  return { quality_label: item.quality_label, codec: item.codec, file_size: item.file_size, path: item.output_path };
}

export function videoSpecs(file) {
  if (!file) return '';
  return [file.quality_label, codecLabel(file), file.file_size > 0 ? bytes(file.file_size, true) : ''].filter(Boolean).join(' · ');
}

export function videoSubtitle(record) {
  return [record.artist_name, 'MV', trackLength(record.duration_ms)].filter(Boolean).join(' · ');
}

// JobItem.artwork_url can be the enclosing album's fallback. Leave that
// square cover alone, and don't use it as a still for an embedded video.
export function videoStill(item, parentArt) {
  return item.kind === 'music-video' && item.artwork_url !== parentArt ? item.artwork_url || '' : '';
}

// A record can outlive its last run (for example after a disk check).
// Only the active run supplies progress, and a missing file stays missing
// even if the run that originally wrote it succeeded.
export function videoState(record, detail, historical = false) {
  const job = detail?.job;
  const item = detail?.items?.[0];
  const slot = videoSlot(record);
  const current = historical || (job && job.id === record.active_job_id);
  if (current && job && !isTerminal(job.status)) return { live: true };
  const file = historical ? videoFile(record, job, item) : videoFile(record);
  if (file) return { file };
  const failed = job?.status === 'failed' || item?.status === 'failed';
  if (!historical) {
    if (record.active_job_id && !current) return { live: true };
    if (slot?.audio_state === 'missing') return { error: slot.last_error || 'File missing' };
    if (record.paused || slot?.audio_state === 'pending') return {};
    if (slot?.last_error) return { error: slot.last_error };
  }
  if (failed && !isPausedRun(job)) return { error: item?.error || job.error || 'Download failed' };
  return {};
}
