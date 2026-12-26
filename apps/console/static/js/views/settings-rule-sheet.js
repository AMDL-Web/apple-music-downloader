// Settings › Processing rules: add/edit sheet (GET /api/v1/rules/catalog,
// PUT /api/v1/rules/{id}, POST /api/v1/rules/preview). Mirrors the rhythm of
// settings-hook-sheet.js with dynamic processor fields, conditional show_when
// controls, and a live sample preview including automatic [AlbumId] collision
// disambiguation.

import { html, useEffect, useRef, useState } from '../ui/preact.js';
import {
  LIST_VALUE_OPS,
  NO_VALUE_OPS,
  actionAffectsAlbumFolder,
  checkCanApply,
  checkDifferences,
  checkSummary,
  conditionLabel,
  fieldAvailable,
  fieldType,
  formatConditionValues,
  formatRuleFixPrompt,
  insertRuleStep,
  isLossyConditionValues,
  opsForField,
  orderRuleSteps,
  parseMultiChoice,
  ruleBody,
  ruleChoiceLabel,
  ruleFieldVisible,
  ruleGridCols,
  ruleJSON,
  ruleWrite,
  tagStep,
  toggleMultiChoice,
  updateCondition,
  variableLabel,
  visualDocument,
  visualDraft,
} from '../lib/rule-presets.js';
import { checkRule, getRuleCatalog, getRuleSamples, importRules, previewRules, putRule } from '../api.js';
import { Button, ErrorNote, Icon, Segmented, copyText, useApp } from '../ui/components.js';
import { Dialog } from '../ui/dialogs.js';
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

function CopyPrompt({ catalog }) {
  const app = useApp();
  return html`<${Button} size="sm" onClick=${() => copyText(app, catalog.ai_guide)}>Copy AI prompt</${Button}>`;
}

function RulePicker({ catalog, onPick }) {
  return html`<div class="rule-presets">
    <div class="rule-create">
      <${Button} icon="plus" onClick=${() => onPick({ title: 'Custom rule' })}>Custom rule</${Button}>
      <${Button} onClick=${() => onPick({ title: 'Import JSON', json: true })}>Import JSON</${Button}>
      <${CopyPrompt} catalog=${catalog} />
    </div>
    <div class="rule-preset-group" role="group" aria-label="Presets">
      <span class="rule-preset-label">Start from a preset</span>
      <div class="rule-preset-grid" style=${{ '--cols': String(ruleGridCols(catalog.presets.length)) }}>
        ${catalog.presets.map((p) => html`<${Button}
          key=${p.id} className="rule-preset" title=${p.description}
          onClick=${() => onPick({ title: p.document.name, document: p.document })}
        >${p.document.name}</${Button}>`)}
      </div>
    </div>
  </div>`;
}

