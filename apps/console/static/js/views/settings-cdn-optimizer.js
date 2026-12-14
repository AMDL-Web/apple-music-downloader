import { html } from '../ui/preact.js';
import { Button, Icon } from '../ui/components.js';

const PRESET_COPY = {
  balanced: {
    title: 'Balanced (Hot + Cold)',
    desc: 'Direct fast edges for popular tracks with Apple failover for cold catalog.',
  },
  fast: {
    title: 'Peak speed',
    desc: 'Top throughput edges across subnets for bulk popular Hi-Res albums.',
  },
  stable: {
    title: 'Origin-stable',
    desc: 'Apple-native and embedded edges with steady cold-cache origin fill.',
  },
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

function sameIPList(a, b) {
  const la = parseCDNIPList(a);
  const lb = parseCDNIPList(b);
  return la.length > 0 && la.length === lb.length && la.every((v, i) => v === lb[i]);
}

function providerLabel(node) {
  const base = PROVIDER_LABELS[node.provider] || (node.class === 'domestic_cdn' ? 'Local CDN' : 'Global Edge');
  if (node.pop) return `${base} · ${node.pop}`;
  if (node.region && node.region !== 'local') return `${base} · ${node.region}`;
  return base;
}

function progressPct(snap) {
  if (!snap) return 12;
  switch (snap.phase) {
    case 'probing':
      return snap.total > 0 ? 12 + Math.min(1, snap.done / snap.total) * 26 : 22;
    case 'benchmarking':
      return snap.total > 0 ? 38 + Math.min(1, snap.done / snap.total) * 60 : 50;
    case 'done':
      return 100;
    default:
      return 12;
  }
}

function speedRole(speed) {
  if (speed >= 25) return 'success';
  if (speed >= 10) return 'normal';
  return 'warning';
}

export function MediaCDNOptimizerDrawer({ snap, error, currentValue, disabled, onApply, onRetest }) {
  const running = Boolean(snap && snap.state === 'running');
  const errMsg = error || (snap && snap.error) || '';
  const presets = (snap && Array.isArray(snap.presets) && snap.presets) || [];
  const nodes = (snap && Array.isArray(snap.nodes) && snap.nodes) || [];
  const activeIPs = parseCDNIPList(currentValue);
  const maxSpeed = nodes.reduce((m, n) => Math.max(m, n.speed_mbps || 0), 0);

  let statusText = 'Discovering edge nodes…';
  let statusRole = 'muted';
  if (running) {
    if (snap.phase === 'probing') {
      statusText = `Probing latency (${snap.done || 0}/${snap.total || 0})…`;
    } else if (snap.phase === 'benchmarking') {
      statusText = snap.current_ip
        ? `Benchmarking (${snap.done || 0}/${snap.total || 0}) · ${snap.current_ip}`
        : `Benchmarking (${snap.done || 0}/${snap.total || 0})…`;
    }
  } else if (errMsg) {
    statusText = errMsg;
    statusRole = 'danger';
  } else if (snap && snap.state === 'cancelled') {
    statusText = 'Edge benchmark cancelled.';
  } else if (snap && snap.state === 'completed') {
    statusRole = 'strong';
    statusText = snap.throughput_tested
      ? `Benchmarked ${snap.benchmarked || nodes.length} edges from ${snap.discovered || 0} discovered`
      : `Ranked ${snap.benchmarked || nodes.length} edges by HTTP RTT (throughput probe unavailable)`;
  }

  return html`<div class="cdn-opt-drawer">
    <div class="cdn-opt-header">
      <span class="cdn-opt-status" data-role=${statusRole}>${statusText}</span>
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
      ? html`<div class="cdn-opt-section">
          <div class="cdn-opt-eyebrow">Recommended pools</div>
          <div class="cdn-opt-presets">
            ${presets.map((p) => {
              const copy = PRESET_COPY[p.id] || PRESET_COPY.balanced;
              const applied = sameIPList(currentValue, p.value);
              return html`<div key=${p.id} class="cdn-opt-preset">
                <div class="cdn-opt-preset-info">
                  <div class="cdn-opt-preset-top">
                    <span class="cdn-opt-preset-title">${copy.title}</span>
                    ${p.recommended ? html`<span class="cdn-opt-rec">Recommended</span>` : null}
                    <span class="cdn-opt-preset-metrics mono">
                      ${p.peak_mbps > 0 ? `Peak ${p.peak_mbps.toFixed(1)} MB/s · ${p.best_ms} ms` : `${p.best_ms} ms`}
                    </span>
                  </div>
                  <p class="cdn-opt-preset-desc">${copy.desc}</p>
                  <code class="cdn-opt-preset-ips mono">${p.value}</code>
                </div>
                <${Button}
                  variant=${p.recommended && !applied ? 'primary' : 'secondary'}
                  size="sm"
                  room=${applied ? 'Apply' : 'Applied'}
                  disabled=${disabled || applied}
                  onClick=${() => onApply(p.value)}
                >
                  ${applied ? 'Applied' : 'Apply'}
                </${Button}>
              </div>`;
            })}
          </div>
        </div>`
      : null}
    ${nodes.length > 0
      ? html`<div class="cdn-opt-section">
          <div class="cdn-opt-eyebrow">Measured edges (${nodes.length}) · click to toggle</div>
          <div class="cdn-opt-nodes">
            ${nodes.map((n) => {
              const selected = activeIPs.includes(n.ip);
              const pct = maxSpeed > 0 && n.speed_mbps > 0 ? Math.max(6, Math.min(100, (n.speed_mbps / maxSpeed) * 100)) : 0;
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
                <span class="cdn-opt-node-speed mono" data-role=${n.speed_mbps > 0 ? speedRole(n.speed_mbps) : 'muted'}>
                  ${n.speed_mbps > 0 ? `${n.speed_mbps.toFixed(1)} MB/s` : '—'}
                </span>
                <span class="cdn-opt-node-bar" aria-hidden="true">
                  ${pct > 0 ? html`<span class="cdn-opt-node-bar-fill" data-role=${speedRole(n.speed_mbps)} style=${`width:${pct.toFixed(1)}%`}></span>` : null}
                </span>
              </button>`;
            })}
          </div>
        </div>`
      : null}
  </div>`;
}
