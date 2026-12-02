import assert from 'node:assert/strict';
import test from 'node:test';

import { parseShardSpec, partition, selectShard } from './race-packages.mjs';

const SAMPLE_PKGS = [
  'amdl/apps/amdl',
  'amdl/apps/amdl/internal/cli',
  'amdl/apps/console',
  'amdl/apps/desktop/internal/app',
  'amdl/apps/desktop/internal/artwork',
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
  'amdl/internal/wrapperhost',
  'amdl/tools/repocheck',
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

test('two-way split places internal/api and internal/jobs on opposite shards', () => {
  const s1 = selectShard(SAMPLE_PKGS, '1/2');
  const s2 = selectShard(SAMPLE_PKGS, '2/2');
  assert.ok(s1.includes('amdl/internal/api'));
  assert.ok(s2.includes('amdl/internal/jobs'));
  assert.equal(s1.includes('amdl/internal/jobs'), false);
  assert.equal(s2.includes('amdl/internal/api'), false);
});

test('partition is deterministic regardless of input order and deduplicates blanks', () => {
  const reversed = [...SAMPLE_PKGS].reverse();
  assert.deepEqual(
    partition(['', ...SAMPLE_PKGS, 'amdl/internal/api', '  '], 2),
    partition(reversed, 2),
  );
});

test('parseShardSpec validates index/total format and bounds', () => {
  assert.deepEqual(parseShardSpec('1/2'), { index: 1, total: 2 });
  assert.deepEqual(parseShardSpec('2/2'), { index: 2, total: 2 });
  for (const bad of ['', '0/2', '3/2', '1/0', '1', 'a/b', '1/2/3']) {
    assert.throws(() => parseShardSpec(bad), /shard spec/i, bad);
  }
});
