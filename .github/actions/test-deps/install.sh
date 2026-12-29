#!/usr/bin/env bash
# A background apt worker. Publish the exit status atomically for the wait step.
set -eu
package=${1:?missing package}
apt_dir=${2:-/etc/apt}
prefix=${RUNNER_TEMP:?}/$package
trap 'echo "$?" > "$prefix.rc.tmp"; mv "$prefix.rc.tmp" "$prefix.rc"' EXIT
packages=("$package")
if [[ $package == fonts-noto-cjk ]] && ! command -v fc-list >/dev/null; then
  packages+=(fontconfig)
fi

deb_dir="$prefix-debs"
src_dir="$prefix-apt-sources"
mkdir -p "$src_dir" "$deb_dir/partial"
apt_opts=(
  -o Acquire::http::Timeout=15
  -o Acquire::https::Timeout=15
  -o Acquire::Retries=2
  -o Acquire::ForceIPv4=true
  -o Acquire::Languages=none
  -o Dpkg::Lock::Timeout=60
  -o Dir::Cache::archives="$deb_dir"
  -o APT::Keep-Downloaded-Packages=true
)

# Use only Ubuntu's sources, leaving the runner's mirror configuration intact.
src_args=()
if [ -f "$apt_dir/sources.list.d/ubuntu.sources" ]; then
  source_file="$src_dir/ubuntu.sources"
  cp "$apt_dir/sources.list.d/ubuntu.sources" "$source_file"
  src_args=(-o Dir::Etc::sourcelist=/dev/null -o Dir::Etc::sourceparts="$src_dir")
elif [ -f "$apt_dir/sources.list" ]; then
  source_file="$src_dir/sources.list"
  cp "$apt_dir/sources.list" "$source_file"
  src_args=(-o Dir::Etc::sourcelist="$source_file" -o Dir::Etc::sourceparts=-)
fi

apt_step() {
  local limit=$1
  shift
  timeout --verbose --kill-after=10 "$limit" sudo env DEBIAN_FRONTEND=noninteractive apt-get "${apt_opts[@]}" "${src_args[@]}" "$@"
}

for attempt in 1 2 3; do
  echo "=== $package install attempt $attempt ($(date -u +%H:%M:%SZ)) ==="
  case "$attempt" in
    1) update_limit=45; install_limit=90 ;;
    2) update_limit=60; install_limit=120; mirror=http://archive.ubuntu.com/ubuntu/ ;;
    3) update_limit=90; install_limit=150; mirror=http://us.archive.ubuntu.com/ubuntu/ ;;
  esac
  if [ "$attempt" -gt 1 ]; then
    timeout --kill-after=5 20 sudo dpkg --configure -a || true
    if [[ ${source_file:-} == *.sources ]]; then
      sed -i "/security\.ubuntu\.com/!s|^URIs:.*|URIs: $mirror|" "$source_file"
    elif [ -n "${source_file:-}" ]; then
      sed -i "/security\.ubuntu\.com/!s|https\?://[^ ]*/ubuntu/\?|$mirror|g" "$source_file"
    fi
  fi

  # Reuse the index from ffmpeg when available. A stale image or a failed
  # fetch forces an index refresh against the fallback mirror.
  if { [[ $package == fonts-noto-cjk && $attempt == 1 ]] || apt_step "$update_limit" update -q; } &&
    apt_step "$install_limit" install -y -q --no-install-recommends "${packages[@]}"; then
    exit 0
  else
    echo "$package install attempt $attempt failed (exit $?)" >&2
  fi
done
exit 1
