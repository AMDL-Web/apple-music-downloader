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
[ $# -eq 2 ] && [ -x "$2" ] || { echo "usage: run.sh <previous-version> <candidate-amdl>" >&2; exit 2; }
prev=$1
new=$(cd "$(dirname "$2")" && pwd)/$(basename "$2")
os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m); case $arch in x86_64) arch=amd64;; aarch64) arch=arm64;; esac
d=$(mktemp -d)
echo "work dir $d"
# bounded <seconds> <command...>: perl's alarm works the same on Linux and macOS.
bounded() { local s=$1; shift; perl -e 'alarm shift; exec @ARGV' "$s" "$@"; }
bounded 180 gh release download "$prev" -R AMDL-Web/apple-music-downloader -p "amdl_${prev}_${os}_${arch}.tar.gz" -D "$d"
mkdir -p "$d/old" && tar -xzf "$d"/amdl_*.tar.gz -C "$d/old"
old=$(find "$d/old" -type f -name amdl | head -1)

port=$((20000 + RANDOM % 20000))
url=http://127.0.0.1:$port
fail=0
pids=()
trap 'for p in "${pids[@]:-}"; do kill "$p" 2>/dev/null || true; done' EXIT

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
stop() { kill "${pids[-1]}" && wait "${pids[-1]}" 2>/dev/null || true; }

mkdir -p "$d/srv"
serve "$old" "$d/old-serve.log" || { echo "FAIL: $prev did not start; see $d/old-serve.log"; exit 1; }
# Edit a runtime setting through the old release's API and add a webhook.
# Pre-2.5 releases persist to configs/config.yaml + configs/hooks.yaml (which
# upgrading migrates into amdl.db with .migrated backups); 2.5+ releases already
# persist both runtime config and webhooks in amdl.db.
curl -fsS -X PUT -H "Content-Type: application/json" \
	-d '{"download":{"max_attempts":5}}' "$url/api/v1/config" >/dev/null ||
	{ echo "FAIL: $prev PUT /api/v1/config failed"; exit 1; }
old_cfg_json=$(curl -fsS "$url/api/v1/config")
had_yaml_config=1
if printf '%s' "$old_cfg_json" | grep -q '"persisted":true'; then
	had_yaml_config=0
fi
if [ "$had_yaml_config" -eq 1 ]; then
	cat >"$d/srv/configs/hooks.yaml" <<'EOF'
enabled: true
entries:
  - name: upgrade-webhook
    type: webhook
    events: [job_finished]
    url: "https://example.com/upgrade-hook"
EOF
else
	curl -fsS -X PUT -H "Content-Type: application/json" \
		-d '{"enabled":true}' "$url/api/v1/hooks" >/dev/null ||
		{ echo "FAIL: $prev PUT /api/v1/hooks failed"; exit 1; }
	curl -fsS -X PUT -H "Content-Type: application/json" \
		-d '{"events":["job_finished"],"url":"https://example.com/upgrade-hook"}' "$url/api/v1/hooks/upgrade-webhook" >/dev/null ||
		{ echo "FAIL: $prev PUT /api/v1/hooks/upgrade-webhook failed"; exit 1; }
fi
# Without the previous release's own download there is no old state to upgrade
# from, and a check of nothing must not pass.
"$old" --server "$url" download https://music.apple.com/us/album/1524443761 --wait --timeout 5m >/dev/null ||
	{ echo "FAIL: $prev's simulated download did not finish, so there is no download state to upgrade; see $d/old-serve.log"; exit 1; }
stop
if serve "$new" "$d/new-serve.log"; then
	"$new" --server "$url" download https://music.apple.com/us/album/1524443761 --wait --timeout 5m >/dev/null &&
		echo "ok: server install" || { echo "FAIL: server install starts, a download fails"; fail=1; }
	# Verify config + webhooks survived upgrade (and YAML backups exist when
	# upgrading from a pre-2.5 YAML-backed release) with no unexpected locked keys.
	cfg_json=$(curl -fsS "$url/api/v1/config")
	hooks_json=$(curl -fsS "$url/api/v1/hooks")
	if [ "$had_yaml_config" -eq 1 ] && { [ ! -f "$d/srv/configs/config.yaml.migrated" ] || [ ! -f "$d/srv/configs/hooks.yaml.migrated" ]; }; then
		echo "FAIL: expected config.yaml.migrated and hooks.yaml.migrated backups after upgrade"
		fail=1
		stop
	elif ! printf '%s' "$cfg_json" | grep -q '"persisted":true' || ! printf '%s' "$cfg_json" | grep -q '"max_attempts":5'; then
		echo "FAIL: upgraded config did not preserve download.max_attempts=5: $cfg_json"
		fail=1
		stop
	elif printf '%s' "$cfg_json" | grep -q '"locked_keys"'; then
		echo "FAIL: upgraded server config unexpectedly locked keys: $cfg_json"
		fail=1
		stop
	elif ! printf '%s' "$hooks_json" | grep -q '"upgrade-webhook"'; then
		echo "FAIL: upgraded hooks did not preserve upgrade-webhook: $hooks_json"
		fail=1
		stop
	else
		curl -fsS -X PUT -H "Content-Type: application/json" \
			-d '{"logging":{"level":"debug"}}' "$url/api/v1/config" >/dev/null || fail=1
		stop
		if serve "$new" "$d/new-serve-2.log"; then
			cfg_json2=$(curl -fsS "$url/api/v1/config")
			if printf '%s' "$cfg_json2" | grep -q '"level":"debug"'; then
				echo "ok: SQLite config + webhook upgrade and restart persistence"
			else
				echo "FAIL: setting edited after upgrade did not survive restart: $cfg_json2"
				fail=1
			fi
			stop
		else
			echo "FAIL: second start after upgrade failed:"; tail -5 "$d/new-serve-2.log"; fail=1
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
