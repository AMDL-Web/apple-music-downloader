import test from 'node:test';
import assert from 'node:assert/strict';
import {
  RESERVED_RULE_IDS,
  actionAffectsAlbumFolder,
  bundleJSON,
  checkCanApply,
  checkDifferences,
  checkSummary,
  conditionLabel,
  fieldAvailable,
  formatConditionValues,
  formatRuleFixPrompt,
  freeRuleID,
  insertRuleStep,
  opsForField,
  orderRuleSteps,
  parseConditionValues,
  reorderedRules,
  ruleAffectsAlbumFolder,
  ruleBody,
  ruleChoiceLabel,
  ruleGridCols,
  ruleJSON,
  ruleSummaryLine,
  ruleWrite,
  toggleMultiChoice,
  updateCondition,
  visualDocument,
  visualDraft,
  withoutRule,
  withRule,
} from '../static/js/lib/rule-presets.js';

const separator = {
  id: 'join', name: 'Join list', kind: 'cleanup', stage: 'target',
  fields: [
    { key: 'field', type: 'choice', choices: ['source', 'tag'], default: 'source' },
    { key: 'separator', type: 'text', default: '; ' },
    { key: 'targets', type: 'multi_choice', choices: ['artist', 'album_artist'], show_when: { key: 'field', value: 'source' } },
    { key: 'source', type: 'choice', choices: ['artist', 'album_artist', 'genres', 'audio_traits'], default: 'artist', show_when: { key: 'field', value: 'tag' } },
    { key: 'max_items', type: 'text', optional: true },
    { key: 'overflow', type: 'text', optional: true },
    { key: 'tag_key', type: 'text', show_when: { key: 'field', value: 'tag' } },
    { key: 'apply_to', type: 'choice', choices: ['both', 'tags', 'paths'], show_when: { key: 'field', value: 'source' } },
  ],
};
const replace = {
  id: 'text_replace', name: 'Text replace', kind: 'cleanup', stage: 'target',
  fields: [
    { key: 'field', type: 'choice', choices: ['album', 'title'] },
    { key: 'pattern', type: 'text' },
    { key: 'replacement', type: 'text', optional: true },
    { key: 'apply_to', type: 'choice', choices: ['both', 'tags', 'paths'] },
  ],
};
const write = {
  id: 'set', name: 'Set value', kind: 'cleanup', stage: 'target',
  fields: [
    { key: 'field', type: 'choice', choices: ['album', 'tag'] },
    { key: 'tag_key', type: 'text', show_when: { key: 'field', value: 'tag' } },
    { key: 'apply_to', type: 'choice', choices: ['both', 'tags', 'paths'], show_when: { key: 'field', value: 'tag', not: true } },
    { key: 'template', type: 'text' },
  ],
};
const extract = {
  id: 'extract', name: 'Extract text', kind: 'cleanup', stage: 'target',
  fields: [
    { key: 'field', type: 'choice', choices: ['album', 'title', 'artist', 'album_artist', 'genre', 'tag'], default: 'tag' },
    { key: 'apply_to', type: 'choice', choices: ['both', 'tags', 'paths'], default: 'both', show_when: { key: 'field', value: 'tag', not: true } },
    { key: 'tag_key', type: 'text', show_when: { key: 'field', value: 'tag' } },
    { key: 'from', type: 'text' },
    { key: 'pattern', type: 'text' },
    { key: 'output', type: 'text', default: '$1' },
    { key: 'mode', type: 'choice', choices: ['set', 'append', 'if_empty'], default: 'set', show_when: { key: 'field', value: 'tag' } },
  ],
};
const mapProc = {
  id: 'map', name: 'Map values', kind: 'cleanup', stage: 'target', has_entries: true,
  fields: [
    { key: 'field', type: 'choice', choices: ['album', 'title', 'artist', 'album_artist', 'genre', 'tag'], default: 'genre' },
    { key: 'apply_to', type: 'choice', choices: ['both', 'tags', 'paths'], default: 'both', show_when: { key: 'field', value: 'tag', not: true } },
    { key: 'tag_key', type: 'text', show_when: { key: 'field', value: 'tag' } },
    { key: 'case_sensitive', type: 'choice', choices: ['true', 'false'], default: 'true' },
    { key: 'mode', type: 'choice', choices: ['set', 'append', 'if_empty'], default: 'set', show_when: { key: 'field', value: 'tag' } },
  ],
};
const normalize = {
  id: 'normalize', name: 'Normalize text', kind: 'cleanup', stage: 'target',
  fields: [
    { key: 'field', type: 'choice', choices: ['album', 'title', 'artist', 'album_artist', 'genre', 'tag'], default: 'album' },
    { key: 'apply_to', type: 'choice', choices: ['both', 'tags', 'paths'], default: 'both', show_when: { key: 'field', value: 'tag', not: true } },
    { key: 'tag_key', type: 'text', show_when: { key: 'field', value: 'tag' } },
    { key: 'ops', type: 'multi_choice', choices: ['nfc', 'width', 'space'], default: 'nfc,width,space' },
  ],
};
const catalog = [separator, write, replace, extract, mapProc, normalize];

