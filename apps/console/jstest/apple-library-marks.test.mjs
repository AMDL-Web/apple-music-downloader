import test from 'node:test';
import assert from 'node:assert/strict';
import { installMiniDom, tick, jsonRes } from './fixtures/mini-dom.mjs';

const { doc } = installMiniDom();
const { html, render } = await import('../static/js/ui/preact.js');
const { AppContext } = await import('../static/js/ui/components.js');
const { AppleLibrary } = await import('../static/js/views/library-apple.js');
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
    await tick(25);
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
  t.mock.method(globalThis, 'fetch', (url, init = {}) => {
    const u = String(url);
    if (u.includes('/api/v1/library/albums')) return slowRecords.promise;
    if (u.includes('/api/v1/library/')) return Promise.resolve(jsonRes({ items: [], total: 0 }));
    if (u.includes('/api/v1/apple-library/albums')) {
      init.signal?.addEventListener('abort', () => slowPage.reject(new DOMException('aborted', 'AbortError')));
      return slowPage.promise;
    }
    return Promise.resolve(jsonRes({ items: [], total: 0 }));
  });

  primeStatus('accounts', { accounts: [] });
  const m = mountLibrary({ kind: 'albums', q: '' });
  try {
    await tick(10);
    // SSE events arrive BEFORE the initial GET resolves.
    m.emitFeed([
      { type: 'resource_updated', resource_kind: 'album', resource_id: 'alb-add', resource: { id: 'alb-add', state: 'complete' } },
      { type: 'resource_deleted', resource_kind: 'album', resource_id: 'alb-del' },
    ]);
    await tick(5);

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
    await tick(20);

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
    await tick(15);
    assert.equal(rowMarked(m.host, 'Album One'), true);
    assert.equal(rowMarked(m.host, 'Album Two'), false);

    // Load page 2 -> Album Three appears.
    m.host.querySelectorAll('button').find((b) => b.textContent.includes('Load more')).click();
    await tick(15);
    assert.equal(rowMarked(m.host, 'Album Three'), false);

    // Live delete via SSE removes mark immediately.
    m.emitFeed([{ type: 'resource_deleted', resource_kind: 'album', resource_id: '1' }]);
    await tick(10);
    assert.equal(rowMarked(m.host, 'Album One'), false);

    // Reconnect (epoch bumps): Album Three was downloaded offline, Album Two is deleted by SSE while reconnect GET is in flight.
    phase = 1;
    m.draw({ kind: 'albums', q: '' }, { epoch: 1 });
    await tick(10);
    m.emitFeed([{ type: 'resource_deleted', resource_kind: 'album', resource_id: '2' }]);
    reconnectFetch.resolve();
    await tick(20);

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
    await tick(15);
    assert.equal(rowMarked(m.host, 'Album 12345'), false, 'music-video:12345 must not falsely mark album:12345');

    // SSE update for music-video:12345 and playlist:12345 must not mark album:12345.
    m.emitFeed([
      { type: 'resource_updated', resource_kind: 'music-video', resource_id: '12345', resource: { id: '12345', state: 'complete' } },
      { type: 'resource_updated', resource_kind: 'playlist', resource_id: '12345', resource: { id: '12345', state: 'complete' } },
    ]);
    await tick(10);
    assert.equal(rowMarked(m.host, 'Album 12345'), false, 'cross-kind SSE update must not mark album:12345');

    // SSE update for album:12345 marks Album 12345; deleting music-video:12345 must NOT unmark Album 12345.
    m.emitFeed([{ type: 'resource_updated', resource_kind: 'album', resource_id: '12345', resource: { id: '12345', state: 'complete' } }]);
    await tick(10);
    assert.equal(rowMarked(m.host, 'Album 12345'), true);

    m.emitFeed([{ type: 'resource_deleted', resource_kind: 'music-video', resource_id: '12345' }]);
    await tick(10);
    assert.equal(rowMarked(m.host, 'Album 12345'), true, 'deleting music-video:12345 must not unmark album:12345');

    // Switching to music-videos tab still respects server truth for music-video:12345 (fresh GET after delete).
    m.draw({ kind: 'music-videos', q: '' });
    await tick(15);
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
    await tick(15);
    const add = m.host.querySelector('.apple-row button');
    add.click();
    add.click();
    await tick(5);
    assert.equal(posts.length, 1);
    m.emitFeed([{ type: 'resource_deleted', resource_kind: 'album', resource_id: '1' }]);
    posts[0].resolve(jsonRes({ results: [{ status: 'accepted', job: { id: 'one', resource: { kind: 'album', id: '1' } } }] }));
    await tick(15);
    const deleted = rowMarked(m.host, 'Name 1');
    const canAddAgain = Boolean(m.host.querySelector('.apple-row button'));
    m.draw({ kind: 'albums', q: '2' });
    await tick(15);
    m.host.querySelector('.apple-row button').click();
    await tick(5);
    assert.equal(posts.length, 2);
    m.draw({ kind: 'albums', q: '3' });
    await tick(15);
    const visible = rowMarked(m.host, 'Name 3');
    posts[1].resolve(jsonRes({ results: [{ status: 'accepted', job: { id: 'two' } }] }));
    await tick(20);
    assert.deepEqual(
      { deleted, canAddAgain, visible, after: rowMarked(m.host, 'Name 3') },
      { deleted: false, canAddAgain: true, visible: false, after: false },
    );
  } finally {
    for (const p of posts) p.resolve(jsonRes({ results: [] }));
    m.unmount();
  }
});
