import test from 'node:test';
import assert from 'node:assert/strict';

function installDom() {
  class Node {
    constructor(type, name) {
      this.nodeType = type; this.nodeName = name; this.parentNode = null; this.childNodes = []; this.ownerDocument = null;
    }
    [Symbol.for('nodejs.util.inspect.custom')]() { return `<${this.localName || this.nodeName}>`; }
    get firstChild() { return this.childNodes[0] || null; }
    get nextSibling() { const l = this.parentNode?.childNodes; const i = l ? l.indexOf(this) : -1; return i >= 0 ? l[i + 1] || null : null; }
    get isConnected() { let c = this; while (c) { if (c.nodeType === 9) return true; c = c.parentNode; } return false; }
    appendChild(c) { return this.insertBefore(c, null); }
    insertBefore(c, r) {
      if (c.parentNode) c.parentNode.removeChild(c);
      c.parentNode = this; c.ownerDocument = this.ownerDocument || (this.nodeType === 9 ? this : null);
      const i = r == null ? -1 : this.childNodes.indexOf(r);
      if (i < 0) this.childNodes.push(c); else this.childNodes.splice(i, 0, c);
      return c;
    }
    removeChild(c) { const i = this.childNodes.indexOf(c); if (i >= 0) { this.childNodes.splice(i, 1); c.parentNode = null; } return c; }
    remove() { if (this.parentNode) this.parentNode.removeChild(this); }
    contains(o) { let c = o; while (c) { if (c === this) return true; c = c.parentNode; } return false; }
    get textContent() { return this.nodeType === 3 ? this._d : this.childNodes.map((c) => c.textContent).join(''); }
  }
  class Text extends Node {
    constructor(d, doc) { super(3, '#text'); this._d = String(d ?? ''); this.ownerDocument = doc; }
    get data() { return this._d; } set data(v) { this._d = String(v ?? ''); }
    get nodeValue() { return this._d; } set nodeValue(v) { this._d = String(v ?? ''); }
  }
  class El extends Node {
    constructor(t, doc) {
      super(1, t.toUpperCase()); this.localName = t.toLowerCase(); this.tagName = this.nodeName; this.ownerDocument = doc;
      this.attrs = new Map(); this.__ev = new Map(); this.style = { setProperty() {}, removeProperty() {} };
      this.dataset = {}; this._val = ''; this._chk = false; this._dis = false; this.clientWidth = 1024; this.clientHeight = 768;
      this.onclick = this.oninput = this.onchange = this.onkeydown = this.onsubmit = null;
      this.classList = {
        contains: (c) => String(this.className || '').split(/\s+/).includes(c),
        toggle: () => false, add: () => {}, remove: () => {},
      };
    }
    get id() { return this.getAttribute('id') || ''; } set id(v) { v ? this.setAttribute('id', v) : this.removeAttribute('id'); }
    get className() { return this.getAttribute('class') || ''; } set className(v) { v ? this.setAttribute('class', v) : this.removeAttribute('class'); }
    get type() { return this.getAttribute('type') || ''; } set type(v) { this.setAttribute('type', v); }
    get value() { return this._val; } set value(v) { this._val = v == null ? '' : String(v); }
    get checked() { return this._chk; } set checked(v) { this._chk = Boolean(v); }
    get disabled() { return this._dis || this.attrs.has('disabled'); }
    set disabled(v) { this._dis = Boolean(v); if (this._dis) this.attrs.set('disabled', ''); else this.attrs.delete('disabled'); }
    get offsetParent() { return this.isConnected ? this.parentNode : null; }
    setAttribute(k, v) { const s = String(v); this.attrs.set(String(k), s); if (k === 'disabled') this._dis = true; if (k === 'value') this._val = s; }
    getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
    hasAttribute(k) { return this.attrs.has(k) || (k === 'disabled' && this._dis); }
    removeAttribute(k) { this.attrs.delete(k); if (k === 'disabled') this._dis = false; }
    addEventListener(t, fn) { const k = t.toLowerCase(); const l = this.__ev.get(k) || []; if (!l.includes(fn)) l.push(fn); this.__ev.set(k, l); }
    removeEventListener(t, fn) { const l = this.__ev.get(t.toLowerCase()); if (l) { const i = l.indexOf(fn); if (i >= 0) l.splice(i, 1); } }
    dispatchEvent(ev) {
      ev.target = ev.target || this; const k = ev.type.toLowerCase(); let cur = this;
      while (cur) {
        ev.currentTarget = cur;
        for (const fn of [...(cur.__ev?.get(k) || [])]) fn.call(cur, ev);
        if (ev._stop || !ev.bubbles) break;
        cur = cur.parentNode;
      }
      return !ev.defaultPrevented;
    }
    fire(type, extra = {}) {
      const ev = { type, bubbles: true, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this._stop = true; }, ...extra };
      return this.dispatchEvent(ev);
    }
    click() {
      if (this.disabled) return;
      this.fire('click');
      if (this.localName === 'button' && this.getAttribute('type') === 'submit') this.closest('form')?.fire('submit');
    }
    focus() { if (this.ownerDocument) this.ownerDocument.activeElement = this; }
    blur() { if (this.ownerDocument) this.ownerDocument.activeElement = this.ownerDocument.body; }
    scrollIntoView() {}
    getBoundingClientRect() { return { left: 10, top: 10, right: 100, bottom: 40, width: 90, height: 30 }; }
    matches(sel) {
      return sel.split(',').some((raw) => {
        const parts = raw.trim().split(/\s+/).filter(Boolean);
        if (parts.length > 1) {
          if (!this.matches(parts[parts.length - 1])) return false;
          let cur = this.parentNode;
          for (let i = parts.length - 2; i >= 0; i--) {
            let ok = false;
            while (cur && cur.nodeType === 1) { if (cur.matches(parts[i])) { ok = true; cur = cur.parentNode; break; } cur = cur.parentNode; }
            if (!ok) return false;
          }
          return true;
        }
        let s = parts[0] || '';
        if (s.includes(':not([disabled])')) { if (this.disabled) return false; s = s.replace(':not([disabled])', ''); }
        if (s.includes(':not([tabindex="-1"])')) { if (this.getAttribute('tabindex') === '-1') return false; s = s.replace(':not([tabindex="-1"])', ''); }
        for (const [, k, v] of s.matchAll(/\[([^\]=]+)(?:="([^"]*)")?\]/g)) {
          if (v === undefined ? !this.hasAttribute(k) : this.getAttribute(k) !== v) return false;
        }
        s = s.replace(/\[[^\]]+\]/g, '');
        for (const [, c] of s.matchAll(/\.([a-zA-Z0-9_-]+)/g)) if (!this.classList.contains(c)) return false;
        const idm = /#([a-zA-Z0-9_-]+)/.exec(s); if (idm && this.id !== idm[1]) return false;
        const tm = /^([a-zA-Z0-9_-]+)/.exec(s); if (tm && this.localName !== tm[1].toLowerCase()) return false;
        return true;
      });
    }
    closest(sel) { let c = this; while (c && c.nodeType === 1) { if (c.matches(sel)) return c; c = c.parentNode; } return null; }
    querySelectorAll(sel) {
      const out = [];
      const walk = (n) => { for (const c of n.childNodes) { if (c.nodeType === 1) { if (c.matches(sel)) out.push(c); walk(c); } } };
      walk(this);
      return out;
    }
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  }
  const doc = new Node(9, '#document');
  doc.ownerDocument = doc; doc.visibilityState = 'visible'; doc.baseURI = 'http://localhost/console/';
  doc.documentElement = new El('html', doc); doc.body = new El('body', doc);
  doc.documentElement.appendChild(doc.body); doc.appendChild(doc.documentElement); doc.activeElement = doc.body;
  doc.createElement = (t) => new El(t, doc); doc.createElementNS = (_ns, t) => new El(t, doc); doc.createTextNode = (d) => new Text(d, doc);
  doc.querySelector = (s) => doc.documentElement.querySelector(s); doc.querySelectorAll = (s) => doc.documentElement.querySelectorAll(s);
  doc.getElementById = (id) => doc.documentElement.querySelector(`#${id}`);
  doc.addEventListener = () => {}; doc.removeEventListener = () => {};
  const winEv = new Map();
  const win = {
    document: doc, location: { href: 'http://localhost/console/', hash: '' },
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    addEventListener(t, fn) { const l = winEv.get(t) || []; if (!l.includes(fn)) l.push(fn); winEv.set(t, l); },
    removeEventListener(t, fn) { const l = winEv.get(t); if (l) { const i = l.indexOf(fn); if (i >= 0) l.splice(i, 1); } },
    dispatchKey(key, extra = {}) {
      const ev = { type: 'keydown', key, target: doc.activeElement, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() {}, ...extra };
      for (const fn of [...(winEv.get('keydown') || [])]) fn(ev);
      return ev;
    },
    scrollTo() {}, setTimeout, clearTimeout,
  };
  globalThis.window = win; globalThis.document = doc; globalThis.HTMLElement = El;
  globalThis.getComputedStyle = () => ({ transform: 'none', backgroundColor: 'rgb(255, 255, 255)' });
  globalThis.requestAnimationFrame = (cb) => setTimeout(cb, 0); globalThis.cancelAnimationFrame = clearTimeout;
  globalThis.CSS = { escape: (s) => String(s).replace(/([^a-zA-Z0-9_-])/g, '\\$1') };
  globalThis.ResizeObserver = class { observe() {} disconnect() {} };
  return { doc, win };
}