const fieldCatalog = {
  condition_ops: ['eq', 'ne', 'in', 'not_in', 'contains', 'prefix', 'suffix', 'regex', 'empty', 'not_empty', 'gt', 'ge', 'lt', 'le'],
  condition_field_types: {
    album: 'text',
    track_count: 'number',
    is_compilation: 'bool',
    apple_digital_master: 'bool',
    genres: 'list',
    audio_traits: 'list',
  },
};

test('presets use a balanced grid and list selection retains catalog order', () => {
  for (const n of [1, 2, 3, 4, 5, 6]) {
    const cols = ruleGridCols(n);
    assert.ok(cols <= n && cols <= 3 && n % cols !== 1);
  }
  assert.equal(toggleMultiChoice('album_artist', 'artist', ['artist', 'album_artist']), 'artist,album_artist');
});

test('IDs avoid reserved routes and existing records, including in a second import', () => {
  assert.equal(freeRuleID('check', []), 'check-2');
  assert.equal(freeRuleID('preview', []), 'preview-2');
  const doc = { actions: [{ processor: 'set' }] };
  const { id, body } = ruleWrite(doc, [{ id: 'set' }], null, false);
  assert.equal(id, 'set-2');
  assert.equal(body.create_only, true);
  assert.equal(body.enabled, false);
});

test('portable JSON round trip keeps whitespace, first action, explicit null expectations and tests', () => {
  const doc = {
    version: 1, name: 'Credits', match: 'any',
    conditions: [{ field: 'album', op: 'suffix', value: ' - EP' }, { field: 'album', op: 'empty' }],
    actions: [
      { processor: 'join', params: { field: 'source', separator: ' ; ', targets: 'artist,album_artist', apply_to: 'both' } },
      { processor: 'text_replace', params: { field: 'album', pattern: ' - EP', replacement: '', apply_to: 'both' } },
      { processor: 'set', params: { field: 'tag', tag_key: 'ORIGINALALBUM', template: '{album_raw}' } },
    ],
    tests: [{ name: 'EP', input: { album: 'Light - EP' }, expect: { tags: { ALBUM: 'Light', COMMENT: null }, matched: true } }],
  };
  const stored = { ...doc, id: 'local', enabled: false, create_only: true };
  const portable = JSON.parse(ruleJSON(stored));
  assert.deepEqual(portable, doc);
  const draft = visualDraft(portable, catalog);
  assert.deepEqual(visualDocument(draft), doc);
  draft.steps[0].params.separator = ' ';
  draft.steps.splice(1, 1);
  const next = visualDocument(draft);
  assert.equal(next.actions[0].params.separator, ' ');
  assert.equal(next.actions.length, 2);
  assert.equal(portable.actions[0].params.separator, ' ; ');
  assert.deepEqual(next.tests, doc.tests);
  const edit = ruleWrite({ ...next, tests: undefined, conditions: undefined }, [], stored);
  assert.equal(edit.id, stored.id);
  assert.ok(!('enabled' in edit.body) && !('create_only' in edit.body) && !('version' in edit.body));
  assert.deepEqual(edit.body.conditions, []);
  assert.deepEqual(edit.body.tests, []);
});

