// The downloads feed shared by every page: connection state, the live
// event stream, retry and backoff, watched jobs with completion toasts,
// and screen-reader announcements.

import { useState, useEffect, useRef, useCallback } from './preact.js';
import { listDownloads, feedStreamUrl, parseData, onNetworkError, probeHealth } from '../api.js';
import { applyFeedMessage, countsEqual, EMPTY_COUNTS, FEED_TYPES } from '../lib/store.js';
import { StreamClient, createCoalescer, backoffDelay, isOlderCursor, EPOCH_AFTER_MS } from '../lib/stream.js';
import { jobTitle, typeLabel, isUnresolved } from '../lib/format.js';
import { rowView } from '../lib/jobview.js';
import { isTerminal } from '../lib/status.js';
import { BURST_MS, endsWatch, addEnded, finishedToast } from '../lib/watch.js';
import { invalidateDomains, invalidateAllStatus, invalidateIfPolled } from './system-status.js';

const ANNOUNCE_GAP_MS = 5000;
// Server keepalive interval is 15 s; 45 s (3x keepalive, StreamClient's
// default) avoids false disconnects under jitter/clock jumps while 15 s turns
// sustained failures offline and browser offline / network probes react fast.
const FEED_IDLE_TIMEOUT_MS = 45000;
const FEED_OFFLINE_AFTER_MS = 15000;
const HEALTH_PROBE_TIMEOUT_MS = 4000;

/**
 * Downloads feed, connection state and live announcements for App():
 * {feed, counts, conn, epoch, retryRef, retryFeed, subscribeFeed, watchJobs, unwatchJobs, announce, liveText}.
 */