const { doc } = installDom();
const { html, render } = await import('../static/js/ui/preact.js');
const { AppContext } = await import('../static/js/ui/components.js');
const { ShortcutSheet, CommandPalette } = await import('../static/js/views/palette.js');
const { QualityControls, CustomSheet } = await import('../static/js/views/download-preset.js');
const { QualitySheet, PROBES } = await import('../static/js/views/download-quality.js');
const { AppleLibrary } = await import('../static/js/views/library-apple.js');
const { AccountPanel } = await import('../static/js/views/settings-account.js');
const { HookSheet } = await import('../static/js/views/settings-hook-sheet.js');
const { RulesPanel } = await import('../static/js/views/settings-rules.js');
const { primeStatus } = await import('../static/js/ui/system-status.js');
const { optionDefaults } = await import('../static/js/lib/overrides.js');

const tick = (ms = 20) => new Promise((r) => setTimeout(r, ms));
const jsonRes = (body, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });

function mount(vnode, extra = {}) {
  const host = doc.createElement('div');
  doc.body.appendChild(host);
  const toasts = [];
  const app = { navigate() {}, toast: (t) => toasts.push(t), announce() {}, subscribeFeed: () => () => {}, epoch: 0, recordsStamp: 0, ...extra };
  const draw = (next) => render(html`<${AppContext.Provider} value=${app}>${next}</${AppContext.Provider}>`, host);
  draw(vnode);
  return { host, toasts, draw, unmount: () => { render(null, host); host.remove(); } };
}