test('output changes are inserted before tags and track conditions cannot split album folders', () => {
  const tags = insertRuleStep([], write, false, true);
  const steps = insertRuleStep(insertRuleStep(tags, separator, true), replace, true);
  assert.equal(tags.length, 1);
  assert.deepEqual(steps.map((s) => s.processor), [separator, replace, write]);
  assert.equal(steps[0].params.targets, 'artist');
  assert.equal(steps[1].params.apply_to, 'tags');
  const fields = { output_fields: ['album', 'artist'], track_fields: ['artist'] };
  assert.equal(fieldAvailable(fields, 'album_raw', true, true), true);
  assert.equal(fieldAvailable(fields, 'artist_raw', true, true), false);
  assert.equal(fieldAvailable(fields, 'codec', true, false), false);
  assert.equal(fieldAvailable(fields, 'codec', false, false), true);
});

test('folder warning and summary follow ordered actions and optimistic edits', () => {
  const rule = { id: 'a', enabled: true, actions: [{ processor: 'join', params: { targets: 'artist', apply_to: 'both' } }] };
  const step = { processor: 'join', params: { targets: 'album_artist', apply_to: 'tags' } };
  const multi = { ...rule, id: 'b', actions: [...rule.actions, step] };
  assert.equal(ruleAffectsAlbumFolder(multi), false);
  step.params.apply_to = 'paths';
  assert.equal(ruleAffectsAlbumFolder(multi), true);
  assert.equal(ruleAffectsAlbumFolder({ ...multi, enabled: false }), false);
  assert.match(ruleSummaryLine(multi, catalog), /2 actions/);
  const state = withRule(withRule({ rules: [] }, rule), multi);
  assert.deepEqual(reorderedRules(state, ['b', 'a']).rules, [multi, rule]);
  assert.deepEqual(withoutRule(state, 'a').rules, [multi]);
});

test('a plain format check stays distinct from passing tests; failures retain per-case expectations', () => {
  const format = checkSummary({ verified: false, results: [] });
  assert.doesNotMatch(format, /passed|verified/i);
  const pass = { name: 'Album', passed: true };
  const fail = { name: 'EP', passed: false, differences: [{ field: 'tags.ALBUM', expected: 'Light', actual: 'Light - EP' }] };
  const result = { verified: false, results: [pass, fail] };
  assert.match(checkSummary(result), /1 of 2/);
  assert.match(checkDifferences(result), /EP.*tags.ALBUM.*Light.*Light - EP/);
  assert.match(checkSummary({ verified: true, results: [pass] }), /1 test passed/);
});

test('destination changes move a step across stages and drop only inactive keys', () => {
  const [one, two] = insertRuleStep(insertRuleStep([], write), write);
  one.params.template = '{album}';
  one.params.field = 'tag';
  one.params.tag_key = 'COMMENT';
  const steps = orderRuleSteps([one, two]);
  assert.equal(steps[0], two);
  const draft = { name: 'Edit', conditions: [], steps };
  assert.deepEqual(visualDocument(draft).actions[1].params, { field: 'tag', tag_key: 'COMMENT', template: '{album}' });
  one.params.field = 'album';
  assert.deepEqual(visualDocument(draft).actions[1].params, { field: 'album', apply_to: 'both', template: '{album}' });
});

test('RESERVED_RULE_IDS blocks all rule sub-routes including import, export, and samples', () => {
  for (const id of ['catalog', 'check', 'order', 'preview', 'import', 'export', 'samples']) {
    assert.equal(RESERVED_RULE_IDS.has(id), true);
    assert.equal(freeRuleID(id, []), `${id}-2`);
  }
});

