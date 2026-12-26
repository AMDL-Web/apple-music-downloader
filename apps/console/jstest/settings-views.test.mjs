import test from 'node:test';
import assert from 'node:assert/strict';

function setupDom() {
  class Node {
    constructor(type) { this.nodeType = type; this.parentNode = null; this.childNodes = []; }
    [Symbol.for('nodejs.util.inspect.custom')]() { return `<${this.tagName || '#text'}>`; }
    get firstChild() { return this.childNodes[0] || null; }
    get nextSibling() { const l = this.parentNode?.childNodes; const i = l ? l.indexOf(this) : -1; return i >= 0 ? l[i + 1] || null : null; }
    appendChild(c) { return this.insertBefore(c, null); }
    insertBefore(c, r) {
      if (c.parentNode) c.parentNode.removeChild(c);
      c.parentNode = this;
      const i = r == null ? -1 : this.childNodes.indexOf(r);
      if (i < 0) this.childNodes.push(c); else this.childNodes.splice(i, 0, c);
      return c;
    }
    removeChild(c) { const i = this.childNodes.indexOf(c); if (i >= 0) { this.childNodes.splice(i, 1); c.parentNode = null; } return c; }
    get textContent() { return this.nodeType === 3 ? this.data : this.childNodes.map((c) => c.textContent).join(''); }
  }
  class Text extends Node { constructor(d) { super(3); this.data = String(d); } get nodeValue() { return this.data; } set nodeValue(v) { this.data = String(v); } }
  class El extends Node {
    constructor(t) {
      super(1); this.tagName = t.toUpperCase(); this.attrs = new Map(); this.style = {}; this.dataset = {};
      this.__ev = new Map(); this.onclick = null; this.oninput = null; this.onchange = null;
    }
    setAttribute(k, v) { this.attrs.set(k, String(v)); if (k === 'class') this.className = String(v); }
    getAttribute(k) { return this.attrs.has(k) ? this.attrs.get(k) : null; }
    removeAttribute(k) { this.attrs.delete(k); }
    addEventListener(t, fn) { this.__ev.set(t, fn); }
    removeEventListener(t) { this.__ev.delete(t); }
    click() { const fn = this.__ev.get('click') || this.onclick; if (fn) fn.call(this, { type: 'click', target: this, currentTarget: this, preventDefault() {}, stopPropagation() {} }); }
  }
  const walk = (n, fn, out = []) => { if (n.nodeType === 1 && fn(n)) out.push(n); for (const c of n.childNodes) walk(c, fn, out); return out; };
  const prev = { window: globalThis.window, document: globalThis.document, HTMLElement: globalThis.HTMLElement };
  const doc = {
    baseURI: 'http://localhost/console/', visibilityState: 'visible', body: new El('body'), documentElement: new El('html'),
    createElement: (t) => new El(t), createElementNS: (_ns, t) => new El(t), createTextNode: (d) => new Text(d),
    addEventListener() {}, removeEventListener() {}, querySelector: () => null, querySelectorAll: () => [],
  };
  globalThis.window = { addEventListener() {}, removeEventListener() {}, matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }), location: { href: 'http://localhost/console/', hash: '' }, setTimeout, clearTimeout };
  globalThis.document = doc; globalThis.HTMLElement = El;
  return { root: () => new El('div'), walk, restore: () => Object.assign(globalThis, prev) };
}

