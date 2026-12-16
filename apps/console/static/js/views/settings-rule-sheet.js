// Settings › Processing rules: add/edit sheet (GET /api/v1/rules/catalog,
// PUT /api/v1/rules/{id}, POST /api/v1/rules/preview). Mirrors the rhythm of
// settings-hook-sheet.js with dynamic processor fields, conditional show_when
// controls, and a live sample preview including automatic [AlbumId] collision
// disambiguation.

import { html, useEffect, useRef, useState } from '../ui/preact.js';
import {
  conditionLabel,
  editRuleSteps,
  insertRuleStep,
  fieldAvailable,
  actionAffectsAlbumFolder,
  variableLabel,
  parseMultiChoice,
  ruleChoiceLabel,
  ruleFieldVisible,
  ruleGridCols,
  ruleGroups,
  rulePreviewDraft,
  ruleWrite,
  toggleMultiChoice,
} from '../lib/rule-presets.js';
import { getRuleCatalog, previewRules, putRule } from '../api.js';
import { Button, ErrorNote, Icon, Segmented } from '../ui/components.js';
import { Dialog } from '../ui/dialogs.js';
import { useMedia } from '../ui/hooks.js';

let catalogCache = null;
const CUSTOM = { name: 'Custom rule' };

/** GET /api/v1/rules/catalog once per tab: {processors, error, retry}. */
export function useRuleCatalog() {
  const [state, setState] = useState(() => catalogCache || {});
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (catalogCache) return undefined;
    let live = true;
    getRuleCatalog().then(
      (res) => {
        catalogCache = res;
        if (live) setState(catalogCache);
      },
      (error) => live && setState({ error }),
    );
    return () => {
      live = false;
    };
  }, [attempt]);
  return { ...state, retry: () => (setState({}), setAttempt((n) => n + 1)) };
}

/** Balanced processor picker grouped by kind; `onPick(processor)`. */
export function RuleProcessorGrid({ processors, error, onRetry, onPick, disabled, scope = 'page' }) {
  if (error) return html`<${ErrorNote} title="Couldn't load the rule types" error=${error} onRetry=${onRetry} />`;
  if (!processors) return null;
  return html`<div class="rule-presets">
    <div>
      <${Button} icon="plus" onClick=${() => onPick(CUSTOM)} disabled=${disabled}>Custom rule</${Button}>
    </div>
    ${ruleGroups(processors).map(
      (g) => html`<div key=${g.id} class="rule-preset-group" role="group" aria-labelledby=${`rule-kind-${scope}-${g.id}`}>
        <span class="rule-preset-label" id=${`rule-kind-${scope}-${g.id}`}>${g.label}</span>
        <div class="rule-preset-grid" style=${{ '--cols': String(ruleGridCols(g.processors.length)) }}>
          ${g.processors.map(
            (p) => html`<${Button}
              key=${p.id}
              className="rule-preset"
              data-processor=${p.id}
              title=${p.description || undefined}
              disabled=${disabled}
              onClick=${() => onPick(p)}
            >${p.name}</${Button}>`,
          )}
        </div>
      </div>`,
    )}
  </div>`;
}

const MONO_FIELD_KEYS = new Set(['pattern', 'replacement', 'tag_key', 'target_key', 'value', 'separator', 'template']);