test('opsForField and updateCondition enforce field-type operators and clean value/values transitions', () => {
  assert.deepEqual(opsForField(fieldCatalog, 'is_compilation'), ['not_empty', 'empty', 'eq']);
  assert.deepEqual(opsForField(fieldCatalog, 'genres'), ['in', 'not_in', 'empty', 'not_empty']);
  assert.deepEqual(opsForField(fieldCatalog, 'track_count'), ['eq', 'ne', 'in', 'not_in', 'gt', 'ge', 'lt', 'le', 'empty', 'not_empty']);
  assert.deepEqual(opsForField(fieldCatalog, 'album'), ['eq', 'ne', 'in', 'not_in', 'contains', 'prefix', 'suffix', 'regex', 'empty', 'not_empty']);
  assert.deepEqual(opsForField({}, 'unknown_field'), ['eq', 'ne', 'in', 'not_in', 'contains', 'prefix', 'suffix', 'regex', 'empty', 'not_empty']);

  // Switching text/contains -> bool auto-selects not_empty; bool + eq locks value to "true".
  const c1 = updateCondition({ field: 'album', op: 'contains', value: 'EP' }, { field: 'is_compilation' }, fieldCatalog);
  assert.deepEqual(c1, { field: 'is_compilation', op: 'not_empty' });
  const c2 = updateCondition(c1, { op: 'eq' }, fieldCatalog);
  assert.deepEqual(c2, { field: 'is_compilation', op: 'eq', value: 'true' });

  // Switching bool -> list auto-selects in and does not carry over "true".
  const c3 = updateCondition(c2, { field: 'genres' }, fieldCatalog);
  assert.deepEqual(c3, { field: 'genres', op: 'in', values: [], valuesText: '' });

  // Semicolon parsing deduplicates and trims; switching back to scalar clears values; empty clears both.
  assert.deepEqual(parseConditionValues(' Pop ; J-Pop ; ; Pop ; Rock '), ['Pop', 'J-Pop', 'Rock']);
  assert.equal(formatConditionValues(['Pop', 'J-Pop']), 'Pop; J-Pop');
  const c4 = updateCondition(c3, { valuesText: 'Pop; J-Pop; Pop; ' }, fieldCatalog);
  assert.deepEqual(c4.values, ['Pop', 'J-Pop']);
  assert.equal('value' in c4, false);

  const c5 = updateCondition({ field: 'album', op: 'in', values: ['A', 'B'], valuesText: 'A; B' }, { op: 'eq' }, fieldCatalog);
  assert.deepEqual(c5, { field: 'album', op: 'eq', value: '' });
  assert.equal('values' in c5, false);

  const c6 = updateCondition(c4, { op: 'empty' }, fieldCatalog);
  assert.deepEqual(c6, { field: 'genres', op: 'empty' });
  assert.equal('value' in c6, false);
  assert.equal('values' in c6, false);

  // Round-trip in/not_in through visualDraft and visualDocument.
  const doc = {
    version: 1, name: 'List filter', match: 'all',
    conditions: [
      { field: 'genres', op: 'in', values: ['Pop', 'J-Pop'] },
      { field: 'audio_traits', op: 'not_in', values: ['atmos'] },
      { field: 'is_compilation', op: 'empty' },
    ],
    actions: [{ processor: 'normalize', params: { field: 'album', apply_to: 'both', ops: 'nfc,width,space' } }],
  };
  const draft = visualDraft(doc, catalog);
  assert.equal(draft.conditions[0].valuesText, 'Pop; J-Pop');
  assert.deepEqual(visualDocument(draft), doc);
  assert.match(ruleSummaryLine({ ...doc, conditions: [doc.conditions[0]] }, catalog), /When Genres is one of Pop; J-Pop/);
  assert.equal(ruleSummaryLine(doc, catalog), 'All of 3 conditions · 1 action');
});

