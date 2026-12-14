// One Settings field (label, help, on demand the config key and default, a
// control by type, and its error and warning lines) and the controls themselves. The
// field list in lib/settings.js decides which control a key gets.

import { html, useState, useReducer, useRef, useLayoutEffect, useEffect } from '../ui/preact.js';
import { testNetworkConfig, getMediaCDNOptimize, startMediaCDNOptimize, cancelMediaCDNOptimize } from '../api.js';
import { MediaCDNOptimizerDrawer } from './settings-cdn-optimizer.js';
import { parseNumberInput, sameValue, createCustomSelectState, reduceCustomSelect, viewCustomSelect } from '../lib/settings-draft.js';
import { valueLabel } from '../lib/settings.js';
import { Button, Icon } from '../ui/components.js';
import { ListEditor } from './settings-list.js';
import { TemplateControl } from './settings-template.js';
import { TokenControl } from './settings-token.js';

/** A DOM id for a dotted config key. */
export const fieldId = (key) => `set-${key.replace(/[^a-z0-9]+/gi, '-')}`;

// Types whose control takes the row's full width under the text.
const WIDE = new Set(['list', 'path', 'template', 'token', 'text']);
// Types labelled by a group (role=group + aria-labelledby) rather than <label for>.
const GROUPED = new Set(['list', 'set']);

/**
 * .field[data-key][data-type][data-wide][data-changed][data-invalid]
 * > .field-text (.field-label, .field-changed + Undo or .field-reset,
 * .field-help (when the field has help, or a select's chosen option a .field-option-hint), then with `showKeys` .field-default and .field-key) +
 * .field-control, then .field-error, .field-warning. A saved value that
 * differs from the default offers Reset (to the default), which is an edit like
 * any other (Undo takes it back). A `disabled` field keeps its row and value
 * but takes no input (it applies only while another setting allows it);
 * `after` is a line under the row (a folder's free space).
 */
const LOCK_INFO = {
  file: { label: 'config.yaml', title: 'Overridden by config.yaml; edit or remove it there to unlock.' },
  env: { label: 'env', title: 'Overridden by an AMDL_* environment variable; unset it and restart to unlock.' },
  cli: { label: 'CLI', title: 'Pinned by a startup flag; restart without it to unlock.' },
};