test('SectionBody Sign in routes to settings/account and quality renders loudness (replaygain)', async (t) => {
  const dom = setupDom();
  t.after(dom.restore);
  const { html, render } = await import('../static/js/ui/preact.js');
  const { AppContext } = await import('../static/js/ui/components.js');
  const { SectionBody } = await import('../static/js/views/settings-section.js');
  const { FIELDS } = await import('../static/js/lib/settings.js');
  const { parseHash, settingsHash } = await import('../static/js/lib/route.js');

  const navs = [];
  const base = Object.fromEntries(FIELDS.map((f) => [f.key, f.defaultValue]));
  const form = { valueOf: (k) => base[k], dirtyKeys: [], errors: {}, warnings: {}, lockedKeys: {}, setValue() {}, revert() {}, showKeys: false };
  const st = { wrapper: { data: { ready: true, logged_in: false } }, accounts: { data: { accounts: [] } }, system: { data: {} }, librarySync: { data: { enabled: false } } };
  const mounted = [];
  const mount = (id) => {
    const el = dom.root();
    mounted.push(el);
    render(html`<${AppContext.Provider} value=${{ navigate: (h) => navs.push(h), toast() {}, announce() {} }}>
      <${SectionBody} section=${{ id }} cfg=${{ loaded: true, base, persisted: base, lockedKeys: {} }} form=${form} dirty=${false} st=${st} now=${1000} offline=${false} />
    </${AppContext.Provider}>`, el);
    return el;
  };
  t.after(() => { for (const el of mounted) render(null, el); });
  for (const id of ['music_video', 'library_sync']) {
    const btn = dom.walk(mount(id), (n) => n.tagName === 'BUTTON' && n.textContent.trim() === 'Sign in')[0];
    assert.ok(btn, `${id} renders Sign in button`);
    btn.click();
  }
  assert.deepEqual(navs, [settingsHash('account'), settingsHash('account')]);
  assert.equal(parseHash(navs[0]).page, 'settings');

  const qualityEl = mount('quality');
  assert.ok(dom.walk(qualityEl, (n) => n.getAttribute('data-key') === 'download.replaygain').length > 0, 'quality section renders download.replaygain');
  await new Promise((r) => setTimeout(r, 0));
});

test('AccountPanel renders Devices button when local account and ready remote coexist', async (t) => {
  const dom = setupDom();
  t.after(dom.restore);
  t.mock.method(globalThis, 'fetch', async () => Response.json({ state: 'unknown' }));
  const { html, render } = await import('../static/js/ui/preact.js');
  const { AppContext } = await import('../static/js/ui/components.js');
  const { primeStatus } = await import('../static/js/ui/system-status.js');
  const { AccountPanel } = await import('../static/js/views/settings-account.js');

  primeStatus('accounts', { accounts: [{ id: 'jp', name: 'jp@example.com', region: 'jp', state: 'active', enabled: true }] });
  primeStatus('wrapper', { ready: true, logged_in: true, login_supported: true, regions: ['jp', 'us'], remote: { active: true, ready: true, regions: ['us'] } });
  const el = dom.root();
  render(html`<${AppContext.Provider} value=${{ navigate() {}, toast() {}, announce() {} }}><${AccountPanel} /></${AppContext.Provider}>`, el);
  assert.ok(dom.walk(el, (n) => n.tagName === 'BUTTON' && String(n.className || '').includes('account-devices')).length === 1);

  primeStatus('wrapper', { ready: true, logged_in: true, login_supported: false, regions: ['us'], remote: { active: true, ready: true, regions: ['us'] } });
  const el2 = dom.root();
  render(html`<${AppContext.Provider} value=${{ navigate() {}, toast() {}, announce() {} }}><${AccountPanel} /></${AppContext.Provider}>`, el2);
  assert.equal(dom.walk(el2, (n) => n.tagName === 'BUTTON' && String(n.className || '').includes('account-devices')).length, 0);
  render(null, el);
  render(null, el2);
  await new Promise((r) => setTimeout(r, 0));
});

test('AccountPanel hides LoginForm on wrapper_unauthorized instead of contradicting hidden accounts', async (t) => {
  const dom = setupDom();
  t.after(dom.restore);
  t.mock.method(globalThis, 'fetch', async (url) => {
    if (String(url).includes('/wrapper/status')) {
      return new Response(JSON.stringify({ error: { code: 'wrapper_unauthorized', message: '401 unauthorized' } }), {
        status: 503, headers: { 'content-type': 'application/json' },
      });
    }
    if (String(url).includes('/accounts')) {
      return Response.json({ accounts: [{ id: 'jp', name: 'jp@example.com', region: 'jp', state: 'active', enabled: true }] });
    }
    return Response.json({ source: 'none' });
  });
  const { html, render } = await import('../static/js/ui/preact.js');
  const { AppContext } = await import('../static/js/ui/components.js');
  const { refreshStatus } = await import('../static/js/ui/system-status.js');
  const { AccountPanel } = await import('../static/js/views/settings-account.js');

  await refreshStatus('wrapper');
  await refreshStatus('accounts');
  const el = dom.root();
  t.after(() => render(null, el));
  render(html`<${AppContext.Provider} value=${{ navigate() {}, toast() {}, announce() {} }}><${AccountPanel} /></${AppContext.Provider}>`, el);
  await new Promise((r) => setTimeout(r, 0));
  assert.match(el.textContent, /rejected the configured access token/);
  assert.equal(dom.walk(el, (n) => String(n.className || '').includes('login-form')).length, 0);
  assert.equal(dom.walk(el, (n) => String(n.className || '').includes('token-form')).length, 1);
});

