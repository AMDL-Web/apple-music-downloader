// The motion of ui/sortable.js: where rows are drawn and laid out, the
// FLIP slide of rows and list boxes, and the lifted copy of a row.

// The rows' slide and the drop glide; --ease-out in tokens.css.
export const MOVE_MS = 180;
export const EASE = 'cubic-bezier(0.2, 0, 0, 1)';

export const reducedMotion = () => window.matchMedia('(prefers-reduced-motion: reduce)').matches;

export function translateY(el) {
  const t = getComputedStyle(el).transform;
  return t && t !== 'none' ? new DOMMatrixReadOnly(t).m42 : 0;
}

// A row keeps its key when it stops being sortable (a queued job that starts):
// data-sort-flip on the other rows uses the same ids.
const flipKey = (el) => (el.dataset.sortId != null ? el.dataset.sortId : el.dataset.sortFlip);

const flipEls = (c) => Array.from(c.querySelectorAll('[data-sort-id], [data-sort-flip]'));

const VIEWPORT_MARGIN_PX = 200;

function inViewport(top, bottom) {
  const vh = typeof window !== 'undefined' && window.innerHeight > 0 ? window.innerHeight : 0;
  if (!vh) return true;
  return bottom >= -VIEWPORT_MARGIN_PX && top <= vh + VIEWPORT_MARGIN_PX;
}

// Where each moving element is drawn now, relative to the container.
export function snapshot(c) {
  if (!c || reducedMotion()) return null;
  const top = c.getBoundingClientRect().top;
  const map = new Map();
  for (const el of flipEls(c)) {
    const r = el.getBoundingClientRect();
    map.set(flipKey(el), { top: r.top - top, visible: inViewport(r.top, r.bottom) });
  }
  // A box as drawn: its rect under its ::before's transform, which may be mid-way.
  for (const el of c.querySelectorAll('[data-sort-box]')) {
    const r = el.getBoundingClientRect();
    const t = getComputedStyle(el, '::before').transform;
    const m = t && t !== 'none' ? new DOMMatrixReadOnly(t) : null;
    map.set(`b:${el.dataset.sortBox}`, { top: r.top + (m ? m.m42 : 0) - top, height: r.height * (m ? m.m22 : 1) });
  }
  return map;
}

// Sets a box's ::before transform (CSS reads --sort-y, --sort-scale, --sort-dur).
function boxTo(el, y, scale, ms) {
  el.style.setProperty('--sort-dur', `${ms}ms`);
  el.style.setProperty('--sort-y', `${y}px`);
  el.style.setProperty('--sort-scale', String(scale));
}

// Layout positions (transforms taken out) of rows and lists, relative to the container.
export function measure(c) {
  const top = c.getBoundingClientRect().top;
  const rows = Array.from(c.querySelectorAll('[data-sort-id]')).map((el) => {
    const r = el.getBoundingClientRect();
    const list = el.closest('[data-sort-list]');
    return { id: el.dataset.sortId, list: list && list.dataset.sortList, top: r.top - translateY(el) - top, height: r.height };
  });
  // The container may be the one list itself.
  const lists = c.matches('[data-sort-list]') ? [c] : Array.from(c.querySelectorAll('[data-sort-list]'));
  const blocks = lists.map((el) => {
    const r = el.getBoundingClientRect();
    return { id: el.dataset.sortList, top: r.top - top, bottom: r.bottom - top };
  });
  return { rows, blocks };
}

// What a copied ancestor keeps: its classes, attributes and custom
// properties, so the row's rules and variables still apply, but no box of its own.
const BARE = { display: 'block', position: 'static', margin: '0', padding: '0', border: '0', width: '100%', height: '100%', minHeight: '0', maxWidth: 'none', background: 'none', boxShadow: 'none', overflow: 'visible', transform: 'none' };

/**
 * A copy of row `el` (drawn at `r`), fixed on <body>, not focusable and
 * hidden from assistive tech. With `scope` (a selector), the row's ancestors
 * up to the nearest one matching it are copied around it without their
 * content or boxes, so rules written for the row in its page still draw it.
 */
