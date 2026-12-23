import { accountList } from './accounts.js';

export function eligibleCloudAccounts(accountsBody) {
  return accountList(accountsBody).filter((a) =>
    a?.id?.trim() && a.state === 'active' && a.enabled !== false && !a.locked && !a.needs_login && !a.device_limit_reached,
  );
}

export function summarizeCloudPreview(preview) {
  const s = preview?.summary || {};
  const actionableCount = (s.catalog_add || 0) + (s.upload || 0);
  return {
    route: [preview?.source_storefront, preview?.target_storefront].filter(Boolean).join(' → ').toUpperCase(),
    canStart: actionableCount > 0,
    actionableCount,
    rows: [
      { label: 'Add from catalog', count: s.catalog_add || 0 },
      { label: 'Download & upload', count: s.upload || 0 },
      { label: 'Reuse existing', count: s.reuse_existing || 0 },
      { label: 'Unavailable', count: s.unavailable || 0 },
    ],
  };
}
