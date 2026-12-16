// Settings › Processing rules: add/edit sheet (GET /api/v1/rules/catalog,
// PUT /api/v1/rules/{id}, POST /api/v1/rules/preview). Mirrors the rhythm of
// settings-hook-sheet.js with dynamic processor fields, conditional show_when
// controls, and a live sample preview including automatic [AlbumId] collision
// disambiguation.

import { html, useEffect, useRef, useState } from '../ui/preact.js';
import {
  conditionLabel,
  checkDifferences,
  checkSummary,
  guideText,
  insertRuleStep,
  fieldAvailable,
  actionAffectsAlbumFolder,
  variableLabel,
  parseMultiChoice,
  ruleChoiceLabel,
  ruleFieldVisible,
  ruleGridCols,
  ruleGroups,
  ruleBody,
  ruleJSON,
  visualDocument,
  visualDraft,
  ruleWrite,
  toggleMultiChoice,
} from '../lib/rule-presets.js';
import { checkRule, getRuleCatalog, previewRules, putRule } from '../api.js';
import { Button, ErrorNote, Icon, Segmented, copyText, useApp } from '../ui/components.js';
import { Dialog } from '../ui/dialogs.js';
import { MenuButton } from '../ui/menu.js';
import { useMedia } from '../ui/hooks.js';
import { refreshStatus } from '../ui/system-status.js';

let catalogCache = null;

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

function CopyGuide({ catalog }) {
  const app = useApp();
  return html`<${MenuButton}
    label="AI guide" text="AI guide" heading="AI guide" size="sm" caret
    items=${[
      { id: 'guide', label: 'Copy full instructions' },
      { id: 'url', label: 'Copy GitHub guide link' },
    ]}
    onChoose=${(id) => copyText(app, id === 'url' ? catalog.guide_url : guideText(catalog))}
  />`;
}

export function RulePicker({ catalog, onPick, disabled }) {
  if (catalog.error) return html`<${ErrorNote} title="Couldn't load rule presets" error=${catalog.error} onRetry=${catalog.retry} />`;
  if (!catalog.presets) return null;
  return html`<div class="rule-presets">
    <div class="rule-create">
      <${Button} icon="plus" onClick=${() => onPick({ title: 'Custom rule' })} disabled=${disabled}>Custom rule</${Button}>
      <${Button} onClick=${() => onPick({ title: 'Import JSON', json: true })} disabled=${disabled}>Import JSON</${Button}>
      <${CopyGuide} catalog=${catalog} />
    </div>
    <div class="rule-preset-group" role="group" aria-label="Presets">
      <span class="rule-preset-label">Start from a preset</span>
      <div class="rule-preset-grid" style=${{ '--cols': String(ruleGridCols(catalog.presets.length)) }}>
        ${catalog.presets.map((p) => html`<${Button}
          key=${p.id} className="rule-preset" title=${p.description} disabled=${disabled}
          onClick=${() => onPick({ title: p.document.name, document: p.document })}
        >${p.document.name}</${Button}>`)}
      </div>
    </div>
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

function RulePreviewBox({ preview, error, conditional, pending, isolated, setIsolated }) {
  const changed = preview && Array.isArray(preview.changed_tags) ? preview.changed_tags : [];
  const beforeTags = (preview && preview.before_tags) || {};
  const afterTags = (preview && preview.after_tags) || {};
  const folderChanged = Boolean(preview && preview.before_album_folder !== preview.after_album_folder);
  const fileChanged = Boolean(
    preview && preview.before_track_file && preview.after_track_file && preview.before_track_file !== preview.after_track_file,
  );
  const hasAnyChange = Boolean(preview && (folderChanged || fileChanged || changed.length > 0 || preview.collision_folder));

  return html`<section class="rule-preview" aria-busy=${pending} aria-labelledby="rule-preview-heading">
    <div class="rule-section-head">
      <h3 id="rule-preview-heading">Live preview</h3>
      <${Segmented} label="Preview scope" size="sm"
        options=${[{ value: true, label: 'This rule' }, { value: false, label: 'All rules' }]}
        value=${isolated} onChange=${setIsolated} />
    </div>
    ${conditional && !pending && typeof preview?.matched === 'boolean' && html`<p class="rule-preview-empty">${preview.matched ? 'Sample matches' : 'Sample does not match'}</p>`}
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
          <span>Album ID prevents folder conflicts.</span>
        </p>`
      : null}
  </section>`;
}

export function RuleSheet({ rules, editing, start, catalog, onSaved, onClose }) {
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
  return html`<${RuleEditor} rules=${rules} editing=${editing} start=${start} catalog=${catalog} onSaved=${onSaved} onClose=${onClose} phone=${phone} />`;
}