test('map entries, extract, normalize, and join max_items/overflow round-trip cleanly', () => {
  const doc = {
    version: 1, name: 'Tier 2 pipeline', match: 'all', conditions: [],
    actions: [
      { processor: 'join', params: { field: 'source', separator: ', ', targets: 'artist,album_artist', max_items: '2', overflow: ' et al.', apply_to: 'paths' } },
      { processor: 'normalize', params: { field: 'album', apply_to: 'both', ops: 'nfc,width' } },
      {
        processor: 'map',
        params: { field: 'genre', apply_to: 'both', case_sensitive: 'false' },
        entries: { 'J-Pop': 'Japanese Pop', 'K-Pop': 'Korean Pop' },
      },
      {
        processor: 'extract',
        params: { field: 'tag', tag_key: 'FEATURED', from: 'title', pattern: '\\(feat\\. ([^)]+)\\)', output: '$1', mode: 'set' },
      },
    ],
  };
  const draft = visualDraft(doc, catalog);
  assert.deepEqual(draft.steps[2].entries, [
    { from: 'J-Pop', to: 'Japanese Pop' },
    { from: 'K-Pop', to: 'Korean Pop' },
  ]);
  // Blank trailing UI row is ignored during serialization.
  draft.steps[2].entries.push({ from: '', to: '' });
  assert.deepEqual(visualDocument(draft), doc);
  assert.deepEqual(ruleBody(doc).actions[2].entries, doc.actions[2].entries);

  // Inserting a fresh map step seeds one blank entry row.
  const freshMap = insertRuleStep([], mapProc);
  assert.deepEqual(freshMap[0].entries, [{ from: '', to: '' }]);

  // Optional join limits are omitted when empty, keeping JSON concise.
  const plainJoin = visualDraft({
    version: 1, name: 'Join', match: 'all', conditions: [],
    actions: [{ processor: 'join', params: { field: 'tag', source: 'genres', separator: ' / ', tag_key: 'ALLGENRES' } }],
  }, catalog);
  assert.deepEqual(visualDocument(plainJoin).actions[0].params, {
    field: 'tag', source: 'genres', separator: ' / ', tag_key: 'ALLGENRES',
  });

  // Labels, folder impact, and single-action summaries cover new fields and primitives.
  assert.equal(conditionLabel('apple_digital_master'), 'Apple Digital Master');
  assert.equal(conditionLabel('ge'), 'at least');
  assert.equal(conditionLabel('in'), 'is one of');
  assert.equal(ruleChoiceLabel('source', 'audio_traits'), 'Audio traits');
  assert.equal(ruleChoiceLabel('ops', 'nfc'), 'Unicode NFC');
  assert.equal(ruleChoiceLabel('case_sensitive', 'false'), 'No');
  assert.equal(actionAffectsAlbumFolder({ processor: 'normalize', params: { field: 'album', apply_to: 'both' } }), true);
  assert.equal(actionAffectsAlbumFolder({ processor: 'map', params: { field: 'genre', apply_to: 'both' } }), false);
  assert.equal(actionAffectsAlbumFolder({ processor: 'map', params: { field: 'album_artist', apply_to: 'paths' } }), true);
  assert.match(ruleSummaryLine({ name: 'Map genre', conditions: [], actions: [doc.actions[2]] }, catalog), /2 entries/);
  assert.match(ruleSummaryLine({ name: 'Norm', conditions: [], actions: [doc.actions[1]] }, catalog), /Unicode NFC, Half-width/);
  assert.match(ruleSummaryLine({ name: 'Feat', conditions: [], actions: [doc.actions[3]] }, catalog), /title → FEATURED/);
  assert.match(ruleSummaryLine({ name: 'Cap', conditions: [], actions: [doc.actions[0]] }, catalog), /max 2/);
});

