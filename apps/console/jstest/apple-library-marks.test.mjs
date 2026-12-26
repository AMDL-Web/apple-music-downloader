import test from 'node:test';
import assert from 'node:assert/strict';
import { installMiniDom, flush, waitFor, jsonRes } from './fixtures/mini-dom.mjs';

const { doc } = installMiniDom();
const { html, render } = await import('../static/js/ui/preact.js');
const { AppContext } = await import('../static/js/ui/components.js');
const { AppleLibrary } = await import('../static/js/views/library-apple.js');
const { LibraryPage } = await import('../static/js/views/library.js');
const { primeStatus } = await import('../static/js/ui/system-status.js');

function mountLibrary(filters, extra = {}) {
  const host = doc.createElement('div');
  doc.body.appendChild(host);
  const listeners = new Set();
  const toasts = [];
  let app = {
    navigate() {},
    toast: (t) => toasts.push(t),
    announce() {},
    subscribeFeed: (fn) => {
      listeners.add(fn);
      return () => listeners.delete(fn);
    },
    epoch: 0,
    recordsStamp: 0,
    ...extra,
  };
  const status = { data: { available: true, account_id: 'jp', region: 'jp' }, error: null };
  const draw = (nextFilters = filters, nextExtra) => {
    filters = nextFilters;
    if (nextExtra) app = { ...app, ...nextExtra };
    render(
      html`<${AppContext.Provider} value=${app}><${AppleLibrary} filters=${filters} status=${status} reloadStatus=${() => {}} syncing=${false} /></${AppContext.Provider}>`,
      host,
    );
  };
  const emitFeed = (batch) => {
    for (const fn of listeners) fn(batch);
  };
  draw(filters);
  return { host, toasts, draw, emitFeed, unmount: () => { render(null, host); host.remove(); } };
}

function rowMarked(host, title) {
  const row = host.querySelectorAll('.apple-item').find((li) => li.textContent.includes(title));
  if (!row) return null;
  return row.hasAttribute('data-marked');
}

function rowLinkHref(host, title) {
  const row = host.querySelectorAll('.apple-item').find((li) => li.textContent.includes(title));
  return row?.querySelector('a.apple-mark')?.getAttribute('href') || '';
}

test('AppleLibrary marks item #5001 from server resource without prefetching /api/v1/library/*', async (t) => {
  const libraryListCalls = [];
  t.mock.method(globalThis, 'fetch', (url) => {
    const u = String(url);
    if (u.includes('/api/v1/library/')) {
      libraryListCalls.push(u);
      // Simulate server having 5001 album records where item 5001 sits past the old 5000 cap.
      const parsed = new URL(u, 'http://local');
      const offset = Number(parsed.searchParams.get('offset') || 0);
      if (u.includes('/api/v1/library/albums')) {
        const count = Math.max(0, Math.min(500, 5001 - offset));
        const items = Array.from({ length: count }, (_, i) => ({ id: String(offset + i + 1) }));
        return Promise.resolve(jsonRes({ items, total: 5001 }));
      }
      return Promise.resolve(jsonRes({ items: [], total: 0 }));
    }
    if (u.includes('/api/v1/apple-library/albums')) {
      return Promise.resolve(jsonRes({
        items: [
          {
            id: 'l.5001',
            catalog_id: '5001',
            name: 'Album 5001',
            url: 'https://music.apple.com/jp/album/a/5001',
            resource: { kind: 'album', id: '5001', state: 'complete', tracks_done: 10, tracks_wanted: 10 },
          },
          {
            id: 'l.libonly',
            name: 'Library Only Album',
            resource: { kind: 'album', id: 'l.libonly', state: 'partial', tracks_done: 2, tracks_wanted: 5 },
          },
          {
            id: 'l.5002',
            catalog_id: '5002',
            name: 'Unmarked Album 5002',
            url: 'https://music.apple.com/jp/album/a/5002',
          },
        ],
        total: 5002,
      }));
    }
    return Promise.resolve(jsonRes({ items: [], total: 0 }));
  });

  primeStatus('accounts', { accounts: [] });
  const m = mountLibrary({ kind: 'albums', q: '5001' });
  try {
    await waitFor(() => rowMarked(m.host, 'Album 5001') !== null, { label: 'Album 5001 rendered' });
    assert.equal(rowMarked(m.host, 'Album 5001'), true, 'record #5001 must be marked In Library');
    assert.equal(rowLinkHref(m.host, 'Album 5001'), '#/queue/albums/5001');
    assert.equal(rowMarked(m.host, 'Library Only Album'), true, 'library-only l.* album with server resource must be marked');
    assert.equal(rowLinkHref(m.host, 'Library Only Album'), '#/queue/albums/l.libonly');
    assert.equal(rowMarked(m.host, 'Unmarked Album 5002'), false);
    assert.equal(libraryListCalls.length, 0, 'must not crawl /api/v1/library/* when GET /apple-library/{kind} already returns item.resource');
  } finally { m.unmount(); }
});

