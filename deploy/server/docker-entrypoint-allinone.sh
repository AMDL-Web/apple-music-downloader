#!/bin/sh
# All-in-one container entrypoint: syncs the example configs baked into the
# image, prepares the backend and managed native-lite wrapper state directories,
# and starts amdl serve with --wrapper-dir and the bundled native-lite archive.
#
# Runtime user: by default the container runs this script as root; after seeding
# and re-owning the backend's own state (never /app/data/downloads) it drops to
# PUID:PGID (default 1000:1000) via gosu. When started directly as a non-root
# user via docker run --user (or compose's user: + group_add:, as on Synology
# DSM with shared-folder ACLs), PUID/PGID are ignored, ownership fixes are
# skipped, and the backend runs directly as that user.
set -eu

CONFIG_PATH="${AMDL_CONFIG:-/app/configs/config.yaml}"
CONFIG_DIR="$(dirname "$CONFIG_PATH")"
HOOKS_PATH="${AMDL_HOOKS_CONFIG:-/app/configs/hooks.yaml}"
DIST_DIR="/opt/amdl"
WRAPPER_DIR="/app/data/wrapper"
WRAPPER_BUNDLE="$DIST_DIR/native-runtime-linux-amd64.zip"
PUID="${PUID:-1000}"
PGID="${PGID:-1000}"
INIT_LISTEN=":18080"

mkdir -p "$CONFIG_DIR" "$WRAPPER_DIR"

cp "$DIST_DIR/config.example.yaml" "$CONFIG_DIR/config.example.yaml"

if [ ! -f "$HOOKS_PATH" ]; then
    mkdir -p "$(dirname "$HOOKS_PATH")"
    cp "$DIST_DIR/hooks.example.yaml" "$HOOKS_PATH"
fi

own_path() {
    for p in "$@"; do
        if [ -e "$p" ] || [ -L "$p" ]; then
            find "$p" -maxdepth 0 \( ! -user "$PUID" -o ! -group "$PGID" \) \
                -exec chown -h "$PUID:$PGID" {} +
        fi
    done
}

own_tree() {
    [ -d "$1" ] || return 0
    root="$1"
    set --
    for m in $(awk -v d="$root/" 'index($5, d) == 1 { print $5 }' /proc/self/mountinfo); do
        set -- "$@" -path "$m" -prune -o
    done
    find "$root" -xdev "$@" \( ! -user "$PUID" -o ! -group "$PGID" \) \
        -exec chown -h "$PUID:$PGID" {} +
}

if [ "$(id -u)" = "0" ]; then
    DOWNLOADS_DIR=/app/data/downloads
    DB_PATH=/app/data/db/amdl.db
    DB_DIR="$(dirname "$DB_PATH")"

    mkdir -p /app/data/tmp "$DB_DIR" "$WRAPPER_DIR"
    own_path /app/data "$CONFIG_DIR" "$CONFIG_PATH" \
        "$CONFIG_DIR/config.example.yaml" "$HOOKS_PATH"
    case "$DB_DIR" in
        "$DOWNLOADS_DIR" | "$DOWNLOADS_DIR"/*) ;;
        *) own_path "$DB_DIR" ;;
    esac
    own_path "$DB_PATH" "$DB_PATH-wal" "$DB_PATH-shm" "$DB_PATH-journal"
    own_tree "$DB_DIR/usertoken"
    own_tree /app/data/tmp
    own_tree "$WRAPPER_DIR"

    if [ -d "$DOWNLOADS_DIR" ] && ! gosu "$PUID:$PGID" test -w "$DOWNLOADS_DIR"; then
        echo "warning: $DOWNLOADS_DIR is not writable by $PUID:$PGID; give the host directory to that uid/gid (docs/deployment.md, Ownership)" >&2
    fi
    exec gosu "$PUID:$PGID" /app/amdl serve \
        --init "server.listen=$INIT_LISTEN" \
        --wrapper-dir "$WRAPPER_DIR" \
        --wrapper-bundle "$WRAPPER_BUNDLE" \
        "$@"
fi

exec /app/amdl serve \
    --init "server.listen=$INIT_LISTEN" \
    --wrapper-dir "$WRAPPER_DIR" \
    --wrapper-bundle "$WRAPPER_BUNDLE" \
    "$@"
