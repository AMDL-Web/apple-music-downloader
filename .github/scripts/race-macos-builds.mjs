#!/usr/bin/env node
// Races GitHub's hosted macOS runner (`macos-latest`) and the repository's
// self-hosted macOS runner (`[self-hosted, macOS, amdl-macos]`) in parallel by
// dispatching two isolated `desktop-macos-worker.yml` workflow runs.
//
// Whichever run finishes first with a verified `desktop-macOS` artifact wins;
// the slower run is cancelled immediately (even while still queued) so it never
// blocks downstream release jobs or wastes runner time, and only the single
// coordinator uploads the canonical `desktop-macOS` artifact / release assets.
import { appendFileSync, existsSync, readFileSync, renameSync, writeFileSync } from 'node:fs';
import { setTimeout as delay } from 'node:timers/promises';
import { fileURLToPath } from 'node:url';

export const DEFAULT_API_BASE = 'https://api.github.com';
export const DEFAULT_WORKER_WORKFLOW = 'desktop-macos-worker.yml';
export const DEFAULT_ARTIFACT_NAME = 'desktop-macOS';
export const DEFAULT_RUNNERS = ['hosted', 'self-hosted'];

const RETRYABLE_DISPATCH_STATUSES = new Set([429, 502, 503, 504]);
const TERMINAL_RUN_STATUS = 'completed';
const PRE_RUN_STATUSES = new Set(['queued', 'waiting', 'pending', 'requested']);

function apiHeaders(token) {
  return {
    Accept: 'application/vnd.github+json',
    Authorization: `Bearer ${token}`,
    'X-GitHub-Api-Version': '2022-11-28',
    'User-Agent': 'amdl-macos-race',
  };
}

async function githubRequest(
  fetchImpl,
  url,
  { token, method = 'GET', body, timeoutMs = 15_000 } = {},
) {
  const headers = apiHeaders(token);
  const init = {
    method,
    headers,
    signal: AbortSignal.timeout(timeoutMs),
  };
  if (body !== undefined) {
    headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }
  const res = await fetchImpl(url, init);
  const text = await res.text();
  let json = null;
  if (text) {
    try {
      json = JSON.parse(text);
    } catch {
      json = null;
    }
  }
  return { ok: res.ok, status: res.status, text, json };
}

function parseTimestampMs(ts) {
  if (!ts) return Number.POSITIVE_INFINITY;
  const ms = Date.parse(String(ts));
  return Number.isFinite(ms) ? ms : Number.POSITIVE_INFINITY;
}

export async function discoverDispatchedRun({
  fetchImpl = fetch,
  sleep = delay,
  apiBase = DEFAULT_API_BASE,
  repo,
  token,
  workflow = DEFAULT_WORKER_WORKFLOW,
  candidateRaceId,
  attempts = 15,
  intervalMs = 2000,
}) {
  const url = `${apiBase}/repos/${repo}/actions/workflows/${encodeURIComponent(workflow)}/runs?event=workflow_dispatch&per_page=25`;
  for (let i = 0; i < attempts; i++) {
    try {
      const res = await githubRequest(fetchImpl, url, { token });
      if (res.ok && res.json && Array.isArray(res.json.workflow_runs)) {
        const match = res.json.workflow_runs.find((r) => {
          if (!r || typeof r !== 'object') return false;
          const label = `${r.name || ''} ${r.display_title || ''}`;
          return label.includes(candidateRaceId);
        });
        if (match && match.id) {
          return {
            runId: Number(match.id),
            htmlUrl: match.html_url || `https://github.com/${repo}/actions/runs/${match.id}`,
          };
        }
      }
    } catch {
      // Retry on transient discovery error.
    }
    if (i + 1 < attempts) {
      await sleep(intervalMs);
    }
  }
  return null;
}