export function SettingsField({ field, value, probeToken, losslessFormat, changed, error, warning, warningAction = null, onDismissWarning = null, showKeys, lockedBy = '', disabled, after, onChange, onRevert }) {
  const id = fieldId(field.key) + (field.idSuffix || '');
  const hasDefault = field.defaultValue !== undefined;
  const cur = value === undefined ? '' : String(value);
  const [probe, setProbe] = useState(null);
  const probeReq = useRef(0);
  const isMediaCDN = field.key === 'download.media_cdn_ip';
  const [cdnOptOpen, setCdnOptOpen] = useState(false);
  const [cdnOptSnap, setCdnOptSnap] = useState(null);
  const [cdnOptErr, setCdnOptErr] = useState('');
  const cdnOptRunning = Boolean(cdnOptSnap && cdnOptSnap.state === 'running');
  useEffect(() => {
    if (!isMediaCDN || !cdnOptRunning) return undefined;
    let alive = true;
    const timer = setInterval(async () => {
      try {
        const next = await getMediaCDNOptimize();
        if (alive) {
          setCdnOptSnap(next);
          setCdnOptErr('');
        }
      } catch {
        // Keep polling transiently while active.
      }
    }, 250);
    return () => {
      alive = false;
      clearInterval(timer);
    };
  }, [isMediaCDN, cdnOptRunning]);
  const startCDNOptimize = async () => {
    setCdnOptErr('');
    setCdnOptSnap({ state: 'running', phase: 'discovering', presets: [], nodes: [] });
    try {
      const next = await startMediaCDNOptimize(cur);
      setCdnOptSnap(next);
    } catch (e) {
      setCdnOptSnap(null);
      setCdnOptErr((e && e.message) || 'Failed to start edge benchmark.');
    }
  };
  const toggleCDNOptimize = async () => {
    if (cdnOptOpen) {
      if (cdnOptRunning) {
        try {
          const next = await cancelMediaCDNOptimize();
          setCdnOptSnap(next);
        } catch {
          // Ignore cancel error on close.
        }
      }
      setCdnOptOpen(false);
      return;
    }
    setCdnOptOpen(true);
    if (!cdnOptSnap || cdnOptSnap.state !== 'completed') {
      await startCDNOptimize();
    }
  };
  const runProbe = async () => {
    const seq = ++probeReq.current;
    setProbe({ testing: true, value: cur });
    try {
      const tok = field.probeTarget === 'remote_wrapper' && probeToken && probeToken !== '...' ? String(probeToken) : '';
      const res = await testNetworkConfig(field.probeTarget, cur, tok);
      if (probeReq.current !== seq) return;
      setProbe({ testing: false, value: cur, ok: Boolean(res && res.succeeded), ms: res ? res.latency_ms : 0, detail: (res && res.detail) || '', error: (res && res.error) || '' });
    } catch (e) {
      if (probeReq.current !== seq) return;
      setProbe({ testing: false, value: cur, ok: false, error: (e && e.message) || 'Connectivity test failed.' });
    }
  };
  const activeProbe = field.probeTarget && probe && probe.value === cur ? probe : null;
  const handleChange = (v) => {
    if (probe) setProbe(null);
    onChange(v);
  };
  // The chosen option's note joins the help line, so the control column stays a bare control.
  const picked = field.type === 'select' ? field.options.find((o) => o.value === value) : null;
  const hint = picked && picked.hint ? picked.hint : '';
  const described = [field.help || hint ? `${id}-help` : '', showKeys && hasDefault ? `${id}-default` : '', error ? `${id}-error` : '', warning && !error ? `${id}-warn` : ''].filter(Boolean).join(' ');
  const ctl = {
    field,
    id,
    value,
    changed,
    losslessFormat,
    invalid: Boolean(error),
    described,
    onChange: handleChange,
    probing: Boolean(activeProbe && activeProbe.testing),
    onProbe: field.probeTarget ? runProbe : null,
    cdnOpt: isMediaCDN ? { open: cdnOptOpen, running: cdnOptRunning, onToggle: toggleCDNOptimize } : null,
  };
  const grouped = GROUPED.has(field.type);
  const [expanded, setExpanded] = useState(false);
  const tagList = field.key === 'download.disabled_tags';
  const lock = lockedBy ? LOCK_INFO[lockedBy] || { label: lockedBy, title: `Locked by ${lockedBy}` } : null;
  const resettable = !disabled && !lockedBy && !changed && hasDefault && value !== undefined && field.type !== 'token' && !sameValue(value, field.defaultValue);
  const probeText =
    activeProbe && !activeProbe.testing
      ? activeProbe.ok
        ? `${activeProbe.ms} ms${activeProbe.detail ? ` · ${activeProbe.detail}` : ''}`
        : activeProbe.error || 'Unreachable'
      : '';
  return html`<div
    class="field"
    data-key=${field.key}
    data-type=${field.type}
    data-wide=${WIDE.has(field.type) || tagList ? '' : undefined}
    data-changed=${changed ? '' : undefined}
    data-invalid=${error ? '' : undefined}
    data-locked=${lockedBy || undefined}
    data-disabled=${disabled ? '' : undefined}
  >
    <div class="field-text">
      <div class="field-label-row">
        ${tagList
          ? html`<button class="field-label tag-disclosure" type="button" id=${id} aria-expanded=${String(expanded)}
                aria-labelledby=${`${id}-label`} aria-describedby=${described} onClick=${() => setExpanded(!expanded)}>
              <span id=${`${id}-label`}>${field.label}</span>
              <span class="tag-count">${field.options.length - (value?.length || 0)} / ${field.options.length}
                <${Icon} name=${expanded ? 'chevron-up' : 'chevron-down'} size="sm" />
              </span>
            </button>`
          : grouped
          ? html`<span class="field-label" id=${`${id}-label`}>${field.label}</span>`
          : html`<label class="field-label" id=${`${id}-label`} for=${id}>${field.label}</label>`}
        ${lock
          ? html`<span class="fact-chip" title=${lock.title}><${Icon} name="lock" size="sm" /><span>${lock.label}</span></span>`
          : null}
        ${changed
          ? html`<span class="field-changed">Unsaved</span>
              <button type="button" class="field-revert link" onClick=${onRevert} aria-label=${`Undo the change to ${field.label}`}>Undo</button>`
          : null}
        ${resettable
          ? html`<button
              type="button"
              class="field-reset link"
              title=${`Default: ${valueLabel(field, field.defaultValue)}`}
              aria-label=${`Reset ${field.label} to its default, ${valueLabel(field, field.defaultValue)}`}
              onClick=${() => handleChange(Array.isArray(field.defaultValue) ? [...field.defaultValue] : field.defaultValue)}
            >Reset</button>`
          : null}
        ${probeText
          ? html`<span class="probe-status" data-role=${activeProbe.ok ? 'success' : 'danger'} title=${probeText}>
              <${Icon} name=${activeProbe.ok ? 'circle-check' : 'circle-x'} size="sm" />
              <span>${probeText}</span>
            </span>`
          : null}
      </div>
      ${field.help || hint
        ? html`<p class="field-help" id=${`${id}-help`}>
            ${field.help}${field.help && hint ? ' ' : ''}${hint ? html`<span class="field-option-hint">${hint}</span>` : null}
          </p>`
        : null}
      ${showKeys && hasDefault
        ? html`<p class="field-default" id=${`${id}-default`}>Default: <code class="field-default-value">${valueLabel(field, field.defaultValue)}</code></p>`
        : null}
      ${showKeys ? html`<code class="field-key">${field.key}</code>` : null}
    </div>
    ${tagList && !expanded ? null : disabled ? html`<fieldset class="field-control" disabled>${control(ctl)}</fieldset>` : html`<div class="field-control">${control(ctl)}</div>`}
    ${isMediaCDN && cdnOptOpen
      ? html`<${MediaCDNOptimizerDrawer}
          snap=${cdnOptSnap}
          error=${cdnOptErr}
          currentValue=${cur}
          disabled=${Boolean(disabled || lock)}
          onApply=${(val) => handleChange(val)}
          onRetest=${startCDNOptimize}
        />`
      : null}
    ${error ? html`<p class="field-error" id=${`${id}-error`} data-role="danger"><${Icon} name="circle-x" size="sm" /><span>${error}</span></p>` : null}
    ${warning && !error
      ? html`<div class="field-warning" id=${`${id}-warn`} data-role="warning" data-has-action=${warningAction || onDismissWarning ? '' : undefined}>
          <${Icon} name="triangle-alert" size="sm" />
          <span class="field-warning-text">${warning}</span>
          ${warningAction
            ? html`<${Button} variant="secondary" size="sm" className="field-warning-action" onClick=${warningAction.onClick}>${warningAction.label}</${Button}>`
            : null}
          ${onDismissWarning
            ? html`<${Button} variant="ghost" size="sm" icon="x" className="field-warning-dismiss" aria-label="Dismiss warning" onClick=${onDismissWarning} />`
            : null}
        </div>`
      : null}
    ${after ? html`<div class="field-after">${after}</div>` : null}
  </div>`;
}

