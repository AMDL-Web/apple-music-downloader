#!/usr/bin/env node
// Partitions a newline-separated list of Go packages (or top-level Go test
// names with `--tests`) read from stdin into balanced, deterministic,
// non-overlapping shards for parallel `go test -race` runs in CI and Release.
//
// Usage:
//   go list ./... | grep -Ev "$RACE_SKIP" | node .github/scripts/race-packages.mjs 1/2
//   go test -list '^Test' amdl/internal/api | grep '^Test' | node .github/scripts/race-packages.mjs --tests 1/2
import { fileURLToPath } from 'node:url';

// Relative race-detector weights measured on ubuntu-latest so the slowest
// packages land on opposite shards without hardcoding a closed package list.
// Any package not listed gets DEFAULT_WEIGHT and distributes evenly.
export const PACKAGE_WEIGHTS = {
  'amdl/internal/api': 165,
  'amdl/internal/jobs': 100,
  'amdl/internal/db': 45,
  'amdl/apps/desktop/internal/artwork': 44,
  'amdl/internal/ext4': 30,
  'amdl/internal/media/integration': 30,
  'amdl/internal/applelibrary': 28,
  'amdl/internal/wrapperhost': 25,
  'amdl/apps/amdl': 22,
  'amdl/tools/repocheck': 18,
  'amdl/apps/desktop/internal/widgets': 16,
  'amdl/internal/media': 12,
};

// Relative race-detector weights for the slowest top-level tests in
// amdl/internal/api (which runs sequentially on one core and otherwise
// dominates CI wall time). Any unlisted test gets DEFAULT_TEST_WEIGHT.
export const API_TEST_WEIGHTS = {
  TestRecordActionsKeepSurfacesConsistent: 84,
  TestUpdateConfigRejectsBadInput: 57,
  TestCatalogRoutesRefuseBadParameters: 41,
  TestStuckAndUnseenStatesClear: 36,
  TestJSONEndpointsRejectTrailingValues: 26,
  TestCatalogRoutesMapUpstreamFailures: 26,
  TestWrapperLoginResponses: 18,
  TestWrapperTwoStepResponses: 13,
  TestJSONEndpointsRejectOversizedBodies: 13,
  TestWrapperLogoutResponses: 9,
  TestCreateDownloadPassesAnArtistsInclude: 9,
  TestWrapperLoginValidatesRequiredFields: 9,
  TestQualityEndpointErrors: 7,
  TestLookupStationAndArtist: 7,
  TestAlbumCarriesItsAnimatedCoverWhenItCanBeRead: 7,
};

const DEFAULT_WEIGHT = 2;
const DEFAULT_TEST_WEIGHT = 4;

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

  return shards.map((s) => s.items.sort());
}

// partition returns `total` deterministic, disjoint arrays whose union is the
// deduplicated sorted set of input packages, balanced by longest-processing-
// time-first (LPT) scheduling.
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