function RuleField({ index, processor, field, value, onChange, variables }) {
  const id = `rule-${index}-${processor.id}-${field.key}`;
  const input = useRef(null);
  const insert = (e) => {
    const el = input.current;
    const token = `{${e.currentTarget.value}}`;
    e.currentTarget.value = '';
    el.setRangeText(token, el.selectionStart, el.selectionEnd, 'end');
    onChange(el.value);
    el.focus();
  };
  if (field.type === 'multi_choice') {
    const selected = parseMultiChoice(value);
    return html`<div class="form-row">
      <span class="field-label" id=${`${id}-label`}>${field.label}</span>
      <div class="check-group" role="group" aria-labelledby=${`${id}-label`}>
        ${(field.choices || []).map(
          (c) => html`<label key=${c} class="check" data-choice=${c}>
            <input
              type="checkbox"
              checked=${selected.includes(c)}
              onChange=${() => onChange(toggleMultiChoice(value, c, field.choices))}
            />
            <span>${ruleChoiceLabel(field.key, c).trim()}</span>
          </label>`,
        )}
      </div>
    </div>`;
  }
  if (field.type === 'choice' && Array.isArray(field.choices) && field.choices.length) {
    const options = field.choices.map((c) => ({ value: c, label: ruleChoiceLabel(field.key, c) }));
    if (options.length <= 3) {
      return html`<div class="form-row">
        <span class="field-label" id=${`${id}-label`}>${field.label}</span>
        <${Segmented} label=${field.label} options=${options} value=${value} onChange=${onChange} />
      </div>`;
    }
    return html`<div class="form-row">
      <label class="field-label" for=${id}>${field.label}</label>
      <select id=${id} class="select" value=${value} onChange=${(e) => onChange(e.currentTarget.value)}>
        ${options.map((o) => html`<option key=${o.value} value=${o.value}>${o.label}</option>`)}
      </select>
    </div>`;
  }
  const template = field.key === 'template';
  return html`<div class="form-row" data-key=${field.key}>
    <label class="field-label" for=${id}>${field.label}</label>
    <div class="rule-text">
      <input
        id=${id}
        ref=${input}
        type="text"
        class=${MONO_FIELD_KEYS.has(field.key) ? 'field-input mono' : 'field-input'}
        placeholder=${field.placeholder || ''}
        value=${value}
        autocomplete="off"
        autocapitalize="off"
        spellcheck="false"
        onInput=${(e) => onChange(e.currentTarget.value)}
      />
      ${template && html`<select class="select" aria-label="Insert variable" value="" onChange=${insert}>
        <option value="" disabled>Insert variable</option>
        ${variables.map((v) => html`<option key=${v} value=${v}>${variableLabel(v)}</option>`)}
      </select>`}
    </div>
  </div>`;
}

function RulePreviewBox({ preview, error, conditional, pending }) {
  const changed = preview && Array.isArray(preview.changed_tags) ? preview.changed_tags : [];
  const beforeTags = (preview && preview.before_tags) || {};
  const afterTags = (preview && preview.after_tags) || {};
  const folderChanged = Boolean(preview && preview.before_album_folder !== preview.after_album_folder);
  const fileChanged = Boolean(
    preview && preview.before_track_file && preview.after_track_file && preview.before_track_file !== preview.after_track_file,
  );
  const hasAnyChange = Boolean(preview && (folderChanged || fileChanged || changed.length > 0 || preview.collision_folder));

  return html`<section class="rule-preview" tabindex="0" aria-busy=${pending} aria-labelledby="rule-preview-heading">
    <h3 class="rule-preview-heading" id="rule-preview-heading">Live preview
      ${conditional && !pending && typeof preview?.matched === 'boolean' && html`<span>${preview.matched ? 'Sample matches' : 'Sample does not match'}</span>`}
    </h3>
    ${error
      ? html`<p class="rule-preview-error" role="status">${error}</p>`
      : !preview
        ? html`<p class="rule-preview-empty">Updating preview…</p>`
        : !hasAnyChange
          ? html`<p class="rule-preview-empty">No changes on sample track</p>`
          : html`<dl class="rule-preview-rows">
              ${folderChanged
                ? html`<div class="rule-preview-row">
                    <dt>Album folder</dt>
                    <dd class="mono">
                      <span class="rule-preview-before">${preview.before_album_folder}</span>
                      <span class="rule-preview-arrow" aria-hidden="true">→</span>
                      <span class="rule-preview-after">${preview.after_album_folder}</span>
                    </dd>
                  </div>`
                : null}
              ${fileChanged
                ? html`<div class="rule-preview-row">
                    <dt>Track file</dt>
                    <dd class="mono">
                      <span class="rule-preview-before">${preview.before_track_file}</span>
                      <span class="rule-preview-arrow" aria-hidden="true">→</span>
                      <span class="rule-preview-after">${preview.after_track_file}</span>
                    </dd>
                  </div>`
                : null}
              ${preview.collision_folder
                ? html`<div class="rule-preview-row" data-collision="">
                    <dt>If colliding</dt>
                    <dd class="mono">
                      <span class="rule-preview-collision">${preview.collision_folder}</span>
                    </dd>
                  </div>`
                : null}
              ${changed.map((k) => {
                const before = beforeTags[k];
                const after = afterTags[k];
                return html`<div key=${k} class="rule-preview-row">
                  <dt class="mono">${k}</dt>
                  <dd class="mono">
                    ${before
                      ? html`<span class="rule-preview-before">${before}</span><span class="rule-preview-arrow" aria-hidden="true">→</span>`
                      : null}
                    <span class="rule-preview-after">${after || '—'}</span>
                  </dd>
                </div>`;
              })}
            </dl>`}
    ${preview?.collision_folder
      ? html`<p class="rule-preview-note">
          <${Icon} name="info" size="sm" />
          <span>Same-name albums auto-append [AlbumId] to avoid folder collisions.</span>
        </p>`
      : null}
  </section>`;
}

