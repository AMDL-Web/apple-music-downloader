import { accountList } from './accounts.js';

export function eligibleCloudAccounts(accountsBody) {
  return accountList(accountsBody).filter((a) =>
    a?.id?.trim() && a.state === 'active' && a.enabled !== false && !a.locked && !a.needs_login && !a.device_limit_reached,
  );
}

export function eligibleCloudTargets(accounts, excludeId = '') {
  const skip = String(excludeId || '').trim();
  return (Array.isArray(accounts) ? accounts : []).filter((a) => a?.id && a.id !== skip);
}

export function summarizeCloudPreview(preview) {
  const s = preview?.summary || {};
  const catalogAdd = s.catalog_add || 0;
  const upload = s.upload || 0;
  const reuseExisting = s.reuse_existing || 0;
  const unavailable = s.unavailable || 0;
  const actionableCount = catalogAdd + upload;
  const hasSource = Boolean(preview?.source_account_id);
  const missingSource = upload > 0 && !hasSource;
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

export async function sha256Hex(file) {
  const buf = await file.arrayBuffer();
  const hash = await crypto.subtle.digest('SHA-256', buf);
  return Array.from(new Uint8Array(hash), (b) => b.toString(16).padStart(2, '0')).join('');
}
