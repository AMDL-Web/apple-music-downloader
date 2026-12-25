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