const MONO_FIELD_KEYS = new Set([
  'pattern', 'replacement', 'tag_key', 'target_key', 'value', 'separator', 'template',
  'from', 'output', 'max_items', 'overflow',
]);
const JOIN_LIMIT_KEYS = new Set(['max_items', 'overflow']);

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
        spellcheck=${false}
        onInput=${(e) => onChange(e.currentTarget.value)}
      />
      ${template && html`<select class="select" aria-label="Insert variable" value="" onChange=${insert}>
        <option value="" disabled>Insert variable</option>
        ${variables.map((v) => html`<option key=${v} value=${v}>${variableLabel(v)}</option>`)}
      </select>`}
    </div>
  </div>`;
}

function useRuleSamples() {
  const [samples, setSamples] = useState([]);
  useEffect(() => {
    const ac = new AbortController();
    getRuleSamples({ limit: 20 }, { signal: ac.signal }).then(
      (res) => {
        if (!ac.signal.aborted && Array.isArray(res?.samples)) setSamples(res.samples);
      },
      () => {},
    );
    return () => ac.abort();
  }, []);
  return samples;
}

function RulePreviewBox({ preview, error, conditional, pending, isolated, setIsolated, samples, sampleIdx, setSampleIdx }) {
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
    ${samples?.length > 0 && html`<select
      class="select rule-sample-select"
      aria-label="Preview sample"
      value=${sampleIdx}
      onChange=${(e) => setSampleIdx(e.currentTarget.value)}
    >
      <option value="">Sample track</option>
      ${samples.map((s, i) => html`<option key=${s.song_id || i} value=${String(i)}>${s.label}</option>`)}
    </select>`}
    ${conditional && !pending && typeof preview?.matched === 'boolean' && html`<p class="rule-preview-empty">${preview.matched ? 'Sample matches' : 'Sample does not match'}</p>`}
    ${error
      ? html`<p class="rule-preview-error" role="status">${error}</p>`
      : !preview
        ? html`<p class="rule-preview-empty">Updating preview…</p>`
        : !hasAnyChange
          ? (conditional && preview.matched === false
            ? null
            : html`<p class="rule-preview-empty">${sampleIdx ? 'No changes on this track' : 'No changes on sample track'}</p>`)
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

export function RuleSheet({ rules, editing, start, catalog, onSaved, onImported, onClose }) {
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
  return html`<${RuleEditor} rules=${rules} editing=${editing} start=${start} catalog=${catalog} onSaved=${onSaved} onImported=${onImported} onClose=${onClose} phone=${phone} />`;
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
        const isBundle = check?.kind === 'bundle';
        const ok = isBundle
          ? Boolean(check?.bundle && Array.isArray(check.bundle.rules) && Array.isArray(check.rules))
          : Boolean(check?.document && Array.isArray(check.results));
        if (!ok) throw new Error('Incomplete check response');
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

function RuleBundleCases({ check }) {
  const ruleReports = Array.isArray(check.rules) ? check.rules : [];
  const chainResults = Array.isArray(check.results) ? check.results : [];
  return html`<div class="rule-bundle-summary">
    <ul class="rule-bundle-list">
      ${ruleReports.map((r, i) => {
        const tests = Array.isArray(r.results) ? r.results : [];
        const passed = tests.filter((t) => t.passed).length;
        const failed = tests.length > 0 && passed < tests.length;
        const label = r.document?.name || `Rule ${i + 1}`;
        const status = !tests.length ? 'Valid' : `${passed}/${tests.length} passed`;
        return html`<li key=${i} class="rule-bundle-item">
          <div class="rule-bundle-item-head">
            <span>${label}</span>
            <span data-error=${failed ? '' : undefined}>${status}</span>
          </div>
          ${tests.length > 0 && html`<ul class="rule-cases rule-bundle-subcases">
            ${tests.map((test, j) => html`<li key=${j}>
              <span>${test.name}</span><span data-error=${test.passed ? undefined : ''}>${test.passed ? 'Passed' : 'Failed'}</span>
            </li>`)}
          </ul>`}
        </li>`;
      })}
    </ul>
    ${chainResults.length > 0 && html`<div class="rule-bundle-chain">
      <h4 class="rule-bundle-subhead">Chain tests</h4>
      <ul class="rule-cases">
        ${chainResults.map((test, i) => html`<li key=${i}>
          <span>${test.name}</span><span data-error=${test.passed ? undefined : ''}>${test.passed ? 'Passed' : 'Failed'}</span>
        </li>`)}
      </ul>
    </div>`}
  </div>`;
}

function RuleReport({ report, source, editing, rules, empty }) {
  const app = useApp();
  const { check, error } = report;
  const samples = useRuleSamples();
  const [sampleIdx, setSampleIdx] = useState('');
  const [isolated, setIsolated] = useState(true);
  const [previous, setPrevious] = useState(null);
  const diff = error || (check && checkDifferences(check));
  const isBundle = check?.kind === 'bundle';
  const doc = isBundle ? null : check?.document;
  const dependencies = isolated ? null : rules;
  const selectedSample = sampleIdx !== '' ? samples[Number(sampleIdx)]?.sample || null : null;
  useEffect(() => {
    if (!doc) return;
    const ac = new AbortController();
    const draft = { ...ruleBody(doc), id: editing?.id || '', enabled: true };
    const body = selectedSample
      ? { ...selectedSample, exact_sample: true, draft_rule: draft, isolated }
      : { draft_rule: draft, isolated };
    const settle = (values) => {
      if (!ac.signal.aborted) setPrevious({ doc, isolated, dependencies, selectedSample, ...values });
    };
    previewRules(body, { signal: ac.signal }).then(
      (preview) => settle({ preview }),
      (e) => settle({ error: e.message }),
    );
    return () => ac.abort();
  }, [doc, isolated, dependencies, editing?.id, selectedSample]);
  const current = previous
    && previous.doc === doc
    && previous.isolated === isolated
    && previous.dependencies === dependencies
    && previous.selectedSample === selectedSample;
  const status = error ? 'Check failed' : check ? checkSummary(check) : empty || 'Checking…';
  return html`<div class="rule-report" tabindex="0" role="region" aria-label="Rule results">
    <div class="rule-section-head rule-result" data-error=${diff ? '' : undefined}>
      <h3 aria-live="polite">${status}</h3>
      ${report.retryable && html`<${Button} size="sm" variant="ghost" onClick=${report.retry}>Retry</${Button}>`}
      ${diff && html`<${Button} size="sm" variant="ghost" icon="copy" onClick=${() => copyText(app, formatRuleFixPrompt(source, diff))}>Copy errors</${Button}>`}
    </div>
    ${diff && html`<pre class="rule-diff mono">${diff}</pre>`}
    ${isBundle
      ? html`<${RuleBundleCases} check=${check} />`
      : check?.results?.length > 0 && html`<ul class="rule-cases">
          ${check.results.map((test, i) => html`<li key=${i}>
            <span>${test.name}</span><span data-error=${test.passed ? undefined : ''}>${test.passed ? 'Passed' : 'Failed'}</span>
          </li>`)}
        </ul>`}
    ${doc && html`<${RulePreviewBox}
      preview=${current ? previous.preview : null} error=${current && previous.error}
      conditional=${doc.conditions?.length > 0} pending=${!current}
      isolated=${isolated} setIsolated=${setIsolated}
      samples=${samples} sampleIdx=${sampleIdx} setSampleIdx=${setSampleIdx}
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

function duplicateMapEntryError(steps) {
  for (const [i, { processor, params, entries }] of (steps || []).entries()) {
    if (!processor?.has_entries) continue;
    const seen = new Set();
    const caseInsensitive = params?.case_sensitive === 'false';
    for (const r of Array.isArray(entries) ? entries : []) {
      const from = String(r?.from ?? '');
      if (!from) continue;
      const key = caseInsensitive ? from.toLowerCase() : from;
      if (seen.has(key)) return `Action ${i + 1} has a duplicate mapping key "${from}"`;
      seen.add(key);
    }
  }
  return '';
}

function incompleteAction(steps) {
  for (const [i, { processor, params, entries }] of steps.entries()) {
    const missing = processor.fields.find((f) =>
      !f.optional && ruleFieldVisible(f, params) && (!params[f.key] || (f.key === 'tag_key' && !params[f.key].trim())),
    );
    if (missing) return `Action ${i + 1} needs a value for ${missing.label}`;
    if (processor.has_entries) {
      const rows = Array.isArray(entries) ? entries : [];
      const nonEmpty = rows.filter((r) => String(r?.from ?? '') !== '' || String(r?.to ?? '') !== '');
      if (!nonEmpty.length) return `Action ${i + 1} needs at least one mapping entry`;
      if (nonEmpty.some((r) => !String(r?.from ?? '') || !String(r?.to ?? ''))) {
        return `Action ${i + 1} needs both From and To for each entry`;
      }
    }
  }
  return duplicateMapEntryError(steps);
}

function RuleEditor({ rules, editing, start, catalog, onSaved, onImported, onClose, phone }) {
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
  const empty = json
    ? (!source.trim() && 'Paste a rule to check it')
    : !draft?.steps.length ? 'Add an action to preview this rule' : !missing && incompleteAction(draft.steps);
  const report = useRuleCheck(empty || missing ? '' : source);
  const { check } = report;
  const isBundle = check?.kind === 'bundle';
  const valid = Boolean(check) && !(editing && isBundle) && checkCanApply(check);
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
  const dupMapErr = !json && draft ? duplicateMapEntryError(draft.steps) : '';
  const switchToJSON = () => {
    if (dupMapErr) {
      setErr(dupMapErr);
      return;
    }
    change({ json: true });
  };
  // Keep pasted text (including fences) intact through mode switches until
  // a visual edit occurs. Only the Go checker parses user-supplied JSON.
  const switchToForm = () => {
    if (isBundle) return;
    if (editor.raw === undefined) change({ json: false });
    else if (check?.document) change({ json: false, draft: visualDraft(check.document, catalog.processors) });
  };
  const close = busy ? undefined : onClose;
  const save = async () => {
    if (busy || !valid) return;
    setBusy(true);
    try {
      if (isBundle) {
        const res = await importRules(source);
        const added = Array.isArray(res?.rules) ? res.rules : [];
        if (onImported) onImported(added);
        else {
          refreshStatus('rules');
          onClose();
        }
        return;
      }
      const write = ruleWrite(check.document, rules, editing, editor.enabled);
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
                      disabled=${json && (isBundle || (editor.raw !== undefined && !check))} onClick=${switchToForm}>Visual</button>
                    <button type="button" class="seg-btn" aria-pressed=${String(json)}
                      disabled=${!json && Boolean(dupMapErr)} title=${dupMapErr || undefined} onClick=${switchToJSON}>JSON</button>
                  </div>
                  <${Button} variant="ghost" icon="copy" size="sm" disabled=${!check}
                    onClick=${() => copyText(app, isBundle ? JSON.stringify(check.bundle, null, 2) : ruleJSON(check.document))}>Copy JSON</${Button}>
                  <${CopyPrompt} catalog=${catalog} />
                </div>
                ${json ? html`<div class="form-row rule-json">
                  <label class="field-label" for="rule-json">Rule JSON</label>
                  ${isBundle && editing && html`<p class="rule-form-desc">Rule bundles can only be imported when adding rules.</p>`}
                  <textarea id="rule-json" class="field-input mono" value=${source}
                    autocapitalize="off" autocomplete="off" spellcheck=${false}
                    placeholder="Paste JSON with or without Markdown fences"
                    onInput=${(e) => change({ raw: e.currentTarget.value })}></textarea>
                </div>` : html`
                  <div class="form-row">
                    <label class="field-label" for="rule-name">Rule name</label>
                    <input id="rule-name" class="field-input" autocomplete="off" spellcheck=${false}
                      placeholder=${draft.steps[0]?.processor.name || 'Custom rule'} value=${draft.name}
                      onInput=${(e) => set({ name: e.currentTarget.value })} />
                  </div>
                  <${RuleConditions} draft=${draft} catalog=${catalog} set=${set} />
                  <${RuleActions} draft=${draft} catalog=${catalog} set=${set} />
                `}
              </div>
              <${RuleReport} report=${report} source=${source} editing=${editing} rules=${rules}
                empty=${empty} />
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
  const hasOutput = steps.some((s) => !tagStep(s));
  const albumFolder = steps.some((s) => actionAffectsAlbumFolder({ processor: s.processor.id, params: s.params }));
  const change = (index, patch) => set({
    conditions: conditions.map((c, i) => (i === index ? updateCondition(c, patch, catalog) : c)),
  });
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
      const type = fieldType(catalog, c.field);
      const allowedOps = opsForField(catalog, c.field);
      const ops = allowedOps.includes(c.op) ? allowedOps : [...allowedOps, c.op];
      const noValue = NO_VALUE_OPS.has(c.op);
      const listValue = LIST_VALUE_OPS.has(c.op);
      const lossyList = listValue && isLossyConditionValues(c.values);
      const lockedBool = type === 'bool' && c.op === 'eq';
      return html`<div key=${i} class="rule-condition">
        <select class="select" aria-label=${`Condition ${i + 1} field`} value=${c.field} onChange=${(e) => change(i, { field: e.currentTarget.value })}>
          ${catalog.condition_fields.map((k) => html`<option key=${k} value=${k} disabled=${!fieldAvailable(catalog, k, hasOutput, albumFolder)}>${conditionLabel(k)}</option>`)}
        </select>
        <select class="select" aria-label=${`Condition ${i + 1} operator`} value=${c.op} onChange=${(e) => change(i, { op: e.currentTarget.value })}>
          ${ops.map((op) => html`<option key=${op} value=${op}>${conditionLabel(op)}</option>`)}
        </select>
        ${noValue
          ? html`<span></span>`
          : lockedBool
            ? html`<input class="field-input mono" aria-label=${`Condition ${i + 1} value`} value="true" readOnly />`
            : listValue
              ? html`<input class="field-input" aria-label=${`Condition ${i + 1} value`}
                  value=${c.valuesText ?? formatConditionValues(c.values)} placeholder="Pop; J-Pop"
                  readOnly=${lossyList}
                  title=${lossyList ? 'Values contain ";" or surrounding spaces — edit in JSON mode' : undefined}
                  autocomplete="off" spellcheck=${false}
                  onInput=${(e) => !lossyList && change(i, { valuesText: e.currentTarget.value })} />`
              : html`<input class="field-input" aria-label=${`Condition ${i + 1} value`}
                  value=${c.value || ''} placeholder="Value" autocomplete="off" spellcheck=${false}
                  onInput=${(e) => change(i, { value: e.currentTarget.value })} />`}
        <${Button} icon="x" variant="ghost" size="sm" aria-label=${`Remove condition ${i + 1}`}
          onClick=${() => set({ conditions: conditions.filter((_, j) => j !== i) })} />
      </div>`;
    })}
  </section>`;
}

