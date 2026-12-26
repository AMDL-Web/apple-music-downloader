// Settings action blocks that are not config fields: library sync's "Start
// over from now" and the configuration file (saved to a file, Reload).

import { html, useRef, useState } from '../ui/preact.js';
import { useMountedRef } from '../ui/hooks.js';
import { flattenConfig, diffConfig, reloadSummary, splitReloadError, portableImportSummary } from '../lib/settings-draft.js';
import { resetLibrarySync, reloadConfig, exportConfig, importConfig, logExportUrl, updateAccount } from '../api.js';
import { count } from '../lib/format.js';
import { librarySyncLines, applyAccountPatch } from '../lib/accounts.js';
import { useApp, Button, LinkButton, Icon, Notice } from '../ui/components.js';
import { ConfirmDialog } from '../ui/dialogs.js';
import { invalidateStatus, primeStatus, refreshStatus } from '../ui/system-status.js';

const plural = (n, one, many) => `${count(n)} ${n === 1 ? one : many}`;

/**
 * "Start over from now" (POST /library-sync/reset, which clears the anchor),
 * offered only once a check has recorded the library of the default account,
 * the one the reset clears (`sync` is the GET /library-sync answer, whose
 * first account is the default).
 */
export function SyncResetAction({ sync, disabled }) {
  const app = useApp();
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState(null);
  const first = sync && Array.isArray(sync.accounts) ? sync.accounts[0] : null;
  if (!first || !(first.anchor_size > 0)) return null;
  const reset = async () => {
    setBusy(true);
    setError(null);
    try {
      const res = await resetLibrarySync();
      app.toast({ message: `Automatic downloads restart: forgot ${plural(res.cleared, 'track', 'tracks')}`, role: 'success' });
      setAsking(false);
      invalidateStatus(['librarySync']);
    } catch (e) {
      setError(e);
    } finally {
      setBusy(false);
    }
  };
  return html`<div class="settings-actions" data-action="sync-reset">
    <span class="settings-actions-label">Start over from now</span>
    <${Button} variant="secondary" className="sync-reset" onClick=${disabled ? undefined : () => setAsking(true)} aria-disabled=${disabled ? 'true' : undefined} title=${disabled ? 'Offline' : undefined}>Start Over…</${Button}>
    ${asking
      ? html`<${ConfirmDialog}
          title="Restart automatic downloads from now?"
          confirmLabel=${error ? 'Try again' : 'Start Over'}
          busyLabel="Starting over…"
          danger
          busy=${busy}
          onConfirm=${reset}
          onCancel=${() => {
            setAsking(false);
            setError(null);
          }}
        >
          <p>Albums you added before now won't be downloaded.</p>
          ${error ? html`<${Notice} role="danger" icon="circle-x">${error.message}</${Notice}>` : null}
        </${ConfirmDialog}>`
      : null}
  </div>`;
}

/** One short line per account: "name · region", what its check last saw, and an auto-download toggle. */
export function SyncAccountLines({ sync, accounts = null, disabled = false }) {
  const app = useApp();
  const live = useMountedRef();
  const [busy, setBusy] = useState({});
  const lines = librarySyncLines(sync, accounts);
  if (!lines.length) return null;
  const toggle = async (line, next) => {
    if (disabled || !line.editable || busy[line.id] !== undefined) return;
    setBusy((prev) => ({ ...prev, [line.id]: next }));
    try {
      const updated = await updateAccount(line.id, { library_sync: next });
      if (accounts && updated && updated.id) {
        primeStatus('accounts', applyAccountPatch(accounts, updated));
      }
      await Promise.all([refreshStatus('accounts'), refreshStatus('librarySync')]).catch(() => {});
    } catch (e) {
      if (live.current) app.toast({ message: `Couldn't update automatic downloads for ${line.label}: ${(e && e.message) || 'the request failed'}`, role: 'danger' });
    } finally {
      if (live.current) {
        setBusy((prev) => {
          const copy = { ...prev };
          delete copy[line.id];
          return copy;
        });
      }
    }
  };
  return html`<ul class="account-rows" aria-label="Automatic downloads by account">
    ${lines.map((l) => {
      const checked = busy[l.id] !== undefined ? busy[l.id] : l.enabled;
      const switchId = `sync-account-${l.id.replace(/[^a-z0-9_-]+/gi, '-')}`;
      const locked = disabled || !l.editable || busy[l.id] !== undefined;
      const rowDisabled = l.accountKnown && !l.accountEnabled;
      const lockedTitle = !l.accountKnown
        ? 'Loading account status…'
        : !l.accountEnabled
          ? 'Enable this account in Account settings to change automatic downloads'
          : undefined;
      return html`<li key=${l.id} class=${rowDisabled ? 'account-row is-disabled' : 'account-row'} data-account=${l.id}>
        <label class="account-name" for=${switchId}>
          <span class="mono">${l.label}</span> · <span data-role=${l.role}>${l.text}</span>
        </label>
        <input
          id=${switchId}
          type="checkbox"
          role="switch"
          class="field-switch"
          checked=${checked}
          disabled=${locked}
          title=${lockedTitle}
          aria-label=${`Auto-download new albums for ${l.label}`}
          onChange=${(e) => toggle(l, e.currentTarget.checked)}
        />
      </li>`;
    })}
  </ul>`;
}