test('ShortcutSheet and CommandPalette open, focus, close on Escape/Cancel, and reset on re-enter', async (t) => {
  t.mock.method(globalThis, 'fetch', async () => jsonRes({ downloads: [] }));
  let closed = 0;
  const m = mount(html`<${ShortcutSheet} onClose=${() => closed++} />`);
  try {
    await tick(10);
    const groups = m.host.querySelectorAll('.shortcut-group-title').map((n) => n.textContent.trim());
    assert.deepEqual(groups, ['Global', 'Lists', 'New download', 'Settings']);
    assert.equal(m.host.querySelector('[data-dialog="shortcuts"]')?.getAttribute('aria-labelledby'), 'shortcuts-title');
    m.host.querySelector('[data-dialog="shortcuts"]').fire('keydown', { key: 'Escape' });
    assert.equal(closed, 1);
    m.host.querySelector('.scrim').click();
    assert.equal(closed, 2);
  } finally { m.unmount(); }

  let pClosed = 0;
  const p = mount(html`<${CommandPalette} onClose=${() => pClosed++} navigate=${() => {}} setTheme=${() => {}} />`);
  try {
    const inp = p.host.querySelector('input');
    inp.value = 'replaygain'; inp.fire('input');
    await tick(10);
    assert.equal(inp.value, 'replaygain');
    p.host.querySelector('.palette-close').click();
    assert.equal(pClosed, 1);
  } finally { p.unmount(); }
  // Re-opening starts with empty query (no stale search leak).
  const p2 = mount(html`<${CommandPalette} onClose=${() => {}} navigate=${() => {}} setTheme=${() => {}} />`);
  try { assert.equal(p2.host.querySelector('input').value, ''); } finally { p2.unmount(); }
});

