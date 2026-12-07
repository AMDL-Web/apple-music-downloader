// Display helpers for the storage rows of Settings and the Overview status
// line. Pure.

const PATH_SHOWN = 48;

/** A long path cut in the middle, so its start and its last folders both show. */
export function midTruncate(path, max = PATH_SHOWN) {
  if (typeof path !== 'string' || path.length <= max) return path;
  const keep = max - 1;
  const head = Math.ceil(keep * 0.4);
  return `${path.slice(0, head)}…${path.slice(path.length - (keep - head))}`;
}

/**
 * The /system storage entries grouped by volume/disk: folders sharing a
 * backend-reported volume_id (or matching total and free bytes on older
 * backends) share one meter and one "Low space" line. An entry whose space
 * is unknown stays on its own.
 */
export function groupByDisk(storage) {
  const groups = [];
  const byDisk = new Map();
  for (const d of storage) {
    const known = typeof d.free_bytes === 'number' && typeof d.total_bytes === 'number' && d.total_bytes > 0;
    const key =
      typeof d.volume_id === 'string' && d.volume_id
        ? `vol:${d.volume_id}`
        : known
          ? `${d.total_bytes}:${d.free_bytes}`
          : null;
    if (key !== null && byDisk.has(key)) {
      byDisk.get(key).folders.push(d);
      continue;
    }
    const group = { known, free: d.free_bytes, total: d.total_bytes, error: d.error, folders: [d] };
    groups.push(group);
    if (key !== null) byDisk.set(key, group);
  }
  return groups;
}

/** A disk's state: danger at 95 % used, warning at 85 %, neutral when its space is unknown. */
export function diskRole(group) {
  if (!group.known) return 'neutral';
  const used = 1 - group.free / group.total;
  return used >= 0.95 ? 'danger' : used >= 0.85 ? 'warning' : 'info';
}

/** The fullest disk that is low on space, or null when every disk has room. */
export function lowSpaceDisk(storage) {
  const low = groupByDisk(Array.isArray(storage) ? storage : []).filter((g) => diskRole(g) === 'danger' || diskRole(g) === 'warning');
  if (low.length === 0) return null;
  return low.reduce((a, b) => (b.free / b.total < a.free / a.total ? b : a));
}

function fmtMBps(v) {
  if (typeof v !== 'number' || !Number.isFinite(v) || v <= 0) return '';
  return v >= 100 ? `${Math.round(v)} MB/s` : `${v.toFixed(1)} MB/s`;
}

/** Formats measured sequential write/read speeds for one probe result. */
export function formatStorageProbeMetrics(probe) {
  if (!probe || !probe.downloads || !probe.temp) return '';
  const dlW = fmtMBps(probe.downloads.write_mbps);
  const dlR = fmtMBps(probe.downloads.read_mbps);
  const tmpW = fmtMBps(probe.temp.write_mbps);
  const tmpR = fmtMBps(probe.temp.read_mbps);
  if (!dlW || !tmpW) return '';
  const dlPart = dlR ? `Downloads ${dlW} write / ${dlR} read` : `Downloads ${dlW} write`;
  const tmpPart = tmpR ? `Temp ${tmpW} write / ${tmpR} read` : `Temp ${tmpW} write`;
  return `${tmpPart} · ${dlPart}`;
}

/**
 * Derives the Settings -> Storage & files cross-volume notice model from
 * GET /system and an optional fresher POST /system/storage-probe result.
 * Returns null when folders share a volume or relation is unknown.
 */
