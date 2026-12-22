#!/usr/bin/env bash
# Starts a release candidate on the files the previous release wrote, as an
# upgrade does: a server install (serve, simulate mode), the embedded backend
# the desktop app and --server embedded run, and a desktop install whose local
# wrapper is still the retired bare-lite guest (installed.json without a kind,
# plus an account disk; legacy-guest.sh). The release process runs it before
# the release PR; ci.yml runs it on every push and pull request.
#
# Usage: tools/upgradecheck/run.sh <previous-version> <candidate-amdl>
# Needs gh, curl and a Linux or macOS host; downloads the previous release.
set -euo pipefail
if [ $# -ne 2 ] || [ ! -x "$2" ]; then
	echo "usage: run.sh <previous-version> <candidate-amdl>" >&2
	exit 2
fi
prev=$1
new=$(cd "$(dirname "$2")" && pwd)/$(basename "$2")
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m); case $arch in x86_64) arch=amd64;; aarch64) arch=arm64;; esac
d=${UPGRADECHECK_WORK_DIR:-$(mktemp -d)}
echo "work dir $d"
# bounded <seconds> <command...>: perl's alarm works the same on Linux and macOS.
bounded() { local s=$1; shift; perl -e 'alarm shift; exec @ARGV' "$s" "$@"; }
if [ -n "${UPGRADECHECK_OLD_BIN:-}" ]; then
	[ -x "$UPGRADECHECK_OLD_BIN" ] || { echo "FAIL: UPGRADECHECK_OLD_BIN is not executable: $UPGRADECHECK_OLD_BIN" >&2; exit 2; }
	old=$UPGRADECHECK_OLD_BIN
else
	dl_ok=0
	for attempt in 1 2 3; do
		rm -f "$d"/amdl_*.tar.gz
		if bounded 180 gh release download "$prev" -R AMDL-Web/apple-music-downloader -p "amdl_${prev}_${os}_${arch}.tar.gz" -D "$d"; then
			dl_ok=1
			break
		fi
		[ "$attempt" -lt 3 ] && sleep 2
	done
	[ "$dl_ok" -eq 1 ] || { echo "FAIL: could not download $prev release archive after 3 attempts" >&2; exit 1; }
	mkdir -p "$d/old" && tar -xzf "$d"/amdl_*.tar.gz -C "$d/old"
	old=$(find "$d/old" -type f -name amdl | head -1)
fi

port=${UPGRADECHECK_PORT:-$((20000 + RANDOM % 20000))}
url=http://127.0.0.1:$port
fail=0
pids=()
# Invoked indirectly via EXIT trap below.
# shellcheck disable=SC2317,SC2329
cleanup() {
	local p
	for p in "${pids[@]:-}"; do
		kill "$p" 2>/dev/null || true
	done
}
trap cleanup EXIT

# serve <binary> <log>: starts a server in $d/srv and waits up to 30 s for it.
serve() {
	(cd "$d/srv" && exec "$1" serve --no-console --init "server.listen=127.0.0.1:$port" --init simulate.enabled=true) >"$2" 2>&1 &
	pids+=($!)
	for _ in $(seq 60); do
		curl -fsS -m 2 "$url/api/v1/health" >/dev/null 2>&1 && return 0
		kill -0 "$!" 2>/dev/null || break
		sleep 0.5
	done
	return 1
}
stop() {
	if kill "${pids[-1]}" 2>/dev/null; then
		wait "${pids[-1]}" 2>/dev/null || true
	fi
}

mkdir -p "$d/srv"
serve "$old" "$d/old-serve.log" || { echo "FAIL: $prev did not start; see $d/old-serve.log"; exit 1; }
# Edit a runtime setting through the old release's API (rewriting config.yaml
# with the managed header on pre-SQLite releases, or updating amdl.db directly
# on SQLite-era releases) and add a legacy webhook in configs/hooks.yaml so
# the upgrade exercises config preservation/migration and hooks.yaml migration.
curl -fsS -X PUT -H "Content-Type: application/json" \
	-d '{"download":{"max_attempts":5}}' "$url/api/v1/config" >/dev/null ||
	{ echo "FAIL: $prev PUT /api/v1/config failed"; exit 1; }
mkdir -p "$d/srv/configs"
cat >"$d/srv/configs/hooks.yaml" <<'EOF'
enabled: true
entries:
  - name: upgrade-webhook
    type: webhook
    events: [job_finished]
    url: "https://example.com/upgrade-hook"
EOF
# Without the previous release's own download there is no old state to upgrade
# from, and a check of nothing must not pass.
"$old" --server "$url" download https://music.apple.com/us/album/1524443761 --wait --timeout 5m >/dev/null ||
	{ echo "FAIL: $prev's simulated download did not finish, so there is no download state to upgrade; see $d/old-serve.log"; exit 1; }