export async function dispatchCandidate({
  fetchImpl = fetch,
  sleep = delay,
  apiBase = DEFAULT_API_BASE,
  repo,
  token,
  workflow = DEFAULT_WORKER_WORKFLOW,
  dispatchRef,
  checkoutRef,
  version,
  commit = '',
  buildDate = '',
  revision = '',
  raceId,
  runner,
  arch = '',
  retryDelayMs = 2000,
  discoveryAttempts = 15,
  discoveryIntervalMs = 2000,
}) {
  const candidateRaceId = `${raceId}-${runner}`;
  const url = `${apiBase}/repos/${repo}/actions/workflows/${encodeURIComponent(workflow)}/dispatches`;
  const payload = {
    ref: dispatchRef,
    return_run_details: true,
    inputs: {
      runner,
      checkout_ref: checkoutRef,
      version,
      commit,
      build_date: buildDate,
      ...(revision ? { revision } : {}),
      race_id: candidateRaceId,
      ...(arch ? { arch } : {}),
    },
  };

  let lastError = 'dispatch failed';
  let lastStatus = 0;

  for (let attempt = 0; attempt < 3; attempt++) {
    let res;
    try {
      res = await githubRequest(fetchImpl, url, { token, method: 'POST', body: payload });
    } catch (err) {
      lastError = err instanceof Error ? err.message : String(err);
      return { ok: false, runner, status: 0, error: lastError };
    }

    lastStatus = res.status;
    if (res.status === 200 && res.json && res.json.workflow_run_id) {
      const runId = Number(res.json.workflow_run_id);
      return {
        ok: true,
        runner,
        candidateRaceId,
        runId,
        htmlUrl: res.json.html_url || `https://github.com/${repo}/actions/runs/${runId}`,
      };
    }

    if (res.status === 204) {
      const found = await discoverDispatchedRun({
        fetchImpl,
        sleep,
        apiBase,
        repo,
        token,
        workflow,
        candidateRaceId,
        attempts: discoveryAttempts,
        intervalMs: discoveryIntervalMs,
      });
      if (found) {
        return {
          ok: true,
          runner,
          candidateRaceId,
          runId: found.runId,
          htmlUrl: found.htmlUrl,
        };
      }
      return {
        ok: false,
        runner,
        status: 204,
        error: `dispatched workflow returned 204 and run for ${candidateRaceId} could not be discovered`,
      };
    }

    const msg = (res.json && res.json.message) || res.text || `HTTP ${res.status}`;
    lastError = `HTTP ${res.status}: ${msg}`;
    if (RETRYABLE_DISPATCH_STATUSES.has(res.status) && attempt < 2) {
      await sleep(retryDelayMs);
      continue;
    }
    break;
  }

  return { ok: false, runner, status: lastStatus, error: lastError };
}

export async function verifyRunArtifact({
  fetchImpl = fetch,
  sleep = delay,
  apiBase = DEFAULT_API_BASE,
  repo,
  token,
  runId,
  artifactName = DEFAULT_ARTIFACT_NAME,
  attempts = 3,
  intervalMs = 2000,
}) {
  const url = `${apiBase}/repos/${repo}/actions/runs/${runId}/artifacts?name=${encodeURIComponent(artifactName)}`;
  for (let i = 0; i < attempts; i++) {
    try {
      const res = await githubRequest(fetchImpl, url, { token });
      if (res.ok && res.json && Array.isArray(res.json.artifacts)) {
        const hit = res.json.artifacts.find(
          (a) => a && typeof a === 'object' && a.name === artifactName && !a.expired,
        );
        if (hit) {
          return { ok: true, artifactId: hit.id, sizeInBytes: hit.size_in_bytes };
        }
      }
    } catch {
      // Retry transient error.
    }
    if (i + 1 < attempts) {
      await sleep(intervalMs);
    }
  }
  return { ok: false };
}