test('AppleLibrary preserves SSE resource_updated and resource_deleted that arrive before an in-flight GET resolves', async (t) => {
  const slowPage = Promise.withResolvers();
  const slowRecords = Promise.withResolvers();
  let pageRequested = false;
  t.mock.method(globalThis, 'fetch', (url, init = {}) => {
    const u = String(url);
    if (u.includes('/api/v1/library/albums')) return slowRecords.promise;
    if (u.includes('/api/v1/library/')) return Promise.resolve(jsonRes({ items: [], total: 0 }));
    if (u.includes('/api/v1/apple-library/albums')) {
      pageRequested = true;
      init.signal?.addEventListener('abort', () => slowPage.reject(new DOMException('aborted', 'AbortError')));
      return slowPage.promise;
    }
    return Promise.resolve(jsonRes({ items: [], total: 0 }));
  });

  primeStatus('accounts', { accounts: [] });
  const m = mountLibrary({ kind: 'albums', q: '' });
  try {
    await waitFor(() => pageRequested, { label: 'initial GET in flight' });
    // SSE events arrive BEFORE the initial GET resolves.
    m.emitFeed([
      { type: 'resource_updated', resource_kind: 'album', resource_id: 'alb-add', resource: { id: 'alb-add', state: 'complete' } },
      { type: 'resource_deleted', resource_kind: 'album', resource_id: 'alb-del' },
    ]);
    await flush();

    // Stale pre-event server snapshots resolve AFTER the SSE events.
    slowRecords.resolve(jsonRes({ items: [{ id: 'alb-del' }], total: 1 }));
    slowPage.resolve(jsonRes({
      items: [
        { id: 'l.add', catalog_id: 'alb-add', name: 'Added Early', url: 'https://music.apple.com/jp/album/add/1' },
        {
          id: 'l.del',
          catalog_id: 'alb-del',
          name: 'Deleted Early',
          url: 'https://music.apple.com/jp/album/del/2',
          resource: { kind: 'album', id: 'alb-del', state: 'complete', tracks_done: 1, tracks_wanted: 1 },
        },
      ],
      total: 2,
    }));
    await waitFor(() => rowMarked(m.host, 'Added Early') !== null, { label: 'slow GET rendered' });

    assert.equal(rowMarked(m.host, 'Added Early'), true, 'early resource_updated must survive slower GET response');
    assert.equal(rowMarked(m.host, 'Deleted Early'), false, 'early resource_deleted must not be resurrected by slower GET response');
  } finally {
    slowRecords.resolve(jsonRes({ items: [], total: 0 }));
    slowPage.resolve(jsonRes({ items: [], total: 0 }));
    m.unmount();
  }
});

test('AppleLibrary reconciles offline adds/deletes on reconnect while keeping loaded pages and newer SSE events', async (t) => {
  let phase = 0; // 0 = initial + load more, 1 = post-reconnect
  let reconnectFetch = null;
  const pageRequests = [];

  t.mock.method(globalThis, 'fetch', (url, init = {}) => {
    const u = String(url);
    if (u.includes('/api/v1/library/')) return Promise.resolve(jsonRes({ items: [], total: 0 }));
    if (u.includes('/api/v1/apple-library/albums')) {
      const parsed = new URL(u, 'http://local');
      const offset = Number(parsed.searchParams.get('offset') || 0);
      const limit = Number(parsed.searchParams.get('limit') || 50);
      pageRequests.push({ phase, offset, limit });

      const allPhase0 = [
        { id: 'l.1', catalog_id: '1', name: 'Album One', url: 'https://music.apple.com/jp/album/a/1', resource: { kind: 'album', id: '1', state: 'complete' } },
        { id: 'l.2', catalog_id: '2', name: 'Album Two', url: 'https://music.apple.com/jp/album/a/2' },
        { id: 'l.3', catalog_id: '3', name: 'Album Three', url: 'https://music.apple.com/jp/album/a/3' },
      ];
      // After reconnect: Album One deleted offline, Album Two & Three downloaded offline.
      const allPhase1 = [
        { id: 'l.1', catalog_id: '1', name: 'Album One', url: 'https://music.apple.com/jp/album/a/1' },
        { id: 'l.2', catalog_id: '2', name: 'Album Two', url: 'https://music.apple.com/jp/album/a/2', resource: { kind: 'album', id: '2', state: 'complete' } },
        { id: 'l.3', catalog_id: '3', name: 'Album Three', url: 'https://music.apple.com/jp/album/a/3', resource: { kind: 'album', id: '3', state: 'complete' } },
      ];
      if (phase === 0) {
        const items = offset === 0 ? allPhase0.slice(0, 2) : allPhase0.slice(2);
        return Promise.resolve(jsonRes({ items, total: 3 }));
      }
      reconnectFetch = Promise.withResolvers();
      init.signal?.addEventListener('abort', () => reconnectFetch.reject(new DOMException('aborted', 'AbortError')));
      return reconnectFetch.promise.then(() => jsonRes({ items: allPhase1.slice(offset, offset + limit), total: 3 }));
    }
    return Promise.resolve(jsonRes({ items: [], total: 0 }));
  });

  primeStatus('accounts', { accounts: [] });
  const m = mountLibrary({ kind: 'albums', q: '' });
  try {
    await waitFor(() => rowMarked(m.host, 'Album One') !== null, { label: 'initial page rendered' });
    assert.equal(rowMarked(m.host, 'Album One'), true);
    assert.equal(rowMarked(m.host, 'Album Two'), false);

    // Load page 2 -> Album Three appears.
    m.host.querySelectorAll('button').find((b) => b.textContent.includes('Load more')).click();
    await waitFor(() => rowMarked(m.host, 'Album Three') !== null, { label: 'page 2 rendered' });
    assert.equal(rowMarked(m.host, 'Album Three'), false);

    // Live delete via SSE removes mark immediately.
    m.emitFeed([{ type: 'resource_deleted', resource_kind: 'album', resource_id: '1' }]);
    await waitFor(() => rowMarked(m.host, 'Album One') === false, { label: 'Album One unmarked' });
    assert.equal(rowMarked(m.host, 'Album One'), false);

    // Reconnect (epoch bumps): Album Three was downloaded offline, Album Two is deleted by SSE while reconnect GET is in flight.
    phase = 1;
    m.draw({ kind: 'albums', q: '' }, { epoch: 1 });
    await waitFor(() => reconnectFetch, { label: 'reconnect GET in flight' });
    m.emitFeed([{ type: 'resource_deleted', resource_kind: 'album', resource_id: '2' }]);
    reconnectFetch.resolve();
    await waitFor(() => rowMarked(m.host, 'Album Three') === true, { label: 'reconnect reconciled' });

    assert.equal(rowMarked(m.host, 'Album One'), false, 'deleted album stays unmarked after reconnect');
    assert.equal(rowMarked(m.host, 'Album Two'), false, 'post-reconnect SSE delete beats in-flight reconnect GET');
    assert.equal(rowMarked(m.host, 'Album Three'), true, 'loaded page-2 item reconciles offline download on reconnect');
  } finally {
    reconnectFetch?.resolve();
    m.unmount();
  }
});

