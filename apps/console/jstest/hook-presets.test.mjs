import test from 'node:test';
import assert from 'node:assert/strict';

import { hookWrite, presetGridCols, toggleEvent } from '../static/js/lib/hook-presets.js';

test('toggleEvent keeps system events and unknown events independent of job_queued', () => {
  let evs = ['job_finished', 'account_auth_failed', 'future_event'];
  evs = toggleEvent(evs, 'job_queued');
  assert.deepEqual(evs, ['job_queued', 'account_auth_failed', 'future_event']);

  evs = toggleEvent(evs, 'job_failed');
  assert.deepEqual(evs, ['job_failed', 'account_auth_failed', 'future_event']);

  evs = toggleEvent(evs, 'disk_check_issues');
  assert.deepEqual(evs, ['job_failed', 'account_auth_failed', 'disk_check_issues', 'future_event']);
});

test('hookWrite preserves unknown events and sends skip_empty and library debounce_seconds', () => {
  const res = hookWrite(
    {
      editing: 'plex',
      isLibrary: true,
      events: ['job_finished', 'future_event'],
      types: [],
      skipEmpty: true,
      debounce: '20',
    },
    [{ name: 'plex' }],
  );
  assert.equal(res.error, undefined);
  assert.deepEqual(res.body, {
    events: ['job_finished', 'future_event'],
    job_types: [],
    skip_empty: true,
    debounce_seconds: 20,
  });

  const bad = hookWrite(
    {
      editing: 'plex',
      isLibrary: true,
      events: ['job_finished'],
      types: [],
      skipEmpty: false,
      debounce: '121',
    },
    [{ name: 'plex' }],
  );
  assert.match(bad.error, /0–120/);
  assert.equal(presetGridCols(6), 3);
});