test('QualityControls, CustomSheet cancel/re-enter, and QualitySheet cancel-abort & retry', async (t) => {
  const defaults = optionDefaults({ quality_priority: ['alac', 'aac'], codec_alternative: true, alac_max_sample_rate: 192000, alac_max_bit_depth: 24, music_video_quality: '2160p' });
  let openedCustom = 0;
  const qc = mount(html`<${QualityControls} defaults=${defaults} preset="follow" custom=${null} asks="" onPreset=${() => {}} onCustom=${() => openedCustom++} />`);
  try {
    const sel = qc.host.querySelector('#new-quality');
    sel.value = 'custom-edit'; sel.fire('change');
    assert.equal(openedCustom, 1);
    assert.equal(sel.value, 'follow', 'selecting Custom resets select so re-opening works');
  } finally { qc.unmount(); }

  // CustomSheet: edit codec priority & cancel discards edits on re-open; Done commits.
  let savedCustom = null; let followed = 0;
  const cs = mount(html`<${CustomSheet} defaults=${defaults} start=${defaults} onDone=${(v) => { savedCustom = v; }} onFollow=${() => followed++} onClose=${() => {}} />`);
  try {
    cs.host.querySelector('.list-remove').click();
    await tick(10);
    assert.equal(cs.host.querySelector('.new-custom-limits select').disabled, true, 'removing ALAC disables ALAC limits');
  } finally { cs.unmount(); }
  assert.equal(savedCustom, null);
  const cs2 = mount(html`<${CustomSheet} defaults=${defaults} start=${defaults} onDone=${(v) => { savedCustom = v; }} onFollow=${() => followed++} onClose=${() => {}} />`);
  try {
    assert.equal(cs2.host.querySelector('.new-custom-limits select').disabled, false, 're-open after cancel restores ALAC');
    cs2.host.querySelector('.new-custom-done').click();
    assert.deepEqual(savedCustom.quality_priority, ['alac', 'aac']);
    cs2.host.querySelector('.new-custom-follow').click();
    assert.equal(followed, 1);
  } finally { cs2.unmount(); }

  // QualitySheet: cancelling mid-probe aborts fetch; error + Retry recovers and caches PROBES.
  const signals = []; let attempt = 0;
  t.mock.method(globalThis, 'fetch', (_url, init) => {
    signals.push(init.signal);
    attempt++;
    if (attempt === 1) return new Promise((_, rej) => init.signal.addEventListener('abort', () => rej(new DOMException('aborted', 'AbortError'))));
    if (attempt === 2) return Promise.resolve(jsonRes({ code: 'upstream_error', message: 'timeout' }, 502));
    return Promise.resolve(jsonRes({ tracks: [{ song: { id: 's1', name: 'Track 1' }, qualities: [{ id: 'alac', label: 'ALAC', available: true, bit_depth: 24, sample_rate: 96000 }] }] }));
  });
  PROBES.clear();
  const qUrl = 'https://music.apple.com/jp/album/test/1';
  const q1 = mount(html`<${QualitySheet} url=${qUrl} title="Test" tracks=${1} video=${false} onClose=${() => {}} />`);
  await tick(5);
  q1.unmount();
  assert.equal(signals[0].aborted, true, 'unmounting QualitySheet aborts in-flight probe');
  assert.equal(PROBES.has(qUrl), false);

  const q2 = mount(html`<${QualitySheet} url=${qUrl} title="Test" tracks=${1} video=${false} onClose=${() => {}} />`);
  try {
    await tick(20);
    assert.match(q2.host.textContent, /quality check failed/i);
    q2.host.querySelectorAll('button').find((b) => b.textContent.trim() === 'Retry').click();
    await tick(20);
    assert.equal(PROBES.has(qUrl), true);
    assert.match(q2.host.textContent, /ALAC/);
  } finally { q2.unmount(); PROBES.clear(); }
});