test('AppleLibrary isolates record marks by resource_kind so cross-kind ID collisions cannot leak or delete across kinds', async (t) => {
  t.mock.method(globalThis, 'fetch', (url) => {
    const u = String(url);
    if (u.includes('/api/v1/library/music-videos')) return Promise.resolve(jsonRes({ items: [{ id: '12345' }], total: 1 }));
    if (u.includes('/api/v1/library/')) return Promise.resolve(jsonRes({ items: [], total: 0 }));
    if (u.includes('/api/v1/apple-library/albums')) {
      return Promise.resolve(jsonRes({
        items: [{ id: 'l.12345', catalog_id: '12345', name: 'Album 12345', url: 'https://music.apple.com/jp/album/a/12345' }],
        total: 1,
      }));
    }
    if (u.includes('/api/v1/apple-library/music-videos')) {
      return Promise.resolve(jsonRes({
        items: [{
          id: 'v.12345',
          catalog_id: '12345',
          name: 'MV 12345',
          url: 'https://music.apple.com/jp/music-video/v/12345',
          resource: { kind: 'music-video', id: '12345', state: 'complete' },
        }],
        total: 1,
      }));
    }
    return Promise.resolve(jsonRes({ items: [], total: 0 }));
  });

  primeStatus('accounts', { accounts: [] });
  const m = mountLibrary({ kind: 'albums', q: '' });
  try {
    await waitFor(() => rowMarked(m.host, 'Album 12345') !== null, { label: 'Album 12345 rendered' });
    assert.equal(rowMarked(m.host, 'Album 12345'), false, 'music-video:12345 must not falsely mark album:12345');

    // SSE update for music-video:12345 and playlist:12345 must not mark album:12345.
    m.emitFeed([
      { type: 'resource_updated', resource_kind: 'music-video', resource_id: '12345', resource: { id: '12345', state: 'complete' } },
      { type: 'resource_updated', resource_kind: 'playlist', resource_id: '12345', resource: { id: '12345', state: 'complete' } },
    ]);
    await flush();
    assert.equal(rowMarked(m.host, 'Album 12345'), false, 'cross-kind SSE update must not mark album:12345');

    // SSE update for album:12345 marks Album 12345; deleting music-video:12345 must NOT unmark Album 12345.
    m.emitFeed([{ type: 'resource_updated', resource_kind: 'album', resource_id: '12345', resource: { id: '12345', state: 'complete' } }]);
    await waitFor(() => rowMarked(m.host, 'Album 12345') === true, { label: 'Album 12345 marked' });
    assert.equal(rowMarked(m.host, 'Album 12345'), true);

    m.emitFeed([{ type: 'resource_deleted', resource_kind: 'music-video', resource_id: '12345' }]);
    await flush();
    assert.equal(rowMarked(m.host, 'Album 12345'), true, 'deleting music-video:12345 must not unmark album:12345');

    // Switching to music-videos tab still respects server truth for music-video:12345 (fresh GET after delete).
    m.draw({ kind: 'music-videos', q: '' });
    await waitFor(() => rowMarked(m.host, 'MV 12345') !== null, { label: 'MV 12345 rendered' });
    assert.equal(rowMarked(m.host, 'MV 12345'), true);
  } finally { m.unmount(); }
});

test('late add response cannot revive a deleted record or replace a newer search', async (t) => {
  const posts = [];
  t.mock.method(globalThis, 'fetch', async (url, init = { }) => {
    const u = new URL(url, 'http://local');
    if (u.pathname === '/api/v1/downloads' && init.method === 'POST') {
      const held = Promise.withResolvers();
      posts.push(held);
      return held.promise;
    }
    if (u.pathname === '/api/v1/apple-library/albums') {
      const id = u.searchParams.get('q') || '1';
      return jsonRes({ items: [{ id: 'l.' + id, catalog_id: id, name: 'Name ' + id, url: 'https://music.apple.com/jp/album/x/' + id }], total: 1 });
    }
    return jsonRes({ items: [], total: 0 });
  });
  primeStatus('accounts', { accounts: [] });
  const m = mountLibrary({ kind: 'albums', q: '1' });
  try {
    const add = await waitFor(() => m.host.querySelector('.apple-row button'), { label: 'Name 1 add button' });
    add.click();
    add.click();
    await waitFor(() => posts.length === 1, { label: 'first POST sent' });
    await flush();
    assert.equal(posts.length, 1);
    m.emitFeed([{ type: 'resource_deleted', resource_kind: 'album', resource_id: '1' }]);
    posts[0].resolve(jsonRes({ results: [{ status: 'accepted', job: { id: 'one', resource: { kind: 'album', id: '1' } } }] }));
    await waitFor(() => {
      const btn = m.host.querySelector('.apple-row button');
      return btn && !btn.disabled;
    }, { label: 'Name 1 add button restored' });
    await flush();
    const deleted = rowMarked(m.host, 'Name 1');
    const canAddAgain = Boolean(m.host.querySelector('.apple-row button'));
    m.draw({ kind: 'albums', q: '2' });
    const add2 = await waitFor(() => rowMarked(m.host, 'Name 2') !== null && m.host.querySelector('.apple-row button'), { label: 'Name 2 add button' });
    add2.click();
    await waitFor(() => posts.length === 2, { label: 'second POST sent' });
    assert.equal(posts.length, 2);
    m.draw({ kind: 'albums', q: '3' });
    await waitFor(() => rowMarked(m.host, 'Name 3') !== null, { label: 'Name 3 rendered' });
    const visible = rowMarked(m.host, 'Name 3');
    posts[1].resolve(jsonRes({ results: [{ status: 'accepted', job: { id: 'two' } }] }));
    await flush();
    assert.deepEqual(
      { deleted, canAddAgain, visible, after: rowMarked(m.host, 'Name 3') },
      { deleted: false, canAddAgain: true, visible: false, after: false },
    );
  } finally {
    for (const p of posts) p.resolve(jsonRes({ results: [] }));
    m.unmount();
  }
});

