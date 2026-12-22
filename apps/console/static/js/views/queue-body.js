// The Queue's list: one row per record (albums and catalog playlists) and
// per station run, each a link to its drawer with Retry where it applies
// and a "…" menu after it. A record with a run under way draws that run
// (its progress); a queued one in run order carries the drag grip. A
// record whose run the live lists no longer hold reads as that run ended,
// until the record is read again.

import { html, memo, useCallback, useMemo, useRef } from '../ui/preact.js';
import { buildHash, recordHash } from '../lib/route.js';
import { isNotFound } from '../lib/jobview.js';
import { recordTitle, resetNote, retryScope } from '../lib/records.js';
import { Button } from '../ui/components.js';
import { JobRow } from './queue-row.js';
import { RecordRow } from './record-row.js';
import { JobMenu, runOne, jobName } from './queue-menu.js';
import { RecordMenu } from './queue-record-menu.js';
import { useRegions } from './region-tag.js';
import { regionTag } from '../lib/accounts.js';
import { JobGrip } from './queue-order.js';
import { recordFailed } from '../lib/queue-rows.js';

const EMPTY_PLACE = Object.freeze({});
const EMPTY_DRAG = Object.freeze({});

/** Where a row opens: a record's drawer, or a station run's. */
export const rowHref = (row, params) => (row.kind === 'station' ? buildHash('queue', params, row.job.id) : recordHash(row.kind, row.record.id, params));

/** A row's name for labels. */
const nameOf = (row) => (row.kind === 'station' ? jobName(row.job) : recordTitle(row.record));

function sameRow(a, b) {
  if (a === b) return true;
  if (!a || !b) return false;
  return a.id === b.id && a.kind === b.kind && a.record === b.record && a.job === b.job && a.live === b.live;
}

function queueRowItemEqual(a, b) {
  if (a === b) return true;
  const ak = Object.keys(a);
  const bk = Object.keys(b);
  if (ak.length !== bk.length) return false;
  for (let i = 0; i < ak.length; i++) {
    const k = ak[i];
    if (k === 'row') {
      if (!sameRow(a.row, b.row)) return false;
    } else if (a[k] !== b[k]) {
      return false;
    }
  }
  return true;
}

export const QueueRowItem = memo(function QueueRowItem({
  row,
  href,
  selecting,
  selected,
  onToggle,
  grouped,
  busy,
  onLeaving,
  onRetry,
  region,
  defaultStorefront,
  sortable,
  dragSlotHeight,
  placeFirst,
  placeLast,
  onKeyDown,
  onMove,
  onPointerDown,
  onDragStart,
}) {
  const job = row.live || row.job || null;
  const r = row.record;
  const retry =
    !selecting &&
    (row.kind === 'station'
      ? job.status === 'failed' && !isNotFound(job.error)
      : !row.live && !r.active_job_id && recordFailed(r));
  const name = nameOf(row);
  const place = useMemo(
    () => (placeFirst === undefined && placeLast === undefined ? EMPTY_PLACE : { first: placeFirst, last: placeLast }),
    [placeFirst, placeLast],
  );
  const handleSelect = useCallback((e) => onToggle(row.id, e.shiftKey), [onToggle, row.id]);
  const handleLeaving = useCallback(() => onLeaving(row.id), [onLeaving, row.id]);
  const handleRetry = useCallback(() => {
    onLeaving(row.id);
    onRetry(row);
  }, [onLeaving, onRetry, row]);
  const handleMove = useCallback(
    (where) => {
      if (row.kind === 'station') onMove(job, where);
      else if (row.live) onMove(row.live, where);
    },
    [onMove, row.kind, job, row.live],
  );
  const handleKeyDown = useCallback((e) => row.live && onKeyDown(e, row.live), [onKeyDown, row.live]);
  const handlePointerDown = useCallback((e) => row.live && onPointerDown(e, row.live.id), [onPointerDown, row.live]);

  const drag = sortable
    ? {
        'data-sort-id': row.live.id,
        'data-sort-slot': dragSlotHeight !== null ? '' : undefined,
        style: dragSlotHeight !== null ? { height: `${dragSlotHeight}px` } : undefined,
        onPointerDown: handlePointerDown,
        onDragStart,
        'data-sortable': '',
        'aria-keyshortcuts': 'Alt+ArrowUp Alt+ArrowDown Alt+Home Alt+End',
        onKeyDown: handleKeyDown,
      }
    : grouped
      ? { 'data-sort-flip': row.id }
      : EMPTY_DRAG;

  const select = selecting ? handleSelect : undefined;
  return html`<li class="job-item" data-row-key=${row.id} data-job-id=${job ? job.id : undefined} data-kind=${row.kind} data-selected=${selected ? '' : undefined} data-action=${selecting ? undefined : retry ? 'retry' : 'menu'} ...${drag}>
    ${selecting
      ? html`<label class="job-check">
          <input type="checkbox" class="job-check-input" checked=${selected} aria-label=${`Select ${name}`} onClick=${handleSelect} />
        </label>`
      : null}
    ${job
      ? html`<${JobRow} job=${job} record=${r} href=${href} region=${region} defaultStorefront=${defaultStorefront} selected=${selecting ? selected : undefined} onSelect=${select} />`
      : html`<${RecordRow} kind=${row.kind} record=${r} region=${region} runStatus=${r.active_job_id ? 'completed' : ''} href=${href} selected=${selecting ? selected : undefined} onSelect=${select} />`}
    ${retry
      ? html`<${Button}
          size="sm"
          icon="rotate"
          className="job-retry"
          aria-label=${`Retry ${name}`}
          disabled=${busy}
          onClick=${handleRetry}
        >Retry</${Button}>`
      : null}
    ${selecting
      ? null
      : row.kind === 'station'
        ? html`<${JobMenu} job=${job} href=${href} onLeaving=${handleLeaving} place=${place} onMove=${handleMove} />`
        : html`<${RecordMenu}
            row=${row}
            href=${href}
            onLeaving=${onLeaving}
            place=${place}
            onMove=${handleMove}
          />`}
    ${sortable ? html`<${JobGrip} />` : null}
  </li>`;
}, queueRowItemEqual);

