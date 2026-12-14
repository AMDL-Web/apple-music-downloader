import { html, useState } from '../ui/preact.js';
import { Button, Icon } from '../ui/components.js';

const PRESET_COPY = {
  balanced: { title: 'Balanced', desc: 'Fast hot + Apple cold fallback' },
  fast: { title: 'Peak speed', desc: 'Highest peak throughput' },
  stable: { title: 'Origin-stable', desc: 'Steady cold-cache origin fill' },
};

const PROVIDER_LABELS = {
  apple: 'Apple',
  isp_cache: 'Apple Cache',
  akamai: 'Akamai',
  alibaba: 'Alibaba CDN',
  kingsoft: 'Kingsoft CDN',
};

export function parseCDNIPList(raw) {
  return String(raw || '')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
}

export function toggleCDNIP(currentRaw, ip) {
  const list = parseCDNIPList(currentRaw);
  const idx = list.indexOf(ip);
  if (idx >= 0) {
    list.splice(idx, 1);
    return list.join(', ');
  }
  if (list.length >= 16) return list.join(', ');
  list.push(ip);
  return list.join(', ');
}

function sameIPSet(a, b) {
  const la = parseCDNIPList(a).sort();
  const lb = parseCDNIPList(b).sort();
  return la.length > 0 && la.length === lb.length && la.every((v, i) => v === lb[i]);
}

function providerLabel(node) {
  const base = PROVIDER_LABELS[node.provider] || (node.class === 'domestic_cdn' ? 'Local CDN' : 'Global Edge');
  if (node.pop && !node.pop.endsWith('-3p-pfe')) return `${base} · ${node.pop}`;
  if (node.region && node.region !== 'local') return `${base} · ${node.region}`;
  return base;
}

