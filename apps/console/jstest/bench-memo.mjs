// Repeatable micro-benchmark for JobDrawer TrackList, QueueRows, and
// albumProgress across 50 progress ticks with 200 items/rows.
// Run: node apps/console/jstest/bench-memo.mjs

import { performance } from 'node:perf_hooks';

// Minimal DOM shim sufficient for Preact 10 render/diff in Node.js.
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
  }

  const doc = {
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
  return { doc, FakeElement };
}

const { doc, FakeElement } = installDom();

const { html, render } = await import('../static/js/ui/preact.js');
const { AppContext } = await import('../static/js/ui/components.js');
const { TrackList, AlbumProgress } = await import('../static/js/views/drawer-tracks.js');
const { QueueRows } = await import('../static/js/views/queue-body.js');
const { albumProgress } = await import('../static/js/lib/album-progress.js');
const { detailFromSnapshot, applyJobEvents } = await import('../static/js/lib/store.js');

const N = 200;
const TICKS = 50;

function makeItems(n) {
  const base = Date.parse('2026-06-01T12:00:00Z');
  const items = [];
  for (let i = 0; i < n; i++) {
    const done = i < n - 1;
    items.push({
      id: `item-${i + 1}`,
      index: i + 1,
      title: `Track ${i + 1}`,
      artist_name: 'Sample Artist',
      duration_ms: 210000 + i * 1000,
      codec: 'alac',
      sample_rate: 44100,
      bit_depth: 16,
      status: done ? 'completed' : 'downloading',
      file_size: done ? 32_000_000 : 0,
      progress: done
        ? { resolved: true, download: 1, decrypt: 1, remuxed: true, verified: true, tagged: true, saved: true }
        : { resolved: true, download: 0.1, decrypt: 0 },
      updated_at: new Date(base + (n - i) * 1000).toISOString(),
    });
  }
  return items;
}

function makeHistoricalRows(n) {
  const base = Date.parse('2026-05-01T00:00:00Z');
  const rows = [];
  for (let i = 0; i < n; i++) {
    const id = `alb-${i + 1}`;
    rows.push({
      id: `albums:${id}`,
      kind: 'albums',
      record: {
        id,
        name: `Album ${i + 1}`,
        artist_name: `Artist ${i + 1}`,
        state: 'complete',
        tracks_total: 12,
        tracks_done: 12,
        activity_at: new Date(base + i * 60_000).toISOString(),
        updated_at: new Date(base + i * 60_000).toISOString(),
        pinned_storefront: 'us',
      },
      at: base + i * 60_000,
    });
  }
  return rows;
}

// 1. albumProgress benchmark (200 finished items x 1000 calls, baseline vs post-fix)
const OUTCOMES = { completed: 'success', skipped_existing: 'skipped', unavailable: 'skipped', failed: 'danger', cancelled: 'neutral' };
const OUTCOME_RANK = { completed: 0, skipped_existing: 1, unavailable: 1, failed: 2, cancelled: 3 };
const finishTime = (item) => {
  const t = Date.parse((item && item.updated_at) || '');
  return Number.isFinite(t) ? t : Infinity;
};
function baselineAlbumProgressSort(items) {
  return items
    .filter((it) => OUTCOMES[it.status])
    .sort(
      (a, b) =>
        finishTime(a) - finishTime(b) ||
        OUTCOME_RANK[a.status] - OUTCOME_RANK[b.status] ||
        (a.index || 0) - (b.index || 0),
    );
}

const finishedItems = makeItems(N).map((it, i) => ({
  ...it,
  status: 'completed',
  file_size: 30_000_000,
  updated_at: new Date(Date.parse('2026-06-01T12:00:00Z') + ((i * 37) % N) * 1000).toISOString(),
}));
for (let i = 0; i < 50; i++) {
  baselineAlbumProgressSort(finishedItems);
  albumProgress('completed', finishedItems);
}
const ALBUM_ITERS = 500;
const t0AlbumBase = performance.now();
for (let i = 0; i < ALBUM_ITERS; i++) baselineAlbumProgressSort(finishedItems);
const albumBaseMs = performance.now() - t0AlbumBase;

const t0Album = performance.now();
for (let i = 0; i < ALBUM_ITERS; i++) albumProgress('completed', finishedItems);
const albumMs = performance.now() - t0Album;