export function storageAdvice(sys, liveProbe = null) {
  if (!sys || !sys.storage_relation) return null;
  const rel = sys.storage_relation;
  const storage = Array.isArray(sys.storage) ? sys.storage : [];
  const dl = storage.find((d) => d && d.name === 'downloads_dir');
  const tmp = storage.find((d) => d && d.name === 'temp_dir');
  if (!dl || !tmp || dl.error || tmp.error) return null;

  const volMatch = (a, b) => !a || !b || a === b;
  const probeMatches =
    liveProbe &&
    liveProbe.downloads &&
    liveProbe.temp &&
    liveProbe.downloads.path === dl.path &&
    liveProbe.temp.path === tmp.path &&
    volMatch(liveProbe.downloads.volume_id, dl.volume_id) &&
    volMatch(liveProbe.temp.volume_id, tmp.volume_id) &&
    liveProbe.same_volume === rel.same_volume &&
    liveProbe.same_physical_disk === rel.same_physical_disk;
  const probe = probeMatches ? liveProbe : rel.cached_probe || null;
  const rec = (probe && probe.recommendation) || rel.recommendation;
  if (!rec || rec === 'same_volume' || rec === 'unknown') return null;

  // Always trust the backend's freshly evaluated suggested_temp_dir from the
  // latest /system snapshot instead of an older cached probe's snapshot.
  const suggestedTempDir = rel.suggested_temp_dir || '';
  const metrics = formatStorageProbeMetrics(probe);
  const probeError = (probe && ((probe.downloads && probe.downloads.error) || (probe.temp && probe.temp.error))) || '';
  const activeDownloads = Boolean(probe && probe.active_downloads);
  const dlNetwork = Boolean(dl.is_network);

  switch (rec) {
    case 'move_temp_same_disk':
      return {
        recommendation: rec,
        role: 'warning',
        icon: 'triangle-alert',
        title: 'Different volumes on the same physical disk',
        body:
          rel.same_filesystem && !rel.same_volume
            ? 'Downloads and Temporary folders point to separate mounts of the same filesystem, so finished tracks must be copied instead of moved atomically. Put both under one shared mount or move the temporary folder onto the Downloads volume.'
            : 'Downloads and Temporary folders sit on different partitions of the same physical disk. Finished tracks incur a full extra copy and double disk writes with no speed benefit — move the temporary folder to the Downloads volume for instant moves.',
        metrics,
        probeError,
        activeDownloads,
        canProbe: false,
        canMove: Boolean(suggestedTempDir),
        suggestedTempDir,
      };
    case 'keep_fast_temp':
      return {
        recommendation: rec,
        role: 'neutral',
        icon: 'info',
        title: dlNetwork ? 'Cross-volume: keeping fast local temporary folder' : 'Cross-volume: temporary folder is much faster',
        body: dlNetwork
          ? 'Downloads points to a network share while Temporary sits on local storage. Keeping the temporary folder local is recommended so decryption, remuxing and tagging stay fast and the network share sees one sequential write per track.'
          : 'Temporary storage is significantly faster than the Downloads drive. Keeping them separate is recommended so decryption, remuxing and tagging stay fast while Downloads receives a single sequential copy.',
        metrics,
        probeError,
        activeDownloads,
        canProbe: !dlNetwork,
        canMove: false,
        suggestedTempDir: '',
      };
    case 'move_temp_to_downloads':
      return {
        recommendation: rec,
        role: 'warning',
        icon: 'triangle-alert',
        title: 'Cross-volume: consider moving the temporary folder',
        body: 'Downloads and Temporary folders are on different volumes with comparable speed (or Downloads is already SSD-fast). Moving the temporary folder onto the Downloads volume enables instant atomic moves and avoids extra cross-disk copies.',
        metrics,
        probeError,
        activeDownloads,
        canProbe: true,
        canMove: Boolean(suggestedTempDir),
        suggestedTempDir,
      };
    case 'cross_volume_untested':
      return {
        recommendation: rec,
        role: 'neutral',
        icon: 'info',
        title: 'Downloads and temporary folders are on different volumes',
        body: 'Finished tracks will be copied across volumes instead of moved atomically. Test disk speed to check whether keeping a faster temporary drive helps or whether moving it to the Downloads volume is better.',
        metrics,
        probeError,
        activeDownloads,
        canProbe: true,
        canMove: Boolean(suggestedTempDir),
        suggestedTempDir,
      };
    default:
      return null;
  }
}
