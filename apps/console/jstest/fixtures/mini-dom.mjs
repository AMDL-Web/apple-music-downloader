// Minimal in-memory DOM shim for Preact 10 view tests in Node.js.
// Defines custom util.inspect on nodes so assertion failures never expand circular DOM trees.

const nextImmediate = () => new Promise((r) => setImmediate(r));
const nextMacro = () => new Promise((r) => globalThis.setTimeout(r, 0));

/**
 * Drain pending rAF callbacks, Preact useEffect macrotasks, and resolved
 * microtasks across sequential event-loop turns instead of a single wall-clock
 * sleep, so coarse OS timer ticks (e.g. Windows 15.6 ms) and CPU load cannot
 * overtake chained effects.
 */
export async function flush(turns = 4) {
  for (let i = 0; i < turns; i++) {
    await nextImmediate();
    await nextMacro();
    await nextImmediate();
  }
}

export async function tick(ms = 20) {
  const turns = ms >= 20 ? 4 : ms >= 10 ? 3 : 2;
  await flush(turns);
}

/**
 * Poll `cond()` across event-loop turns until it returns a truthy value or
 * `timeoutMs` elapses.
 */
export async function waitFor(cond, { timeoutMs = 2000, label = '' } = {}) {
  const deadline = Date.now() + timeoutMs;
  let lastErr = null;
  while (true) {
    try {
      const val = cond();
      if (val) return val;
      lastErr = null;
    } catch (err) {
      lastErr = err;
    }
    if (Date.now() >= deadline) {
      if (lastErr) throw lastErr;
      throw new Error(`waitFor timed out after ${timeoutMs}ms${label ? ` (${label})` : ''}`);
    }
    await flush(1);
  }
}

export const jsonRes = (body, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });

export function installMiniDom() {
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
      return this.dispatchEvent({ type, bubbles: true, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this._stop = true; }, ...extra });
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
  let rafSeq = 0;
  const rafPending = new Map();
  const requestAnimationFrame = (cb) => {
    const id = ++rafSeq;
    const handle = setImmediate(() => {
      rafPending.delete(id);
      cb(Date.now());
    });
    rafPending.set(id, handle);
    return id;
  };
  const cancelAnimationFrame = (id) => {
    const handle = rafPending.get(id);
    if (handle !== undefined) {
      rafPending.delete(id);
      clearImmediate(handle);
    }
  };
  const win = {
    document: doc, location: { href: 'http://localhost/console/', hash: '' },
    matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    addEventListener(t, fn) { const l = winEv.get(t) || []; if (!l.includes(fn)) l.push(fn); winEv.set(t, l); },
    removeEventListener(t, fn) { const l = winEv.get(t); if (l) { const i = l.indexOf(fn); if (i >= 0) l.splice(i, 1); } },
    scrollTo() {}, setTimeout, clearTimeout, requestAnimationFrame, cancelAnimationFrame,
  };
  globalThis.window = win; globalThis.document = doc; globalThis.HTMLElement = El;
  globalThis.getComputedStyle = () => ({ transform: 'none', backgroundColor: 'rgb(255, 255, 255)' });
  globalThis.requestAnimationFrame = requestAnimationFrame; globalThis.cancelAnimationFrame = cancelAnimationFrame;
  globalThis.CSS = { escape: (s) => String(s).replace(/([^a-zA-Z0-9_-])/g, '\\$1') };
  globalThis.ResizeObserver = class { observe() {} disconnect() {} };
  return { doc, win };
}