/**
 * Props: rules (GET /api/v1/rules's list), editing (existing Rule or undefined),
 * processor (chosen Processor when adding, or null to show picker), catalog
 * (useRuleCatalog() state), onSaved(rule), onClose().
 */
export function RuleSheet({ rules, editing, processor: startProcessor, catalog, onSaved, onClose }) {
  const phone = useMedia('(max-width: 639px)');
  if (catalog.error) return html`<${Dialog} name="rule" onClose=${onClose} labelledBy="rule-sheet-title">
    <h2 id="rule-sheet-title">Processing rules</h2>
    <${ErrorNote} title="Couldn't load the rule types" error=${catalog.error} onRetry=${catalog.retry} />
    <${Button} onClick=${onClose}>Close</${Button}>
  </${Dialog}>`;
  if (!catalog.processors) return html`<${Dialog} name="rule" onClose=${onClose} labelledBy="rule-sheet-title">
    <h2 id="rule-sheet-title">Loading rules…</h2>
    <${Button} onClick=${onClose}>Close</${Button}>
  </${Dialog}>`;
  return html`<${RuleEditor} rules=${rules} editing=${editing} startProcessor=${startProcessor} catalog=${catalog} onSaved=${onSaved} onClose=${onClose} phone=${phone} />`;
}

function RuleEditor({ rules, editing, startProcessor, catalog, onSaved, onClose, phone }) {
  const [d, setD] = useState(() => initSheet(editing, startProcessor, catalog.processors));
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [preview, setPreview] = useState(null);
  const [previewErr, setPreviewErr] = useState('');
  const [settled, setSettled] = useState('');
  const body = useRef(null);

  const picking = !d;
  const missing = d?.steps.find((s) => s.missing);
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    const title = document.getElementById('rule-sheet-title');
    if (title) title.focus({ preventScroll: true });
    if (body.current) body.current.scrollTop = 0;
  }, [picking]);

  // Debounced server-evaluated preview matching the exact Go pipeline.
  const draftRule = d && rulePreviewDraft(d);
  const previewKey = JSON.stringify(draftRule);
  useEffect(() => {
    if (!draftRule) {
      setPreview(null);
      setPreviewErr('');
      return undefined;
    }
    const ac = new AbortController();
    const timer = setTimeout(() => {
      previewRules({ draft_rule: draftRule }, { signal: ac.signal }).then(
        (res) => {
          if (!ac.signal.aborted) {
            setSettled(previewKey);
            setPreview(res);
            setPreviewErr('');
          }
        },
        (e) => {
          if (!ac.signal.aborted && (!e || e.code !== 'aborted')) {
            setSettled(previewKey);
            setPreview(null);
            setPreviewErr((e && e.message) || 'Preview unavailable');
          }
        },
      );
    }, 120);
    return () => {
      clearTimeout(timer);
      ac.abort();
    };
  }, [previewKey]);

  const set = (patch) => {
    setErr('');
    setD((x) => ({ ...x, ...patch }));
  };
  const pick = (p) => {
    setErr('');
    setD(initSheet(null, p, catalog.processors));
  };
  const back = () => {
    setErr('');
    setD(null);
  };
  const close = busy ? undefined : onClose;

  const save = async () => {
    if (busy) return;
    const w = ruleWrite(d, rules);
    if (w.error) {
      setErr(w.error);
      return;
    }
    setBusy(true);
    try {
      const savedRule = await putRule(w.id, w.body);
      onSaved(savedRule);
    } catch (e) {
      setBusy(false);
      setErr((e && e.message) || 'The server refused it');
    }
  };

  const title = picking ? 'Add rule' : d.title;
  const showBack = !editing && !picking;

  return html`<${Dialog} name="rule" className="sheet sheet-rule" placement=${phone ? 'bottom' : 'center'} labelledBy="rule-sheet-title" onClose=${close}>
    <div class="sheet-head rule-sheet-head">
      ${showBack ? html`<${Button} variant="ghost" size="sm" icon="chevron-left" className="rule-back" aria-label="Back" onClick=${back} />` : null}
      <h2 id="rule-sheet-title" class="card-title rule-sheet-title" tabindex="-1" data-autofocus>${title}</h2>
      <${Button} variant="ghost" size="sm" icon="x" aria-label="Close" onClick=${close} />
    </div>
    <div class="rule-sheet-body" ref=${body}>
      ${picking
        ? html`<${RuleProcessorGrid} scope="sheet" processors=${catalog.processors} error=${catalog.error} onRetry=${catalog.retry} onPick=${pick} />`
        : missing
          ? html`<p class="rule-preview-error">Unknown action “${missing.missing}”. Reload to update the action list.</p>`
          : html`<form class="rule-form" inert=${busy ? '' : undefined} onSubmit=${(e) => (e.preventDefault(), save())}>
              <div class="rule-editor-fields">
                <div class="form-row">
                  <label class="field-label" for="rule-name">Rule name</label>
                  <input
                    id="rule-name"
                    class="field-input"
                    autocomplete="off"
                    spellcheck="false"
                    placeholder=${d.steps[0]?.processor.name || CUSTOM.name}
                    value=${d.name}
                    onInput=${(e) => set({ name: e.currentTarget.value })}
                  />
                </div>
                <${RuleConditions} draft=${d} catalog=${catalog} set=${set} />
                <${RuleActions} draft=${d} catalog=${catalog} set=${set} />
              </div>
              ${draftRule && html`<${RulePreviewBox} preview=${preview} error=${previewErr} conditional=${d.conditions.length > 0} pending=${settled !== previewKey} />`}
              <button type="submit" hidden></button>
            </form>`}
    </div>
    <div class="dialog-actions rule-sheet-actions">
      <p class="rule-sheet-error" role="alert">${err}</p>
      <${Button} className="rule-cancel" aria-disabled=${busy ? 'true' : undefined} onClick=${close}>Cancel</${Button}>
      ${picking
        ? null
        : html`<${Button}
            variant="primary"
            className="rule-save"
            disabled=${!draftRule}
            room=${editing ? ['Save', 'Saving…'] : ['Add', 'Adding…']}
            aria-disabled=${busy ? 'true' : undefined}
            aria-busy=${busy ? 'true' : undefined}
            onClick=${save}
          >${busy ? (editing ? 'Saving…' : 'Adding…') : editing ? 'Save' : 'Add'}</${Button}>`}
    </div>
  </${Dialog}>`;
}

