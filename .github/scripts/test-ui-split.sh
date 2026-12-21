#!/bin/sh
# Runs `go test` across the module while splitting `apps/desktop/internal/ui`
# into two parallel `go test` processes (`-run` and `-skip` on the same
# `^Test[A-N]` partition used by cover-ui.sh). Unlike `go test -exec`, invoking
# `go test` directly with `-run` / `-skip` preserves Go's native test result
# cache so unchanged reruns hit `(cached)` for non-UI packages and both UI halves.
set -eu
set -f

go_bin="${GO:-go}"
build_flags="${GO_BUILD_FLAGS:-}"
split="${TEST_UI_SPLIT:-1}"

if [ "$split" = "0" ]; then
  # shellcheck disable=SC2086
  exec "$go_bin" test $build_flags ./...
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
  exec "$go_bin" test $build_flags ./...
fi

# MyGo serializes frames per process. Keep the same `^Test[A-N]` partition as
# `.github/scripts/cover-ui.sh`: Go applies `-run` and `-skip` in opposite
# directions, so tests, subtests, fuzz seeds and examples each run exactly once.
group='^Test[A-N]'
tmp=$(mktemp -d)
pid_run=""
pid_skip=""

trap 'rm -rf "$tmp"' EXIT
trap '[ -n "$pid_run" ] && kill "$pid_run" 2>/dev/null || true; [ -n "$pid_skip" ] && kill "$pid_skip" 2>/dev/null || true; rm -rf "$tmp"; exit 130' INT TERM

# shellcheck disable=SC2086
"$go_bin" test $build_flags -run="$group" "$ui_pkg" >"$tmp/ui-run" 2>&1 &
pid_run=$!
# shellcheck disable=SC2086
"$go_bin" test $build_flags -skip="$group" "$ui_pkg" >"$tmp/ui-skip" 2>&1 &
pid_skip=$!

result=0
if [ -n "$other_pkgs" ]; then
  other_status=0
  # shellcheck disable=SC2086
  "$go_bin" test $build_flags $other_pkgs || other_status=$?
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

finish "$pid_run" "$tmp/ui-run"
finish "$pid_skip" "$tmp/ui-skip"
exit "$result"
