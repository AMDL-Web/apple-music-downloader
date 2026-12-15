import { html, useState } from '../ui/preact.js';
import { Button, Icon } from '../ui/components.js';

const PRESET_TITLES = {
  dns: 'System DNS',
  current: 'Original',
  single: 'Single edge',
  subnet: 'Same subnet',
  latency: 'Low latency',
  balanced: 'Mixed',
  fast: 'Chart picks',
  stable: 'Cold picks',
};

const PROVIDER_LABELS = {
  apple: 'Apple',
  isp_cache: 'Apple Cache',
  akamai: 'Akamai',
  alibaba: 'Alibaba CDN',
  kingsoft: 'Kingsoft CDN',
};

function parseIPv4Octets(s) {
  const parts = s.split('.');
  if (parts.length !== 4) return null;
  const out = [];
  for (const p of parts) {
    if (!/^(0|[1-9]\d{0,2})$/.test(p)) return null;
    const n = Number(p);
    if (n > 255) return null;
    out.push(n);
  }
  return out;
}

export function canonicalCDNIP(raw) {
  const s = String(raw || '').trim();
  if (!s || s.includes('%')) return null;
  if (!s.includes(':')) {
    const v4 = parseIPv4Octets(s);
    return v4 ? v4.join('.') : null;
  }
  const halves = s.split('::');
  if (halves.length > 2) return null;
  const parseSide = (part, allowV4) => {
    if (!part) return [];
    const tokens = part.split(':');
    const groups = [];
    for (let i = 0; i < tokens.length; i++) {
      const tok = tokens[i];
      if (allowV4 && i === tokens.length - 1 && tok.includes('.')) {
        const v4 = parseIPv4Octets(tok);
        if (!v4) return null;
        groups.push((v4[0] << 8) | v4[1], (v4[2] << 8) | v4[3]);
      } else {
        if (!/^[0-9a-fA-F]{1,4}$/.test(tok)) return null;
        groups.push(parseInt(tok, 16));
      }
    }
    return groups;
  };
  const left = parseSide(halves[0], halves.length === 1);
  const right = halves.length === 2 ? parseSide(halves[1], true) : [];
  if (!left || !right) return null;
  let groups;
  if (halves.length === 1) {
    if (left.length !== 8) return null;
    groups = left;
  } else {
    const fill = 8 - left.length - right.length;
    if (fill < 1) return null;
    groups = [...left, ...new Array(fill).fill(0), ...right];
  }
  if (groups[0] === 0 && groups[1] === 0 && groups[2] === 0 && groups[3] === 0 && groups[4] === 0 && groups[5] === 0xffff) {
    return `::ffff:${groups[6] >> 8}.${groups[6] & 0xff}.${groups[7] >> 8}.${groups[7] & 0xff}`;
  }
  let bestStart = -1;
  let bestLen = 0;
  for (let i = 0; i < 8; ) {
    if (groups[i] !== 0) {
      i++;
      continue;
    }
    let j = i;
    while (j < 8 && groups[j] === 0) j++;
    if (j - i > bestLen) {
      bestStart = i;
      bestLen = j - i;
    }
    i = j;
  }
  if (bestLen < 2) return groups.map((g) => g.toString(16)).join(':');
  const before = groups.slice(0, bestStart).map((g) => g.toString(16)).join(':');
  const after = groups.slice(bestStart + bestLen).map((g) => g.toString(16)).join(':');
  return `${before}::${after}`;
}

function ipIdentity(raw) {
  return canonicalCDNIP(raw) ?? String(raw || '').trim();
}

export function parseCDNIPList(raw) {
  return String(raw || '')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
}

export function toggleCDNIP(currentRaw, ip) {
  const target = ipIdentity(ip);
  const list = parseCDNIPList(currentRaw);
  const hasTarget = list.some((entry) => ipIdentity(entry) === target);
  if (hasTarget) {
    return list.filter((entry) => ipIdentity(entry) !== target).join(', ');
  }
  const unique = new Set(list.map(ipIdentity));
  if (unique.size >= 16) return list.join(', ');
  list.push(target);
  return list.join(', ');
}

function canonicalIPSet(raw) {
  const trimmed = String(raw || '').trim();
  if (!trimmed) return [];
  const parts = trimmed.split(',');
  const set = new Set();
  for (const part of parts) {
    const canon = canonicalCDNIP(part);
    if (!canon) return null;
    set.add(canon);
  }
  return [...set].sort();
}

export function sameIPSet(a, b) {
  const ta = String(a || '').trim();
  const tb = String(b || '').trim();
  if (!ta || !tb) return ta === tb;
  const la = canonicalIPSet(ta);
  const lb = canonicalIPSet(tb);
  if (!la || !lb) return false;
  return la.length > 0 && la.length === lb.length && la.every((v, i) => v === lb[i]);
}

