// Processing rules helpers: processor grouping, balanced picker grid columns,
// choice labels, conditional visibility, summary formatting, validation and
// optimistic list updates. Pure (no DOM), covered by jstest/rules.test.mjs.

/** Processor kinds GET /api/v1/rules/catalog names, in the editor's order. */
export const RULE_KINDS = [
  { id: 'cleanup', label: 'Text & paths' },
  { id: 'tags', label: 'Audio tags' },
];

const RESERVED_RULE_IDS = new Set(['catalog', 'order', 'preview']);

/** Processors from GET /api/v1/rules/catalog grouped by kind, in editor order. */
export function ruleGroups(processors) {
  const list = Array.isArray(processors) ? processors : [];
  const known = RULE_KINDS.map((k) => ({ ...k, processors: list.filter((p) => p.kind === k.id) }));
  const other = list.filter((p) => !RULE_KINDS.some((k) => k.id === p.kind));
  if (other.length) {
    const last = known[known.length - 1];
    known[known.length - 1] = { ...last, processors: [...last.processors, ...other] };
  }
  return known.filter((g) => g.processors.length > 0);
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
    case 'suffixes':
      if (value === 'single') return ' - Single';
      if (value === 'ep') return ' - EP';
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
      return value;
    case 'overwrite':
      if (value === 'if_empty') return 'If empty';
      if (value === 'always') return 'Always';
      return value;
    case 'field':
    case 'source':
      switch (value) {
        case 'album': return 'ALBUM';
        case 'album_raw': return 'ALBUM (Apple raw)';
        case 'title': return 'TITLE';
        case 'artist': return 'ARTIST';
        case 'album_artist': return 'ALBUMARTIST';
        case 'genre': return 'GENRE';
        case 'date': return 'DATE';
        case 'release_time': return 'RELEASETIME';
        case 'label': return 'LABEL';
        case 'isrc': return 'ISRC';
        case 'upc': return 'UPC';
        case 'copyright': return 'COPYRIGHT';
        case 'codec': return 'CODEC';
        case 'quality': return 'QUALITY';
        case 'alac_broken': return 'ALACBROKEN';
        case 'static': return 'Static value';
        default: return value;
      }
    default:
      return value;
  }
}

/** Whether `field` is shown given current `params` (evaluates field.show_when). */
export function ruleFieldVisible(field, params) {
  if (!field || !field.show_when) return true;
  const current = params && params[field.show_when.key] !== undefined ? String(params[field.show_when.key]) : '';
  return current === field.show_when.value;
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

/** Whether an enabled rule can alter the album folder segment (triggering [AlbumId] collision protection). */
export function ruleAffectsAlbumFolder(rule) {
  if (!rule || !rule.enabled) return false;
  const params = rule.params || {};
  const scope = params.apply_to || 'both';
  if (scope !== 'both' && scope !== 'paths') return false;
  if (rule.processor === 'strip_album_suffix') return true;
  if (rule.processor === 'text_replace') {
    const field = params.field || 'album';
    return field === 'album' || field === 'album_artist';
  }
  return false;
}

/** Concise one-line summary of what a configured rule does (omits processor name when it repeats the rule title). */
export function ruleSummaryLine(rule, processors) {
  const list = Array.isArray(processors) ? processors : [];
  const proc = list.find((p) => p.id === rule.processor);
  const label = (proc && proc.name) || rule.processor || 'Rule';
  const sameAsTitle = String(rule.name || '').trim().toLowerCase() === label.toLowerCase();
  const join = (detail) => (sameAsTitle ? detail : `${label} · ${detail}`);
  const p = rule.params || {};
  switch (rule.processor) {
    case 'strip_album_suffix': {
      const parts = parseMultiChoice(p.suffixes).map((tok) => ruleChoiceLabel('suffixes', tok).trim());
      const scope = ruleChoiceLabel('apply_to', p.apply_to || 'both');
      if (parts.length && scope) return join(`${parts.join(', ')} · ${scope}`);
      break;
    }
    case 'text_replace': {
      const fld = ruleChoiceLabel('field', p.field || 'album');
      const scope = ruleChoiceLabel('apply_to', p.apply_to || 'both');
      if (p.pattern) return join(`${fld} “${p.pattern}” · ${scope}`);
      break;
    }
    case 'format_date_tag':
      if (p.format) return join(`DATE → ${p.format}`);
      break;
    case 'tag_on_alac_damage':
      if (p.tag_key) return join(`${p.tag_key} = ${p.value || ''}`);
      break;
    case 'map_tag': {
      const src = ruleChoiceLabel('source', p.source || 'release_time');
      if (p.target_key) return join(`${src} → ${p.target_key}`);
      break;
    }
    default:
      break;
  }
  return label;
}

/**
 * Builds the PUT /api/v1/rules/{id} payload from sheet state, or returns {error}.
 * Preserves intentional leading/trailing whitespace in text fields (such as " (Deluxe)").
 */
export function ruleWrite(draft, rules) {
  const proc = draft && draft.processor;
  if (!proc) return { error: 'Pick a rule type' };
  const id = draft.editing || freeRuleID(proc.id, rules);
  const name = String(draft.name || '').trim() || proc.name;
  if (name.length > 80) return { error: 'Rule name must be at most 80 characters' };
  const params = {};
  for (const f of proc.fields || []) {
    const raw = draft.params && draft.params[f.key] !== undefined && draft.params[f.key] !== null ? String(draft.params[f.key]) : '';
    const visible = ruleFieldVisible(f, draft.params || {});
    if (!visible) {
      params[f.key] = '';
      continue;
    }
    if (f.type === 'multi_choice') {
      const tokens = parseMultiChoice(raw);
      if (tokens.length === 0 && !f.optional) return { error: `Select at least one value for ${f.label}` };
      const ordered = (f.choices || []).filter((c) => tokens.includes(c));
      params[f.key] = ordered.join(',');
    } else if (f.type === 'choice') {
      const v = raw.trim();
      if (!v && !f.optional) return { error: `${f.label} is required` };
      params[f.key] = v;
    } else {
      if (!raw && !f.optional) return { error: `${f.label} is required` };
      params[f.key] = raw;
    }
  }
  const body = { name, processor: proc.id, params };
  if (!draft.editing) body.enabled = true;
  return { id, body };
}

/** Builds a draft rule object for POST /api/v1/rules/preview without rejecting incomplete optional fields. */
export function rulePreviewDraft(draft) {
  const proc = draft && draft.processor;
  if (!proc) return null;
  const params = {};
  for (const f of proc.fields || []) {
    const raw = draft.params && draft.params[f.key] !== undefined && draft.params[f.key] !== null ? String(draft.params[f.key]) : '';
    params[f.key] = ruleFieldVisible(f, draft.params || {}) ? raw : '';
  }
  return {
    id: draft.editing || '',
    name: String(draft.name || '').trim() || proc.name,
    enabled: true,
    processor: proc.id,
    params,
  };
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
