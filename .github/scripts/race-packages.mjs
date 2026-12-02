#!/usr/bin/env node
// Partitions a newline-separated list of Go packages (read from stdin) into
// balanced, deterministic, non-overlapping shards for parallel `go test -race`
// runs in CI and Release workflows.
//
// Usage:
//   go list ./... | grep -Ev "$RACE_SKIP" | node .github/scripts/race-packages.mjs 1/2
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

const DEFAULT_WEIGHT = 2;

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

// partition returns `total` deterministic, disjoint arrays whose union is the
// deduplicated sorted set of input packages, balanced by longest-processing-
// time-first (LPT) scheduling.
export function partition(packages, total) {
  const unique = Array.from(new Set(packages.map((p) => p.trim()).filter(Boolean)));
  const weighted = unique.map((pkg) => ({
    pkg,
    weight: PACKAGE_WEIGHTS[pkg] ?? DEFAULT_WEIGHT,
  }));
  weighted.sort((a, b) => (b.weight - a.weight) || (a.pkg < b.pkg ? -1 : a.pkg > b.pkg ? 1 : 0));

  const shards = Array.from({ length: total }, () => ({ load: 0, pkgs: [] }));
  for (const item of weighted) {
    let best = 0;
    for (let i = 1; i < shards.length; i++) {
      if (shards[i].load < shards[best].load) best = i;
    }
    shards[best].pkgs.push(item.pkg);
    shards[best].load += item.weight;
  }

  return shards.map((s) => s.pkgs.sort());
}

export function selectShard(packages, spec) {
  const { index, total } = parseShardSpec(spec);
  return partition(packages, total)[index - 1];
}

if (process.argv[1] && process.argv[1] === fileURLToPath(import.meta.url)) {
  const spec = process.argv[2];
  let shardSpec;
  try {
    shardSpec = parseShardSpec(spec);
  } catch (err) {
    console.error(err.message);
    process.exit(2);
  }

  let input = '';
  for await (const chunk of process.stdin) input += chunk;
  const pkgs = selectShard(input.split('\n'), `${shardSpec.index}/${shardSpec.total}`);
  if (pkgs.length === 0) {
    console.error(`race-packages: shard ${spec} selected no packages`);
    process.exit(1);
  }
  process.stdout.write(pkgs.join('\n') + '\n');
}
