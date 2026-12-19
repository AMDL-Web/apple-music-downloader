#!/bin/sh
# go test -exec runs from each package directory. Only split an unfiltered
# desktop UI run; in particular, a targeted retry must stay targeted.
set -eu
case "$PWD" in
  */apps/desktop/internal/ui) ;;
  *) exec "$@" ;;
esac
for arg do
  case "$arg" in
    -test.run*|-test.skip*|-test.list*|-test.bench=*|-test.fuzz=*) exec "$@" ;;
  esac
done

# MyGo serializes frames per process. A-C includes the expensive custom
# wallpaper sweep. Go applies the same matcher in opposite directions, so
# even new tests, subtests, fuzz seeds and examples are covered exactly once.
group='^Test[A-C]'
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
"$@" -test.run="$group" >"$tmp/run" 2>&1 &
first=$!
"$@" -test.skip="$group" >"$tmp/skip" 2>&1 &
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
exit "$result"