test('AppleLibrary fences stale kind/filter loads and AppleBulkDownloadDialog aborts/fences preview & clears retry error', async (t) => {
  const slowAlbums = Promise.withResolvers();
  const slowPreview = Promise.withResolvers();
  let dlCalls = 0;
  const bulkSignals = [];
  t.mock.method(globalThis, 'fetch', (url, init = {}) => {
    const u = String(url);
    if (u.includes('/api/v1/albums') || u.includes('/api/v1/playlists') || u.includes('/api/v1/music-videos')) return Promise.resolve(jsonRes({ items: [], total: 0 }));
    if (u.includes('/api/v1/apple-library/albums')) {
      init.signal?.addEventListener('abort', () => slowAlbums.reject(new DOMException('aborted', 'AbortError')));
      return slowAlbums.promise;
    }
    if (u.includes('/api/v1/apple-library/songs')) return Promise.resolve(jsonRes({ items: [], total: 0, synced_at: '2026-12-25T00:00:00Z' }));
    if (u.includes('/api/v1/apple-library/download')) {
      dlCalls++;
      bulkSignals.push(init.signal);
      const body = JSON.parse(init.body);
      if (body.preview && dlCalls === 1) {
        if (init.signal) init.signal.addEventListener('abort', () => slowPreview.reject(new DOMException('aborted', 'AbortError')));
        return slowPreview.promise;
      }
      if (body.preview) return Promise.resolve(jsonRes({ kind: body.kind, preview: true, total: 2, eligible: 2, queued: 0, skipped_downloaded: 0, skipped_active: 0, skipped_unavailable: 0, failed: 0 }));
      if (!body.preview && dlCalls === 3) return Promise.resolve(jsonRes({ error: { code: 'upstream_error', message: 'queue busy' } }, 503));
      return Promise.resolve(jsonRes({ kind: body.kind, preview: false, total: 2, eligible: 2, queued: 2, skipped_downloaded: 0, skipped_active: 0, skipped_unavailable: 0, failed: 0 }));
    }
    return Promise.resolve(jsonRes({ items: [{ id: 'a1', name: 'Album One', url: 'https://music.apple.com/jp/album/a/1' }], total: 1 }));
  });

  primeStatus('accounts', { accounts: [] });
  const status = { data: { available: true, account_id: 'jp', region: 'jp' }, error: null };
  const m = mount(html`<${AppleLibrary} filters=${{ kind: 'albums', q: '' }} status=${status} reloadStatus=${() => {}} syncing=${false} />`);
  try {
    await tick(10);
    // Switch kind to songs (returns empty) BEFORE slow albums resolves.
    m.draw(html`<${AppleLibrary} filters=${{ kind: 'songs', q: '' }} status=${status} reloadStatus=${() => {}} syncing=${false} />`);
    await tick(15);
    slowAlbums.resolve(jsonRes({ items: [{ id: 'alb1', name: 'Stale Album', url: 'https://music.apple.com/jp/album/s/1' }], total: 1 }));
    await tick(15);
    assert.equal(m.host.textContent.includes('Stale Album'), false, 'stale albums load must not overwrite empty songs view');
    assert.equal(Boolean(m.host.querySelectorAll('button').find((b) => b.textContent.includes('Download all'))), false, 'stale items must not enable bulk download');

    // Switch to playlists (1 item) -> open bulk dialog -> Cancel while preview loading -> reopen -> confirm fails then retry clears error & succeeds.
    m.draw(html`<${AppleLibrary} filters=${{ kind: 'playlists', q: '' }} status=${status} reloadStatus=${() => {}} syncing=${false} />`);
    await tick(15);
    m.host.querySelectorAll('button').find((b) => b.textContent.includes('Download all playlists')).click();
    await tick(10);
    assert.equal(Boolean(m.host.querySelector('[data-dialog="apple-bulk-download"]')), true);
    m.host.querySelectorAll('[data-dialog="apple-bulk-download"] button').find((b) => b.textContent.trim() === 'Cancel').click();
    await tick(10);
    assert.equal(Boolean(bulkSignals[0]?.aborted), true, 'cancelling bulk dialog aborts in-flight preview');
    slowPreview.resolve(jsonRes({ kind: 'playlists', preview: true, total: 9, eligible: 9, queued: 0, skipped_downloaded: 0, skipped_active: 0, skipped_unavailable: 0, failed: 0 }));

    m.host.querySelectorAll('button').find((b) => b.textContent.includes('Download all playlists')).click();
    await tick(15);
    const queueBtn = () => m.host.querySelectorAll('[data-dialog="apple-bulk-download"] button').find((b) => b.textContent.includes('Queue downloads'));
    queueBtn().click();
    await tick(15);
    assert.match(m.host.textContent, /queue busy/);
    queueBtn().click();
    await tick(15);
    assert.equal(Boolean(m.host.querySelector('[data-dialog="apple-bulk-download"]')), false, 'dialog closes after retry succeeds');
    assert.equal(m.toasts.some((x) => /Queued 2 playlists/.test(x.message)), true);
  } finally {
    slowAlbums.resolve(jsonRes({ items: [], total: 0 }));
    slowPreview.resolve(jsonRes({ kind: 'playlists', preview: true, total: 0, eligible: 0, queued: 0, skipped_downloaded: 0, skipped_active: 0, skipped_unavailable: 0, failed: 0 }));
    m.unmount();
  }
});

