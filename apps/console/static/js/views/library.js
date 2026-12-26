// Library: the synced Apple Music account library (albums, songs, playlists,
// artists and music videos).

import { html, useState, useEffect } from '../ui/preact.js';
import { libraryFilters, libraryHash } from '../lib/route.js';
import { accountLabel } from '../lib/accounts.js';
import { count } from '../lib/format.js';
import { useApp, Icon, Segmented } from '../ui/components.js';
import { useDebounced } from '../ui/hooks.js';
import { AppleLibrary, useAppleStatus } from './library-apple.js';
import { useChipRow } from './queue-chips.js';

const KINDS = [
  { value: 'albums', label: 'Albums' },
  { value: 'songs', label: 'Songs' },
  { value: 'playlists', label: 'Playlists' },
  { value: 'artists', label: 'Artists' },
  { value: 'music-videos', label: 'Music videos' },
];

export function LibraryPage({ route }) {
  const app = useApp();
  const filters = libraryFilters(route.params);
  const [status, reloadStatus, syncing] = useAppleStatus(app, filters.account);
  const counts = status.data?.counts;
  const accounts = status.accounts || [];
  const selectedAccount = status.data?.account_id || filters.account || '';
  const [qInput, setQInput] = useState(filters.q);
  const q = useDebounced(qInput, 300);
  useEffect(() => {
    if (!filters.account || !status.loaded) return;
    if (!accounts.some((a) => a.account_id === filters.account)) {
      app.navigate(libraryHash({ ...filters, account: '' }), { replace: true });
    }
  }, [filters.account, filters.kind, filters.q, status.loaded, accounts, app]);
  useEffect(() => setQInput(filters.q), [filters.q, filters.kind, filters.account]);
  useEffect(() => {
    if (q !== filters.q && q === qInput && !route.record) app.navigate(libraryHash({ ...filters, q }), { replace: true });
  }, [q]);
  useChipRow(`${filters.kind}:${counts ? Object.values(counts).join(',') : ''}`, '.page-library .seg');
  return html`<div class="page page-library">
    <div class="toolbar">
      <${Segmented} label="Kind" size="sm"
        options=${KINDS.map((k) => ({ ...k, count: counts ? count(counts[k.value] || 0) : undefined }))}
        value=${filters.kind} onChange=${(kind) => app.navigate(libraryHash({ kind, account: filters.account }))} />
      <div class="toolbar-filters">
        ${accounts.length > 1
          ? html`<select
              class="select library-account-select"
              aria-label="Apple Music account"
              value=${selectedAccount}
              onChange=${(e) => app.navigate(libraryHash({ ...filters, account: e.currentTarget.value }))}
            >
              ${accounts.map((a) => html`<option key=${a.account_id} value=${a.account_id}>
                ${accountLabel(a) || a.account_id}${a.default ? ' (Default)' : ''}
              </option>`)}
            </select>`
          : null}
        <label class="search">
          <${Icon} name="search" />
          <input type="search" data-filter placeholder="Filter this list" aria-label="Filter by name, artist or album" value=${qInput} onInput=${(e) => setQInput(e.currentTarget.value)} />
        </label>
      </div>
    </div>
    <${AppleLibrary} filters=${filters} status=${status} syncing=${syncing} reloadStatus=${reloadStatus} />
  </div>`;
}
