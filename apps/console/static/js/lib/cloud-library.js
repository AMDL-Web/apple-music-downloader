import { accountList } from './accounts.js';

export function eligibleCloudAccounts(accountsBody) {
  return accountList(accountsBody).filter((a) =>
    a?.id?.trim() && a.state === 'active' && a.enabled !== false && !a.locked && !a.needs_login && !a.device_limit_reached,
  );
}

export function eligibleCloudTargets(accounts, excludeId = '') {
  const skip = String(excludeId || '').trim();
  return (Array.isArray(accounts) ? accounts : []).filter((a) =>
    a?.id?.trim() && a.id !== skip &&
    (!a.state || a.state === 'active') &&
    a.enabled !== false && !a.locked && !a.needs_login && !a.device_limit_reached,
  );
}

export function summarizeCloudPreview(preview) {
  const s = preview?.summary || {};
  const catalogAdd = s.catalog_add || 0;
  const upload = s.upload || 0;
  const reuseExisting = s.reuse_existing || 0;
  const unavailable = s.unavailable || 0;
  const actionableCount = catalogAdd + upload;
  const hasSource = Boolean(preview?.source_account_id);
  const missingSource = actionableCount > 0 && !hasSource;
  const rows = [
    { key: 'catalog_add', label: 'Add to library', count: catalogAdd, actionable: true },
    { key: 'upload', label: 'Download & upload', count: upload, actionable: true },
    { key: 'reuse_existing', label: 'Already uploaded', count: reuseExisting, actionable: false },
    { key: 'unavailable', label: 'Unavailable', count: unavailable, actionable: false },
  ].filter((r) => r.count > 0);
  return {
    route: [preview?.source_storefront, preview?.target_storefront].filter(Boolean).join(' → ').toUpperCase(),
    canStart: actionableCount > 0 && hasSource,
    actionableCount,
    allCatalog: catalogAdd > 0 && upload === 0,
    allUpload: upload > 0 && catalogAdd === 0,
    needsUpload: upload > 0 && hasSource,
    showUploadOptions: (upload > 0 || reuseExisting > 0) && hasSource,
    missingSource,
    rows,
  };
}

export function diffCloudTrackEdit(orig, draft) {
  const edit = { cloud_id: orig.cloud_id };
  let changed = false;
  const strFields = ['title', 'artist', 'album', 'album_artist', 'genre', 'composer', 'comment'];
  for (const key of strFields) {
    const next = String(draft[key] ?? '').trim();
    const prev = String(orig[key] ?? '').trim();
    if (next !== prev) {
      edit[key] = next;
      changed = true;
    }
  }
  const intFields = ['year', 'track_number', 'track_count', 'disc_number', 'disc_count'];
  for (const key of intFields) {
    const raw = String(draft[key] ?? '').trim();
    const next = raw === '' ? 0 : Number.parseInt(raw, 10);
    if (!Number.isNaN(next) && next >= 0 && next <= 65535 && next !== (orig[key] || 0)) {
      edit[key] = next;
      changed = true;
    }
  }
  const nextComp = Boolean(draft.compilation);
  if (nextComp !== Boolean(orig.compilation)) {
    edit.compilation = nextComp;
    changed = true;
  }
  const nextRating = Math.max(0, Math.min(5, Number(draft.ratingStars || 0))) * 20;
  if (nextRating !== (orig.rating || 0)) {
    edit.rating = nextRating;
    changed = true;
  }
  return { edit, changed };
}

export function buildUploadMetadataOverride(draft) {
  const out = {};
  const strFields = ['title', 'artist', 'album', 'album_artist', 'genre', 'composer', 'comment'];
  for (const key of strFields) {
    const val = String(draft[key] ?? '').trim();
    if (val) out[key] = val;
  }
  const intFields = ['year', 'track_number', 'track_count', 'disc_number', 'disc_count'];
  for (const key of intFields) {
    const raw = String(draft[key] ?? '').trim();
    if (!raw) continue;
    const n = Number.parseInt(raw, 10);
    if (!Number.isNaN(n) && n > 0) out[key] = n;
  }
  if (draft.compilation) out.compilation = true;
  return Object.keys(out).length > 0 ? out : undefined;
}

