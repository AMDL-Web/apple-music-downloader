#!/bin/sh
# Runs `go test` across the module while splitting `apps/desktop/internal/ui`
# into four parallel `go test` processes using the same balanced 4-way disjoint
# partition as cover-ui.sh and verify-changed.mjs. Unlike `go test -exec`,
# invoking `go test` directly with `-run` / `-skip` preserves Go's native test
# result cache so unchanged reruns hit `(cached)` for non-UI packages and all
# four UI shards.
set -eu
set -f

go_bin="${GO:-go}"
build_flags="${GO_BUILD_FLAGS:-}"
test_flags="${GO_TEST_FLAGS:-}"
split="${TEST_UI_SPLIT:-1}"

if [ "$split" = "0" ]; then
  # shellcheck disable=SC2086
  exec "$go_bin" test $build_flags $test_flags ./...
fi

all_pkgs=$("$go_bin" list ./...)
ui_pkg=""
other_pkgs=""
nl=$(printf '\nX')
nl=${nl%X}

for pkg in $all_pkgs; do
  case "$pkg" in
    */apps/desktop/internal/ui|apps/desktop/internal/ui)
      ui_pkg="$pkg"
      ;;
    *)
      if [ -n "$other_pkgs" ]; then
        other_pkgs="$other_pkgs$nl$pkg"
      else
        other_pkgs="$pkg"
      fi
      ;;
  esac
done

if [ -z "$ui_pkg" ]; then
  # shellcheck disable=SC2086
  exec "$go_bin" test $build_flags $test_flags ./...
fi

# MyGo serializes frames per process. Keep the exact same 4-way RE2-safe
# disjoint partition as `.github/scripts/cover-ui.sh` and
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

tmp=$(mktemp -d)
pid1=""
pid2=""
pid3=""
pid4=""

trap 'rm -rf "$tmp"' EXIT
trap '[ -n "$pid1" ] && kill "$pid1" 2>/dev/null || true; [ -n "$pid2" ] && kill "$pid2" 2>/dev/null || true; [ -n "$pid3" ] && kill "$pid3" 2>/dev/null || true; [ -n "$pid4" ] && kill "$pid4" 2>/dev/null || true; rm -rf "$tmp"; exit 130' INT TERM

# shellcheck disable=SC2086
"$go_bin" test $build_flags $test_flags -run="$shard1" "$ui_pkg" >"$tmp/ui-1" 2>&1 &
pid1=$!
# shellcheck disable=SC2086
"$go_bin" test $build_flags $test_flags -run="$shard2" "$ui_pkg" >"$tmp/ui-2" 2>&1 &
pid2=$!
# shellcheck disable=SC2086
"$go_bin" test $build_flags $test_flags -run="$shard3" "$ui_pkg" >"$tmp/ui-3" 2>&1 &
pid3=$!
# shellcheck disable=SC2086
"$go_bin" test $build_flags $test_flags -skip="$shard4_skip" "$ui_pkg" >"$tmp/ui-4" 2>&1 &
pid4=$!

result=0
if [ -n "$other_pkgs" ]; then
  other_status=0
  # shellcheck disable=SC2086
  "$go_bin" test $build_flags $test_flags $other_pkgs || other_status=$?
  if [ "$other_status" -ne 0 ]; then
    result=1
  fi
fi

finish() {
  status=0
  wait "$1" || status=$?
  cat "$2"
  if [ "$status" -ne 0 ]; then
    result=1
  fi
}

finish "$pid1" "$tmp/ui-1"
finish "$pid2" "$tmp/ui-2"
finish "$pid3" "$tmp/ui-3"
finish "$pid4" "$tmp/ui-4"
exit "$result"