test('SettingsPage drops suppressed wrapper.max_requests_per_second draft on Save so backend switches do not resend stale RPS', async (t) => {
  const prev = {
    window: globalThis.window, document: globalThis.document, HTMLElement: globalThis.HTMLElement,
    getComputedStyle: globalThis.getComputedStyle, requestAnimationFrame: globalThis.requestAnimationFrame,
    cancelAnimationFrame: globalThis.cancelAnimationFrame, CSS: globalThis.CSS, ResizeObserver: globalThis.ResizeObserver,
  };
  const { installMiniDom, tick, jsonRes } = await import('./fixtures/mini-dom.mjs');
  const { doc } = installMiniDom();
  let unmount = () => {};
  t.after(() => { unmount(); Object.assign(globalThis, prev); });

  let serverCfg = {
    wrapper: { enabled: true, address: 'https://a.example', max_requests_per_second: 5 },
    download: { quality_priority: ['alac', 'aac', 'aac-classic'] },
  };
  const puts = [];
  t.mock.method(globalThis, 'fetch', async (url, init = {}) => {
    const u = String(url);
    if (u.endsWith('/api/v1/config') && (init.method || 'GET') === 'PUT') {
      const body = JSON.parse(init.body);
      puts.push(body);
      serverCfg = { ...serverCfg, wrapper: { ...serverCfg.wrapper, ...(body.wrapper || {}) } };
      return jsonRes({ config: serverCfg, persisted: true, pending_restart: [], locked_keys: {} });
    }
    if (u.endsWith('/api/v1/config')) {
      return jsonRes({ config: serverCfg, persisted: true, pending_restart: [], locked_keys: {} });
    }
    return jsonRes({});
  });
  const { html, render } = await import('../static/js/ui/preact.js');
  const { AppContext } = await import('../static/js/ui/components.js');
  const { primeStatus } = await import('../static/js/ui/system-status.js');
  const { SettingsPage } = await import('../static/js/views/settings.js');

  primeStatus('wrapper', { ready: true, logged_in: true, regions: ['jp'] });
  primeStatus('accounts', { accounts: [{ id: 'jp', region: 'jp', state: 'active', enabled: true }] });
  primeStatus('system', {});
  primeStatus('health', { status: 'ok' });
  const el = doc.createElement('div');
  doc.body.appendChild(el);
  unmount = () => { render(null, el); el.remove(); };
  const app = { navigate() {}, toast() {}, announce() {}, conn: { state: 'live' }, counts: {}, simulate: false };
  render(html`<${AppContext.Provider} value=${app}><${SettingsPage} route=${{ page: 'settings', params: { section: 'account' } }} /></${AppContext.Provider}>`, el);
  await tick(20);

  const inputOf = (key) => el.querySelector(`[data-key="${key}"] input`);
  const saveBtn = () => el.querySelectorAll('button').find((b) => b.textContent.trim() === 'Save');

  // 1. Edit RPS to 12, then disable wrapper.enabled and Save: only enabled=false is sent.
  const rps = inputOf('wrapper.max_requests_per_second');
  rps.value = '12';
  rps.fire('input');
  await tick(5);
  const en = inputOf('wrapper.enabled');
  en.checked = false;
  en.fire('change');
  await tick(5);
  saveBtn().click();
  await tick(20);
  assert.deepEqual(puts, [{ wrapper: { enabled: false } }]);

  // 2. Re-enable wrapper.enabled and switch to a new backend: stale RPS 12 must not resurrect.
  en.checked = true;
  en.fire('change');
  await tick(5);
  const addr = inputOf('wrapper.address');
  addr.value = 'https://b.example';
  addr.fire('input');
  await tick(5);
  saveBtn().click();
  await tick(20);
  assert.deepEqual(puts[1], { wrapper: { enabled: true, address: 'https://b.example' } });
});

