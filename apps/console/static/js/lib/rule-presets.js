// Shared rule editing and presentation helpers. The server catalog defines
// available operations, defaults and destination-specific controls.
export const RESERVED_RULE_IDS = new Set(['catalog', 'check', 'order', 'preview', 'import', 'export', 'samples']);

export const LIST_VALUE_OPS = new Set(['in', 'not_in']);
export const NO_VALUE_OPS = new Set(['empty', 'not_empty']);

const OPS_BY_TYPE = {
  bool: ['not_empty', 'empty', 'eq'],
  list: ['in', 'not_in', 'empty', 'not_empty'],
  number: ['eq', 'ne', 'in', 'not_in', 'gt', 'ge', 'lt', 'le', 'empty', 'not_empty'],
  text: ['eq', 'ne', 'in', 'not_in', 'contains', 'prefix', 'suffix', 'regex', 'empty', 'not_empty'],
};

const JOIN_LIMIT_KEYS = new Set(['max_items', 'overflow']);

export function tagStep(step) {
  return step.processor.stage === 'tags' || step.params.field === 'tag';
}

export function orderRuleSteps(steps) {
  return [...steps].sort((a, b) => Number(tagStep(a)) - Number(tagStep(b)));
}

/** Balanced column count (up to 3) matching Desktop's presetGridCols/ruleGridCols. */
export function ruleGridCols(count) {
  if (count <= 1) return 1;
  if (count === 2 || count === 4) return 2;
  return 3;
}

/** Human-readable label for a processor field choice value. */
export function ruleChoiceLabel(fieldKey, value) {
  switch (fieldKey) {
    case 'source':
    case 'targets':
      if (value === 'album_artist') return 'Album artists';
      if (value === 'artist') return 'Track artists';
      if (value === 'genres') return 'Genres';
      if (value === 'audio_traits') return 'Audio traits';
      return value;
    case 'apply_to':
      if (value === 'both') return 'Tags & paths';
      if (value === 'tags') return 'Tags only';
      if (value === 'paths') return 'Paths only';
      return value;
    case 'match_mode':
      if (value === 'suffix') return 'Suffix';
      if (value === 'prefix') return 'Prefix';
      if (value === 'literal') return 'Exact';
      if (value === 'regex') return 'Regex';
      return value;
    case 'mode':
      if (value === 'set') return 'Replace';
      if (value === 'append') return 'Append';
      if (value === 'if_empty') return 'If empty';
      return value;
    case 'field':
      if (value === 'tag') return 'Named tag';
      if (value === 'source') return 'In place';
      return conditionLabel(value);
    case 'on_empty':
      return value === 'original' ? 'Use original' : 'Skip';
    case 'ops':
      if (value === 'nfc') return 'Unicode NFC';
      if (value === 'width') return 'Half-width';
      if (value === 'space') return 'Collapse spaces';
      return value;
    case 'case_sensitive':
      if (value === 'true') return 'Yes';
      if (value === 'false') return 'No';
      return value;
    default:
      return value;
  }
}

/** Whether `field` is shown given current `params` (evaluates field.show_when). */
export function ruleFieldVisible(field, params) {
  if (!field || !field.show_when) return true;
  const current = params && params[field.show_when.key] !== undefined ? String(params[field.show_when.key]) : '';
  return (current === field.show_when.value) !== Boolean(field.show_when.not);
}

/** Parses a comma-separated multi_choice string into trimmed tokens. */
export function parseMultiChoice(value) {
  if (!value) return [];
  return String(value)
    .split(',')
    .map((s) => s.trim())
    .filter(Boolean);
}

/** Toggles `choice` inside a comma-separated multi_choice string, keeping catalog order. */
export function toggleMultiChoice(value, choice, allChoices = []) {
  const active = new Set(parseMultiChoice(value));
  if (active.has(choice)) active.delete(choice);
  else active.add(choice);
  const order = Array.isArray(allChoices) && allChoices.length ? allChoices : [...active];
  return order.filter((c) => active.has(c)).join(',');
}

