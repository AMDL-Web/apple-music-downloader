# Hook Recipes

> Type: reference

AMDL keeps third-party metadata lookups (MusicBrainz, Discogs) and heavy external
post-processing (`beets`, `rclone`, custom taggers) out of the core downloader and
passes authoritative Apple Music catalog and file metadata to `exec` hooks via stdin
JSON. See [automation.md](automation.md#job-hooks) for the full payload schema and
`hooks.yaml` storage boundary.

## Guidelines before writing a script

- **Consume stdin JSON** rather than parsing paths or titles. `items[].isrc`,
  `items[].adam_id`, `resource.upc`, and top-level `output_dirs` are already populated
  from SQLite with no extra Apple API calls.
- **Do not move or rename tracked audio files**. AMDL's library database and disk
  check track each file at its recorded path; use [Processing rules](processing-rules.md)
  to customize folder names, filenames, or tags derived from Apple metadata.
- **Write tags atomically** (temp file + replace, or tools like `mutagen` / `metaflac`
  that handle safe writes). On Unix, AMDL sends `SIGTERM` to the process group first
  and waits briefly before `SIGKILL` if a hook times out or the backend shuts down.
- **Chain ordered steps in one script**. Multiple matching `exec` entries run
  concurrently (up to 2 at once) with no ordering guarantee.
- **Set `timeout_seconds` and `skip_empty: true`** on heavy scripts. `exec` entries
  default to 30 seconds and allow up to `3600` seconds (1 hour) per attempt.

---

## 1. MusicBrainz `RELEASETYPE` tagger

Queries MusicBrainz by `resource.upc` (barcode) first and falls back to track
`items[].isrc`, writing `RELEASETYPE` (`Album`, `EP`, `Single`, `Live`, etc.) to
newly downloaded `.flac` and `.m4a` files. Requires Python 3 and `mutagen`
(`pip install mutagen`).

`hooks.yaml`:

```yaml
entries:
  - name: "musicbrainz-releasetype"
    type: "exec"
    events: ["job_finished"]
    job_types: ["album"]
    skip_empty: true
    timeout_seconds: 180
    command: "/opt/amdl/hooks/mb-releasetype.py"
```

`/opt/amdl/hooks/mb-releasetype.py`:

```python
#!/usr/bin/env python3
"""Write MusicBrainz RELEASETYPE tags for completed tracks using UPC / ISRC."""

import json
import os
import signal
import sys
import time
import urllib.parse
import urllib.request
from mutagen.flac import FLAC
from mutagen.mp4 import MP4, MP4FreeForm

USER_AGENT = "amdl-hook-releasetype/1.0 (https://github.com/AMDL-Web/apple-music-downloader)"
STOP = False


def _on_term(_signum, _frame):
    global STOP
    STOP = True


signal.signal(signal.SIGTERM, _on_term)


def mb_get(path: str) -> dict:
    req = urllib.request.Request(
        "https://musicbrainz.org/ws/2/" + path,
        headers={"User-Agent": USER_AGENT, "Accept": "application/json"},
    )
    with urllib.request.urlopen(req, timeout=15) as resp:
        return json.loads(resp.read().decode("utf-8"))


def lookup_release_types(upc: str, isrcs: list[str]) -> list[str]:
    if upc:
        q = urllib.parse.quote(f"barcode:{upc}")
        data = mb_get(f"release/?query={q}&fmt=json&limit=1")
        releases = data.get("releases") or []
        if releases:
            rg = releases[0].get("release-group") or {}
            types = [t for t in [rg.get("primary-type"), *(rg.get("secondary-types") or [])] if t]
            if types:
                return types
        time.sleep(1.1)  # respect MusicBrainz 1 req/s rate limit

    for isrc in isrcs[:3]:
        if STOP:
            return []
        q = urllib.parse.quote(f"isrc:{isrc}")
        data = mb_get(f"recording/?query={q}&fmt=json&limit=1")
        recs = data.get("recordings") or []
        if recs:
            for rel in recs[0].get("releases") or []:
                rg = rel.get("release-group") or {}
                types = [t for t in [rg.get("primary-type"), *(rg.get("secondary-types") or [])] if t]
                if types:
                    return types
        time.sleep(1.1)
    return []


def write_release_type(path: str, types: list[str]) -> None:
    ext = os.path.splitext(path)[1].lower()
    if ext == ".flac":
        audio = FLAC(path)
        audio["RELEASETYPE"] = types
        audio.save()
    elif ext == ".m4a":
        audio = MP4(path)
        audio["----:com.apple.iTunes:RELEASETYPE"] = [
            MP4FreeForm(t.encode("utf-8")) for t in types
        ]
        audio.save()


def main() -> int:
    payload = json.load(sys.stdin)
    completed = [
        it for it in (payload.get("items") or [])
        if it.get("status") == "completed" and it.get("output_path")
    ]
    if not completed:
        return 0

    upc = (payload.get("resource") or {}).get("upc", "")
    isrcs = [it["isrc"] for it in completed if it.get("isrc")]
    types = lookup_release_types(upc, isrcs)
    if not types:
        return 0

    for item in completed:
        if STOP:
            break
        path = item["output_path"]
        if os.path.isfile(path):
            write_release_type(path, types)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
```

---

## 2. Import completed album folders into `beets`

The `album` filter includes selected tracks. A successful run may have saved
just one song. Check the album record’s coverage before requiring a full release.

Imports each completed directory in-place (`--nocopy --nomove`) so AMDL's library
paths remain valid while `beets` indexes and tags your collection. Note that
`output_dirs` can reflect partial runs (single-track adds or multi-codec slots), so
use non-interactive mode.

`hooks.yaml`:

```yaml
entries:
  - name: "beets-import"
    type: "exec"
    events: ["job_finished"]
    job_types: ["album"]
    skip_empty: true
    timeout_seconds: 600
    command: "/opt/amdl/hooks/beet-import.sh"
```

`/opt/amdl/hooks/beet-import.sh`:

```sh
#!/bin/sh
set -eu

# Read unique completed directories from stdin JSON (requires jq).
dirs=$(jq -r '.output_dirs[]?' )
[ -n "$dirs" ] || exit 0

printf '%s\n' "$dirs" | while IFS= read -r dir; do
    [ -d "$dir" ] || continue
    beet import --quiet --nocopy --nomove "$dir"
done
```

---

## 3. Mirror completed folders to cloud storage with `rclone`

Copies each completed output directory to a remote `rclone` target while preserving
its path relative to your downloads library root.

`hooks.yaml`:

```yaml
entries:
  - name: "rclone-archive"
    type: "exec"
    events: ["job_finished"]
    skip_empty: true
    timeout_seconds: 1800
    command: "/opt/amdl/hooks/rclone-sync.sh"
```

`/opt/amdl/hooks/rclone-sync.sh`:

```sh
#!/bin/sh
set -eu

LIBRARY_ROOT="/data/downloads/library"
REMOTE="mycloud:music-archive"

jq -r '.output_dirs[]?' | while IFS= read -r dir; do
    [ -d "$dir" ] || continue
    case "$dir" in
        "$LIBRARY_ROOT"/*)
            rel=${dir#"$LIBRARY_ROOT"/}
            rclone copy --transfers 4 "$dir" "$REMOTE/$rel"
            ;;
    esac
done
```

---

## 4. Stream live progress and verified file updates with `jsonl_v1`

Set `protocol: "jsonl_v1"` on an `exec` entry so AMDL displays live progress in the
Desktop queue, Web Console, and SSE stream while the script runs, and applies
server-verified `file_updates` (such as clearing or marking `alac_damage`) once the
script exits `0`. See [automation.md](automation.md#command-output) for the wire
contract and size limits.

`hooks.yaml`:

```yaml
entries:
  - name: "verify-and-report"
    type: "exec"
    protocol: "jsonl_v1"
    events: ["job_finished"]
    job_types: ["album"]
    skip_empty: true
    timeout_seconds: 180
    command: "/opt/amdl/hooks/verify-jsonl.py"
```

`/opt/amdl/hooks/verify-jsonl.py`:

```python
#!/usr/bin/env python3
"""Stream jsonl_v1 progress and structured notices for completed tracks."""

import json
import os
import sys


def emit(obj: dict) -> None:
    print(json.dumps(obj, ensure_ascii=False), flush=True)


def main() -> int:
    payload = json.load(sys.stdin)
    completed = [
        it for it in (payload.get("items") or [])
        if it.get("status") == "completed" and it.get("output_path")
    ]
    if not completed:
        return 0

    notices = []
    total = len(completed)
    for idx, item in enumerate(completed, 1):
        path = item["output_path"]
        emit({
            "type": "progress",
            "current": idx,
            "total": total,
            "message": f"Checked {os.path.basename(path)}",
        })
        if not os.path.isfile(path):
            notices.append({
                "level": "warn",
                "item_id": item.get("item_id", ""),
                "message": "Output file missing on disk",
            })

    emit({
        "type": "result",
        "summary": f"Checked {total} track(s)",
        "notices": notices,
    })
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
```