test('AccountPanel and SyncAccountLines support Set default and per-account library_sync toggles', async (t) => {
  const prev = {
    window: globalThis.window, document: globalThis.document, HTMLElement: globalThis.HTMLElement,
    getComputedStyle: globalThis.getComputedStyle, requestAnimationFrame: globalThis.requestAnimationFrame,
    cancelAnimationFrame: globalThis.cancelAnimationFrame, CSS: globalThis.CSS, ResizeObserver: globalThis.ResizeObserver,
  };
  const { installMiniDom, tick, jsonRes } = await import('./fixtures/mini-dom.mjs');
  const { doc } = installMiniDom();
  let unmount = () => {};
  t.after(() => { unmount(); Object.assign(globalThis, prev); });

  const multiAccounts = [
    { id: 'acc-jp', name: 'jp@example.com', region: 'jp', default: true, enabled: true, library_sync: false, state: 'active' },
    { id: 'acc-us', name: 'us@example.com', region: 'us', default: false, enabled: true, library_sync: false, state: 'active' },
  ];
  const patches = [];
  t.mock.method(globalThis, 'fetch', async (url, init = {}) => {
    const u = String(url);
    if (init.method === 'PATCH' && u.includes('/api/v1/accounts/')) {
      patches.push({ url: u, body: JSON.parse(init.body) });
      return jsonRes({ ok: true });
    }
    if (u.endsWith('/subscription')) return jsonRes({ state: 'unknown' });
    if (u.endsWith('/wrapper/status')) return jsonRes({ ready: true, logged_in: true, login_supported: true, regions: ['jp', 'us'] });
    if (u.endsWith('/accounts')) return jsonRes({ accounts: multiAccounts });
    return jsonRes({ accounts: [] });
  });

  const { html, render } = await import('../static/js/ui/preact.js');
  const { AppContext } = await import('../static/js/ui/components.js');
  const { primeStatus } = await import('../static/js/ui/system-status.js');
  const { SectionBody } = await import('../static/js/views/settings-section.js');
  const { FIELDS } = await import('../static/js/lib/settings.js');

  primeStatus('wrapper', { ready: true, logged_in: true, login_supported: true, regions: ['jp', 'us'] });
  primeStatus('accounts', { accounts: multiAccounts });

  const base = Object.fromEntries(FIELDS.map((f) => [f.key, Array.isArray(f.defaultValue) ? [...f.defaultValue] : f.defaultValue]));
  const form = { valueOf: (k) => base[k], dirtyKeys: [], errors: {}, warnings: {}, lockedKeys: {}, setValue() {}, revert() {}, showKeys: false };
  const st = {
    wrapper: { data: { ready: true, logged_in: true, login_supported: true, regions: ['jp', 'us'] } },
    accounts: { data: { accounts: multiAccounts } },
    librarySync: {
      data: {
        enabled: true,
        interval_minutes: 15,
        accounts: [
          { account_id: 'acc-jp', name: 'jp@example.com', region: 'jp', enabled: false },
          { account_id: 'acc-us', name: 'us@example.com', region: 'us', enabled: true, anchor_size: 42 },
        ],
      },
    },
    system: { data: {} },
  };
  const el = doc.createElement('div');
  doc.body.appendChild(el);
  unmount = () => { render(null, el); el.remove(); };
  const app = { navigate() {}, toast() {}, announce() {}, conn: { state: 'live' } };

  // 1. Settings -> Library sync renders interactive per-account switches.
  render(html`<${AppContext.Provider} value=${app}>
    <${SectionBody} section=${{ id: 'library_sync' }} cfg=${{ loaded: true, base, persisted: true, lockedKeys: {} }} form=${form} dirty=${false} st=${st} now=${1000} offline=${false} />
  </${AppContext.Provider}>`, el);
  await tick(10);
  const jpSwitch = el.querySelector('li[data-account="acc-jp"] input[role="switch"]');
  assert.ok(jpSwitch, 'Library sync renders interactive switch per account');
  assert.equal(jpSwitch.checked, false);
  jpSwitch.checked = true;
  jpSwitch.fire('change');
  await tick(10);
  assert.deepEqual(patches[0], { url: 'http://localhost/api/v1/accounts/acc-jp', body: { library_sync: true } });

  // 2. Settings -> Account shows Set default on non-default account and per-account Auto-download toggle.
  render(html`<${AppContext.Provider} value=${app}>
    <${SectionBody} section=${{ id: 'account' }} cfg=${{ loaded: true, base, persisted: true, lockedKeys: {} }} form=${form} dirty=${false} st=${st} now=${1000} offline=${false} />
  </${AppContext.Provider}>`, el);
  await tick(10);
  assert.equal(el.querySelectorAll('.account-set-default').length, 1, 'only non-default account shows Set default');
  el.querySelector('li[data-account="acc-us"] .account-set-default').click();
  await tick(10);
  assert.deepEqual(patches[1], { url: 'http://localhost/api/v1/accounts/acc-us', body: { position: 0 } });

  const accSyncBtn = el.querySelector('li[data-account="acc-us"] .account-sync-toggle');
  assert.equal(accSyncBtn.getAttribute('aria-pressed'), 'false');
  accSyncBtn.click();
  await tick(10);
  assert.deepEqual(patches[2], { url: 'http://localhost/api/v1/accounts/acc-us', body: { library_sync: true } });
});

