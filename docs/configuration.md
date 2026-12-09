# Configuration

> Type: reference

Everything lives in one file. `AMDL_CONFIG` picks its path; the default is:

```text
configs/config.yaml
```

On first start the backend creates it from
[`configs/config.example.yaml`](../configs/config.example.yaml), which is built into the
binary (`configs#Example`), so no example needs to be on disk. **The example file is the documentation** — allowed enum values, units,
defaults and template variables are written into its comments, key by key. `config.yaml`
itself is managed by the backend and its comments do not survive a write.

## Defaults

A key missing from `config.yaml` takes the value `configs/config.example.yaml` sets, so a
sparse file behaves the way the example documents. Tests in `internal/config` hold
`Default()` equal to the example and every `Default:` note in its comments equal to
`Default()`.

Unknown keys fail startup with an error naming each one; keys removed in 2.0 are listed in
[Upgrading to 2.0](upgrading-to-2.0.md#config-and-environment). Retired keys from earlier
2.x releases (`wrapper.data_dir`, `wrapper.login_timeout_seconds`, `tools.ffmpeg`,
`catalog.media_user_token`, `download.force_overwrite`, `download.integrity_mode`) are
dropped automatically at startup with a warning (`internal/config#RetiredKeys`) and removed
on the next Settings save; legacy `"aac-lc"` in `download.quality_priority` is migrated to
`"aac"` on load.
Other removed keys such as `download.max_parallel_tracks` (replaced by the process-wide
pools in [download-pipeline.md](download-pipeline.md#concurrency)) still fail startup.

## Runtime, restart and file-only keys

`config.yaml` is the one source of every setting. `PUT /api/v1/config` (the console's and
the desktop app's Settings) changes every key except two, and rewrites the whole file,
dropping all comments in the process. It validates the result the way a start does, so a
value it saves always loads. `internal/config#classOf` sorts the keys:

| | |
| --- | --- |
| **Runtime** | `logging.level`, `logging.access_log`, `wrapper.address`, `wrapper.token`, `wrapper.timeout_seconds`, `catalog.default_storefront`, `catalog.album_track_url_mode`, `catalog.motion_artwork_enabled`, `catalog.proxy`, every `download.*` key except the two pools below, the whole `simulate` section, and the whole `library_sync` and `apple_library` sections. A change applies at once, to new requests and newly started jobs. |
| **Restart** | `catalog.language`, `catalog.token_cache_ttl_hours`, `logging.console`, `logging.buffer_size`, and the pool sizes `download.max_running_jobs`, `download.max_parallel_downloads`, `catalog.max_parallel_requests`. `PUT` saves the value; it applies when the backend starts again, since components built at startup hold the old one. |
| **File only** | `server.listen` (a wrong value cuts the console off) and `database.path` (a new path looks like lost history). `PUT` refuses them with `422 config_key_not_mutable`; edit the file and restart. |

The `config.yaml` the desktop app and other clients write for the backend they run
(`internal/local`) drops keys this version removed and names them in the backend log; a
`config.yaml` you keep drops retired 2.x keys with a warning and fails startup on any
other unknown key.

`GET /api/v1/config` returns runtime keys as they run and restart keys as saved;
`pending_restart` in its answer, in the `PUT` answer and in `GET /api/v1/system` names the
keys whose saved value differs from the running one, a hand edit of a file-only key
included. `POST /api/v1/system/restart` (the console's save bar, `amdl system
restart`) stops every component the way a shutdown does and starts again in the same
process, on the same address, which applies them; the process start time stays, so
`uptime_seconds` in `GET /api/v1/system` does not reset. No supervisor is needed: `amdl serve`,
the container and the desktop app all restart in place. The desktop app restarts the
backend it runs by itself after such a save.

Hand edits reach the running service like this:

| Trigger | Effect |
| --- | --- |
| `GET /api/v1/config` | Reads the restart and file-only keys from the file to report `pending_restart`; runtime keys come from the running snapshot. |
| `POST /api/v1/config/reload` (the console's "Reload from file") | Re-reads the file and applies its runtime keys. If the file is unreadable or invalid, the previous snapshot stays live and the response reports the error as `reload_error`. |
| `PUT /api/v1/config` | Re-reads the file under the same lock first, then applies the patch, so a hand edit made since the last reload, and a restart key waiting for a restart, are kept rather than overwritten. An invalid file fails the `PUT` and changes nothing. |
| Restart | Applies restart and file-only keys. A reload or `PUT` never makes one live, and a `PUT` keeps the edited value on disk for the next start. |

Set these before first real use:

- `server.listen` — API listen address, in the file.
- `database.path` — SQLite file (default `data/db/amdl.db`), in the file.
- `download.downloads_dir` — where finished files go.
- `logging.*` — level, stdout on or off, in-memory retention. There is no log file.

## Environment variables and first values

No environment variable sets a key. Two choose the files:

| Variable | Sets |
| --- | --- |
| `AMDL_CONFIG` | Path of `config.yaml` (default `configs/config.yaml`) |
| `AMDL_HOOKS_CONFIG` | Path of `hooks.yaml` (default `configs/hooks.yaml`, not committed; `configs/hooks.example.yaml` is the commented template) |

Any other `AMDL_*` variable is ignored, and startup logs one warning per variable naming
it; that includes `AMDL_SERVER_LISTEN`, `AMDL_WRAPPER_ADDRESS` and
`AMDL_DATABASE_PATH`, which earlier releases read. Move such a setting into the file or
Settings.

An install type that knows better first values than the example passes them to
`amdl serve --init key=value` (repeatable): they are written into `config.yaml` only when
`serve` creates it, keeping the example's comments, and validated first. The container
image passes `server.listen=:18080`.
Once the file exists it wins; startup logs each `--init` value the file differs from. The
one exception: a `--init server.listen` that is not loopback rewrites a loopback
`server.listen` in an existing file on every start, with a warning, since a loopback
address cannot be reached from outside a container. Once rewritten, later starts change
nothing.

<a id="wrapper"></a>

## Native Apple Music engine and accounts

AMDL embeds [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) directly in-process
(`internal/wrapper#Open`), so no external wrapper daemon is required. The optional
`wrapper` section (`wrapper.address`, `wrapper.token`, `wrapper.timeout_seconds`) is
retained for decrypt-only remote wrapper compatibility (`wrapper-lite`, multi-region
relays, or `native-lite`) with local-first storefront routing — leave `wrapper.address`
empty to use the built-in engine exclusively. Retired keys from earlier 2.x releases
(`wrapper.login_timeout_seconds`, `wrapper.data_dir`) are ignored with a startup warning
and removed on the next Settings save.

- **Account state & key cache**: In `amdl serve` / Docker, signed-in Apple Music accounts
  are persisted in `accounts/` next to `database.path` (default `data/db/accounts/`, mode
  `0700`/`0600`), and the disk FairPlay key cache is stored in `keys/` next to
  `database.path` (`data/db/keys/`). In local/desktop/service mode (`internal/local#Dirs`),
  accounts live under `AMDL/accounts/` beside `AMDL/server/`.
- **Multi-account support**: The in-process engine holds up to 10 signed-in accounts
  simultaneously across storefronts. Sign in via the Console/Desktop **Account** page or
  `amdl wrapper login` (2FA supported directly). The backend keeps one row per account,
  with its `library_sync` and `apple_library` switches, in SQLite
  ([Accounts](api.md#accounts)); the schedule keys of `library_sync` and `apple_library`
  are shared by all accounts.
- **Simulate mode**: `simulate.enabled` skips the signed-in account check so jobs can be
  submitted without signing in.
- What the native engine supplies at runtime is documented in
  [Architecture](architecture.md#21-native-apple-music-engine-and-decryption).

### The media-user-token

Station downloads, private playlist covers, lyrics, library sync, and the Apple library
cache (with the `in_apple_library` mark on search hits) need the Apple Music
`media-user-token` of a subscribed account. Each account has its own: library sync and the
Apple library use the token of the account they run for, and any other request uses the
token of the active account that serves the request's storefront (the one with the lowest
position when several do), else the default account's.

`amcore-hiro-go` exchanges each signed-in account's `media-user-token` natively in-process
via Apple's signed-actions `/apiToken` → `createMusicToken` flow and persists it in that
account's `session.json` (mode `0600`). `internal/usertoken#Provider` reads tokens directly
in memory on demand, refreshing automatically near expiry or whenever Apple rejects a
token (`401`/`403`) — with zero external HTTP polling or separate token service to
configure.

If you want to supply a manual `media-user-token` for an account (as a fallback or
override), set it via `PUT /api/v1/accounts/{account_id}/media-user-token`
([Accounts](api.md#a-media-user-token-given-by-hand)). Manual overrides are kept in
`usertoken/` next to the database file (mode `0600`), are never logged, and are never
returned in any API response.

`catalog.default_storefront` applies only while no account is signed in (or while
`simulate.enabled` is true). Search, browse, record reads and links without a region then
use it. Once an account exists, the default account's region wins, and
`GET /api/v1/system` reports the effective value.

## Catalog tokens and the Hi-Res manifest

Every catalog read goes to `amp-api.music.apple.com` with a bearer token the backend
scrapes from `music.apple.com`; `catalog.token_cache_ttl_hours` sets how long it is
trusted. The backend holds no Apple developer key and never signs a token.

`catalog.language` (default `""`, follow storefront) overrides the language Apple answers in:
the genre tag, the album, song and artist names that go into tags and output paths, and lyrics
translations. When empty, catalog requests omit `l` so each storefront answers in its own
default language, and lyrics translations use the account storefront's default
language. Set an explicit language tag (such as `en-US`, `zh-Hans_CN`, or `ja-JP`) before the
first download if you want a fixed language across storefronts; changing it later renames what
new downloads write, so the "already downloaded" check misses files saved under the old names.

The Enhanced HLS master playlist normally comes from the catalog response
(`extendedAssetUrls.enhancedHls`). The web player's playlist can leave out a Hi-Res track's
higher ALAC renditions (88.2, 96 or 192 kHz) that Apple's device manifest lists, while
leaving 48 kHz in place. So a track with the `hi-res-lossless` audio trait fetches its
device manifest in-process via `amcore-hiro-go`'s native `subPlaybackDispatch` (`M3U8`)
when `download.alac_max_sample_rate` is above 48000 or is 0 or less (no ceiling) and the
codec is ALAC (as well as for `he` or tracks lacking a catalog `enhancedHls`). From 1 to
48000, and for non-Hi-Res ALAC, Atmos and standard AAC, the catalog playlist is reused
directly without a `subPlaybackDispatch` call (falling back to the native device manifest
only if needed). Native manifest lookups are deduplicated in flight and cached in memory
with LRU eviction; `download.alac_max_sample_rate` and `download.alac_max_bit_depth` then
pick from whichever playlist was read.

`catalog.motion_artwork_enabled` (default `true`) controls the lookup of Apple's animated
album covers. When on, one extra `amp-api` request per album runs out of band on a context
detached from the job — it can never block or fail a download, and the fields arrive a
moment later via the `motion_artwork_resolved` event. Turn it off if nothing you use
renders animated covers and you would rather not generate undocumented-endpoint traffic.
Saving animated cover files to disk (`download.motion_cover_files`, default `[]`, values
`square` / `tall`; `download.motion_cover_quality`, default `"hevc"`, values `hevc` / `h264` /
`balanced`) is independent of this key: when non-empty, downloads look up `editorialVideo`
for albums, library single songs, and Apple curated playlists even if UI animated-cover
lookups are off.

`catalog.proxy` (default empty) routes Apple Music control-plane HTTP requests —
`music.apple.com` web-token scraping, `amp-api.music.apple.com` metadata/search/lyrics/library
sync, cover artwork, and the in-process native engine's `play/buy/init.itunes.apple.com`
requests (account login/2FA, `subPlaybackDispatch`, FairPlay `/music/fps` key delivery, and
token exchange) — through an `http://`, `https://`, `socks5://`, or `socks5h://` proxy (Go
resolves hostnames on the proxy side for both `socks5` and `socks5h`). It is primarily meant
for cloud/VPS hosts whose datacenter IPs hit `503` or rate limits on Apple control-plane
endpoints (for example `socks5://127.0.0.1:40000` with a local Cloudflare WARP proxy, or
`socks5://warp:1080` with the Compose WARP sidecar; see
[Deployment](deployment.md#catalog-proxy-cloudflare-warp)). Media CDN audio transfers
(`download.media_cdn_ip`) are never routed through `catalog.proxy`.
When empty, the backend keeps Go's standard `HTTP_PROXY`/`HTTPS_PROXY` environment behavior
(direct connections when unset). It is a runtime key: changing it evicts idle control-plane
connections and applies to the next request without a restart. Both `catalog.proxy` and
`download.media_cdn_ip` offer a **Test** button in Settings (`POST /api/v1/config/test-network`)
that probes the candidate value without saving it; click **Save** after verifying to apply
the change. If the URL carries a password, `GET /api/v1/config` redacts the password to `...`,
and a `PUT` sending that redacted URL back keeps the saved credentials.

## Simulate mode

`simulate.enabled` runs the pipeline without downloading or decrypting anything: no
output file, and the signed-in account check is skipped so jobs can be submitted without
signing into Apple Music. Catalog metadata and Enhanced HLS media selection still run for
real, so titles, artwork and the reported bit depth / sample rate / bitrate are authentic
and selection failures fall back through `quality_priority` exactly like a real download.
Every API response, status, progress breakdown and SSE event matches a real job. Transfer
speed is randomised between `min_speed_kbps` and `max_speed_kbps`; raise both for a Hi-Res
album to finish in seconds. A simulated run records its slots as downloaded like a real
one, across restarts, but writes no file, so a disk check (`POST /api/v1/library/check`)
finds them missing.

Without a signed-in account a Hi-Res track keeps the catalog playlist, which may lack its
88.2 kHz and higher ALAC renditions.
