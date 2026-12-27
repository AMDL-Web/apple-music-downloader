#!/bin/sh
# go test -exec runs from each package directory. Only split an unfiltered
# desktop UI root run. Feature packages already have separate binaries.
# In particular, a targeted retry or TEST_UI_SPLIT=0 must stay
# single-process.
set -eu
if [ "${TEST_UI_SPLIT:-1}" = "0" ]; then
  exec "$@"
fi
case "$PWD" in
  */apps/desktop/internal/ui) ;;
  *) exec "$@" ;;
esac
coverdir=
for arg do
  case "$arg" in
    -test.gocoverdir=*) coverdir=${arg#*=} ;;
    -test.run*|-test.skip*|-test.list*|-test.bench=*|-test.fuzz=*) exec "$@" ;;
  esac
done

# MyGo serializes frames per process. Keep the exact same 4-way RE2-safe
# disjoint partition as `.github/scripts/test-ui-split.sh` and
# `.github/scripts/verify-changed.mjs`:
#   - Shards 1-2 are pure CPU (GPUDiffSettings + pure-CPU
#     Settings{Narrow,Wheel,Scroll}/Rule/RemoteWrapper vs other GPUDiff*).
#   - Shards 3-4 split the remaining GPU + CPU tests (only 2 GPU shards).
#   - Shard 4 skips the exact union of Shards 1-3 so every top-level test,
#     subtest, Example*, and Fuzz* seed runs exactly once.
shard1='^Test(GPUDiffSettings|Settings(Narrow|Wheel|Scroll)|Rule|RemoteWrapper)'
shard2='^TestGPUDiff[^S]'
shard3='^Test(GPUVisual|[A-FH-N])'
shard4_skip='^Test(GPUDiffSettings|Settings(Narrow|Wheel|Scroll)|Rule|RemoteWrapper|GPUDiff[^S]|GPUVisual|[A-FH-N])'

# Optional UI_SHARD_GROUP selects half of the 4-way root partition for
# multi-runner CI splits while keeping the union exact and disjoint:
#   - "" (default): all 4 shards (s1, s2, s3, s4)
#   - "1/2": s1 + s3 (balanced headless CPU half)
#   - "2/2": s2 + s4 (balanced headless CPU half)
group="${UI_SHARD_GROUP:-}"
case "$group" in
  ""|1/2|2/2) ;;
  *)
    echo "cover-ui.sh: unsupported UI_SHARD_GROUP=$group (want '', '1/2', or '2/2')" >&2
    exit 2
    ;;
esac

# Optional UI_DYNAMIC_SHARDS=<N> (N >= 2, only when UI_SHARD_GROUP is unset)
# queries the compiled test binary for its compiled Test* list and distributes
# them round-robin across N balanced worker processes so `-race` runs saturate
# every vCPU even when !race build tags omit static shard1/shard2 tests.
dyn="${UI_DYNAMIC_SHARDS:-}"
if [ -n "$dyn" ]; then
  if [ -n "$group" ]; then
    echo "cover-ui.sh: UI_DYNAMIC_SHARDS cannot be combined with UI_SHARD_GROUP" >&2
    exit 2
  fi
  case "$dyn" in
    *[!0-9]*|0|1)
      echo "cover-ui.sh: unsupported UI_DYNAMIC_SHARDS=$dyn (want integer >= 2)" >&2
      exit 2
      ;;
  esac
fi

# Go names temporary metadata with the binary hash and a timestamp.
# Concurrent copies of this binary can pick the same name. Give each its
# own directory on the output filesystem, then publish completed files.
tmp=$(mktemp -d "${coverdir:-${TMPDIR:-/tmp}}/.ui-cover.XXXXXX")
pids=""

# Invoked indirectly via INT/TERM trap below.
# shellcheck disable=SC2329
cleanup_procs() {
  for p in $pids; do
    kill "$p" 2>/dev/null || true
  done
}

trap 'rm -rf "$tmp"' EXIT
trap 'cleanup_procs; rm -rf "$tmp"; exit 130' INT TERM

