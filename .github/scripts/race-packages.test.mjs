import assert from 'node:assert/strict';
import test from 'node:test';

import {
  PACKAGE_WEIGHTS,
  parseShardSpec,
  partition,
  partitionTests,
  selectShard,
  selectTestRegex,
} from './race-packages.mjs';

const SAMPLE_PKGS = [
  'amdl/apps/amdl',
  'amdl/apps/amdl/internal/cli',
  'amdl/apps/console',
  'amdl/apps/desktop',
  'amdl/apps/desktop/internal/app',
  'amdl/apps/desktop/internal/artwork',
  'amdl/apps/desktop/internal/store',
  'amdl/apps/desktop/internal/widgets',
  'amdl/internal/accounts',
  'amdl/internal/api',
  'amdl/internal/applelibrary',
  'amdl/internal/config',
  'amdl/internal/db',
  'amdl/internal/ext4',
  'amdl/internal/jobs',
  'amdl/internal/media',
  'amdl/internal/media/integration',
  'amdl/internal/server',
  'amdl/tools/repocheck',
];

const SAMPLE_API_TESTS = [
  'TestRecordActionsKeepSurfacesConsistent',
  'TestUpdateConfigRejectsBadInput',
  'TestCatalogRoutesRefuseBadParameters',
  'TestStuckAndUnseenStatesClear',
  'TestJSONEndpointsRejectTrailingValues',
  'TestCatalogRoutesMapUpstreamFailures',
  'TestWrapperLogin',
  'TestWrapperLoginResponses',
  'TestRestartSystem',
  'TestHooksListingHidesSecrets',
];

test('partition covers every package once with zero overlap and zero gaps', () => {
  for (const total of [1, 2, 3]) {
    const shards = partition(SAMPLE_PKGS, total);
    assert.equal(shards.length, total);
    const seen = new Set();
    for (const shard of shards) {
      for (const pkg of shard) {
        assert.equal(seen.has(pkg), false, `duplicate package ${pkg}`);
        seen.add(pkg);
      }
    }
    assert.deepEqual(Array.from(seen).sort(), [...SAMPLE_PKGS].sort());
  }
});

test('multi-way split spreads the longest packages without pinning shard numbers', () => {
  const first = selectShard(SAMPLE_PKGS, '1/2');
  assert.notEqual(first.includes('amdl/internal/db'), first.includes('amdl/internal/jobs'));
  // 3-way split across all packages places db, jobs, and api first on three distinct shards
  // so `go test` starts the longest package on each shard immediately at t=0.
  const all3 = partition(SAMPLE_PKGS, 3);
  const allOwners = ['amdl/internal/db', 'amdl/internal/jobs', 'amdl/internal/api']
    .map((pkg) => all3.findIndex((shard) => shard[0] === pkg));
  assert.equal(new Set(allOwners).size, 3, `expected top 3 packages first on 3 distinct shards, got ${allOwners}`);
  assert.ok(allOwners.every((idx) => idx >= 0), `expected top 3 packages at index 0 of their shards, got ${allOwners}`);
  const otherPkgs = SAMPLE_PKGS.filter((pkg) => pkg !== 'amdl/internal/api');
  const other2 = selectShard(otherPkgs, '1/2');
  assert.notEqual(other2.includes('amdl/internal/db'), other2.includes('amdl/internal/jobs'));
  // 3-way split places the three heaviest non-api packages first on three distinct shards.
  const other3 = partition(otherPkgs, 3);
  const owners = ['amdl/internal/db', 'amdl/internal/jobs', 'amdl/internal/server']
    .map((pkg) => other3.findIndex((shard) => shard[0] === pkg));
  assert.equal(new Set(owners).size, 3, `expected top 3 non-api packages first on 3 distinct shards, got ${owners}`);
  assert.ok(owners.every((idx) => idx >= 0), `expected top 3 non-api packages at index 0 of their shards, got ${owners}`);
});

test('three-way CI spreads the DB, cloud upload and media integration workloads', () => {
  // Use the full weighted set: the smaller fixture above omits packages that
  // determine where the next wave of CPU-heavy suites lands.
  const heavy = new Set(['amdl/internal/db', 'amdl/internal/cloudupload', 'amdl/internal/media/integration']);
  for (const shard of partition(Object.keys(PACKAGE_WEIGHTS), 3)) {
    const suites = shard.filter(pkg => heavy.has(pkg));
    assert.equal(suites.length, 1, `expected one heavy suite, got ${suites.join(', ')}`);
  }
});

test('partition is deterministic regardless of input order and deduplicates blanks', () => {
  const reversed = [...SAMPLE_PKGS].reverse();
  assert.deepEqual(
    partition(['', ...SAMPLE_PKGS, 'amdl/internal/api', '  '], 2),
    partition(reversed, 2),
  );
});

test('partitionTests covers every top-level test once and ignores non-test lines', () => {
  const noisy = ['ok  \tamdl/internal/api\t0.01s', '', ...SAMPLE_API_TESTS, 'BenchmarkFoo', 'ExampleBar'];
  const shards = partitionTests(noisy, 2);
  assert.equal(shards.length, 2);
  const combined = [...shards[0], ...shards[1]];
  assert.equal(new Set(combined).size, SAMPLE_API_TESTS.length);
  assert.deepEqual(combined.sort(), [...SAMPLE_API_TESTS].sort());
  // The two heaviest tests land on opposite shards.
  const s0HasTop = shards[0].includes('TestRecordActionsKeepSurfacesConsistent');
  const s0HasSecond = shards[0].includes('TestStuckAndUnseenStatesClear');
  assert.notEqual(s0HasTop, s0HasSecond);
});

test('selectTestRegex anchors test names so prefix-similar tests do not collide', () => {
  const r1 = new RegExp(selectTestRegex(SAMPLE_API_TESTS, '1/2'));
  const r2 = new RegExp(selectTestRegex(SAMPLE_API_TESTS, '2/2'));
  for (const name of SAMPLE_API_TESTS) {
    const m1 = r1.test(name);
    const m2 = r2.test(name);
    assert.notEqual(m1, m2, `test ${name} matched shard1=${m1} shard2=${m2}`);
  }
});

test('parseShardSpec validates index/total format and bounds', () => {
  assert.deepEqual(parseShardSpec('1/2'), { index: 1, total: 2 });
  assert.deepEqual(parseShardSpec('2/2'), { index: 2, total: 2 });
  for (const bad of ['', '0/2', '3/2', '1/0', '1', 'a/b', '1/2/3']) {
    assert.throws(() => parseShardSpec(bad), /shard spec/i, bad);
  }
});