export function buildAlbumMetadataOverride(draft) {
  if (!draft) return undefined;
  const out = {};
  for (const key of ['album', 'artist', 'album_artist', 'genre', 'composer', 'comment']) {
    const val = String(draft[key] ?? '').trim();
    if (val) out[key] = val;
  }
  const n = Number.parseInt(String(draft.year ?? '').trim(), 10);
  if (!Number.isNaN(n) && n > 0) out.year = n;
  if (draft.compilation === 'true') out.compilation = true;
  else if (draft.compilation === 'false') out.compilation = false;
  return Object.keys(out).length > 0 ? out : undefined;
}

/**
 * Plans local file upload requests honoring backend contract: /uploads/file
 * only supports replace artwork, while /uploads/batch handles 1..200 files
 * and artwork_mode="fallback".
 */
export function planCloudLocalUpload({
  accountId, entries, dupSet = null, partialDups = false,
  allowDuplicate = false, albumMeta = null, folderName = '', artwork = null,
}) {
  let toSend = entries;
  if (!allowDuplicate && partialDups && dupSet) {
    const filtered = entries.filter((x) => !dupSet.has(String(x.digest || '').toLowerCase()));
    if (filtered.length > 0) toSend = filtered;
  }
  const shared = entries.length > 1 ? buildAlbumMetadataOverride(albumMeta) : undefined;
  const firstLabel = String(toSend[0]?.meta?.title || '').trim() || toSend[0]?.file?.name || 'Upload';
  if (toSend.length === 1 && !artwork?.fallback) {
    const itemMeta = toSend[0].dirty ? buildUploadMetadataOverride(toSend[0].meta) : undefined;
    const merged = shared || itemMeta ? { ...(shared || {}), ...(itemMeta || {}) } : undefined;
    return {
      mode: 'file',
      payload: { accountId, file: toSend[0].file, allowDuplicate, metadata: merged, artwork: artwork?.file || undefined },
      toast: `Uploading “${firstLabel}” to cloud`,
    };
  }
  const itemMetadata = toSend.map((x) => (x.dirty ? buildUploadMetadataOverride(x.meta) : null));
  const batchTitle = String(albumMeta?.album || '').trim() || folderName || firstLabel;
  return {
    mode: 'batch',
    payload: {
      accountId,
      files: toSend.map((x) => ({ file: x.file, filename: x.file.name })),
      jobTitle: toSend.length === 1 ? (toSend[0].dirty ? firstLabel : undefined) : batchTitle,
      allowDuplicate,
      metadata: shared,
      itemMetadata: itemMetadata.some(Boolean) ? itemMetadata : undefined,
      artwork: artwork?.file || undefined,
      artworkMode: artwork?.fallback ? 'fallback' : 'replace',
    },
    toast: toSend.length === 1 ? `Uploading “${firstLabel}” to cloud` : `Uploading “${batchTitle}” (${toSend.length} tracks) to cloud`,
  };
}

export async function sha256Hex(file) {
  const buf = await file.arrayBuffer();
  const hash = await crypto.subtle.digest('SHA-256', buf);
  return Array.from(new Uint8Array(hash), (b) => b.toString(16).padStart(2, '0')).join('');
}

export const MAX_CLOUD_UPLOAD_FILES = 200;
export const MAX_CLOUD_UPLOAD_BYTES = 200 * 1024 * 1024;
export const MAX_CLOUD_COVER_BYTES = 32 * 1024 * 1024;

export function isSupportedAudioFile(name) {
  return /\.(m4a|mp3|flac)$/i.test(String(name || ''));
}

export function isFolderCoverFile(name) {
  return /^(cover|folder|front|artwork)\.(jpe?g|png)$/i.test(String(name || ''));
}

export function shouldSkipFilePath(relPath) {
  const parts = String(relPath || '').split(/[\\/]/).filter(Boolean);
  if (!parts.length) return true;
  return parts.some((seg) => seg.startsWith('.') || seg === '__MACOSX');
}