run_shard() {
  shard=$1
  shift
  if [ -n "$coverdir" ]; then
    mkdir "$tmp/$shard"
    set -- "$@" "-test.gocoverdir=$tmp/$shard"
  fi
  exec "$@"
}

# Replay whole streams in deterministic order: interleaving test2json records
# loses test ownership. A normal assertion in one shard must not make a crash
# in another retryable.
result=0
finish() {
  [ -n "$1" ] || return 0
  status=0
  wait "$1" || status=$?
  cat "$2"
  if [ "$status" -ne 0 ]; then
    result=1
    if [ "$status" -ne 1 ] || ! grep -q -- '--- FAIL: ' "$2"; then
      echo "fatal error: UI test process exited with status $status"
    fi
  fi
}

if [ -n "$dyn" ]; then
  "$1" -test.list='^Test' | grep '^Test' >"$tmp/tests.list" || true
  count=$(wc -l <"$tmp/tests.list" | tr -d ' ')
  if [ "$count" -lt 2 ]; then
    run_shard d1 "$@" >"$tmp/ui-1" 2>&1 &
    p1=$!
    pids="$p1"
    finish "$p1" "$tmp/ui-1"
  else
    n="$dyn"
    if [ "$count" -lt "$n" ]; then
      n="$count"
    fi
    # Round-robin across compiled Test* names spreads slow files evenly across
    # all workers; the last worker uses -test.skip over the union of 1..N-1 so
    # every Test*, subtest, Example*, and Fuzz* seed runs exactly once.
    awk -v n="$n" -v dir="$tmp" '
      {
        idx = ((NR - 1) % n) + 1
        f = dir "/pat-" idx
        if (seen[idx]++) printf "|" >> f
        printf "%s", $0 >> f
        if (idx < n) {
          uf = dir "/pat-union"
          if (useen++) printf "|" >> uf
          printf "%s", $0 >> uf
        }
      }
    ' "$tmp/tests.list"

    i=1
    while [ "$i" -lt "$n" ]; do
      pat=$(cat "$tmp/pat-$i")
      run_shard "d$i" "$@" -test.run="^($pat)\$" >"$tmp/ui-$i" 2>&1 &
      pids="$pids $!"
      i=$((i + 1))
    done
    union=$(cat "$tmp/pat-union")
    run_shard "d$n" "$@" -test.skip="^($union)\$" >"$tmp/ui-$n" 2>&1 &
    pids="$pids $!"

    i=1
    for p in $pids; do
      finish "$p" "$tmp/ui-$i"
      i=$((i + 1))
    done
  fi
else
  pid1=""
  pid2=""
  pid3=""
  pid4=""
  if [ -z "$group" ] || [ "$group" = "1/2" ]; then
    run_shard s1 "$@" -test.run="$shard1" >"$tmp/ui-1" 2>&1 &
    pid1=$!
    pids="$pids $pid1"
  fi
  if [ -z "$group" ] || [ "$group" = "2/2" ]; then
    run_shard s2 "$@" -test.run="$shard2" >"$tmp/ui-2" 2>&1 &
    pid2=$!
    pids="$pids $pid2"
  fi
  if [ -z "$group" ] || [ "$group" = "1/2" ]; then
    run_shard s3 "$@" -test.run="$shard3" >"$tmp/ui-3" 2>&1 &
    pid3=$!
    pids="$pids $pid3"
  fi
  if [ -z "$group" ] || [ "$group" = "2/2" ]; then
    run_shard s4 "$@" -test.skip="$shard4_skip" >"$tmp/ui-4" 2>&1 &
    pid4=$!
    pids="$pids $pid4"
  fi

  finish "$pid1" "$tmp/ui-1"
  finish "$pid2" "$tmp/ui-2"
  finish "$pid3" "$tmp/ui-3"
  finish "$pid4" "$tmp/ui-4"
fi

if [ -n "$coverdir" ]; then
  # Matching metadata hashes identify identical metadata. Counter files
  # include the process ID and must all reach go tool covdata.
  for file in "$tmp"/*/covmeta.* "$tmp"/*/covcounters.*; do
    [ -f "$file" ] || continue
    mv -f "$file" "$coverdir/"
  done
fi
exit "$result"