function control(p) {
  switch (p.field.type) {
    case 'switch':
      return html`<${SwitchControl} ...${p} />`;
    case 'select':
      return html`<${SelectControl} ...${p} />`;
    case 'number':
      return html`<${NumberControl} ...${p} />`;
    case 'template':
      return html`<${TemplateControl} ...${p} />`;
    case 'token':
      return html`<${TokenControl} ...${p} />`;
    case 'list':
      return html`<${ListEditor} ...${p} />`;
    case 'set':
      return html`<${SetControl} ...${p} />`;
    default:
      return html`<${TextControl} ...${p} />`;
  }
}

function SwitchControl({ id, value, described, onChange }) {
  return html`<input
    type="checkbox"
    role="switch"
    class="field-switch"
    id=${id}
    checked=${value === true}
    aria-describedby=${described}
    onChange=${(e) => onChange(e.currentTarget.checked)}
  />`;
}

const CUSTOM = '__custom__';

/**
 * A select of the field's options. A `custom` field (cover size) adds
 * "Custom…", which reveals a text box for any other value; a saved value
 * that is not listed opens it.
 */
function SelectControl({ field, id, value, changed, invalid, described, onChange }) {
  const [cs, dispatch] = useReducer(reduceCustomSelect, { value, changed }, createCustomSelectState);
  const inputRef = useRef(null);
  const { known, typing, displayValue } = viewCustomSelect(cs, field, value);
  useLayoutEffect(() => {
    if (!field.custom) return;
    if (cs.fromInput || cs.prevValue !== value || cs.prevChanged !== changed) {
      const focused = Boolean(inputRef.current && document.activeElement === inputRef.current);
      dispatch({ type: 'sync', value, changed, focused });
    }
  });
  const options = known || value === undefined || field.custom ? field.options : [...field.options, { value, label: `${value} (current, not a listed value)` }];
  return html`<div class="field-select">
    <select
      class="select"
      id=${id}
      aria-invalid=${invalid && !typing ? 'true' : undefined}
      aria-describedby=${described}
      value=${typing ? CUSTOM : String(value)}
      onChange=${(e) => {
        const v = e.currentTarget.value;
        if (v === CUSTOM) {
          dispatch({ type: 'select_custom' });
          return;
        }
        dispatch({ type: 'select_preset' });
        const o = options.find((x) => String(x.value) === v);
        onChange(o ? o.value : v);
      }}
    >
      ${options.map((o) => html`<option key=${String(o.value)} value=${String(o.value)}>${o.label}</option>`)}
      ${field.custom ? html`<option value=${CUSTOM}>Custom…</option>` : null}
    </select>
    ${typing
      ? html`<input
          ref=${inputRef}
          type="text"
          class="field-input field-custom"
          value=${displayValue}
          placeholder=${field.customPlaceholder || ''}
          aria-label=${`${field.label}, custom value`}
          aria-invalid=${invalid ? 'true' : undefined}
          aria-describedby=${described}
          autocomplete="off"
          spellcheck="false"
          onFocus=${() => dispatch({ type: 'focus' })}
          onBlur=${() => dispatch({ type: 'blur' })}
          onInput=${(e) => {
            const raw = e.currentTarget.value;
            if (cs.custom && cs.draftText === raw) return;
            dispatch({ type: 'input', raw });
            onChange(raw);
          }}
        />`
      : null}
  </div>`;
}