export function makeGhost(el, r, scope) {
  const ghost = document.createElement('div');
  ghost.className = 'sortable-ghost';
  ghost.setAttribute('aria-hidden', 'true');
  const clone = el.cloneNode(true);
  for (const n of [clone, ...clone.querySelectorAll('[id], [tabindex], [data-sort-id]')]) {
    n.removeAttribute('id');
    n.removeAttribute('tabindex');
    n.removeAttribute('data-sort-id');
  }
  clone.inert = true;
  Object.assign(clone.style, { width: '100%', height: '100%', margin: '0' });
  Object.assign(ghost.style, {
    position: 'fixed',
    left: `${r.left}px`,
    top: `${r.top}px`,
    width: `${r.width}px`,
    height: `${r.height}px`,
    margin: '0',
    zIndex: '200',
    pointerEvents: 'none',
  });
  let inner = clone;
  const top = scope ? el.parentElement && el.parentElement.closest(scope) : null;
  for (let n = el.parentElement; top && n && n !== top.parentElement; n = n.parentElement) {
    const shell = n.cloneNode(false);
    shell.removeAttribute('id');
    shell.removeAttribute('aria-label');
    shell.removeAttribute('data-sort-list');
    Object.assign(shell.style, BARE);
    shell.appendChild(inner);
    inner = shell;
  }
  ghost.appendChild(inner);
  document.body.appendChild(ghost);
  return ghost;
}

/** Slides each moving element of `c` from where `snap` saw it (FLIP), and its boxes. */
export function playFlip(c, snap) {
  const top = c.getBoundingClientRect().top;
  const els = flipEls(c);
  for (const el of els) {
    el.style.transition = 'none';
    el.style.transform = '';
  }
  const moved = new Set();
  let slot = null;
  for (const el of els) {
    // The slot is empty space: it appears where it lands, and its own
    // CSS animation (restarted below) fades it in as the rows clear it.
    if (el.hasAttribute('data-sort-slot')) {
      slot = el;
      continue;
    }
    const first = snap.get(flipKey(el));
    if (first == null) continue;
    const r = el.getBoundingClientRect();
    if (!first.visible && !inViewport(r.top, r.bottom)) continue;
    const dy = first.top - (r.top - top);
    if (Math.abs(dy) < 0.5) continue;
    el.style.transform = `translateY(${dy}px)`;
    moved.add(el);
  }
  // A list's box grows or shrinks with its rows instead of jumping.
  const boxes = [];
  for (const el of c.querySelectorAll('[data-sort-box]')) {
    const first = snap.get(`b:${el.dataset.sortBox}`);
    if (!first) continue;
    const r = el.getBoundingClientRect();
    if (r.height < 1) continue;
    const dy = first.top - (r.top - top);
    const scale = first.height / r.height;
    boxTo(el, dy, scale, 0);
    if (Math.abs(dy) >= 0.5 || Math.abs(first.height - r.height) >= 0.5) boxes.push(el);
  }
  void c.offsetHeight;
  for (const el of els) el.style.transition = moved.has(el) ? `transform ${MOVE_MS}ms ${EASE}` : '';
  for (const el of moved) el.style.transform = '';
  for (const el of boxes) boxTo(el, 0, 1, MOVE_MS);
  if (slot && slot.getAnimations) {
    for (const a of slot.getAnimations({ subtree: true })) {
      a.cancel();
      a.play();
    }
  }
}

/** Ends every slide in `c` at once: no transforms, boxes at rest. */
export function resetFlip(c) {
  for (const el of flipEls(c)) {
    el.style.transition = 'none';
    el.style.transform = '';
  }
  for (const el of c.querySelectorAll('[data-sort-box]')) boxTo(el, 0, 1, 0);
  void c.offsetHeight;
  for (const el of flipEls(c)) el.style.transition = '';
}
