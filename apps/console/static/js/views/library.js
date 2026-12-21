// Library: the synced Apple Music account library (albums, songs, playlists,
// artists and music videos).

import { html, useState, useEffect } from '../ui/preact.js';
import { libraryFilters, libraryHash } from '../lib/route.js';
import { count } from '../lib/format.js';
import { useApp, Icon, Segmented } from '../ui/components.js';
import { useDebounced } from '../ui/hooks.js';
import { AppleLibrary, useAppleStatus } from './library-apple.js';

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
  const [status, reloadStatus, syncing] = useAppleStatus(app);
  const counts = status.data?.counts;
  const [qInput, setQInput] = useState(filters.q);
  const q = useDebounced(qInput, 300);
  useEffect(() => setQInput(filters.q), [filters.q, filters.kind]);
  useEffect(() => {
    if (q !== filters.q && q === qInput && !route.record) app.navigate(libraryHash({ ...filters, q }), { replace: true });
  }, [q]);
  return html`<div class="page page-library">
    <div class="toolbar">
      <${Segmented} label="Kind" size="sm"
        options=${KINDS.map((k) => ({ ...k, count: counts ? count(counts[k.value] || 0) : undefined }))}
        value=${filters.kind} onChange=${(kind) => app.navigate(libraryHash({ kind }))} />
      <div class="toolbar-filters">
        <label class="search">
          <${Icon} name="search" />
          <input type="search" data-filter placeholder="Filter this list" aria-label="Filter by name, artist or album" value=${qInput} onInput=${(e) => setQInput(e.currentTarget.value)} />
        </label>
      </div>
    </div>
    <${AppleLibrary} filters=${filters} status=${status} syncing=${syncing} reloadStatus=${reloadStatus} />
  </div>`;
}