test('MusicVideoPanel suppresses spurious Reset when Max resolution is clamped without 4K key', async (t) => {
  const prev = {
    window: globalThis.window, document: globalThis.document, HTMLElement: globalThis.HTMLElement,
    getComputedStyle: globalThis.getComputedStyle, requestAnimationFrame: globalThis.requestAnimationFrame,
    cancelAnimationFrame: globalThis.cancelAnimationFrame, CSS: globalThis.CSS, ResizeObserver: globalThis.ResizeObserver,
  };
  const { installMiniDom, tick, jsonRes } = await import('./fixtures/mini-dom.mjs');
  const { doc } = installMiniDom();
  let unmount = () => {};
  t.after(() => { unmount(); Object.assign(globalThis, prev); });

  t.mock.method(globalThis, 'fetch', async () => jsonRes({
    max_credentials: 10,
    credentials: [],
    capabilities: { has_enabled: false, can_4k: false, enabled_count: 0, total_count: 0 },
  }));

  const { html, render } = await import('../static/js/ui/preact.js');
  const { AppContext } = await import('../static/js/ui/components.js');
  const { SectionBody } = await import('../static/js/views/settings-section.js');
  const { FIELDS } = await import('../static/js/lib/settings.js');

  const base = Object.fromEntries(FIELDS.map((f) => [f.key, Array.isArray(f.defaultValue) ? [...f.defaultValue] : f.defaultValue]));
  const st = {
    wrapper: { data: { ready: true, logged_in: true } },
    accounts: { data: { accounts: [{ id: 'jp', state: 'active', enabled: true }] } },
    system: { data: {} },
  };
  const el = doc.createElement('div');
  doc.body.appendChild(el);
  unmount = () => { render(null, el); el.remove(); };
  const app = { navigate() {}, toast() {}, announce() {}, conn: { state: 'live' } };

  const sets = [];
  const draw = (savedQuality) => {
    const vals = { ...base, 'download.music_video_quality': savedQuality };
    const form = { valueOf: (k) => vals[k], dirtyKeys: [], errors: {}, warnings: {}, lockedKeys: {}, setValue: (k, v) => sets.push([k, v]), revert() {}, showKeys: false };
    render(html`<${AppContext.Provider} value=${app}>
      <${SectionBody} section=${{ id: 'music_video' }} cfg=${{ loaded: true, base: vals, persisted: true, lockedKeys: {} }} form=${form} dirty=${false} st=${st} now=${1000} offline=${false} />
    </${AppContext.Provider}>`, el);
  };

  draw('2160p');
  await tick(15);
  const mvField = el.querySelector('.field[data-key="download.music_video_quality"]');
  assert.equal(mvField.querySelector('select').value, '1080p');
  assert.equal(mvField.querySelector('.field-reset'), null, 'clamped default 2160p must not render dead Reset button');

  draw('720p');
  await tick(15);
  const resetBtn = el.querySelector('.field[data-key="download.music_video_quality"] .field-reset');
  assert.ok(resetBtn, 'non-default 720p must still offer Reset');
  resetBtn.click();
  assert.deepEqual(sets, [['download.music_video_quality', '1080p']]);
});