test('adding a song inside an expanded library-only playlist keeps Added status and avoids playlist reload', async (t) => {
  let playlistCalls = 0;
  t.mock.method(globalThis, 'fetch', async (url, init = {}) => {
    const u = new URL(url, 'http://local');
    if (u.pathname === '/api/v1/apple-library/playlists/p.fav/tracks') {
      return jsonRes({
        items: [
          { position: 0, name: 'Track One', artist_name: 'Artist', duration_ms: 180000, url: 'https://music.apple.com/jp/album/x/123?i=456' },
        ],
      });
    }
    if (u.pathname === '/api/v1/apple-library/playlists') {
      playlistCalls++;
      return jsonRes({ items: [{ id: 'p.fav', name: 'Favourite Songs', catalog_id: '', url: '' }], total: 1 });
    }
    if (u.pathname === '/api/v1/downloads' && init.method === 'POST') {
      return jsonRes({
        accepted: 1,
        rejected: 0,
        results: [{
          url: 'https://music.apple.com/jp/album/x/123?i=456',
          status: 'accepted',
          resource: { kind: 'album', id: '123' },
          job: { id: 'job-song-1', type: 'song', status: 'queued', resource: { kind: 'album', id: '123' } },
        }],
      }, 202);
    }
    return jsonRes({ items: [], total: 0 });
  });
  primeStatus('accounts', { accounts: [] });
  const m = mountLibrary({ kind: 'playlists', q: '' });
  try {
    const tracksBtn = await waitFor(
      () => m.host.querySelectorAll('button').find((b) => b.textContent.includes('Tracks')),
      { label: 'Tracks button' },
    );
    assert.equal(playlistCalls, 1);
    tracksBtn.click();
    const addBtn = await waitFor(
      () => m.host.querySelectorAll('button').find((b) => b.getAttribute('aria-label') === 'Add Track One'),
      { label: 'Add Track One button' },
    );
    addBtn.click();
    await waitFor(
      () => /Queued/.test(m.host.querySelector('.apple-tracks .status-text')?.textContent || ''),
      { label: 'Track One queued status' },
    );
    await flush();
    assert.equal(playlistCalls, 1, 'song add inside a playlist must not reload the playlists list');
    assert.match(m.host.querySelector('.apple-tracks .status-text')?.textContent || '', /Queued/);
    assert.equal(Boolean(m.host.querySelectorAll('button').find((b) => b.getAttribute('aria-label') === 'Add Track One')), false);
  } finally {
    m.unmount();
  }
});

test('album add reconciles overflow resource-only replies and preserves Added when refresh fails', async (t) => {
  let albumCalls = 0;
  let failRefresh = false;
  let postIndex = 0;
  t.mock.method(globalThis, 'fetch', async (url, init = {}) => {
    const u = new URL(url, 'http://local');
    if (u.pathname === '/api/v1/apple-library/albums') {
      albumCalls++;
      if (failRefresh) return jsonRes({ error: { code: 'upstream_error', message: 'refresh failed' } }, 503);
      return jsonRes({
        items: [
          {
            id: 'l.1',
            catalog_id: '1',
            name: 'Overflow Album',
            url: 'https://music.apple.com/jp/album/a/1',
            resource: albumCalls >= 2 ? { kind: 'album', id: '1', state: 'queued' } : undefined,
          },
          {
            id: 'l.2',
            catalog_id: '2',
            name: 'Unrefreshed Album',
            url: 'https://music.apple.com/jp/album/b/2',
          },
        ],
        total: 2,
      });
    }
    if (u.pathname === '/api/v1/downloads' && init.method === 'POST') {
      postIndex++;
      if (postIndex === 1) {
        // Queue-full deferred add returns result.resource with no job object.
        return jsonRes({ results: [{ status: 'accepted', resource: { kind: 'album', id: '1' } }] }, 202);
      }
      return jsonRes({ results: [{ status: 'accepted', resource: { kind: 'album', id: '2' }, job: { id: 'j2', resource: { kind: 'album', id: '2' } } }] }, 202);
    }
    return jsonRes({ items: [], total: 0 });
  });
  primeStatus('accounts', { accounts: [] });
  const m = mountLibrary({ kind: 'albums', q: '' });
  try {
    const btn1 = await waitFor(
      () => m.host.querySelectorAll('.apple-item')[0]?.querySelector('button'),
      { label: 'Overflow Album add button' },
    );
    btn1.click();
    await waitFor(() => rowMarked(m.host, 'Overflow Album') === true, { label: 'Overflow Album marked' });
    assert.equal(rowMarked(m.host, 'Overflow Album'), true);

    failRefresh = true;
    const btn2 = m.host.querySelectorAll('.apple-item')[1].querySelector('button');
    btn2.click();
    await waitFor(
      () => /Queued/.test(m.host.querySelectorAll('.apple-item')[1]?.querySelector('.status-text')?.textContent || ''),
      { label: 'Unrefreshed Album queued status' },
    );
    await flush();
    const row2 = m.host.querySelectorAll('.apple-item')[1];
    assert.match(row2.querySelector('.status-text')?.textContent || '', /Queued/);
    assert.equal(Boolean(row2.querySelector('button')), false, 'failed refresh must not revert accepted album to Add');
  } finally {
    m.unmount();
  }
});

