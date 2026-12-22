import test from 'node:test';
import assert from 'node:assert/strict';

// Minimal DOM shim sufficient for Preact 10 mount/diff/effects in Node.js.
function installDom() {
  class FakeNode {
    constructor(nodeType) {
      this.nodeType = nodeType;
      this.parentNode = null;
      this.childNodes = [];
    }
    get firstChild() {
      return this.childNodes[0] || null;
    }
    get nextSibling() {
      if (!this.parentNode) return null;
      const list = this.parentNode.childNodes;
      const i = list.indexOf(this);
      return i >= 0 && i + 1 < list.length ? list[i + 1] : null;
    }
    appendChild(child) {
      return this.insertBefore(child, null);
    }
    insertBefore(child, ref) {
      if (child.parentNode) child.parentNode.removeChild(child);
      child.parentNode = this;
      if (ref == null) {
        this.childNodes.push(child);
      } else {
        const i = this.childNodes.indexOf(ref);
        if (i < 0) this.childNodes.push(child);
        else this.childNodes.splice(i, 0, child);
      }
      return child;
    }
    removeChild(child) {
      const i = this.childNodes.indexOf(child);
      if (i >= 0) {
        this.childNodes.splice(i, 1);
        child.parentNode = null;
      }
      return child;
    }
    contains(node) {
      let cur = node;
      while (cur) {
        if (cur === this) return true;
        cur = cur.parentNode;
      }
      return false;
    }
  }

  class FakeText extends FakeNode {
    constructor(data) {
      super(3);
      this.data = String(data);
    }
    get nodeValue() {
      return this.data;
    }
    set nodeValue(v) {
      this.data = String(v);
    }
  }

  class FakeElement extends FakeNode {
    constructor(tagName) {
      super(1);
      this.tagName = tagName.toUpperCase();
      this.localName = tagName.toLowerCase();
      this.attributes = new Map();
      this.style = {
        setProperty() {},
        removeProperty() {},
      };
      this.dataset = {};
      this._listeners = new Map();
    }
    setAttribute(k, v) {
      this.attributes.set(k, String(v));
    }
    getAttribute(k) {
      return this.attributes.has(k) ? this.attributes.get(k) : null;
    }
    removeAttribute(k) {
      this.attributes.delete(k);
    }
    addEventListener(type, fn) {
      this._listeners.set(type, fn);
    }
    removeEventListener(type) {
      this._listeners.delete(type);
    }
    querySelector() {
      return null;
    }
    querySelectorAll() {
      return [];
    }
    closest() {
      return null;
    }
    focus() {}
    getBoundingClientRect() {
      return { top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0 };
    }
  }

  const doc = {
    baseURI: 'http://localhost/console/',
    body: new FakeElement('body'),
    documentElement: new FakeElement('html'),
    activeElement: null,
    createElement: (tag) => new FakeElement(tag),
    createElementNS: (_ns, tag) => new FakeElement(tag),
    createTextNode: (text) => new FakeText(text),
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener() {},
    removeEventListener() {},
  };
  globalThis.document = doc;
  globalThis.window = {
    location: { hash: '#/queue', pathname: '/' },
    addEventListener() {},
    removeEventListener() {},
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    innerHeight: 900,
    innerWidth: 1440,
  };
  globalThis.CSS = { escape: (s) => String(s) };
  globalThis.requestAnimationFrame = (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame = (id) => clearTimeout(id);
  globalThis.IntersectionObserver = class {
    observe() {}
    disconnect() {}
  };
  globalThis.sessionStorage = {
    getItem: () => null,
    setItem() {},
    removeItem() {},
  };
  return { doc, FakeElement };
}

const { FakeElement } = installDom();

const { html, render } = await import('../static/js/ui/preact.js');
const { AppContext } = await import('../static/js/ui/components.js');
const { TrackList, TrackRow } = await import('../static/js/views/drawer-tracks.js');
const { QueuePage } = await import('../static/js/views/queue.js');
const { QueueRowItem } = await import('../static/js/views/queue-body.js');
const { JobRow } = await import('../static/js/views/queue-row.js');
const { RecordRow } = await import('../static/js/views/record-row.js');
const { albumProgress } = await import('../static/js/lib/album-progress.js');
const { detailFromSnapshot, applyJobEvents } = await import('../static/js/lib/store.js');

// Flush microtasks + Preact's async hook/state queue (setTimeout 0).
const flush = () => new Promise((resolve) => setTimeout(resolve, 25));

function spyMemoRender(Comp) {
  assert.equal(
    typeof Comp.prototype?.shouldComponentUpdate,
    'function',
    `${Comp.displayName || Comp.name} must be wrapped with memo()`,
  );
  const orig = Comp.prototype.render;
  const calls = [];
  Comp.prototype.render = function spiedRender(props) {
    calls.push(props);
    return orig.call(this, props);
  };
  return {
    calls,
    reset() {
      calls.length = 0;
    },
    restore() {
      Comp.prototype.render = orig;
    },
  };
}

function makeTracks(n) {
  const base = Date.parse('2026-06-01T12:00:00Z');
  const items = [];
  for (let i = 0; i < n; i++) {
    items.push({
      id: `item-${i + 1}`,
      index: i + 1,
      title: `Track ${i + 1}`,
      artist_name: 'Album Artist',
      duration_ms: 200000 + i * 500,
      codec: 'alac',
      sample_rate: 44100,
      bit_depth: 16,
      status: i === n - 1 ? 'downloading' : 'completed',
      file_size: i === n - 1 ? 0 : 28_000_000,
      progress: i === n - 1
        ? { resolved: true, download: 0.2, decrypt: 0 }
        : { resolved: true, download: 1, decrypt: 1, remuxed: true, verified: true, tagged: true, saved: true },
      updated_at: new Date(base + i * 1000).toISOString(),
    });
  }
  return items;
}

test('TrackList with 200 tracks re-renders only the 1 track updated via applyJobEvents', () => {
  const spy = spyMemoRender(TrackRow);
  const root = new FakeElement('div');
  try {
    let detail = detailFromSnapshot({
      job: { id: 'job-1', type: 'playlist', status: 'running', artist_name: 'Album Artist', artwork_url: '' },
      items: makeTracks(200),
      cursor: 1,
    });

    render(
      html`<${TrackList} items=${detail.items} albumArtist="Album Artist" parentArt="" keepStatus=${true} paused=${false} />`,
      root,
    );
    assert.equal(spy.calls.length, 200, 'initial mount renders all 200 TrackRow instances');

    spy.reset();
    detail = applyJobEvents(detail, [
      {
        id: 2,
        type: 'item_progress',
        item_id: 'item-200',
        payload: {
          id: 'item-200',
          status: 'downloading',
          progress: { resolved: true, download: 0.55, decrypt: 0 },
          updated_at: '2026-06-01T12:20:00Z',
        },
      },
    ]);

    render(
      html`<${TrackList} items=${detail.items} albumArtist="Album Artist" parentArt="" keepStatus=${true} paused=${false} />`,
      root,
    );
    assert.equal(spy.calls.length, 1, 'only the 1 updated TrackRow should re-render');
    assert.equal(spy.calls[0].item.id, 'item-200');
  } finally {
    render(null, root);
    spy.restore();
  }
});

test('TrackList isolates 1 Hz wait-clock ticks so only the 1 waiting track re-renders', async () => {
  const origSetInterval = globalThis.setInterval;
  const origClearInterval = globalThis.clearInterval;
  const origDateNow = Date.now;
  const intervals = new Map();
  let nextTimerId = 1;
  let fakeNow = Date.parse('2026-06-01T12:00:00Z');

  globalThis.setInterval = (fn, ms) => {
    const id = nextTimerId++;
    intervals.set(id, { fn, ms });
    return id;
  };
  globalThis.clearInterval = (id) => {
    intervals.delete(id);
  };
  Date.now = () => fakeNow;

  const spy = spyMemoRender(TrackRow);
  const root = new FakeElement('div');
  try {
    const items = makeTracks(200);
    items[42] = {
      ...items[42],
      status: 'downloading',
      file_size: 0,
      wait_notice: {
        kind: 'rate_limit',
        operation: 'download',
        resume_at: new Date(fakeNow + 15_000).toISOString(),
      },
    };

    render(
      html`<${TrackList} items=${items} albumArtist="Album Artist" parentArt="" keepStatus=${true} paused=${false} />`,
      root,
    );
    await flush();
    assert.equal(intervals.size, 1, 'wait clock registers a 1s interval');

    spy.reset();
    fakeNow += 1000;
    for (const { fn } of intervals.values()) fn();
    await flush();

    assert.equal(spy.calls.length, 1, 'only the 1 waiting TrackRow should re-render on wait-clock tick');
    assert.equal(spy.calls[0].item.id, 'item-43');
  } finally {
    render(null, root);
    await flush();
    spy.restore();
    globalThis.setInterval = origSetInterval;
    globalThis.clearInterval = origClearInterval;
    Date.now = origDateNow;
  }
});

test('QueuePage skips mergeStreams and skips all 200 historical RecordRow renders on running-job progress tick', async () => {
  const origFetch = globalThis.fetch;
  const origDateParse = Date.parse;
  const base = origDateParse('2025-05-01T00:00:00Z');
  const historicalAlbums = [];
  for (let i = 0; i < 200; i++) {
    historicalAlbums.push({
      id: `alb-${i + 1}`,
      name: `Album ${i + 1}`,
      artist_name: `Artist ${i + 1}`,
      state: 'complete',
      tracks_total: 10,
      tracks_done: 10,
      activity_at: new Date(base + i * 60_000).toISOString(),
      updated_at: new Date(base + i * 60_000).toISOString(),
      pinned_storefront: 'us',
    });
  }
  const runningJob = {
    id: 'job-live-1',
    type: 'album',
    status: 'running',
    title: 'Active Album',
    artist_name: 'Active Artist',
    storefront: 'us',
    resource: { kind: 'album', id: 'active-alb-1' },
    total_items: 20,
    completed_items: 2,
    progress: 0.1,
    started_at: '2026-06-01T12:00:00Z',
    updated_at: '2026-06-01T12:00:02Z',
  };

  globalThis.fetch = async (url) => {
    const u = String(url);
    let body = {};
    if (u.includes('/downloads') && u.includes('status=running')) {
      body = { downloads: [runningJob], total: 1 };
    } else if (u.includes('/downloads') && u.includes('status=queued')) {
      body = { downloads: [], total: 0 };
    } else if (u.includes('/downloads')) {
      body = { downloads: [], total: 0, status_counts: { total: 0, completed: 0, failed: 0 } };
    } else if (u.includes('/library/albums')) {
      body = { items: historicalAlbums, total: historicalAlbums.length };
    } else if (u.includes('/library/playlists') || u.includes('/library/music-videos')) {
      body = { items: [], total: 0 };
    } else if (u.includes('/library/summary')) {
      body = {
        albums: { total: 200, states: { complete: 200 } },
        playlists: { total: 0, states: { complete: 0 } },
        music_videos: { total: 0, states: { complete: 0 } },
      };
    } else if (u.includes('/pending-adds')) {
      body = { items: [], total: 0 };
    } else if (u.includes('/accounts')) {
      body = { accounts: [] };
    }
    return {
      ok: true,
      status: 200,
      headers: { get: () => 'application/json' },
      json: async () => body,
      text: async () => JSON.stringify(body),
    };
  };

  const feedListeners = new Set();
  const appValue = {
    defaultStorefront: 'us',
    counts: { queued: 0, running: 1, completed: 200, failed: 0 },
    epoch: 1,
    recordsStamp: 0,
    navigate() {},
    toast() {},
    subscribeFeed(fn) {
      feedListeners.add(fn);
      return () => feedListeners.delete(fn);
    },
  };

  const recordSpy = spyMemoRender(RecordRow);
  const rowItemSpy = spyMemoRender(QueueRowItem);
  const root = new FakeElement('div');
  let historicalDateParses = 0;

  try {
    const route = { page: 'queue', params: {}, jobId: '' };
    render(
      html`<${AppContext.Provider} value=${appValue}>
        <${QueuePage} route=${route} />
      </${AppContext.Provider}>`,
      root,
    );
    await flush();
    await flush();

    assert.equal(recordSpy.calls.length, 200, 'initial load renders all 200 historical RecordRow items');

    recordSpy.reset();
    rowItemSpy.reset();
    Date.parse = (s) => {
      if (typeof s === 'string' && s.startsWith('2025-')) historicalDateParses++;
      return origDateParse(s);
    };

    const updatedJob = {
      ...runningJob,
      completed_items: 5,
      progress: 0.25,
      updated_at: '2026-06-01T12:00:04Z',
    };
    for (const fn of feedListeners) {
      fn([{ type: 'download_upserted', job: updatedJob }]);
    }
    await flush();

    assert.equal(historicalDateParses, 0, 'mergeStreams must not recompute over historical streams on running-job tick');
    assert.equal(recordSpy.calls.length, 0, 'all 200 historical RecordRow components must skip re-rendering');
    assert.equal(rowItemSpy.calls.length, 1, 'only the 1 running QueueRowItem should re-render');
    assert.equal(rowItemSpy.calls[0].row.live.id, 'job-live-1');
  } finally {
    Date.parse = origDateParse;
    render(null, root);
    await flush();
    recordSpy.restore();
    rowItemSpy.restore();
    globalThis.fetch = origFetch;
  }
});

test('JobRow skips re-renders on unrelated AppContext changes when defaultStorefront is passed', () => {
  const spy = spyMemoRender(JobRow);
  const root = new FakeElement('div');
  try {
    const job = {
      id: 'job-99',
      type: 'album',
      status: 'completed',
      title: 'Static Album',
      artist_name: 'Static Artist',
      storefront: 'us',
      total_items: 10,
      completed_items: 10,
      updated_at: '2026-06-01T12:00:00Z',
    };
    const app1 = { defaultStorefront: 'us', counts: { running: 1 }, epoch: 1 };
    const app2 = { defaultStorefront: 'us', counts: { running: 2 }, epoch: 2 };

    render(
      html`<${AppContext.Provider} value=${app1}>
        <${JobRow} job=${job} href="#/queue/job-99" defaultStorefront="us" />
      </${AppContext.Provider}>`,
      root,
    );
    assert.equal(spy.calls.length, 1);

    spy.reset();
    render(
      html`<${AppContext.Provider} value=${app2}>
        <${JobRow} job=${job} href="#/queue/job-99" defaultStorefront="us" />
      </${AppContext.Provider}>`,
      root,
    );
    assert.equal(spy.calls.length, 0, 'JobRow with explicit defaultStorefront must skip re-render on AppContext update');

    // Legacy caller without defaultStorefront still works via useApp() fallback.
    render(
      html`<${AppContext.Provider} value=${app2}>
        <${JobRow} job=${job} href="#/queue/job-99" />
      </${AppContext.Provider}>`,
      root,
    );
    assert.equal(spy.calls.length, 1);
  } finally {
    render(null, root);
    spy.restore();
  }
});

test('albumProgress pre-parses updated_at once per finished item and matches baseline output byte-for-byte', () => {
  const OUTCOMES = { completed: 'success', skipped_existing: 'skipped', unavailable: 'skipped', failed: 'danger', cancelled: 'neutral' };
  const OUTCOME_RANK = { completed: 0, skipped_existing: 1, unavailable: 1, failed: 2, cancelled: 3 };
  const finishTime = (item) => {
    const t = Date.parse((item && item.updated_at) || '');
    return Number.isFinite(t) ? t : Infinity;
  };
  function baselineAlbumProgress(jobStatus, items) {
    const list = Array.isArray(items) ? items.filter(Boolean) : [];
    const total = list.length;
    const finished = list
      .filter((it) => OUTCOMES[it.status])
      .sort(
        (a, b) =>
          finishTime(a) - finishTime(b) ||
          OUTCOME_RANK[a.status] - OUTCOME_RANK[b.status] ||
          (a.index || 0) - (b.index || 0),
      );
    const runs = [];
    if (total === 1) {
      const state = finished.length ? finished[0].status : 'running';
      runs.push({ state, role: OUTCOMES[state] || 'info', share: finished.length ? 1 : 0 });
    } else {
      for (const it of finished) {
        const last = runs[runs.length - 1];
        if (last && last.state === it.status) last.share += 1 / total;
        else runs.push({ state: it.status, role: OUTCOMES[it.status], share: 1 / total });
      }
    }
    const done = Math.min(1, runs.reduce((sum, r) => sum + r.share, 0));
    return {
      total,
      lit: finished.length,
      onDisk: finished.filter((it) => it.status === 'completed' || it.status === 'skipped_existing').length,
      failed: finished.filter((it) => it.status === 'failed').length,
      runs: runs.filter((r) => r.share > 0),
      done,
    };
  }

  const base = Date.parse('2026-06-01T12:00:00Z');
  const statuses = ['completed', 'skipped_existing', 'failed', 'cancelled', 'unavailable'];
  const items = [];
  for (let i = 0; i < 200; i++) {
    const status = statuses[i % statuses.length];
    items.push({
      id: `it-${i + 1}`,
      index: 200 - i,
      status,
      // Include ties, missing timestamps, and out-of-order timestamps.
      updated_at: i % 10 === 0 ? '' : new Date(base + ((i * 37) % 50) * 1000).toISOString(),
    });
  }

  const origDateParse = Date.parse;
  let parseCount = 0;
  Date.parse = (s) => {
    parseCount++;
    return origDateParse(s);
  };
  let actual;
  try {
    actual = albumProgress('completed', items);
  } finally {
    Date.parse = origDateParse;
  }

  const expected = baselineAlbumProgress('completed', items);
  assert.equal(parseCount, 200, 'Date.parse should be called exactly once per finished item (200), not O(K log K)');
  assert.equal(
    JSON.stringify({
      total: actual.total,
      lit: actual.lit,
      onDisk: actual.onDisk,
      failed: actual.failed,
      runs: actual.runs,
      done: actual.done,
    }),
    JSON.stringify(expected),
    'albumProgress output must be byte-identical to baseline',
  );
});
