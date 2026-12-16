import test from 'node:test';
import assert from 'node:assert/strict';
import {
  checkDifferences,
  checkSummary,
  fieldAvailable,
  freeRuleID,
  insertRuleStep,
  reorderedRules,
  ruleAffectsAlbumFolder,
  ruleGridCols,
  orderRuleSteps,
  ruleJSON,
  ruleSummaryLine,
  ruleWrite,
  toggleMultiChoice,
  visualDocument,
  visualDraft,
  withoutRule,
  withRule,
} from '../static/js/lib/rule-presets.js';

const separator = {
  id: 'join', name: 'Join list', kind: 'cleanup', stage: 'target',
  fields: [
    { key: 'separator', type: 'text', default: '; ' },
    { key: 'targets', type: 'multi_choice', choices: ['artist', 'album_artist'] },
    { key: 'apply_to', type: 'choice', choices: ['both', 'tags', 'paths'] },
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
const catalog = [separator, write, replace];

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
      { processor: 'join', params: { separator: ' ; ', targets: 'artist,album_artist', apply_to: 'both' } },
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
