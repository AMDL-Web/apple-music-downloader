#!/usr/bin/env node
// Starts a sleeping GCP C4D CI runner with fast failure detection and optional
// primary -> standby failover across zones.
//
// Uses only instance-level permissions (`compute.instances.get` and
// `compute.instances.start`), so the least-privilege wake service account never
// needs project-wide Compute Engine read/write roles.
//
// Why verify the instance status after POST .../start:
// Compute Engine's `/start` endpoint returns HTTP 200 with an async
// ZoneOperation even when the zone is out of capacity (`stockout`), which then
// fails within ~1s and leaves the VM `TERMINATED`. Detecting that immediately
// lets us fail over to the standby zone in a few seconds—or skip the 60s
// `wake-gcp` wait altogether when every candidate fails.
import { appendFileSync } from 'node:fs';
import { fileURLToPath } from 'node:url';

const COMPUTE_BASE = 'https://compute.googleapis.com/compute/v1';
const ACTIVE_STATUSES = new Set(['PROVISIONING', 'STAGING', 'RUNNING']);
const STOPPED_STATUSES = new Set(['TERMINATED', 'STOPPED']);

export function buildCandidates(env = process.env) {
  const raw = [
    { zone: (env.GCP_ZONE || '').trim(), instance: (env.GCP_INSTANCE || '').trim(), role: 'primary' },
    {
      zone: (env.GCP_FALLBACK_ZONE || '').trim(),
      instance: (env.GCP_FALLBACK_INSTANCE || '').trim(),
      role: 'standby',
    },
  ];
  const seen = new Set();
  const out = [];
  for (const c of raw) {
    if (!c.zone || !c.instance) continue;
    const key = `${c.zone}/${c.instance}`;
    if (seen.has(key)) continue;
    seen.add(key);
    out.push(c);
  }
  return out;
}

function instanceUrl(project, zone, instance, suffix = '') {
  return `${COMPUTE_BASE}/projects/${encodeURIComponent(project)}/zones/${encodeURIComponent(zone)}/instances/${encodeURIComponent(instance)}${suffix}`;
}

function extractGcpError(data, fallbackText) {
  if (data && typeof data === 'object') {
    const firstErr = Array.isArray(data?.error?.errors) ? data.error.errors[0] : null;
    const code = firstErr?.code || firstErr?.reason || '';
    const msg = firstErr?.message || data?.error?.message || '';
    if (code && msg) return `${code}: ${msg}`;
    if (msg) return msg;
    if (code) return code;
  }
  return String(fallbackText || '').trim().slice(0, 200) || 'unknown error';
}

async function fetchJson(fetchImpl, url, { method = 'GET', token, timeoutMs = 8000 } = {}) {
  const ctrl = new AbortController();
  const timer = setTimeout(() => ctrl.abort(), timeoutMs);
  try {
    const headers = {
      Authorization: `Bearer ${token}`,
      Accept: 'application/json',
    };
    if (method === 'POST') {
      headers['Content-Length'] = '0';
    }
    const res = await fetchImpl(url, { method, headers, signal: ctrl.signal });
    const text = await res.text();
    let data = null;
    try {
      data = text ? JSON.parse(text) : null;
    } catch {
      data = null;
    }
    return { ok: res.ok, status: res.status, data, text };
  } catch (err) {
    return { ok: false, status: 0, data: null, text: '', networkError: err?.message || String(err) };
  } finally {
    clearTimeout(timer);
  }
}