/** A whole number; the unit sits inside the box, so every control ends on one edge. */
function NumberControl({ field, id, value, invalid, described, onChange }) {
  return html`<span class="field-number" data-unit=${field.unit ? '' : undefined}>
    <input
      type="text"
      inputmode="numeric"
      class="field-input num"
      id=${id}
      value=${value === undefined ? '' : String(value)}
      autocomplete="off"
      spellcheck="false"
      aria-invalid=${invalid ? 'true' : undefined}
      aria-describedby=${described}
      onInput=${(e) => onChange(parseNumberInput(e.currentTarget.value))}
    />
    ${field.unit ? html`<span class="field-unit" aria-hidden="true">${field.unit}</span>` : null}
  </span>`;
}

function TextControl({ field, id, value, invalid, described, onChange, probing, onProbe, cdnOpt }) {
  const mono = field.type === 'path' || field.type === 'template' || field.type === 'text';
  const cur = value === undefined ? '' : String(value);
  const input = html`<input
    type="text"
    class=${mono ? 'field-input mono' : 'field-input'}
    id=${id}
    value=${cur}
    placeholder=${field.placeholder || ''}
    autocomplete="off"
    autocapitalize="off"
    spellcheck="false"
    aria-invalid=${invalid ? 'true' : undefined}
    aria-describedby=${described}
    onInput=${(e) => onChange(e.currentTarget.value)}
  />`;
  if (!onProbe && !cdnOpt) return input;
  const cdnLabel = cdnOpt ? (cdnOpt.open ? (cdnOpt.running ? 'Cancel' : 'Close') : 'Auto-pick') : '';
  return html`<div class="probe-row">
    ${input}
    ${cdnOpt
      ? html`<${Button} variant="secondary" size="sm" className="probe-btn" room="Auto-pick" onClick=${cdnOpt.onToggle}>
          ${cdnLabel}
        </${Button}>`
      : null}
    ${onProbe
      ? html`<${Button} variant="ghost" size="sm" className="probe-btn" room=${probing ? 'Test' : 'Testing…'} disabled=${probing} onClick=${onProbe}>
          ${probing ? 'Testing…' : 'Test'}
        </${Button}>`
      : null}
  </div>`;
}

/** An unordered subset of the options as checkboxes; keeps the current order. */
function SetControl({ field, id, value, described, onChange }) {
  const items = Array.isArray(value) ? value : [];
  const inverted = Boolean(field.inverted);
  const toggle = (key, checked) => {
    const rest = items.filter((v) => v !== key);
    onChange(checked !== inverted ? [...rest, key] : rest);
  };
  return html`<div class="check-group" role="group" aria-labelledby=${`${id}-label`} aria-describedby=${described}>
    ${field.options.map(
      (o) => html`<label key=${o.value} class="check">
        <input
          type="checkbox"
          checked=${items.includes(o.value) !== inverted}
          onChange=${(e) => toggle(o.value, e.currentTarget.checked)}
        />
        <span>${o.label}</span>
      </label>`,
    )}
  </div>`;
}
