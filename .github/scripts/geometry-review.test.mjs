import assert from 'node:assert/strict';
import test from 'node:test';
import { changes, review } from './geometry-review.mjs';

const context = { number: 42, head: 'a'.repeat(40), base: 'b'.repeat(40) };
const run = { id: 77, head_sha: context.head, head_repository: { id: 18 }, head_branch: 'feature', pull_requests: [] };
const pr = { state: 'open', base: { ref: 'main' }, head: { sha: context.head, repo: { id: 18 }, ref: 'feature' } };
const hint = { Rule: 'nested-insets', DeltaDIP: 1, Detail: '"Download 1 album": top 8, right 9', Scenes: ['home', 'hover'] };
function audit(...Groups) {
  return { Scale: 2, Locale: 'en', Themes: ['dark'], Frames: ['home', 'hover'], Groups,
    Findings: Groups.flatMap(g => g.Scenes).length };
}

test('compare each scene against the same control with a one-pixel allowance', () => {
  const current = audit(hint, { ...hint, Rule: 'caption-axis' });
  assert.deepEqual(changes(current, audit(hint)), []);
  assert.deepEqual(changes(current, audit({ ...hint, DeltaDIP: 0.5, Detail: '"Download 1 album": top 7' })), []);
  assert.equal(changes(current, audit({ ...hint, DeltaDIP: 0.49 })).length, 1);
  assert.equal(changes(current, audit({ ...hint, Detail: '"Clear"' })).length, 1);
  assert.deepEqual(changes(current, audit({ ...hint, Scenes: ['hover'] }))[0].Scenes, ['home']);
  assert.equal(changes(audit(hint, hint), audit(hint)).length, 1);
  assert.deepEqual(changes(audit({ ...hint, Rule: 'caption-axis' })), []);
});

test('missing comparisons and malformed reports cannot signal resolution', () => {
  assert.throws(() => changes(audit(hint)));
  assert.throws(() => changes(audit(hint), { ...audit(), Frames: [] }));
  assert.throws(() => changes({ ...audit(), Findings: 1 }));
  assert.throws(() => changes(audit({ ...hint, Scenes: ['@someone'] }), audit()));
});

function fixture() {
  const comments = [], writes = [];
  const fetchImpl = async (url, opts) => {
    if (opts.method === 'GET') {
      assert.equal(opts.headers.Authorization ?? opts.headers.authorization, 'Bearer read');
      if (url.endsWith('/pulls/42')) return Response.json(pr);
      assert.match(url, /issues\/42\/comments\?/);
      return Response.json(comments);
    }
    assert.equal(opts.headers.Authorization ?? opts.headers.authorization, 'Bearer app');
    writes.push([opts.method, url]);
    const comment = { id: 30, user: { login: 'lyjw131[bot]' }, ...JSON.parse(opts.body) };
    comments[0] = comment;
    return Response.json(comment);
  };
  const send = (args = {}) => review({ run, context, report: audit(hint), base: audit(),
    token: 'read', bot: 'app', fetchImpl, ...args });
  return { send, writes, comments };
}

test('fork PR gets one bot comment, updated in place and cleared only after a clean audit', async () => {
  const { send, writes, comments } = fixture();
  assert.equal(await send({ report: audit() }), 'clean');
  assert.equal(await send({ bot: null }), 'prepare');
  assert.equal(writes.length, 0);
  assert.equal(await send(), 'created');
  assert.match(comments[0].body, /Download 1 album.*1.00 DIP/);
  assert.match(comments[0].body, /actions\/runs\/77#artifacts/);
  assert.equal(await send(), 'unchanged');
  assert.equal(await send({ report: audit({ ...hint, Detail: '@everyone `[link](https://bad) | <img>\n' }) }), 'updated');
  assert.doesNotMatch(comments[0].body, /@everyone|\[link\]|<img>/);
  assert.equal(await send({ report: audit() }), 'updated');
  assert.match(comments[0].body, /No new or larger/);
  assert.deepEqual(writes.map(([method, url]) => [method, url.split('/issues/')[1]]),
    [['POST', '42/comments'], ['PATCH', 'comments/30'], ['PATCH', 'comments/30']]);
});

test('only edit this bot’s comment and ignore superseded or unrelated PRs', async () => {
  const { send, writes, comments } = fixture();
  await send();
  comments[0].user.login = 'someone-else';
  assert.equal(await send(), 'created');
  assert.equal(await send({ run: { ...run, head_branch: 'other' } }), 'stale');
  assert.equal(await send({ run: { ...run, head_repository: { id: 99 } } }), 'stale');
  await assert.rejects(send({ run: { ...run, pull_requests: [{ number: 99 }] } }));
  await assert.rejects(send({ context: { ...context, head: context.base } }));
  assert.equal(writes.length, 2);
});