test('LibraryPage switches between multiple accounts and forwards account to list, sync, tracks, and bulk download', async (t) => {
  const calls = { list: [], sync: [], tracks: [], bulk: [] };
  const navs = [];
  t.mock.method(globalThis, 'fetch', async (url, init = {}) => {
    const u = new URL(url, 'http://local');
    if (u.pathname === '/api/v1/apple-library/status') {
      return jsonRes({
        accounts: [
          {
            account_id: 'jp',
            name: 'jp@example.com',
            region: 'jp',
            default: true,
            enabled: true,
            available: true,
            state: 'idle',
            counts: { albums: 3, songs: 10, playlists: 1, artists: 2, 'music-videos': 0 },
          },
          {
            account_id: 'us',
            name: 'us@example.com',
            region: 'us',
            default: false,
            enabled: true,
            available: true,
            state: 'idle',
            counts: { albums: 7, songs: 20, playlists: 2, artists: 4, 'music-videos': 1 },
          },
        ],
      });
    }
    if (u.pathname === '/api/v1/apple-library/sync' && init.method === 'POST') {
      calls.sync.push(JSON.parse(init.body));
      return jsonRes({ account_id: 'us', state: 'idle' });
    }
    if (u.pathname === '/api/v1/apple-library/download' && init.method === 'POST') {
      const body = JSON.parse(init.body);
      calls.bulk.push(body);
      return jsonRes({ kind: body.kind, preview: body.preview, total: 1, eligible: 1, queued: body.preview ? 0 : 1 });
    }
    if (u.pathname === '/api/v1/apple-library/playlists/p.us-fav/tracks') {
      calls.tracks.push(u.searchParams.get('account') || '');
      return jsonRes({ items: [{ position: 0, name: 'US Track', artist_name: 'US Artist', duration_ms: 120000, url: 'https://music.apple.com/us/album/a/1?i=2' }] });
    }
    if (u.pathname === '/api/v1/apple-library/playlists') {
      const acc = u.searchParams.get('account') || '';
      calls.list.push({ kind: 'playlists', account: acc });
      return jsonRes({ items: [{ id: 'p.us-fav', name: 'US Favs', catalog_id: '', url: '' }], total: 1 });
    }
    if (u.pathname === '/api/v1/apple-library/albums') {
      const acc = u.searchParams.get('account') || '';
      calls.list.push({ kind: 'albums', account: acc });
      return jsonRes({
        items: [{ id: `l.${acc || 'jp'}`, catalog_id: acc === 'us' ? '200' : '100', name: acc === 'us' ? 'US Album' : 'JP Album', url: `https://music.apple.com/${acc || 'jp'}/album/a/1` }],
        total: 1,
      });
    }
    return jsonRes({ items: [], total: 0 });
  });

  primeStatus('accounts', { accounts: [] });
  const host = doc.createElement('div');
  doc.body.appendChild(host);
  const app = {
    navigate: (h) => navs.push(h),
    toast() {},
    announce() {},
    subscribeFeed: () => () => {},
    epoch: 0,
    recordsStamp: 0,
  };
  const draw = (params) => {
    render(html`<${AppContext.Provider} value=${app}><${LibraryPage} route=${{ page: 'library', params }} /></${AppContext.Provider}>`, host);
  };
  try {
    draw({});
    const switcher = await waitFor(() => host.querySelector('.library-account-select'), { label: 'account switcher rendered' });
    assert.equal(switcher.value, 'jp');
    assert.match(host.querySelector('.library-account-label')?.textContent || '', /jp@example\.com · JP/);

    // Switch to non-default US account.
    switcher.value = 'us';
    switcher.fire('change');
    assert.equal(navs.at(-1), '#/library?account=us');

    draw({ account: 'us' });
    await waitFor(() => host.textContent.includes('US Album'), { label: 'US albums loaded' });
    assert.equal(calls.list.some((c) => c.kind === 'albums' && c.account === 'us'), true);
    assert.match(host.querySelector('.library-account-label')?.textContent || '', /us@example\.com · US/);

    // Switching kind preserves account=us.
    const playlistsTab = host.querySelectorAll('.seg-btn').find((b) => b.textContent.includes('Playlists'));
    playlistsTab.click();
    assert.equal(navs.at(-1), '#/library?account=us&kind=playlists');

    // Sync now passes account: 'us'.
    host.querySelectorAll('button').find((b) => b.textContent.includes('Sync now')).click();
    await waitFor(() => calls.sync.length === 1, { label: 'US sync posted' });
    assert.deepEqual(calls.sync[0], { mode: 'full', account: 'us' });

    // Bulk download passes account: 'us'.
    host.querySelectorAll('button').find((b) => b.textContent.includes('Download all albums')).click();
    await waitFor(() => calls.bulk.length >= 1, { label: 'US bulk preview posted' });
    assert.equal(calls.bulk[0].account, 'us');

    // Library-only playlist tracks pass account=us.
    draw({ account: 'us', kind: 'playlists' });
    const tracksBtn = await waitFor(
      () => host.querySelectorAll('button').find((b) => b.textContent.includes('Tracks')),
      { label: 'US playlist tracks button' },
    );
    tracksBtn.click();
    await waitFor(() => calls.tracks.length === 1, { label: 'US playlist tracks requested' });
    assert.equal(calls.tracks[0], 'us');
  } finally {
    render(null, host);
    host.remove();
  }
});

test('AppleLibrary shows Offline or sync error instead of Not synced yet when status is unavailable', async (t) => {
  t.mock.method(globalThis, 'fetch', async () => Promise.reject(new TypeError('Failed to fetch')));
  primeStatus('accounts', { accounts: [] });
  const host = doc.createElement('div');
  doc.body.appendChild(host);
  const draw = (status, conn) => {
    render(
      html`<${AppContext.Provider} value=${{ navigate() {}, toast() {}, announce() {}, subscribeFeed: () => () => {}, epoch: 0, recordsStamp: 0, conn }}>
        <${AppleLibrary} filters=${{ kind: 'albums', q: '', account: '' }} status=${status} reloadStatus=${() => {}} syncing=${false} />
      </${AppContext.Provider}>`,
      host,
    );
  };
  try {
    draw({ data: null, accounts: [], error: null }, { state: 'offline' });
    await flush();
    const offlineText = host.querySelector('[data-section="apple-sync"] .library-check-text')?.textContent || '';
    assert.match(offlineText, /Offline/);
    assert.doesNotMatch(offlineText, /Not synced yet/);

    draw({ data: null, accounts: [], error: new Error('network down') }, { state: 'live' });
    await flush();
    const errText = host.querySelector('[data-section="apple-sync"] .library-check-text')?.textContent || '';
    assert.match(errText, /Couldn’t check sync status/);
    assert.doesNotMatch(errText, /Not synced yet/);
  } finally {
    render(null, host);
    host.remove();
  }
});

