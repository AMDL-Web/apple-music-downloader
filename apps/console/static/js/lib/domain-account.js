// Account's view for lib/domains.js: the session service and the storefronts
// its account serves, or what a wrapper amdl runs does instead of serving. Pure.

import { summarizeError } from './health.js';
import { wrapperUnreachable, unreachableLine, remoteErrorView } from './settings-account.js';
import { frame } from './domain-frame.js';

const remoteView = (v, role, icon, label, note, detail, summary, viz) => ({
  ...v, role, tag: { icon, role, label }, figure: { value: 'Remote backend', word: true },
  viz, note: { text: note, role }, detail, summary: { text: summary, role },
});

// Account: the native Apple Music engine and the storefronts its accounts serve.
export function account(s, ctx) {
  const w = s.wrapper;
  const sys = s.system && s.system.data;
  const storefront = sys && typeof sys.default_storefront === 'string' ? sys.default_storefront.toLowerCase() : '';
  const err = w && w.error ? w.error : null;
  const unauthorized = Boolean(err && err.code === 'wrapper_unauthorized');
  const down = err ? wrapperUnreachable(err) : null;
  const httpErr = Boolean(err && err.status > 0 && err.status !== 404);
  const d = w && !down && !unauthorized && !httpErr && w.data ? w.data : null;
  const regions = d && Array.isArray(d.regions) ? d.regions.filter((r) => typeof r === 'string' && r).map((r) => r.toLowerCase()) : [];
  const one = regions.length === 1;
  const chips = { kind: 'chips', items: one ? [] : regions.map((r) => ({ label: r.toUpperCase() })) };
  const served = one ? { value: regions[0].toUpperCase(), unit: 'storefront' } : regions.length ? { value: String(regions.length), unit: 'storefronts' } : null;
  if (ctx.simulate && w) {
    return { ...frame('account', { data: {}, okAt: 0 }, ctx), asOf: 0, tag: { icon: 'circle-minus', role: 'neutral', label: 'Not used in simulate' }, figure: served || { value: 'Simulate', word: true }, viz: chips, summary: { text: 'Not used in simulate' } };
  }
  if (unauthorized) {
    const e = remoteErrorView(err.message || 'wrapper_unauthorized');
    return remoteView({ ...frame('account', { data: {}, okAt: 0 }, ctx), asOf: 0 }, 'danger', 'circle-x', 'Remote unavailable', e.note, e.detail, `Remote unavailable · ${e.detail}`, chips);
  }
  if (down) {
    return {
      ...frame('account', { data: {}, okAt: 0 }, ctx),
      asOf: 0,
      role: 'danger',
      tag: { icon: 'circle-x', role: 'danger', label: 'Unreachable' },
      figure: { value: 'No answer', word: true },
      note: { text: summarizeError(down.detail) || unreachableLine(down), title: down.detail },
      detail: summarizeError(down.detail) || '',
      summary: { text: 'Apple Music engine unreachable', role: 'danger' },
    };
  }
  if (httpErr) return frame('account', { error: err }, ctx);
  const v = frame('account', w, ctx);
  if (v.state !== 'ok') return v;
  const remote = d.remote && typeof d.remote === 'object' ? d.remote : null;
  const remoteActive = Boolean(remote && remote.active);
  const remoteErr = remoteActive && !remote.ready && typeof remote.error === 'string' ? remote.error.trim() : '';
  const ready = Boolean(d.ready && d.logged_in === true);
  if (!ready) {
    if (remoteActive && remoteErr) {
      const e = remoteErrorView(remoteErr);
      return remoteView(v, 'danger', 'circle-x', 'Remote unavailable', e.note, e.detail, `Remote unavailable · ${e.detail}`, chips);
    }
    if (remoteActive && !remote.ready) {
      return remoteView(v, 'warning', 'triangle-alert', 'Remote not ready', 'Remote decryption backend is reachable but not ready.', 'reachable but not ready', 'Remote not ready', chips);
    }
    if (remoteActive && remote.ready && regions.length === 0) {
      return remoteView(v, 'warning', 'triangle-alert', 'No regions', 'Remote decryption backend reported no active regions.', 'no active regions', 'Remote backend has no active regions', chips);
    }
    return {
      ...v,
      role: 'warning',
      tag: { icon: 'triangle-alert', role: 'warning', label: 'Not logged in' },
      figure: { value: 'No account', word: true },
      viz: chips,
      summary: { text: 'Not logged in', role: 'warning' },
    };
  }
  const unserved = storefront && regions.length > 0 && !regions.includes(storefront);
  const remoteWarn = remoteActive && remoteErr ? remoteErrorView(remoteErr) : null;
  const note = remoteWarn
    ? { text: remoteWarn.note, role: 'warning' }
    : unserved ? { text: `Default storefront ${storefront.toUpperCase()} isn't served by this account`, role: 'warning' } : null;
  const detail = remoteWarn ? remoteWarn.detail : unserved ? note.text : '';
  return {
    ...v,
    role: note ? 'warning' : null,
    tag: { icon: 'circle-check', role: 'success', label: 'Ready' },
    figure: served || { value: 'Signed in', word: true },
    viz: chips,
    note,
    detail,
    summary: { text: regions.length ? `Ready · ${regions.map((r) => r.toUpperCase()).join(' · ')}` : 'Ready', role: note ? 'warning' : undefined },
  };
}