function initSheet(editing, startProcessor, processors) {
  if (!editing && !startProcessor) return null;
  const title = editing ? editing.name || editing.id : startProcessor.name;
  return {
    title,
    name: startProcessor === CUSTOM ? '' : title,
    editing: editing?.id,
    match: editing?.match || 'all',
    conditions: editing?.conditions || [],
    steps: editing ? editRuleSteps(editing, processors) : startProcessor === CUSTOM ? [] : insertRuleStep([], startProcessor),
  };
}

function RuleConditions({ draft, catalog, set }) {
  const { conditions, steps, match } = draft;
  const hasOutput = steps.some((s) => s.processor.stage === 'output');
  const albumFolder = steps.some((s) => actionAffectsAlbumFolder({ processor: s.processor.id, params: s.params }));
  const change = (index, patch) => set({ conditions: conditions.map((c, i) => i === index ? { ...c, ...patch } : c) });
  const add = () => set({ conditions: [...conditions, { field: 'album', op: 'contains', value: '' }] });
  return html`<section class="rule-conditions" aria-label="Conditions">
    <div class="rule-section-head">
      <h3>Conditions</h3>
      ${conditions.length > 1
        ? html`<${Segmented} label="Match conditions" size="sm" options=${[{ value: 'all', label: 'All' }, { value: 'any', label: 'Any' }]}
            value=${match} onChange=${(v) => set({ match: v })} />`
        : html`<span class="rule-form-desc">${conditions.length ? '' : 'Always'}</span>`}
      <${Button} icon="plus" size="sm" variant="ghost" onClick=${add}>Add condition</${Button}>
    </div>
    ${conditions.map((c, i) => {
      const noValue = c.op === 'empty' || c.op === 'not_empty';
      return html`<div key=${i} class="rule-condition">
        <select class="select" aria-label=${`Condition ${i + 1} field`} value=${c.field} onChange=${(e) => change(i, { field: e.currentTarget.value })}>
          ${catalog.condition_fields.map((k) => html`<option key=${k} value=${k} disabled=${!fieldAvailable(catalog, k, hasOutput, albumFolder)}>${conditionLabel(k)}</option>`)}
        </select>
        <select class="select" aria-label=${`Condition ${i + 1} operator`} value=${c.op} onChange=${(e) => change(i, { op: e.currentTarget.value })}>
          ${catalog.condition_ops.map((op) => html`<option key=${op} value=${op}>${conditionLabel(op)}</option>`)}
        </select>
        ${noValue ? html`<span></span>` : html`<input class="field-input" aria-label=${`Condition ${i + 1} value`}
          value=${c.value || ''} placeholder="Value" autocomplete="off" spellcheck="false"
          onInput=${(e) => change(i, { value: e.currentTarget.value })} />`}
        <${Button} icon="x" variant="ghost" size="sm" aria-label=${`Remove condition ${i + 1}`}
          onClick=${() => set({ conditions: conditions.filter((_, j) => j !== i) })} />
      </div>`;
    })}
  </section>`;
}

