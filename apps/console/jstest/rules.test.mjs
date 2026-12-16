import test from 'node:test';
import assert from 'node:assert/strict';
import {
  RULE_KINDS,
  editRuleSteps,
  insertRuleStep,
  freeRuleID,
  normalizeRuleParams,
  parseMultiChoice,
  reorderedRules,
  ruleAffectsAlbumFolder,
  ruleChoiceLabel,
  ruleDefaults,
  ruleFieldVisible,
  ruleGridCols,
  ruleGroups,
  rulePreviewDraft,
  ruleSummaryLine,
  ruleWrite,
  toggleMultiChoice,
  withoutRule,
  withRule,
} from '../static/js/lib/rule-presets.js';

const CATALOG = [
  {
    id: 'strip_album_suffix',
    name: 'Strip album suffix',
    kind: 'cleanup',
    stage: 'output',
    fields: [
      { key: 'suffixes', label: 'Suffixes', type: 'multi_choice', choices: ['single', 'ep'], default: 'single,ep' },
      { key: 'apply_to', label: 'Apply to', type: 'choice', choices: ['both', 'tags', 'paths'], default: 'both' },
    ],
  },
  {
    id: 'text_replace',
    name: 'Text replace',
    kind: 'cleanup',
    stage: 'output',
    fields: [
      { key: 'field', label: 'Field', type: 'choice', choices: ['album', 'title'], default: 'album' },
      { key: 'apply_to', label: 'Apply to', type: 'choice', choices: ['both', 'tags', 'paths'], default: 'both' },
      { key: 'match_mode', label: 'Match mode', type: 'choice', choices: ['suffix', 'prefix', 'literal', 'regex'], default: 'suffix' },
      { key: 'pattern', label: 'Pattern', type: 'text' },
      { key: 'replacement', label: 'Replacement', type: 'text', optional: true },
    ],
  },
  {
    id: 'map_tag',
    name: 'Map tag',
    kind: 'tags',
    stage: 'tags',
    fields: [
      { key: 'source', label: 'Source', type: 'choice', choices: ['album_raw', 'static'], default: 'album_raw' },
      { key: 'static_value', label: 'Static value', type: 'text', optional: true, show_when: { key: 'source', value: 'static' } },
      { key: 'target_key', label: 'Target tag key', type: 'text', default: 'ORIGINALDATE' },
      { key: 'overwrite', label: 'Overwrite', type: 'choice', choices: ['if_empty', 'always'], default: 'if_empty' },
    ],
  },
];

test('ruleGroups and ruleGridCols keep kinds ordered and balanced', () => {
  const groups = ruleGroups(CATALOG);
  assert.deepEqual(
    groups.map((g) => [g.id, g.processors.map((p) => p.id)]),
    [
      ['cleanup', ['strip_album_suffix', 'text_replace']],
      ['tags', ['map_tag']],
    ],
  );
  assert.equal(RULE_KINDS.length, 2);
  assert.equal(ruleGridCols(1), 1);
  assert.equal(ruleGridCols(2), 2);
  assert.equal(ruleGridCols(3), 3);
  assert.equal(ruleGridCols(4), 2);
  assert.equal(ruleGridCols(5), 3);
});

test('defaults, multi-choice toggling, show_when visibility and choice labels', () => {
  const strip = CATALOG[0];
  assert.deepEqual(ruleDefaults(strip), { suffixes: 'single,ep', apply_to: 'both' });
  assert.equal(toggleMultiChoice('single,ep', 'ep', ['single', 'ep']), 'single');
  assert.equal(toggleMultiChoice('single', 'ep', ['single', 'ep']), 'single,ep');
  assert.deepEqual(parseMultiChoice(' ep , single '), ['ep', 'single']);
  assert.equal(ruleChoiceLabel('apply_to', 'both'), 'Tags & paths');
  assert.equal(ruleChoiceLabel('source', 'album_raw'), 'ALBUM (Apple raw)');

  const mapTag = CATALOG[2];
  const staticField = mapTag.fields[1];
  assert.equal(ruleFieldVisible(staticField, { source: 'album_raw' }), false);
  assert.equal(ruleFieldVisible(staticField, { source: 'static' }), true);
  assert.deepEqual(normalizeRuleParams(mapTag, { source: 'static', static_value: 'AM' }), {
    source: 'static',
    static_value: 'AM',
    target_key: 'ORIGINALDATE',
    overwrite: 'if_empty',
  });
});

test('freeRuleID avoids existing and reserved IDs', () => {
  assert.equal(freeRuleID('strip_album_suffix', []), 'strip_album_suffix');
  assert.equal(freeRuleID('strip_album_suffix', [{ id: 'strip_album_suffix' }]), 'strip_album_suffix-2');
  assert.equal(freeRuleID('preview', []), 'preview-2');
  assert.equal(freeRuleID('order', []), 'order-2');
  assert.equal(freeRuleID('catalog', []), 'catalog-2');
});