test('LoginForm re-auth clears prior password/visibility, TokenForm clears error/input on account switch, DevicesDialog fences refresh', async (t) => {
  const slowDev = Promise.withResolvers();
  let devCalls = 0;
  t.mock.method(globalThis, 'fetch', (url, init = {}) => {
    const u = String(url);
    if (u.includes('/subscription')) return Promise.resolve(jsonRes({ state: 'unknown' }));
    if (u.includes('/media-user-token') && (init.method || 'GET') === 'PUT') return Promise.resolve(jsonRes({ error: { code: 'invalid_request', message: 'bad token for A' } }, 400));
    if (u.includes('/media-user-token')) return Promise.resolve(jsonRes({ source: 'none' }));
    if (u.includes('/devices')) {
      devCalls++;
      if (devCalls === 1) return Promise.resolve(jsonRes({ error: { code: 'reauth_required', message: 'reauth needed' } }, 401));
      if (devCalls === 2) {
        init.signal?.addEventListener('abort', () => slowDev.reject(new DOMException('aborted', 'AbortError')));
        return slowDev.promise;
      }
      return Promise.resolve(jsonRes({ total: 1, limit: 10, slots: [{ guid: 'g-fresh', device_name: 'Fresh Mac', removable: true }] }));
    }
    return Promise.resolve(jsonRes({}));
  });

  primeStatus('wrapper', { ready: true, logged_in: true, login_supported: true, regions: ['jp', 'us'] });
  primeStatus('accounts', {
    accounts: [
      { id: 'acc-a', name: 'a@example.com', region: 'jp', state: 'active', enabled: true, media_user_token: { source: 'wrapper' } },
      { id: 'acc-b', name: 'b@example.com', region: 'us', state: 'active', enabled: true, media_user_token: { source: 'wrapper' } },
    ],
  });
  const m = mount(html`<${AccountPanel} />`);
  try {
    // type password for Account A & reveal it -> trigger DevicesDialog reauth for Account B -> password & plaintext toggle must clear.
    const pass = m.host.querySelector('#login-pass');
    pass.value = 'secret-A'; pass.fire('input');
    m.host.querySelector('.field-secret-toggle').click();
    await tick(10);
    assert.equal(m.host.querySelector('#login-pass').type, 'text');

    m.host.querySelectorAll('.account-devices')[1].click();
    await tick(15);
    m.host.querySelectorAll('[data-dialog="account-devices"] button').find((b) => b.textContent.trim() === 'Log in again').click();
    await tick(15);
    assert.equal(m.host.querySelector('#login-user').value, 'b@example.com');
    assert.equal(m.host.querySelector('#login-pass').value, '', 'prior password must not leak into re-auth target account');
    assert.equal(m.host.querySelector('#login-pass').type, 'password', 'plaintext password visibility must reset');

    // TokenForm error & typed token on Account A must clear when switching to Account B.
    const tokIn = m.host.querySelector('#token-value');
    tokIn.value = 'tok-A'; tokIn.fire('input');
    await tick(10);
    m.host.querySelector('.token-form').fire('submit');
    await tick(15);
    assert.match(m.host.querySelector('.token-form').textContent, /bad token for A/);
    const accSel = m.host.querySelector('#token-account');
    accSel.value = 'acc-b'; accSel.fire('change');
    await tick(10);
    assert.equal(m.host.querySelector('.token-form').textContent.includes('bad token for A'), false, 'TokenForm error must not leak across accounts');
    assert.equal(m.host.querySelector('#token-value').value, '', 'TokenForm input must not leak across accounts');

    // DevicesDialog slow load #1 must not overwrite newer open #2.
    m.host.querySelectorAll('.account-devices')[0].click();
    await tick(10);
    m.host.querySelectorAll('[data-dialog="account-devices"] button').find((b) => b.getAttribute('aria-label') === 'Close authorized devices').click();
    await tick(10);
    m.host.querySelectorAll('.account-devices')[0].click();
    await tick(15);
    slowDev.resolve(jsonRes({ total: 1, limit: 10, slots: [{ guid: 'g-stale', device_name: 'Stale iPhone', removable: true }] }));
    await tick(15);
    assert.equal(m.host.textContent.includes('Fresh Mac'), true);
    assert.equal(m.host.textContent.includes('Stale iPhone'), false, 'stale devices response must not overwrite newer dialog');
  } finally {
    slowDev.resolve(jsonRes({ total: 0, limit: 10, slots: [] }));
    m.unmount();
  }
});