export async function wakeGcpRunner({
  project,
  token,
  candidates,
  fetchImpl = globalThis.fetch,
  sleepImpl = (ms) => new Promise((r) => setTimeout(r, ms)),
  pollDelaysMs = [2000, 2500],
  requestTimeoutMs = 8000,
  log = console.log,
} = {}) {
  if (!project || !token || !Array.isArray(candidates) || candidates.length === 0) {
    log('GCP wake skipped: missing project, token, or runner candidates.');
    return { triggered: false, activeInstance: '', activeZone: '', reason: 'misconfigured' };
  }

  // Step 1: If any candidate is already booting or running (e.g. woken by a
  // concurrent PR), do not start a second VM.
  for (const c of candidates) {
    const res = await fetchJson(fetchImpl, instanceUrl(project, c.zone, c.instance), {
      method: 'GET',
      token,
      timeoutMs: requestTimeoutMs,
    });
    const st = String(res.data?.status || '').toUpperCase();
    if (res.ok && ACTIVE_STATUSES.has(st)) {
      log(
        `GCP ${c.role} runner ${c.instance} (${c.zone}) is already ${st}; waiting for its slots without starting another VM.`,
      );
      return { triggered: true, activeInstance: c.instance, activeZone: c.zone, reason: 'already-active' };
    }
  }

  // Step 2: Try candidates in priority order (primary -> standby).
  for (const c of candidates) {
    const startRes = await fetchJson(fetchImpl, instanceUrl(project, c.zone, c.instance, '/start'), {
      method: 'POST',
      token,
      timeoutMs: requestTimeoutMs,
    });
    if (startRes.networkError) {
      log(`GCP ${c.role} runner ${c.instance} (${c.zone}) start request failed: ${startRes.networkError}`);
      continue;
    }
    if (!startRes.ok) {
      log(
        `GCP ${c.role} runner ${c.instance} (${c.zone}) start rejected [HTTP ${startRes.status}]: ${extractGcpError(startRes.data, startRes.text)}`,
      );
      continue;
    }
    if (startRes.data?.error) {
      log(
        `GCP ${c.role} runner ${c.instance} (${c.zone}) start operation error: ${extractGcpError(startRes.data, startRes.text)}`,
      );
      continue;
    }

    // Confirm the VM actually left TERMINATED (zone stockout finishes in <1s).
    let lastStatus = '';
    let gotStatus = false;
    for (const delay of pollDelaysMs) {
      if (delay > 0) await sleepImpl(delay);
      const probe = await fetchJson(fetchImpl, instanceUrl(project, c.zone, c.instance), {
        method: 'GET',
        token,
        timeoutMs: requestTimeoutMs,
      });
      if (!probe.ok) continue;
      gotStatus = true;
      lastStatus = String(probe.data?.status || '').toUpperCase();
      if (ACTIVE_STATUSES.has(lastStatus)) {
        log(
          `Triggered start for GCP ${c.role} runner ${c.instance} (${c.zone}) (status=${lastStatus}); heavy jobs will wait briefly for it while ordinary jobs start immediately.`,
        );
        return { triggered: true, activeInstance: c.instance, activeZone: c.zone, reason: 'started' };
      }
      if (!STOPPED_STATUSES.has(lastStatus) && lastStatus !== '') {
        // e.g. STOPPING — cannot boot yet; let next poll or next candidate handle it.
        continue;
      }
    }

    if (!gotStatus) {
      // POST /start succeeded but status verification failed due to transient
      // network/API errors; wait briefly rather than discarding a live boot.
      log(
        `Triggered start for GCP ${c.role} runner ${c.instance} (${c.zone}), but could not verify instance status; waiting briefly for its slots.`,
      );
      return { triggered: true, activeInstance: c.instance, activeZone: c.zone, reason: 'started-unverified' };
    }

    log(
      `GCP ${c.role} runner ${c.instance} (${c.zone}) remained ${lastStatus || 'UNKNOWN'} after start request (likely zone stockout); trying next candidate.`,
    );
  }

  log('All GCP C4D runner candidates failed to start; skipping 60s wake wait and falling back immediately.');
  return { triggered: false, activeInstance: '', activeZone: '', reason: 'all-failed' };
}

if (process.argv[1] && process.argv[1] === fileURLToPath(import.meta.url)) {
  const candidates = buildCandidates(process.env);
  const result = await wakeGcpRunner({
    project: (process.env.GCP_PROJECT || '').trim(),
    token: (process.env.GCP_TOKEN || '').trim(),
    candidates,
  });

  if (process.env.GITHUB_OUTPUT) {
    appendFileSync(
      process.env.GITHUB_OUTPUT,
      [
        `triggered=${result.triggered ? 'true' : 'false'}`,
        `instance=${result.activeInstance}`,
        `zone=${result.activeZone}`,
        `reason=${result.reason}`,
      ].join('\n') + '\n',
    );
  }
}