/** Reports whether raw condition list values contain delimiters or edge spaces that cannot round-trip via semicolon text. */
export function isLossyConditionValues(values) {
  return Array.isArray(values) && values.some((v) => {
    const s = String(v ?? '');
    return s.includes(';') || s !== s.trim();
  });
}

function preserveConditionValues(raw) {
  if (!Array.isArray(raw)) return parseConditionValues(raw);
  const out = [];
  for (const item of raw) {
    const s = String(item ?? '');
    if (s !== '' && !out.includes(s)) out.push(s);
  }
  return out;
}

/** Parses a semicolon-separated string or array into deduplicated non-empty condition values. */
export function parseConditionValues(raw) {
  const items = Array.isArray(raw) ? raw : raw ? String(raw).split(';') : [];
  const out = [];
  for (const item of items) {
    const s = String(item ?? '').trim();
    if (s && !out.includes(s)) out.push(s);
  }
  return out;
}

/** Formats condition values for the single-line editor input. */
export function formatConditionValues(values) {
  return (Array.isArray(values) ? preserveConditionValues(values) : parseConditionValues(values)).join('; ');
}

/** Catalog type ("text" | "number" | "bool" | "list") for a condition field. */
export function fieldType(catalog, field) {
  return catalog?.condition_field_types?.[field] || 'text';
}

/** Allowed condition operators for `field`, ordered for the field's type. */
export function opsForField(catalog, field) {
  const type = fieldType(catalog, field);
  const allowed = OPS_BY_TYPE[type] || OPS_BY_TYPE.text;
  const known = catalog?.condition_ops;
  return Array.isArray(known) && known.length ? allowed.filter((op) => known.includes(op)) : [...allowed];
}

/** Applies a field/op/value/values edit to a draft condition while enforcing type invariants. */
export function updateCondition(condition, patch, catalog) {
  const prevField = condition.field;
  const nextField = patch.field !== undefined ? patch.field : prevField;
  const fieldChanged = nextField !== prevField;
  const prevType = fieldType(catalog, prevField);
  const nextType = fieldType(catalog, nextField);
  const allowed = opsForField(catalog, nextField);
  let nextOp = patch.op !== undefined ? patch.op : condition.op;
  if (fieldChanged && allowed.length && !allowed.includes(nextOp)) {
    nextOp = allowed[0];
  }
  if (NO_VALUE_OPS.has(nextOp)) {
    return { field: nextField, op: nextOp };
  }
  if (LIST_VALUE_OPS.has(nextOp)) {
    if (patch.valuesText !== undefined) {
      return { field: nextField, op: nextOp, values: parseConditionValues(patch.valuesText), valuesText: patch.valuesText };
    }
    if (patch.values !== undefined) {
      const values = preserveConditionValues(patch.values);
      return { field: nextField, op: nextOp, values, valuesText: formatConditionValues(values) };
    }
    if (LIST_VALUE_OPS.has(condition.op) && (!fieldChanged || prevType !== 'bool')) {
      if (isLossyConditionValues(condition.values) && (condition.valuesText === undefined || condition.valuesText === formatConditionValues(condition.values))) {
        const values = preserveConditionValues(condition.values);
        return { field: nextField, op: nextOp, values, valuesText: formatConditionValues(values) };
      }
      const values = parseConditionValues(condition.valuesText ?? condition.values);
      return { field: nextField, op: nextOp, values, valuesText: condition.valuesText ?? formatConditionValues(values) };
    }
    const seed = !fieldChanged || prevType !== 'bool' ? parseConditionValues(condition.value) : [];
    return { field: nextField, op: nextOp, values: seed, valuesText: formatConditionValues(seed) };
  }
  if (nextType === 'bool' && nextOp === 'eq') {
    return { field: nextField, op: 'eq', value: 'true' };
  }
  let value = patch.value !== undefined ? patch.value : condition.value ?? '';
  if (patch.value === undefined) {
    if (LIST_VALUE_OPS.has(condition.op)) value = '';
    else if (fieldChanged && prevType === 'bool') value = '';
  }
  return { field: nextField, op: nextOp, value };
}

