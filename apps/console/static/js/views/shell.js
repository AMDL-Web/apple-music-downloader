// Shell chrome: primary navigation (sidebar and tab bar),
// the New download entry point, the connection indicator, the simulate tag,
// the theme control and the page banners.

import { html } from '../ui/preact.js';
import { useStatus } from '../ui/system-status.js';
import { buildHash, queueHash, settingsHash } from '../lib/route.js';
import { connectionView } from '../lib/status.js';
import { clockTime, count } from '../lib/format.js';
import { Icon, Button, Notice } from '../ui/components.js';
import { WasmConsoleBanner } from '../ui/wasm-console.js';
import { useClock } from '../ui/hooks.js';
import { THEMES } from '../lib/prefs.js';

export const NAV = [
  { page: 'overview', label: 'Overview', icon: 'grid', key: 'o' },
  { page: 'queue', label: 'Activity', icon: 'activity', key: 'q' },
  { page: 'library', label: 'Library', icon: 'disc', key: 'b' },
  // g y opened System, which Settings now holds.
  { page: 'settings', label: 'Settings', icon: 'settings', key: ',', alias: 'y' },
  // Seldom opened: a quieter item at the foot of the sidebar; on a phone, the last tab.
  { page: 'logs', label: 'Logs', icon: 'file-text', key: 'l', secondary: true },
];

/** The primary action: its own button above the nav, `n` or `g n`. */
export const NEW_DOWNLOAD = { page: 'new', label: 'New download', icon: 'plus', key: 'n' };

function HookProgress() {
  const { hooks } = useStatus(['hooks']);
  const runs = hooks?.data?.active_runs;
  if (!runs?.length) return null;
  const { hook, job_id, current, total, message } = runs[0];
  const title = runs.length > 1 ? `${runs.length} hooks running` : hook;
  const subtitle = [total > 0 && `${current}/${total}`, runs.length > 1 && hook, message].filter(Boolean).join(' · ');
  return html`<a class="nav-item hook-progress" href=${job_id ? buildHash('queue', {}, job_id) : settingsHash('hooks')} title=${subtitle}>
    <${Icon} name="activity" size="nav" />
    <span class="nav-label"><strong>${title}</strong><small>${subtitle || 'Running'}</small></span>
  </a>`;
}

export function Sidebar({ route, counts, library }) {
  const active = counts ? counts.queued + counts.running : 0;
  const navLink = (n) => html`<li key=${n.page}>
    <a class="nav-item" href=${n.page === 'queue' ? queueHash() : buildHash(n.page)} aria-current=${route.page === n.page ? 'page' : undefined} title=${n.label}>
      <${Icon} name=${n.icon} size="nav" />
      <span class="nav-label">${n.label}</span>
      ${n.page === 'queue' && active > 0 ? html`<span class="nav-badge" aria-label=${`${active} active`}>${count(active)}</span>` : null}
    </a>
  </li>`;
  return html`<nav class="sidebar" aria-label="Primary">
    <div class="brand">
      <span class="brand-mark" aria-hidden="true"><${Icon} name="music" /></span>
      <span class="brand-text">
        <span class="brand-name">AMDL</span>
      </span>
    </div>
    <a
      class="btn btn-primary sidebar-new"
      href=${buildHash('new')}
      aria-current=${route.page === 'new' ? 'page' : undefined}
      aria-label=${NEW_DOWNLOAD.label}
      aria-keyshortcuts="n"
      title=${`${NEW_DOWNLOAD.label} (n)`}
    >
      <${Icon} name="plus" />
      <span class="sidebar-new-label">${NEW_DOWNLOAD.label}</span>
    </a>
    <ul class="nav">
      ${NAV.filter((n) => !n.secondary && (n.page !== 'library' || library)).map(navLink)}
    </ul>
    <${HookProgress} />
    <ul class="nav-secondary">
      ${NAV.filter((n) => n.secondary).map(navLink)}
    </ul>
  </nav>`;
}

const navItem = (page) => NAV.find((n) => n.page === page);

/**
 * The phone tab bar: equal tabs, Overview, Activity, New download
 * (primary), Library while `library` (an account's Apple library is on)
 * and Settings. Logs is reached from the Settings list. Each tab is current
 * only on its own page.
 */