export async function cancelRun({
  fetchImpl = fetch,
  apiBase = DEFAULT_API_BASE,
  repo,
  token,
  runId,
}) {
  const url = `${apiBase}/repos/${repo}/actions/runs/${runId}/cancel`;
  try {
    const res = await githubRequest(fetchImpl, url, { token, method: 'POST' });
    if (res.status === 202 || res.ok) {
      return { status: 'cancelled' };
    }
    if (res.status === 409) {
      return { status: 'already_completed' };
    }
    return { status: `cancel_http_${res.status}` };
  } catch (err) {
    return { status: `cancel_error(${err instanceof Error ? err.message : String(err)})` };
  }
}

function saveState(stateFile, state) {
  if (!stateFile) return;
  try {
    const tmp = `${stateFile}.tmp`;
    writeFileSync(tmp, JSON.stringify(state, null, 2) + '\n', 'utf8');
    renameSync(tmp, stateFile);
  } catch {
    // Best-effort state persistence for post-job cleanup.
  }
}

export function formatSummaryMarkdown({ winner, candidates, fallbackDirect, reason }) {
  const lines = ['### macOS Desktop Build Coordinator', ''];
  if (fallbackDirect) {
    lines.push(
      `Worker lane unavailable (\`${reason}\`); falling back directly to GitHub \`macos-latest\`.`,
      '',
    );
  }
  if (winner) {
    lines.push(
      `Winner: **${winner.runner}** ([run #${winner.runId}](${winner.htmlUrl}))`,
      '',
    );
  }
  if (!Array.isArray(candidates) || candidates.length === 0) {
    return lines.join('\n');
  }
  lines.push('| Runner | Workflow Run | Status | Outcome |', '| --- | --- | --- | --- |');
  for (const c of candidates) {
    const runCell = c.runId ? `[#${c.runId}](${c.htmlUrl})` : 'not dispatched';
    const statusCell = c.status || '-';
    let outcomeCell = c.conclusion || '-';
    if (winner && c.runId === winner.runId) {
      outcomeCell = 'winner';
    } else if (c.cancelResult) {
      outcomeCell = c.conclusion ? `${c.conclusion} (${c.cancelResult})` : c.cancelResult;
    } else if (c.dispatchError) {
      outcomeCell = `dispatch failed (${c.dispatchError})`;
    }
    lines.push(`| \`${c.runner}\` | ${runCell} | \`${statusCell}\` | ${outcomeCell} |`);
  }
  lines.push('');
  return lines.join('\n');
}