function MapEntries({ index, entries, onChange }) {
  const rows = Array.isArray(entries) && entries.length ? entries : [{ from: '', to: '' }];
  const update = (rowIndex, key, val) =>
    onChange(rows.map((row, i) => (i === rowIndex ? { ...row, [key]: val } : row)));
  const remove = (rowIndex) => {
    const next = rows.filter((_, i) => i !== rowIndex);
    onChange(next.length ? next : [{ from: '', to: '' }]);
  };
  const add = () => onChange([...rows, { from: '', to: '' }]);
  return html`<div class="form-row rule-entries-row">
    <span class="field-label" id=${`rule-${index}-entries-label`}>Entries</span>
    <div class="rule-entries" role="group" aria-labelledby=${`rule-${index}-entries-label`}>
      ${rows.map((row, j) => html`<div key=${j} class="rule-entry">
        <input class="field-input" aria-label=${`Entry ${j + 1} from`} placeholder="From"
          value=${row.from} autocomplete="off" autocapitalize="off" spellcheck=${false}
          onInput=${(e) => update(j, 'from', e.currentTarget.value)} />
        <input class="field-input" aria-label=${`Entry ${j + 1} to`} placeholder="To"
          value=${row.to} autocomplete="off" autocapitalize="off" spellcheck=${false}
          onInput=${(e) => update(j, 'to', e.currentTarget.value)} />
        <${Button} icon="x" variant="ghost" size="sm" aria-label=${`Remove entry ${j + 1}`}
          disabled=${rows.length === 1 && !row.from && !row.to}
          onClick=${() => remove(j)} />
      </div>`)}
      <${Button} icon="plus" variant="ghost" size="sm" className="rule-entry-add" onClick=${add}>Add entry</${Button}>
    </div>
  </div>`;
}

