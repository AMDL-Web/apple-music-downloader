// Settings › Processing rules: synchronous built-in output/tag transforms
// persisted in amdl.db. The same Add rule button opens the picker for both
// an empty list and a populated list.

import { html, useRef, useState } from '../ui/preact.js';
import {
  reorderedRules,
  ruleAffectsAlbumFolder,
  ruleSummaryLine,
  ruleJSON,
  withoutRule,
  withRule,
} from '../lib/rule-presets.js';
import { deleteRule, exportRules, putRule, reorderRules } from '../api.js';
import { primeStatus, refreshStatus } from '../ui/system-status.js';
import { Button, Notice, useApp, copyText } from '../ui/components.js';
import { ConfirmDialog } from '../ui/dialogs.js';
import { MenuButton } from '../ui/menu.js';
import { RuleSheet, useRuleCatalog } from './settings-rule-sheet.js';

function downloadJSON(filename, text) {
  const blob = new Blob([text.endsWith('\n') ? text : text + '\n'], { type: 'application/json' });
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = filename;
  anchor.click();
  setTimeout(() => URL.revokeObjectURL(url), 1000);
}

function exportRule(rule) {
  downloadJSON(`${rule.id}.json`, ruleJSON(rule));
}

function RuleMenu({ rule, label, disabled, onEdit, onDuplicate, onDelete }) {
  const app = useApp();
  const actions = {
    edit: onEdit,
    duplicate: onDuplicate,
    copy: () => copyText(app, ruleJSON(rule)),
    export: () => exportRule(rule),
    delete: onDelete,
  };
  return html`<${MenuButton}
    label=${`More actions for ${label}`}
    heading=${label}
    size="sm"
    className="rule-more"
    disabled=${disabled}
    items=${[
      { id: 'edit', label: 'Edit…' },
      { id: 'duplicate', label: 'Duplicate…' },
      { id: 'copy', label: 'Copy JSON' },
      { id: 'export', label: 'Export JSON' },
      { id: 'delete', label: 'Delete…' },
    ]}
    onChoose=${(id) => actions[id]()}
  />`;
}

function RuleRow({ rule, index, total, processors, offline, onMove, onSwitch, onEdit, onDuplicate, onDelete }) {
  const label = rule.name || rule.id;
  const summary = ruleSummaryLine(rule, processors);
  return html`<li class="settings-rule" data-off=${rule.enabled ? undefined : ''}>
    <div class="settings-rule-head">
      <span class="settings-rule-name">${label}</span>
    </div>
    <span class="settings-rule-sub" title=${summary}>${summary}</span>
    <div class="settings-rule-controls">
      <${Button}
        variant="ghost"
        size="sm"
        icon="chevron-up"
        className="rule-move"
        aria-label=${`Move ${label} up`}
        title=${`Move ${label} up`}
        disabled=${offline || index === 0}
        onClick=${() => onMove(-1)}
      />
      <${Button}
        variant="ghost"
        size="sm"
        icon="chevron-down"
        className="rule-move"
        aria-label=${`Move ${label} down`}
        title=${`Move ${label} down`}
        disabled=${offline || index === total - 1}
        onClick=${() => onMove(1)}
      />
      <label class="rule-switch">
        <input
          type="checkbox"
          role="switch"
          class="field-switch"
          aria-label=${`${label} on`}
          checked=${rule.enabled}
          disabled=${offline}
          onChange=${(e) => onSwitch(e.currentTarget.checked)}
        />
      </label>
      <${RuleMenu} rule=${rule} onDuplicate=${onDuplicate} label=${label} disabled=${offline} onEdit=${onEdit} onDelete=${onDelete} />
    </div>
  </li>`;
}

/**
 * Settings › Processing rules section body. `rulesData` is GET /api/v1/rules's
 * payload (undefined before it answers), `offline` disables writes.
 */