export async function raceMacOSBuilds({
  fetchImpl = fetch,
  sleep = delay,
  now = Date.now,
  log = console.log,
  apiBase = DEFAULT_API_BASE,
  repo,
  token,
  workflow = DEFAULT_WORKER_WORKFLOW,
  dispatchRef,
  checkoutRef,
  version,
  commit = '',
  buildDate = '',
  revision = '',
  raceId,
  arch = '',
  runners = DEFAULT_RUNNERS,
  fallbackOnUnavailable = false,
  queueTimeoutMs = 0,
  artifactName = DEFAULT_ARTIFACT_NAME,
  pollIntervalMs = 5000,
  maxWaitMs = 27 * 60 * 1000,
  artifactVerifyAttempts = 3,
  artifactVerifyIntervalMs = 2000,
  retryDelayMs = 2000,
  discoveryAttempts = 15,
  discoveryIntervalMs = 2000,
  stateFile = '',
}) {
  if (!repo || !token || !dispatchRef || !checkoutRef || !version || !raceId) {
    throw new Error('raceMacOSBuilds requires repo, token, dispatchRef, checkoutRef, version, and raceId');
  }

  const startedAt = now();
  const candidates = runners.map((runner) => ({
    runner,
    candidateRaceId: `${raceId}-${runner}`,
    runId: null,
    htmlUrl: null,
    status: 'dispatching',
    conclusion: null,
    updatedAt: null,
    terminal: false,
    failed: false,
    cancelResult: null,
    dispatchError: null,
    dispatchRejected: false,
  }));

  const persistState = (winnerRunId = null) => {
    saveState(stateFile, {
      repo,
      apiBase,
      workflow,
      winnerRunId,
      runs: candidates.map((c) => ({
        runner: c.runner,
        candidateRaceId: c.candidateRaceId,
        runId: c.runId,
        htmlUrl: c.htmlUrl,
        dispatchRejected: c.dispatchRejected,
      })),
    });
  };

  // Persist correlation IDs before sending dispatches so --cleanup can cancel
  // any run accepted by GitHub even if the parent job is cancelled mid-dispatch.
  persistState(null);

  await Promise.all(
    candidates.map(async (c) => {
      const d = await dispatchCandidate({
        fetchImpl,
        sleep,
        apiBase,
        repo,
        token,
        workflow,
        dispatchRef,
        checkoutRef,
        version,
        commit,
        buildDate,
        revision,
        raceId,
        runner: c.runner,
        arch,
        retryDelayMs,
        discoveryAttempts,
        discoveryIntervalMs,
      });

      if (d.ok) {
        c.runId = d.runId;
        c.htmlUrl = d.htmlUrl;
        c.status = 'queued';
        log(`macos-race: dispatched ${c.runner} worker -> run #${c.runId} (${c.htmlUrl})`);
      } else {
        c.status = 'dispatch_failed';
        c.conclusion = 'dispatch_failed';
        c.terminal = true;
        c.failed = true;
        c.dispatchError = d.error;
        // HTTP 4xx/5xx means GitHub rejected the dispatch; status 0 (network
        // error) or 204 (undiscovered run) may still have spawned a run.
        c.dispatchRejected = d.status >= 400;
        log(`::warning::macos-race: failed to dispatch ${c.runner} worker: ${c.dispatchError}`);
      }
      persistState(null);
    }),
  );

  const activeInitially = candidates.filter((c) => c.runId !== null);
  if (activeInitially.length === 0) {
    const reason = candidates.map((c) => `${c.runner}:${c.dispatchError}`).join('; ');
    log(`::warning::macos-race: no worker run could be dispatched (${reason}); falling back directly to macos-latest`);
    return {
      fallbackDirect: true,
      reason: 'dispatch-unavailable',
      winner: null,
      loser: null,
      candidates,
    };
  }

  let consecutivePollFailures = 0;

  while (true) {
    const active = candidates.filter((c) => !c.terminal);
    if (active.length === 0) {
      const details = candidates
        .map((c) => `${c.runner}=${c.conclusion || c.status}${c.htmlUrl ? ` (${c.htmlUrl})` : ''}`)
        .join(', ');
      if (fallbackOnUnavailable) {
        log(
          `::warning::macos-race: worker lane(s) unavailable (${details}); falling back directly to macos-latest`,
        );
        return {
          fallbackDirect: true,
          reason: details,
          winner: null,
          loser: null,
          candidates,
        };
      }
      const err = new Error(`All macOS race workers failed: ${details}`);
      err.candidates = candidates;
      throw err;
    }

    if (now() - startedAt >= maxWaitMs) {
      for (const c of active) {
        const cancelled = await cancelRun({ fetchImpl, apiBase, repo, token, runId: c.runId });
        c.cancelResult = cancelled.status;
      }
      if (fallbackOnUnavailable) {
        const reason = `timed out after ${Math.round(maxWaitMs / 1000)}s`;
        log(`::warning::macos-race: ${reason}; falling back directly to macos-latest`);
        return {
          fallbackDirect: true,
          reason,
          winner: null,
          loser: null,
          candidates,
        };
      }
      const err = new Error(
        `Timed out after ${Math.round(maxWaitMs / 1000)}s waiting for macOS race workers`,
      );
      err.candidates = candidates;
      throw err;
    }

    let anyPollOk = false;
    const succeededThisTick = [];

    const pollResults = await Promise.all(
      active.map(async (c) => {
        const url = `${apiBase}/repos/${repo}/actions/runs/${c.runId}`;
        try {
          const res = await githubRequest(fetchImpl, url, { token });
          return { c, res, err: null };
        } catch (err) {
          return { c, res: null, err };
        }
      }),
    );

    for (const { c, res, err } of pollResults) {
      if (err || !res || !res.ok || !res.json) {
        const msg = err
          ? err instanceof Error
            ? err.message
            : String(err)
          : `HTTP ${res ? res.status : 'unknown'}`;
        log(`::warning::macos-race: transient poll error for ${c.runner} (#${c.runId}): ${msg}`);
        continue;
      }
      anyPollOk = true;
      const run = res.json;
      const prevStatus = c.status;
      c.status = run.status || c.status;
      c.conclusion = run.conclusion ?? c.conclusion;
      c.updatedAt = run.updated_at || c.updatedAt;
      if (run.html_url) c.htmlUrl = run.html_url;

      if (c.status !== prevStatus) {
        log(`macos-race: ${c.runner} (#${c.runId}) -> status=${c.status} conclusion=${c.conclusion || '-'}`);
      }

      if (c.status === TERMINAL_RUN_STATUS) {
        if (c.conclusion === 'success') {
          succeededThisTick.push(c);
        } else {
          c.terminal = true;
          c.failed = true;
          log(
            `::warning::macos-race: ${c.runner} worker (#${c.runId}) finished with conclusion=${c.conclusion} (${c.htmlUrl})`,
          );
        }
      } else if (
        queueTimeoutMs > 0 &&
        PRE_RUN_STATUSES.has(c.status) &&
        now() - startedAt >= queueTimeoutMs
      ) {
        const cancelled = await cancelRun({ fetchImpl, apiBase, repo, token, runId: c.runId });
        c.cancelResult = cancelled.status;
        c.terminal = true;
        c.failed = true;
        c.conclusion = 'queue_timeout';
        log(
          `::warning::macos-race: ${c.runner} worker (#${c.runId}) stayed ${c.status} past ${Math.round(queueTimeoutMs / 1000)}s; cancelled (${cancelled.status})`,
        );
      }
    }

    if (!anyPollOk) {
      consecutivePollFailures += 1;
      if (consecutivePollFailures >= 12) {
        if (fallbackOnUnavailable) {
          for (const c of active) {
            const cancelled = await cancelRun({ fetchImpl, apiBase, repo, token, runId: c.runId });
            c.cancelResult = cancelled.status;
          }
          const reason = 'exceeded 12 consecutive GitHub API poll failures';
          log(`::warning::macos-race: ${reason}; falling back directly to macos-latest`);
          return {
            fallbackDirect: true,
            reason,
            winner: null,
            loser: null,
            candidates,
          };
        }
        throw new Error('macos-race: exceeded 12 consecutive GitHub API poll failures');
      }
    } else {
      consecutivePollFailures = 0;
    }

    if (succeededThisTick.length > 0) {
      // Earliest completion wins; deterministic tie-break prefers hosted.
      succeededThisTick.sort((a, b) => {
        const diff = parseTimestampMs(a.updatedAt) - parseTimestampMs(b.updatedAt);
        if (diff !== 0) return diff;
        if (a.runner === b.runner) return 0;
        return a.runner === 'hosted' ? -1 : 1;
      });

      for (const candidate of succeededThisTick) {
        const verified = await verifyRunArtifact({
          fetchImpl,
          sleep,
          apiBase,
          repo,
          token,
          runId: candidate.runId,
          artifactName,
          attempts: artifactVerifyAttempts,
          intervalMs: artifactVerifyIntervalMs,
        });

        if (!verified.ok) {
          candidate.terminal = true;
          candidate.failed = true;
          candidate.conclusion = 'missing_artifact';
          log(
            `::warning::macos-race: ${candidate.runner} (#${candidate.runId}) succeeded but artifact "${artifactName}" was not found`,
          );
          continue;
        }

        candidate.terminal = true;
        persistState(candidate.runId);
        log(`macos-race: winner is ${candidate.runner} (#${candidate.runId}, ${candidate.htmlUrl})`);

        const others = candidates.filter((o) => o !== candidate);
        for (const other of others) {
          if (other.runId && other.status !== TERMINAL_RUN_STATUS) {
            const cancelled = await cancelRun({
              fetchImpl,
              apiBase,
              repo,
              token,
              runId: other.runId,
            });
            other.cancelResult = cancelled.status;
            log(
              `macos-race: cancelled slower ${other.runner} (#${other.runId}) -> ${cancelled.status}`,
            );
          } else if (other.runId) {
            other.cancelResult = other.conclusion || other.status;
          }
        }

        const loser = others[0] || null;
        return {
          fallbackDirect: false,
          reason: 'winner-selected',
          winner: candidate,
          loser,
          candidates,
        };
      }
    }

    if (candidates.every((c) => c.terminal)) {
      const details = candidates
        .map((c) => `${c.runner}=${c.conclusion || c.status}${c.htmlUrl ? ` (${c.htmlUrl})` : ''}`)
        .join(', ');
      if (fallbackOnUnavailable) {
        log(
          `::warning::macos-race: worker lane(s) unavailable (${details}); falling back directly to macos-latest`,
        );
        return {
          fallbackDirect: true,
          reason: details,
          winner: null,
          loser: null,
          candidates,
        };
      }
      const err = new Error(`All macOS race workers failed: ${details}`);
      err.candidates = candidates;
      throw err;
    }

    await sleep(pollIntervalMs);
  }
}