test('HookSheet disables Back while saving', async (t) => {
  const saveDefer = Promise.withResolvers();
  t.mock.method(globalThis, 'fetch', (url) => {
    const u = String(url);
    if (u.includes('/api/v1/hooks/')) return saveDefer.promise;
    if (u.includes('/api/v1/rules/catalog')) return Promise.resolve(jsonRes({ processors: [{ id: 'replace', name: 'Replace', fields: [] }], presets: [], condition_fields: [], template_fields: [] }));
    return Promise.resolve(jsonRes({}));
  });
  const preset = { id: 'discord', name: 'Discord', kind: 'notify', events: ['job_completed'], fields: [{ key: 'url', label: 'URL', required: true }] };
  const hm = mount(html`<${HookSheet} entries=${[]} preset=${preset} presets=${{ presets: [preset] }} onSaved=${() => {}} onClose=${() => {}} />`);
  try {
    const urlIn = hm.host.querySelector('#hook-discord-url');
    urlIn.value = 'https://discord.com/api/webhooks/1/x'; urlIn.fire('input');
    await tick(10);
    hm.host.querySelector('.hook-save').click();
    await tick(10);
    assert.equal(hm.host.querySelector('.hook-back').disabled, true, 'Back button must be disabled while saving');
    hm.host.querySelector('.hook-back').click();
    await tick(10);
    assert.equal(Boolean(hm.host.querySelector('.hook-form')), true, 'clicking Back while saving must not leave form');
  } finally {
    saveDefer.reject(new Error('failed'));
    await tick(10);
    hm.unmount();
  }
});

test('RulesPanel duplicates unnamed rules safely', async (t) => {
  t.mock.method(globalThis, 'fetch', (url) => {
    if (String(url).includes('/api/v1/rules/catalog')) return Promise.resolve(jsonRes({ processors: [{ id: 'replace', name: 'Replace', fields: [] }], presets: [], condition_fields: [], template_fields: [] }));
    return Promise.resolve(jsonRes({}));
  });
  const rm = mount(html`<${RulesPanel} rulesData=${{ rules: [{ id: 'rule-1', enabled: true, actions: [{ processor: 'replace', params: { field: 'title', pattern: 'a', replacement: 'b' } }] }] }} offline=${false} />`);
  try {
    await tick(15);
    rm.host.querySelector('.rule-more').click();
    await tick(10);
    rm.host.querySelectorAll('[role="menuitem"]').find((b) => b.textContent.includes('Duplicate')).click();
    await tick(15);
    assert.equal(rm.host.querySelector('#rule-name').value, 'rule-1 (copy)');
  } finally { rm.unmount(); }
});