export function RulesPanel({ rulesData, offline }) {
  const app = useApp();
  const catalog = useRuleCatalog();
  const [sheet, setSheet] = useState(null);
  const [confirm, setConfirm] = useState(null);
  const [exporting, setExporting] = useState(false);
  const latest = useRef(rulesData);
  latest.current = rulesData;
  const writeSeq = useRef(new Map());
  const orderSeq = useRef(0);
  if (!rulesData) return null;

  const rules = Array.isArray(rulesData.rules) ? rulesData.rules : [];
  const showsCollisionNotice = rules.some((r) => ruleAffectsAlbumFolder(r));

  const failed = (what, err) => {
    app.toast({ message: `${what}: ${(err && err.message) || 'the server refused it'}`, role: 'danger' });
    refreshStatus('rules');
  };

  const setOne = async (rule, on) => {
    const seq = (writeSeq.current.get(rule.id) || 0) + 1;
    writeSeq.current.set(rule.id, seq);
    primeStatus('rules', withRule(latest.current, { ...rule, enabled: on }));
    try {
      const updated = await putRule(rule.id, { enabled: on });
      if (writeSeq.current.get(rule.id) !== seq) return;
      primeStatus('rules', withRule(latest.current, updated));
    } catch (err) {
      if (writeSeq.current.get(rule.id) !== seq) return;
      failed(`${rule.name || rule.id} did not change`, err);
    }
  };

  const move = async (index, delta) => {
    const target = index + delta;
    if (target < 0 || target >= rules.length) return;
    const ids = rules.map((r) => r.id);
    [ids[index], ids[target]] = [ids[target], ids[index]];
    const seq = ++orderSeq.current;
    primeStatus('rules', reorderedRules(latest.current, ids));
    try {
      const updated = await reorderRules(ids);
      if (orderSeq.current !== seq) return;
      primeStatus('rules', updated);
    } catch (err) {
      if (orderSeq.current !== seq) return;
      failed('Rules did not reorder', err);
    }
  };

  const remove = async () => {
    const { id, label } = confirm;
    setConfirm({ id, label, busy: true });
    try {
      await deleteRule(id);
      primeStatus('rules', withoutRule(latest.current, id));
      setConfirm(null);
      app.toast({ message: `Deleted ${label}` });
      requestAnimationFrame(() => document.querySelector('.rules-add')?.focus({ preventScroll: true }));
    } catch (err) {
      setConfirm(null);
      failed(`${label} was not deleted`, err);
    }
  };

  const saved = (rule) => {
    primeStatus('rules', withRule(latest.current, rule));
    setSheet(null);
  };

  const imported = (added) => {
    if (Array.isArray(added) && added.length) {
      let next = latest.current;
      for (const r of added) next = withRule(next, r);
      primeStatus('rules', next);
    }
    refreshStatus('rules');
    setSheet(null);
    const n = Array.isArray(added) ? added.length : 0;
    app.toast({ message: `Imported ${n} ${n === 1 ? 'rule' : 'rules'}` });
  };

  const exportAll = async () => {
    if (exporting) return;
    setExporting(true);
    try {
      const bundle = await exportRules();
      downloadJSON('amdl-rules-bundle.json', JSON.stringify(bundle, null, 2));
    } catch (err) {
      failed('Could not export rules', err);
    } finally {
      setExporting(false);
    }
  };

  return html`<div class="rules-panel">
    <p class="rules-intro">Transform output paths and embedded tags before files are saved.</p>
    ${rules.length
      ? html`<ul class="settings-rules" aria-label="Processing rules">
          ${rules.map(
            (r, i) => html`<${RuleRow}
              key=${r.id}
              rule=${r}
              index=${i}
              total=${rules.length}
              processors=${catalog.processors}
              offline=${offline}
              onMove=${(delta) => move(i, delta)}
              onSwitch=${(on) => setOne(r, on)}
              onEdit=${() => setSheet({ editing: r })}
              onDuplicate=${() => {
                const name = [...(r.name || r.id || '')].slice(0, 73).join('') + ' (copy)';
                setSheet({ start: { title: 'Duplicate rule', document: { ...r, name }, enabled: r.enabled } });
              }}
              onDelete=${() => setConfirm({ id: r.id, label: r.name || r.id })}
            />`,
          )}
        </ul>`
      : null}
    <div class="rules-add-row">
      <${Button} icon="plus" className="rules-add" disabled=${offline} onClick=${() => setSheet({})}>Add rule</${Button}>
      ${rules.length > 0
        ? html`<${Button}
            variant="ghost"
            icon="download"
            className="rules-export"
            disabled=${offline || exporting}
            onClick=${exportAll}
          >Export all</${Button}>`
        : null}
    </div>
    ${showsCollisionNotice
      ? html`<div class="rules-collision-note">
          <${Notice} role="neutral" icon="info">
            Same-name albums auto-append [AlbumId] to avoid folder collisions.
          </${Notice}>
        </div>`
      : null}
    ${sheet
      ? html`<${RuleSheet}
          rules=${rules}
          editing=${sheet.editing}
          start=${sheet.start}
          catalog=${catalog}
          onSaved=${saved}
          onImported=${imported}
          onClose=${() => setSheet(null)}
        />`
      : null}
    ${confirm
      ? html`<${ConfirmDialog}
          title=${`Delete “${confirm.label}”?`}
          confirmLabel="Delete"
          busyLabel="Deleting…"
          danger
          busy=${Boolean(confirm.busy)}
          onConfirm=${remove}
          onCancel=${() => setConfirm(null)}
        >It is removed from amdl.db and stops applying to new downloads.</${ConfirmDialog}>`
      : null}
  </div>`;
}