export async function cleanupRaceRuns({
  fetchImpl = fetch,
  sleep = delay,
  log = console.log,
  token,
  stateFile,
  discoveryAttempts = 3,
  discoveryIntervalMs = 2000,
}) {
  if (!stateFile || !existsSync(stateFile)) {
    return { checked: 0, cancelled: [] };
  }

  let state;
  try {
    state = JSON.parse(readFileSync(stateFile, 'utf8'));
  } catch {
    return { checked: 0, cancelled: [] };
  }

  if (!state || !state.repo || !Array.isArray(state.runs)) {
    return { checked: 0, cancelled: [] };
  }

  const apiBase = state.apiBase || DEFAULT_API_BASE;
  const workflow = state.workflow || DEFAULT_WORKER_WORKFLOW;
  const cancelled = [];
  let checked = 0;

  for (const r of state.runs) {
    if (!r) continue;
    let runId = r.runId || null;
    if (!runId) {
      if (r.dispatchRejected || !r.candidateRaceId) continue;
      const found = await discoverDispatchedRun({
        fetchImpl,
        sleep,
        apiBase,
        repo: state.repo,
        token,
        workflow,
        candidateRaceId: r.candidateRaceId,
        attempts: discoveryAttempts,
        intervalMs: discoveryIntervalMs,
      });
      if (!found || !found.runId) continue;
      runId = found.runId;
    }

    if (runId === state.winnerRunId) continue;
    checked += 1;
    let status = 'unknown';
    try {
      const res = await githubRequest(
        fetchImpl,
        `${apiBase}/repos/${state.repo}/actions/runs/${runId}`,
        { token },
      );
      if (res.ok && res.json && res.json.status) {
        status = res.json.status;
      }
    } catch {
      // If status check fails, still attempt best-effort cancel below.
    }

    if (status === TERMINAL_RUN_STATUS) {
      continue;
    }

    const result = await cancelRun({
      fetchImpl,
      apiBase,
      repo: state.repo,
      token,
      runId,
    });
    log(`macos-race cleanup: ${r.runner} (#${runId}, was ${status}) -> ${result.status}`);
    if (result.status === 'cancelled') {
      cancelled.push(runId);
    }
  }

  return { checked, cancelled };
}