// A check belongs to the exact source sent to the server. Invalidate it as
// soon as the text changes, even before the next debounced request runs.
function useRuleCheck(source) {
  const [last, setLast] = useState(null);
  const [retry, setRetry] = useState(0);
  useEffect(() => {
    if (!source) return;
    const ac = new AbortController();
    const timer = setTimeout(async () => {
      try {
        const check = await checkRule(source, { signal: ac.signal });
        if (!check?.document || !Array.isArray(check.results)) throw new Error('Incomplete check response');
        if (!ac.signal.aborted) setLast({ source, check });
      } catch (e) {
        if (!ac.signal.aborted) setLast({ source, error: e.message, retryable: e.status !== 422 });
      }
    }, 150);
    return () => {
      clearTimeout(timer);
      ac.abort();
    };
  }, [source, retry]);
  return {
    ...(source === last?.source ? last : {}),
    retry: () => { setLast(null); setRetry((n) => n + 1); },
  };
}

function RuleReport({ report, editing, rules, empty }) {
  const app = useApp();
  const { check, error } = report;
  const [isolated, setIsolated] = useState(true);
  const [previous, setPrevious] = useState(null);
  const diff = error || (check && checkDifferences(check));
  const doc = check?.document;
  const dependencies = isolated ? null : rules;
  useEffect(() => {
    if (!doc) return;
    const ac = new AbortController();
    const draft = { ...ruleBody(doc), id: editing?.id || '', enabled: true };
    const settle = (values) => {
      if (!ac.signal.aborted) setPrevious({ doc, isolated, dependencies, ...values });
    };
    previewRules({ draft_rule: draft, isolated }, { signal: ac.signal }).then(
      (preview) => settle({ preview }),
      (e) => settle({ error: e.message }),
    );
    return () => ac.abort();
  }, [doc, isolated, dependencies, editing?.id]);
  const current = previous && previous.doc === doc && previous.isolated === isolated && previous.dependencies === dependencies;
  const status = error ? 'Check failed' : check ? checkSummary(check) : empty || 'Checking…';
  return html`<div class="rule-report" tabindex="0" role="region" aria-label="Rule results">
    <div class="rule-section-head rule-result" data-error=${diff ? '' : undefined}>
      <h3 aria-live="polite">${status}</h3>
      ${report.retryable && html`<${Button} size="sm" variant="ghost" onClick=${report.retry}>Retry</${Button}>`}
      ${diff && html`<${Button} size="sm" variant="ghost" icon="copy" onClick=${() => copyText(app, diff)}>Copy errors</${Button}>`}
    </div>
    ${diff && html`<pre class="rule-diff mono">${diff}</pre>`}
    ${check?.results.length > 0 && html`<ul class="rule-cases">
      ${check.results.map((test, i) => html`<li key=${i}>
        <span>${test.name}</span><span data-error=${test.passed ? undefined : ''}>${test.passed ? 'Passed' : 'Failed'}</span>
      </li>`)}
    </ul>`}
    ${doc && html`<${RulePreviewBox}
      preview=${current ? previous.preview : null} error=${current && previous.error}
      conditional=${doc.conditions?.length > 0} pending=${!current}
      isolated=${isolated} setIsolated=${setIsolated}
    />`}
  </div>`;
}

function initEditor(start, catalog) {
  if (!start) return null;
  return {
    title: start.title,
    enabled: start.enabled,
    json: Boolean(start.json),
    raw: start.json ? '' : undefined,
    draft: visualDraft(start.document || {}, catalog.processors),
  };
}