function RuleActionItem({ step, index, steps, catalog, onMove, onRemove, onChange, onEntriesChange }) {
  const { processor, params, entries } = step;
  const [showLimit, setShowLimit] = useState(false);
  const albumFolder = actionAffectsAlbumFolder({ processor: processor.id, params });
  const variables = catalog.template_fields.filter((v) => fieldAvailable(catalog, v, !tagStep(step), albumFolder));
  const visibleFields = processor.fields.filter((f) => ruleFieldVisible(f, params));
  const limitExpanded = processor.id === 'join' && (showLimit || Boolean(params.max_items || params.overflow));
  return html`<div class="rule-action" role="group" aria-label=${`Action ${index + 1}`}>
    <div class="rule-action-head">
      <span class="rule-action-number">${index + 1}</span>
      <strong>${processor.name}</strong>
      ${steps.length > 1 && [-1, 1].map((delta) => {
        const dir = delta < 0 ? 'up' : 'down';
        return html`<${Button} key=${dir} icon=${'chevron-' + dir} size="sm" variant="ghost"
          aria-label=${`Move action ${index + 1} ${dir}`} disabled=${!steps[index + delta] || tagStep(steps[index + delta]) !== tagStep(step)}
          onClick=${() => onMove(index, index + delta)} />`;
      })}
      <${Button} icon="x" size="sm" variant="ghost" aria-label=${`Remove action ${index + 1}`}
        onClick=${() => onRemove(index)} />
    </div>
    ${visibleFields.map((f) => {
      if (processor.id === 'join' && JOIN_LIMIT_KEYS.has(f.key)) {
        if (!limitExpanded) {
          if (f.key !== 'max_items') return null;
          return html`<div key="limit-items" class="form-row rule-limit-row">
            <span class="field-label"></span>
            <${Button} variant="ghost" size="sm" className="rule-limit-toggle" onClick=${() => setShowLimit(true)}>Limit items</${Button}>
          </div>`;
        }
      }
      return html`<${RuleField}
        key=${f.key} index=${index} processor=${processor} field=${f} variables=${variables}
        value=${params[f.key] ?? ''} onChange=${(value) => onChange(index, f.key, value)} />`;
    })}
    ${processor.has_entries && html`<${MapEntries} index=${index} entries=${entries} onChange=${(next) => onEntriesChange(index, next)} />`}
  </div>`;
}