function progressPct(snap) {
  if (!snap) return 10;
  switch (snap.phase) {
    case 'probing':
      return snap.total > 0 ? 10 + Math.min(1, snap.done / snap.total) * 20 : 20;
    case 'benchmarking':
      return snap.total > 0 ? 30 + Math.min(1, snap.done / snap.total) * 42 : 50;
    case 'benchmarking_cold':
      return snap.total > 0 ? 72 + Math.min(1, snap.done / snap.total) * 26 : 85;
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

export function MediaCDNOptimizerDrawer({ snap, error, currentValue, disabled, onApply, onRetest }) {
  const [nodesOpen, setNodesOpen] = useState(false);
  const running = Boolean(snap && snap.state === 'running');
  const errMsg = error || (snap && snap.error) || '';
  const presets = (snap && Array.isArray(snap.presets) && snap.presets) || [];
  const nodes = (snap && Array.isArray(snap.nodes) && snap.nodes) || [];
  const activeIPs = parseCDNIPList(currentValue);
  const maxSpeed = nodes.reduce((m, n) => Math.max(m, n.speed_mbps || 0), 0);
  const showCold = Boolean((snap && snap.cold_tested) || (snap && snap.phase === 'benchmarking_cold'));
  const showTable = running || nodesOpen;

  let statusText = 'Discovering edge nodes…';
  let statusRole = 'muted';
  if (running) {
    if (snap.phase === 'probing') {
      statusText = 'Probing edge latency…';
    } else if (snap.phase === 'benchmarking') {
      statusText = snap.current_ip ? `Benchmarking hot cache · ${snap.current_ip}` : 'Probing edge latency…';
    } else if (snap.phase === 'benchmarking_cold') {
      statusText = snap.current_ip ? `Benchmarking cold origin · ${snap.current_ip}` : 'Benchmarking cold origin…';
    }
  } else if (errMsg) {
    statusText = errMsg;
    statusRole = 'danger';
  } else if (snap && snap.state === 'cancelled') {
    statusText = 'Edge benchmark cancelled.';
  } else if (snap && snap.state === 'completed') {
    statusRole = 'strong';
    statusText = snap.throughput_tested
      ? `Benchmarked ${snap.benchmarked || nodes.length} of ${snap.discovered || 0} edges`
      : `Ranked ${snap.benchmarked || nodes.length} edges by HTTP RTT`;
  }

  const trackTip = [snap && snap.hot_track ? `Hot: ${snap.hot_track}` : '', snap && snap.cold_track ? `Cold: ${snap.cold_track}` : '']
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
            ${currentValue && !disabled
              ? html`<${Button} variant="ghost" size="sm" onClick=${() => onApply('')}>Use system DNS</${Button}>`
              : null}
            <${Button} variant="secondary" size="sm" disabled=${disabled} onClick=${onRetest}>Re-test</${Button}>
          </div>`}
    </div>
    ${running
      ? html`<div class="cdn-opt-track" aria-hidden="true">
          <div class="cdn-opt-fill" style=${`width:${progressPct(snap).toFixed(1)}%`}></div>
        </div>`
      : null}
    ${!running && presets.length > 0
      ? html`<div class="cdn-opt-presets" style=${`--preset-cols:${Math.min(3, Math.max(1, presets.length))}`}>
          ${presets.map((p) => {
            const copy = PRESET_COPY[p.id] || PRESET_COPY.balanced;
            const applied = sameIPSet(currentValue, p.value);
            return html`<div key=${p.id} class="cdn-opt-preset-card" data-applied=${applied ? '' : undefined}>
              <div class="cdn-opt-preset-top">
                <span class="cdn-opt-preset-title">${copy.title}</span>
                ${p.recommended ? html`<span class="cdn-opt-rec">Recommended</span>` : null}
                <${Button}
                  variant=${p.recommended && !applied ? 'primary' : 'secondary'}
                  size="sm"
                  className="cdn-opt-apply-btn"
                  room=${applied ? 'Apply' : 'Applied'}
                  disabled=${disabled || applied}
                  onClick=${() => onApply(p.value)}
                >
                  ${applied ? 'Applied' : 'Apply'}
                </${Button}>
              </div>
              <div class="cdn-opt-hero-metrics">
                ${p.peak_mbps > 0
                  ? html`<span class="cdn-opt-metric">
                      <span class="cdn-opt-metric-k">Hot</span>
                      <span class="cdn-opt-metric-v mono" data-role=${speedRole(p.peak_mbps)}>${p.peak_mbps.toFixed(1)}</span>
                      <span class="cdn-opt-metric-u mono">MB/s</span>
                    </span>`
                  : null}
                ${p.cold_mbps > 0
                  ? html`<span class="cdn-opt-metric">
                      <span class="cdn-opt-metric-k">Cold</span>
                      <span class="cdn-opt-metric-v cold mono" data-role=${coldRole(p.cold_mbps)}>${p.cold_mbps.toFixed(1)}</span>
                      <span class="cdn-opt-metric-u mono">MB/s</span>
                    </span>`
                  : null}
                ${p.best_ms > 0 ? html`<span class="cdn-opt-metric-rtt mono">${p.best_ms} ms</span>` : null}
              </div>
              <p class="cdn-opt-preset-desc">${copy.desc}</p>
              <code class="cdn-opt-preset-ips mono" title=${p.value}>${p.value}</code>
            </div>`;
          })}
        </div>`
      : null}
    ${nodes.length > 0
      ? html`<div class="cdn-opt-nodes-wrap">
          ${!running
            ? html`<button
                type="button"
                class="cdn-opt-nodes-toggle"
                aria-expanded=${String(showTable)}
                onClick=${() => setNodesOpen(!nodesOpen)}
              >
                <${Icon} name=${showTable ? 'chevron-up' : 'chevron-down'} size="sm" />
                <span>Measured edges (${nodes.length})</span>
                ${showTable ? html`<span class="cdn-opt-nodes-hint">Click rows to customize pool</span>` : null}
              </button>`
            : null}
          ${showTable
            ? html`<div class="cdn-opt-nodes-panel">
                <div class="cdn-opt-nodes-head">
                  <span class="cdn-opt-node-check"></span>
                  <span class="cdn-opt-node-ip">Edge IP</span>
                  <span class="cdn-opt-node-meta">Route / PoP</span>
                  <span class="cdn-opt-node-rtt">RTT</span>
                  <span class="cdn-opt-node-hot">Hot cache</span>
                  ${showCold ? html`<span class="cdn-opt-node-cold">Cold origin</span>` : null}
                  <span class="cdn-opt-node-bar-col"></span>
                </div>
                <div class="cdn-opt-nodes">
                  ${nodes.map((n) => {
                    const selected = activeIPs.includes(n.ip);
                    const pct = maxSpeed > 0 && n.speed_mbps > 0 ? Math.max(8, Math.min(100, (n.speed_mbps / maxSpeed) * 100)) : 0;
                    return html`<button
                      key=${n.ip}
                      type="button"
                      class="cdn-opt-node"
                      data-selected=${selected ? '' : undefined}
                      disabled=${disabled}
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
                          ${n.speed_mbps > 0 ? `${n.speed_mbps.toFixed(1)} MB/s` : '—'}
                        </span>
                      </span>
                      ${showCold
                        ? html`<span class="cdn-opt-node-cold mono" data-role=${n.cold_mbps > 0 ? coldRole(n.cold_mbps) : 'muted'}>
                            ${n.cold_mbps > 0 ? `${n.cold_mbps.toFixed(1)} MB/s` : '—'}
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
