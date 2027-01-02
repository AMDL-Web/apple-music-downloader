# Glossary

Words the maintainer, contributors and agents use in issues, PRs and docs. Each
entry says in one line what the word means and points to its source; the source
wins when they disagree, so details are not copied here.

## Apple Music

| Term | Meaning | Source |
| --- | --- | --- |
| amp-api | `amp-api.music.apple.com`: Apple's undocumented web-player API, called with a scraped JWT and an `Origin` header; the only source of some fields | `internal/applemusic#CatalogClient` |
| Web-player JWT | The token scraped from music.apple.com's JS bundle that amp-api requires | `internal/applemusic#CatalogClient.WebToken` |
| Media-user-token | An account's subscription token; radio stations, private playlists, lyrics, library sync and the Apple library need it. Minted and refreshed natively in-process by `amcore-hiro-go` (`session.json`), with optional manual overrides via `PUT /api/v1/accounts/{account_id}/media-user-token` | `internal/usertoken#Provider.Token` |
| Storefront | The country code in a link (`us`, `cn`) that selects Apple's regional catalog; `catalog.default_storefront` stands in only while no account is known | `configs/config.example.yaml#catalog.default_storefront` |
| Account | One Apple Music account signed into the in-process `amcore-hiro-go` manager (at most 10), with amdl's `library_sync` and `apple_library` switches and a position; `GET /api/v1/accounts` | `internal/accounts` |
| Default account | The account at position 0: it reads records with no pinned storefront and links whose storefront no account serves | `internal/usertoken#Provider` |
| Implicit account | Fallback account id (`wrapper`) kept for manual-token API compatibility before any account is signed in | `internal/domain#ImplicitAccountID` |
| Pinned storefront | The storefront a record's runs read it in (`pinned_storefront`, a pending add's `storefront`): the link's when an account serves it, else the default account's; not `storefront_read`, which is the storefront of the last track-list read | `internal/media#Downloader.RunStorefront` |
| enhancedHls | The amp-api-only HLS manifest that lists the lossless and spatial variants | `internal/applemusic#Song` |
| editorialVideo, motion artwork | Animated album covers, amp-api only; absence is normal, never an error | `internal/applemusic#CatalogClient.MotionArtworkViaWebToken` |
| Classic asset | Non-fragmented Apple Music FairPlay `.m4p` (AAC Classic) or `.m4v` (music video, up to 1080p HD) delivered via `subPlaybackDispatch` and decrypted in-process by `amcore-hiro-go/classic` | [docs/download-pipeline.md](docs/download-pipeline.md#download-pipeline) |

## Jobs and pipeline

| Term | Meaning | Source |
| --- | --- | --- |
| wrapper (API/CLI namespace) | Legacy route (`/api/v1/wrapper/*`) and CLI (`amdl wrapper ...`) namespace retained for compatibility; backed directly in-process by `amcore-hiro-go`, with optional decrypt-only remote wrapper routing (`wrapper.address`) | `internal/wrapper#Client`, `internal/api#WrapperService` |
| Native account manager | The in-process `amcore-hiro-go` manager that handles Apple ID login, 2FA, FairPlay key delivery, and device manifest acquisition directly in Go (`GET /api/v1/accounts`) | `internal/wrapper#Open` |
| FairPlay content key | The AES-128-CBC content key unwrapped in-process via FairPlay SPC/CKC (`amcore-hiro-go/fairplay`) and used to decrypt fMP4 samples directly in Go | `internal/wrapper#SampleDecrypter` |
| Record | An album or catalog playlist amdl keeps: its tracks and per track its slots; the only truth of what is downloaded. The API calls it a resource | `internal/domain#Album`, `internal/domain#Playlist` |
| Slot | One quality of one track copy: `main`, the first quality with the plain file name, or a codec, another quality with a suffixed name | `internal/domain#File` |
| Job, run | One download pass over an `album`, `playlist` or `music-video` record. A selected song runs under its parent album. Stations retain one-off runs. Imported 1.x jobs may have type `song` or `artist` | `internal/domain#Job` |
| Album coverage | `album_progress` shows the current record’s main tracks across runs. A record is complete when all wanted tracks are done, even if the selection covers only part of the album | `internal/domain#AlbumProgress` |
| Item | One planned slot (a station's track) inside a job | `internal/domain#JobItem` |
| Stage breakdown | An item's durable per-stage flags (resolved, remuxed, verified, tagged, saved) that let a reconnecting client redraw progress | `internal/domain#ItemProgress` |
| Terminal status | `completed`, `failed` or `cancelled`; written once, with its event | `internal/domain#JobStatus.IsTerminal` |
| Canonical key | A one-off run's (a station's) dedup identity: type, storefront and id; record runs dedup by their record | `internal/jobs#canonicalKey` |
| Run order | The order queued jobs start in, lowest `queue_order` first; a move changes it | `internal/db#Store.MoveQueuedJob` |
| Quality priority | The ordered codec list a track is tried in | `configs/config.example.yaml#download.quality_priority` |
| Codec fallback | Moving to the next codec in `download.quality_priority` (`alac`, `aac`, `aac-classic`, `he`, `xhe`, `ec3`, `ac3`, etc.) when one codec is unavailable or runs out of attempts | [docs/download-pipeline.md](docs/download-pipeline.md#retries-and-codec-fallback) |
| Checkpoint | The resumable on-disk copy of an Enhanced HLS track's encrypted media in `download.temp_dir`, read back fragment by fragment during decrypt | [docs/download-pipeline.md](docs/download-pipeline.md#encrypted-checkpoints) |
| Simulate mode | Real catalog data and media selection, then the real pipeline over a pretend media backend: paced transfers, no disk writes, no signed-in account needed | `internal/media#simulatedMedia` |
| Media backend | The I/O side of the per-track pipeline (transfers, native engine, disk); production and simulate mode differ only here | `internal/media#mediaBackend` |
| Path template | The format that decides where a finished track lands: one library template for songs, albums and artists, one each for playlists and stations | `internal/media#libraryTrackPath`, `internal/media#outputPath` |
| Library, library layout | The folder tree songs, albums and artists share under `download.library_path_format`: one path per track copy and slot whichever add downloads it; another quality gets a quality suffix. Playlists and stations are not part of it | [docs/download-pipeline.md](docs/download-pipeline.md#library-records-and-slots) |
| Record mark | The `resource` field of search hits, lookups and the album page: the record holding the item and its state, read from the records, never the disk | `internal/domain#ResourceMark` |
| Disk check | `POST /api/v1/library/check`: stats the stored path of every done slot and marks the missing ones; it marks nothing when `downloads_dir` is gone or more than half are missing, unless forced | `internal/jobs#Manager.StartCheck` |
| Pending add | An add that needs a catalog read before it becomes records (a song without its album, an artist); the resolver reads it | `internal/domain#PendingAdd` |
| Queue entry | A queued run. A record has at most one queued or running run; a new add, a retry or a reset of it is a new run, never the old row queued again | `internal/jobs#Manager.SubmitBatch` |
| Download again | A reset of a record's slots: each done file is downloaded again to its stored path and replaced once its new copy is complete | `internal/jobs#Manager.Reset` |
| Overwrite existing | `download.overwrite_existing`: a download that finds a file already at its track's path replaces it instead of adopting it as `skipped_existing`; it changes no record's state | `internal/media#trackRun.handleExistingOutput` |
| Quality label | The `{Quality}` path value, such as `24-bit/96 kHz` or `256Kbps` | `internal/media#qualityLabel` |
| Standalone cover | `cover.<ext>` or `artist.<ext>` written next to the audio | [docs/download-pipeline.md](docs/download-pipeline.md#standalone-covers) |

## API, config and automation

| Term | Meaning | Source |
| --- | --- | --- |
| Event | A persisted job event; its id is the SSE resume cursor | `internal/domain#Event` |
| Overview feed | `GET /api/v1/downloads/events`: one message per changed job for list views | `internal/api#Server.downloadsFeed` |
| Event cursor | `event_cursor` in `GET /downloads` and `GET /downloads/{id}`: the event id a client resumes the matching stream from (`?cursor=` or `Last-Event-ID`) | `internal/api#Server.listDownloads` |
| Error code | The stable `code` of an error response; clients switch on it, never on the message | `internal/api#ErrorCode` |
| Runtime key, restart key, file-only key | Config keys `PUT /api/v1/config` applies at once, keys it saves for the next start (`pending_restart`), and the two it refuses (`server.listen`, `database.path`) | `internal/config#classOf` |
| Seed | A first value `amdl serve --init key=value` writes into a config.yaml it creates | `internal/config#Seed` |
| Job overrides | The per-add `overrides` object that overlays the quality keys of the runtime config; stored on the record (or a station run) and applied each time a run starts | `internal/config#DownloadOverrides` |
| Job hook | A webhook or command fired on `job_queued` or a terminal job event | `internal/hooks#Dispatcher` |
| Library sync | The poller that turns newly added library songs of each account whose switch is on into album records | `internal/librarysync#Watcher` |
| Apple library | An Apple Music account's own library (albums, songs, playlists, artists), as Apple Music calls it; amdl keeps a local copy per account for `/api/v1/apple-library` and `in_apple_library`. Not amdl's own records of what it downloaded, which `/api/v1/library` and `amdl library list` call the library | `internal/applelibrary#Engine` |
| Watermark | Library sync's position-based anchor in the newest-first library list | [docs/automation.md](docs/automation.md#why-the-watermark-is-a-position-not-a-timestamp) |
| Skin | The console's look, one skin (`music`) on `<html data-skin>`, separate from the light/dark theme | `apps/console/static/css/skins/music.css` |

## Repository workflow

| Term | Meaning | Source |
| --- | --- | --- |
| main | Single integration branch; every change lands through a gated PR from a feature branch | [CONTRIBUTING.md](CONTRIBUTING.md#branches) |
| DCO sign-off | The `Signed-off-by` trailer every commit needs (`git commit -s`) | [CONTRIBUTING.md](CONTRIBUTING.md#sign-off-dco) |
| Repo checks | Go tests that keep docs pointers honest | `tools/repocheck` |
| Dev server | `make dev`: simulate mode on 127.0.0.1:18080 with data under `data/dev/` | `Makefile#dev` |