function providerLabel(node) {
  const base = PROVIDER_LABELS[node.provider] || (node.class === 'domestic_cdn' ? 'Local CDN' : 'Global Edge');
  if (node.pop && !node.pop.endsWith('-3p-pfe')) return `${base} · ${node.pop}`;
  if (node.region && node.region !== 'local') return `${base} · ${node.region}`;
  return base;
}

export function progressPct(snap) {
  if (!snap) return 10;
  const fraction = snap.total > 0 ? Math.min(1, (snap.done || 0) / snap.total) : 0;
  switch (snap.phase) {
    case 'probing':
      return 10 + fraction * 15;
    case 'benchmarking':
      return 25 + fraction * 30;
    case 'benchmarking_cold':
      return 55 + fraction * 15;
    case 'comparing_pools':
      return 70 + fraction * 17;
    case 'validating':
      return 87 + fraction * 12;
    case 'done':
      return 100;
    default:
      return 10;
  }
}

function speedRole(speed) {
  if (speed >= 15) return 'success';
  if (speed >= 9) return 'normal';
  return 'warning';
}

function coldRole(speed) {
  if (speed >= 10) return 'success';
  if (speed >= 6) return 'normal';
  return 'warning';
}

export function formatCDNTrials(p) {
  return p.samples_mbps.map((v, i) => (v > 0 ? v.toFixed(1) : '—') + (p.sample_timeouts?.[i] ? '*' : '')).join(' / ');
}

function TrialSummary({ preset }) {
  const timeout = preset.sample_timeouts?.some(Boolean);
  const detail = timeout ? 'Timed trials use bytes received in 3 seconds. Below 1 MiB, the rate is shown as —.' : undefined;
  return html`<p class="cdn-opt-preset-desc" title=${detail}>
    ${timeout ? '* Timeout' : '3 trials'} <span class="mono">${formatCDNTrials(preset)}</span>
  </p>`;
}