/**
 * Props: rows (in the order drawn), params (the route's, kept by the
 * drawers), selecting, selected (Set of row keys), onToggle(key, shift),
 * order (views/queue-order.js useQueueDrag), grouped (rows slide when the
 * feed moves them), busy (a bulk run), onLeaving(key), onRetry(row),
 * defaultStorefront (optional, forwarded to JobRow).
 * While the accounts serve two regions or more, each row's second line
 * leads with its region's tag.
 */
export function QueueRows({ rows, params, selecting, selected, onToggle, order, grouped, busy, onLeaving, onRetry, defaultStorefront }) {
  const regions = useRegions();
  const orderRef = useRef(order);
  orderRef.current = order;

  const handleKeyDown = useCallback((e, live) => orderRef.current.keyDown(e, live), []);
  const handleMove = useCallback((target, where) => orderRef.current.moveTo(target, where), []);
  const handlePointerDown = useCallback((e, id) => {
    const props = orderRef.current.sort && orderRef.current.sort.row ? orderRef.current.sort.row(id) : null;
    if (props && props.onPointerDown) props.onPointerDown(e);
  }, []);
  const handleDragStart = useCallback((e) => e.preventDefault(), []);

  const dragState = order && order.sort ? order.sort.drag : null;
  return rows.map((row) => {
    const job = row.live || row.job || null;
    const href = rowHref(row, params);
    const on = Boolean(selecting && selected.has(row.id));
    const sortable = Boolean(row.live) && Boolean(order.draggable) && row.live.status === 'queued';
    const dragSlotHeight = sortable && dragState && dragState.id === row.live.id ? dragState.height : null;
    const placeJob = row.kind === 'station' ? job : row.live;
    const place = placeJob && placeJob.status === 'queued' ? order.place(placeJob.id) : EMPTY_PLACE;
    // A record's region is where its runs read it (pinned); a station run's, its own.
    const region = regionTag(row.kind === 'station' ? job.storefront : row.record.pinned_storefront || (row.live && row.live.storefront) || '', regions);
    return html`<${QueueRowItem}
      key=${row.id}
      row=${row}
      href=${href}
      selecting=${selecting}
      selected=${on}
      onToggle=${onToggle}
      grouped=${grouped}
      busy=${busy}
      onLeaving=${onLeaving}
      onRetry=${onRetry}
      region=${region}
      defaultStorefront=${defaultStorefront}
      sortable=${sortable}
      dragSlotHeight=${dragSlotHeight}
      placeFirst=${place.first}
      placeLast=${place.last}
      onKeyDown=${handleKeyDown}
      onMove=${handleMove}
      onPointerDown=${handlePointerDown}
      onDragStart=${handleDragStart}
    />`;
  });
}

/** Retries one row: a station run again (POST .../retry), a record's failed, given-up and missing tracks (a reset). */
export async function retryRow(app, row, reset) {
  if (row.kind === 'station') return runOne(app, 'retry', row.job);
  try {
    const scope = retryScope(row.kind, row.record);
    const out = await reset(row.kind, row.record.id, scope);
    app.toast({ message: resetNote(out, row.record, `Downloading “${recordTitle(row.record)}” again`, scope.what), role: 'success' });
    if (app.recordsChanged) app.recordsChanged();
    return true;
  } catch (e) {
    app.toast({ message: `Couldn't retry it: ${(e && e.message) || 'the request failed'}`, role: 'danger' });
    return false;
  }
}
