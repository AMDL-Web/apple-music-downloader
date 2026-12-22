#!/bin/sh
# Container entrypoint: syncs the example docs baked into the image to the
# config volume when writable, then starts the backend as the target user.
# Runtime settings and webhooks live in SQLite (amdl.db); config.yaml and
# hooks.yaml are optional override/exec-hook files and this script never
# creates or rewrites them.
#
# Runtime user: by default the image runs this script as root; after re-owning
# the backend's own state it drops to PUID:PGID (default 1000:1000) with
# su-exec to run the backend. When started as a non-root user with docker run
# --user (or compose's user:), PUID/PGID are ignored, the ownership fix is
# skipped, and the backend runs directly as that user.
set -eu

CONFIG_PATH="${AMDL_CONFIG:-/app/configs/config.yaml}"
CONFIG_DIR="$(dirname "$CONFIG_PATH")"
HOOKS_PATH="${AMDL_HOOKS_CONFIG:-/app/configs/hooks.yaml}"
DIST_DIR="/opt/amdl"
PUID="${PUID:-1000}"
PGID="${PGID:-1000}"

# Container default: server.listen defaults to 127.0.0.1:18080, unreachable
# from outside the container; pass :18080 (or repair a loopback listen in a
# legacy config.yaml).
INIT_LISTEN=":18080"

if [ ! -d "$CONFIG_DIR" ]; then
    mkdir -p "$CONFIG_DIR" 2>/dev/null || true
fi

# config.example.yaml and hooks.example.yaml are field documentation that
# change with each release, not live config; sync them from the image on every
# start when CONFIG_DIR is writable, without creating config.yaml or hooks.yaml.
if [ -d "$CONFIG_DIR" ] && [ -w "$CONFIG_DIR" ]; then
    cp "$DIST_DIR/config.example.yaml" "$CONFIG_DIR/config.example.yaml"
    cp "$DIST_DIR/hooks.example.yaml" "$CONFIG_DIR/hooks.example.yaml"
else
    echo "warning: $CONFIG_DIR is read-only; skipping example config sync" >&2
fi

# own_path PATH...: gives each existing PATH (not its contents) to PUID:PGID,
# skipping one that already has that owner. Symlinks are not followed.
own_path() {
    for p in "$@"; do
        if [ -e "$p" ] || [ -L "$p" ]; then
            find "$p" -maxdepth 0 \( ! -user "$PUID" -o ! -group "$PGID" \) \
                -exec chown -h "$PUID:$PGID" {} +
        fi
    done
}

# own_path_if_writable PATH...: like own_path, for optional or read-only
# bind-mounted config paths (such as /app/configs:ro).
own_path_if_writable() {
    for p in "$@"; do
        if [ -e "$p" ] || [ -L "$p" ]; then
            find "$p" -maxdepth 0 \( ! -user "$PUID" -o ! -group "$PGID" \) \
                -exec chown -h "$PUID:$PGID" {} + 2>/dev/null || \
                echo "warning: could not change ownership of $p (read-only mount?)" >&2
        fi
    done
}

# own_tree DIR: gives DIR and everything below it to PUID:PGID, skipping
# entries that already have that owner. It stays on DIR's filesystem: -xdev
# keeps find out of other mounts, and mount points below DIR are pruned too,
# since -xdev alone would still re-own the mount point's own directory.
own_tree() {
    [ -d "$1" ] || return 0
    root="$1"
    set --
    while IFS=' ' read -r _ _ _ _ m _; do
        case "$m" in
            "$root"/*) set -- "$@" -path "$m" -prune -o ;;
        esac
    done < /proc/self/mountinfo
    find "$root" -xdev "$@" \( ! -user "$PUID" -o ! -group "$PGID" \) \
        -exec chown -h "$PUID:$PGID" {} +
}

if [ "$(id -u)" = "0" ]; then
    DOWNLOADS_DIR=/app/data/downloads
    DB_PATH=/app/data/db/amdl.db
    DB_DIR="$(dirname "$DB_PATH")"

    mkdir -p /app/data/tmp "$DB_DIR"
    own_path /app/data
    own_path_if_writable "$CONFIG_DIR" "$CONFIG_PATH" \
        "$CONFIG_DIR/config.example.yaml" "$CONFIG_DIR/hooks.example.yaml" "$HOOKS_PATH"
    case "$DB_DIR" in
        "$DOWNLOADS_DIR" | "$DOWNLOADS_DIR"/*) ;;
        *) own_path "$DB_DIR" ;;
    esac
    own_path "$DB_PATH" "$DB_PATH-wal" "$DB_PATH-shm" "$DB_PATH-journal"
    # Native Apple Music account state, FairPlay key cache, usertoken copy, and
    # on-demand Beta WASM console bundle.
    own_tree "$DB_DIR/accounts"
    own_tree "$DB_DIR/keys"
    own_tree "$DB_DIR/usertoken"
    own_tree "$DB_DIR/wasm"
    own_tree /app/data/tmp

    if [ -d "$DOWNLOADS_DIR" ] && ! su-exec "$PUID:$PGID" test -w "$DOWNLOADS_DIR"; then
        echo "warning: $DOWNLOADS_DIR is not writable by $PUID:$PGID; give the host directory to that uid/gid (docs/deployment.md, Ownership)" >&2
    fi
    if [ -f "$CONFIG_PATH" ]; then
        exec su-exec "$PUID:$PGID" /app/amdl serve --init "server.listen=$INIT_LISTEN" "$@"
    elif [ -z "${AMDL_SERVER_LISTEN:-}" ]; then
        exec su-exec "$PUID:$PGID" /app/amdl serve --listen "$INIT_LISTEN" "$@"
    else
        exec su-exec "$PUID:$PGID" /app/amdl serve "$@"
    fi
fi

if [ -f "$CONFIG_PATH" ]; then
    exec /app/amdl serve --init "server.listen=$INIT_LISTEN" "$@"
elif [ -z "${AMDL_SERVER_LISTEN:-}" ]; then
    exec /app/amdl serve --listen "$INIT_LISTEN" "$@"
else
    exec /app/amdl serve "$@"
fi