test('R9: PlaylistTracks retries on app.epoch reconnect and LibraryPage refreshes/redirects on accounts invalidation', async (t) => {
  let trackAttempts = 0;
  let statusPhase = 0;
  const navs = [];

  t.mock.method(globalThis, 'fetch', async (url) => {
    const u = new URL(url, 'http://local');
    if (u.pathname === '/api/v1/apple-library/status') {
      const accounts = statusPhase === 0
        ? [
            { account_id: 'jp', name: 'jp@example.com', region: 'jp', default: true, enabled: true, available: true, state: 'idle', counts: { albums: 1, playlists: 1 } },
            { account_id: 'us', name: 'us@example.com', region: 'us', default: false, enabled: true, available: true, state: 'idle', counts: { albums: 2, playlists: 1 } },
          ]
        : [
            { account_id: 'jp', name: 'jp@example.com', region: 'jp', default: true, enabled: true, available: true, state: 'idle', counts: { albums: 1, playlists: 1 } },
          ];
      return jsonRes({ accounts });
    }
    if (u.pathname === '/api/v1/apple-library/playlists/p.fav/tracks') {
      trackAttempts++;
      if (trackAttempts === 1) return Promise.reject(new TypeError('offline'));
      return jsonRes({ items: [{ position: 0, name: 'Recovered Track', artist_name: 'Artist', duration_ms: 150000, url: 'https://music.apple.com/us/album/a/1?i=2' }] });
    }
    if (u.pathname === '/api/v1/apple-library/playlists') {
      return jsonRes({ items: [{ id: 'p.fav', name: 'Favourite Songs', catalog_id: '', url: '' }], total: 1 });
    }
    return jsonRes({ items: [], total: 0 });
  });

  primeStatus('accounts', { accounts: [{ id: 'jp', region: 'jp', enabled: true }, { id: 'us', region: 'us', enabled: true }] });
  const host = doc.createElement('div');
  doc.body.appendChild(host);
  let app = {
    navigate: (h, opts) => navs.push({ h, opts }),
    toast() {},
    announce() {},
    subscribeFeed: () => () => {},
    epoch: 0,
    recordsStamp: 0,
  };
  const draw = (params, nextApp) => {
    if (nextApp) app = { ...app, ...nextApp };
    render(html`<${AppContext.Provider} value=${app}><${LibraryPage} route=${{ page: 'library', params }} /></${AppContext.Provider}>`, host);
  };
  try {
    draw({ kind: 'playlists', account: 'us' });
    const tracksBtn = await waitFor(
      () => host.querySelectorAll('button').find((b) => b.textContent.includes('Tracks')),
      { label: 'Tracks button rendered' },
    );
    tracksBtn.click();
    await waitFor(() => host.textContent.includes("Couldn't read its tracks"), { label: 'playlist tracks failure shown' });
    assert.equal(trackAttempts, 1);

    // Reconnect bumps app.epoch -> expanded PlaylistTracks automatically retries and succeeds.
    draw({ kind: 'playlists', account: 'us' }, { epoch: 1 });
    await waitFor(() => host.textContent.includes('Recovered Track'), { label: 'playlist tracks recovered after epoch bump' });
    assert.equal(trackAttempts, 2);

    // Accounts invalidation removes 'us' -> useAppleStatus reloads and LibraryPage replaces route to drop deleted account.
    statusPhase = 1;
    primeStatus('accounts', { accounts: [{ id: 'jp', region: 'jp', enabled: true }] });
    await waitFor(() => navs.some((n) => n.h === '#/library?kind=playlists' && n.opts?.replace === true), {
      label: 'deleted account stripped from library route',
    });
    assert.equal(host.querySelector('.library-account-select'), null, 'account switcher updates after accounts invalidation');
  } finally {
    render(null, host);
    host.remove();
  }
});