export function naturalCompare(a, b) {
  return String(a || '').localeCompare(String(b || ''), undefined, { numeric: true, sensitivity: 'base' });
}

export function collectPickedAudioFiles(fileList) {
  const list = Array.from(fileList || []);
  const files = [];
  const rootDirs = new Set();
  let folderCover = null;
  let skipped = 0;
  let truncated = false;

  for (const f of list) {
    const rel = f.webkitRelativePath || f.name || '';
    if (shouldSkipFilePath(rel)) continue;
    const parts = rel.split(/[\\/]/).filter(Boolean);
    if (parts.length > 1) rootDirs.add(parts[0]);
    const name = f.name || parts[parts.length - 1] || '';
    if (!isSupportedAudioFile(name)) {
      if (!folderCover && isFolderCoverFile(name) && f.size > 0 && f.size <= MAX_CLOUD_COVER_BYTES) {
        folderCover = f;
      }
      continue;
    }
    if (!f.size || f.size > MAX_CLOUD_UPLOAD_BYTES) {
      skipped++;
      continue;
    }
    if (files.length >= MAX_CLOUD_UPLOAD_FILES) {
      truncated = true;
      continue;
    }
    files.push(f);
  }
  files.sort((a, b) => naturalCompare(a.webkitRelativePath || a.name, b.webkitRelativePath || b.name));
  return {
    files,
    folderName: rootDirs.size === 1 ? [...rootDirs][0] : '',
    folderCover,
    skipped,
    truncated,
  };
}

function readEntryFile(entry) {
  return new Promise((resolve, reject) => entry.file(resolve, reject));
}

function readAllDirectoryEntries(dirEntry) {
  return new Promise((resolve, reject) => {
    const reader = dirEntry.createReader();
    const out = [];
    const step = () => {
      reader.readEntries((batch) => {
        if (!batch.length) resolve(out);
        else {
          out.push(...batch);
          step();
        }
      }, reject);
    };
    step();
  });
}

export async function collectDroppedAudioEntries(dataTransfer) {
  const items = Array.from(dataTransfer?.items || []);
  const entries = items
    .map((it) => (typeof it.webkitGetAsEntry === 'function' ? it.webkitGetAsEntry() : null))
    .filter(Boolean);
  if (!entries.length) {
    return collectPickedAudioFiles(dataTransfer?.files || []);
  }
  const files = [];
  let folderCover = null;
  let skipped = 0;
  let truncated = false;
  const dirEntries = entries.filter((e) => e.isDirectory && !shouldSkipFilePath(e.name));
  const folderName = entries.length === 1 && dirEntries.length === 1 ? dirEntries[0].name : '';

  const walk = async (entry, prefix) => {
    const rel = prefix ? `${prefix}/${entry.name}` : entry.name;
    if (shouldSkipFilePath(rel)) return;
    if (entry.isDirectory) {
      const children = await readAllDirectoryEntries(entry);
      children.sort((a, b) => naturalCompare(a.name, b.name));
      for (const child of children) {
        await walk(child, rel);
      }
      return;
    }
    if (!entry.isFile) return;
    if (!isSupportedAudioFile(entry.name)) {
      if (!folderCover && isFolderCoverFile(entry.name)) {
        try {
          const cf = await readEntryFile(entry);
          if (cf.size > 0 && cf.size <= MAX_CLOUD_COVER_BYTES) folderCover = cf;
        } catch {
          // Ignore unreadable cover files.
        }
      }
      return;
    }
    try {
      const f = await readEntryFile(entry);
      if (!f.size || f.size > MAX_CLOUD_UPLOAD_BYTES) {
        skipped++;
        return;
      }
      if (files.length >= MAX_CLOUD_UPLOAD_FILES) {
        truncated = true;
        return;
      }
      Object.defineProperty(f, '_relativePath', { value: rel, configurable: true });
      files.push(f);
    } catch {
      skipped++;
    }
  };

  for (const entry of entries) {
    await walk(entry, '');
  }
  files.sort((a, b) => naturalCompare(a._relativePath || a.name, b._relativePath || b.name));
  return { files, folderName, folderCover, skipped, truncated };
}
