#!/usr/bin/env bash
# A desktop install whose local wrapper directory still holds a retired v2.3
# guest (installed.json without "kind": "manager", plus an account disk): the
# pure-Go in-process candidate no longer needs or starts any external wrapper
# guest, so it must start cleanly without a wrapper, leave the retired guest
# record and account disk completely untouched, and never spawn QEMU or a child
# guest process.
#
# Usage: legacy-guest.sh <candidate-amdl> <work-dir>
# The caller exports HOME and XDG_CONFIG_HOME to directories of its own, so the
# candidate's per-user files land there. tools/upgradecheck/run.sh calls this
# after its other scenarios; upgradecheck_test.go runs it against fake candidates.
set -uo pipefail
if [ $# -ne 2 ] || [ ! -x "$1" ] || [ ! -d "$2" ]; then
	echo "usage: legacy-guest.sh <candidate-amdl> <work-dir>" >&2
	exit 2
fi
if [ -z "${HOME:-}" ] || [ -z "${XDG_CONFIG_HOME:-}" ]; then
	echo "legacy-guest.sh: HOME and XDG_CONFIG_HOME must be set to a throwaway directory" >&2
	exit 2
fi
new=$1
d=$2
os=$(uname -s | tr '[:upper:]' '[:lower:]')

sha() { { sha256sum "$1" 2>/dev/null || shasum -a 256 "$1"; } | cut -d' ' -f1; }
if [ "$os" = darwin ]; then w="$HOME/Library/Application Support/AMDL/wrapper"; else w="$XDG_CONFIG_HOME/AMDL/wrapper"; fi
mkdir -p "$w/logs" "$w/assets/0123456789ab"
head -c 4194304 /dev/urandom >"$w/data.img"
digest=$(printf 'a%.0s' $(seq 64))
port=${LEGACY_PORT:-$((20000 + RANDOM % 20000))}
printf '{"id":"0123456789ab","commit":"0123456789abcdef0123456789abcdef01234567","artifact_id":1,"sha256":"%s","source":"artifact 1","installed_at":"2026-10-01T00:00:00Z","port":%s,"qemu":"%s"}\n' \
	"$digest" $((port + 1)) "$(command -v true)" >"$w/installed.json"
disk=$(sha "$w/data.img")
record=$(sha "$w/installed.json")
url=http://127.0.0.1:$port
log=$d/legacy-serve.log
(exec "$new" serve --local --listen "127.0.0.1:$port") >"$log" 2>&1 &
pid=$!
trap 'kill "$pid" 2>/dev/null || true' EXIT
up=0
for _ in $(seq 60); do
	curl -fsS -m 2 "$url/api/v1/health" >/dev/null 2>&1 && { up=1; break; }
	kill -0 "$pid" 2>/dev/null || break
	sleep 0.5
done
if [ $up = 0 ]; then
	echo "FAIL: bare-lite guest: the candidate did not start:"; tail -5 "$log"; exit 1
fi
sleep "${LEGACY_WAIT:-8}" # a restart loop shows within a few backoff steps
problems=()
kill -0 "$pid" 2>/dev/null || problems+=("the backend exited")
# 200 without a managed guest, or 503 wrapper_unavailable while no wrapper answers.
code=$(curl -sS -m 5 -o "$d/legacy-status.json" -w '%{http_code}' "$url/api/v1/wrapper/status") || code=
case "$code" in
200 | 503) ;;
*) problems+=("wrapper status did not answer (HTTP ${code:-none})") ;;
esac
if grep -q '"managed"' "$d/legacy-status.json" 2>/dev/null; then problems+=("wrapper status reports a managed guest it cannot run"); fi
[ "$(sha "$w/data.img")" = "$disk" ] || problems+=("the account disk changed")
[ "$(sha "$w/installed.json")" = "$record" ] || problems+=("installed.json changed, so the app cannot show the update")
if compgen -G "$w/data-lite-*" >/dev/null; then problems+=("the account disk was moved aside"); fi
[ ! -e "$w/state.json" ] || problems+=("a guest was started (state.json)")
[ -z "$(pgrep -P "$pid" || true)" ] || problems+=("the backend started a guest process")
if [ ${#problems[@]} -eq 0 ]; then
	echo "ok: retired bare-lite guest ignored cleanly, disk and record untouched, no child guest"
else
	printf 'FAIL: bare-lite guest: %s\n' "${problems[@]}"; tail -8 "$log"; exit 1
fi