for (const cached of ['us', 'cn']) test(`LibraryPage account=us keeps the upload and tracks target while status is pending (cached jp/${cached})`, async (t) => {
  const statusRes = Promise.withResolvers();
  const trackCalls = [];
  t.mock.method(globalThis, 'fetch', async (url) => {
    const u = new URL(url, 'http://local');
    if (u.pathname === '/api/v1/apple-library/status') return statusRes.promise;
    if (u.pathname === '/api/v1/apple-library/albums') {
      return jsonRes({
        items: [{ id: 'l.us-1', catalog_id: '200', name: 'US Album', url: 'https://music.apple.com/us/album/a/200' }],
        total: 1,
      });
    }
    if (u.pathname === '/api/v1/cloud-library/jobs') return jsonRes({ jobs: [], total: 0 });
    if (u.pathname === '/api/v1/cloud-library/tracks') {
      const acc = u.searchParams.get('account_id') || '';
      trackCalls.push(acc);
      return jsonRes({ account_id: acc, tracks: [{ cloud_id: 1, title: `Track-${acc}`, artist: 'Artist', album: 'Album' }] });
    }
    if (u.pathname === '/api/v1/cloud-library/transfers/preview') {
      return jsonRes({
        account_id: 'jp',
        source_account_id: 'us',
        source_storefront: 'us',
        target_storefront: 'jp',
        summary: { total: 1, catalog_add: 1, upload: 0, reuse_existing: 0, unavailable: 0 },
      });
    }
    return jsonRes({ items: [], total: 0 });
  });

  primeStatus('accounts', {
    accounts: [
      { id: 'jp', name: 'jp@example.com', region: 'jp', default: true, enabled: true, state: 'active' },
      { id: cached, name: `${cached}@example.com`, region: cached, default: false, enabled: true, state: 'active' },
    ],
  });
  const host = doc.createElement('div');
  doc.body.appendChild(host);
  const app = {
    navigate() {},
    toast() {},
    announce() {},
    subscribeFeed: () => () => {},
    epoch: 0,
    recordsStamp: 0,
  };
  try {
    render(
      html`<${AppContext.Provider} value=${app}><${LibraryPage} route=${{ page: 'library', params: { account: 'us' } }} /></${AppContext.Provider}>`,
      host,
    );
    if (cached === 'us') {
      const transferBtn = await waitFor(
        () => host.querySelectorAll('button').find((b) => b.getAttribute('aria-label') === 'Transfer US Album to another account'),
        { label: 'Transfer button rendered while status pending' },
      );
      transferBtn.click();
      const transferDlg = await waitFor(() => host.querySelector('[data-dialog="cloud-transfer"]'), { label: 'CloudTransferDialog rendered' });
      assert.match(transferDlg.textContent, /From US/);
      assert.match(transferDlg.textContent, /jp@example\.com · JP/);
      host.querySelectorAll('[data-dialog="cloud-transfer"] button').find((b) => b.getAttribute('aria-label') === 'Close').click();
    }

    const uploadBtn = await waitFor(
      () => host.querySelectorAll('button').find((b) => b.textContent.includes('Upload to cloud')),
      { label: 'Upload to cloud button rendered while status pending' },
    );
    uploadBtn.click();

    const uploadSelect = await waitFor(
      () => host.querySelector('[data-dialog="cloud-upload"] select'),
      { label: 'CloudUploadDialog account selector' },
    );
    assert.equal(uploadSelect.value, 'us', 'CloudUploadDialog must inherit account=us while /apple-library/status is still pending');

    // Open "Uploaded" tracks modal while status is still pending -> must query us, never jp.
    const uploadedBtn = host.querySelectorAll('[data-dialog="cloud-upload"] button').find((b) => b.textContent.trim() === 'Uploaded');
    uploadedBtn.click();
    await waitFor(() => host.textContent.includes('Track-us'), { label: 'US uploaded tracks rendered' });
    assert.deepEqual(trackCalls, ['us'], 'Uploaded tracks query must use us instead of falling back to default jp');
    assert.equal(host.querySelector('[data-dialog="cloud-tracks"] select')?.value, 'us');

    const resolveStatus = () => statusRes.resolve(jsonRes({
      accounts: [
        { account_id: 'jp', name: 'jp@example.com', region: 'jp', default: true, enabled: true, available: true, state: 'idle', counts: { albums: 1 } },
        { account_id: 'us', name: 'us@example.com', region: 'us', default: false, enabled: true, available: true, state: 'idle', counts: { albums: 1 } },
      ],
    }));
    if (cached !== 'us') {
      const edit = host.querySelectorAll('[data-dialog="cloud-tracks"] button').find((b) => b.textContent.trim() === 'Edit');
      assert.equal(edit.disabled, true, 'read-only until the cached accounts confirm the target');
      resolveStatus();
      await waitFor(() => host.querySelector('.library-account-select'), { label: 'Apple status arrived before account cache' });
      assert.equal(host.querySelector('[data-dialog="cloud-tracks"] select')?.value, 'us');
      assert.deepEqual(trackCalls, ['us']);
    }

    // Back to Upload dialog, manually switch target account to jp, then resolve status -> must NOT overwrite manual jp choice.
    host.querySelectorAll('[data-dialog="cloud-tracks"] button').find((b) => b.getAttribute('aria-label') === 'Back').click();
    const uploadSelectAgain = await waitFor(
      () => host.querySelector('[data-dialog="cloud-upload"] select'),
      { label: 'CloudUploadDialog back from Uploaded' },
    );
    assert.equal(uploadSelectAgain.value, 'us');
    uploadSelectAgain.value = 'jp';
    uploadSelectAgain.fire('change');
    await flush();
    assert.equal(uploadSelectAgain.value, 'jp');

    if (cached === 'us') resolveStatus();
    await flush();
    await flush();
    assert.equal(host.querySelector('[data-dialog="cloud-upload"] select')?.value, 'jp', 'late status resolution must not overwrite manual account selection');

    // Opening Uploaded after manual switch must query jp.
    host.querySelectorAll('[data-dialog="cloud-upload"] button').find((b) => b.textContent.trim() === 'Uploaded').click();
    await waitFor(() => host.textContent.includes('Track-jp'), { label: 'manual JP uploaded tracks rendered' });
    assert.deepEqual(trackCalls, ['us', 'jp']);
  } finally {
    statusRes.resolve(jsonRes({ accounts: [] }));
    render(null, host);
    host.remove();
  }
});