stop
# Pre-SQLite releases (<= v2.4.x) persist runtime settings in a generated
# config.yaml that the candidate migrates and archives to config.yaml.migrated.
# SQLite-era releases (>= v2.5.0-rc.1) store runtime settings in amdl.db and
# write only a minimal bootstrap config.yaml, which must stay untouched.
legacy_config=0
if [ -f "$d/srv/configs/config.yaml" ] && head -n 1 "$d/srv/configs/config.yaml" | grep -Eq '^(# Configuration example\.|# Managed by the amdl backend:|# Written by the AMDL clients)'; then
	legacy_config=1
fi
if serve "$new" "$d/new-serve.log"; then
	if "$new" --server "$url" download https://music.apple.com/us/album/1524443761 --wait --timeout 5m >/dev/null; then
		echo "ok: server install"
	else
		echo "FAIL: server install starts, a download fails"
		fail=1
	fi
	# Verify config + hooks state after upgrade with appropriate backup semantics and no unexpected locked keys.
	cfg_json=$(curl -fsS "$url/api/v1/config")
	hooks_json=$(curl -fsS "$url/api/v1/hooks")
	if [ "$legacy_config" -eq 1 ] && [ ! -f "$d/srv/configs/config.yaml.migrated" ]; then
		echo "FAIL: expected config.yaml.migrated backup after upgrading from legacy config ($prev)"
		fail=1
		stop
	elif [ "$legacy_config" -eq 0 ] && [ -f "$d/srv/configs/config.yaml.migrated" ]; then
		echo "FAIL: unexpected config.yaml.migrated backup for SQLite-era baseline ($prev)"
		fail=1
		stop
	elif [ ! -f "$d/srv/configs/hooks.yaml.migrated" ]; then
		echo "FAIL: expected hooks.yaml.migrated backup after upgrade"
		fail=1
		stop
	elif ! printf '%s' "$cfg_json" | grep -q '"persisted":true' || ! printf '%s' "$cfg_json" | grep -q '"max_attempts":5'; then
		echo "FAIL: migrated config did not preserve download.max_attempts=5: $cfg_json"
		fail=1
		stop
	elif printf '%s' "$cfg_json" | grep -q '"locked_keys"'; then
		echo "FAIL: migrated server config unexpectedly locked keys: $cfg_json"
		fail=1
		stop
	elif ! printf '%s' "$hooks_json" | grep -q '"upgrade-webhook"'; then
		echo "FAIL: migrated hooks did not preserve upgrade-webhook: $hooks_json"
		fail=1
		stop
	else
		curl -fsS -X PUT -H "Content-Type: application/json" \
			-d '{"logging":{"level":"debug"}}' "$url/api/v1/config" >/dev/null || fail=1
		stop
		if serve "$new" "$d/new-serve-2.log"; then
			cfg_json2=$(curl -fsS "$url/api/v1/config")
			if printf '%s' "$cfg_json2" | grep -q '"level":"debug"'; then
				if [ "$legacy_config" -eq 1 ]; then
					echo "ok: SQLite config + webhook migration and restart persistence"
				else
					echo "ok: SQLite config preservation, webhook migration, and restart persistence"
				fi
			else
				echo "FAIL: setting edited after migration did not survive restart: $cfg_json2"
				fail=1
			fi
			stop
		else
			echo "FAIL: second start after migration failed:"; tail -5 "$d/new-serve-2.log"; fail=1
		fi
	fi
else
	echo "FAIL: server install did not start:"; tail -5 "$d/new-serve.log"; fail=1
fi

# The embedded backend keeps its files in the per-user directories.
# Pre-2.4 releases required --wrapper on embedded runs; 2.4+ dropped the flag.
export HOME=$d/home XDG_CONFIG_HOME=$d/home/.config XDG_CACHE_HOME=$d/home/.cache
old_embedded=("$old" --server embedded)
if "$old" system get --help 2>&1 | grep -q -- '--wrapper'; then
	old_embedded+=(--wrapper http://127.0.0.1:9)
fi
"${old_embedded[@]}" system get >/dev/null ||
	{ echo "FAIL: $prev's embedded backend did not answer, so it left no per-user files to upgrade"; exit 1; }
if out=$("$new" --server embedded system get 2>&1); then
	echo "ok: embedded backend"
else
	echo "FAIL: embedded backend:"; echo "$out" | tail -5; fail=1
fi

# A desktop install with the retired bare-lite wrapper guest (legacy-guest.sh).
bash "$(dirname "$0")/legacy-guest.sh" "$new" "$d" || fail=1
exit $fail
