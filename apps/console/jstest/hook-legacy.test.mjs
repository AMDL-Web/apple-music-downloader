import test from 'node:test';
import assert from 'node:assert/strict';
import { HOOK_TYPES, toggleType, typesLabel } from '../static/js/lib/hook-presets.js';

test('only All or explicit removal clears legacy hook filters', () => {
  let types = ['artist', 'song'];
  for (const { id } of HOOK_TYPES) types = toggleType(types, id);
  assert.match(typesLabel(types), /legacy/i);
  types = toggleType(types, 'artist');
  assert.ok(!types.includes('artist') && types.includes('song'));
  assert.deepEqual(toggleType(types, 'artist'), types);
  assert.deepEqual(toggleType(types, 'all'), []);
});