function RuleActions({ draft, catalog, set }) {
  const { steps, conditions } = draft;
  const tagsOnly = conditions.some((c) => !fieldAvailable(catalog, c.field, true, false));
  const trackSpecific = conditions.some((c) => !fieldAvailable(catalog, c.field, false, true));
  const add = (e) => {
    const processor = catalog.processors.find((p) => p.id === e.currentTarget.value);
    e.currentTarget.value = '';
    if (!processor) return;
    const next = insertRuleStep(steps, processor, trackSpecific);
    const index = next.findIndex((step, i) => steps[i] !== step);
    const container = e.currentTarget.closest('.rule-actions');
    set({ steps: next });
    requestAnimationFrame(() => {
      container?.querySelectorAll('.rule-action')[index]?.scrollIntoView({ block: 'nearest' });
    });
  };
  const move = (i, j) => {
    const next = [...steps];
    [next[i], next[j]] = [next[j], next[i]];
    set({ steps: next });
  };
  const change = (index, field, value) => set({
    steps: steps.map((step, i) => i === index ? { ...step, params: { ...step.params, [field]: value } } : step),
  });
  return html`<section class="rule-actions" aria-label="Actions">
    <div class="rule-section-head">
      <h3>Actions</h3>
      ${tagsOnly && html`<span class="rule-form-desc">These conditions require tag actions</span>`}
      <select class="select" aria-label="Add action" value="" onChange=${add}>
        <option value="" disabled>Add action</option>
        ${ruleGroups(catalog.processors).map((g) => html`<optgroup key=${g.id} label=${g.label}>
          ${g.processors.map((p) => html`<option key=${p.id} value=${p.id} disabled=${tagsOnly && p.stage === 'output'}>${p.name}</option>`)}
        </optgroup>`)}
      </select>
    </div>
    ${steps.map(({ processor, params }, i) => {
      const albumFolder = actionAffectsAlbumFolder({ processor: processor.id, params });
      const variables = catalog.template_fields.filter((v) => fieldAvailable(catalog, v, processor.stage === 'output', albumFolder));
      return html`<div key=${`${i}-${processor.id}`} class="rule-action" role="group" aria-label=${`Action ${i + 1}`}>
        <div class="rule-action-head">
          <span class="rule-action-number">${i + 1}</span>
          <strong>${processor.name}</strong>
          ${steps.length > 1 && [-1, 1].map((delta) => {
            const dir = delta < 0 ? 'up' : 'down';
            return html`<${Button} key=${dir} icon=${'chevron-' + dir} size="sm" variant="ghost"
              aria-label=${`Move action ${i + 1} ${dir}`} disabled=${steps[i + delta]?.processor.stage !== processor.stage}
              onClick=${() => move(i, i + delta)} />`;
          })}
          <${Button} icon="x" size="sm" variant="ghost" aria-label=${`Remove action ${i + 1}`}
            onClick=${() => set({ steps: steps.filter((_, j) => j !== i) })} />
        </div>
        ${processor.fields.filter((f) => ruleFieldVisible(f, params)).map((f) => html`<${RuleField}
          key=${f.key} index=${i} processor=${processor} field=${f} variables=${variables}
          value=${params[f.key] ?? ''} onChange=${(value) => change(i, f.key, value)} />`)}
      </div>`;
    })}
  </section>`;
}
