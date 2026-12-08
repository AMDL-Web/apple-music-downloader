// A running job's average speed and time left (lib/speed.js), kept in the page
// from the updates it already gets: the drawer samples its own job's tracks,
// the Overview's live queue samples the feed's summary counters and progress.

import { createContext, useEffect, useRef, useState } from './preact.js';
import { useClock } from './hooks.js';
import { addWork, createRate, jobWork, remainingMs, avgSpeed, speedWords } from '../lib/speed.js';

/**
 * The drawer's words for one job: {avg, left} ("avg 41 MB/s", "~1 min left"),
 * each '' when unknown. Uses per-track items when available so download and
 * post-download bottlenecks are estimated independently; the 2 s clock also
 * ages the estimate smoothly during stalls.
 * A finished job keeps its average only when it completed.
 */
export function useJobRate(job, items) {
  const running = job.status === 'running';
  useClock(running ? 2000 : 0);
  const key = `${job.id}:${job.started_at || ''}`;
  const box = useRef({ key: '', rate: createRate() });
  if (box.current.key !== key) box.current = { key, rate: createRate() };
  const work = running ? jobWork(job, items) : null;
  const sig = work ? `${work.active}:${work.downloadDone}:${work.completed}:${work.backlog}:${work.singleProgress}:${work.summary ? 1 : 0}` : '';
  useEffect(() => {
    if (running && work) addWork(box.current.rate, Date.now(), work);
  }, [key, running, sig]);
  const now = Date.now();
  if (running) return speedWords(avgSpeed(job, items, now), remainingMs(box.current.rate, now));
  return speedWords(job.status === 'completed' ? avgSpeed(job, items, 0) : 0, 0);
}

/** The Overview's live cards read their time left from here: {[job id]: {left}} in milliseconds. */
export const RatesContext = createContext(null);

/**
 * Samples every running job of the list each time the list changes (the feed
 * pushes a running job's overall progress every 2 s while it moves and on
 * every track completion milestone) and returns the RatesContext value. The
 * feed carries no tracks, so there is no average speed here, only the time
 * left, aged every 2 s while jobs are running.
 */
export function useLiveRates(jobs) {
  const hasRunning = jobs.some((j) => j.status === 'running');
  const tick = useClock(hasRunning ? 2000 : 0);
  const [rates, setRates] = useState({});
  const book = useRef(new Map());
  useEffect(() => {
    const now = Date.now();
    const running = jobs.filter((j) => j.status === 'running');
    for (const id of [...book.current.keys()]) if (!running.some((j) => j.id === id)) book.current.delete(id);
    for (const job of running) {
      let e = book.current.get(job.id);
      // A retry starts a new run: the old samples belong to the last one.
      if (!e || e.started !== (job.started_at || '')) {
        e = { started: job.started_at || '', rate: createRate() };
        book.current.set(job.id, e);
      }
      addWork(e.rate, now, jobWork(job));
    }
    const next = {};
    for (const [id, e] of book.current) next[id] = { left: remainingMs(e.rate, now) };
    setRates(next);
  }, [jobs]);
  useEffect(() => {
    if (!hasRunning) return;
    const now = Date.now();
    const next = {};
    for (const [id, e] of book.current) next[id] = { left: remainingMs(e.rate, now) };
    setRates(next);
  }, [tick, hasRunning]);
  return rates;
}