function RuleEditor({ rules, editing, start, catalog, onSaved, onClose, phone }) {
  const app = useApp();
  const initial = editing ? { title: editing.name || editing.id, document: editing } : start;
  const [editor, setEditor] = useState(() => initEditor(initial, catalog));
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const body = useRef(null);
  const picking = !editor;
  const draft = editor?.draft;
  const json = editor?.json;
  const missing = draft?.steps.find((s) => s.missing);
  const visualText = draft && !missing ? ruleJSON(visualDocument(draft)) : '';
  const source = editor?.raw ?? visualText;
  const empty = json ? !source.trim() : !draft?.steps.length;
  const report = useRuleCheck(empty || missing ? '' : source);
  const { check } = report;
  const valid = check && (!check.document.tests?.length || check.verified);
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    document.getElementById('rule-sheet-title')?.focus({ preventScroll: true });
    if (body.current) body.current.scrollTop = 0;
  }, [picking]);

  const change = (patch) => {
    setErr('');
    setEditor((e) => ({ ...e, ...patch }));
  };
  const set = (patch) => change({ raw: undefined, draft: { ...draft, ...patch } });
  const pick = (selection) => {
    setErr('');
    setEditor(initEditor(selection, catalog));
  };
  // Keep pasted text (including fences) intact through mode switches until
  // a visual edit occurs. Only the Go checker parses user-supplied JSON.
  const switchToForm = () => {
    if (editor.raw === undefined) change({ json: false });
    else if (check) change({ json: false, draft: visualDraft(check.document, catalog.processors) });
  };
  const close = busy ? undefined : onClose;
  const save = async () => {
    if (busy || !valid) return;
    const write = ruleWrite(check.document, rules, editing, editor.enabled);
    setBusy(true);
    try {
      onSaved(await putRule(write.id, write.body));
    } catch (e) {
      setBusy(false);
      if (e.status === 409) refreshStatus('rules');
      setErr(e.message || 'Could not save the rule');
    }
  };

  return html`<${Dialog} name="rule" className="sheet sheet-rule" placement=${phone ? 'bottom' : 'center'} labelledBy="rule-sheet-title" onClose=${close}>
    <div class="sheet-head rule-sheet-head">
      ${!editing && !picking && html`<${Button} variant="ghost" size="sm" icon="chevron-left" aria-label="Back" onClick=${() => pick(null)} disabled=${busy} />`}
      <h2 id="rule-sheet-title" class="card-title rule-sheet-title" tabindex="-1" data-autofocus>${editor?.title || 'Add rule'}</h2>
      <${Button} variant="ghost" size="sm" icon="x" aria-label="Close" onClick=${close} />
    </div>
    <div class="rule-sheet-body" ref=${body}>
      ${picking
        ? html`<${RulePicker} catalog=${catalog} onPick=${pick} />`
        : missing
          ? html`<p class="rule-preview-error">Unknown action “${missing.missing}”. Reload to update the action list.</p>`
          : html`<div class="rule-form" inert=${busy ? '' : undefined}>
              <div class="rule-editor-fields">
                <div class="rule-editor-bar">
                  <div class="seg" role="group" aria-label="Editor">
                    <button type="button" class="seg-btn" aria-pressed=${String(!json)}
                      disabled=${json && editor.raw !== undefined && !check} onClick=${switchToForm}>Visual</button>
                    <button type="button" class="seg-btn" aria-pressed=${String(json)} onClick=${() => change({ json: true })}>JSON</button>
                  </div>
                  <${Button} variant="ghost" icon="copy" size="sm" disabled=${!check}
                    onClick=${() => copyText(app, ruleJSON(check.document))}>Copy JSON</${Button}>
                  <${CopyGuide} catalog=${catalog} />
                </div>
                ${json ? html`<div class="form-row rule-json">
                  <label class="field-label" for="rule-json">Rule JSON</label>
                  <textarea id="rule-json" class="field-input mono" value=${source}
                    autocapitalize="off" autocomplete="off" spellcheck="false"
                    placeholder="Paste JSON with or without Markdown fences"
                    onInput=${(e) => change({ raw: e.currentTarget.value })}></textarea>
                </div>` : html`
                  <div class="form-row">
                    <label class="field-label" for="rule-name">Rule name</label>
                    <input id="rule-name" class="field-input" autocomplete="off" spellcheck="false"
                      placeholder=${draft.steps[0]?.processor.name || 'Custom rule'} value=${draft.name}
                      onInput=${(e) => set({ name: e.currentTarget.value })} />
                  </div>
                  <${RuleConditions} draft=${draft} catalog=${catalog} set=${set} />
                  <${RuleActions} draft=${draft} catalog=${catalog} set=${set} />
                `}
              </div>
              <${RuleReport} report=${report} editing=${editing} rules=${rules}
                empty=${empty && (json ? 'Paste a rule to check it' : 'Add an action to preview this rule')} />
            </div>`}
    </div>
    <div class="dialog-actions rule-sheet-actions">
      <p class="rule-sheet-error" role="alert">${err}</p>
      <${Button} className="rule-cancel" aria-disabled=${busy ? 'true' : undefined} onClick=${close}>Cancel</${Button}>
      ${!picking && html`<${Button}
          variant="primary" className="rule-save" disabled=${!valid || busy}
          room=${editing ? ['Save', 'Saving…'] : ['Add', 'Adding…']}
          aria-busy=${busy ? 'true' : undefined} onClick=${save}
        >${busy ? (editing ? 'Saving…' : 'Adding…') : editing ? 'Save' : 'Add'}</${Button}>`}
    </div>
  </${Dialog}>`;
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
        : !conditions.length && html`<span class="rule-form-desc">All tracks</span>`}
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
