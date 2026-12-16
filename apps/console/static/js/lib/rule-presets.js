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
    case 'targets':
      return value === 'album_artist' ? 'Album artists' : 'Track artists';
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
      if (value === 'if_empty') return 'If empty';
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
  return [rule, ...(rule.actions || [])].some(actionAffectsAlbumFolder);
}

export function actionAffectsAlbumFolder(rule) {
  const params = rule.params || {};
  const scope = params.apply_to || 'both';
  if (scope !== 'both' && scope !== 'paths') return false;
  if (rule.processor === 'strip_album_suffix') return true;
  if (rule.processor === 'artist_separator') return !params.targets || parseMultiChoice(params.targets).includes('album_artist');
  if (rule.processor === 'text_replace' || rule.processor === 'template') {
    const field = params.field || 'album';
    return field === 'album' || field === 'album_artist';
  }
  return false;
}

/** Concise one-line summary of what a configured rule does (omits processor name when it repeats the rule title). */
export function ruleSummaryLine(rule, processors) {
  const count = rule.conditions?.length || 0;
  if (count || rule.actions?.length) {
    const when = count ? `${rule.match === 'any' ? 'Any' : 'All'} of ${count} conditions` : 'Always';
    const summary = count === 1 ? `When ${conditionLabel(rule.conditions[0].field)} ${conditionLabel(rule.conditions[0].op)} ${rule.conditions[0].value || ''}`.trim() : when;
    const n = 1 + (rule.actions?.length || 0);
    return `${summary} · ${n} action${n > 1 ? 's' : ''}`;
  }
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
    case 'artist_separator': {
      const targets = parseMultiChoice(p.targets).map((k) => ruleChoiceLabel('targets', k));
      return join(`${targets.join(' + ')} · “${p.separator}” · ${ruleChoiceLabel('apply_to', p.apply_to || 'both')}`);
    }
    case 'template':
      return join(`${ruleChoiceLabel('field', p.field)} = ${p.template}`);
    case 'write_tag':
      return join(`${p.tag_key} = ${p.template}`);
    case 'remove_tag':
      return join(p.tag_key);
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
  eq: 'equals', ne: 'does not equal', contains: 'contains', prefix: 'starts with', suffix: 'ends with',
  regex: 'matches regex', empty: 'is empty', not_empty: 'is not empty', gt: 'greater than', lt: 'less than',
};

const FIELD_LABELS = {
  artist: 'Track artist', artist_count: 'Track artist count', album_id: 'Album ID', isrc: 'ISRC', upc: 'UPC',
  alac_broken: 'ALAC report', alac_status: 'ALAC status', bad_frames: 'Damaged frames',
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

// Keep a single ordered list in the editor. Only the wire format gives the
// first action its own fields, so existing single-step rules open unchanged.
export function editRuleSteps(rule, processors) {
  return [rule, ...(rule.actions || [])].map(({ processor, params }) => {
    const descriptor = processors.find((p) => p.id === processor);
    if (!descriptor) return { missing: processor };
    return { processor: descriptor, params: normalizeRuleParams(descriptor, params) };
  });
}

export function insertRuleStep(steps, processor, hasTrackCondition = false) {
  const next = [...steps];
  const firstTag = steps.findIndex((s) => s.processor.stage === 'tags');
  const at = processor.stage === 'output' && firstTag >= 0 ? firstTag : steps.length;
  const params = ruleDefaults(processor);
  if (hasTrackCondition && actionAffectsAlbumFolder({ processor: processor.id, params })) {
    if (processor.id === 'artist_separator') params.targets = 'artist';
    else params.apply_to = 'tags';
  }
  next.splice(at, 0, { processor, params });
  return next;
}

function encodeStep({ processor, params }, validate) {
  const out = {};
  for (const f of processor.fields || []) {
    const raw = String(params?.[f.key] ?? '');
    if (!ruleFieldVisible(f, params)) {
      out[f.key] = '';
      continue;
    }
    if (f.type === 'multi_choice') {
      const tokens = parseMultiChoice(raw);
      out[f.key] = (f.choices || []).filter((c) => tokens.includes(c)).join(',');
    } else {
      // Text can be entirely whitespace, e.g. an artist separator.
      out[f.key] = f.type === 'choice' ? raw.trim() : raw;
    }
    if (validate && !out[f.key] && !f.optional) return { error: `${f.label} is required` };
  }
  return { processor: processor.id, params: out };
}

function encodeRule(draft, validate) {
  const steps = draft.steps || [draft];
  if (!steps.length || steps.some((s) => !s.processor)) return { error: 'Choose an action' };
  const name = (draft.name || '').trim() || steps[0].processor.name;
  if (validate && [...name].length > 80) return { error: 'Rule name must be at most 80 characters' };
  const encoded = steps.map((step) => encodeStep(step, validate));
  const invalid = encoded.findIndex((s) => s.error);
  if (invalid >= 0) return { error: `Action ${invalid + 1} · ${encoded[invalid].error}` };
  const [first, ...actions] = encoded;
  const conditions = (draft.conditions || []).map(({ field, op, value }) => ({
    field, op, value: op === 'empty' || op === 'not_empty' ? '' : value,
  }));
  // Empty arrays explicitly remove previous conditions and actions on edit.
  return { name, ...first, match: draft.match || 'all', conditions, actions };
}

export function ruleWrite(draft, rules) {
  const body = encodeRule(draft, true);
  if (body.error) return body;
  const id = draft.editing || freeRuleID(body.processor, rules);
  if (!draft.editing) body.enabled = true;
  return { id, body };
}

export function rulePreviewDraft(draft) {
  const body = encodeRule(draft, false);
  return body.error ? null : { ...body, id: draft.editing || '', enabled: true };
}
