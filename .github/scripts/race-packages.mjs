#!/usr/bin/env node
// Partitions a newline-separated list of Go packages (or top-level Go test
// names with `--tests`) read from stdin into balanced, deterministic,
// non-overlapping shards for parallel `go test -race` runs in CI and Release.
//
// Usage:
//   go list ./... | grep -Ev "$RACE_SKIP" | node .github/scripts/race-packages.mjs 1/2
//   go test -list '^Test' amdl/internal/api | grep '^Test' | node .github/scripts/race-packages.mjs --tests 1/2
import { fileURLToPath } from 'node:url';

// Relative scheduling costs for four-vCPU race jobs. Package times overlap:
// in run 52406156623 db alone took 122s of a 125s test step. Give it enough
// headroom to run without cloudupload and media/integration competing for CPU.
// Check the slowest shard's elapsed time when tuning. Unlisted packages weigh 1.
export const PACKAGE_WEIGHTS = {
  'amdl/internal/db': 225,
  'amdl/internal/jobs': 105,
  'amdl/internal/api': 70,
  'amdl/internal/server': 68,
  'amdl/apps/desktop/internal/store': 55,
  'amdl/internal/media': 35,
  'amdl/internal/cloudupload': 32,
  'amdl/internal/media/integration': 32,
  'amdl/apps/desktop/internal/artwork': 30,
  'amdl/apps/amdl': 30,
  'amdl/internal/local': 29,
  'amdl/apps/desktop': 16,
  'amdl/tools/upgradecheck': 16,
  'amdl/internal/upgrade': 13,
  'amdl/internal/ext4': 10,
  'amdl/internal/applelibrary': 9,
  'amdl/apps/desktop/internal/listening': 8,
  'amdl/internal/capability': 7,
  'amdl/apps/desktop/web/build': 7,
  'amdl/apps/desktop/internal/app': 6,
  'amdl/internal/drm': 6,
  'amdl/apps/console': 5,
  'amdl/internal/config': 4,
  'amdl/internal/outputrule': 4,
  'amdl/apps/amdl/internal/cli': 4,
  'amdl/internal/accounts': 3,
  'amdl/internal/demo': 3,
  'amdl/apps/amdl/internal/mcpserver': 3,
  'amdl/internal/wrapper': 3,
  'amdl/internal/hooks': 2,
};

// Relative race-detector weights for the slowest top-level tests in
// amdl/internal/api so the two heaviest tests land on opposite shards.
// Any unlisted test gets DEFAULT_TEST_WEIGHT.
export const API_TEST_WEIGHTS = {
  TestRecordActionsKeepSurfacesConsistent: 82,
  TestStuckAndUnseenStatesClear: 38,
  TestEventsReplaysTerminalBacklogAcrossDatabasePages: 16,
  TestMoveDownloadReordersTheQueue: 13,
  TestRunOfMissingRecordAfterMigration: 11,
  TestDownloadsFeedReplaysMilestonesAcrossDatabasePages: 10,
  TestLibrarySummaryResumeAndDownload: 9,
  TestLibraryRoutesServeRecords: 8,
  TestClearQueueAndClearDownloadsEndpoints: 8,
  TestRestartSystem: 7,
  TestGetDownloadReportsHookStates: 6,
  TestDownloadResponsesCarryDisplayMetadata: 6,
  TestMoveDownloadPushesTheNewOrder: 6,
  TestJobStreamCursorPrecedence: 6,
  TestSystemInfo: 6,
};

const DEFAULT_WEIGHT = 1;
const DEFAULT_TEST_WEIGHT = 2;

export function parseShardSpec(spec) {
  const m = /^(\d+)\/(\d+)$/.exec(String(spec || '').trim());
  if (!m) {
    throw new Error(`invalid shard spec "${spec}" (want "<index>/<total>", e.g. "1/2")`);
  }
  const index = Number(m[1]);
  const total = Number(m[2]);
  if (!Number.isInteger(index) || !Number.isInteger(total) || total < 1 || index < 1 || index > total) {
    throw new Error(`shard spec "${spec}" out of range (1 <= index <= total)`);
  }
  return { index, total };
}

function lptPartition(items, total, weights, defaultWeight) {
  const unique = Array.from(new Set(items.map((p) => p.trim()).filter(Boolean)));
  const weighted = unique.map((item) => ({
    item,
    weight: weights[item] ?? defaultWeight,
  }));
  weighted.sort((a, b) => (b.weight - a.weight) || (a.item < b.item ? -1 : a.item > b.item ? 1 : 0));

  const shards = Array.from({ length: total }, () => ({ load: 0, items: [] }));
  for (const entry of weighted) {
    let best = 0;
    for (let i = 1; i < shards.length; i++) {
      if (shards[i].load < shards[best].load) best = i;
    }
    shards[best].items.push(entry.item);
    shards[best].load += entry.weight;
  }

  // Preserve deterministic heaviest-first (LPT) order within each shard so
  // `go test -race` launches slow packages (db, jobs, api) immediately at t=0
  // instead of waiting until alphabetically earlier `apps/*` packages finish.
  return shards.map((s) => s.items);
}

// partition returns `total` deterministic, disjoint arrays whose union is the
// deduplicated set of input packages, balanced by longest-processing-time-first
// (LPT) scheduling with heaviest items emitted first in each shard.
export function partition(packages, total) {
  return lptPartition(packages, total, PACKAGE_WEIGHTS, DEFAULT_WEIGHT);
}

export function selectShard(packages, spec) {
  const { index, total } = parseShardSpec(spec);
  return partition(packages, total)[index - 1];
}

// partitionTests balances top-level Go test names (`Test*`) across `total`
// deterministic, disjoint shards.
export function partitionTests(testNames, total) {
  const topLevel = testNames
    .map((t) => t.trim())
    .filter((t) => /^Test[A-Za-z0-9_]*$/.test(t));
  return lptPartition(topLevel, total, API_TEST_WEIGHTS, DEFAULT_TEST_WEIGHT);
}

function escapeRegex(s) {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

// selectTestRegex returns an anchored Go `-run` pattern `^(TestA|TestB|...)$`
// for the requested shard. Go splits `-run` by `/` so anchoring matches each
// selected top-level test and all its subtests without prefix collisions.
export function selectTestRegex(testNames, spec) {
  const { index, total } = parseShardSpec(spec);
  const selected = partitionTests(testNames, total)[index - 1];
  if (selected.length === 0) return '';
  return `^(${selected.map(escapeRegex).join('|')})$`;
}

if (process.argv[1] && process.argv[1] === fileURLToPath(import.meta.url)) {
  const args = process.argv.slice(2);
  let testsMode = false;
  if (args[0] === '--tests') {
    testsMode = true;
    args.shift();
  }
  const spec = args[0];
  let shardSpec;
  try {
    shardSpec = parseShardSpec(spec);
  } catch (err) {
    console.error(err.message);
    process.exit(2);
  }

  let input = '';
  for await (const chunk of process.stdin) input += chunk;
  const lines = input.split('\n');
  const normalizedSpec = `${shardSpec.index}/${shardSpec.total}`;

  if (testsMode) {
    const regex = selectTestRegex(lines, normalizedSpec);
    if (!regex) {
      console.error(`race-packages: test shard ${spec} selected no tests`);
      process.exit(1);
    }
    process.stdout.write(regex + '\n');
  } else {
    const pkgs = selectShard(lines, normalizedSpec);
    if (pkgs.length === 0) {
      console.error(`race-packages: shard ${spec} selected no packages`);
      process.exit(1);
    }
    process.stdout.write(pkgs.join('\n') + '\n');
  }
}
