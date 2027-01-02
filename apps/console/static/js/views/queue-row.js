// One job row for every list that shows jobs (Queue, Overview, New download's
// Submitted list), and the feed reducer those lists share.

import { html, memo } from '../ui/preact.js';
import { artPalette, paletteStyle, jobFacts, artWidths } from '../lib/format.js';

import { videoFile, videoSpecs } from '../lib/music-video.js';
import { rowView } from '../lib/jobview.js';
import { upsertJob, removeJob } from '../lib/store.js';
import { useApp, Artwork, Badge, JobProgress, RelTime, Icon } from '../ui/components.js';
import { RegionTag } from './region-tag.js';

const ROW_ART = artWidths(40, 44, 48);
const VIDEO_ART = artWidths(80);

const JobRowInner = memo(function JobRowInner({ job, record, href, selected, onSelect, also = '', region = '', defaultStorefront = '' }) {
  // With a region tag the second line does not say the storefront again.
  if (job.type === 'album' && record) {
    job = { ...job, title: record.name || job.title, artist_name: record.artist_name || job.artist_name, album_progress: job.album_progress || record };
  }
  const v = rowView(job, region ? job.storefront : defaultStorefront, record);
  const video = job.type === 'music-video';
  const specs = video ? videoSpecs(videoFile(record, job)) : '';
  const sub = [v.sub, also].filter(Boolean).join(' · ');
  const palette = artPalette(job);
  const f = jobFacts(job);
  const onClick = onSelect
    ? (e) => {
        if (e.button !== 0 || e.metaKey || e.ctrlKey || e.altKey) return;
        e.preventDefault();
        onSelect(e);
      }
    : undefined;
  return html`<a
    class=${palette ? 'job-row has-palette' : 'job-row'}
    href=${href}
    data-row
    data-status=${job.status}
    data-progress=${v.progress ? 'on' : specs ? 'file' : 'off'}
    data-selected=${selected ? '' : undefined}
    style=${paletteStyle(palette)}
    onClick=${onClick}
  >
    <${Artwork} url=${job.artwork_url} bg=${palette && palette.bg} wide=${video} px=${video ? 160 : 100} widths=${video ? VIDEO_ART : ROW_ART} sizes=${video ? '80px' : '44px'} className="art-40" />
    <span class="job-main">
      <span class="job-facts">
        ${f.type ? html`<span class="job-fact" data-key="type">${f.type}</span>` : null}
        ${f.genre ? html`<span class="job-fact" data-key="genre" dir="auto">${f.genre}</span>` : null}
        ${f.year ? html`<span class="job-fact" data-key="year">${f.year}</span>` : null}
        ${f.started ? html`<span class="job-fact" data-key="started">Started ${f.started}</span>` : null}
      </span>
      <span class=${v.mono ? 'job-title is-unresolved' : 'job-title'} dir="auto" title=${v.mono ? job.input || v.title : v.title}>${v.title}</span>
      ${region
        ? html`<span class="job-sub has-region"><${RegionTag} region=${region} /><span class="job-sub-text" dir="auto">${sub}</span></span>`
        : sub
          ? html`<span class="job-sub" dir="auto">${sub}</span>`
          : null}
      ${v.reason ? html`<span class="job-error" title=${job.error}>${v.reason}</span>` : null}
    </span>
    <span class="job-progress">${v.progress ? html`<${JobProgress} job=${job} />` : specs ? html`<span class="video-specs num" title=${specs}>${specs}</span>` : null}</span>
    <span class="job-status">
      ${v.iconOnly
        ? html`<span class="status-text status-icon" data-role=${v.view.role} role="img" aria-label=${v.view.label} title=${v.view.label}><${Icon} name=${v.view.icon} size="sm" /></span>`
        : html`<${Badge} view=${v.view} />`}
    </span>
    <span class="job-updated"><${RelTime} value=${job.updated_at} /></span>
    <span class="job-chevron"><${Icon} name="chevron-right" /></span>
  </a>`;
});

function JobRowWithApp(props) {
  const app = useApp();
  return html`<${JobRowInner} ...${props} defaultStorefront=${(app && app.defaultStorefront) || ''} />`;
}

/**
 * One job in a list: artwork, title and a second line, progress while it
 * runs, status, last update. The row carries the job's status (data-status)
 * and Apple palette (--art-bg, --art-t1..t3) for the skin; .job-facts is
 * hidden unless the skin shows it. Only a queued or running job draws
 * progress (data-progress on|off; lib/jobview.js rowView says the rest): a
 * finished one counts its tracks in the second line, and a plain completed
 * job shows its status as an icon alone. A failed job shows what went wrong
 * on a line of its own. Selection is opt-in (the Queue's selection mode; the
 * Overview passes neither prop): `selected` sets data-selected, and with
 * `onSelect` a plain click selects instead of opening the drawer
 * (Cmd/Ctrl-click still opens). `also` adds a word to the second line (a
 * record's run of another quality names it: "AAC"); `region` leads it with
 * a region tag (views/region-tag.js), where the list shows one.
 * Callers that pass `defaultStorefront` avoid subscribing to AppContext.
 */
export const JobRow = memo(function JobRow(props) {
  if (props.defaultStorefront !== undefined) {
    return html`<${JobRowInner} ...${props} />`;
  }
  return html`<${JobRowWithApp} ...${props} />`;
});

/** Applies a batch of feed messages to a filtered job list. */
export function applyFeedToList(jobs, batch, filter, opts) {
  let next = jobs;
  for (const msg of batch) {
    if (msg.type === 'download_deleted') next = removeJob(next, msg.job_id);
    else if (msg.type === 'download_upserted' && msg.job) next = upsertJob(next, msg.job, filter, opts);
  }
  return next;
}