/** Initial param map for a processor descriptor using field defaults. */
export function ruleDefaults(processor) {
  const out = {};
  for (const f of (processor && processor.fields) || []) {
    if (f.default !== undefined && f.default !== '') {
      out[f.key] = f.default;
    } else if (f.type === 'choice' && Array.isArray(f.choices) && f.choices.length) {
      out[f.key] = f.choices[0];
    } else if (f.type === 'multi_choice' && Array.isArray(f.choices) && f.choices.length) {
      out[f.key] = f.choices.join(',');
    } else {
      out[f.key] = '';
    }
  }
  return out;
}

/** Merges an existing rule's params on top of processor defaults for editing. */
export function normalizeRuleParams(processor, raw) {
  const out = ruleDefaults(processor);
  if (raw && typeof raw === 'object') {
    for (const f of (processor && processor.fields) || []) {
      if (Object.hasOwn(raw, f.key) && raw[f.key] !== undefined && raw[f.key] !== null) {
        out[f.key] = String(raw[f.key]);
      }
    }
  }
  return out;
}

/** Returns a free, URL-safe rule id derived from processor id (e.g. strip-album-suffix, strip-album-suffix-2). */
export function freeRuleID(processorId, rules) {
  const base = String(processorId || 'rule')
    .replace(/[^A-Za-z0-9._-]+/g, '-')
    .replace(/^[^A-Za-z0-9]+/, '')
    .slice(0, 56) || 'rule';
  const taken = (id) => RESERVED_RULE_IDS.has(id.toLowerCase()) || (Array.isArray(rules) && rules.some((r) => r.id === id));
  let id = base;
  for (let i = 2; taken(id); i++) id = `${base}-${i}`;
  return id;
}

/** Show the folder collision hint when a rule can change the album directory. */
export function ruleAffectsAlbumFolder(rule) {
  if (!rule || !rule.enabled) return false;
  return rule.actions.some(actionAffectsAlbumFolder);
}

export function actionAffectsAlbumFolder(rule) {
  const params = rule.params || {};
  const scope = params.apply_to || 'both';
  if (scope !== 'both' && scope !== 'paths') return false;
  if (rule.processor === 'remove_tag' || params.field === 'tag') return false;
  if (rule.processor === 'join') return !params.targets || parseMultiChoice(params.targets).includes('album_artist');
  const field = params.field || (rule.processor === 'map' ? 'genre' : rule.processor === 'extract' ? 'tag' : 'album');
  return field === 'album' || field === 'album_artist';
}

/** Concise one-line summary of what a configured rule does (omits processor name when it repeats the rule title). */
export function ruleSummaryLine(rule, processors) {
  const count = rule.conditions?.length || 0;
  const n = rule.actions.length;
  if (count || n > 1) {
    const when = count ? `${rule.match === 'any' ? 'Any' : 'All'} of ${count} conditions` : 'Always';
    let summary = when;
    if (count === 1) {
      const c = rule.conditions[0];
      const val = Array.isArray(c.values) && c.values.length ? c.values.join('; ') : (c.value || '');
      summary = `When ${conditionLabel(c.field)} ${conditionLabel(c.op)} ${val}`.trim();
    }
    return `${summary} · ${n} action${n > 1 ? 's' : ''}`;
  }
  const action = rule.actions[0];
  const { processor, params: p = {}, entries } = action;
  const label = processors?.find((d) => d.id === processor)?.name || processor;
  const join = (detail) => (rule.name === label ? detail : `${label} · ${detail}`);
  const named = p.field === 'tag';
  const target = named ? p.tag_key : ruleChoiceLabel('field', p.field || 'album');
  const scope = named ? '' : ` · ${ruleChoiceLabel('apply_to', p.apply_to || 'both')}`;
  switch (processor) {
    case 'join': {
      const lists = named ? [p.source] : parseMultiChoice(p.targets);
      const subtitle = lists.map((k) => ruleChoiceLabel(named ? 'source' : 'targets', k)).join(' + ');
      const limit = p.max_items ? ` · max ${p.max_items}` : '';
      return join(`${subtitle}${named ? ' → ' + target : ''} · “${p.separator}”${limit}${scope}`);
    }
    case 'set':
      return join(`${target} = ${p.template}${scope}`);
    case 'remove_tag':
      return join(p.tag_key);
    case 'text_replace':
      if (p.pattern) return join(`${target} “${p.pattern}”${scope}`);
      break;
    case 'extract':
      if (p.pattern) return join(`${p.from || 'source'} → ${target}${scope}`);
      break;
    case 'map': {
      const nEntries = entries && typeof entries === 'object' ? Object.keys(entries).length : 0;
      return join(`${target} · ${nEntries} ${nEntries === 1 ? 'entry' : 'entries'}${scope}`);
    }
    case 'normalize': {
      const ops = parseMultiChoice(p.ops).map((k) => ruleChoiceLabel('ops', k)).join(', ');
      return join(`${target}${ops ? ' · ' + ops : ''}${scope}`);
    }
  }
  return label;
}

