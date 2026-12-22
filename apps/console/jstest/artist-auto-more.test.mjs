import { test } from 'node:test';
import assert from 'node:assert/strict';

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
    get textContent() {
      if (this.nodeType === 3) return this.data;
      return this.childNodes.map((c) => c.textContent).join('');
    }
    set textContent(v) {
      this.childNodes = [];
      if (v != null && String(v) !== '') this.appendChild(new FakeText(String(v)));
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
  }

  class FakeText extends FakeNode {
    constructor(data) {
      super(3);
      this.data = String(data);
    }
  }

  class FakeElement extends FakeNode {
    constructor(tag) {
      super(1);
      this.localName = String(tag).toLowerCase();
      this.tagName = this.localName.toUpperCase();
      this.attributes = new Map();
      this.listeners = new Map();
      this.style = {
        setProperty(k, v) {
          this[k] = v;
        },
        removeProperty(k) {
          delete this[k];
        },
      };
      this.dataset = {};
      this.offsetParent = {};
      this.onclick = null;
    }
    get className() {
      return this.attributes.get('class') || '';
    }
    set className(v) {
      this.attributes.set('class', String(v || ''));
    }
    setAttribute(k, v) {
      const val = String(v);
      this.attributes.set(k, val);
      if (k.startsWith('data-')) {
        const camel = k.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
        this.dataset[camel] = val;
      }
    }
    getAttribute(k) {
      return this.attributes.has(k) ? this.attributes.get(k) : null;
    }
    removeAttribute(k) {
      this.attributes.delete(k);
    }
    addEventListener(type, fn) {
      let set = this.listeners.get(type);
      if (!set) {
        set = new Set();
        this.listeners.set(type, set);
      }
      set.add(fn);
    }
    removeEventListener(type, fn) {
      const set = this.listeners.get(type);
      if (set) set.delete(fn);
    }
    click() {
      const set = this.listeners.get('click');
      if (set) for (const fn of set) fn.call(this, { type: 'click', target: this, currentTarget: this, preventDefault() {} });
    }
    get firstElementChild() {
      return this.childNodes.find((c) => c.nodeType === 1) || null;
    }
    querySelector(sel) {
      return this.querySelectorAll(sel)[0] || null;
    }
    querySelectorAll(sel) {
      const out = [];
      const matches = (el) => {
        if (sel.startsWith('.')) return el.className.split(/\s+/).includes(sel.slice(1));
        if (sel.startsWith('[') && sel.endsWith(']')) return el.getAttribute(sel.slice(1, -1)) !== null;
        return el.localName === sel.toLowerCase();
      };
      const walk = (node) => {
        for (const c of node.childNodes) {
          if (c.nodeType === 1) {
            if (matches(c)) out.push(c);
            walk(c);
          }
        }
      };
      walk(this);
      return out;
    }
    contains(node) {
      let cur = node;
      while (cur) {
        if (cur === this) return true;
        cur = cur.parentNode;
      }
      return false;
    }
    closest() {
      return null;
    }
    focus() {}
    getBoundingClientRect() {
      return { top: 0, bottom: 0, left: 0, right: 0, width: 0, height: 0 };
    }
  }

  const observers = [];
  class FakeIntersectionObserver {
    constructor(cb, opts) {
      this.cb = cb;
      this.opts = opts;
      this.targets = [];
      this.disconnected = false;
      observers.push(this);
    }
    observe(el) {
      this.targets.push(el);
    }
    disconnect() {
      this.disconnected = true;
    }
    trigger(isIntersecting) {
      if (this.disconnected) return;
      this.cb(this.targets.map((target) => ({ target, isIntersecting })));
    }
  }

  globalThis.document = {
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
  globalThis.window = {
    location: { hash: '#/new', pathname: '/' },
    addEventListener() {},
    removeEventListener() {},
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    innerHeight: 900,
    innerWidth: 1440,
  };
  globalThis.getComputedStyle = () => ({ scrollMarginTop: '0px' });
  globalThis.CSS = { escape: (s) => String(s) };
  globalThis.requestAnimationFrame = (fn) => setTimeout(fn, 0);
  globalThis.cancelAnimationFrame = (id) => clearTimeout(id);
  globalThis.IntersectionObserver = FakeIntersectionObserver;

  return { FakeElement, observers };
}

const { FakeElement, observers } = installDom();
const { html, render } = await import('../static/js/ui/preact.js');
const { SearchCard } = await import('../static/js/views/download-search.js');
const { LOAD_AHEAD } = await import('../static/js/views/download-search-group.js');

const flush = () => new Promise((resolve) => setTimeout(resolve, 25));

