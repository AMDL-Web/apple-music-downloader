import test from 'node:test';
import assert from 'node:assert/strict';
import {
  JOB_ACTIONS,
  jobAllows,
  actionPlan,
  actionDone,
  bulkSummary,
  retryNote,
  rowMenu,
} from '../static/js/lib/jobactions.js';

const job = (id, status, title = id) => ({ id, status, title });
const err = (status, code, message = '') => Object.assign(new Error(message), { status, code });

test('each status allows exactly the actions the backend accepts', () => {
  const allowed = (status) => JOB_ACTIONS.filter((a) => jobAllows(job('j', status), a));
  assert.deepEqual(allowed('queued'), ['cancel']);
  assert.deepEqual(allowed('running'), ['cancel']);
  assert.deepEqual(allowed('failed'), ['retry', 'delete']);
  assert.deepEqual(allowed('cancelled'), ['retry', 'delete'], 'a cancelled job can be retried like a failed one');
  assert.deepEqual(allowed('completed'), ['delete']);
  assert.deepEqual(allowed('mystery'), []);
  assert.equal(jobAllows(null, 'delete'), false);
  assert.equal(jobAllows(job('j', 'failed'), 'archive'), false);
});

test('actionPlan splits a selection by action, keeping order', () => {
  const list = [job('a', 'failed'), job('b', 'running'), job('c', 'completed'), job('d', 'failed'), job('e', 'queued'), job('f', 'cancelled')];
  const plan = actionPlan(list);
  assert.deepEqual(plan.retry.map((j) => j.id), ['a', 'd', 'f']);
  assert.deepEqual(plan.cancel.map((j) => j.id), ['b', 'e']);
  assert.deepEqual(plan.delete.map((j) => j.id), ['a', 'c', 'd', 'f']);
  assert.deepEqual(actionPlan([]), { retry: [], cancel: [], delete: [] });
});

test('a job already gone counts as deleted, not as cancelled or retried', () => {
  assert.equal(actionDone('delete', err(404, 'job_not_found')), true);
  assert.equal(actionDone('delete', err(409, 'job_active')), false);
  assert.equal(actionDone('cancel', err(404, 'job_not_found')), false);
  assert.equal(actionDone('delete', undefined), false);
});

const ok = (item) => ({ item, ok: true, value: null });
const bad = (item, e) => ({ item, ok: false, error: e });
const title = (j) => j.title;

test('bulkSummary classifies roles, counts already-deleted jobs, and caps grouped failure titles at three', () => {
  assert.equal(bulkSummary('delete', [ok(job('a', 'completed')), ok(job('b', 'failed'))], title).role, 'success');
  assert.equal(bulkSummary('cancel', [], title).role, 'neutral');

  assert.ok(retryNote({ status: 'already_downloaded' }));
  assert.ok(retryNote({ status: 'waiting' }));
  assert.equal(retryNote({ status: 'queued', job: { id: 'b' } }), '');

  const deleted = bulkSummary('delete', [ok(job('a', 'completed')), bad(job('b', 'completed'), err(404, 'job_not_found'))], title);
  assert.equal(deleted.role, 'success');
  assert.match(deleted.message, /\b2\b/);

  const active = err(409, 'job_active');
  const outcomes = [
    ok(job('a', 'completed')),
    bad(job('b', 'completed', 'IGOR'), active),
    bad(job('c', 'completed', 'folklore'), active),
    bad(job('d', 'completed', 'Blonde'), active),
    bad(job('e', 'completed', 'GUTS'), active),
    bad(job('f', 'completed', 'Currents'), err(500, 'store_error', 'delete job: disk I/O error')),
  ];
  const mixed = bulkSummary('delete', outcomes, title);
  assert.equal(mixed.role, 'danger');
  assert.match(mixed.message, /IGOR, folklore, Blonde and 1 more/);
  assert.doesNotMatch(mixed.message, /GUTS/);
  assert.match(mixed.message, /Currents/);

  assert.equal(bulkSummary('retry', [bad(job('a', 'failed', 'IGOR'), err(409, 'duplicate_active'))], title).role, 'danger');
});

test('a row menu offers what the status of its job allows, as in the desktop app', () => {
  const ids = (status, input = 'https://music.apple.com/us/album/x/1') =>
    rowMenu({ id: 'j', status, input }).map((it) => (it.separator ? '-' : it.id));
  assert.deepEqual(ids('queued'), ['details', 'top', 'bottom', 'cancel', '-', 'copy']);
  assert.deepEqual(ids('running'), ['details', 'cancel', '-', 'copy'], 'a job under way can only be cancelled');
  assert.deepEqual(ids('completed'), ['details', 'again', '-', 'copy', '-', 'delete'], 'a finished download can be downloaded again');
  assert.deepEqual(ids('failed'), ['details', 'retry', '-', 'copy', '-', 'delete']);
  assert.deepEqual(ids('cancelled'), ['details', 'retry', '-', 'copy', '-', 'delete']);
  assert.deepEqual(ids('completed', ''), ['details', '-', 'delete'], 'no link, nothing to copy or submit again');
  const gone = rowMenu({ id: 'j', status: 'failed', input: 'x', error: 'Apple Music has no album 1 in storefront cn (404)' });
  assert.deepEqual(gone.map((it) => (it.separator ? '-' : it.id)), ['details', '-', 'copy', '-', 'delete'], 'a link Apple has nothing at gets no Retry');
});

test("a record's run opens its record and pauses it instead of cancelling", () => {
  const run = (status) => rowMenu({ id: 'j', status, input: 'x', resource: { kind: 'album', id: '1' } }).map((it) => (it.separator ? '-' : it.id));
  assert.deepEqual(run('running'), ['details', 'record', 'pause', '-', 'copy']);
  assert.deepEqual(run('completed'), ['details', 'record', 'again', '-', 'copy', '-', 'delete']);
});

test('a queued row offers only the moves that move it', () => {
  const ids = (place) => rowMenu({ id: 'j', status: 'queued', input: 'x' }, place).map((it) => (it.separator ? '-' : it.id));
  assert.deepEqual(ids({ first: true, last: false }), ['details', 'bottom', 'cancel', '-', 'copy']);
  assert.deepEqual(ids({ first: false, last: true }), ['details', 'top', 'cancel', '-', 'copy']);
  assert.deepEqual(ids({ first: true, last: true }), ['details', 'cancel', '-', 'copy'], 'alone in the queue');
});