export function MediaCDNOptimizerDrawer({ snap, error, currentValue, disabled, onApply, onClear, onRetest }) {
  const [expanded, setExpanded] = useState(null);
  const running = Boolean(snap && snap.state === 'running');
  const errMsg = error || (snap && snap.error) || '';
  const presets = (snap && Array.isArray(snap.presets) && snap.presets) || [];
  const alternatives = snap?.alternatives || [];
  const nodes = (snap && Array.isArray(snap.nodes) && snap.nodes) || [];
  const activeIPs = new Set(parseCDNIPList(currentValue).map(ipIdentity));
  const maxSpeed = nodes.reduce((m, n) => Math.max(m, n.speed_mbps || 0), 0);
  const showCold = Boolean((snap && (snap.cold_tested || snap.cold_track)) || (snap && snap.phase === 'benchmarking_cold'));
  const showTable = running || expanded === 'nodes';
  const showAlternatives = !running && expanded === 'alternatives' && alternatives.length > 0;
  function retest() {
    setExpanded(null);
    onRetest();
  }

  function applyButton(p, applied) {
    return html`<${Button}
      variant=${p.recommended && !applied ? 'primary' : 'secondary'}
      size="sm"
      className="cdn-opt-apply-btn"
      room=${applied ? 'Apply' : 'Applied'}
      disabled=${disabled || applied}
      onClick=${() => onApply(p.value)}
    >
      ${applied ? 'Applied' : 'Apply'}
    </${Button}>`;
  }

  let statusText = 'Discovering edge nodes…';
  let statusRole = 'muted';
  if (running) {
    if (snap.phase === 'validating') {
      statusText = 'Verifying routes with four tracks in parallel…';
    } else if (snap.restarting) {
      statusText = 'Network changed. Re-testing routes…';
    } else if (snap.phase === 'probing') {
      statusText = 'Probing edge latency…';
    } else if (snap.phase === 'benchmarking') {
      statusText = snap.current_ip ? `Testing chart track · ${snap.current_ip}` : 'Probing edge latency…';
    } else if (snap.phase === 'benchmarking_cold') {
      statusText = snap.current_ip ? `Checking cache misses · ${snap.current_ip}` : 'Checking cache misses…';
    } else if (snap.phase === 'comparing_pools') {
      statusText = 'Comparing routes with segmented downloads…';
    }
  } else if (errMsg) {
    statusText = errMsg;
    statusRole = 'danger';
  } else if (snap?.state === 'checking') {
    statusText = 'Checking the last result…';
  } else if (snap?.state === 'stale' && snap.note === 'offline') {
    statusText = 'Waiting for the backend network to reconnect…';
  } else if (snap?.state === 'stale' && snap.note === 'dns_changed') {
    statusText = 'Re-test before switching to system DNS.';
  } else if (snap?.state === 'stale') {
    statusText = snap.note === 'expired' ? 'Results expired. Re-test to refresh.' : 'Backend network changed. Re-test to refresh.';
  } else if (snap && snap.state === 'cancelled') {
    statusText = 'Edge benchmark cancelled.';
  } else if (snap && snap.state === 'completed') {
    statusRole = 'strong';
    if (snap.validation === 'passed') {
      statusText = 'At least 10% faster in both four-track trials';
    } else if (snap.validation === 'rejected') {
      statusText = 'Four-track check found no consistent gain. Keep the original route.';
    } else if (snap.validation === 'unavailable') {
      statusText = 'Four-track check incomplete. No switch recommended.';
    } else if (snap.note === 'inconclusive') {
      statusText = 'Not enough samples to recommend a route';
    } else if (snap.note === 'keep') {
      statusText = 'No consistent 10% gain over the original route';
    } else {
      statusText = snap.throughput_tested
        ? `Benchmarked ${snap.benchmarked || nodes.length} of ${snap.discovered || 0} edges`
        : `Ranked ${snap.benchmarked || nodes.length} edges by HTTP RTT`;
    }
  }

  const trackTip = [
    snap?.hot_track ? `Chart · ${snap.hot_track}` : '',
    snap?.cold_track ? `Second track · ${snap.cold_track}` : '',
    snap?.validation_tracks?.join(' / '),
  ]
    .filter(Boolean)
    .join(' · ');

  return html`<div class="cdn-opt-drawer">
    <div class="cdn-opt-header">
      <span class="cdn-opt-status" data-role=${statusRole} title=${trackTip || undefined}>${statusText}</span>
      ${running
        ? snap && snap.total > 0
          ? html`<span class="cdn-opt-frac mono">${snap.done || 0} / ${snap.total}</span>`
          : null
        : html`<div class="cdn-opt-header-actions">
            ${currentValue && !disabled && !['checking', 'stale'].includes(snap?.state) && !presets.some((p) => p.id === 'dns')
              ? html`<${Button} variant="ghost" size="sm" onClick=${onClear}>Use system DNS</${Button}>`
              : null}
            <${Button} variant="secondary" size="sm" disabled=${disabled} onClick=${retest}>Re-test</${Button}>
          </div>`}
    </div>
    ${running
      ? html`<div class="cdn-opt-track" aria-hidden="true">
          <div class="cdn-opt-fill" style=${`width:${progressPct(snap).toFixed(1)}%`}></div>
        </div>`
      : null}
    ${!running && presets.length > 0
      ? html`<div class="cdn-opt-presets">
          ${presets.map((p) => {
            const title = PRESET_TITLES[p.id] || PRESET_TITLES.balanced;
            const route = p.id === 'dns' ? 'Leave blank for automatic DNS' : p.value;
            const applied = sameIPSet(currentValue, p.value);
            return html`<div key=${p.id} class="cdn-opt-preset-card" data-applied=${applied ? '' : undefined}>
              <div class="cdn-opt-preset-top">
                <span class="cdn-opt-preset-title">${title}</span>
                ${p.recommended ? html`<span class="cdn-opt-rec">Top pick</span>` : null}
                ${applyButton(p, applied)}
              </div>
              ${p.samples_mbps?.length > 0
                ? html`<div class="cdn-opt-hero-metrics">
                      <span class="cdn-opt-metric">
                        <span class="cdn-opt-metric-v mono" data-role=${speedRole(p.pool_mbps)}>${p.pool_mbps > 0 ? p.pool_mbps.toFixed(1) : '—'}</span>
                        <span class="cdn-opt-metric-u mono">MiB/s</span>
                      </span>
                      <span class="cdn-opt-metric-k">${p.pool_mbps > 0 ? 'Median speed' : 'Too few samples'}</span>
                    </div>
                    <${TrialSummary} preset=${p} />
                    ${snap.validation_tracks?.length
                      ? html`<p class="cdn-opt-preset-desc">4 tracks <span class="mono">${p.validation_mbps?.map((v) => v.toFixed(1)).join(' / ') || '—'}</span></p>`
                      : null}`
                : html`<div class="cdn-opt-hero-metrics mono">${p.best_ms} ms</div>
                    <p class="cdn-opt-preset-desc">Download speed unverified</p>`}
              <code class="cdn-opt-preset-ips mono" title=${route}>${route}</code>
            </div>`;
          })}
        </div>`
      : null}
    ${nodes.length > 0
      ? html`<div class="cdn-opt-nodes-wrap">
          ${!running
            ? html`<div class="cdn-opt-toggles">
                ${alternatives.length
                  ? html`<button
                      type="button"
                      class="cdn-opt-alternatives-toggle"
                      aria-expanded=${String(showAlternatives)}
                      onClick=${() => setExpanded(showAlternatives ? null : 'alternatives')}
                    >
                      <${Icon} name=${showAlternatives ? 'chevron-up' : 'chevron-down'} size="sm" />
                      <span>Other routes (${alternatives.length})</span>
                    </button>`
                  : null}
                <button
                  type="button"
                  class="cdn-opt-nodes-toggle"
                  aria-expanded=${String(showTable)}
                  onClick=${() => setExpanded(showTable ? null : 'nodes')}
                >
                  <${Icon} name=${showTable ? 'chevron-up' : 'chevron-down'} size="sm" />
                  <span>Measured edges (${nodes.length})</span>
                </button>
                ${showTable ? html`<span class="cdn-opt-nodes-hint">Click rows to customize pool</span>` : null}
              </div>`
            : null}
          ${showAlternatives
            ? html`<div class="cdn-opt-alternatives">
                ${alternatives.map((p) => html`<div key=${p.id} class="cdn-opt-alternative">
                  <span class="cdn-opt-preset-title">${PRESET_TITLES[p.id] || PRESET_TITLES.balanced}</span>
                  <code class="mono" title=${p.value}>${p.value}</code>
                  <${TrialSummary} preset=${p} />
                  <span class="cdn-opt-speed mono" data-role=${speedRole(p.pool_mbps)}>${p.pool_mbps.toFixed(1)} MiB/s</span>
                  ${applyButton(p, sameIPSet(currentValue, p.value))}
                </div>`)}
              </div>`
            : null}
          ${showTable
            ? html`<div class="cdn-opt-nodes-panel">
                <div class="cdn-opt-nodes-head">
                  <span class="cdn-opt-node-check"></span>
                  <span class="cdn-opt-node-ip">Edge IP</span>
                  <span class="cdn-opt-node-meta">Route / PoP</span>
                  <span class="cdn-opt-node-rtt">RTT</span>
                  <span class="cdn-opt-node-hot">Chart track</span>
                  ${showCold ? html`<span class="cdn-opt-node-cold">2nd track</span>` : null}
                  <span class="cdn-opt-node-bar-col"></span>
                </div>
                <div class="cdn-opt-nodes">
                  ${nodes.map((n) => {
                    const selected = activeIPs.has(ipIdentity(n.ip));
                    const missSpeed = n.cold_cache === 'miss' ? n.cold_mbps : 0;
                    const pct = maxSpeed > 0 && n.speed_mbps > 0 ? Math.max(8, Math.min(100, (n.speed_mbps / maxSpeed) * 100)) : 0;
                    return html`<button
                      key=${n.ip}
                      type="button"
                      class="cdn-opt-node"
                      data-selected=${selected ? '' : undefined}
                      disabled=${disabled || snap.state !== 'completed'}
                      onClick=${() => onApply(toggleCDNIP(currentValue, n.ip))}
                    >
                      <span class="cdn-opt-node-check">${selected ? html`<${Icon} name="check" size="sm" />` : null}</span>
                      <span class="cdn-opt-node-ip mono">${n.ip}</span>
                      <span class="cdn-opt-node-meta">${providerLabel(n)}</span>
                      <span class="cdn-opt-node-rtt mono">${n.latency_ms} ms</span>
                      <span class="cdn-opt-node-hot mono">
                        ${n.hot_cache
                          ? html`<span class="cdn-opt-cache-tag" data-cache=${n.hot_cache}>${n.hot_cache.toUpperCase()}</span>`
                          : null}
                        <span class="cdn-opt-speed" data-role=${n.speed_mbps > 0 ? speedRole(n.speed_mbps) : 'muted'}>
                          ${n.speed_mbps > 0 ? `${n.speed_mbps.toFixed(1)} MiB/s` : '—'}
                        </span>
                      </span>
                      ${showCold
                        ? html`<span class="cdn-opt-node-cold mono" data-role=${missSpeed > 0 ? coldRole(missSpeed) : 'muted'}>
                            ${missSpeed > 0 ? `${missSpeed.toFixed(1)} MiB/s` : n.cold_cache === 'hit' ? 'HIT' : '—'}
                          </span>`
                        : null}
                      <span class="cdn-opt-node-bar-col" aria-hidden="true">
                        ${pct > 0
                          ? html`<span class="cdn-opt-node-bar"><span class="cdn-opt-node-bar-fill" data-role=${speedRole(n.speed_mbps)} style=${`width:${pct.toFixed(1)}%`}></span></span>`
                          : null}
                      </span>
                    </button>`;
                  })}
                </div>
              </div>`
            : null}
        </div>`
      : null}
  </div>`;
}
