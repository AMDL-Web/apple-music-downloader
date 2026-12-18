// Apple Music sync does not include videos. The downloaded video shelf
// reads amdl's completed records, even without a signed-in account.

import { html, useState, useEffect } from '../ui/preact.js';
import { libraryFilters, libraryHash, libraryVideoHash } from '../lib/route.js';
import { count } from '../lib/format.js';
import { useApp, Icon, Segmented, ErrorNote, Button, Empty } from '../ui/components.js';
import { useDebounced } from '../ui/hooks.js';
import { AppleLibrary, useAppleStatus } from './library-apple.js';
import { VideoTile, SkeletonTiles } from './download-tiles.js';
import { useQueueStreams } from './queue-streams.js';

const KINDS = [
  { value: 'albums', label: 'Albums' },
  { value: 'songs', label: 'Songs' },
  { value: 'playlists', label: 'Playlists' },
  { value: 'artists', label: 'Artists' },
  { value: 'music-videos', label: 'Downloaded videos' },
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
        options=${KINDS.map((k) => ({ ...k, count: counts && k.value !== 'music-videos' ? count(counts[k.value] || 0) : undefined }))}
        value=${filters.kind} onChange=${(kind) => app.navigate(libraryHash({ kind }))} />
      <div class="toolbar-filters">
        <label class="search">
          <${Icon} name="search" />
          <input type="search" data-filter placeholder="Filter this list" aria-label="Filter by name, artist or album" value=${qInput} onInput=${(e) => setQInput(e.currentTarget.value)} />
        </label>
      </div>
    </div>
    ${filters.kind === 'music-videos'
      ? html`<${DownloadedVideos} q=${filters.q} />`
      : html`<${AppleLibrary} filters=${filters} status=${status} syncing=${syncing} reloadStatus=${reloadStatus} />`}
  </div>`;
}

function DownloadedVideos({ q }) {
  const app = useApp();
  const key = `queue|done|music-video|${q}`;
  const page = useQueueStreams(app, { type: 'music-video', tab: 'done', q }, key, `${key}|${app.epoch}`);
  const { items, total } = page.streams['music-videos'];
  const left = total - items.length;
  return html`<section class="library-videos" aria-label="Downloaded music videos">
    ${page.error ? html`<${ErrorNote} title="Couldn't load music videos" error=${page.error} onRetry=${page.reload} />` : null}
    ${items.length
      ? html`<ul class="wall new-wall" data-kind="music-video" data-expanded>
          ${items.map((record) => html`<${VideoTile} key=${record.id} record=${record} href=${libraryVideoHash(record.id, q)} />`)}
        </ul>`
      : page.loading ? html`<${SkeletonTiles} n=${6} kind="music-video" expanded />`
      : !page.error ? html`<${Empty} icon="music" title=${q ? 'Nothing matches' : 'No downloaded music videos'} />` : null}
    ${left > 0 ? html`<div class="load-more"><${Button} room="Loading…" disabled=${Boolean(page.more)} onClick=${() => page.readMore('music-videos')}>${page.more ? 'Loading…' : `Load more (${count(left)} left)`}</${Button}></div>` : null}
  </section>`;
}
