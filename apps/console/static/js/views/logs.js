// Logs: level, component and text filters, job_id/request_id filter chips,
// a live tail with pause, expandable rows, and follow-bottom scrolling.

import { html, useState, useEffect, useRef, useLayoutEffect, useCallback, useMemo } from '../ui/preact.js';
import { listLogs, listDownloads, getDownload, logStreamUrl, logExportUrl, parseData } from '../api.js';
import { shortId, count, linkLabel } from '../lib/format.js';
import { logLevelView } from '../lib/status.js';
import { appendLogs, emptyLogs, LOG_CAP } from '../lib/store.js';
import { StreamClient, claimSecondary, releaseSecondary, createCoalescer, isFeatureUnavailable } from '../lib/stream.js';
import { buildHash, logFilters, logParams, logQuery, LOG_LEVELS, LOG_COMPONENTS } from '../lib/route.js';
import { useApp, Icon, Button, LinkButton, Empty, ErrorNote, SkeletonRows, StatusText } from '../ui/components.js';
import { useDebounced, useLate, useMedia } from '../ui/hooks.js';
import { LogRow } from './logs-row.js';
import { connectionView, LOG_RETENTION_OFF } from '../lib/status.js';

const FOLLOW_SLACK_PX = 24;
const INITIAL_LIMIT = 200;
// How long the live line keeps saying live while the tail reconnects for a
// new filter, before it says what the stream says.
const SWITCH_HOLD_MS = 1500;

/**
 * Titles of the jobs the log mentions, by id: the most recently updated 200
 * jobs, kept current by the feed. A job outside them keeps its short id
 * (the filter chip also reads the one job it filters to).
 */
function useJobNames(app, filterJobId) {
  const [names, setNames] = useState(() => new Map());
  useEffect(() => {
    let live = true;
    const name = (job) => job.title || linkLabel(job.input);
    listDownloads({ limit: 200, sort: 'updated_at', order: 'desc' }).then(
      (body) => {
        if (!live) return;
        setNames((m) => {
          let next = null;
          for (const job of body.downloads || []) {
            if (!m.has(job.id)) {
              next = next || new Map(m);
              next.set(job.id, name(job));
            }
          }
          return next || m;
        });
      },
      () => {},
    );
    const off = app.subscribeFeed((batch) => {
      const fresh = batch.filter((msg) => msg.type === 'download_upserted' && msg.job);
      if (fresh.length === 0) return;
      setNames((m) => {
        let next = null;
        for (const msg of fresh) {
          const title = name(msg.job);
          if ((next || m).get(msg.job.id) !== title) {
            next = next || new Map(m);
            next.set(msg.job.id, title);
          }
        }
        return next || m;
      });
    });
    return () => {
      live = false;
      off();
    };
  }, [app.epoch]);
  useEffect(() => {
    if (!filterJobId || names.has(filterJobId)) return undefined;
    let live = true;
    getDownload(filterJobId).then(
      (body) => {
        if (live && body && body.job) setNames((m) => new Map(m).set(filterJobId, body.job.title || linkLabel(body.job.input)));
      },
      () => {},
    );
    return () => {
      live = false;
    };
  }, [filterJobId]);
  return names;
}

