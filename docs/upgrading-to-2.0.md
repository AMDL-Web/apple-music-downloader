# Upgrading to 2.0

> Type: runbook
>
> **Note for v2.4+ upgrades**: Starting in v2.4, Apple Music sign-in, FairPlay decryption, and M4A muxing run natively in pure Go inside `amdl` — no external wrapper daemon, QEMU guest, `amdl wrapper install`, or `ffmpeg` is required (see [Configuration](configuration.md#wrapper)). Keep the 1.x → 2.0 database backup and config-key cleanup steps below, and skip the legacy 2.0 external wrapper setup steps.

2.0 changes the HTTP contract, removes 1.x upgrade shims and migrates the database. The
target design is in [Architecture](architecture.md). The embedded console ships with
the new API; any other client of `internal/api/openapi.yaml`, such as your scripts,
needs the API changes below before it works against 2.0.

## Before you upgrade

1. Stop the container and back up the database file (`database.path`, default
   `data/db/amdl.db`). The first 2.0 start migrates it in place and 1.x cannot open the
   result.
2. If you still have `configs/runtime.yaml`, start 1.x once so it merges the file, or
   copy its keys into `config.yaml` by hand: 2.0 leaves the file alone and never reads
   it.
3. Move every `AMDL_*` variable except `AMDL_CONFIG` and `AMDL_HOOKS_CONFIG` into
   `config.yaml` (for example `AMDL_SIMULATE_ENABLED=true` becomes `enabled: true` under
   `simulate:`), then unset it: 2.0 sets no key from the environment and logs a warning
   naming each variable. That includes `AMDL_WRAPPER_ADDRESS`, `AMDL_WRAPPER_DATA_DIR`,
   `AMDL_DATABASE_PATH` and `AMDL_SERVER_LISTEN`; the container needs no
   `server.listen` in the file (see [Config and environment](#config-and-environment)).
4. Remove the keys listed as removed under [Config and environment](#config-and-environment)
   from `config.yaml` if present, and the removed keys under [Hooks](#hooks) from
   `hooks.yaml` (`timeout_seconds` and `max_concurrent` at the top level,
   `send_payload` and `timeout_seconds` in entries): 2.0 rejects them at startup.
5. If `config.yaml` omits any key in the defaults table below, decide whether you want
   the new default or should write the old value into the file.
6. Give the container time to stop: `stop_grace_period: 2m` in Compose or
   `--stop-timeout 120` with `docker run`. Interrupted jobs now resume on the next start
   instead of being cancelled.
7. Replace the 1.x wrapper-manager with a wrapper-lite based wrapper (see
   [Wrapper](#wrapper) and [Deployment](deployment.md#the-wrapper)): either
   [wrapper-manager v2](https://github.com/AMDL-Web/wrapper/tree/amdl/manager),
   which fronts wrapper-lite over HTTP and has the login API the console's Account page
   uses, or a bare
   [wrapper-lite](https://github.com/AMDL-Web/wrapper/tree/amdl), logged in
   with its own `--login`. Set `wrapper.address` to its URL in `config.yaml`, or after the
   first start in the console's Settings › Account › Session service (then restart from
   its notice), such as `http://wrapper-manager:8080` or `http://127.0.0.1:12340`. Without Docker, the
   `amdl` binary can also run wrapper-manager itself on the backend's machine, natively on
   Linux x86_64 where `unshare -Ur true` succeeds and in a QEMU guest elsewhere
   (`amdl wrapper install`, [Install](install.md#a-wrapper-amdl-runs)), which sets
   `wrapper.address` for you and has a login of its own. 2.0 no longer speaks the fork's
   gRPC and decrypts media itself.

## Upgrade checklist

1. Back up the database (step 1 above) and stop the container.
2. In `configs/config.yaml`, delete every key 2.0 rejects at startup:
   - `wrapper.insecure`;
   - `catalog.apple_music_private_key_path`, `catalog.apple_music_key_id`,
     `catalog.apple_music_team_id`, `catalog.signed_mode_hls_source`,
     `catalog.developer_token_ttl_hours`, `catalog.allowed_origins`;
   - `catalog.requests_per_second`, `catalog.request_burst`;
   - `download.max_parallel_decrypts`, `download.max_parallel_wrapper_requests`;
   - `download.memory_mode`;
   - `logging.format`, `logging.include_source`, `logging.file_enabled`,
     `logging.file_path`, `logging.max_size_mb`, `logging.max_backups`,
     `logging.max_age_days`, `logging.compress`;
   - `catalog.media_user_token_priority`, if still present.
3. Rename or rewrite what changed shape:
   - `wrapper.address`: `host:port` becomes `http://host:port` or `https://host:port`;
   - `download.save_lyrics_file` and `download.lyrics_format` become the list
     `download.lyrics_files`; `download.lyrics_type` becomes `download.lyrics_timing`
     (`lyrics` is `line`, `syllable-lyrics` is `word`).
4. In the Compose file:
   - add the wrapper service (wrapper-manager v2 or wrapper-lite) from
     [`deploy/docker-compose.yml`](../deploy/docker-compose.yml), or keep a wrapper on the host;
   - remove `AMDL_WRAPPER_ADDRESS` and set `wrapper.address` instead: in `config.yaml`
     before the start, or in Settings › Account › Session service after it, for example
     `http://wrapper-manager:8080` (a `host:port` value fails startup);
   - drop the `./data/logs` mount and any `.p8` key mount;
   - keep `stop_grace_period: 2m`;
   - remove every other `AMDL_*` variable except `AMDL_CONFIG` and `AMDL_HOOKS_CONFIG`;
   - make sure the host downloads directory is writable by `PUID:PGID`: the 2.0
     entrypoint re-owns only the backend's own state and no longer changes the
     downloads directory's owner ([Deployment](deployment.md#ownership));
   - if a `command:`, `entrypoint:` or health check names `/app/amdl-api`, change it to
     `/app/amdl serve`, and if you build the image yourself, see
     [Image and source tree](#image-and-source-tree).
5. Check the wrapper host: `unshare -Ur true` must succeed, or use a QEMU guest (see [Wrapper](#wrapper)).
6. Start 2.0, then confirm `GET /api/v1/wrapper/status` reports `ready` and a region, and
   read `login_supported` to know whether the console can log in.

## HTTP API

| Area | 1.x | 2.0 | Affects |
| --- | --- | --- | --- |
| Error body | `{"error": "text"}` | `{"error": {"code", "message", "details?"}}`; codes are the spec's `ErrorCode` enum (`GET /health` keeps its `503` body) | every client error handler |
| Unknown route, wrong method | `http.ServeMux` plain text `404` / `405` | JSON `404 route_not_found`; `405 method_not_allowed` with an `Allow` header | generic error handlers |
| Job lookup on a store error | `404` (`GET /downloads/{id}`, its stream) | `500 store_error`; `404 job_not_found` only for a missing job | job detail and stream clients |
| Submit result error | `results[].error: "code: message"`, only on some rejections | `results[].error: {code, message, details?}` on every result that is not `accepted`; codes are the spec's `SubmitErrorCode` enum | submit flows |
| Submit store failure | `status: "invalid"` with the raw error text | `status: "error"`, `error.code: "store_error"` (retry the submit) | submit flows, status enums |
| Submit, nothing accepted | `422` with the batch body | `422 no_urls_accepted` (or `500 store_error`) envelope; the batch body is in `error.details` | submit flows |
| What is downloaded | jobs and the files on disk | records: `GET /library/albums`, `GET /library/playlists` and `GET /library/{kind}/{id}` list what amdl downloaded per track and quality slot, never read from the disk; a run (job) is one download of a record. 1.x song, album and artist files do not count | every client that showed what is downloaded |
| Submit result | `status: accepted` with `job` | adds `resource {kind, id}` (the record the link added or extended) and the statuses `pending` (a song without its album that no album record lists, an artist or a library playlist's songs, read into records first; no `job`) and `already_downloaded` (every wanted track is done; nothing queued). Both count as `accepted` in the batch, so a re-add stays idempotent. An `accepted` record whose slots wait for a retry has no `job` | submit flows, `start_download` callers |
| Submit of a link downloaded before | a new job with a new id | a new job when its record needs one, else `already_downloaded`; there is no `requeued`. Download again with a reset (`POST /library/{kind}/{id}/reset`) | submit flows |
| `POST /downloads/{id}/retry` | queued the job again under its id; `202 {"status":"queued"}` | a new job: for a record's run the record's failed, given-up and missing slots are re-armed, answering `202 {"status":"queued","job"}`, `200 {"status":"already_downloaded"}` with nothing left, or `200 {"status":"waiting"}` when no run takes the record now (a full queue too); `409 job_finalizing` is gone | retry buttons, clients that follow the retried id |
| `POST /downloads/{id}/cancel` on a record's run | cancelled the job | pauses the record (its run ends `cancelled`, checkpoints stay, nothing is queued until `POST /library/{kind}/{id}/resume`); a station's run is cancelled as before. Label it Pause | queue views |
| `DELETE /downloads/{id}` | deleted the job and its records | deletes the run's history; the record and files stay (`DELETE /library/{kind}/{id}` removes a record) | queue views |
| A link's storefront | the wrapper had to serve it, else `unsupported_storefront` | a record is read in its pinned storefront: the link's when an account serves it, else the default account's, so a `us` link with only a `cn` account downloads the `cn` track list; the wrapper must serve that storefront, else `decryptor_unavailable` naming both. `unsupported_storefront` is gone from `SubmitErrorCode`; a station still plays in its link's storefront | submit flows that switched on `unsupported_storefront` |
| `library`, `prior_job`, `on_disk` on search hits, lookups and the album page | not in 1.x | removed; `resource {kind, id, state, tracks_done, tracks_wanted, withheld_count, wanted_all, active_job_id?, paused, song_state?}` marks the record holding the hit (`wanted_all` false: an album record of songs added one by one, complete only for those songs), and an album track's `state` is its main slot state | search, link preview and album page clients |
| Job fields | none | `resource {kind, id}`, `trigger` (`manual`, `library_sync`, `artist`, `retry`, `reset`, `import_1x`) and `priority` (`0` now, `1` manual, `2` the library monitor); queued runs start by `priority`, then `queue_order`. `GET /downloads` filters by `resource_kind`, `resource_id` and `trigger` | queue views |
| Items | one per track | one per planned quality slot, with `slot` (`main` or a codec); the status `unavailable` (the track does not offer the slot) counts in `skipped_items` | job detail views |
| Events | | `item_unavailable` and `lyrics_refreshed` are new; `job_retried` and `item_overwrite` are no longer emitted (they stay in the enum so 1.x history decodes). `record_changed` is new and belongs to no job. The overview feed adds `resource_updated`, `resource_deleted` and `check_updated` messages | activity views, feed clients |
| New error codes | | `resource_not_found` (404), `run_active`, `main_not_done`, `quality_present`, `check_running` (409), `downloads_dir_unavailable` (503), `invalid_scope` (400) | error handlers |
| Wrapper login already pending | `401` (wrapper-manager's `login already pending` reply) | `409 login_pending`; a two-step code already being verified is also `login_pending` | account screens |
| Wrapper login timeout | `504` | `504 upstream_timeout` | account screens |
| Wrapper login without a login API | not applicable (wrapper-manager always had one) | `501 login_unsupported` from login, two-step and logout when `wrapper.address` is a bare wrapper-lite; log in with its `--login` instead | account screens |
| Wrapper logout | listed accounts to pick from | the request names the Apple ID (`username`) or an account's id (`account_id`) | account screens |
| Wrapper login password | trimmed | sent as typed; only an all-whitespace password is `400` | account screens |
| Apple has no such id | `502` from `POST /quality` | `404 catalog_not_found` from `POST /quality`, `POST /lookup` and `GET /artists/{id}/albums`; other catalog failures stay `502 upstream_error` | quality and link-preview clients |
| Quality of a song with no Enhanced HLS master | `502` | `200`, every quality `available: false` | quality clients |
| Cancel a finished job | `200 {"status":"cancelled"}` whatever the job's state | a `completed` or `failed` job is `409 job_not_cancellable`; a `cancelled` one is still `200` | scripts and clients that cancel |
| Config `PUT` with an invalid file on disk | `500` | `422 invalid_config` | settings screens |
| Logs with `logging.buffer_size: 0` | `GET /logs` an empty `200`; `GET /logs/stream` live records only | `503 feature_unavailable` on both | log viewers |
| Stream cursor in snapshots | `last_event_id` on `GET /downloads` and `GET /downloads/{id}` | `event_cursor` | stream clients |
| Job counters | `done_items` (completed + skipped), `failed_items` | `completed_items`, `skipped_items`, `failed_items`, `cancelled_items` | job lists, progress bars |
| Job timing | none | `started_at`, `finished_at` | new |
| Job `force` | legacy boolean | removed, and so is `overrides.force_overwrite` (`400 invalid_request` naming it); download again with a reset (`POST /library/{kind}/{id}/reset`, `POST /library/reset`) | submit forms |
| Event `payload` | JSON string (parse twice) | JSON object | per-job event consumers |
| WebSocket streams | `/logs/stream/ws`, `/downloads/events/ws`, `/downloads/{id}/events/ws` | removed; use the SSE endpoints | cross-origin clients |
| Stream resume | header only on SSE; `last_event_id` / `after` query on WS and logs | `Last-Event-ID` header or `?cursor=` on every stream (the header wins); a malformed cursor is `400 invalid_request` instead of being read as `0` | stream clients |
| Logs paging | `after`, `next_cursor` | `cursor`, `next_cursor` | log viewers |
| Per-job stream already complete | `409` | `204 No Content` | stream clients |
| Never-emitted event types | `codec_retry`, `codec_exhausted`, `codec_recovered` documented | removed from the docs; codec retries are `operation_*` with `phase` = codec | event handlers |
| Wrapper status | `accounts_supported`, `accounts` omitted when empty, `regions` `null` when empty | `accounts_supported` and `accounts` removed (the accounts are `GET /accounts`); `regions` always an array; `login_supported` says whether the wrapper has a login (wrapper-manager v2 or a wrapper amdl runs), and `managed` describes a wrapper amdl runs | account screens |
| Wrapper logged in | `status` on `GET /wrapper/status` (true when an account is logged in) | renamed `logged_in` | account screens, scripts that check the login |
| Wrapper client count | `client_count` on `GET /wrapper/status` (wrapper-manager's count of connected clients) | removed; the response is `ready`, `logged_in`, `regions`, `login_supported` | account screens that showed the count |
| `GET /config` | re-read the file and applied it | pure read; use `POST /config/reload` | settings screens |
| Log records | `source` (file and line) when `logging.include_source` was on | no `source` field | log viewers |
| `PUT /config` with a removed key | `logging.format`, the log file keys, `catalog.requests_per_second`, `catalog.request_burst`, `download.max_parallel_decrypts`, `download.max_parallel_wrapper_requests` were file-only keys, and changing one was a `422` with a plain-text body | `400 invalid_request` naming the unknown field, like any removed key | settings screens |
| `download.memory_mode` | runtime key: `low` (default) checkpointed each encrypted Enhanced HLS track in `download.temp_dir`, `high` kept it in RAM | removed; every track takes the `low` path. The key fails startup in the file and is `400 invalid_request` naming it in a `PUT /config` body | `config.yaml` files and settings screens that set it |
| `GET /config` and `PUT /config` lyrics and catalog fields | `download.save_lyrics_file`, `download.lyrics_format`, `download.lyrics_type` and `catalog.signed_mode_hls_source` (enum `wrapper`, `web_token`) were runtime fields | the three lyrics fields are replaced by `download.lyrics_files` (array of `lrc`, `ttml`) and `download.lyrics_timing` (`line`, `word`); `catalog.signed_mode_hls_source` is gone; `PUT` with an old field is `400 invalid_request` naming it | settings screens, scripts that PUT lyrics settings |
| Env-pinned keys | an `AMDL_*` variable could set any runtime key; `PUT /config` refused a key one set with a `422` and a plain-text body, and `GET /config` did not say which keys were set that way | no environment variable can set a runtime key any more, so `PUT /config` accepts every runtime key | settings screens |
| Developer token | `GET /developer-token` signed a token for other clients in local signing mode (a `409` with a plain-text body in legacy mode) | removed (`404 route_not_found`); the backend no longer signs any token and reads the catalog with the web player's token | browser players that fetched a token |
| API reference | Swagger UI at `/docs` (from unpkg.com) and the spec at `/api/openapi.yaml` | neither is served (`404`); read `internal/api/openapi.yaml` and `docs/api.md` in the repository | API explorers, client generators that fetched the spec |
| CORS | `Access-Control-Allow-Origin: *` on every response; `OPTIONS` answered `204` | no CORS headers; `OPTIONS` under `/api/` is `405 method_not_allowed`. Only same-origin pages (the console) and non-browser clients can call the API | web clients on another origin, such as amdl-web |
| Request id | a well-formed incoming `X-Request-ID` was adopted and echoed | always generated by the server; read it from the response to filter `GET /logs?request_id=` | scripts that set their own id |
| `GET /downloads` filters | `storefront`, `created_after`, `created_before`, `updated_after`, `updated_before` | removed and ignored like any unknown parameter: the response is no longer narrowed by them (`status`, `type` and `q` still filter) | scripts that filtered by storefront or date |
| Submit `overrides` | overlaid the whole job-mutable `download` section (directories, path templates, lyrics, covers, `memory_mode`, `max_attempts`, `check_integrity`) plus `media_user_token` and a `hooks` allow-list | only `quality_priority`, `codec_alternative`, `alac_max_sample_rate`, `alac_max_bit_depth`, stored on the record and copied into its runs; any other field is `400 invalid_request` naming it. Set the rest in the runtime config; every enabled matching hook runs | scripts that sent per-batch folders, lyrics or cover settings, a token or a hook list |
| Media-user-token per request | `overrides.media_user_token` on `POST /downloads` and `media_user_token` on `POST /lookup` overlaid `catalog.media_user_token` (`""` cleared it) | removed (`400 invalid_request` naming the field); downloads and lookups use the token the backend reads from the wrapper | scripts that passed a token per request |
| Job `overrides` in responses and events | could hold every field above; the token was redacted | holds only the four fields above | job detail clients |
| Spec version | `info.version: 1.0.0` | `2.0.0`; the URL prefix stays `/api/v1` | client generators that key on `info.version`; requests are unchanged |
| `PUT /config` keys | runtime keys only; every other key `422 config_key_not_mutable` | every key except `server.listen`, `database.path` and `tools.ffmpeg`. Restart keys (`wrapper.address`, the wrapper timeouts, `catalog.language`, `catalog.token_cache_ttl_hours`, `logging.console`, `logging.buffer_size` and the three pool sizes) are saved, listed in the answer's `pending_restart` and applied by the next start; `catalog.default_storefront` applies at once. `wrapper.address` is refused (`config_key_not_mutable`, `details.reason` `managed_wrapper`) while amdl runs the wrapper itself | clients that relied on the 422 for those keys |
| Wrapper status accounts | `accounts` on `GET /wrapper/status`, an array of account identifiers (always `[]` in the 2.0 release candidates) | removed; `GET /accounts` lists the Apple Music accounts with their switches and position, and `regions` lists each served storefront once | the console, `internal/client` (CLI, MCP server, TUI), the desktop app |
| Config keys `catalog.media_user_token` and `wrapper.data_dir` | `catalog.media_user_token` held a pasted token (redacted in config responses), `wrapper.data_dir` pointed at the wrapper's files so the backend could read its `MUSIC_TOKEN` | removed; every account's token comes from the wrapper's `GET /token` (`?instance=<id>` on a wrapper-manager). An old `config.yaml` still loads: the loader drops both keys with a startup warning, and `GET`/`PUT /config` no longer carry them. A wrapper without `GET /token` (upstream wrapper-lite) gives no token: stations, private playlist covers, library sync and the Apple library do not work, while albums, songs and playlists download | installs that pasted a token or mounted the wrapper's data into the backend (drop the mount), the console, the desktop app |
| `media_user_token` on `GET /wrapper/status` and `GET /accounts` | the masked token of the default account, and of each account | removed from `WrapperStatus` and `Account`; no response carries a token | the console, `internal/client` (CLI, MCP server, TUI), the desktop app |
| `default_storefront` on `GET /system` | the value of `catalog.default_storefront` | the effective value: the default account's region, else the key. The key applies only while no account is known (a fresh install before sign-in, a backend without a wrapper, `simulate.enabled`) | clients that read it to complete region-less links |
| Library sync status | `GET /library-sync` returned `enabled`, `interval_minutes`, `anchor_size`, `last_poll_at`, `last_error`, `last_submitted`, `total_submitted` for the one account | `{enabled, interval_minutes, accounts: [...]}`: `enabled` is the master switch `library_sync.enabled`, and each account's entry carries `account_id`, `name`, `region`, its own `enabled` (the account's `library_sync` switch) and the former per-pass fields. A new account's switch starts off | the console, `internal/client` (CLI, MCP server, TUI), the desktop app |
| Library sync reset | `POST /library-sync/reset` with no body cleared the one anchor | takes an optional `{"account": "<id>"}` (absent: the default account), clears that account's anchor and answers `{account, cleared, status}`; `404 account_not_found` | the console, `internal/client` (CLI, MCP server, TUI), the desktop app |
| Apple library status | `GET /apple-library/status` returned `available`, `reason`, `state`, `current`, `last_sync`, `last_full_sync_at`, `next_sync_at`, `counts` and the two schedule keys | `{sync_interval_minutes, full_sync_hours, accounts: [...]}`; each entry has those per-account fields plus `account_id`, `name`, `region`, `default` and `enabled` (the account's `apple_library` switch), and `reason` gains `disabled`. `GET /apple-library/{kind}` and `/playlists/{id}/tracks` take `?account=` (absent: the default account) | the console, `internal/client` (CLI, MCP server, TUI), the desktop app |
| Apple library sync | `POST /apple-library/sync {"mode"}` answered `202` with the status | takes `{"mode", "account"}` (absent: the default account) and answers `202` with that account's entry of the status | the console, `internal/client` (CLI, MCP server, TUI), the desktop app |
| New for accounts | | `GET /accounts`, `PATCH /accounts/{account_id}`, `DELETE /accounts/{account_id}`; `POST /wrapper/logout` also accepts `account_id`; `409 account_limit_reached` (a wrapper-manager holds at most 10 accounts); album and playlist records carry `pinned_storefront` and pending adds `storefront`; the runtime key `wrapper.token` (a key sent as a bearer token to a wrapper behind a gateway), `token_set` on `GET /wrapper/status` and `503 wrapper_unauthorized` when the gateway refuses it | clients that walk the routes, error codes or record fields |
| `GET /config` | the runtime keys | also the restart keys, as saved in the file, and a `pending_restart` array | clients that walk every key of `config` |
| New | | `GET /system` (with `default_storefront` and `pending_restart`; it reports no signing mode, because the backend signs no token), `POST /system/restart` (stops and starts the backend in the same process), `GET /stats`, `POST /config/reload`, `POST /lookup` (a link preview that creates no job), `GET /search`, `GET /artists/{id}/albums` and `GET /albums/{id}` (catalog search, an artist's albums and an album's songs, marked with their `resource`), the `/library/*` record routes and the disk check (`POST /library/check`), web console at `/console/` (`/` redirects there) | none: additions only |

## Config and environment

- Environment overrides: 1.x read `AMDL_<SECTION>_<KEY>` for every key. 2.0 sets no key
  from the environment and reads two variables, `AMDL_CONFIG` and `AMDL_HOOKS_CONFIG`, the
  file paths. Every other `AMDL_*` variable, such as `AMDL_SIMULATE_ENABLED`,
  `AMDL_DOWNLOAD_DOWNLOADS_DIR`, `AMDL_LOGGING_LEVEL`, `AMDL_SERVER_LISTEN` or
  `AMDL_WRAPPER_ADDRESS`, is ignored, and startup logs one warning per variable; set the
  key in `config.yaml` or the console's Settings instead. That covers the removed
  `AMDL_RUNTIME_CONFIG` (a leftover `runtime.yaml` is ignored), `AMDL_LISTEN` and
  `AMDL_WRAPPER_ADDR`.
- The container image no longer sets `server.listen` and `wrapper.address` from the
  environment on every start. It writes `server.listen: ":18080"` and
  `wrapper.address: "http://host.docker.internal:12340"` into a `config.yaml` it creates
  (`amdl serve --init`), and rewrites a loopback `server.listen` in an existing file to
  `:18080` on every start, with a warning, so an upgraded container stays reachable. Its
  health check probes port 18080. An existing file keeps its `wrapper.address`, often the
  example's `http://127.0.0.1:12340`, which points at the container itself: after the
  first start set Settings › Account › Session service to the wrapper's URL and restart
  from the notice there.
- The CLI's `serve --local`, `service install` and `--server embedded` no longer fall back
  to `AMDL_WRAPPER_ADDRESS` for the first start's wrapper address: pass `--wrapper`.
- SIGHUP no longer reloads the config file; the backend ignores it. Use
  `POST /config/reload` (the console's "Reload from file") after a hand edit;
  `docker compose kill -s SIGHUP amdl-backend` no longer does anything.
- `catalog.media_user_token_priority` is rejected in the file and in a `PUT /config` body
  (`400`).
- Logging writes only to stdout and the in-memory buffer. `logging.format` (always text
  now), `logging.include_source`, and the log file keys `logging.file_enabled`,
  `logging.file_path`, `logging.max_size_mb`, `logging.max_backups`,
  `logging.max_age_days` and `logging.compress` are rejected in the file; delete them and
  collect stdout (`docker logs`) to keep logs. The `./data/logs` mount is no longer used.
- `catalog.requests_per_second` (10), `catalog.request_burst` (16) and
  `download.max_parallel_wrapper_requests` (4) are fixed at those values, and
  `download.max_parallel_decrypts` at the number of CPUs the backend uses (`GOMAXPROCS`,
  which follows a container CPU limit). All four are rejected in the file; delete them.
  `catalog.max_parallel_requests`, `download.max_parallel_downloads` and
  `download.max_running_jobs` remain keys.
- `download.memory_mode` is removed: every Enhanced HLS track streams to a resumable
  checkpoint in `download.temp_dir`, as `low` (the default) did. `high` was no faster
  with in-process decryption and needed several times the memory
  ([benchmarks](benchmarks.md#memory-modes-after-in-process-decryption)). The key is rejected in the file; delete it. To keep
  checkpoints in RAM, point `temp_dir` at a tmpfs.
- `catalog.developer_token_ttl_hours` and `catalog.allowed_origins` configured the removed
  `GET /developer-token`. Both are rejected in the file; delete them.
- `catalog.apple_music_private_key_path`, `catalog.apple_music_key_id`,
  `catalog.apple_music_team_id` and `catalog.signed_mode_hls_source` are rejected in the
  file; delete them. The backend no longer signs a developer token. Every catalog read
  goes to `amp-api.music.apple.com` with the token scraped from `music.apple.com`, which
  is what an install with the three signing keys empty already did, so such an install
  sees no change. An install that set the keys now reads the web player's `enhancedHls`
  from the catalog response and no longer asks the wrapper for a manifest per track: only a
  `hi-res-lossless` track with ALAC and `download.alac_max_sample_rate` above 48000 or at 0 or less
  (no ceiling) takes the wrapper's device manifest, remembered for 12 hours. Remove any `.p8` key mount.
  `catalog.token_cache_ttl_hours` now applies to every install.
- Built-in defaults now equal the values in `configs/config.example.yaml`, so a key
  missing from `config.yaml` behaves the way the example documents. Defaults that
  changed for keys missing from `config.yaml`:

  | Key | 1.x default | 2.0 default |
  | --- | --- | --- |
  | `wrapper.address` | `127.0.0.1:8080` | `http://127.0.0.1:12340` |
  | Wrapper address of the image | `host.docker.internal:8080`, from `AMDL_WRAPPER_ADDRESS` | `http://host.docker.internal:12340`, written into a new `config.yaml` |
  | `catalog.default_storefront` | `us` | `cn` |
  | `catalog.language` | `en-US` | `zh-Hans_CN` |
  | `download.quality_priority` | `[alac, aac]` | `[alac]` |
  | `download.max_running_jobs` | `2` | `3` |
  | `download.max_attempts` | `4` | `3` |
  | `download.save_album_cover`, `save_artist_cover`, `save_playlist_cover` | `false` | `true` |
  | `download.integrity_mode` (the integrity check) | every track decoded in full | `quick`, a failure confirmed with a full decode |
- A hand edit to `config.yaml` is no longer applied by `GET /config`; send
  `POST /config/reload`. `PUT /config` re-reads the file first, so it keeps hand edits.
- An invalid webhook URL in `hooks.yaml` fails startup instead of failing every run.
- `download.cover_size` must be a positive pixel size: either a single integer
  (such as `5000`, normalized to `5000x5000`) or `{width}x{height}`. 1.x accepted any string,
  empty included, and silently fell back to the standard sizes when Apple could not
  serve it; 2.0 fails startup and `PUT /config` (`422 invalid_config`). Set it in
  `config.yaml` to a size such as `5000` or `5000x5000`.
- `download.song_path_format`, `download.album_path_format` and
  `download.artist_path_format` became one key, `download.library_path_format` (default
  `library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}`), which places songs,
  albums and artists alike (see [Output paths](#output-paths)). The old keys fail
  startup naming them and this guide, and `PUT /config` with one is `400`; delete them,
  and carry a custom layout over into the new key. Its folders take only `{AlbumArtist}`,
  `{AlbumName}`, `{AlbumId}`, `{ReleaseDate}` and `{ReleaseYear}` and must name
  `{AlbumName}` or `{AlbumId}`; its file name must contain `{SongNumber}`, or both
  `{DiscNumber}` and `{TrackNumber}`, may use `{Quality}` only together with `{Codec}`, and
  cannot use `{Tag}` or the playlist and station variables. Anything else fails startup and `PUT /config`
  (`422 invalid_config`). The console's and the desktop app's Settings show one Library
  field in place of Songs, Albums and Artists.
- `download.*_path_format` templates must stay relative to `download.downloads_dir`
  and may carry only the `:02d` format spec. 1.x stored absolute templates, `..`
  segments and other `{Variable:spec}` forms verbatim; expansion sanitized them into
  `_` folders or literal braces rather than escaping the downloads folder, so nothing
  was ever written outside it, but the result never matched the intent. 2.0 fails
  startup and `PUT /config` (`422 invalid_config`) on them. Fix the template to a
  relative path.
- Lyrics keys: `download.save_lyrics_file` and `download.lyrics_format` became the list
  `download.lyrics_files` (`save_lyrics_file: true` with `lyrics_format: lrc` is
  `[lrc]`, with `ttml` it is `[ttml]`, `false` is `[]`; both can be written now), and
  `download.lyrics_type` became `download.lyrics_timing` (`lyrics` is `line`,
  `syllable-lyrics` is `word`). The old keys are rejected at startup. `lyrics_extras`
  keeps its values and now shapes LRC only. Lyrics come from the storefront of the
  account whose media-user-token fetches them (the wrapper's), whatever the job's, with
  the translation in `catalog.language`.
- `download.force_overwrite` is removed: records decide what downloads, and a reset
  downloads again. A `config.yaml` that still has it starts with a warning naming the key
  (the console used to write every key into the file), and `PUT /config` with it is `400`.
  `download.overwrite_existing` (default `false`) is new and narrower: it decides what a
  download does with a file already at a track's path, replacing it instead of taking it
  as the track's download; it never makes a submit of a downloaded record download again.
- `download.give_up_after_runs` (default 3, `0` never gives up) is new: a run that fails a
  slot is retried by a new run 30 minutes later, then each wait four times the last, and
  after that many failed runs the slot is given up until a reset. `download.max_attempts`
  still counts the tries inside one run.

## Image and source tree

The repository holds every AMDL product, so it was renamed to `AMDL-Web/apple-music-downloader`
and the server's entry point, Dockerfile and Compose file moved. The paths inside the
image (`/app/configs`, `/app/data`, the entrypoint), the port, the environment variables and
the Compose service name stay as they were.

| Area | 1.x | 2.0 | Affects |
| --- | --- | --- | --- |
| Image | `ghcr.io/amdl-web/apple-music-downloader-backend` | `ghcr.io/amdl-web/apple-music-downloader`; 1.x tags stay at the old name | every Compose `image:` or `docker pull` that names the published image |
| Repository | `github.com/AMDL-Web/apple-music-downloader-backend` | `github.com/AMDL-Web/apple-music-downloader`; GitHub redirects the old URL | clones and links; update a clone's remote with `git remote set-url origin` |
| Server binary | `/app/amdl-api` in the image; `go run ./cmd/amdl-api` from source | `/app/amdl serve`, the `serve` command of the one `amdl` binary; `go run ./apps/amdl serve` | a Compose `command:` or `entrypoint:`, `docker exec` or a process monitor that names the binary; the image's entrypoint starts it, so the shipped Compose file needs no change |
| Compose file | `docker-compose.yml` at the repository root | `deploy/docker-compose.yml` | anyone who downloads it from the repository or runs Compose inside a clone, where its relative `./configs` and `./data` now live under `deploy/`; a copy in its own directory is unaffected |
| Dockerfile | `Dockerfile` at the root: `docker build .`, Compose `build: .` | `deploy/server/Dockerfile`, still with the repository root as context: `docker build -f deploy/server/Dockerfile .`; Compose from `deploy/` uses `context: ..` and `dockerfile: deploy/server/Dockerfile` | anyone who builds the image from source |
| Hooks file in a clone | `configs/hooks.yaml` was both the tracked, commented template and the file `amdl serve` reads by default | the template is `configs/hooks.example.yaml`; `configs/hooks.yaml` is git-ignored and still the default path, hooks are off while it is missing, and the first write through the hooks API creates it | a clone whose tracked `configs/hooks.yaml` holds hooks: copy it aside, `git checkout -- configs/hooks.yaml`, pull, and copy it back to `configs/hooks.yaml`; Docker installs keep the `hooks.yaml` in their volume, which the entrypoint seeds from the example only when it is missing |

## Wrapper

| Area | 1.x | 2.0 | Affects |
| --- | --- | --- | --- |
| Wrapper service | the wrapper-manager fork over gRPC; it decrypted samples | wrapper-lite over HTTP; it returns a key template per key URI and the backend decrypts | deployments |
| `wrapper.address` | gRPC `host:port` | wrapper URL (wrapper-lite or wrapper-manager v2), `http://host:port` or `https://host:port`; anything else fails startup in the file and `422 invalid_config` in a `PUT /config` | `config.yaml`, Compose files |
| `wrapper.insecure` | `true` for plaintext gRPC, `false` for TLS | rejected in the file; the URL scheme picks plaintext (`http`) or TLS 1.2+ (`https`) | `config.yaml` |
| `wrapper.timeout_seconds` | bound on a unary RPC and on each decrypt-fragment wait | bound on one wrapper HTTP request; decryption has no wrapper timeout | `config.yaml` |
| Managed local guest | bare wrapper-lite, one account, one root token file and fixed VM memory | wrapper-manager guest, up to ten accounts, HTTP instance token selection and memory sized at each restart. Update preserves the old disk as data-lite-*.img and requires login again because it has no manager identity registry; all manager accounts survive later updates | desktop standalone and local `amdl serve`; [Install](install.md#a-wrapper-amdl-runs) |
| Where the wrapper runs | whatever your wrapper-manager deployment needed | `wrapper-lite-rootless`, which both wrapper-lite's Docker image and wrapper-manager v2 run, needs user namespaces and `chroot`: `unshare -Ur true` must succeed on the wrapper host, and a Docker container needs `privileged: true` or a seccomp profile that allows them. A host without them uses wrapper-manager v2's QEMU variant, which needs `/dev/kvm` ([deployment guide](deployment.md#the-wrapper)), or, without Docker, a QEMU guest the `amdl` binary runs ([Install](install.md#a-wrapper-amdl-runs)) | wrapper hosts, Compose files |
| Logging in from the console | `POST /wrapper/login`, `/login/{login_id}/2fa` and `/logout` went to the fork's gRPC login | they work when `wrapper.address` is a wrapper-manager v2, whose `POST /login` and `POST /logout` the backend forwards to, and with a wrapper amdl runs, which forwards to the manager inside its guest; against a bare wrapper-lite they are `501 login_unsupported` and the console's Account page shows the wrapper's `--login` command instead. `GET /wrapper/status` reports which one it is in `login_supported` | the console's Account page, scripts that log in through the API |
| A wrapper amdl runs | none | `amdl wrapper install` downloads the pinned wrapper-manager guest AMDL-Web/wrapper publishes and the backend runs it on its own machine, natively on Linux x86_64 where `unshare -Ur true` succeeds and in QEMU elsewhere, with `wrapper.address` pointing at it (`amdl serve --local`, `amdl service install`, the desktop app); see [Install](install.md#a-wrapper-amdl-runs) | new: binary installs without Docker |
| Lyrics, AAC-LC playlist and license | from the wrapper | from Apple, sent by the backend with the media-user-token it reads ([The media-user-token](configuration.md#the-media-user-token)); from the wrapper when it has none or Apple refuses it | none: outputs are the same |
| Wrapper requests | gRPC calls, with `download.max_parallel_wrapper_requests` bounding them | HTTP; 4 lyrics, web playback and license requests and 2 `/key` and `/m3u8` requests at a time, fixed in the code | `config.yaml` files that set `download.max_parallel_wrapper_requests`, which is rejected (see [Config and environment](#config-and-environment)) |

## Hooks

| Area | 1.x | 2.0 | Affects |
| --- | --- | --- | --- |
| Job counters in the payload | `job.done_items` (completed + skipped), `job.failed_items` | `job.completed_items`, `job.skipped_items`, `job.failed_items`, `job.cancelled_items`, the API's counters | webhook receivers |
| Job counters in the exec environment | `AMDL_DONE_ITEMS`, `AMDL_FAILED_ITEMS` | `AMDL_COMPLETED_ITEMS`, `AMDL_SKIPPED_ITEMS`, `AMDL_FAILED_ITEMS`, `AMDL_CANCELLED_ITEMS` | exec scripts |
| Job timing in the payload | none | `job.started_at`, `job.finished_at` (RFC 3339, absent until set) | new |
| Output paths | as stored, relative when `download.downloads_dir` is (the default `data/downloads`) | absolute, in the payload's `items[].output_path` and `AMDL_OUTPUT_PATHS` | scripts and media servers that resolved them |
| Exec environment | the whole backend environment, `AMDL_*` overrides included (for example `AMDL_CATALOG_MEDIA_USER_TOKEN`) | the backend environment without any `AMDL_*` variable, plus the hook variables; pass what a script needs explicitly | exec scripts |
| Failed exec hook message | all of stderr | the last 4 KiB of stderr | hook status views |
| Restart while a job runs | the job ended `cancelled` and fired `job_cancelled` | no hook: the job resumes on the next start and fires its terminal hook when it finishes | `job_cancelled` receivers |
| Hook selection per submission | `overrides.hooks` limited a batch to named entries (`[]` ran none) | removed; every enabled entry whose `events` and `job_types` match runs for every job. `GET /api/v1/hooks` still lists the entries | scripts that turned hooks off for a batch |
| Hook limits | top-level `timeout_seconds` (default 30) and `max_concurrent` (default 2) in `hooks.yaml` | removed, fixed at 30 seconds per attempt and 2 executions at once; a file that still has either fails startup naming it | `hooks.yaml` files that set either |
| Per-entry `timeout_seconds` | overrode the top-level timeout for one hook | removed in 2.0 (fixed at 30 seconds); later restored per entry (`1..120` for webhooks, `1..3600` for `exec`, default 30) while top-level `timeout_seconds` and `max_concurrent` remain removed | `hooks.yaml` entries that set it |
| Webhook `send_payload` | `send_payload: false` sent an empty body | removed; the body is the JSON payload unless the entry's `body` template sets another, and a receiver that ignores the body ignores it; a file that still has it fails startup naming the entry | `hooks.yaml` webhook entries that set it |
| Shutdown while a hook retries | slept out every remaining retry | retries stop; an attempt still running after the drain is cancelled and recorded as `hook_failed` | hooks whose last retry used to run during a shutdown; nothing to change |
| Runs and records | one job per submission | each download of a record is a new `job.id`: a retry, an automatic retry (trigger `retry`) and a reset fire `job_queued`, and an artist link fires one per album | `job_queued` receivers |
| Record and trigger in the payload | none | `resource {kind, id, name, state, tracks_done, tracks_wanted}` (absent for a station), `job.trigger` and `job.will_retry`; in the exec environment `AMDL_RESOURCE_KIND`, `AMDL_RESOURCE_ID`, `AMDL_JOB_TRIGGER` and `AMDL_JOB_WILL_RETRY` | webhook receivers, exec scripts |
| `job_failed` with an automatic retry ahead | not applicable | fires on every failed run with `will_retry: true` while every failed slot waits for its retry; hooks built from a notification preset (ntfy, Bark, Telegram) skip those, so a phone hears about a failure once it is given up | notification hooks written by hand, which should filter on `will_retry` |
| `job_types` | the job's type | a run's type is its record's kind (`album`, `playlist`) or `station`; `song` still matches the runs of an album whose tracks were added one by one, and `artist` the runs an artist link started, so every `hooks.yaml` keeps loading | `hooks.yaml` entries that select types |

## Output paths

> **Every song, album and artist downloads again.** 2.0 puts all three in one library,
> `library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}` under
> `download.downloads_dir`. Files 1.x wrote under `songs/`, `albums/` and `artists/` are
> not moved and not recognised: asking for them again downloads them again into the new
> layout. Move or delete the old folders yourself once you no longer need them, and point
> media servers at `library/`.

| Area | 1.x | 2.0 | Affects |
| --- | --- | --- | --- |
| Song, album and artist paths | three templates, `songs/{ArtistName}/{AlbumName}/{TrackNumber:02d}. {SongName}`, `albums/…` and `artists/…` | one, `download.library_path_format`; a track has one path per quality slot whichever link downloads it | every library, media-server scans, scripts that read paths |
| Another quality of a track | one file per track | the first quality downloaded keeps the plain name; another quality asked for later (`POST /library/{kind}/{id}/download {"codec"}`) is a second file named with a suffix, ` [CODEC label]`, such as `01. Song [EC3 768Kbps].m4a`, beside it, unless the template names `{Quality}` and `{Codec}`. Media servers list both files | media servers, scripts that read paths |
| A single song's file | in the song's artist's folder, numbered by `{TrackNumber}` (`{SongNumber}` was always 1) | in its album artist's folder, numbered by its number in the album, as an album download names it; the song's album is read to place it, and a song without one, or missing from its album's track list, fails | single-song downloads |
| An artist download | every album under the first album's artist | each album under its own album artist, so a compilation lands in its own folder | artist downloads |
| Standalone covers of a song or artist download | the song's artwork and the track artist's picture | the album's artwork and the album artist's picture, as for an album | `cover.jpg` and `artist.jpg` |
| Playlists and stations | own folders | unchanged; not part of the library, so a song can be on disk twice | none |

Apart from the library, paths are unchanged, with the exceptions below. The first three
only affect unusual titles; the last two only templates that use `{SongNumber}` or
`{TrackCount}`:

- Leading dots (and spaces between them) are stripped from path segments, so a title
  such as "...Baby One More Time" is no longer written as a hidden file. Files written
  by 1.x under the dotted name are not recognized and are downloaded again.
- Dots and spaces are trimmed from the end of a segment together: 1.x left a trailing
  space when a name ended in a dot, a space and more dots ("Title . ." became
  "Title . "); 2.0 writes "Title", so such a track downloads again.
- Segments longer than 240 bytes are truncated on a character boundary. 1.x failed
  longer names only after the whole download (file names over 251 bytes, folder names
  over 255); a name between 241 bytes and those limits is now shorter, so that track
  downloads again.
- In an artist job, `{SongNumber}` is each track's number in its own album; 1.x
  numbered the whole discography in one run.
- `{TrackCount}` is the number of tracks on the track's own disc; 1.x used the album-wide
  count. A template that uses `{TrackCount}` downloads multi-disc albums again.

## Downloads

- The track-total tag of a multi-disc album counts the tracks on its own disc ("3 of
  19", not "3 of 48"). Files 1.x wrote keep the old total until a reset downloads them
  again.
- Cancelling a job ends each of its unfinished items `cancelled`; 1.x left them in
  their last state, such as `downloading`. Items of a running job each get an
  `item_progress` event whose `phase` is `cancelled`; a queued job's leftover items
  (from a run a restart interrupted) are ended in one write before its `job_cancelled`
  event. Job detail views and stream clients see the new terminal item status.
  `POST /api/v1/downloads/{id}/retry` re-queues the unfinished tracks of a cancelled job
  as it does for a failed one.
- Stopping the backend no longer cancels running jobs: they stay `running` and resume
  on the next start (`job_recovered`), keeping finished tracks and, while the temp
  directory survives, partial transfers.
- A run downloads only the slots its record does not have done; a done slot stays done
  whatever happens to its file, until a disk check (`POST /library/check`) marks it
  missing and a reset downloads it again. A file already at a slot's path when the slot
  is first downloaded is taken as that slot (`skipped_existing`).
- Media transfers no longer have a 90 s whole-request timeout: a transfer fails only
  when no data arrives for 60 s, so a large Hi-Res track on a slow link finishes.
- A song without an Enhanced HLS manifest falls back to the next codec at once instead
  of after `download.max_attempts` retries, and a failed integrity check reports
  ffmpeg's own message.
- Jobs queued, running or retryable at the upgrade keep the overrides they were
  submitted with, read without the removed fields: they run under the runtime config's
  folders, path templates, lyrics, covers and retry settings, the backend's own
  media-user-token (the wrapper's), and every
  enabled hook. A station job submitted with its own token needs one of those to run
  again. Resume scratch that a
  job left under its own former `overrides.temp_dir` is not cleaned up: that job starts
  its tracks again, and the old folder can be deleted by hand.
- One record per album or catalog playlist, a run per download: submitting a link again
  answers `already_downloaded` when its record has every track, and a reset downloads
  it again. A failed slot is retried by new runs (`download.give_up_after_runs`).
- A reset no longer deletes first. 1.x's `force_overwrite` removed the existing file and
  its lyrics sidecars before downloading, so a download that failed left nothing; 2.0
  downloads into a temporary file and renames it over the old track once it is complete,
  then the sidecars. A reset download that fails leaves the old files as they were, and
  so does a download that `download.overwrite_existing` sends over a file.
- Duplicate detection ignores the destination folder now that a submission cannot pick
  one: the same album, song or playlist is one download. A job from before the upgrade
  keeps its old key, so while it is queued or running (also after a retry of a failed
  or cancelled one) it neither blocks a new submission of the same link nor is refused
  because of one. Before retrying such a job, check that the same link is not already
  queued or running.

- Lyrics are rebuilt on Apple's `syllable-lyrics` document, which the backend fetches itself
  with the media-user-token, or through wrapper-lite's `/lyrics` without one. A `.ttml` sidecar is always Apple's
  word-timed document with the translation and romanization in its head (1.x saved the
  line-timed one unless `lyrics_type` was `syllable-lyrics`). LRC output changes for the
  same song: background vocals are no longer dropped from word-timed lines, a
  translation line no longer disappears when its line has background vocals, romanized
  syllables are no longer split by spaces, and a translation or romanization that reads
  the same as its line is no longer repeated. `embed_lyrics: false` now keeps lyrics out
  of the tag even when a sidecar is written. Existing files are left alone until a lyrics
  reset (`POST /library/{kind}/{id}/reset {"what":"lyrics"}`) rewrites them. Jellyfin reads sidecar lyrics only, so it needs
  `lyrics_files: [lrc]`.

## Database

Back up `amdl.db` first: the upgrade rewrites the 1.x tables and cannot be undone
except from that copy. The first start runs the migrations, each in its own transaction
(schema version 10, `PRAGMA user_version`):

- every 1.x job becomes a run in `runs`, keeping its id, type, values and
  timestamps; `started_at` and `finished_at` are backfilled from its events
  (`started_at` from the latest run, after the last retry). Album runs and catalog
  playlist (`pl.`) runs name their record by catalog id without the storefront, so
  the `us` and `jp` runs of one album point at one album;
- `jobs.force`, `jobs.done_items` and `jobs.failed_items` are dropped (counters are
  derived from items), and `force_overwrite` is removed from every run's overrides.
  Other removed fields there (a `media_user_token`, `hooks`) stay in the row and are
  ignored when it is read;
- items become `run_items` (slot `main`) and events become `run_events` with their
  ids, so SSE cursors stay valid; `item_progress` events of finished runs are deleted
  (live progress telemetry; item rows keep their final state);
- a job that was still queued or running ends `cancelled` with the error "stopped by
  the 2.0 upgrade", and its unfinished items are cancelled. What it asked for is kept
  as a paused add, one per album, playlist, song or artist; it becomes a paused record
  on the first start and downloads into `library/` only after you resume it. A
  queued station keeps only its cancelled run;
- completed and skipped items of catalog playlist jobs become downloaded files of a
  paused playlist record at the paths they were saved to (playlist paths did not
  change). The record reads `partial` until you resume it, which reads the playlist
  again and downloads only what is missing. Files from finished song, album and artist jobs (in `songs/`, `albums/`,
  `artists/`) do not count as downloaded;
- the library-sync anchor is kept as it is. Migration 7 (accounts) adds the `accounts`
  table and an `account_id` on the anchor and the Apple library cache, copies their rows
  across with an empty `account_id`, and adds `pinned_storefront` to albums and playlists
  and `storefront` to pending adds. The first account discovery hands that state to one
  account (the one whose token amdl stored before, else the first the wrapper lists), makes
  it the default and sets its `library_sync` switch to `library_sync.enabled` and its
  `apple_library` switch on, so a library monitor that was syncing keeps syncing. An empty
  pin reads in the default account's storefront, as before.
- migration 8 clears `resource_kind` and `resource_id` (to `NULL`, as on a station run) on
  every run whose album or playlist record does not exist: the finished album and catalog
  playlist jobs the import made no record for, and runs a release candidate kept when it
  deleted their record. A run whose paused add (a job the upgrade stopped) will still make
  its record keeps it. Such a run is shown, retried and removed as a run of no record; the
  row and its items and events stay. The queue lists these runs, with the finished song
  and artist jobs, beside the records on the All, Done and Failed tabs, as it lists
  station runs (`GET /downloads?resource_kind=none`).
- migration 9 recomputes the counts and state (`tracks_*`, `state`, `completed_at`) of
  each album or playlist record that holds a track no codec offers: that track no
  longer counts as wanted, so a record whose other tracks are all downloaded reads
  `complete` instead of staying `partial`. No row is added or removed.
- migration 10 adds a materialized `runs.scope` column (backfilled from `runs.plan` JSON)
  and ten query indexes across `runs`, `run_items`, `run_events`, `albums`, `playlists`,
  `apple_library_items`, and `check_runs` for listing, stats, SSE milestone polling,
  disk-check lookup, and Apple library pruning. Every existing row is preserved untouched,
  and only the new `runs.scope` column is populated.

A database written by a 2.0 release candidate (schema 2 to 5) is refused with a
message; move it aside and start again. A 1.x build opening the migrated file finds no
`jobs` table and starts with an empty one (inferred, not tested); earlier 2.x builds on
schema 6 to 9 refuse a schema 10 database as newer.

Before running schema migrations on an existing versioned on-disk database
(`PRAGMA user_version` greater than `0` and older than the build's schema), startup
automatically writes a standalone SQLite backup to `<dbPath>.v<oldVersion>.bak` (for
example `amdl.db.v9.bak`, mode `0600`) beside the database file and leaves any
pre-existing `.bak` file untouched. Upgrading from a 1.x database (`user_version` `0`)
still needs a manual backup beforehand.
