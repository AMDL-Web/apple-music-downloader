#!/bin/sh
# go test -exec runs from each package directory. Only split an unfiltered
# desktop UI run; in particular, a targeted retry must stay targeted.
set -eu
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

# MyGo serializes frames per process. A-N takes about half the UI time
# with regional probes. Go applies the matcher in opposite directions, so
# even new tests, subtests, fuzz seeds and examples are covered exactly once.
group='^Test[A-N]'
# Go names temporary metadata with the binary hash and a timestamp.
# Concurrent copies of this binary can pick the same name. Give each its
# own directory on the output filesystem, then publish completed files.
tmp=$(mktemp -d "${coverdir:-${TMPDIR:-/tmp}}/.ui-cover.XXXXXX")
trap 'rm -rf "$tmp"' EXIT
run_shard() {
  shard=$1
  shift
  if [ -n "$coverdir" ]; then
    mkdir "$tmp/$shard"
    set -- "$@" "-test.gocoverdir=$tmp/$shard"
  fi
  exec "$@"
}
run_shard first "$@" -test.run="$group" >"$tmp/run" 2>&1 &
first=$!
run_shard second "$@" -test.skip="$group" >"$tmp/skip" 2>&1 &
second=$!

# Replay whole streams: interleaving test2json records loses test ownership.
# A normal assertion in one half must not make a crash in the other retryable.
result=0
finish() {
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
finish "$first" "$tmp/run"
finish "$second" "$tmp/skip"
if [ -n "$coverdir" ]; then
  # Matching metadata hashes identify identical metadata. Counter files
  # include the process ID and must all reach go tool covdata.
  for file in "$tmp"/*/covmeta.* "$tmp"/*/covcounters.*; do
    [ -f "$file" ] || continue
    mv -f "$file" "$coverdir/"
  done
fi
exit "$result"