/**
 * One-click sanitized diagnostic bundle download (GET /api/v1/logs/export?format=zip)
 * containing background debug logs, system snapshot, redacted config, and recent failures.
 */
export function LogExportAction({ disabled }) {
  return html`<div class="settings-actions" data-action="log-export">
    <span class="settings-actions-label">Diagnostic bundle</span>
    ${disabled
      ? html`<${Button} variant="secondary" icon="download" aria-disabled="true" title="Offline">Export Logs</${Button}>`
      : html`<${LinkButton} variant="secondary" icon="download" href=${logExportUrl({ format: 'zip' })} download>Export Logs</${LinkButton}>`}
  </div>`;
}

/**
 * Where the settings live: whether PUT writes them to amdl.db, the optional
 * config.yaml override path, the last reload error, and Reload (POST
 * /config/reload). onReloaded gets the ConfigResponse.
 */
export function ConfigFilePanel({ persisted, configPath = '', reloadError, dirty, base, onReloaded, disabled }) {
  const app = useApp();
  const [busy, setBusy] = useState(false);
  const [portableBusy, setPortableBusy] = useState('');
  const [portableStatus, setPortableStatus] = useState(null);
  const fileInputRef = useRef(null);
  // What the last Reload did, kept on the page: {role, text} or null.
  const [outcome, setOutcome] = useState(null);
  // Counts the reloads made here, so an unchanged failure is announced again
  // (and the warning is not, when the panel is shown again later).
  const [tries, setTries] = useState(0);
  const handleExport = async () => {
    if (portableBusy || disabled) return;
    setPortableBusy('export');
    setPortableStatus(null);
    try {
      const data = await exportConfig();
      const text = `${JSON.stringify(data, null, 2)}\n`;
      const blob = new Blob([text], { type: 'application/json;charset=utf-8' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url;
      a.download = 'amdl-config.json';
      document.body.appendChild(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 60000);
      setPortableStatus({ role: 'success', text: 'Exported amdl-config.json' });
    } catch (e) {
      setPortableStatus({ role: 'danger', text: e.message || 'Export failed' });
    } finally {
      setPortableBusy('');
    }
  };
  const handleImportClick = () => {
    if (portableBusy || disabled || !fileInputRef.current) return;
    fileInputRef.current.value = '';
    fileInputRef.current.click();
  };
  const handleFileChange = async (ev) => {
    const file = ev.target && ev.target.files && ev.target.files[0];
    if (!file) return;
    setPortableBusy('import');
    setPortableStatus(null);
    try {
      const raw = await file.text();
      const res = await importConfig(raw);
      onReloaded(res);
      const sum = portableImportSummary(res);
      setPortableStatus(sum);
      app.toast({ message: sum.text, role: sum.role === 'warning' ? 'info' : 'success' });
    } catch (e) {
      setPortableStatus({ role: 'danger', text: e.message || 'Import failed' });
    } finally {
      setPortableBusy('');
    }
  };
  const reload = async () => {
    if (busy) return;
    setBusy(true);
    setOutcome(null);
    try {
      const res = await reloadConfig();
      onReloaded(res);
      setTries((n) => n + 1);
      // A file that could not be used is the warning under the button
      // (reloadError, which also survives leaving the page): said once.
      if (!res.reload_error) {
        const sum = reloadSummary(diffConfig(base, flattenConfig(res.config)));
        setOutcome({ role: 'success', text: sum.long });
        app.toast({ message: sum.short, role: 'success' });
      }
    } catch (e) {
      setOutcome({ role: 'danger', text: `Reload failed: ${e.message}` });
    } finally {
      setBusy(false);
    }
  };
  const portableSub = portableStatus ? portableStatus.text : 'Transfers preferences without local paths or credentials';
  return html`<div class="settings-panel" data-panel="config-file">
    <dl class="fact-list">
      <div class="fact-row" data-fact="persisted" data-role=${persisted ? undefined : 'warning'}>
        <dt class="fact-row-text"><span class="fact-row-label">Storage</span></dt>
        <dd class="fact-row-value">
          ${persisted ? null : html`<${Icon} name="triangle-alert" size="sm" />`}
          <span class="fact-row-text-value">${persisted ? 'Saved in amdl.db' : 'Not persisted: saved changes last until a restart'}</span>
        </dd>
      </div>
    </dl>
    <div class="settings-actions" data-action="config-portable">
      <div class="settings-actions-copy">
        <span class="settings-actions-title">Portable configuration</span>
        <span class="settings-actions-sub" data-role=${portableStatus ? portableStatus.role : undefined} title=${portableSub}>${portableSub}</span>
      </div>
      <div class="settings-actions-buttons">
        <input ref=${fileInputRef} type="file" accept=".json,application/json" style="display:none" onChange=${handleFileChange} aria-hidden="true" tabindex="-1" />
        <${Button}
          variant="secondary"
          room=${['Export', 'Exporting…']}
          onClick=${handleExport}
          aria-disabled=${portableBusy || disabled ? 'true' : undefined}
          title=${disabled ? 'Offline' : undefined}
        >${portableBusy === 'export' ? 'Exporting…' : 'Export'}</${Button}>
        <${Button}
          variant="secondary"
          room=${['Import', 'Importing…']}
          onClick=${handleImportClick}
          aria-disabled=${portableBusy || disabled ? 'true' : undefined}
          title=${disabled ? 'Offline' : undefined}
        >${portableBusy === 'import' ? 'Importing…' : 'Import'}</${Button}>
      </div>
    </div>
    <div class="settings-actions" data-action="config-reload">
      <span class="settings-actions-label">${dirty ? 'Your unsaved changes stay pending' : (configPath || 'amdl.db')}</span>
      <${Button}
        variant="secondary"
        icon="rotate"
        room=${[configPath ? 'Reload from file' : 'Reload config', 'Reloading…']}
        className="config-reload"
        onClick=${disabled ? undefined : reload}
        aria-disabled=${busy || disabled ? 'true' : undefined}
        title=${disabled ? 'Offline' : undefined}
      >${busy ? 'Reloading…' : (configPath ? 'Reload from file' : 'Reload config')}</${Button}>
    </div>
    ${outcome
      ? html`<div class="config-outcome" role=${outcome.role === 'success' ? undefined : 'alert'}>
          <${Notice} role=${outcome.role} icon=${outcome.role === 'danger' ? 'circle-x' : 'circle-check'}>${outcome.text}</${Notice}>
        </div>`
      : reloadError
        ? html`<${ReloadError} key=${tries} message=${reloadError} announce=${tries > 0} />`
        : null}
  </div>`;
}

/**
 * The config file could not be used: the parser's reason, and the server's path
 * behind a details line. Only a reload made on this panel (`announce`) is an
 * alert; the warning shown again after leaving and returning is plain content.
 */
function ReloadError({ message, announce }) {
  const { reason, file } = splitReloadError(message);
  return html`<div class="config-outcome" role=${announce ? 'alert' : undefined}>
    <${Notice} role="warning" icon="triangle-alert">
      The config file could not be used, so the previous settings stay active.
      ${reason ? html`<span class="mono small wrap-any settings-reload-error">${reason}</span>` : null}
      ${file ? html`<details class="account-error-details"><summary>Which file</summary><span class="mono small wrap-any account-error-detail">${file}</span></details>` : null}
    </${Notice}>
  </div>`;
}