export function LogsPage({ route }) {
  const app = useApp();
  const filters = logFilters(route.params);
  const [qInput, setQInput] = useState(filters.q);
  const q = useDebounced(qInput, 300);
  const [logs, setLogs] = useState(emptyLogs());
  const [loading, setLoading] = useState(true);
  // A filter change keeps the records shown until the new page answers
  // (refreshing), and the live line keeps saying so while the tail
  // reconnects for the new filter (switching), so neither blanks.
  const [refreshing, setRefreshing] = useState(false);
  const [switching, setSwitching] = useState(false);
  const [error, setError] = useState(null);
  const [live, setLive] = useState(true);
  const [streamState, setStreamState] = useState('connecting');
  const shown = useRef(logs);
  shown.current = logs;
  const streamStateRef = useRef(streamState);
  streamStateRef.current = streamState;
  const switchLate = useLate(switching, SWITCH_HOLD_MS);
  useEffect(() => {
    if (switching && (streamState === 'live' || switchLate)) setSwitching(false);
  }, [switching, streamState, switchLate]);
  const [expanded, setExpanded] = useState(() => new Set());
  const narrow = useMedia('(max-width: 639px)');
  const [wrap, setWrap] = useState(narrow);
  const [follow, setFollow] = useState(true);
  const [filtersOpen, setFiltersOpen] = useState(false);
  const [unseen, setUnseen] = useState(0);
  const view = useRef(null);
  const followRef = useRef(true);
  followRef.current = follow;
  const lastSeqRef = useRef(0);
  lastSeqRef.current = logs.lastSeq;
  const names = useJobNames(app, filters.job_id);
  // One Tab stop for the whole list (roving tabindex): the row last focused,
  // else the newest. Up and Down (and j and k) move between rows.
  const [activeSeq, setActiveSeq] = useState(null);
  const tabSeq = useMemo(() => {
    if (activeSeq !== null && logs.entries.some((e) => e.sequence === activeSeq)) return activeSeq;
    return logs.entries.length ? logs.entries[logs.entries.length - 1].sequence : null;
  }, [activeSeq, logs.entries]);
  const onRowKey = (e) => {
    const keys = { ArrowDown: 1, ArrowUp: -1, Home: -Infinity, End: Infinity };
    if (!(e.key in keys) || e.metaKey || e.ctrlKey || e.altKey || !e.target.closest('.log-line, .attr-chip')) return;
    const lines = Array.from(view.current.querySelectorAll('.log-line'));
    const at = lines.findIndex((n) => n.closest('.log-row').contains(e.target));
    if (at < 0) return;
    e.preventDefault();
    const next = lines[Math.max(0, Math.min(lines.length - 1, keys[e.key] === Infinity ? lines.length - 1 : keys[e.key] === -Infinity ? 0 : at + keys[e.key]))];
    next.focus();
  };
  const onRowFocus = (e) => {
    const row = e.target.closest && e.target.closest('.log-row');
    if (row) setActiveSeq(Number(row.getAttribute('data-seq')));
  };

  const key = `${filters.levels.join(',')}|${filters.component}|${filters.job_id}|${filters.request_id}|${filters.q}|${app.epoch}`;

  const filtersRef = useRef(filters);
  filtersRef.current = filters;
  const setParams = useCallback(
    (patch) => {
      app.navigate(buildHash('logs', logParams({ ...filtersRef.current, ...patch })), { replace: true });
    },
    [app.navigate],
  );

  useEffect(() => {
    if (q !== filters.q) setParams({ q });
  }, [q]);
  useEffect(() => {
    if (filters.q !== qInput && filters.q !== q) setQInput(filters.q);
  }, [filters.q]);

  // Initial page for the current filters.
  useEffect(() => {
    let cancelled = false;
    if (shown.current.entries.length > 0) {
      setRefreshing(true);
      setSwitching(streamStateRef.current === 'live');
    } else {
      setLoading(true);
      setLogs(emptyLogs());
    }
    setError(null);
    listLogs(logQuery(filters, { limit: INITIAL_LIMIT })).then(
      (page) => {
        if (cancelled) return;
        // A new page replaces the rows whole (gen keys them), so rows of both pages are not moved into place.
        setLogs({ ...appendLogs(emptyLogs(), page.logs || []), truncated: Boolean(page.truncated), cursor: page.next_cursor, gen: (shown.current.gen || 0) + 1 });
        setExpanded(new Set());
        setUnseen(0);
        setFollow(true);
        setLoading(false);
        setRefreshing(false);
      },
      (err) => {
        if (cancelled) return;
        setLogs(emptyLogs());
        setError(err);
        setLoading(false);
        setRefreshing(false);
      },
    );
    return () => {
      cancelled = true;
    };
  }, [key]);

  // Live tail from the cursor after the initial page; pausing keeps the cursor.
  useEffect(() => {
    if (loading || refreshing || error || !live) {
      if (!refreshing) setStreamState(live ? 'connecting' : 'paused');
      return undefined;
    }
    const coalescer = createCoalescer((batch) => {
      setLogs((s) => appendLogs(s, batch));
      if (!followRef.current) setUnseen((n) => n + batch.length);
    }, 100);
    const client = new StreamClient({
      url: logStreamUrl(logQuery(filters, { limit: INITIAL_LIMIT })),
      cursor: lastSeqRef.current || logs.cursor || null,
      onEvent: (ev) => {
        if (ev.type !== 'log') return;
        const entry = parseData(ev);
        if (entry) coalescer.push(entry);
      },
      // stop() reports 'stopped' on every filter change; the next client says what follows.
      onState: (s) => {
        if (s.state !== 'stopped') setStreamState(s.state);
      },
      onEnd: ({ status, body }) => {
        const err = body && body.error;
        if (status === 400) setError({ status, message: (err && err.message) || 'Invalid filter' });
        else if (isFeatureUnavailable(status, body)) setError({ status, code: err.code, message: err.message, body });
      },
    });
    claimSecondary(client);
    client.start();
    return () => {
      coalescer.cancel();
      client.stop();
      releaseSecondary(client);
    };
  }, [key, loading, refreshing, error === null, live]);

  // Follow the bottom after new rows while the reader is at the bottom.
  useLayoutEffect(() => {
    const el = view.current;
    if (el && follow) el.scrollTop = el.scrollHeight;
  }, [logs.entries.length, follow, wrap]);

  const onScroll = () => {
    const el = view.current;
    if (!el) return;
    const atBottom = el.scrollHeight - el.scrollTop - el.clientHeight <= FOLLOW_SLACK_PX;
    if (atBottom !== followRef.current) setFollow(atBottom);
    if (atBottom) setUnseen(0);
  };
  const jumpToLatest = () => {
    setFollow(true);
    setUnseen(0);
    const el = view.current;
    if (el) el.scrollTop = el.scrollHeight;
  };

  const toggleLevel = (level) => {
    const has = filters.levels.includes(level);
    const levels = has ? filters.levels.filter((l) => l !== level) : LOG_LEVELS.filter((l) => l === level || filters.levels.includes(l));
    if (levels.length) setParams({ levels });
  };
  const toggleRow = useCallback(
    (seq) =>
      setExpanded((s) => {
        const n = new Set(s);
        if (n.has(seq)) n.delete(seq);
        else n.add(seq);
        return n;
      }),
    [],
  );
  const filtered = filters.component || filters.job_id || filters.request_id || filters.q || filters.levels.join(',') !== 'info,warn,error';
  const clear = () => {
    setQInput('');
    app.navigate(buildHash('logs'), { replace: true });
  };
  // GET /logs and /logs/stream answer 503 feature_unavailable when the backend
  // keeps no log history; that is a setting, not a failure to retry.
  const retentionOff = error !== null && isFeatureUnavailable(error.status, error.body);
  const sv = retentionOff
    ? { icon: 'circle-minus', role: 'neutral', label: 'Off' }
    : live
      ? connectionView(switching ? 'live' : streamState)
      : { icon: 'pause', role: 'neutral', label: 'Paused' };

  let body;
  if (loading) body = html`<${SkeletonRows} n=${12} kind="log" />`;
  else if (retentionOff)
    body = html`<${Empty} icon="file-text" title=${LOG_RETENTION_OFF} />`;
  else if (error && logs.entries.length === 0) body = html`<${ErrorNote} title=${error.status === 400 ? 'The filter was rejected' : "Couldn't load logs"} error=${error} />`;
  else if (logs.entries.length === 0)
    body = html`<${Empty} icon="file-text" title=${filtered ? 'No records match' : 'No log records yet'} action=${filtered ? html`<${Button} size="sm" onClick=${clear}>Clear filters</${Button}>` : null} />`;
  else
    body = [
      logs.truncated || logs.dropped
        ? html`<p key="trunc" class="log-notice"><${Icon} name="info" size="sm" />${logs.dropped
            ? `Showing the latest ${count(LOG_CAP)} records; ${count(logs.dropped)} older ones were dropped from this view.`
            : 'Older records were evicted from the in-memory buffer.'}</p>`
        : null,
      ...logs.entries.map((e) => {
        const jid = e.attributes && typeof e.attributes.job_id === 'string' ? e.attributes.job_id : '';
        return html`<${LogRow}
          key=${`${logs.gen}:${e.sequence}`}
          entry=${e}
          open=${expanded.has(e.sequence)}
          stop=${e.sequence === tabSeq}
          jobName=${jid ? names.get(jid) || '' : ''}
          onToggle=${toggleRow}
          onFilter=${setParams}
          narrow=${narrow}
        />`;
      }),
    ];

  const exportQuery = { format: 'zip' };
  if (filters.component) exportQuery.component = filters.component;
  if (filters.job_id) exportQuery.job_id = filters.job_id;
  if (filters.request_id) exportQuery.request_id = filters.request_id;
  if (filters.q) exportQuery.q = filters.q;
  const exportHref = logExportUrl(exportQuery);

  return html`<div class="page page-logs" data-pending=${loading ? '' : undefined}>
    <div class="toolbar toolbar-logs">
      <${Button}
        size="sm"
        icon="chevron-down"
        className="filters-toggle"
        aria-expanded=${String(filtersOpen)}
        aria-controls="log-filters"
        onClick=${() => setFiltersOpen((o) => !o)}
      >Filters${filtered ? ' (on)' : ''}</${Button}>
      <div id="log-filters" class=${filtersOpen ? 'log-filters is-open' : 'log-filters'}>
      <div class="level-chips" role="group" aria-label="Levels">
        ${LOG_LEVELS.map((l) => {
          const lv = logLevelView(l);
          const on = filters.levels.includes(l);
          return html`<button key=${l} type="button" class="level-chip" data-role=${lv.role} aria-pressed=${String(on)} onClick=${() => toggleLevel(l)}>
            <span class="level-chip-mark">${on ? html`<${Icon} name="circle-check" size="sm" />` : html`<span class="log-dot"></span>`}</span>
            <span class="level-chip-label" data-label=${lv.label}>${lv.label}</span>
          </button>`;
        })}
      </div>
      <select class="select" aria-label="Component" value=${filters.component} onChange=${(e) => setParams({ component: e.currentTarget.value })}>
        <option value="">All components</option>
        ${LOG_COMPONENTS.map((c) => html`<option key=${c} value=${c}>${c}</option>`)}
        ${filters.component && !LOG_COMPONENTS.includes(filters.component) ? html`<option value=${filters.component}>${filters.component}</option>` : null}
      </select>
      </div>
      <label class="search">
        <${Icon} name="search" />
        <input type="search" data-filter placeholder="Search logs" aria-label="Search logs" value=${qInput} onInput=${(e) => setQInput(e.currentTarget.value)} />
      </label>
      <div class="toolbar-right">
        <${StatusText} view=${sv} />
        <${Button} size="sm" icon=${live ? 'pause' : 'play'} room=${live ? 'Resume' : 'Pause'} aria-pressed=${String(!live)} onClick=${() => setLive((v) => !v)}>${live ? 'Pause' : 'Resume'}</${Button}>
        <${LinkButton} size="sm" icon="download" href=${exportHref} download title="Export sanitized diagnostic bundle (includes background debug logs, system info, config, and recent failures)">Export</${LinkButton}>
        <button type="button" class="wrap-switch" aria-pressed=${String(wrap)} onClick=${() => setWrap((w) => !w)}>
          <span class="wrap-switch-track" aria-hidden="true"></span>Wrap lines
        </button>
      </div>
    </div>
    ${filters.job_id || filters.request_id
      ? html`<div class="filter-chips" aria-label="Active filters">
          ${filters.job_id
            ? html`<span class="filter-chip">job: <span class="filter-chip-name" dir="auto" title=${filters.job_id}>${names.get(filters.job_id) || shortId(filters.job_id)}</span>
                <a class="filter-chip-link" href=${buildHash('queue', {}, filters.job_id)}>Open job</a>
                <button type="button" class="filter-chip-x" aria-label="Remove job filter" onClick=${() => setParams({ job_id: '' })}><${Icon} name="x" size="sm" /></button></span>`
            : null}
          ${filters.request_id
            ? html`<span class="filter-chip">request_id: <span class="mono">${filters.request_id}</span>
                <button type="button" class="filter-chip-x" aria-label="Remove request filter" onClick=${() => setParams({ request_id: '' })}><${Icon} name="x" size="sm" /></button></span>`
            : null}
        </div>`
      : null}
    ${error && !retentionOff && logs.entries.length > 0 ? html`<${ErrorNote} title="The filter was rejected" error=${error} />` : null}
    <div class="card card-flush log-card" data-section="log">
      <div class="card-body">
      <div
        class=${wrap ? 'log-view is-wrap' : 'log-view'}
        data-stale=${refreshing ? '' : undefined}
        aria-busy=${refreshing ? 'true' : undefined}
        role="log"
        aria-label="Process logs"
        aria-live="off"
        ref=${view}
        onScroll=${onScroll}
        onKeyDown=${onRowKey}
        onFocusCapture=${onRowFocus}
      >
        ${body}
      </div>
      </div>
      ${unseen > 0 && !follow
        ? html`<button type="button" class="new-lines" onClick=${jumpToLatest}><${Icon} name="arrow-down" size="sm" />${count(unseen)} new ${unseen === 1 ? 'line' : 'lines'}</button>`
        : null}
    </div>
  </div>`;
}
