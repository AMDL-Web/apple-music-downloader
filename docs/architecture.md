# Architecture

> Type: reference

How the server (`amdl serve` in `apps/amdl`, which runs `internal/server#Run`) and the shared Go core under `internal/` are put
together, and the rules each layer keeps. See [Repository layout](#repository-layout) and
[Reading map](#reading-map) below for where to start reading. When this page and
the code disagree, the code wins and this page gets fixed in the same commit. Breaking
changes against 1.x are listed in [Upgrading to 2.0](upgrading-to-2.0.md).

## 1. Process and lifecycle

`amdl serve` only reads the config paths from its flags or the environment, mounts the console and
calls `internal/server#Run`; `internal/local#Backend` calls it with its own `net.Listener` for
the desktop app's standalone mode and `amdl --server embedded`. In `Run`, every deferred close runs on every exit path, and a startup
failure is returned and logged; the binary turns it into exit status 1. `Run` builds the
components, starts them, and when its context ends (SIGINT or SIGTERM for the binary) or
the HTTP server fails, stops them in this order
(`internal/server#shutdownSteps`; the binary ignores SIGHUP):

1. HTTP: stop accepting connections and end every SSE stream at once
   (`internal/api#Server.EndStreams`, so a connected client never holds the drain;
   EventSource reconnects and resumes from `Last-Event-ID`), give ordinary requests a
   short drain, then cancel the base context of whatever is still running.
2. Stop and wait for background services, including library watchers, the
   catalog token refresher and the automatic media CDN worker.
3. Job manager: cancel workers with the cause `jobs.ErrShutdown`. A job interrupted by
   shutdown is **not** cancelled: it stays `running` in the database, keeps its items
   and resume checkpoints, emits no terminal event and fires no hook.
   The next start requeues it through recovery (`job_recovered`).
4. Downloader background work (motion-artwork backfill): wait.
5. Hook dispatcher: stop retries at once, drain running attempts, then cancel what is
   still running (each records `hook_failed`).
6. Native Apple Music engine (`internal/wrapper`), then store: close.

Each step waits at most its own named timeout and then logs and moves on, so a stuck
component cannot keep the process alive. The timeouts add up to about 105 s;
`deploy/docker-compose.yml` sets `stop_grace_period: 2m` above that, and a test in
`internal/server` fails when the sum outgrows it.

Every long-lived component has the same shape: a constructor that does no I/O, a
`Start` that owns its goroutines or a blocking `Run(ctx)` that the caller runs on its
own goroutine, and a `Shutdown(ctx)` or `Wait(ctx)` (or `Run` itself) that returns only
after they exit or its deadline passes. Nothing outlives `Store.Close` unless its shutdown
step timed out, which is logged as "gave up waiting during shutdown"; a job such a worker
was running stays `running` and resumes on the next start.

## 2. Packages

Products live under `apps/`; `internal/` is the core they share. Package import
boundaries below are enforced mechanically by `tools/repocheck/arch_test.go`.
`amdl serve` hands the console's handler to `internal/server#Options`, which
passes it on through `internal/api#Deps`, and the API leaves `/` and `/console/` out when it gets none.

| Package | Owns | Must not |
| --- | --- | --- |
| `internal/api` | HTTP: route table, handlers per resource, JSON and error envelope, SSE | hold business state |
| `apps/console` | the embedded web console (static files + handler) | call anything but the public `/api/v1`; be imported by `internal/` |
| `internal/jobs` | admission, queue, workers, terminal-state rules, hook dispatch trigger | know about HTTP |
| `internal/media` | the per-track pipeline: select, fetch, decrypt, remux, tag, finalize; simulate backend | write job rows except through `jobs.Reporter` |
| `internal/applemusic` | amp-api, the web-player token, catalog and library reads | fail a job because an optional read (motion artwork, a playlist track's album enrichment, a library cover) failed |
| `internal/wrapper` | in-process native Apple Music adapter backed by `amcore-hiro-go` (account login/2FA, device slots, subscription status, Hi-Res manifests, FairPlay content keys) plus optional decrypt-only remote wrapper (`wrapper-lite` / `wrapper-manager`) fallback with local-first storefront routing, and the decrypt sessions used by `internal/media` | |
| `internal/db` | SQLite schema, versioned migrations, queries | contain business rules |
| `internal/domain` | shared types, enums and event type constants | import internal packages other than `internal/config` |
| `internal/events` | in-process wake signals for streams | carry events (subscribers re-read the store) |
| `internal/config` | SQLite-backed layered config store, optional partial `config.yaml` and `AMDL_*` env overrides, validation | |
| `internal/hooks` | webhook/exec hook execution, SQLite webhook persistence, read-only `exec` hooks from `hooks.yaml` | |
| `internal/hookpreset` | the services a webhook can be built for and the request each documents | import other internal packages |
| `internal/librarysync` | the library watcher | |
| `internal/usertoken` | which media-user-token the backend uses: read on demand from the in-process native engine (`amcore-hiro-go`), plus optional per-account manual overrides in `usertoken/` | log or return the token |
| `internal/logging` | slog setup, in-memory ring buffer, log subscriptions | |
| `internal/limits` | semaphores and the Apple request gate | |
| `internal/ids` | random IDs (`job_<32 hex>`, `item_<32 hex>`) | |
| `internal/buildinfo` | version, commit, build date (ldflags), process start time | |
| `internal/sysproc` | how external commands start (no console window on Windows, background process detaching) and Linux cgroup memory-limit detection for `GOMEMLIMIT` | |
| `internal/client` | the Go client of `/api/v1`: typed requests, playback RPC, SSE with a silence watchdog, followers that resume the job list or one job | import a product, the server or its playback implementation |
| `internal/progress` | the clients' stage weights, stage bar, album bar and remaining-time estimate, kept equal to the console's by a test | |
| `internal/format` | sizes, durations, rates and quality labels the clients show, and which qualities a download asks between | |
| `internal/capability` | the one table of client capabilities (CLI command, MCP tool, safety) and the operations parsed from the embedded spec | hold behaviour; a capability without an operation runs in its client |
| `internal/demo` | a made-up backend held in memory behind an `http.RoundTripper`, for the products' browser demos | open a port or reach anything outside the process |
| `internal/local` | the backend run inside a client's process (the desktop app, `amdl --server embedded`): its directories, its config, and the runtime file that lets a second client find it, and the lock that keeps one backend per data directory | |
| `internal/playerrpc` | typed playback service, method signatures and wire types shared by the backend, remote desktop and browser Wasm | depend on the backend or audio engine |
| `internal/accounts` | syncs the SQLite `accounts` table with the in-process native engine and feeds `internal/usertoken` | |
| `internal/alacrepair` | vendor-neutral HTTP v2 challenge-response client and four local verification gates for lossless ALAC escape-frame repair | |
| `internal/applelibrary` | per-account background sync of Apple Music library albums, songs, playlists, and artists into SQLite | |
| `internal/browsernet` | browser Wasm fetch/Wisp transport adapters for standalone browser builds | |
| `internal/browserturn` | cooperative JS event-loop yielding for long Wasm tasks (`js` build tag) | |
| `internal/cloudprobe` | audio format probing and metadata inspection for Cloud Library uploads | |
| `internal/cloudupload` | Apple Music iCloud Music Library upload, cross-region transfer, durable deduplication ledger, and cloud track editing | |
| `internal/credstore` | atomic local credential storage with platform-specific file locking | |
| `internal/drm` | remote decrypt-only backend credential registry, probing, and verification | |
| `internal/ext4` | read-only single-file reader for legacy ext4 wrapper images during migration | |
| `internal/flacprobe` | header-only FLAC stream/metadata validation shared across `internal/jobs` and `internal/media` | |
| `internal/fontpack` | SHA-256-verified on-demand installation and serving of optional CJK/JP font packs | |
| `internal/mvstream` | music-video HLS/fMP4 stream probing and delivery helpers | |
| `internal/outputrule` | portable JSON processing rules, conditions, presets, evaluation, and test runner | |
| `internal/pathformat` | Wasm-safe path template expansion and filename sanitization shared by downloader and Desktop preview | |
| `internal/themes` | custom theme and wallpaper asset persistence and serving | |
| `internal/upgrade` | optional major-upgrade migration registry (`faststart-m4a-v1`, `alac-to-flac-v1`, `alac-remote-repair-v1`), header scans, and background execution | |
| `internal/wasmconsole` | SHA-256-verified on-demand installation and serving of the optional `/wasm/` console bundle | |
| `internal/webplayer` | backend implementation of the playback service: stream resolution, lyrics, credits, motion artwork and opt-in listening history via the SDK | serve or relay audio bytes |

### 2.1 Native Apple Music engine and decryption

The backend embeds [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) directly in
process via `internal/wrapper#Client` (`internal/wrapper#Open`) with zero external wrapper
daemon, QEMU guest, or `native-lite` runtime. `internal/accounts` reads accounts directly
from the native manager; `internal/usertoken` reads each account's `media-user-token`
directly from the native session cache (`session.json`). What the native engine supplies:

- **FairPlay keys (`Key`)**: for each FairPlay `skd://` key URI, `amcore-hiro-go` performs
  SPC v2 / CKC acquisition directly against Apple's FPS endpoint and returns a
  hardware-accelerated AES-128-CBC content key (`amcore-hiro-go/fairplay`). Keys are cached
  in memory and on disk (`KeyStore` under `keys/`) across jobs and restarts, and sample
  decryption runs directly inside this process bounded only by CPU cores.
- **Device manifests (`M3U8`)**: fetched via native `subPlaybackDispatch` for Hi-Res ALAC
  and codecs absent from catalog `enhancedHls`, with single-flight deduplication and LRU
  caching across tracks.
- **AMP tokens, lyrics & subscriptions**: `Media-User-Token` is exchanged natively via
  signed-actions `/apiToken` → `createMusicToken` and persisted in `session.json`, with
  automatic refresh on 401/403. Lyrics use `amp-api` directly via
  `internal/media#playbackClient` with automatic fallback to `amcore.Manager.Lyrics` on
  token refresh. Subscription status and Apple's 10-device remote slots are exposed via
  `/api/v1/accounts/{account_id}/subscription` and `/api/v1/accounts/{account_id}/devices`.
- **Account login, 2FA & status**: the `/api/v1/wrapper/*` endpoints (`status`, `login`,
  `login/{login_id}/2fa`, `logout`) execute directly inside `amcore.Manager` (up to 10
  accounts, always reporting `login_supported: true` and `ready: true`). Passwords are
  held only in memory during authentication and never written to disk.

Concurrency pools and Hi-Res manifest rules are in
[Download pipeline](download-pipeline.md#concurrency) and
[Configuration](configuration.md#catalog-tokens-and-the-hi-res-manifest); the earlier
1.x→2.0 migration history is in [Upgrading to 2.0](upgrading-to-2.0.md#wrapper).

### 2.2 Playback

The native desktop app (local and remote modes) and the optional `/wasm/`
console use the same `amcore-hiro-go/player` SDK for the playback queue and
audio engine. It runs in the desktop process or in the browser. The host
connects the UI and audio output directly to the SDK, with no player subprocess,
IPC or loopback media server. The SDK owns the clock, prefetch, decoding,
resampling and transitions. The browser adapter unlocks Web Audio on a user
gesture and streams stereo PCM to the SDK’s bundled AudioWorklet. No browser
queue predicts the next song independently.

With the embedded backend, Desktop can open completed downloads directly from
disk and resolve streams in process. When connected to `amdl serve`, Desktop
and the Wasm console use [POST `/api/v1/rpc/player`](api.md#player) for stream
resolution, metadata and opt-in listening history. The client fetches audio
directly from Apple’s CDN; `amdl serve` does not relay it.

## 3. HTTP API conventions

All JSON endpoints live under `/api/v1`; 2.0 keeps that prefix and sets the spec's
`info.version` to the release version. The contract is `internal/api/openapi.yaml`;
the route table in `internal/api` and the spec are checked against each other in both
directions by a test. The server does not serve the spec, and it sends no CORS headers:
the console, served from the same origin, is the one browser client.

### 3.1 Errors

Every non-2xx JSON response is

```json
{"error": {"code": "job_not_found", "message": "job job_… not found", "details": {}}}
```

`code` is a stable snake_case identifier from the `ErrorCode` enum in the spec (Go:
constants in `internal/api`). `message` is for humans and may change. `details` is
optional and code-specific: the batch body for a submit that accepted nothing, `{"keys":
[…]}` for a rejected config write. Unknown routes under `/api/` answer
`route_not_found` with the same envelope; a path that exists with other methods answers
`405 method_not_allowed` with an `Allow` header (computed from the route table, since
`http.ServeMux` writes its own plain-text 404/405 before any handler runs). The one
non-envelope error is the `503` of `GET /health`, which keeps its `HealthResponse` body
(`{"status": "degraded", "database_error": "…"}`) because monitors read it.

| Status | Codes |
| --- | --- |
| 400 | `invalid_request` (query/body validation, a malformed stream cursor), `invalid_json` |
| 401 | `authentication_failed`, `session_expired`, `reauth_required` |
| 404 | `route_not_found`, `job_not_found`, `login_not_found`, `account_not_found`, `resource_not_found` |
| 405 | `method_not_allowed` |
| 409 | `job_active`, `job_not_retryable`, `duplicate_active`, `already_logged_in`, `login_pending`, `account_limit_reached`, `device_limit_reached`, `run_active`, `main_not_done`, `quality_present`, `check_running` |
| 413 | `request_too_large` |
| 422 | `invalid_overrides`, `config_key_not_mutable`, `invalid_config`, `no_urls_accepted` |
| 429 | `upstream_rate_limited` |
| 500 | `internal_error`, `store_error` |
| 501 | `login_unsupported` (kept in the enum for compatibility; always supported by the in-process engine) |
| 502 | `upstream_error` |
| 503 | `queue_full`, `wrapper_unavailable`, `feature_unavailable` |
| 504 | `upstream_timeout` (Apple login or catalog timeout) |

`feature_unavailable` comes only from `GET /logs` and `GET /logs/stream`: `logging.buffer_size`
is `0`, so no log history is kept. Every other dependency in `internal/api#Deps` is
required, and the process does not start without it. The album, lookup and search answers
read the records for their `resource` marks and stat no file.

Per-URL submit results keep the coarse `status` enum (`accepted`, `pending`,
`already_downloaded`, `invalid`, `duplicate_in_request`, `duplicate_active`, `queue_full`,
plus `error` for a server-side failure) and carry the detail in `results[].error`
(`{code, message, details?}`). The codes are the spec's `SubmitErrorCode` enum: with
`invalid`, `invalid_url`, `unsupported_input`, `decryptor_unavailable` (for a storefront
no active account or remote wrapper serves, `details` carries the storefront and the supported
ones) and `invalid_configuration`; with the status of the same name,
`duplicate_in_request`, `duplicate_active` and `queue_full`; with `error`, `store_error`
and `internal_error` (the validator failed unexpectedly).
`POST /downloads` answers `202` with the batch body when at least one URL was accepted.
When none was, it answers `500 store_error` if any rejection was a store failure,
`500 internal_error` if the only server-side failures came from the validator (the
client should retry either), and `422 no_urls_accepted` otherwise; the batch body is in
`error.details` in every case.

### 3.2 Jobs

- Counters are disjoint and always present: `total_items`, `completed_items` (written by
  this job), `skipped_items` (already at the slot's path, or `unavailable`), `failed_items`,
  `cancelled_items`.
  `total_items` is stored when the input resolves; the other four are always derived
  from `run_items` by one store query, including when the manager decides the terminal
  status at finalize. There are no stored per-status counter columns. `done_items` and
  the legacy `force` flag are gone, and so is `force_overwrite`: a reset of the record
  downloads again (`download.overwrite_existing` only replaces a file a download finds at
  its path).
- `started_at` is set when a worker first starts the current run and kept across
  recovery after a restart; a retry starts a new run and clears it, with `finished_at`.
  `finished_at` is set on the terminal transition. So `finished_at - started_at` is the
  wall time of the last run, including any restart in the middle of it. Both are
  RFC 3339 or absent.
- A user cancel marks every non-terminal item `cancelled`, persisted with a
  non-cancelled context; for a queued job (a recovered one can carry rows from the
  interrupted run) that happens in one write before the terminal one, so the terminal
  event and hook count them. A shutdown leaves items as they are so recovery can resume
  them.
- Queued jobs start in run order: a worker that frees up claims the queued job with the
  lowest `queue_order` (`internal/jobs#Manager.claimNext`). A new or retried job goes
  last, `POST /downloads/{id}/move` changes a queued job's place
  (`internal/db#Store.MoveQueuedJob`), and recovery puts the jobs a restart interrupted
  ahead of the queued ones.
- A panic while processing a job fails that job with `internal error: panic: <value>`
  (retryable); the stack is logged and the worker keeps running.
- `GET /downloads` and `GET /downloads/{id}` return `event_cursor`: pass it as
  `?cursor=` (or `Last-Event-ID`) to the matching stream. It is read before the
  snapshot, so resuming from it never skips an event.

### 3.3 Events and streams

- An event is `{id, job_id, item_id?, type, phase?, message?, payload?, created_at}`.
  `payload` is a JSON **object**, not a string. Event types are the constants in
  `internal/domain` and the `EventType` enum in the spec.
- Streams are Server-Sent Events only. There are no WebSocket twins.
- Every stream resumes from `Last-Event-ID` or `?cursor=<id>`; the header wins when both
  are present. A malformed cursor is `400 invalid_request`.
- Every stream sends `X-Accel-Buffering: no` and a `: keepalive` comment every 15 s.
  That comment interval is separate from the store re-drain ticker that bounds latency
  when a wake signal is dropped; keep both.
- `GET /downloads/events`: named events `download_upserted` / `download_deleted`, `id`
  = event id, `data` = `{type, job?, job_id?, event_id, status_counts}`.
- `GET /downloads/{id}/events`: named event = event type, `id` = event id. When the job
  is terminal and the client has everything, the server answers **204 No Content**,
  which makes `EventSource` close without reconnecting. A browser reports any non-200
  as a generic `error`, so a client that sees its stream close refetches the job to tell
  "finished" from "broken".
- `GET /logs` and `GET /logs/stream` page with `cursor` (log sequence) as well; the list
  returns `next_cursor`. With `logging.buffer_size: 0` both answer
  `503 feature_unavailable`; `buffer_size` is a restart key, so the API decides this
  once, in `internal/api#New`.
- Only milestone events reach the overview feed. `item_progress` events are kept while a
  job runs and pruned when it finishes.

### 3.4 Config

- `GET /config` returns the in-memory snapshot and has no side effects.
- `POST /config/reload` re-reads the optional `config.yaml` override file and refreshes
  `locked_keys`; the response is the same shape as `GET`, with `reload_error` set if the
  file is invalid (the previous snapshot stays).
- `PUT /config` validates against active overrides (`config.yaml` / `AMDL_*` / CLI flags)
  and persists unlocked keys into SQLite (`amdl.db`) without modifying `config.yaml`.

### 3.5 System and stats

- `GET /system`: build info, uptime, simulate flag, job/queue capacity,
  pool sizes, free space of `downloads_dir` and `temp_dir`.

  ```json
  {"version": "v2.x.y", "commit": "68ff4e62", "build_date": "2026-12-19T05:30:00Z",
   "go_version": "go1.27.5", "os": "linux", "arch": "amd64",
   "started_at": "2026-12-19T06:00:05Z", "uptime_seconds": 3600,
   "simulate": false, "motion_artwork_enabled": true,
   "jobs": {"workers": 16, "active": 1, "queue_depth": 0, "queue_capacity": 256, "recovery_backlog": 0},
   "pools": {"downloads": 16, "decrypts": 32, "wrapper_requests": 4},
   "storage": [{"name": "downloads_dir", "path": "data/downloads", "free_bytes": 1, "total_bytes": 2},
               {"name": "temp_dir", "path": "data/tmp", "error": "statfs data/tmp: no such file or directory"}]}
  ```

  `version`, `commit` and `build_date` are stamped by `-ldflags -X` into
  `internal/buildinfo` (the Makefile from git, the Dockerfile from the `VERSION`,
  `COMMIT` and `BUILD_DATE` build args that the image workflows pass). Without the
  stamp `version` is `dev`, and `commit`/`build_date` come from the VCS settings that
  `go build` records in a git checkout (`build_date` is then the commit time), or stay
  empty. No secret is returned. `jobs` comes from `internal/jobs#Manager.QueueStats`; `workers`
  and `pools` are startup values.
  `storage` comes from OS-specific disk-space checks (`internal/api/diskspace_*.go` on
  Linux, macOS, Windows, and FreeBSD); when a directory cannot be inspected, its entry
  carries `error` instead of the byte counts. Release binaries target Linux, macOS, and
  Windows on both `amd64` and `arm64`; release container images target Linux `amd64` and
  `arm64`.
- `GET /stats?days=N` (1-90, default 14; anything else is `400 invalid_request`).
  `totals` and `codecs` cover every retained job; `daily` and `hooks` cover the last
  `days` UTC calendar days, today included. `daily` has exactly `days` entries, oldest
  first, with zeros for a day without activity: a track counts on the day of its last
  `item_completed` event (its `file_size` is the day's `bytes_written`), a job once per
  `job_finished` or `job_failed` event. `hooks` groups `hook_succeeded`/`hook_failed`
  events by hook name. The numbers cover jobs that still exist, since deleting a job
  deletes its items and events. The window queries use the `run_events(type,
  created_at)` index (`internal/db#Store.Stats`). A result is cached for
  30 s per `days` value (`statsCacheTTL` in `internal/api`); `generated_at` says when it
  was computed.

  ```json
  {"generated_at": "2026-10-28T13:00:00Z", "days": 14,
   "totals": {"jobs": 12, "tracks_completed": 210, "tracks_skipped": 4, "tracks_failed": 1,
              "bytes_written": 9876543210, "duration_ms": 52000000},
   "daily": [{"date": "2026-10-28", "tracks_completed": 21, "bytes_written": 987654321,
              "jobs_completed": 1, "jobs_failed": 0}],
   "codecs": [{"codec": "alac", "bit_depth": 24, "sample_rate": 96000, "tracks": 120}],
   "hooks": [{"name": "notify", "succeeded": 10, "failed": 1, "last_failed_at": "2026-10-28T09:15:00Z"}]}
  ```

## 4. Storage

- Schema changes are a version map of migrations gated by `PRAGMA user_version`.
  Migration 1 brings any 1.x database to the final 1.x schema: it runs, once,
  everything 1.x ran on every open (`CREATE TABLE IF NOT EXISTS`, the column backfills,
  progress backfill, timestamp normalization). After that, `Open` does nothing
  schema-shaped.
- Migration 6 (1 → 6) is the 2.0 schema: records (`albums`, `tracks`, `playlists`,
  `playlist_tracks`), per-slot `files`, `runs` / `run_items` / `run_events` (the 1.x
  jobs tables plus a record reference, trigger, priority and plan), `pending_adds`,
  `resource_sources`, `deleted_resources`, `check_runs` and the Apple library cache.
  It imports the 1.x jobs tables in the same transaction (`internal/db#import1x`) and
  drops them. Versions 2 to 5 belonged to the release candidates; `Open` refuses them.
- Migrations 7 through 22 evolve the 2.x schema incrementally (v7–v9 multi-account and
  backfills, v10 indexes and `runs.scope`, v11 `alac_damage`, v12 `codec_fallback`, v13
  SQLite SSOT `runtime_config` / `config_meta` / `webhook_hooks`, v14 `accounts.enabled`
  per-account master switch, v15 ordered `output_rules` and the `files.path_fold` index,
  v16 first-class `music_videos` records and track `kind`, v17 `run_items.quality_label`
  and track `artwork_url`, v18 composite Apple library ordering index, v19 materialized
  `activity_at` columns with trigger synchronization, v20 `uploaded` flags on Apple
  library items and playlist tracks, v21 Cloud Library `cloud_account_state`,
  `cloud_jobs`, `cloud_job_items`, and `cloud_upload_ledger` tables, and v22
  `files.replace_pending`). A confirmed replacement stays with its file slot
  while the queue is full or paused. Existing slots start without permission
  to replace a file. Before upgrading a database, `Open` writes an automatic
  backup (`amdl.db.v<N>.bak`).
- Migrations preserve every row of user data (runs, items, milestone events, records,
  files, the library-sync anchor). A test builds a database from the frozen 1.x schema
  SQL, inserts rows, migrates, and asserts the counts per table, that every row
  survived, and that migration 1 changed nothing on a database that was already
  current.
- Timestamps are fixed-width UTC text so lexical order is time order.

## 5. Output paths

Songs, albums and artists share one library layout, `download.library_path_format`:
a track lands at one path per slot whichever link downloads it, and its album record
says whether it is downloaded, so a song added on its own is done when its album comes,
and an album already downloaded is skipped inside an artist link. The path comes
from the track's placement, its album and its number in that album as released
(`internal/media#libraryTrackPath`); folders take only album values, so one album is one
folder. Playlists and stations keep their own templates and folders. Any change to how a
path is built re-downloads whole libraries. Path segments are cleaned by `safeName`:
reserved characters replaced, leading and trailing dots and spaces removed, each segment
capped at 240 bytes on a rune boundary.

## 6. Hooks

The hook payload's job carries the API counters of 3.2 (`completed_items`,
`skipped_items`, `failed_items`, `cancelled_items`) and `started_at`/`finished_at`; its
items' `output_path` and `AMDL_OUTPUT_PATHS` are absolute (resolved with
`domain.AbsolutePath`; the database keeps the stored form, and the API's `output_path`
is the same absolute path, shown only for a finished item). Exec hooks get the
backend's environment without any `AMDL_*` variable (the backend's own settings; one left
over from an older install may hold a secret) plus the documented hook variables, and a failed
one records at most the last 4 KiB of its stderr. Webhook URLs must be absolute
`http`/`https` URLs; an invalid one fails startup naming the entry. A webhook's optional
`method` and `body` template shape its request. Attempts run on a
dispatcher-owned context, so shutdown can stop retries and cancel running attempts.
`hooks.Editor` persists the master switch and webhook entries in SQLite (`amdl.db`),
validating the result as startup does and swapping the dispatcher's config; through the
HTTP API it keeps `exec` entries from `hooks.yaml` read-only and refuses writes or tests
of them (standalone native Desktop provides an opt-in local file editor that writes
`hooks.yaml` atomically and triggers reload). An `exec` entry may set
`protocol: "jsonl_v1"` to stream live in-memory progress lines and emit a terminal result
carrying structured summaries, per-track notices, and server-verified `file_updates`
(applied to SQLite and broadcast to open views; see [automation.md](automation.md#job-hooks)).

## 7. Web console

`apps/console` serves a no-build Preact+htm app at `/console/`; `/` redirects there.
It is a client of the public API only. Design invariants are enforced in `tools/repocheck/console_test.go`.

## Repository layout

| Path | What it holds |
| --- | --- |
| `apps/` | One directory per product: `amdl` (the server and the command line), `console`, `desktop` and `site` (the website). A non-Go app keeps its own build system in its directory. |
| `internal/` | The Go core every product shares: the HTTP API, jobs, the download pipeline, the Apple and wrapper clients, storage and config. [Packages](#2-packages) lists each package. |
| `deploy/` | The Compose file and, under `deploy/server/`, the server's Dockerfile and entrypoint. |
| `configs/` | The example config and hooks template every install is seeded from. |
| `docs/` | Reference docs and runbooks ([index](README.md)). |
| `tools/` | Repository tooling: doc checks, the file splitter, the revert proof for regression tests, the Temari parity check, the README diagrams, the media replay proxy for benchmarks. |

## Reading map

Where to start reading for a given question. Each pointer names a package and a symbol,
so it stays valid when files inside the package are split.

| Question | Start at |
| --- | --- |
| How is the process wired together? | `internal/server#Run` |
| Which HTTP routes exist? | `internal/api#Server.Routes` |
| What exactly does the API accept and return? | `internal/api/openapi.yaml` |
| How are jobs queued, run, cancelled and retried? | `internal/jobs#Manager` |
| How is one track downloaded, decrypted, remuxed and tagged? | `internal/media#Downloader` |
| Which Apple host answers a request? | `internal/applemusic#NewCatalogClient`, `internal/applemusic#CatalogClient.WebToken` |
| How does amdl run Apple Music natively? | `internal/wrapper#Client`, `internal/wrapper#Open` |
| How are samples decrypted? | `internal/wrapper#SampleDecrypter` |
| Where are jobs stored, and how does the schema migrate? | `internal/db#Store` |
| How is config loaded and validated? | `internal/config#Load`, `internal/config#Config.Validate` |
| What do job hooks send? | `internal/hooks#Dispatcher` |
| How does library sync pick albums? | `internal/librarysync#Watcher` |
| How is the web console served? | `apps/console#Handler` |
| Which commands and MCP tools exist? | `internal/capability#All`, `apps/amdl/internal/cli#Run`, `apps/amdl/internal/mcpserver#New` |
| How does the terminal interface work? | `apps/amdl/internal/tui#Run` |
| How do the clients call the API? | `internal/client#Client` |
| How does a client run the backend on this machine? | `internal/local#Backend` |
| How is the website built? | `apps/site/build.mjs#renderPage` |