function makeAlbum(id) {
  return {
    id,
    type: 'album',
    name: `Album ${id}`,
    artist_name: 'YOASOBI',
    url: `https://music.apple.com/jp/album/a/${id}`,
    artwork_url: '',
  };
}

function renderArtist(container, artistOverrides, moreCalls) {
  const artist = {
    id: '42',
    include: 'all',
    primaryTotal: 50,
    sections: [],
    switching: false,
    status: 'ready',
    artist: { id: '42', type: 'artist', name: 'YOASOBI', genre: 'J-Pop', artwork_url: '' },
    albums: { items: [makeAlbum('1'), makeAlbum('2')], next_offset: 25 },
    error: null,
    more: '',
    ...artistOverrides,
  };
  const s = {
    search: { term: 'yoasobi', status: 'idle', stale: false, data: null, error: null, more: {} },
    artist,
    pending: false,
    more: () => {},
    ensureGroup: () => {},
    retry: () => {},
    artistMore: () => {
      moreCalls.push(Date.now());
    },
    artistRetry: () => {},
    artistSelect: () => {},
  };
  const row = {
    busy: new Set(),
    jobHref: (id) => `#/queue?job=${id}`,
    onDownload: () => {},
    onAgain: () => {},
    onOpenArtist: () => {},
    markOf: () => null,
  };
  render(
    html`<${SearchCard}
      s=${s}
      term="yoasobi"
      tooLong=${false}
      inputRef=${{ current: null }}
      openHit=${artist.artist}
      focusArtist=${false}
      row=${row}
      onBack=${() => {}}
      onDownloadAll=${() => {}}
      group=""
      onGroup=${() => {}}
      onAllResults=${() => {}}
    />`,
    container,
  );
}

test('ArtistView auto-loads more via IntersectionObserver instead of a manual Show more button', async () => {
  const host = new FakeElement('div');
  const moreCalls = [];

  // 1. Ready with next_offset > 0: renders SearchFoot[wait], observes with LOAD_AHEAD, no manual button.
  renderArtist(host, {}, moreCalls);
  await flush();

  assert.equal(host.textContent.includes('Show more albums'), false, 'manual Show more albums button should be removed');
  const foot = host.querySelector('.new-search-foot');
  assert.ok(foot, 'expected .new-search-foot sentinel');
  assert.equal(foot.getAttribute('data-state'), 'wait');
  assert.equal(observers.length, 1);
  assert.equal(observers[0].opts.rootMargin, LOAD_AHEAD);
  assert.equal(observers[0].targets[0], foot);

  // Intersecting triggers artistMore automatically.
  observers[0].trigger(true);
  assert.equal(moreCalls.length, 1);

  // 2. Loading state: observer disconnects, shows Loading more….
  renderArtist(host, { more: 'loading' }, moreCalls);
  await flush();
  assert.equal(observers[0].disconnected, true);
  assert.equal(host.querySelector('.new-search-foot').getAttribute('data-state'), 'loading');
  assert.equal(host.textContent.includes('Loading more…'), true);

  // 3. Error state: stays disconnected and exposes Retry button.
  renderArtist(host, { more: 'error' }, moreCalls);
  await flush();
  const errFoot = host.querySelector('.new-search-foot');
  assert.equal(errFoot.getAttribute('data-state'), 'error');
  const retryBtn = host.querySelector('.new-search-foot-retry');
  assert.ok(retryBtn, 'expected Retry button on pagination error');
  retryBtn.click();
  assert.equal(moreCalls.length, 2);

  // 4. New page arrives with more remaining: fresh observer created for continued auto-loading.
  renderArtist(host, { albums: { items: [makeAlbum('1'), makeAlbum('2'), makeAlbum('3')], next_offset: 50 }, more: '' }, moreCalls);
  await flush();
  assert.equal(observers.length, 2);
  assert.equal(observers[1].disconnected, false);
  observers[1].trigger(true);
  assert.equal(moreCalls.length, 3);

  // 5. Switching shelf hides foot and disconnects observer.
  renderArtist(host, { switching: true, albums: { items: [makeAlbum('1')], next_offset: 25 }, more: '' }, moreCalls);
  await flush();
  assert.equal(observers[1].disconnected, true);
  assert.equal(host.querySelector('.new-search-foot'), null);

  // 6. Final page (next_offset = 0) hides foot cleanly.
  renderArtist(host, { switching: false, albums: { items: [makeAlbum('1'), makeAlbum('2'), makeAlbum('3')], next_offset: 0 }, more: '' }, moreCalls);
  await flush();
  assert.equal(host.querySelector('.new-search-foot'), null);

  render(null, host);
});
