// Activity -> Done header bar: verify stored files on disk (GET/POST
// /api/v1/library/check) and re-download any files marked missing
// (POST /api/v1/library/reset).

import { html, useState, useEffect } from '../ui/preact.js';
import { resetRecords, getLibraryCheck, startLibraryCheck } from '../api.js';
import { diskCheckView, isCheckRunning } from '../lib/library-actions.js';
import { count } from '../lib/format.js';
import { useApp, Icon, Button, RelTime } from '../ui/components.js';
import { ConfirmDialog } from '../ui/dialogs.js';

const CHECK_POLL_MS = 1200;

/** Props: summary (GET /library/summary), onChanged() after a reset or finished check. */
export function MissingBar({ summary, onChanged }) {
  const app = useApp();
  const [busyReset, setBusyReset] = useState(false);
  const [starting, setStarting] = useState(false);
  const [forceAsk, setForceAsk] = useState(false);
  const [liveCheck, setLiveCheck] = useState(null);

  const check = liveCheck || (summary && summary.check) || null;
  const running = isCheckRunning(check);
  const missing = summary
    ? (summary.albums.flags.missing || 0) + (summary.playlists.flags.missing || 0) + ((summary.music_videos && summary.music_videos.flags && summary.music_videos.flags.missing) || 0)
    : 0;
  const totalRecords = summary
    ? (summary.albums.total || 0) + (summary.playlists.total || 0) + ((summary.music_videos && summary.music_videos.total) || 0)
    : 0;

  // Keep live check synchronized with feed check_updated events.
  useEffect(() => {
    if (!app || !app.subscribeFeed) return undefined;
    return app.subscribeFeed((batch) => {
      for (const m of batch) {
        if (m.type === 'check_updated' && m.check) {
          setLiveCheck(m.check);
          if (m.check.finished_at && onChanged) onChanged();
        }
      }
    });
  }, [app, onChanged]);

  // Poll while a disk check is actively running in case feed updates are coalesced.
  useEffect(() => {
    if (!running) return undefined;
    let active = true;
    const t = setInterval(async () => {
      try {
        const res = await getLibraryCheck();
        if (!active || !res || !res.check) return;
        setLiveCheck(res.check);
        if (res.check.finished_at && onChanged) onChanged();
      } catch {
        // Ignore transient poll failure; feed or next tick will recover.
      }
    }, CHECK_POLL_MS);
    return () => {
      active = false;
      clearInterval(t);
    };
  }, [running, onChanged]);

  // Clear local override once summary catches up to a newer/equal check.
  useEffect(() => {
    if (!liveCheck || !summary || !summary.check) return;
    if (summary.check.id >= liveCheck.id && summary.check.finished_at) setLiveCheck(null);
  }, [summary, liveCheck]);

  if (!missing && !running && !totalRecords && !check) return null;

  const runCheck = async (force = false) => {
    if (starting || running) return;
    setStarting(true);
    try {
      const res = await startLibraryCheck(force ? { force: true } : {});
      if (res && res.check) setLiveCheck(res.check);
      setForceAsk(false);
    } catch (e) {
      if (e && e.code === 'check_running') {
        try {
          const cur = await getLibraryCheck();
          if (cur && cur.check) setLiveCheck(cur.check);
        } catch {}
      } else {
        app.toast({ message: `Couldn't start disk check: ${(e && e.message) || 'the request failed'}`, role: 'danger' });
      }
    } finally {
      setStarting(false);
    }
  };

  const downloadMissing = async () => {
    setBusyReset(true);
    try {
      const r = await resetRecords({ what: 'audio', filter: { flag: ['missing'] } });
      app.toast({ message: `Reset the missing files of ${count(r.reset)} ${r.reset === 1 ? 'record' : 'records'}`, role: 'success' });
      if (app.recordsChanged) app.recordsChanged();
    } catch (e) {
      app.toast({ message: `Couldn't download them: ${(e && e.message) || 'the request failed'}`, role: 'danger' });
    }
    setBusyReset(false);
    onChanged();
  };

  const view = diskCheckView({ check, missingCount: missing });
  const checking = running || starting;

  return html`<div class="card library-check" data-section="missing" data-role=${view.role}>
    <div class="card-body library-check-body">
      <span class="library-check-text">
        ${checking ? html`<span class="pulse" aria-hidden="true"></span>` : html`<${Icon} name=${view.aborted ? 'triangle-alert' : 'hard-drive'} />`}
        <span>
          ${view.finishedAt
            ? html`${view.text} · <${RelTime} value=${view.finishedAt} />`
            : view.text}
        </span>
      </span>
      <span class="library-check-actions">
        ${view.aborted
          ? html`<${Button} variant="secondary" size="sm" disabled=${checking} onClick=${() => setForceAsk(true)}>Force check…</${Button}>`
          : null}
        ${missing > 0
          ? html`<${Button} variant="primary" size="sm" icon="download" room=${['Download missing', 'Resetting…']} disabled=${busyReset} onClick=${downloadMissing}>Download ${count(missing)} missing</${Button}>`
          : null}
        <${Button}
          variant="secondary"
          size="sm"
          icon="hard-drive"
          room=${['Check files', 'Checking…']}
          disabled=${checking}
          aria-busy=${checking ? 'true' : undefined}
          onClick=${() => runCheck(false)}
        >${checking ? 'Checking…' : 'Check files'}</${Button}>
      </span>
    </div>
    ${forceAsk
      ? html`<${ConfirmDialog}
          title="Force mark missing files?"
          confirmLabel="Force check"
          busyLabel="Starting…"
          danger
          busy=${starting}
          onConfirm=${() => runCheck(true)}
          onCancel=${() => setForceAsk(false)}
        >
          <p>More than half of your tracks could not be found on disk. Confirm your storage volume is mounted before forcing missing marks.</p>
        </${ConfirmDialog}>`
      : null}
  </div>`;
}
