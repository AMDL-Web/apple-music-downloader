// Settings › Processing rules: add/edit sheet (GET /api/v1/rules/catalog,
// PUT /api/v1/rules/{id}, POST /api/v1/rules/preview). Mirrors the rhythm of
// settings-hook-sheet.js with dynamic processor fields, conditional show_when
// controls, and a live sample preview including automatic [AlbumId] collision
// disambiguation.

import { html, useEffect, useRef, useState } from '../ui/preact.js';
import {
  normalizeRuleParams,
  parseMultiChoice,
  ruleChoiceLabel,
  ruleDefaults,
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

/** GET /api/v1/rules/catalog once per tab: {processors, error, retry}. */
export function useRuleCatalog() {
  const [state, setState] = useState(() => (catalogCache ? { processors: catalogCache } : {}));
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    if (catalogCache) return undefined;
    let live = true;
    getRuleCatalog().then(
      (res) => {
        catalogCache = res && Array.isArray(res.processors) ? res.processors : [];
        if (live) setState({ processors: catalogCache });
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

const MONO_FIELD_KEYS = new Set(['pattern', 'replacement', 'tag_key', 'target_key', 'value']);

function RuleField({ processor, field, value, onChange }) {
  const id = `rule-${processor.id}-${field.key}`;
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
  return html`<div class="form-row">
    <label class="field-label" for=${id}>${field.label}</label>
    <input
      id=${id}
      type="text"
      class=${MONO_FIELD_KEYS.has(field.key) ? 'field-input mono' : 'field-input'}
      placeholder=${field.placeholder || ''}
      value=${value}
      autocomplete="off"
      autocapitalize="off"
      spellcheck="false"
      onInput=${(e) => onChange(e.currentTarget.value)}
    />
  </div>`;
}

function RulePreviewBox({ preview, error }) {
  const changed = preview && Array.isArray(preview.changed_tags) ? preview.changed_tags : [];
  const beforeTags = (preview && preview.before_tags) || {};
  const afterTags = (preview && preview.after_tags) || {};
  const folderChanged = Boolean(preview && preview.before_album_folder !== preview.after_album_folder);
  const fileChanged = Boolean(
    preview && preview.before_track_file && preview.after_track_file && preview.before_track_file !== preview.after_track_file,
  );
  const hasAnyChange = Boolean(preview && (folderChanged || fileChanged || changed.length > 0 || preview.collision_folder));

  return html`<section class="rule-preview" aria-labelledby="rule-preview-heading">
    <h3 class="rule-preview-heading" id="rule-preview-heading">Live preview</h3>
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
    ${preview && preview.affects_album_path
      ? html`<p class="rule-preview-note">
          <${Icon} name="info" size="sm" />
          <span>Same-name albums auto-append [AlbumId] to avoid folder collisions.</span>
        </p>`
      : null}
  </section>`;
}

function initSheet(editing, startProcessor, processors) {
  if (editing) {
    const proc = (processors || []).find((p) => p.id === editing.processor) || null;
    return {
      name: editing.name || (proc && proc.name) || '',
      processor: proc,
      params: proc ? normalizeRuleParams(proc, editing.params) : { ...(editing.params || {}) },
    };
  }
  if (startProcessor) {
    return {
      name: startProcessor.name,
      processor: startProcessor,
      params: ruleDefaults(startProcessor),
    };
  }
  return { name: '', processor: null, params: {} };
}

/**
 * Props: rules (GET /api/v1/rules's list), editing (existing Rule or undefined),
 * processor (chosen Processor when adding, or null to show picker), catalog
 * (useRuleCatalog() state), onSaved(rule), onClose().
 */
export function RuleSheet({ rules, editing, processor: startProcessor, catalog, onSaved, onClose }) {
  const phone = useMedia('(max-width: 639px)');
  const [d, setD] = useState(() => initSheet(editing, startProcessor, catalog.processors));
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [preview, setPreview] = useState(null);
  const [previewErr, setPreviewErr] = useState('');
  const body = useRef(null);

  // If editing opened before catalog finished loading, hydrate processor descriptor once ready.
  useEffect(() => {
    if (!editing || d.processor || !catalog.processors) return;
    const proc = catalog.processors.find((p) => p.id === editing.processor);
    if (proc) {
      setD((prev) => ({
        ...prev,
        processor: proc,
        params: normalizeRuleParams(proc, editing.params),
      }));
    }
  }, [editing, d.processor, catalog.processors]);

  const picking = !editing && !d.processor;
  const step = picking ? 'pick' : d.processor ? d.processor.id : 'edit';
  const first = useRef(true);
  useEffect(() => {
    if (first.current) {
      first.current = false;
      return;
    }
    const title = document.getElementById('rule-sheet-title');
    if (title) title.focus({ preventScroll: true });
    if (body.current) body.current.scrollTop = 0;
  }, [step]);

  // Debounced server-evaluated preview matching the exact Go pipeline.
  const previewKey = d.processor ? JSON.stringify({ id: editing ? editing.id : '', p: d.processor.id, params: d.params }) : '';
  useEffect(() => {
    if (!d.processor) {
      setPreview(null);
      setPreviewErr('');
      return undefined;
    }
    const draftRule = rulePreviewDraft({ ...d, editing: editing ? editing.id : '' });
    if (!draftRule) return undefined;
    const ac = new AbortController();
    const timer = setTimeout(() => {
      previewRules({ draft_rule: draftRule }, { signal: ac.signal }).then(
        (res) => {
          if (!ac.signal.aborted) {
            setPreview(res);
            setPreviewErr('');
          }
        },
        (e) => {
          if (!ac.signal.aborted && (!e || e.code !== 'aborted')) {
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
    setD({ name: p.name, processor: p, params: ruleDefaults(p) });
  };
  const back = () => set({ processor: null, name: '', params: {} });
  const close = busy ? undefined : onClose;

  const save = async () => {
    if (busy) return;
    const w = ruleWrite({ ...d, editing: editing ? editing.id : '' }, rules);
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

  const p = d.processor;
  const title = editing ? editing.name || (p && p.name) || editing.id : p ? p.name : 'Add rule';
  const showBack = !editing && Boolean(p);
  const visibleFields = p ? (p.fields || []).filter((f) => ruleFieldVisible(f, d.params)) : [];

  return html`<${Dialog} name="rule" className="sheet sheet-rule" placement=${phone ? 'bottom' : 'center'} labelledBy="rule-sheet-title" onClose=${close}>
    <div class="sheet-head rule-sheet-head">
      ${showBack ? html`<${Button} variant="ghost" size="sm" icon="chevron-left" className="rule-back" aria-label="Back" onClick=${back} />` : null}
      <h2 id="rule-sheet-title" class="card-title rule-sheet-title" tabindex="-1" data-autofocus>${title}</h2>
      <${Button} variant="ghost" size="sm" icon="x" aria-label="Close" onClick=${close} />
    </div>
    <div class="rule-sheet-body" ref=${body}>
      ${picking
        ? html`<${RuleProcessorGrid} scope="sheet" processors=${catalog.processors} error=${catalog.error} onRetry=${catalog.retry} onPick=${pick} />`
        : !p
          ? html`<p class="rule-preview-empty">Loading rule…</p>`
          : html`<form class="rule-form" onSubmit=${(e) => (e.preventDefault(), save())}>
              ${p.description ? html`<p class="rule-form-desc">${p.description}</p>` : null}
              <div class="form-row">
                <label class="field-label" for="rule-name">Rule name</label>
                <input
                  id="rule-name"
                  class="field-input"
                  autocomplete="off"
                  spellcheck="false"
                  placeholder=${p.name}
                  value=${d.name}
                  onInput=${(e) => set({ name: e.currentTarget.value })}
                />
              </div>
              ${visibleFields.map(
                (f) => html`<${RuleField}
                  key=${`${p.id}-${f.key}`}
                  processor=${p}
                  field=${f}
                  value=${d.params[f.key] ?? ''}
                  onChange=${(v) => set({ params: { ...d.params, [f.key]: v } })}
                />`,
              )}
              <${RulePreviewBox} preview=${preview} error=${previewErr} />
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
            room=${editing ? ['Save', 'Saving…'] : ['Add', 'Adding…']}
            aria-disabled=${busy ? 'true' : undefined}
            aria-busy=${busy ? 'true' : undefined}
            onClick=${save}
          >${busy ? (editing ? 'Saving…' : 'Adding…') : editing ? 'Save' : 'Add'}</${Button}>`}
    </div>
  </${Dialog}>`;
}