/** Optimistically inserts or replaces `rule` inside a RulesResponse. */
export function withRule(res, rule) {
  const rules = res && Array.isArray(res.rules) ? res.rules : [];
  const at = rules.findIndex((r) => r.id === rule.id);
  const next = at < 0 ? [...rules, rule] : rules.map((r, i) => (i === at ? rule : r));
  return { rules: next };
}

/** Optimistically removes rule `id` from a RulesResponse. */
export function withoutRule(res, id) {
  const rules = res && Array.isArray(res.rules) ? res.rules : [];
  return { rules: rules.filter((r) => r.id !== id) };
}

/** Optimistically reorders rules inside a RulesResponse by `ids`. */
export function reorderedRules(res, ids) {
  const rules = res && Array.isArray(res.rules) ? res.rules : [];
  const byId = new Map(rules.map((r) => [r.id, r]));
  const next = ids.map((id) => byId.get(id)).filter(Boolean);
  for (const r of rules) {
    if (!ids.includes(r.id)) next.push(r);
  }
  return { rules: next };
}

const OP_LABELS = {
  eq: 'equals', ne: 'does not equal', in: 'is one of', not_in: 'is not one of',
  contains: 'contains', prefix: 'starts with', suffix: 'ends with',
  regex: 'matches regex', empty: 'is empty', not_empty: 'is not empty',
  gt: 'greater than', ge: 'at least', lt: 'less than', le: 'at most',
};

const FIELD_LABELS = {
  artist: 'Track artist', artist_count: 'Track artist count', album_id: 'Album ID', title: 'Track title', album: 'Album title', isrc: 'ISRC', upc: 'UPC',
  alac_broken: 'ALAC report', alac_status: 'ALAC status', bad_frames: 'Damaged frames',
  is_compilation: 'Compilation', album_track_count: 'Album track count', content_rating: 'Content rating',
  apple_digital_master: 'Apple Digital Master', has_lyrics: 'Has lyrics',
  track_number: 'Track number', track_count: 'Track count', disc_number: 'Disc number', disc_count: 'Disc count',
  genres: 'Genres', audio_traits: 'Audio traits',
};

export function conditionLabel(key) {
  return OP_LABELS[key] || FIELD_LABELS[key] || key.replaceAll('_', ' ').replace(/^./, (s) => s.toUpperCase());
}

// Conditions and templates have the same availability constraints. An album
// folder must remain stable even when individual tracks have different data.
export function fieldAvailable(catalog, key, output, albumFolder) {
  const field = key.replace(/_raw$/, '');
  if (output && !catalog.output_fields.includes(field)) return false;
  return !albumFolder || !catalog.track_fields.includes(field);
}

export function variableLabel(key) {
  const label = key.endsWith('_raw') ? 'Original ' + conditionLabel(key.slice(0, -4)).toLowerCase() : conditionLabel(key);
  return `${label} · {${key}}`;
}

function hydrateEntries(raw) {
  if (Array.isArray(raw)) {
    return raw.map((row) => ({ from: String(row?.from ?? ''), to: String(row?.to ?? '') }));
  }
  if (raw && typeof raw === 'object') {
    return Object.entries(raw).map(([from, to]) => ({ from, to: String(to ?? '') }));
  }
  return [];
}