test('bundle check summary, differences, apply gate, and bundleJSON export work together', () => {
  const passingBundle = {
    kind: 'bundle',
    bundle: { version: 1, rules: [{ name: 'A', actions: [] }, { name: 'B', actions: [] }] },
    verified: true,
    rules: [
      { document: { name: 'A' }, verified: true, results: [{ name: 'case 1', passed: true, differences: [] }] },
      { document: { name: 'B' }, verified: false, results: [] },
    ],
    results: [{ name: 'chain 1', passed: true, differences: [] }],
  };
  assert.equal(checkSummary(passingBundle), '2 rules · 2 of 2 tests passed');
  assert.equal(checkDifferences(passingBundle), '');
  assert.equal(checkCanApply(passingBundle), true);

  const failingBundle = {
    kind: 'bundle',
    bundle: { version: 1, rules: [{ name: 'A', actions: [] }, { name: 'B', actions: [] }] },
    verified: false,
    rules: [
      {
        document: { name: 'A' },
        verified: false,
        results: [{ name: 'EP', passed: false, differences: [{ field: 'tags/ALBUM', expected: 'Light', actual: 'Light - EP' }] }],
      },
      { document: { name: 'B' }, verified: true, results: [{ name: 'Clean', passed: true, differences: [] }] },
    ],
    results: [{ name: 'Combined', passed: false, differences: [{ field: 'album_folder', expected: 'X', actual: 'Y' }] }],
  };
  assert.equal(checkSummary(failingBundle), '2 rules · 1 of 3 tests passed');
  const diffs = checkDifferences(failingBundle);
  assert.match(diffs, /A › EP · tags\/ALBUM — expected "Light", got "Light - EP"/);
  assert.match(diffs, /Chain › Combined · album_folder — expected "X", got "Y"/);
  assert.equal(checkCanApply(failingBundle), false);

  const noTestBundle = {
    kind: 'bundle',
    bundle: { version: 1, rules: [{ name: 'Only', actions: [] }] },
    verified: false,
    rules: [{ document: { name: 'Only' }, verified: false, results: [] }],
    results: [],
  };
  assert.equal(checkSummary(noTestBundle), '1 rule · No tests');
  assert.equal(checkCanApply(noTestBundle), true);

  const exported = JSON.parse(bundleJSON([
    { id: 'r1', enabled: true, name: 'One', match: 'all', conditions: [], actions: [{ processor: 'remove_tag', params: { tag_key: 'COMPOSER' } }] },
  ]));
  assert.deepEqual(exported, {
    version: 1,
    rules: [{ version: 1, name: 'One', match: 'all', conditions: [], actions: [{ processor: 'remove_tag', params: { tag_key: 'COMPOSER' } }] }],
  });
});

test('formatRuleFixPrompt preserves verbatim diff and wraps current JSON without double fences', () => {
  const diff = 'Two artists · tags/ARTIST — expected "wrong", got "A + B"';
  const raw = JSON.stringify({ version: 1, name: 'Credits', actions: [] });
  const prompt = formatRuleFixPrompt(raw, diff);
  assert.match(prompt, /Two artists.*ARTIST.*wrong.*A \+ B/);
  assert.ok(prompt.includes('```json\n' + raw + '\n```'));

  const fenced = '```json\n' + raw + '\n```';
  assert.equal(formatRuleFixPrompt(fenced, diff), prompt);
  assert.equal(formatRuleFixPrompt('', diff), diff);
});

test('visual roundtrip preserves lossy condition values and __proto__ map keys', () => {
  const doc = {
    version: 1,
    name: 'Edge cases',
    match: 'all',
    conditions: [{ field: 'genre', op: 'in', values: ['A;B', '  C '] }],
    actions: [{
      processor: 'map',
      params: { field: 'genre', apply_to: 'tags', case_sensitive: 'true' },
      entries: Object.assign(Object.create(null), { ['__proto__']: 'safe', Pop: '流行' }),
    }],
  };
  const draft = visualDraft(doc, catalog);
  const out = visualDocument(draft);
  assert.deepEqual(out.conditions, [{ field: 'genre', op: 'in', values: ['A;B', '  C '] }]);
  assert.equal(Object.hasOwn(out.actions[0].entries, '__proto__'), true);
  assert.equal(out.actions[0].entries['__proto__'], 'safe');
  assert.equal(out.actions[0].entries.Pop, '流行');
  const roundtripped = JSON.parse(JSON.stringify(out));
  assert.equal(Object.hasOwn(roundtripped.actions[0].entries, '__proto__'), true);
});
