import test from 'node:test';
import assert from 'node:assert/strict';
import { groupByDisk, storageAdvice, formatStorageProbeMetrics } from '../static/js/lib/storage.js';

test('groupByDisk prefers volume_id over free_bytes heuristic', () => {
  const sameVolDifferentFree = [
    { name: 'downloads_dir', path: '/data/dl', free_bytes: 1000, total_bytes: 5000, volume_id: 'mnt:58' },
    { name: 'temp_dir', path: '/data/tmp', free_bytes: 999, total_bytes: 5000, volume_id: 'mnt:58' },
  ];
  assert.equal(groupByDisk(sameVolDifferentFree).length, 1);

  const diffVolSameBytes = [
    { name: 'downloads_dir', path: '/dl', free_bytes: 1000, total_bytes: 5000, volume_id: 'mnt:1' },
    { name: 'temp_dir', path: '/tmp', free_bytes: 1000, total_bytes: 5000, volume_id: 'mnt:2' },
  ];
  assert.equal(groupByDisk(diffVolSameBytes).length, 2);

  // Older backends without volume_id still fall back to total:free.
  const legacy = [
    { name: 'downloads_dir', path: '/a', free_bytes: 1000, total_bytes: 5000 },
    { name: 'temp_dir', path: '/b', free_bytes: 1000, total_bytes: 5000 },
  ];
  assert.equal(groupByDisk(legacy).length, 1);
});

test('storageAdvice classifies all cross-volume recommendations cleanly', () => {
  const baseSys = (rel, dlExtra = {}) => ({
    storage: [
      { name: 'downloads_dir', path: '/mnt/music/dl', free_bytes: 500e9, total_bytes: 1000e9, volume_id: 'mnt:2', ...dlExtra },
      { name: 'temp_dir', path: '/tmp/amdl', free_bytes: 10e9, total_bytes: 16e9, volume_id: 'mnt:1' },
    ],
    storage_relation: rel,
  });

  assert.equal(storageAdvice(baseSys({ recommendation: 'same_volume', same_volume: true })), null);

  const sameDisk = storageAdvice(
    baseSys({
      recommendation: 'move_temp_same_disk',
      same_volume: false,
      same_physical_disk: true,
      suggested_temp_dir: '/mnt/music/amdl-tmp',
    }),
  );
  assert.equal(sameDisk.role, 'warning');
  assert.equal(sameDisk.canMove, true);
  assert.equal(sameDisk.canProbe, false);
  assert.equal(sameDisk.suggestedTempDir, '/mnt/music/amdl-tmp');

  const netKeep = storageAdvice(
    baseSys({ recommendation: 'keep_fast_temp', same_volume: false, same_physical_disk: false }, { is_network: true }),
  );
  assert.equal(netKeep.role, 'neutral');
  assert.equal(netKeep.canMove, false);
  assert.equal(netKeep.canProbe, false);

  const untested = storageAdvice(
    baseSys({
      recommendation: 'cross_volume_untested',
      same_volume: false,
      same_physical_disk: false,
      suggested_temp_dir: '/mnt/music/amdl-tmp',
    }),
  );
  assert.equal(untested.canProbe, true);
  assert.equal(untested.canMove, true);

  // Live probe overrides untested recommendation when path + volume match,
  // while suggested_temp_dir always comes from the fresh /system relation.
  const liveProbe = {
    same_volume: false,
    same_physical_disk: false,
    recommendation: 'move_temp_to_downloads',
    suggested_temp_dir: '/mnt/music/stale-tmp',
    downloads: { path: '/mnt/music/dl', volume_id: 'mnt:2', write_mbps: 1200, read_mbps: 1800 },
    temp: { path: '/tmp/amdl', volume_id: 'mnt:1', write_mbps: 1500, read_mbps: 2100 },
  };
  const probed = storageAdvice(
    baseSys({
      recommendation: 'cross_volume_untested',
      same_volume: false,
      same_physical_disk: false,
      suggested_temp_dir: '/mnt/music/amdl-tmp',
    }),
    liveProbe,
  );
  assert.equal(probed.role, 'warning');
  assert.equal(probed.canMove, true);
  assert.equal(probed.suggestedTempDir, '/mnt/music/amdl-tmp');
  assert.match(probed.metrics, /Temp 1500 MB\/s write/);
  assert.match(formatStorageProbeMetrics(liveProbe), /Downloads 1200 MB\/s write/);

  // When fresh /system clears suggested_temp_dir (unusable), stale probe cannot re-enable move.
  const clearedTarget = storageAdvice(
    baseSys({
      recommendation: 'cross_volume_untested',
      same_volume: false,
      same_physical_disk: false,
      suggested_temp_dir: '',
    }),
    liveProbe,
  );
  assert.equal(clearedTarget.canMove, false);
  assert.equal(clearedTarget.suggestedTempDir, '');

  // Remounted volume at same path ignores stale client liveProbe.
  const remounted = storageAdvice(
    baseSys({ recommendation: 'keep_fast_temp', same_volume: false, same_physical_disk: false }, { volume_id: 'mnt:99', is_network: true }),
    liveProbe,
  );
  assert.equal(remounted.recommendation, 'keep_fast_temp');
  assert.equal(remounted.canMove, false);
  assert.equal(remounted.metrics, '');
});