function RuleActions({ draft, catalog, set }) {
  const { steps, conditions } = draft;
  const tagsOnly = conditions.some((c) => !fieldAvailable(catalog, c.field, true, false));
  const trackSpecific = conditions.some((c) => !fieldAvailable(catalog, c.field, false, true));
  const add = (e) => {
    const processor = catalog.processors.find((p) => p.id === e.currentTarget.value);
    e.currentTarget.value = '';
    if (!processor) return;
    const next = insertRuleStep(steps, processor, trackSpecific, tagsOnly);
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
  const remove = (i) => set({ steps: steps.filter((_, j) => j !== i) });
  const change = (index, field, value) => {
    const next = steps.map((step, i) => (i === index ? { ...step, params: { ...step.params, [field]: value } } : step));
    set({ steps: field === 'field' ? orderRuleSteps(next) : next });
  };
  const changeEntries = (index, entries) => {
    set({ steps: steps.map((step, i) => (i === index ? { ...step, entries } : step)) });
  };
  return html`<section class="rule-actions" aria-label="Actions">
    <div class="rule-section-head">
      <h3>Actions</h3>
      ${tagsOnly && html`<span class="rule-form-desc">These conditions require tag actions</span>`}
      <select class="select" aria-label="Add action" value="" onChange=${add}>
        <option value="" disabled>Add action</option>
        ${catalog.processors.map((p) => html`<option key=${p.id} value=${p.id}>${p.name}</option>`)}
      </select>
    </div>
    ${steps.map((step, i) => html`<${RuleActionItem}
      key=${`${i}-${step.processor.id}`}
      step=${step}
      index=${i}
      steps=${steps}
      catalog=${catalog}
      onMove=${move}
      onRemove=${remove}
      onChange=${change}
      onEntriesChange=${changeEntries}
    />`)}
  </section>`;
}