function writeGitHubOutputs(outputs) {
  if (!process.env.GITHUB_OUTPUT) return;
  const lines = Object.entries(outputs).map(([k, v]) => `${k}=${v ?? ''}`);
  appendFileSync(process.env.GITHUB_OUTPUT, lines.join('\n') + '\n');
}

function writeStepSummary(markdown) {
  if (!process.env.GITHUB_STEP_SUMMARY) return;
  appendFileSync(process.env.GITHUB_STEP_SUMMARY, markdown);
}

async function main() {
  const args = new Set(process.argv.slice(2));
  const token = process.env.GH_TOKEN || process.env.GITHUB_TOKEN || '';
  const stateFile = process.env.STATE_FILE || '';

  if (args.has('--cleanup')) {
    try {
      await cleanupRaceRuns({ token, stateFile });
    } catch (err) {
      console.log(`::warning::macos-race cleanup error: ${err instanceof Error ? err.message : String(err)}`);
    }
    return;
  }

  const rawRunners = (process.env.RUNNERS || '')
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
  const fallbackOnUnavailable = process.env.FALLBACK_ON_UNAVAILABLE === 'true';
  const defaultQueueTimeoutMs = fallbackOnUnavailable ? 90_000 : 0;
  const queueTimeoutMs =
    process.env.QUEUE_TIMEOUT_MS !== undefined && process.env.QUEUE_TIMEOUT_MS !== ''
      ? Number(process.env.QUEUE_TIMEOUT_MS)
      : defaultQueueTimeoutMs;

  const result = await raceMacOSBuilds({
    apiBase: process.env.GITHUB_API_URL || DEFAULT_API_BASE,
    repo: process.env.GITHUB_REPOSITORY || '',
    token,
    workflow: process.env.WORKER_WORKFLOW || DEFAULT_WORKER_WORKFLOW,
    dispatchRef: process.env.DISPATCH_REF || '',
    checkoutRef: process.env.CHECKOUT_REF || '',
    version: process.env.VERSION || '',
    commit: process.env.COMMIT || '',
    buildDate: process.env.BUILD_DATE || '',
    revision: process.env.REVISION || '',
    raceId: process.env.RACE_ID || '',
    arch: process.env.ARCH || '',
    runners: rawRunners.length > 0 ? rawRunners : DEFAULT_RUNNERS,
    fallbackOnUnavailable,
    queueTimeoutMs,
    artifactName: process.env.ARTIFACT_NAME || DEFAULT_ARTIFACT_NAME,
    pollIntervalMs: Number(process.env.POLL_INTERVAL_MS || 5000),
    maxWaitMs: Number(process.env.MAX_WAIT_MS || 27 * 60 * 1000),
    stateFile,
  });

  writeStepSummary(formatSummaryMarkdown(result));

  if (result.fallbackDirect) {
    writeGitHubOutputs({
      fallback_direct: 'true',
      winner_runner: '',
      winner_run_id: '',
      winner_html_url: '',
      loser_runner: '',
      loser_run_id: '',
      loser_html_url: '',
      loser_status: '',
    });
    return;
  }

  writeGitHubOutputs({
    fallback_direct: 'false',
    winner_runner: result.winner.runner,
    winner_run_id: String(result.winner.runId),
    winner_html_url: result.winner.htmlUrl || '',
    loser_runner: result.loser ? result.loser.runner : '',
    loser_run_id: result.loser && result.loser.runId ? String(result.loser.runId) : '',
    loser_html_url: result.loser && result.loser.htmlUrl ? result.loser.htmlUrl : '',
    loser_status: result.loser ? result.loser.cancelResult || result.loser.conclusion || result.loser.status : '',
  });
}

if (process.argv[1] && process.argv[1] === fileURLToPath(import.meta.url)) {
  main().catch((err) => {
    if (err && Array.isArray(err.candidates)) {
      writeStepSummary(
        formatSummaryMarkdown({
          winner: null,
          candidates: err.candidates,
          fallbackDirect: false,
          reason: err.message,
        }),
      );
    }
    console.error(`::error::${err instanceof Error ? err.message : String(err)}`);
    process.exit(1);
  });
}