test('Account settings shows wrapper.enabled off when URL is blank, styles TokenEditor selects, and avoids spellcheck="false"', async (t) => {
  const prev = {
    window: globalThis.window, document: globalThis.document, HTMLElement: globalThis.HTMLElement,
    getComputedStyle: globalThis.getComputedStyle, requestAnimationFrame: globalThis.requestAnimationFrame,
    cancelAnimationFrame: globalThis.cancelAnimationFrame, CSS: globalThis.CSS, ResizeObserver: globalThis.ResizeObserver,
  };
  const { installMiniDom, tick, jsonRes } = await import('./fixtures/mini-dom.mjs');
  const { doc } = installMiniDom();
  let unmount = () => {};
  t.after(() => { unmount(); Object.assign(globalThis, prev); });

  t.mock.method(globalThis, 'fetch', async () => jsonRes({ state: 'unknown' }));

  const { html, render } = await import('../static/js/ui/preact.js');
  const { AppContext } = await import('../static/js/ui/components.js');
  const { primeStatus } = await import('../static/js/ui/system-status.js');
  const { SectionBody } = await import('../static/js/views/settings-section.js');
  const { FIELDS } = await import('../static/js/lib/settings.js');
  const { readdirSync, readFileSync, statSync } = await import('node:fs');
  const { join } = await import('node:path');
  const { fileURLToPath } = await import('node:url');

  const multiAccounts = [
    { id: 'acc-jp', name: 'jp@example.com', region: 'jp', default: true, enabled: true, state: 'active' },
    { id: 'acc-us', name: 'us@example.com', region: 'us', default: false, enabled: true, state: 'active' },
  ];
  primeStatus('wrapper', { ready: true, logged_in: true, login_supported: true, regions: ['jp', 'us'] });
  primeStatus('accounts', { accounts: multiAccounts });

  const base = Object.fromEntries(FIELDS.map((f) => [f.key, Array.isArray(f.defaultValue) ? [...f.defaultValue] : f.defaultValue]));
  base['catalog.language'] = 'zh-CN';
  base['wrapper.enabled'] = true;
  base['wrapper.address'] = '';
  const form = { valueOf: (k) => base[k], dirtyKeys: [], errors: {}, warnings: {}, lockedKeys: {}, setValue() {}, revert() {}, showKeys: false };
  const st = {
    wrapper: { data: { ready: true, logged_in: true, login_supported: true, regions: ['jp', 'us'] } },
    accounts: { data: { accounts: multiAccounts } },
    system: { data: {} },
  };
  const el = doc.createElement('div');
  doc.body.appendChild(el);
  unmount = () => { render(null, el); el.remove(); };
  render(html`<${AppContext.Provider} value=${{ navigate() {}, toast() {}, announce() {}, conn: { state: 'live' } }}>
    <${SectionBody} section=${{ id: 'account' }} cfg=${{ loaded: true, base, persisted: true, lockedKeys: {} }} form=${form} dirty=${false} st=${st} now=${1000} offline=${false} />
  </${AppContext.Provider}>`, el);
  await tick(10);

  const langField = el.querySelector('.field[data-key="catalog.language"]');
  assert.equal(langField.querySelector('select').value, 'zh-Hans_CN');
  assert.equal(langField.querySelector('.field-custom'), null, 'zh-CN must not fall into Custom input');

  const wrapperSwitch = el.querySelector('.field[data-key="wrapper.enabled"] input[role="switch"]');
  assert.equal(wrapperSwitch.checked, false, 'wrapper.enabled must render off while wrapper.address is blank');
  assert.equal(el.querySelector('.field[data-key="wrapper.enabled"]').getAttribute('data-disabled'), '');

  assert.equal(el.querySelector('#token-account').className, 'select');
  assert.equal(el.querySelector('#token-mode').className, 'select');

  // Guard every JS file under apps/console/static/js against Preact string spellcheck="false" coercion.
  const jsRoot = fileURLToPath(new URL('../static/js', import.meta.url));
  const bad = [];
  const walkJs = (dir) => {
    for (const name of readdirSync(dir)) {
      const full = join(dir, name);
      if (statSync(full).isDirectory()) walkJs(full);
      else if (name.endsWith('.js') && /spellcheck="false"/.test(readFileSync(full, 'utf8'))) bad.push(full);
    }
  };
  walkJs(jsRoot);
  assert.deepEqual(bad, []);
});