test('LibraryPage cloud upload syncs unresolved initial account once status arrives without overriding manual picks', async (t) => {
  const statusRes1 = Promise.withResolvers();
  const statusRes2 = Promise.withResolvers();
  let statusCall = 0;
  const trackCalls = [];
  t.mock.method(globalThis, 'fetch', async (url) => {
    const u = new URL(url, 'http://local');
    if (u.pathname === '/api/v1/apple-library/status') {
      statusCall++;
      return statusCall === 1 ? statusRes1.promise : statusRes2.promise;
    }
    if (u.pathname === '/api/v1/apple-library/albums') return jsonRes({ items: [], total: 0 });
    if (u.pathname === '/api/v1/cloud-library/jobs') return jsonRes({ jobs: [], total: 0 });
    if (u.pathname === '/api/v1/cloud-library/tracks') {
      const acc = u.searchParams.get('account_id') || '';
      trackCalls.push(acc);
      return jsonRes({ account_id: acc, tracks: [{ cloud_id: 2, title: `Tracks-${acc}` }] });
    }
    return jsonRes({ items: [], total: 0 });
  });

  primeStatus('accounts', {
    accounts: [
      { id: 'jp', name: 'jp@example.com', region: 'jp', default: true, enabled: true, state: 'active' },
      { id: 'us', name: 'us@example.com', region: 'us', default: false, enabled: true, state: 'active' },
      { id: 'cn', name: 'cn@example.com', region: 'cn', default: false, enabled: true, state: 'active' },
    ],
  });
  const host = doc.createElement('div');
  doc.body.appendChild(host);
  const app = { navigate() {}, toast() {}, announce() {}, subscribeFeed: () => () => {}, epoch: 0, recordsStamp: 0 };
  try {
    // 1. Open /library with no ?account= while status is pending; only 'us' has apple_library enabled in status.
    render(
      html`<${AppContext.Provider} value=${app}><${LibraryPage} route=${{ page: 'library', params: {} }} /></${AppContext.Provider}>`,
      host,
    );
    const uploadBtn = await waitFor(
      () => host.querySelectorAll('button').find((b) => b.textContent.includes('Upload to cloud')),
      { label: 'Upload button rendered' },
    );
    uploadBtn.click();
    const sel = await waitFor(() => host.querySelector('[data-dialog="cloud-upload"] select'), { label: 'upload select' });
    assert.equal(sel.value, 'jp');

    // Status resolves to 'us' while user has NOT manually picked -> selector updates to 'us'.
    statusRes1.resolve(jsonRes({
      accounts: [
        { account_id: 'us', name: 'us@example.com', region: 'us', default: false, enabled: true, available: true, state: 'idle', counts: { albums: 0 } },
      ],
    }));
    await waitFor(
      () => host.querySelector('[data-dialog="cloud-upload"] select')?.value === 'us',
      { label: 'unresolved initial account updated to us once status returned' },
    );
    host.querySelectorAll('[data-dialog="cloud-upload"] button').find((b) => b.textContent.trim() === 'Uploaded').click();
    await waitFor(() => host.textContent.includes('Tracks-us'), { label: 'US tracks queried after late resolution' });
    assert.deepEqual(trackCalls, ['us']);

    // 2. Remount with pending status, open Uploaded, manually pick 'cn', then resolve status to 'us' -> must stay 'cn'.
    render(null, host);
    render(
      html`<${AppContext.Provider} value=${app}><${LibraryPage} route=${{ page: 'library', params: {} }} /></${AppContext.Provider}>`,
      host,
    );
    const uploadBtn2 = await waitFor(
      () => host.querySelectorAll('button').find((b) => b.textContent.includes('Upload to cloud')),
      { label: 'second Upload button rendered' },
    );
    uploadBtn2.click();
    const uploadedBtn2 = await waitFor(
      () => host.querySelectorAll('[data-dialog="cloud-upload"] button').find((b) => b.textContent.trim() === 'Uploaded'),
      { label: 'second Uploaded button rendered' },
    );
    uploadedBtn2.click();
    const tracksSel = await waitFor(() => host.querySelector('[data-dialog="cloud-tracks"] select'), { label: 'tracks select' });
    tracksSel.value = 'cn';
    tracksSel.fire('change');
    await waitFor(() => host.textContent.includes('Tracks-cn'), { label: 'manual CN tracks rendered' });

    statusRes2.resolve(jsonRes({
      accounts: [
        { account_id: 'us', name: 'us@example.com', region: 'us', default: false, enabled: true, available: true, state: 'idle', counts: { albums: 0 } },
      ],
    }));
    await flush();
    await flush();
    assert.equal(host.querySelector('[data-dialog="cloud-tracks"] select')?.value, 'cn', 'late status resolution must not overwrite manual pick inside CloudTracksDialog');
    host.querySelector('[data-dialog="cloud-tracks"] button[aria-label="Back"]').click();
    const uploadSel2 = await waitFor(() => host.querySelector('[data-dialog="cloud-upload"] select'), { label: 'upload select after back' });
    assert.equal(uploadSel2.value, 'cn', 'manual pick inside CloudTracksDialog must persist back to CloudUploadDialog');
  } finally {
    statusRes1.resolve(jsonRes({ accounts: [] }));
    statusRes2.resolve(jsonRes({ accounts: [] }));
    render(null, host);
    host.remove();
  }
});

test('removing the library account never redirects an upload draft to the new default', async (t) => {
  let ids = ['jp', 'us'];
  const requests = [];
  const cache = () => primeStatus('accounts', {
    accounts: ids.map((id) => ({ id, name: id, region: id, apple_library: true, enabled: true, state: 'active', default: id === 'jp' })),
  });
  t.mock.method(globalThis, 'fetch', async (url, opts) => {
    const path = new URL(url, 'http://local').pathname;
    if (path.endsWith('/apple-library/status')) {
      return jsonRes({ accounts: ids.map((id) => ({
        account_id: id, name: id, region: id, enabled: true, available: true, default: id === 'jp', counts: { albums: 1 },
      })) });
    }
    if (path.endsWith('/check')) {
      requests.push(JSON.parse(opts.body).account_id);
      return jsonRes({ total: 1, duplicates: [] });
    }
    return jsonRes({ items: [], jobs: [], total: 0 });
  });
  cache();
  const navs = [];
  const app = { navigate: (h) => navs.push(h), toast() {}, announce() {}, subscribeFeed: () => () => {}, epoch: 0, recordsStamp: 0 };
  const host = doc.createElement('div');
  doc.body.appendChild(host);
  const draw = (params) => render(
    html`<${AppContext.Provider} value=${app}><${LibraryPage} route=${{ page: 'library', params }} /></${AppContext.Provider}>`,
    host,
  );
  try {
    draw({ account: 'us' });
    await waitFor(() => host.querySelector('.library-account-select')?.value === 'us');
    host.querySelectorAll('button').find((b) => b.textContent.includes('Upload to cloud')).click();
    const file = await waitFor(() => host.querySelector('[data-dialog="cloud-upload"] input'));
    file.files = [new File(['synthetic'], 'US-only.flac')];
    file.fire('change');
    await waitFor(() => requests.includes('us'));
    ids = ['jp'];
    cache();
    await waitFor(() => navs.length > 0);
    draw({});
    await flush();
    await flush();
    assert.ok(!host.querySelector('[data-dialog="cloud-upload"]'));
    assert.deepEqual(requests, ['us']);
  } finally {
    render(null, host);
    host.remove();
  }
});
