#!/usr/bin/env bash
set -euo pipefail

# Fast, deterministic 60fps UI preview & Before/After comparison runner for AMDL Desktop.
# Uses MyGo's native plugins/render (headless Vulkan/Metal/D3D11 GPU) + Recorder input
# events and feeds real frame sequences + exact click/trigger metadata directly into
# motion-player (and optionally motion-lint).

GO_BIN="${GO:-go}"
if [[ "$GO_BIN" == */* && "$GO_BIN" != /* ]]; then
  GO_BIN="$PWD/$GO_BIN"
fi
GO_BUILD_FLAGS_RAW="${GO_BUILD_FLAGS--trimpath}"
GO_BUILD_FLAGS_ARR=()
if [[ -n "${GO_BUILD_FLAGS_RAW//[[:space:]]/}" ]]; then
  read -r -a GO_BUILD_FLAGS_ARR <<< "$GO_BUILD_FLAGS_RAW" || true
fi

REMOTE=""
DATA_DIR=""
DEMO=false
BASE_REF=""
BEFORE_DIR=""
SCENES="queue-hero-to-detail,detail-to-queue-hero"
THEME="dark"
THEME_PRESET=""
QUERY=""
LANG_TAG="zh-Hans"
SIZE="1280x800"
SCALE="1"
FPS="60"
FRAMES="50"
TRIGGER="4"
FORMAT="png"
RENDERER="auto"
SUBMIT_URL=""
OUT_DIR=""
BEFORE_LABEL=""
AFTER_LABEL="After"
TITLE=""
RUN_LINT=false
STRICT_LINT=false
RUN_PLAYER=true
SKIP_TRIGGER_CHECK=false
PLAYER_SPEED="0.25"
PLAYER_MAX_WIDTH="1080"

usage() {
  cat <<'EOF'
Usage: scripts/ui-preview.sh [options]

Capture deterministic 60fps AMDL Desktop previews on GPU (via MyGo plugins/render)
and assemble a motion-player interactive HTML comparison player.

Data source (pick one; use --remote with a real isolated backend for visual delivery):
  --remote <addr>          Connect to a running amdl serve backend (e.g. 127.0.0.1:18080)
  --data <dir>             Use an isolated desktop data directory
  --demo                   Use in-memory demo backend (CI / smoke tests only)
  --submit <url>           Optional Apple Music URL to submit before capturing

Comparison:
  --base <git-ref>         Also build and capture <git-ref> as Before (in parallel!)
  --before-dir <dir>       Use an existing -preview output directory as Before
  --before-label <text>    Before badge label (default: "Before" or "Before (<ref>)")
  --after-label <text>     After badge label (default: "After")
  --title <text>           Player page title

Capture options:
  --scenes <list>          Comma-separated scenes (default: queue-hero-to-detail,detail-to-queue-hero)
                           Pass "list" to inspect registered scenes, or "all" for every scene.
  --theme <dark|light>     Appearance theme (default: dark)
  --theme-preset <id>      Built-in theme preset ID (e.g. default, album-glass)
  --query <term>           Catalog search query for search/album scenes (default: 迷跡波)
  --lang <bcp47>           UI language tag (default: zh-Hans)
  --size <WxH>             Logical DIP size (default: 1280x800)
  --scale <float>          Pixel scale factor (default: 1; pass 2 for 2x HiDPI inspection)
  --fps <float>            Capture FPS (default: 60)
  --frames <int>           Frames per scene (default: 50)
  --trigger <int>          0-based trigger frame index (default: 4)
  --format <png|jpg>       Frame image format (default: png)
  --renderer <auto|gpu|cpu> Render backend (default: auto)

Output & verification:
  --out <dir>              Output directory (default: /tmp/amdl-preview-<timestamp>)
  --lint                   Run motion-lint on every captured After scene
  --strict-lint            Fail motion-lint on WARN as well as FAIL (implies --lint)
  --no-player              Skip motion-player HTML generation
  --speed <float>          Default motion-player speed (default: 0.25)
  --max-width <px>         Max motion-player sprite width (default: 1080)
  --skip-trigger-check     Pass --skip-trigger-check to motion-player
  -h, --help               Show this help
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --remote) REMOTE="$2"; shift 2 ;;
    --data) DATA_DIR="$2"; shift 2 ;;
    --demo) DEMO=true; shift ;;
    --submit) SUBMIT_URL="$2"; shift 2 ;;
    --base) BASE_REF="$2"; shift 2 ;;
    --before-dir) BEFORE_DIR="$2"; shift 2 ;;
    --before-label) BEFORE_LABEL="$2"; shift 2 ;;
    --after-label) AFTER_LABEL="$2"; shift 2 ;;
    --title) TITLE="$2"; shift 2 ;;
    --scenes) SCENES="$2"; shift 2 ;;
    --theme) THEME="$2"; shift 2 ;;
    --theme-preset) THEME_PRESET="$2"; shift 2 ;;
    --query) QUERY="$2"; shift 2 ;;
    --lang) LANG_TAG="$2"; shift 2 ;;
    --size) SIZE="$2"; shift 2 ;;
    --scale) SCALE="$2"; shift 2 ;;
    --fps) FPS="$2"; shift 2 ;;
    --frames) FRAMES="$2"; shift 2 ;;
    --trigger) TRIGGER="$2"; shift 2 ;;
    --format) FORMAT="$2"; shift 2 ;;
    --renderer) RENDERER="$2"; shift 2 ;;
    --out) OUT_DIR="$2"; shift 2 ;;
    --lint) RUN_LINT=true; shift ;;
    --strict-lint) RUN_LINT=true; STRICT_LINT=true; shift ;;
    --no-player) RUN_PLAYER=false; shift ;;
    --speed) PLAYER_SPEED="$2"; shift 2 ;;
    --max-width) PLAYER_MAX_WIDTH="$2"; shift 2 ;;
    --skip-trigger-check) SKIP_TRIGGER_CHECK=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "ui-preview: unknown flag: $1" >&2; usage >&2; exit 1 ;;
  esac
done

PYTHON_BIN="python3"
if ! "$PYTHON_BIN" -c 'import sys' >/dev/null 2>&1; then
  if command -v python >/dev/null 2>&1 && python -c 'import sys' >/dev/null 2>&1; then
    PYTHON_BIN="python"
  fi
fi

now_ms() {
  "$PYTHON_BIN" -c 'import time; print(int(time.monotonic() * 1000))'
}

IS_WINDOWS_BASH=false
case "$(uname -s)" in
  MINGW*|MSYS*|CYGWIN*) IS_WINDOWS_BASH=true ;;
esac

to_host_path() {
  local p="$1"
  if [[ "$IS_WINDOWS_BASH" == "true" ]] && command -v cygpath >/dev/null 2>&1; then
    cygpath -m "$p"
  else
    printf '%s\n' "$p"
  fi
}

T_START="$(now_ms)"

ROOT_DIR="$(git rev-parse --show-toplevel)"

if [[ -z "$OUT_DIR" ]]; then
  OUT_DIR="/tmp/amdl-preview-$(date +%Y%m%d-%H%M%S)"
fi
mkdir -p "$OUT_DIR"
if [[ "$IS_WINDOWS_BASH" == "true" ]]; then
  OUT_DIR="$(cd "$OUT_DIR" && pwd -W)"
else
  OUT_DIR="$(cd "$OUT_DIR" && pwd)"
fi

TMP_BASE="${TMPDIR:-/tmp}"
TMP_BASE="${TMP_BASE%/}"
RUN_TMP_DIR="$(mktemp -d "${TMP_BASE}/amdl-preview-run.XXXXXX")"
RUN_TMP_HOST="$(to_host_path "$RUN_TMP_DIR")"
BASE_WT=""
cleanup() {
  if [[ -n "$BASE_WT" && -e "$BASE_WT" ]]; then
    git -C "$ROOT_DIR" worktree remove --force "$BASE_WT" >/dev/null 2>&1 || true
  fi
  rm -rf "$RUN_TMP_DIR"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

BIN_EXT=""
[[ "$IS_WINDOWS_BASH" == "true" ]] && BIN_EXT=".exe"
AFTER_BIN="$RUN_TMP_HOST/amdl-desktop-after${BIN_EXT}"
BEFORE_BIN="$RUN_TMP_HOST/amdl-desktop-before${BIN_EXT}"

build_bin() {
  local dir="$1"
  local out="$2"
  local flags=()
  local tags=""
  local i=0
  while [[ $i -lt ${#GO_BUILD_FLAGS_ARR[@]} ]]; do
    local arg="${GO_BUILD_FLAGS_ARR[$i]}"
    case "$arg" in
      -tags=*|--tags=*)
        local v="${arg#*=}"
        [[ -n "$v" ]] && tags="${tags:+${tags},}${v}"
        ;;
      -tags|--tags)
        if [[ $((i + 1)) -lt ${#GO_BUILD_FLAGS_ARR[@]} ]]; then
          i=$((i + 1))
          local v="${GO_BUILD_FLAGS_ARR[$i]}"
          [[ -n "$v" ]] && tags="${tags:+${tags},}${v}"
        fi
        ;;
      *)
        flags+=("$arg")
        ;;
    esac
    i=$((i + 1))
  done
  case ",${tags}," in
    *,mygo_nowebview,*) ;;
    *) tags="${tags:+${tags},}mygo_nowebview" ;;
  esac
  flags+=("-tags=${tags}")
  (cd "$dir" && "$GO_BIN" build "${flags[@]}" -o "$out" ./apps/desktop)
}

T_BUILD_START="$(now_ms)"
if [[ -n "$BASE_REF" ]]; then
  BASE_SHA="$(git -C "$ROOT_DIR" rev-parse --verify "${BASE_REF}^{commit}")"
  BASE_SHORT="${BASE_SHA:0:8}"
  if [[ -z "$BEFORE_LABEL" ]]; then
    BEFORE_LABEL="Before (${BASE_REF})"
  fi
  BASE_WT="$RUN_TMP_DIR/wt-${BASE_SHORT}-$$"
  git -C "$ROOT_DIR" worktree add --detach --quiet "$BASE_WT" "$BASE_SHA"
  build_bin "$ROOT_DIR" "$AFTER_BIN" &
  PID_A=$!
  build_bin "$BASE_WT" "$BEFORE_BIN" &
  PID_B=$!
  RC_A=0; wait "$PID_A" || RC_A=$?
  RC_B=0; wait "$PID_B" || RC_B=$?
  if [[ "$RC_A" -ne 0 || "$RC_B" -ne 0 ]]; then
    exit 1
  fi
else
  build_bin "$ROOT_DIR" "$AFTER_BIN"
fi
T_BUILD_END="$(now_ms)"

if [[ "$SCENES" == "list" ]]; then
  "$AFTER_BIN" -preview "$OUT_DIR" -preview-scenes list
  exit 0
fi

COMMON_FLAGS=(
  -preview-scenes "$SCENES"
  -preview-fps "$FPS"
  -preview-frames "$FRAMES"
  -preview-trigger "$TRIGGER"
  -preview-format "$FORMAT"
  -preview-renderer "$RENDERER"
  -size "$SIZE"
  -scale "$SCALE"
)
[[ -n "$REMOTE" ]] && COMMON_FLAGS+=(-remote "$REMOTE")
[[ -n "$DATA_DIR" ]] && COMMON_FLAGS+=(-data "$DATA_DIR")
[[ "$DEMO" == "true" ]] && COMMON_FLAGS+=(-demo)
[[ -n "$THEME" ]] && COMMON_FLAGS+=(-theme "$THEME")
[[ -n "$THEME_PRESET" ]] && COMMON_FLAGS+=(-preview-theme-preset "$THEME_PRESET")
[[ -n "$QUERY" ]] && COMMON_FLAGS+=(-preview-query "$QUERY")
[[ -n "$LANG_TAG" ]] && COMMON_FLAGS+=(-lang "$LANG_TAG")
[[ -n "$SUBMIT_URL" ]] && COMMON_FLAGS+=(-submit "$SUBMIT_URL")

AFTER_DIR="$OUT_DIR/after"
if [[ -z "$BASE_REF" && -z "$BEFORE_DIR" ]]; then
  AFTER_DIR="$OUT_DIR"
fi

run_desktop_bin() {
  local bin="$1"
  shift
  if [[ "$IS_WINDOWS_BASH" == "true" ]] && [[ -n "${DXGI_GPU_PREFERENCE:-}" ]] && [[ -f "$ROOT_DIR/.github/scripts/win-gpu-pref.mjs" ]] && command -v node >/dev/null 2>&1; then
    node "$(to_host_path "$ROOT_DIR/.github/scripts/win-gpu-pref.mjs")" "$bin" "$@"
  else
    "$bin" "$@"
  fi
}

T_CAP_START="$(now_ms)"
if [[ -n "$BASE_REF" ]]; then
  BEFORE_DIR="$OUT_DIR/before"
  if ! grep -q -- '-preview ' < <("$BEFORE_BIN" -help 2>&1); then
    echo "ui-preview: base ref ${BASE_REF} (${BASE_SHORT}) does not support -preview yet; pass --before-dir <dir> or compare against a base with -preview." >&2
    exit 2
  fi
  run_desktop_bin "$BEFORE_BIN" -preview "$BEFORE_DIR" "${COMMON_FLAGS[@]}" &
  PID_CAP_B=$!
  run_desktop_bin "$AFTER_BIN" -preview "$AFTER_DIR" "${COMMON_FLAGS[@]}" &
  PID_CAP_A=$!
  RC_CAP_B=0; wait "$PID_CAP_B" || RC_CAP_B=$?
  RC_CAP_A=0; wait "$PID_CAP_A" || RC_CAP_A=$?
  if [[ "$RC_CAP_B" -ne 0 || "$RC_CAP_A" -ne 0 ]]; then
    exit 1
  fi
else
  run_desktop_bin "$AFTER_BIN" -preview "$AFTER_DIR" "${COMMON_FLAGS[@]}"
fi
T_CAP_END="$(now_ms)"

MANIFEST_PATH="$AFTER_DIR/manifest.json"
if [[ -n "$BEFORE_DIR" ]]; then
  MANIFEST_PATH="$OUT_DIR/compare-manifest.json"
  "$PYTHON_BIN" - "$BEFORE_DIR/manifest.json" "$AFTER_DIR/manifest.json" "$MANIFEST_PATH" "${BEFORE_LABEL:-Before}" "$AFTER_LABEL" "$TITLE" "$PLAYER_SPEED" <<'PY'
import json, sys

before_path, after_path, out_path, before_label, after_label, title, speed_s = sys.argv[1:8]
with open(before_path, "r", encoding="utf-8") as f:
    before_m = json.load(f)
with open(after_path, "r", encoding="utf-8") as f:
    after_m = json.load(f)

before_by_id = {sc["id"]: sc for sc in before_m.get("scenes", [])}
merged_scenes = []
for sc in after_m.get("scenes", []):
    item = dict(sc)
    b = before_by_id.get(sc["id"])
    if b:
        item["before"] = b["after"]
    merged_scenes.append(item)

out = {
    "title": title or after_m.get("title") or "AMDL UI Preview — Before vs After",
    "beforeLabel": before_label,
    "afterLabel": after_label,
    "defaultSpeed": float(speed_s),
    "scenes": merged_scenes,
}
with open(out_path, "w", encoding="utf-8") as f:
    json.dump(out, f, ensure_ascii=False, indent=2)
PY
fi

T_PLAYER_MS=0
PLAYER_HTML="$OUT_DIR/player.html"
if [[ "$RUN_PLAYER" == "true" ]]; then
  if command -v motion-player >/dev/null 2>&1; then
    T_PLAYER_START="$(now_ms)"
    PLAYER_FLAGS=(
      --manifest "$MANIFEST_PATH"
      --speed "$PLAYER_SPEED"
      --max-width "$PLAYER_MAX_WIDTH"
      -o "$PLAYER_HTML"
    )
    [[ "$SKIP_TRIGGER_CHECK" == "true" ]] && PLAYER_FLAGS+=(--skip-trigger-check)
    motion-player "${PLAYER_FLAGS[@]}"
    T_PLAYER_END="$(now_ms)"
    T_PLAYER_MS=$((T_PLAYER_END - T_PLAYER_START))
  else
    echo "ui-preview: motion-player not found in PATH (frames + manifest written to $MANIFEST_PATH)" >&2
  fi
fi

T_LINT_MS=0
LINT_FAILURES=0
if [[ "$RUN_LINT" == "true" ]]; then
  if ! command -v motion-lint >/dev/null 2>&1; then
    echo "ui-preview: motion-lint not found in PATH" >&2
    exit 1
  fi
  T_LINT_START="$(now_ms)"
  for meta in "$AFTER_DIR"/*/meta.json; do
    scene_dir="$(dirname "$meta")"
    lint_out="$scene_dir/lint-artifacts"
    # Bash 3.2 treats an empty array as unbound under set -u.
    LINT_FLAGS=(--meta "$meta" --out-dir "$lint_out")
    [[ "$STRICT_LINT" == "true" ]] && LINT_FLAGS+=(--strict)
    echo "=== motion-lint: $(basename "$scene_dir") ==="
    if ! motion-lint "${LINT_FLAGS[@]}" "$scene_dir"; then
      LINT_FAILURES=$((LINT_FAILURES + 1))
    fi
  done
  T_LINT_END="$(now_ms)"
  T_LINT_MS=$((T_LINT_END - T_LINT_START))
fi

T_END="$(now_ms)"
BUILD_MS=$((T_BUILD_END - T_BUILD_START))
CAP_MS=$((T_CAP_END - T_CAP_START))
TOTAL_MS=$((T_END - T_START))

echo ""
echo "ui-preview [DONE] total=${TOTAL_MS}ms (build=${BUILD_MS}ms, capture=${CAP_MS}ms, player=${T_PLAYER_MS}ms, lint=${T_LINT_MS}ms, lint_failures=${LINT_FAILURES})"
echo "  manifest: $MANIFEST_PATH"
[[ -f "$PLAYER_HTML" ]] && echo "  player:   $PLAYER_HTML"
if [[ "$LINT_FAILURES" -gt 0 ]]; then
  exit 2
fi