// 2. 200-track drawer benchmark (50 single-track progress ticks)
const appValue = {
  defaultStorefront: 'us',
  counts: { queued: 0, running: 1, completed: 200, failed: 0 },
  epoch: 1,
  navigate() {},
  toast() {},
  subscribeFeed: () => () => {},
};

let detail = detailFromSnapshot({
  job: {
    id: 'job-1',
    type: 'playlist',
    status: 'running',
    title: 'Big Playlist',
    artist_name: 'Sample Artist',
    artwork_url: '',
    storefront: 'us',
    updated_at: '2026-06-01T12:00:00Z',
  },
  items: makeItems(N),
  cursor: 1,
});

const drawerRoot = new FakeElement('div');
function renderDrawer(d) {
  render(
    html`<${AppContext.Provider} value=${appValue}>
      <${AlbumProgress} job=${d.job} items=${d.items} />
      <${TrackList} items=${d.items} albumArtist=${d.job.artist_name} parentArt=${d.job.artwork_url} keepStatus=${true} paused=${false} />
    </${AppContext.Provider}>`,
    drawerRoot,
  );
}
renderDrawer(detail);

const t0Drawer = performance.now();
for (let tick = 1; tick <= TICKS; tick++) {
  const target = detail.items[N - 1];
  detail = applyJobEvents(detail, [
    {
      id: tick + 1,
      type: 'item_progress',
      item_id: target.id,
      payload: {
        id: target.id,
        status: 'downloading',
        progress: { resolved: true, download: tick / TICKS, decrypt: 0 },
        updated_at: new Date(Date.parse('2026-06-01T12:10:00Z') + tick * 100).toISOString(),
      },
    },
  ]);
  renderDrawer(detail);
}
const drawerMs = performance.now() - t0Drawer;

// 3. 200-row queue benchmark (50 running-job progress ticks)
const historicalRows = makeHistoricalRows(N);
const emptySelected = new Set();
const noop = () => {};
const order = {
  draggable: false,
  place: () => ({}),
  sort: { drag: null, row: () => ({}) },
  keyDown: noop,
  moveTo: noop,
};
const params = {};

const queueRoot = new FakeElement('ul');
function renderQueue(tick) {
  const runningJob = {
    id: 'job-run-1',
    type: 'album',
    status: 'running',
    title: 'Active Download',
    artist_name: 'Active Artist',
    storefront: 'us',
    total_items: 20,
    completed_items: tick % 20,
    progress: tick / TICKS,
    updated_at: new Date(Date.parse('2026-06-01T12:10:00Z') + tick * 2000).toISOString(),
  };
  const runningRow = {
    id: 'albums:active-1',
    kind: 'albums',
    record: { id: 'active-1', name: 'Active Download', artist_name: 'Active Artist', active_job_id: 'job-run-1' },
    live: runningJob,
    at: Infinity,
  };
  const rows = [runningRow, ...historicalRows];
  render(
    html`<${AppContext.Provider} value=${appValue}>
      <${QueueRows}
        rows=${rows}
        params=${params}
        selecting=${false}
        selected=${emptySelected}
        onToggle=${noop}
        order=${order}
        grouped=${true}
        busy=${false}
        onLeaving=${noop}
        onRetry=${noop}
        defaultStorefront="us"
      />
    </${AppContext.Provider}>`,
    queueRoot,
  );
}
renderQueue(0);

const t0Queue = performance.now();
for (let tick = 1; tick <= TICKS; tick++) {
  renderQueue(tick);
}
const queueMs = performance.now() - t0Queue;

console.log(
  JSON.stringify(
    {
      albumProgress_200items_500calls_baseline_sort_ms: Number(albumBaseMs.toFixed(2)),
      albumProgress_200items_500calls_post_fix_ms: Number(albumMs.toFixed(2)),
      albumProgress_speedup: `${(albumBaseMs / albumMs).toFixed(2)}x`,
      drawer_200tracks_50ticks_ms: Number(drawerMs.toFixed(2)),
      queue_200rows_50ticks_ms: Number(queueMs.toFixed(2)),
    },
    null,
    2,
  ),
);

// Clean up any timers created by RelTime/useNow
process.exit(0);