export function TabBar({ route, library }) {
  const current = (page) => (route.page === page ? 'page' : undefined);
  const tab = (n) => html`<a key=${n.page} class="tab" data-page=${n.page} href=${n.page === 'queue' ? queueHash() : buildHash(n.page)} aria-current=${current(n.page)}>
    <${Icon} name=${n.icon} size="nav" />
    <span class="tab-label">${n.label}</span>
  </a>`;
  return html`<nav class="tabbar" aria-label="Primary">
    ${tab(navItem('overview'))}
    ${tab(navItem('queue'))}
    <a class="tab tab-new" data-page="new" href=${buildHash('new')} aria-current=${current('new')} aria-label=${NEW_DOWNLOAD.label} title=${NEW_DOWNLOAD.label}>
      <span class="tab-new-mark"><${Icon} name="plus" size="nav" /></span>
    </a>
    ${library ? tab(navItem('library')) : null}
    ${tab(navItem('settings'))}
  </nav>`;
}

/**
 * The live-update stream: a dot alone while it is connected (its words are
 * for screen readers and the title), words only when something is wrong:
 * "Reconnecting in 3 s", or "Offline" with Retry.
 */
export function ConnectionIndicator({ conn, onRetry }) {
  const waiting = conn.state === 'reconnecting' || conn.state === 'offline';
  const now = useClock(waiting ? 1000 : 0);
  const view = connectionView(conn.state);
  const secs = waiting && conn.retryAt ? Math.max(0, Math.ceil((conn.retryAt - now) / 1000)) : null;
  // The number is the wait before the next attempt, so it says so.
  const label = conn.state === 'reconnecting' && secs ? `Reconnecting in ${secs} s` : view.label;
  return html`<span class="conn" data-role=${view.role} data-state=${conn.state} title=${conn.state === 'live' ? 'Live updates on' : `Live updates: ${label}`}>
    <span class="conn-label">${label}</span>
    <span class="conn-dot" aria-hidden="true"></span>
    ${conn.state === 'offline' && onRetry ? html`<${Button} size="sm" variant="ghost" onClick=${onRetry}>Retry</${Button}>` : null}
  </span>`;
}

/**
 * Simulate mode is a standing setting, not a problem: a small neutral tag in
 * the top bar instead of a banner on every page.
 */
export function SimulateTag() {
  const text = 'Transfers and decryption are simulated; no files are written.';
  return html`<span class="sim-tag" title=${text}>
    Simulate<span class="sr-only">: ${text}</span>
  </span>`;
}

const THEME_OPTIONS = [
  { value: 'system', label: 'System theme', icon: 'monitor' },
  { value: 'light', label: 'Light theme', icon: 'sun' },
  { value: 'dark', label: 'Dark theme', icon: 'moon' },
];

/**
 * One button that cycles System, Light and Dark: the theme is set once, so it
 * gets one icon, not a three-way control (the palette has all three).
 */
export function ThemeControl({ theme, setTheme }) {
  const i = THEMES.indexOf(theme);
  const current = THEME_OPTIONS[i < 0 ? 0 : i];
  const nextIndex = (Math.max(0, i) + 1) % THEMES.length;
  const label = `${current.label}; switch to ${THEME_OPTIONS[nextIndex].label.toLowerCase()}`;
  return html`<div class="theme">
    <button type="button" class="btn btn-ghost btn-icon theme-cycle" aria-label=${label} title=${label} onClick=${() => setTheme(THEMES[nextIndex])}>
      <${Icon} name=${current.icon} />
    </button>
  </div>`;
}

export function Banners({ conn, onRetry, wasm }) {
  const down = conn.state === 'reconnecting' || conn.state === 'offline';
  const now = useClock(down ? 1000 : 0);
  const downFor = down && conn.downSince ? now - conn.downSince : 0;
  return html`<div class="banners">
    ${conn.state === 'offline'
      ? html`<${Notice}
          role="danger"
          icon="circle-x"
          action=${html`<${Button} size="sm" icon="rotate" onClick=${onRetry}>Retry now</${Button}>`}
        >Disconnected${conn.downSince ? ` since ${clockTime(new Date(conn.downSince), false)}` : ''}. The numbers shown may be stale.</${Notice}>`
      : downFor >= 10000
        ? html`<${Notice} role="warning" icon="triangle-alert">Live updates interrupted. Reconnecting…</${Notice}>`
        : null}
    <${WasmConsoleBanner} wasm=${wasm} />
  </div>`;
}