test('ruleWrite preserves intentional whitespace in text patterns and clears hidden show_when params', () => {
  const tr = CATALOG[1];
  const ok = ruleWrite(
    {
      name: '  Clean Deluxe  ',
      processor: tr,
      params: { field: 'album', apply_to: 'both', match_mode: 'suffix', pattern: ' (Deluxe)', replacement: '' },
    },
    [],
  );
  assert.equal(ok.id, 'text_replace');
  assert.equal(ok.body.name, 'Clean Deluxe');
  assert.equal(ok.body.enabled, true);
  assert.equal(ok.body.params.pattern, ' (Deluxe)');

  const missing = ruleWrite({ name: 'Bad', processor: tr, params: { field: 'album', apply_to: 'both', match_mode: 'suffix', pattern: '' } }, []);
  assert.match(missing.error, /Pattern is required/);

  const mapTag = CATALOG[2];
  const hiddenCleared = ruleWrite(
    {
      editing: 'r1',
      name: 'Save raw',
      processor: mapTag,
      params: { source: 'album_raw', static_value: 'stale', target_key: 'ORIGALBUM', overwrite: 'always' },
    },
    [{ id: 'r1' }],
  );
  assert.equal(hiddenCleared.id, 'r1');
  assert.equal(hiddenCleared.body.enabled, undefined);
  assert.equal(hiddenCleared.body.params.static_value, '');

  const previewDraft = rulePreviewDraft({
    processor: mapTag,
    params: { source: 'album_raw', static_value: 'stale', target_key: 'ORIGALBUM', overwrite: 'if_empty' },
  });
  assert.equal(previewDraft.params.static_value, '');
  assert.equal(previewDraft.enabled, true);
});

test('ruleAffectsAlbumFolder, summaries and optimistic list helpers', () => {
  const stripBoth = { id: 'a', name: 'Strip', enabled: true, processor: 'strip_album_suffix', params: { suffixes: 'single,ep', apply_to: 'both' } };
  const stripTags = { ...stripBoth, id: 'b', params: { suffixes: 'single', apply_to: 'tags' } };
  const stripOff = { ...stripBoth, id: 'c', enabled: false };
  const titleReplace = { id: 'd', enabled: true, processor: 'text_replace', params: { field: 'title', apply_to: 'both', pattern: 'x' } };
  const albumReplace = { id: 'e', enabled: true, processor: 'text_replace', params: { field: 'album', apply_to: 'paths', pattern: 'x' } };

  assert.equal(ruleAffectsAlbumFolder(stripBoth), true);
  assert.equal(ruleAffectsAlbumFolder(stripTags), false);
  assert.equal(ruleAffectsAlbumFolder(stripOff), false);
  assert.equal(ruleAffectsAlbumFolder(titleReplace), false);
  assert.equal(ruleAffectsAlbumFolder(albumReplace), true);

  assert.equal(ruleSummaryLine(stripBoth, CATALOG), 'Strip album suffix · - Single, - EP · Tags & paths');
  assert.equal(
    ruleSummaryLine({ ...stripBoth, name: 'Strip album suffix' }, CATALOG),
    '- Single, - EP · Tags & paths',
  );

  let state = { rules: [] };
  state = withRule(state, stripBoth);
  state = withRule(state, stripTags);
  assert.deepEqual(state.rules.map((r) => r.id), ['a', 'b']);
  state = reorderedRules(state, ['b', 'a']);
  assert.deepEqual(state.rules.map((r) => r.id), ['b', 'a']);
  state = withoutRule(state, 'b');
  assert.deepEqual(state.rules.map((r) => r.id), ['a']);
});

test('multi-action edits preserve separators, promote steps, and explicitly clear removed data', () => {
  const separator = {
    id: 'artist_separator', name: 'Multi-artist separator', stage: 'output',
    fields: [
      { key: 'separator', type: 'text', default: '; ' },
      { key: 'targets', type: 'multi_choice', choices: ['artist', 'album_artist'] },
      { key: 'apply_to', type: 'choice', choices: ['both', 'tags', 'paths'] },
    ],
  };
  const original = {
    id: 'old', name: 'Credits', processor: separator.id, enabled: true,
    params: { separator: ' ; ', targets: 'artist,album_artist', apply_to: 'both' },
  };
  const catalog = [...CATALOG, separator];
  const steps = editRuleSteps(original, catalog);
  const withTags = insertRuleStep(steps, CATALOG[2]);
  const withOutput = insertRuleStep(withTags, CATALOG[0]);
  const draft = {
    name: original.name, editing: original.id, steps: withOutput, match: 'any',
    conditions: [{ field: 'album', op: 'suffix', value: ' - EP' }, { field: 'title', op: 'empty', value: 'stale' }],
  };
  const { body } = ruleWrite(draft, []);
  assert.deepEqual(body.params, original.params);
  assert.deepEqual(body.actions.map((a) => a.processor), ['strip_album_suffix', 'map_tag']);
  assert.equal(body.conditions[0].value, ' - EP');
  assert.equal(body.conditions[1].value, '');
  assert.equal(body.match, 'any');
  assert.deepEqual(rulePreviewDraft(draft), { ...body, id: 'old', enabled: true });
  const reduced = ruleWrite({ ...draft, conditions: [], steps: withOutput.slice(-1) }, []).body;
  assert.equal(reduced.processor, 'map_tag');
  assert.deepEqual(reduced.actions, []);
  assert.deepEqual(reduced.conditions, []);
  assert.equal(steps.length, 1);
  assert.equal(ruleWrite({ ...draft, steps: [] }, []).error, 'Choose an action');
});

test('folder warning follows the album artist target and every enabled step', () => {
  const rule = { enabled: true, processor: 'artist_separator', params: { targets: 'artist', apply_to: 'both' } };
  assert.equal(ruleAffectsAlbumFolder(rule), false);
  const step = { processor: 'artist_separator', params: { targets: 'album_artist', apply_to: 'tags' } };
  assert.equal(ruleAffectsAlbumFolder({ ...rule, actions: [step] }), false);
  step.params.apply_to = 'paths';
  assert.equal(ruleAffectsAlbumFolder({ ...rule, actions: [step] }), true);
  assert.equal(ruleAffectsAlbumFolder({ ...rule, enabled: false, actions: [step] }), false);
});
