#!/usr/bin/env bash
set -euo pipefail

# Build AMDLShareExtension.appex (com.apple.share-services) on macOS using
# command-line tools (swiftc, lipo, actool/iconutil, codesign) without needing
# an Xcode project. The resulting bundle is ad-hoc signed with its App Sandbox
# entitlements so `mygo build` embeds it under Contents/PlugIns and preserves
# those entitlements when re-signing with Developer ID.

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
DESKTOP_DIR="$(cd "$SCRIPT_DIR/../.." && pwd)"

OUT=""
VERSION="0.0.0"
ARCHES=""
MIN_MACOS="13.0"

while [ $# -gt 0 ]; do
  case "$1" in
    --out)
      OUT="${2:-}"
      shift 2
      ;;
    --version)
      VERSION="${2:-}"
      shift 2
      ;;
    --arches)
      ARCHES="${2:-}"
      shift 2
      ;;
    *)
      echo "build.sh: unknown argument: $1" >&2
      exit 2
      ;;
  esac
done

if [ -z "$OUT" ]; then
  echo "build.sh: --out is required" >&2
  exit 2
fi

if [ "$(uname -s)" != "Darwin" ]; then
  echo "build.sh: building macOS Share Extension requires macOS" >&2
  exit 1
fi

VERSION="${VERSION#v}"
if [ -z "$VERSION" ]; then
  VERSION="0.0.0"
fi

if [ -z "$ARCHES" ]; then
  host_arch="$(uname -m)"
  case "$host_arch" in
    arm64|x86_64) ARCHES="$host_arch" ;;
    *) ARCHES="arm64" ;;
  esac
fi

WORK="$(mktemp -d "${TMPDIR:-/tmp}/amdl-share-ext.XXXXXX")"
cleanup() {
  rm -rf "$WORK"
}
trap cleanup EXIT

IFS=',' read -r -a raw_arches <<< "$ARCHES"
built_bins=()
seen_arches=()

for raw in "${raw_arches[@]}"; do
  case "$raw" in
    arm64) arch="arm64" ;;
    amd64|x86_64) arch="x86_64" ;;
    "") continue ;;
    *)
      echo "build.sh: unsupported macOS architecture: $raw" >&2
      exit 2
      ;;
  esac
  dup=0
  for s in "${seen_arches[@]+"${seen_arches[@]}"}"; do
    if [ "$s" = "$arch" ]; then
      dup=1
      break
    fi
  done
  if [ "$dup" -eq 1 ]; then
    continue
  fi
  seen_arches+=("$arch")

  bin_out="$WORK/AMDLShareExtension-$arch"
  xcrun swiftc \
    -O \
    -parse-as-library \
    -application-extension \
    -target "${arch}-apple-macos${MIN_MACOS}" \
    -framework AppKit \
    -framework Foundation \
    -framework UniformTypeIdentifiers \
    -Xlinker -e -Xlinker _NSExtensionMain \
    -o "$bin_out" \
    "$SCRIPT_DIR/ShareViewController.swift"
  built_bins+=("$bin_out")
done

if [ "${#built_bins[@]}" -eq 0 ]; then
  echo "build.sh: no valid architectures specified" >&2
  exit 2
fi

STAGE="$WORK/AMDLShareExtension.appex"
mkdir -p "$STAGE/Contents/MacOS" "$STAGE/Contents/Resources"

if [ "${#built_bins[@]}" -eq 1 ]; then
  cp "${built_bins[0]}" "$STAGE/Contents/MacOS/AMDLShareExtension"
else
  lipo -create "${built_bins[@]}" -output "$STAGE/Contents/MacOS/AMDLShareExtension"
fi
chmod 755 "$STAGE/Contents/MacOS/AMDLShareExtension"

# Compile the AMDL icon so the Share menu shows the app icon next to "AMDL".
ICON_KEYS=""
if [ -d "$DESKTOP_DIR/AppIcon.icon" ] && xcrun --find actool >/dev/null 2>&1; then
  icon_src="$WORK/AppIcon.icon"
  icon_out="$WORK/icon-out"
  cp -R "$DESKTOP_DIR/AppIcon.icon" "$icon_src"
  mkdir -p "$icon_out"
  if xcrun actool "$icon_src" \
      --compile "$icon_out" \
      --output-format human-readable-text \
      --platform macosx \
      --target-device mac \
      --minimum-deployment-target "$MIN_MACOS" \
      --app-icon AppIcon \
      --output-partial-info-plist "$icon_out/partial.plist" >/dev/null 2>&1 \
    && [ -f "$icon_out/Assets.car" ] \
    && [ -f "$icon_out/AppIcon.icns" ]; then
    cp "$icon_out/Assets.car" "$STAGE/Contents/Resources/Assets.car"
    cp "$icon_out/AppIcon.icns" "$STAGE/Contents/Resources/AppIcon.icns"
    ICON_KEYS=$'\t<key>CFBundleIconFile</key>\n\t<string>AppIcon.icns</string>\n\t<key>CFBundleIconName</key>\n\t<string>AppIcon</string>'
  fi
fi

if [ -z "$ICON_KEYS" ] && [ -f "$DESKTOP_DIR/icon.png" ] && command -v sips >/dev/null 2>&1 && command -v iconutil >/dev/null 2>&1; then
  iconset="$WORK/AppIcon.iconset"
  mkdir -p "$iconset"
  for sz in 16 32 128 256 512; do
    sz2=$((sz * 2))
    sips -z "$sz" "$sz" "$DESKTOP_DIR/icon.png" --out "$iconset/icon_${sz}x${sz}.png" >/dev/null
    sips -z "$sz2" "$sz2" "$DESKTOP_DIR/icon.png" --out "$iconset/icon_${sz}x${sz}@2x.png" >/dev/null
  done
  if iconutil -c icns "$iconset" -o "$STAGE/Contents/Resources/AppIcon.icns" >/dev/null 2>&1; then
    ICON_KEYS=$'\t<key>CFBundleIconFile</key>\n\t<string>AppIcon.icns</string>'
  fi
fi

# Render XML 1.0 Info.plist (MyGo reads Info.plist as XML off macOS as well).
VERSION="$VERSION" ICON_KEYS="$ICON_KEYS" python3 - "$SCRIPT_DIR/Info.plist.in" "$STAGE/Contents/Info.plist" <<'PY'
import os
import sys
from xml.sax.saxutils import escape

src, dst = sys.argv[1], sys.argv[2]
with open(src, "r", encoding="utf-8") as f:
    text = f.read()

version = escape(os.environ["VERSION"])
icon_keys = os.environ["ICON_KEYS"]
text = text.replace("__VERSION__", version)
if icon_keys:
    text = text.replace("__ICON_KEYS__", icon_keys)
else:
    text = text.replace("__ICON_KEYS__\n", "")

with open(dst, "w", encoding="utf-8") as f:
    f.write(text)
PY

plutil -lint "$STAGE/Contents/Info.plist" >/dev/null

# Ad-hoc sign with App Sandbox entitlements so `mygo build` preserves them
# via `--preserve-metadata=entitlements` when re-signing with Developer ID.
codesign --force --sign - \
  --entitlements "$SCRIPT_DIR/entitlements.plist" \
  "$STAGE"
codesign --verify --strict "$STAGE"

mkdir -p "$(dirname "$OUT")"
rm -rf "$OUT"
mv "$STAGE" "$OUT"