export function useFeed({ toast, route }) {
  // Keep cursor in a ref and only hold counts in React state so progress ticks
  // that leave status counts unchanged do not trigger a full App() re-render.
  const feedRef = useRef({ counts: null, cursor: null });
  const [counts, setCounts] = useState(null);
  const [conn, setConn] = useState({ state: 'connecting', retryAt: null, downSince: null });
  const [epoch, setEpoch] = useState(0);
  const [liveText, setLiveText] = useState('');
  const listeners = useRef(new Set());
  const retryRef = useRef(() => {});
  const retryFeed = useCallback(() => retryRef.current(), []);
  const lastStatus = useRef(new Map());
  const announceQueue = useRef([]);
  const announceTimer = useRef(null);
  const lastAnnounce = useRef(0);

  // Jobs a page asked to watch (app.watchJobs, after New download submits
  // them): when they end, one visible toast per burst (lib/watch.js).
  const watched = useRef(new Set());
  const recentEnded = useRef(new Map());
  const endedBurst = useRef([]);
  const burstTimer = useRef(null);
  const routeRef = useRef(route);
  routeRef.current = route;
  const flushEnded = useCallback(() => {
    burstTimer.current = null;
    const jobs = endedBurst.current;
    endedBurst.current = [];
    if (jobs.length) toast(finishedToast(jobs, routeRef.current));
  }, [toast]);
  const noteEnded = useCallback(
    (job) => {
      watched.current.delete(job.id);
      // Spent: a later watch of this id waits for its next ending.
      recentEnded.current.delete(job.id);
      endedBurst.current = addEnded(endedBurst.current, job);
      if (burstTimer.current === null) burstTimer.current = setTimeout(flushEnded, BURST_MS);
    },
    [flushEnded],
  );
  // Returns the ids it started watching, so a view can drop its own later.
  // `catchUp: false` (a view watching what it shows) skips a job that has
  // already ended: its row may come from a stale list.
  const watchJobs = useCallback(
    (ids, { catchUp = true } = {}) => {
      const added = [];
      for (const id of ids || []) {
        if (!id) continue;
        // The feed can report the end before the submit answer arrives.
        const done = recentEnded.current.get(id);
        if (done) {
          if (catchUp) noteEnded(done);
        } else if (!watched.current.has(id)) {
          watched.current.add(id);
          added.push(id);
        }
      }
      if (watched.current.size > 500) watched.current = new Set([...watched.current].slice(-500));
      return added;
    },
    [noteEnded],
  );
  const unwatchJobs = useCallback((ids) => {
    for (const id of ids || []) watched.current.delete(id);
  }, []);
  const noteEndedRef = useRef(noteEnded);
  noteEndedRef.current = noteEnded;

  const flushAnnouncements = useCallback(() => {
    announceTimer.current = null;
    const items = announceQueue.current;
    announceQueue.current = [];
    if (items.length === 0) return;
    lastAnnounce.current = Date.now();
    setLiveText(items.length > 3 ? `${items.slice(0, 3).join('. ')}. And ${items.length - 3} more.` : `${items.join('. ')}.`);
  }, []);
  const announce = useCallback(
    (text) => {
      announceQueue.current.push(text);
      if (announceTimer.current !== null) return;
      const wait = Math.max(0, lastAnnounce.current + ANNOUNCE_GAP_MS - Date.now());
      announceTimer.current = setTimeout(flushAnnouncements, wait);
    },
    [flushAnnouncements],
  );

  const subscribeFeed = useCallback((fn) => {
    listeners.current.add(fn);
    return () => listeners.current.delete(fn);
  }, []);

  // The downloads feed: one snapshot for counts and the cursor, then the
  // stream from that cursor. Every page subscribes to its batches.
  useEffect(() => {
    let stopped = false;
    let client = null;
    let bootTimer = null;
    let bootGen = 0;
    let bootCtrl = null;
    let attempt = 0;
    let downSince = null;
    let probing = false;
    let healthProbeGen = 0;
    const isBrowserOffline = () => typeof navigator !== 'undefined' && navigator.onLine === false;
    const invalidateHealthProbes = () => {
      healthProbeGen++;
      probing = false;
    };
    const abortBoot = () => {
      bootGen++;
      if (bootCtrl) {
        bootCtrl.abort();
        bootCtrl = null;
      }
      if (bootTimer !== null) {
        clearTimeout(bootTimer);
        bootTimer = null;
      }
    };
    const replaceClient = (next) => {
      invalidateHealthProbes();
      if (client) client.stop();
      client = next;
    };
    const markOffline = ({ retry = false } = {}) => {
      if (stopped) return;
      if (downSince === null) downSince = Date.now();
      invalidateHealthProbes();
      abortBoot();
      if (client) {
        client.goOffline({ retry });
      } else if (retry) {
        const delay = backoffDelay(attempt++);
        setConn({ state: 'offline', retryAt: Date.now() + delay, downSince });
        bootTimer = setTimeout(boot, delay);
      } else {
        setConn({ state: 'offline', retryAt: null, downSince });
      }
    };
    const noteTransitions = (batch) => {
      for (const msg of batch) {
        const job = msg.job;
        if (!job) continue;
        const prev = lastStatus.current.get(job.id);
        lastStatus.current.set(job.id, job.status);
        if (isTerminal(job.status)) {
          recentEnded.current.set(job.id, job);
          if (recentEnded.current.size > 50) recentEnded.current.delete(recentEnded.current.keys().next().value);
        } else recentEnded.current.delete(job.id);
        if (watched.current.has(job.id) && endsWatch(job)) {
          // Its toast is announced through the toasts' own live region.
          noteEndedRef.current(job);
        } else if (prev && prev !== job.status && (job.status === 'completed' || job.status === 'failed')) {
          // A link that never resolved is named as its row names it, not by its slug.
          announce(isUnresolved(job) ? `${rowView(job).title} ${job.status}` : `${typeLabel(job.type)} ${jobTitle(job)} ${job.status}`);
        }
      }
      if (lastStatus.current.size > 1000) {
        const drop = lastStatus.current.size - 1000;
        let i = 0;
        for (const k of lastStatus.current.keys()) {
          if (i++ >= drop) break;
          lastStatus.current.delete(k);
        }
      }
    };
    const coalescer = createCoalescer((batch) => {
      const prev = feedRef.current;
      const next = batch.reduce(applyFeedMessage, prev);
      feedRef.current = next;
      if (next.counts !== prev.counts) {
        setCounts(next.counts);
        if (!prev.counts || prev.counts.running !== next.counts.running || prev.counts.queued !== next.counts.queued) {
          invalidateIfPolled(['system']);
        }
      }
      const domains = [];
      for (const msg of batch) {
        if (msg.type === 'state_invalidated' && msg.invalidation && msg.invalidation.domain) {
          domains.push(msg.invalidation.domain);
        }
      }
      if (domains.length > 0) invalidateDomains(domains);
      for (const fn of listeners.current) fn(batch);
      noteTransitions(batch);
    }, 100);
    const refreshCounts = () =>
      listDownloads({ limit: 1 }).then(
        (body) => {
          const merged = { ...EMPTY_COUNTS, ...body.status_counts };
          if (!countsEqual(feedRef.current.counts, merged)) {
            feedRef.current = { ...feedRef.current, counts: merged };
            setCounts(merged);
          }
        },
        () => {},
      );
    // The backend's database was replaced: forget what belongs to the old one,
    // read a fresh snapshot and stream from its cursor, and have every page
    // refetch its lists.
    const restart = () => {
      abortBoot();
      replaceClient(null);
      coalescer.cancel();
      lastStatus.current.clear();
      recentEnded.current.clear();
      setEpoch((e) => e + 1);
      boot();
    };
    const boot = async () => {
      abortBoot();
      const gen = bootGen;
      const ctrl = new AbortController();
      bootCtrl = ctrl;
      try {
        const body = await listDownloads({ limit: 1 }, { signal: ctrl.signal });
        if (stopped || gen !== bootGen) return;
        if (bootCtrl === ctrl) bootCtrl = null;
        for (const j of body.downloads || []) lastStatus.current.set(j.id, j.status);
        const merged = { ...EMPTY_COUNTS, ...body.status_counts };
        const nextCounts = countsEqual(feedRef.current.counts, merged) ? feedRef.current.counts : merged;
        feedRef.current = { counts: nextCounts, cursor: body.event_cursor ?? null };
        setCounts(nextCounts);
        // The first snapshot failed, so the pages that loaded with it did too.
        if (downSince !== null) {
          downSince = null;
          invalidateAllStatus();
          setEpoch((e) => e + 1);
        }
        const nextClient = new StreamClient({
          url: feedStreamUrl(),
          cursor: body.event_cursor ?? null,
          idleTimeoutMs: FEED_IDLE_TIMEOUT_MS,
          offlineAfterMs: FEED_OFFLINE_AFTER_MS,
          onEvent: (ev) => {
            if (!FEED_TYPES.has(ev.type)) return;
            const msg = parseData(ev);
            if (msg) coalescer.push(msg);
          },
          // stop() reports 'stopped', which only a restart (below) causes.
          onState: (s) => {
            if (s.state === 'live') invalidateHealthProbes();
            if (s.state !== 'stopped') setConn(s);
          },
          // Before every resume: a backend that came back on another database
          // (event ids start over) accepts the old cursor and stays silent, so
          // start over from a snapshot instead (docs/api.md, Seeding).
          verifyCursor: async (cursor) => !isOlderCursor(cursor, (await listDownloads({ limit: 1 })).event_cursor),
          onStale: restart,
          // Live again after an outage: the feed replays what it missed from
          // the cursor. Only an outage of EPOCH_AFTER_MS or more (a restart,
          // not a proxy closing an idle stream) bumps the epoch, which tells
          // every page to refetch what it could not load meanwhile (error
          // panels, defaults, previews).
          onReconnect: () => {
            refreshCounts();
            invalidateAllStatus();
          },
          resyncAfterMs: EPOCH_AFTER_MS,
          onResync: () => setEpoch((e) => e + 1),
          onEnd: ({ status }) => setConn({ state: 'offline', retryAt: null, downSince: Date.now(), endStatus: status }),
        });
        replaceClient(nextClient);
        retryRef.current = () => nextClient.retryNow();
        if (isBrowserOffline()) {
          nextClient.goOffline();
        } else {
          nextClient.start();
        }
      } catch {
        if (stopped || gen !== bootGen) return;
        if (bootCtrl === ctrl) bootCtrl = null;
        if (downSince === null) downSince = Date.now();
        if (isBrowserOffline()) {
          setConn({ state: 'offline', retryAt: null, downSince });
          retryRef.current = () => boot();
          return;
        }
        const delay = backoffDelay(attempt++);
        const state = Date.now() - downSince >= FEED_OFFLINE_AFTER_MS ? 'offline' : 'reconnecting';
        setConn({ state, retryAt: Date.now() + delay, downSince });
        bootTimer = setTimeout(boot, delay);
        retryRef.current = () => boot();
      }
    };
    const onOffline = () => markOffline({ retry: false });
    const onOnline = () => {
      if (stopped) return;
      invalidateHealthProbes();
      if (client) {
        client.goOnline();
      } else {
        if (downSince === null) downSince = Date.now();
        boot();
      }
    };
    const offNetErr = onNetworkError(() => {
      if (stopped) return;
      if (isBrowserOffline()) {
        markOffline({ retry: false });
        return;
      }
      if (probing || (client && client.state === 'offline')) return;
      const probeGen = ++healthProbeGen;
      probing = true;
      probeHealth(HEALTH_PROBE_TIMEOUT_MS).then(
        () => {
          if (probeGen === healthProbeGen) probing = false;
        },
        (err) => {
          if (stopped || probeGen !== healthProbeGen) return;
          probing = false;
          if (err && err.status === 0) {
            markOffline({ retry: !isBrowserOffline() });
          }
        },
      );
    });
    window.addEventListener('offline', onOffline);
    window.addEventListener('online', onOnline);
    if (isBrowserOffline()) {
      markOffline({ retry: false });
      retryRef.current = () => boot();
    } else {
      boot();
    }
    return () => {
      window.removeEventListener('offline', onOffline);
      window.removeEventListener('online', onOnline);
      offNetErr();
      if (burstTimer.current !== null) clearTimeout(burstTimer.current);
      stopped = true;
      invalidateHealthProbes();
      abortBoot();
      coalescer.cancel();
      replaceClient(null);
    };
  }, []);

  return { feed: feedRef.current, counts, conn, epoch, retryRef, retryFeed, subscribeFeed, watchJobs, unwatchJobs, announce, liveText };
}
