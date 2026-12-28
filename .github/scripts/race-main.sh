#!/usr/bin/env bash
# GO_TEST for the three main-push race jobs. Main often reuses internal/jobs
# results while db runs in full. Trade DB migrations (~27% of DB CPU) for
# cloudupload so the jobs runner also stays balanced on a cache miss.
set -euo pipefail
packages=()
case "$RACE_SHARD" in
  1/3) filter=-skip; packages+=(amdl/internal/cloudupload) ;;
  2/3) filter=-run ;;
  3/3) filter= ;;
  *) echo "unexpected main race shard: $RACE_SHARD" >&2; exit 2 ;;
esac

if [[ $1 != -race ]]; then
  echo "expected -race followed by the shard packages" >&2
  exit 2
fi
shift
for pkg in "$@"; do
  if [[ $pkg != amdl/internal/db && $pkg != amdl/internal/cloudupload ]]; then
    packages+=("$pkg")
  fi
done

# Separate go test invocations preserve result caching and targeted retries
# for both groups. Always reap both and propagate either failure.
runner=(node .github/scripts/go-test-rerun.mjs --rerun-fails=1 -- go test -race)
if [[ -n $filter ]]; then
  "${runner[@]}" "$filter" '^TestMigrat' amdl/internal/db &
  db_pid=$!
fi
result=0
if (( ${#packages[@]} )); then
  "${runner[@]}" "${packages[@]}" || result=1
fi
if [[ -n $filter ]]; then
  wait "$db_pid" || result=1
fi
exit "$result"
