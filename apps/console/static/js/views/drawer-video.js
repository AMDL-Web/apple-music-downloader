// One video, one file. The record drawer and the drawer of an individual
// run use the same stage, failure, file and activity views.
import { html, useEffect, useState } from '../ui/preact.js';
import { getRecord } from '../api.js';
import { jobFacts, trackLength, typeLabel, releaseYear } from '../lib/format.js';
import { videoState, videoSpecs } from '../lib/music-video.js';
import { itemStatusView, isPausedRun } from '../lib/status.js';
import { stagePercent } from '../lib/jobview.js';
import { useClock } from '../ui/hooks.js';
import { useJobRate } from '../ui/job-rate.js';
import { Artwork, CopyButton, ErrorNote, JobProgress, StageTrack, StatusText, useApp } from '../ui/components.js';
import { Activity, FailureNotice } from './drawer-info.js';
import { useDrawerDetail } from './drawer-detail.js';

export function VideoArt({ url, bg }) {
  return html`<${Artwork} url=${url} bg=${bg} wide px=${960} widths=${[320, 480, 640, 960, 1280]} sizes="(max-width: 519px) 92vw, 480px" className="video-still" eager />`;
}

export function videoMeta(source, item) {
  return [typeLabel('music-video'), releaseYear(source), trackLength(source.duration_ms || item?.duration_ms)].filter(Boolean).join(' · ');
}

function Transfer({ detail }) {
  const { job, items } = detail;
  const item = items[0];
  const now = useClock(item?.wait_notice ? 1000 : 0);
  const rate = useJobRate(job, items);
  const view = item && itemStatusView(item, now);
  const note = view?.wait?.text || [view?.retry, rate.avg, rate.left].filter(Boolean).join(' · ');
  return html`<div class="video-transfer">
    ${item
      ? html`<div class="video-stage">
          <${StatusText} view=${view} />
          <span class="muted" title=${view.wait?.detail || note}>${note}</span>
          <span class="num">${stagePercent(item)}</span>
        </div>
        <${StageTrack} item=${item} />`
      : html`<${JobProgress} job=${job} />`}
  </div>`;
}

function VideoPanel({ record, detail, historical, children }) {
  const { live, error, file } = videoState(record, detail, historical);
  const job = detail?.job;
  const region = historical ? job.storefront : record.pinned_storefront || record.storefront_read;
  const took = job && (historical || file?.last_job_id === job.id) ? jobFacts(job).took : '';
  const facts = [videoSpecs(file), took, region?.toUpperCase()].filter(Boolean).join(' · ');
  return html`<section class="drawer-section video-panel" aria-label="Download">
    ${live || error || file ? html`<div class="video-state">
      ${live && detail ? html`<${Transfer} detail=${detail} />`
        : error ? html`<${FailureNotice} error=${error} />`
        : file ? html`<h3 class="section-title">File information</h3>
            ${facts ? html`<p class="video-facts num">${facts}</p>` : null}
            ${file.path ? html`<div class="drawer-files">
              <code class="drawer-files-dir mono" title=${file.path}>${file.path}</code>
              <${CopyButton} text=${file.path} label="Copy file path" />
            </div>` : null}` : null}
    </div>` : null}
    ${children}
    ${detail ? html`<${Activity} items=${detail.items} activity=${detail.activity} paused=${isPausedRun(job)} />` : null}
  </section>`;
}

// JobItem carries quality_label, size, codec and path directly. Fall back to
// reading the owning record only for historical runs written before
// quality_label was stored on run_items.
export function VideoJob({ detail, children }) {
  const { job, items } = detail;
  const item = items?.[0];
  const needRecord = Boolean(job.resource && job.status === 'completed' && !item?.quality_label);
  const [record, setRecord] = useState(null);
  const [error, setError] = useState(null);
  const [stamp, setStamp] = useState(0);
  useEffect(() => {
    if (!needRecord) {
      setRecord(null);
      setError(null);
      return;
    }
    let live = true;
    getRecord('music-videos', job.resource.id).then(
      (r) => { if (live) { setRecord(r); setError(null); } },
      (e) => { if (live && e.status !== 404) setError(e); },
    );
    return () => { live = false; };
  }, [job.id, job.status, needRecord, stamp]);
  return html`<${VideoPanel} record=${record} detail=${detail} historical>
    ${error ? html`<${ErrorNote} title="Couldn't load file quality" error=${error} onRetry=${() => setStamp((n) => n + 1)} />` : null}
    ${children}
  </${VideoPanel}>`;
}

function VideoRun({ jobId, record, children }) {
  const { detail, error, refetch } = useDrawerDetail({ jobId, app: useApp() });
  return html`<${VideoPanel} record=${record} detail=${detail}>
    ${children}
    ${error ? html`<${ErrorNote} title="Couldn't load this run" error=${error} onRetry=${refetch} />` : null}
  </${VideoPanel}>`;
}

export function VideoRecord({ jobId, record, children }) {
  return jobId
    ? html`<${VideoRun} key=${jobId} jobId=${jobId} record=${record}>${children}</${VideoRun}>`
    : html`<${VideoPanel} record=${record}>${children}</${VideoPanel}>`;
}