const sessionAccounts = [
  { id: 'acc-a', name: 'a@example.com', region: 'jp', state: 'active', enabled: true, media_user_token: { source: 'wrapper' } },
  { id: 'acc-b', name: 'b@example.com', region: 'us', state: 'active', enabled: true, media_user_token: { source: 'wrapper' } },
];

function openAccountPanel(t, request) {
  t.mock.method(globalThis, 'fetch', async (url, options = {}) => {
    const u = String(url);
    if (u.endsWith('/subscription')) return jsonRes({ state: 'unknown' });
    if (u.endsWith('/devices')) return jsonRes({ error: { code: 'reauth_required', message: 'reauth needed' } }, 401);
    if (u.endsWith('/accounts')) return jsonRes({ accounts: sessionAccounts });
    return request(u, options);
  });
  primeStatus('wrapper', { ready: true, logged_in: true, login_supported: true, regions: ['jp', 'us'] });
  primeStatus('accounts', { accounts: sessionAccounts });
  const m = mount(html`<${AccountPanel} />`);
  t.after(() => m.unmount());
  return m.host;
}

test('Reauth during an outstanding login cannot show a prior account’s verification challenge', async (t) => {
  const req = Promise.withResolvers();
  let sent = 0;
  const host = openAccountPanel(t, (url) => {
    if (url.endsWith('/wrapper/login')) { sent++; return req.promise; }
    return jsonRes({});
  });
  try {
    for (const [id, value] of [['#login-user', 'a@example.com'], ['#login-pass', 'secret-A']]) {
      const el = host.querySelector(id); el.value = value; el.fire('input');
    }
    await tick();
    host.querySelector('.login-form').fire('submit');
    await tick();
    assert.equal(sent, 1);
    host.querySelectorAll('.account-devices')[1].click();
    await tick();
    host.querySelectorAll('[data-dialog="account-devices"] button').find((b) => b.textContent.trim() === 'Log in again').click();
    await tick();
    assert.equal(host.querySelector('#login-user').value, 'b@example.com');
    req.resolve(jsonRes({ status: 'needs_2fa', login_id: 'challenge-a' }));
    await tick();
    assert.equal(host.querySelector('.login-form').getAttribute('data-step'), 'credentials');
    assert.equal(host.querySelector('#login-user')?.value, 'b@example.com');
  } finally { req.resolve(jsonRes({})); }
});

test('A late token rejection for one account cannot contaminate another draft', async (t) => {
  const old = Promise.withResolvers();
  let sent = 0;
  const host = openAccountPanel(t, (url, init) => {
    if (url.includes('/acc-a/media-user-token') && init.method === 'PUT') { sent++; return old.promise; }
    return jsonRes({});
  });
  try {
    const fill = (token) => {
      const input = host.querySelector('#token-value'); input.value = token; input.fire('input');
    };
    fill('draft-a');
    await tick();
    host.querySelector('.token-form').fire('submit');
    await tick();
    assert.equal(sent, 1);
    const select = host.querySelector('#token-account');
    select.value = 'acc-b'; select.fire('change');
    await tick();
    fill('draft-b');
    await tick();
    old.resolve(jsonRes({ error: { code: 'invalid_request', message: 'refused first draft' } }, 400));
    await tick();
    assert.equal(host.querySelector('#token-value').value, 'draft-b');
    assert.doesNotMatch(host.querySelector('.token-form').textContent, /refused first draft/);
  } finally { old.resolve(jsonRes({})); }
});

test('Replacing the list of accounts cannot transfer a token to the new default account', async (t) => {
  const host = openAccountPanel(t, () => jsonRes({}));
  const input = host.querySelector('#token-value');
  input.value = 'draft-a'; input.fire('input');
  await tick();
  primeStatus('accounts', { accounts: sessionAccounts.slice(1) });
  await tick();
  assert.equal(!!host.querySelector('#token-account'), false);
  assert.equal(host.querySelector('#token-value').value, '');
});
