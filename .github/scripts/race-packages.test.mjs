import assert from 'node:assert/strict';
import test from 'node:test';

import {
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

test('two-way split places the two heaviest packages on opposite shards', () => {
  const s1 = selectShard(SAMPLE_PKGS, '1/2');
  const s2 = selectShard(SAMPLE_PKGS, '2/2');
  assert.ok(s1.includes('amdl/internal/api'));
  assert.ok(s2.includes('amdl/internal/db'));
  assert.equal(s1.includes('amdl/internal/db'), false);
  assert.equal(s2.includes('amdl/internal/api'), false);

  const otherPkgs = SAMPLE_PKGS.filter((pkg) => pkg !== 'amdl/internal/api');
  const o1 = selectShard(otherPkgs, '1/2');
  const o2 = selectShard(otherPkgs, '2/2');
  assert.ok(o1.includes('amdl/internal/db'));
  assert.ok(o2.includes('amdl/apps/desktop/internal/store'));
  assert.equal(o1.includes('amdl/apps/desktop/internal/store'), false);
  assert.equal(o2.includes('amdl/internal/db'), false);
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