function serializeEntries(entries) {
  const out = {};
  const put = (k, v) => Object.defineProperty(out, k, { value: v, enumerable: true, configurable: true, writable: true });
  if (Array.isArray(entries)) {
    for (const row of entries) {
      const from = String(row?.from ?? '');
      const to = String(row?.to ?? '');
      if (from === '' && to === '') continue;
      put(from, to);
    }
    return out;
  }
  if (entries && typeof entries === 'object') {
    for (const [k, v] of Object.entries(entries)) {
      const to = String(v ?? '');
      if (k === '' && to === '') continue;
      put(k, to);
    }
  }
  return out;
}

function hydrateCondition(c) {
  if (NO_VALUE_OPS.has(c.op)) return { field: c.field, op: c.op };
  if (LIST_VALUE_OPS.has(c.op)) {
    const values = preserveConditionValues(c.values);
    return { field: c.field, op: c.op, values, valuesText: formatConditionValues(values) };
  }
  return { field: c.field, op: c.op, value: c.value ?? '' };
}

/** Hydrate a fresh visual draft from a server document (or a saved rule). */
export function visualDraft(doc, processors) {
  const steps = (doc.actions || []).map(({ processor, params, entries }) => {
    const descriptor = processors.find((p) => p.id === processor);
    if (!descriptor) return { missing: processor };
    const step = { processor: descriptor, params: normalizeRuleParams(descriptor, params) };
    if (descriptor.has_entries) {
      const rows = hydrateEntries(entries);
      step.entries = rows.length ? rows : [{ from: '', to: '' }];
    }
    return step;
  });
  return {
    name: doc.name || '',
    match: doc.match || 'all',
    conditions: (doc.conditions || []).map(hydrateCondition),
    steps,
    tests: doc.tests || [],
  };
}

export function insertRuleStep(steps, processor, hasTrackCondition = false, tagsOnly = false) {
  const params = ruleDefaults(processor);
  if (tagsOnly && processor.stage === 'target') params.field = 'tag';
  if (hasTrackCondition && actionAffectsAlbumFolder({ processor: processor.id, params })) {
    if (processor.id === 'join') params.targets = 'artist';
    else params.apply_to = 'tags';
  }
  const step = processor.has_entries
    ? { processor, params, entries: [{ from: '', to: '' }] }
    : { processor, params };
  return orderRuleSteps([...steps, step]);
}

/** Serialize only portable data, never identifiers, switches or write options. */
export function ruleDocument({ name, match, conditions, actions, tests }) {
  const doc = { version: 1, name: name || '', match: match || 'all', conditions: conditions || [], actions: actions || [] };
  if (tests?.length) doc.tests = tests;
  return doc;
}

export function visualDocument(draft) {
  const actions = draft.steps.map(({ processor, params, entries }) => {
    const outParams = Object.fromEntries(
      processor.fields
        .filter((f) => ruleFieldVisible(f, params))
        .filter((f) => !(processor.id === 'join' && JOIN_LIMIT_KEYS.has(f.key) && !params[f.key]))
        .map((f) => [f.key, params[f.key]]),
    );
    const action = { processor: processor.id, params: outParams };
    if (processor.has_entries) {
      action.entries = serializeEntries(entries);
    }
    return action;
  });
  const conditions = (draft.conditions || []).map((c) => {
    const { field, op } = c;
    if (NO_VALUE_OPS.has(op)) return { field, op };
    if (LIST_VALUE_OPS.has(op)) {
      if (isLossyConditionValues(c.values) && (c.valuesText === undefined || c.valuesText === formatConditionValues(c.values))) {
        return { field, op, values: preserveConditionValues(c.values) };
      }
      const values = c.valuesText !== undefined
        ? parseConditionValues(c.valuesText)
        : Array.isArray(c.values) ? preserveConditionValues(c.values) : parseConditionValues(c.value);
      return { field, op, values };
    }
    return { field, op, value: c.value ?? '' };
  });
  return ruleDocument({ ...draft, actions, conditions });
}

export function ruleJSON(doc) {
  const portable = ruleDocument(doc);
  const pretty = JSON.stringify(portable, null, 2);
  // A normalized document near the API limit can exceed it after indentation.
  return new TextEncoder().encode(pretty).length > 144 * 1024 ? JSON.stringify(portable) : pretty;
}

/** Formats a list of rules as a portable multi-rule bundle JSON string. */
export function bundleJSON(rules) {
  const portable = {
    version: 1,
    rules: (Array.isArray(rules) ? rules : []).map((r) => ruleDocument(r)),
  };
  const pretty = JSON.stringify(portable, null, 2);
  return new TextEncoder().encode(pretty).length > 960 * 1024 ? JSON.stringify(portable) : pretty;
}

// The checker normalizes the document. Only its output may be previewed or
// written. Empty arrays clear deleted tests and conditions in partial edits.
export function ruleBody({ name, match, actions, conditions, tests }) {
  return { name: name || '', match: match || 'all', actions, conditions: conditions || [], tests: tests || [] };
}

export function ruleWrite(checked, rules, editing, enabled = true) {
  const body = ruleBody(checked);
  if (editing) return { id: editing.id, body };
  const id = freeRuleID(body.actions[0].processor, rules);
  return { id, body: { ...body, enabled, create_only: true } };
}

/** Whether a checked single rule or bundle passes all declared tests (or has none). */
export function checkCanApply(check) {
  if (!check) return false;
  if (check.kind === 'bundle') {
    const ruleCount = check.bundle?.rules?.length ?? check.rules?.length ?? 0;
    if (!ruleCount) return false;
    const hasTests = (check.results?.length || 0) > 0 || (check.rules || []).some((r) => r.results?.length > 0);
    return !hasTests || Boolean(check.verified);
  }
  if (!check.document) return false;
  const hasTests = (check.document.tests?.length || 0) > 0 || (check.results?.length || 0) > 0;
  return !hasTests || Boolean(check.verified);
}

export function checkSummary(check) {
  if (check.kind === 'bundle') {
    const ruleCount = check.bundle?.rules?.length ?? check.rules?.length ?? 0;
    const ruleLabel = `${ruleCount} ${ruleCount === 1 ? 'rule' : 'rules'}`;
    const allTests = [
      ...(check.rules || []).flatMap((r) => r.results || []),
      ...(Array.isArray(check.results) ? check.results : []),
    ];
    const total = allTests.length;
    if (!total) return `${ruleLabel} · No tests`;
    const passed = allTests.filter((t) => t.passed).length;
    if (total === 1) return `${ruleLabel} · ${passed === 1 ? '1 test passed' : '1 test failed'}`;
    return `${ruleLabel} · ${passed} of ${total} tests passed`;
  }
  const results = Array.isArray(check.results) ? check.results : [];
  const total = results.length;
  if (!total) return 'Valid format · No tests';
  if (total === 1) return check.verified ? '1 test passed' : '1 test failed';
  return `${results.filter((t) => t.passed).length} of ${total} tests passed`;
}

function formatTestDifferences(results, prefix = '') {
  return (results || []).flatMap((test) =>
    (test.differences || []).map((diff) =>
      `${prefix}${test.name} · ${diff.field} — expected ${JSON.stringify(diff.expected)}, got ${JSON.stringify(diff.actual)}`,
    ),
  );
}

export function checkDifferences(check) {
  if (check.kind === 'bundle') {
    const lines = [];
    for (const [i, r] of (check.rules || []).entries()) {
      const label = r.document?.name || `Rule ${i + 1}`;
      lines.push(...formatTestDifferences(r.results, `${label} › `));
    }
    lines.push(...formatTestDifferences(check.results, 'Chain › '));
    return lines.join('\n');
  }
  return formatTestDifferences(check.results).join('\n');
}

function stripCodeFence(text) {
  const trimmed = String(text || '').trim();
  const m = trimmed.match(/^```(?:json)?\r?\n([\s\S]*?)\r?\n```$/i);
  return m ? m[1] : trimmed;
}

/** Builds a copyable AI fix prompt containing the verbatim error diff and current JSON. */
export function formatRuleFixPrompt(source, diff) {
  const errors = String(diff || '').trim();
  const body = stripCodeFence(source);
  if (!body) return errors;
  return [
    'Fix this AMDL processing rule so all checks and tests pass. Return only the corrected JSON.',
    '',
    'Errors:',
    errors,
    '',
    'Current JSON:',
    '```json',
    body,
    '```',
  ].join('\n');
}
