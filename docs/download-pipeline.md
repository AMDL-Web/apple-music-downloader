# Download pipeline

> Type: reference

Audio tracks (ALAC, Dolby Atmos, AC-3, AAC, HE-AAC, AAC Classic) use the pipeline below.
Apple Music music videos (standalone `music-video` links and album/playlist-embedded MVs)
download via Enhanced HLS (`.mp4`) — built-in FairPlay supports up to 1080p HEVC,
HDR10/Dolby Vision, and Dolby Atmos/AC-3/AAC out of the box, while 4K (2160p) requires
an enabled PlayReady SL3000 or Widevine L1 credential — with Classic FairPlay (`.m4v`,
up to 1080p SDR/AAC via `amcore-hiro-go/classic`) as fallback when Enhanced HLS is
unavailable.

## Stages

Every track walks the same path, and each transition publishes an `item_progress` event
whose `phase` is the item status:

```text
queued → resolving → waiting_download → downloading → waiting_decrypt
       → decrypting → remuxing → saving → tagging → completed
```

<p align="center">
  <img src="./assets/track-download.svg" width="100%"
       alt="Statechart of one track: resolve with T=0ms cover prefetch, then per codec a fetch phase (choose a manifest, claim the output path, launch concurrent cover and lyrics enrichment in the background alongside adaptive 4-stream Range download with tail hedging and key prefetch) and a decrypt/mux phase (decrypt in-process with amcore-hiro-go/fairplay hardware AES, pure-Go progressive M4A mux with head free reservation and inline packet verification, pure-Go layout verify, join cover/lyrics enrichment, zero-copy faststart head-moov tag with 16 KiB free padding, atomic move), falling back to the next codec when a phase runs out of attempts; ends completed, skipped_existing, failed or cancelled">
</p>

Terminal item states are `completed`, `failed`, `skipped_existing` and `cancelled`.
Alongside the status, each item carries a durable stage breakdown — `resolved`,
`remuxed`, `verified`, `tagged`, `saved` — so a client reconnecting mid-job can redraw
the same progress without replaying the stream.

The normal path is: T=0ms job cover prefetch (warming the in-memory cover cache while
metadata, manifests, and FairPlay keys resolve) → encrypted input → fragment-by-fragment
decrypt → pure-Go streaming progressive M4A muxer (reserving a head `free` slot sized
from the cached cover, track duration, and ~16 KiB cushion, with inline bitstream
verification) → container layout check → zero-copy faststart head-`moov` tagging → final
save. The progressive M4A path uses `download.ProgressiveM4A` from amcore to stage the
mux in a private file and install it only after the stream completes. A canceled or
failed mux preserves any prior output. AMDL owns transfer checkpoints, verification,
ReplayGain, tagging, FLAC conversion and the final destination. Flatten, verify and tag all happen
in `download.temp_dir`, so a possibly slow downloads volume only ever sees one sequential
write.

Tagged `.m4a` files use `ftyp ("M4A ") → moov → mdat`. When space remains,
`free` sits immediately after `ilst` inside `moov/udta/meta`. This uses the existing
head reservation, not an additional allocation. AMDL can also reuse the older
top-level `free` or `skip` following `moov`. When the edit fits, tagging, lyrics
and ReplayGain updates rewrite the head without moving `mdat` or shifting offsets.
On overflow, a 1–7 byte gap too small for a box, or a tail `moov`, a streaming
remux refreshes the 16 KiB reserve and recalculates `stco`/`co64` offsets.
External editors such as TagLib and Mutagen can reuse adjacent padding, subject
to their own padding policies and the size of the edit. See the
[third-party compatibility checks](media-compatibility.md) for the test procedure.

If `temp_dir` and `downloads_dir` share a filesystem, the final move is an atomic rename;
across filesystems it is one copy through a `.part` file, which preserves complete-file
publication and failure-cleanup semantics.

Lyrics sidecars and standalone covers are written through a temp file in the same
folder and a rename, so an interrupted write never leaves a truncated file behind. That
matters for covers in particular: a cover already on disk is never fetched again. A
track's sidecars are renamed into place right after its audio file, so one that is
replaced by a reset keeps its old audio and sidecars until the new copy is complete: a
reset download that fails leaves them as they were, and a failed attempt
removes only its own `.part` staging files, never a finished track.

### Cancel and shutdown

A job stops in one of two ways, and they end its items differently:

- **Cancelled by the user** (`POST /downloads/{id}/cancel`): every item that has not
  finished ends `cancelled`, including tracks that were still waiting for a permit or
  never started. For a running job each gets an `item_progress` event with
  `phase: cancelled` carrying the full item, so a client that follows only the stream
  sees it stop; these writes run on a context detached from the cancelled job, with a
  short timeout. A job cancelled while still queued has its items ended in one store
  write with no per-item events, so clients read the job again. The job's resume
  checkpoints are deleted.
- **Interrupted by shutdown**: items are left exactly as they were and the resume
  checkpoints stay, so the recovered job continues the transfers on the next start
  (see [Architecture](architecture.md#1-process-and-lifecycle)).

A terminal item write (completed, skipped, failed, cancelled) that fails is retried
once on a context that is not cancelled and logged with the job and item ids, because
it is the only record of how the track ended. Intermediate progress writes are
best-effort. A panic inside one track's pipeline fails that item with the panic as its
error, logs the stack, and leaves the other tracks running.

No external media tools are required: streaming progressive M4A muxing,
optional lossless ALAC-to-FLAC conversion (`download.lossless_format: "flac"`),
ALAC/AAC/Dolby integrity verification, metadata, and cover art are all
handled in-process in pure Go.

When `download.lossless_format` is `"flac"`, decrypted ALAC streams are decoded
in pure Go (`amcore-hiro-go/mp4#ALACDecoder`) and encoded in a single pass with
`go-flac` (`download.flac_compression_level`, `0..8`, default `5`) into `.flac`
files carrying `STREAMINFO` (with exact audio MD5), `SEEKTABLE`, full Vorbis
Comments (including multi-value `ARTISTS`/`ALBUMARTISTS` and `LYRICS`),
a native `PICTURE` block when artwork is embedded, and a `PADDING` reserve
(normally around 16–32 KiB). Lyrics and ReplayGain updates can reuse padding
even if another editor placed artwork between the comment and the padding.
Edits spanning up to 4 MiB of metadata can use a single in-place write. Larger
edits use a staging file and retain the audio offset when the space fits.
Lossy and spatial codecs (AAC, HE-AAC, Dolby Atmos, AC-3, Live Radio) stay `.m4a`.

FLAC caps each metadata block's payload at `16,777,215` bytes. Oversized covers
skip embedding with a warning. Some readers have a lower limit for the whole
metadata region. Use `download.embed_cover_size` and
`download.embed_cover_format: "jpg"` to keep a smaller copy in the audio file
while preserving full-size standalone art. Existing ALAC libraries can be
converted via the opt-in `alac-to-flac-v1` migration tool (**Settings →
Migrations** or `amdl migrate run alac-to-flac-v1`).

## Retries and codec fallback

- `download.quality_priority` — the ordered codec fallback chain. Supported:
  `alac`, `aac`, `aac-classic`, `he`, `xhe`, `aac-binaural`, `aac-downmix`, `he-binaural`, `he-downmix`,
  `ec3`, `ac3`. Default: `["alac", "aac", "aac-classic"]`. (Legacy `"aac-lc"` entries in older
  `config.yaml` files are automatically migrated to `"aac"` on load, and existing databases with `"aac"`
  in `quality_priority` receive a one-time `"aac-classic"` backfill right after `"aac"`.)
- `aac` requires Enhanced HLS from the catalog or device. Without it, the default
  chain moves to `aac-classic` without downloading an intermediate WebPlayback
  stream. Classic is never implied by `aac`. Only `he` can use legacy WebPlayback
  for downloads. Quality queries apply the same source restrictions.
- `download.codec_alternative` — whether to walk the remaining codecs in
  `download.quality_priority` in order after a codec is unavailable or exhausts retries
  (never appending unlisted codecs). Off means only the first codec is tried.
- `download.max_attempts` limits attempts for metadata, cover, lyrics and each codec's
  decrypt phase separately. Values range from 1 to 10, with nonpositive values treated
  as 1. Each codec gets one initial fetch. All codecs for a track share up to
  `max_attempts - 1` additional fetches. Once those retries are spent, the last retry
  and any remaining fallback probes also disable internal Store and CDN retries.
  With three attempts and two codecs, a persistent outage allows at most four fetches.
- Retryable errors use exponential backoff with jitter. When Apple's Catalog API returns
  `Retry-After`, the wait is never shorter than that hint, so a batch of requests cannot
  synchronously replay.
- Errors that cannot change on retry stop a codec at once. A song without an Enhanced
  HLS manifest, or whose manifest lacks the codec, falls back to the next configured codec
  after one attempt.
- Retries, exhaustion, recovery and codec fallback all surface as job SSE events. When a
  track completes on a fallback codec, the fallback metadata (`codec_fallback`:
  `requested_codec`, `actual_codec`, `reason`, `is_downgrade`) is persisted on both
  `run_items` and `files` (cleared only when a later download replaces the file cleanly at
  the preferred codec) so Desktop, Web Console, CLI, TUI, and MCP distinguish lossy
  downgrades (amber warning) from non-lossy/lateral fallbacks (such as `ec3` -> `alac`).
  Each item in the job detail also carries `retry_kind`, `attempt`, `max_attempts` and
  `status_message`, where `attempt` is the 1-based try number within the current
  `retry_kind` phase.

## Integrity check

`download.check_integrity` turns the pure-Go integrity check on or off
(`internal/media#MP4Processor.checkIntegrityQuick`). What it guards against, and
where in a file each sits:

- A damaged ALAC escape-frame tail or malformed packet terminator: a single packet,
  anywhere in the track. Apple Music's server-side ALAC packager overwrites the final 4
  bytes of uncompressed escape frames (23 bits of the last PCM sample plus the 3-bit
  `TYPE_END` and 6 zero pad bits) with heap metadata. `amcore-hiro-go/mp4` inspects every
  ALAC packet, enforcing strict `111` + zero padding on escape frames to catch both
  missing-END frames and "invisible" frames whose overwritten tail still leaves `111`
  with non-zero padding (which FFmpeg decodes silently). Affected packets are patched
  in place to restore decodability (unless `download.alac_escape_repair: "none"` keeps
  decrypted packets bit-identical), an `alac_repaired` warning event is emitted, and the
  exact damage metadata (`alac_damage`: frame counts, indices, timestamps, and whether
  opt-in concealment ran) is persisted on both `run_items` and `files` because the
  overwritten source tail samples cannot be recovered (the resulting file is playable, not
  bit-perfect lossless). Setting `download.alac_escape_repair: "conceal"` (default
  `"end_only"`) enables opt-in pure-Go bilateral VAR(16)/AR24 single-sample interpolation on
  damaged escape tails to suppress audible impulse clicks while keeping the persisted
  source-damage warning. When optional remote lossless repair is active
  (`download.alac_repair_remote_enabled: true` with a configured public `https://`
  `download.alac_repair_remote_url`), AMDL runs the
  [v2 challenge-response repair protocol](alac-repair-protocol.md) on damaged tracks before
  recording `ALACDamage`, writing `AlacBroken`, applying local concealment, or transcoding
  to FLAC (temporarily staging `.m4a` before FLAC encoding so repaired audio reaches `.flac`
  bit-accurately). Verified repairs clear the damage record completely; misses, master
  mismatches, or timeouts fall back seamlessly to the configured local
  `download.alac_escape_repair` mode without failing the download.
- Garbage from the first frame on, such as a stale fragment data offset or corrupt
  codec frame.
- A file cut short: samples past the end of its media data, or a box past the end of the
  file.

Verification runs entirely in pure Go with zero external tools: it checks every
sample's position against the `mdat` boxes, entropy-parses every ALAC packet down to its
END element (repairing missing terminators inline), verifies every AC-3 and E-AC-3
syncframe against ETSI TS 102 366 CRC-16, and validates every AAC (`mp4a`)
`raw_data_block` syntactic header.

With `check_integrity` false neither the check nor the ALAC repair runs: a damaged file is
saved, and its slot is recorded as downloaded.

## ReplayGain

Progressive M4A output always preserves Apple Music's ISO/IEC 14496-12 `moov/trak/udta/ludt`
loudness box (`tlou` / `alou`), even when ReplayGain tagging is off.

When `download.replaygain` is set to `"track"` or `"album"`, AMDL computes and writes
ReplayGain 2.0 tags (`-18 LUFS`, sample peak) purely in Go with zero external tools for
stereo downloads (multichannel Dolby Atmos `ec3` and AC-3 `ac3` are skipped):

- **Lossless (`alac` / `flac`)**: exact ITU-R BS.1770-4 / EBU R128 K-weighted gated loudness
  and sample peak. Both streaming ALAC-to-FLAC and streaming ALAC-to-M4A compute loudness
  inline during live fragment decryption (overlapped with network download via
  `amcore-hiro-go/mp4` `SampleObserver` and adaptive multi-core ALAC packet decoding),
  avoiding any post-download file re-read; disk-based fallback analysis (used on partial
  album retries) also decodes ALAC in bounded multi-core batches.
- **Lossy stereo (`aac`, `he`, `xhe`, binaural/downmix)**: derives track gain and sample peak
  from Apple's embedded `ludt/tlou` ITU-R BS.1770 measurement; album gain uses duration-weighted
  energy integration with BS.1770 relative gating (avoiding Apple's `alou = max(tlou)` bias).
- **Tags**: FLAC writes uppercase Vorbis Comments (`REPLAYGAIN_TRACK_GAIN`,
  `REPLAYGAIN_TRACK_PEAK`, `REPLAYGAIN_ALBUM_GAIN`, `REPLAYGAIN_ALBUM_PEAK`); M4A writes
  lowercase `com.apple.iTunes` freeform atoms (`replaygain_track_gain`, etc.).
- In `"album"` mode, track tags are committed immediately. Album gain is finalized
  per quality slot using files recorded for that album. Pending or failed rows
  defer finalization. A song link can create a record containing only the selected
  track, so album gain can initially equal track gain. Adding the remaining tracks
  can update previously downloaded files in that slot. Audio samples are unchanged.
  Playlists and stations use track gain only. Choose `"track"` for track-only tags.

## Transfers

Encrypted media transfers have no whole-request deadline, because a 24-bit/192 kHz
track can be several hundred MB. Connecting, the TLS handshake and waiting for the
response headers are bounded by the HTTP transport; after that a transfer fails only
when no byte of the body arrives for 60 seconds, with an error naming the stall. An
Enhanced HLS checkpoint keeps the bytes that did arrive, so the retry resumes from there.
Playlists and manifests keep a 30-second limit on the whole request.

A checkpoint resumes with `Range`/`If-Range`: a resumed response is used only when its
`Content-Range` and validator prove it belongs to the bytes already held, and a server
that ignores the range restarts the transfer from zero rather than mixing two
representations.

## Concurrency

Limits are shared across jobs in one backend, not across replicas. The three config
keys set **ceilings** at startup, not targets the scheduler must fill. A run owns one
record; it may need just one selected song or hundreds of tracks.

| Pool | Size | Bounds |
| --- | ---: | --- |
| `download.max_running_jobs` | 16 (default) | Concurrent runs, including resolve and finalization |
| `download.max_parallel_downloads` | 16 (default) | Encrypted media transfers in flight |
| Extra Range requests / tail hedges | Up to 12 / 4 | Shared across tracks, with at most four regular streams per track; constrained-memory mode caps extras / hedges at 2 / 1 |
| Decrypts | CPUs (`GOMAXPROCS`) | Tracks in the decrypt stage, and the goroutines decrypting their samples |
| Cross-volume commits | 3 | Parallel file copies, not same-volume renames |
| Native store requests (`pools.wrapper_requests`) | 4 per account | Per-account `amcore-hiro-go` `StoreGate` concurrency for native `subPlaybackDispatch` manifests and FairPlay `/music/fps` key delivery; adaptive pacing within 2–6 requests/s |
| `catalog.max_parallel_requests` | 16 (default) | Apple control-plane HTTP: Catalog API, web token, HLS manifests, and lyrics |
| Artwork requests | 16 (8 constrained) | Dedicated cover CDN gate isolated from control-plane API/manifest traffic (plus 2 concurrent motion-cover video transfers) |
| Catalog rate | 10 per second | Sustained authenticated amp-api rate |
| Catalog burst | 16 | Token-bucket burst for the same traffic |

**Upgrading:** a saved `max_running_jobs` of 3 (including older desktop defaults)
still means at most three simultaneous runs. To let more single-song records overlap,
set **Jobs at once** to 16 and restart. No saved value is rewritten.

**Admission.** Bare song links are resolved in pages of 64 pending adds, so earlier
records can start before later lookups finish. The dispatcher always takes the next
run in queue order. It overlaps up to three initial reads, bounded by both ceilings.
Each unresolved run reserves a third of the current transfer window (rounded up);
one-offs and lyrics/cover refreshes keep that reservation. Once an audio run plans,
its actual outstanding quality slots replace the estimate, not the album's track
count. Each persisted outcome frees demand. A run waiting only on artwork or album
finalization counts against the run ceiling but no longer reserves a transfer.
This lets a batch of independent one-song plans fill all 16 default slots
without starting 16 large playlists. The estimate is not a transfer permit: a newly
resolved plan can be larger, but all tracks still go through the shared pools.

**Backpressure.** The dispatcher samples the same download window that governs
transfers when claiming work. Slow cross-volume copies, a post-download backlog or
large outstanding checkpoints can shrink it. Existing runs drain without cancellation;
planning, slot outcomes and run exits trigger new admission checks. The media pools
also withhold returning permits during pressure, including within a single large run.
Neither the worker ceiling in `GET /system` nor the configured transfer ceiling changes.

Decryption runs directly in-process via hardware-accelerated AES-128-CBC
(`amcore-hiro-go/fairplay`, zero-CGO Plan 9 AVX-512 VAES / AVX2 VAES / AES-NI / ARMv8
Crypto kernels, with pure-Go fallback): for each FairPlay `skd://` key URI,
`amcore-hiro-go` performs SPC v2 / CKC acquisition directly against Apple's FPS endpoint
and caches the unwrapped content key in memory and on disk (`KeyStore` under `keys/`)
across jobs and restarts, so repeated or retried tracks reuse cached keys with zero extra
network round-trips. Once a track holds its in-flight permit, its uncached keys are
fetched in the background while its media downloads (`internal/media#keyPrefetch`,
`internal/wrapper#Client.PrefetchKeys`), queued at lower `StoreGate` priority
(`ampapi.WithPriority`) so decrypt-ready `PrepareKeys`/`Key` calls cut ahead of
speculative background prefetches. The fetch belongs to the codec attempt, so a transfer
retry does not ask again; a downloaded track whose keys are not in yet stays
`waiting_decrypt`, without holding a decrypt permit, until they arrive.
Media already downloaded but not yet decrypted is additionally held back by internal
in-flight backpressure — with `D` download and `X` decrypt permits the internal in-flight
ceiling is `D+X`.

On a catalog HTTP 429 the shared request gate honours `Retry-After` for that upstream
host (capped at 60 seconds) and normally retries a replayable request once. The
catalog token bucket and per-account store pacing are separate from run admission.
Queued display metadata competes at background priority. A running job joining a
shared catalog lookup can promote that lookup instead of duplicating it.

When several jobs compete for a full pool, permits go to the **earliest submitted**
unfinished job, so jobs tend to complete one after another rather than all creeping
forward together. Recovered jobs keep their original submission time and do not lose their
place across a restart. Priority only matters while the pool is saturated — when the
leading job cannot fill it, spare permits go straight to later jobs, so no throughput is
wasted. URL validation, quality probes and other interactive API requests never queue
behind jobs.

`download.progress_event_interval_ms` is documented in [api.md](api.md#events).

## Encrypted checkpoints

Every Enhanced HLS track streams its encrypted media into a resumable checkpoint in
`download.temp_dir` and is read back fragment by fragment during decrypt, straight into
the pure-Go progressive M4A muxer; no plaintext whole-track file is written. RAM stays fragment-sized, but the
encrypted checkpoint and the flattened output coexist in `temp_dir` — roughly two
track-sized files per held track. A track holds its checkpoint from its download until its
decrypt ends, so up to `D+X` tracks (the in-flight ceiling above) hold one at a time.

A checkpoint resumes with a validated `Range` request after an interrupted transfer, a
retry or a restart, and belongs to its job: a failed or recoverable job keeps it for the
retry, while a completed, cancelled or deleted job removes it. Pointing `temp_dir` at a
tmpfs keeps the checkpoints in RAM, which then has to hold that peak.

2.0 removed `download.memory_mode`, whose `high` value kept each encrypted track in RAM
instead of a checkpoint;
[benchmarks.md](benchmarks.md#memory-modes-after-in-process-decryption) has the measurements
behind it.

## Lyrics

Each track with lyrics takes one request, started asynchronously (in parallel
with the embedded cover fetch and audio transfer / key prefetch) by the first
codec attempt whose output path is free and joined in
`internal/media#Downloader.finalizeTrackOutput` before sidecars and tags are
written, so a track already on disk takes none and enrichment latency overlaps
with the audio transfer. It asks for Apple's word-timed TTML
with the translation in `catalog.language` (or the account storefront's default language when
empty, when Apple has one) and the romanization, or
Apple's plain text when that is all there is, always from the storefront of the account
whose media-user-token it carries.

- With a `media-user-token` ([Configuration](configuration.md#the-media-user-token)), the
  backend asks `amp-api`'s `syllable-lyrics` directly (`internal/media#playbackClient`),
  sharing the catalog gate and `catalog.proxy`. If Apple rejects the token (`401`/`403`)
  or returns an unproven `404` (before the token has recently succeeded on lyrics), the
  request falls back to the in-process native engine (`amcore.Manager.Lyrics`), which can
  force-refresh the `media-user-token` and retry once (with plain-text fallback when a
  song has no syllable-timed document). `5xx`, `429` or timeouts are retried like any
  other required read (`download.max_attempts`).

Everything else is derived from that one document:

- `download.embed_lyrics` — write LRC into the audio tag.
- `download.lyrics_files` — sidecars next to the audio: `lrc` (inherits the shared lyric defaults)
  and `ttml` (Apple's document unchanged, which keeps word timing, the translation, the
  romanization, background vocals and duet voices). A song with only plain-text lyrics
  gets no `.ttml`, even when Apple wraps it in a TTML document marked
  `itunes:timing="None"`.
- `download.lyrics_timing` — `line` stamps each LRC line; `word` writes enhanced LRC
  (`[mm:ss.xx]<mm:ss.xx>word <mm:ss.xx>word<mm:ss.xx>`). Songs Apple does not time word by
  word stay line by line. Background vocals stay on their line, in Apple's parentheses.
- `download.lyrics_extras` — `translation`, `pronunciation` (romanization) as extra LRC
  lines with the line's timestamp, skipped when they read the same as the line.
- `download.lyrics_file_timing` and `download.lyrics_file_extras` override only the
  `.lrc` file. Each defaults to `""` and follows its corresponding setting above, even
  with embedding off. Timing accepts `line` or `word`. Extra lines accept `none`,
  `translation`, `pronunciation` or `both`.

For example, to embed line-timed lyrics with a translation and save word-timed
lyrics without extra lines, use the following settings for downloads and lyrics refreshes.

```yaml
download:
  embed_lyrics: true
  lyrics_timing: line
  lyrics_extras: [translation]
  lyrics_files: [lrc]
  lyrics_file_timing: word
  lyrics_file_extras: none
```

A lyrics fetch or conversion failure never aborts the audio download: the file is saved
without lyrics and the item's status explains why. Each item also carries a
`lyrics_status` of `fetched`, `failed`, `none` (catalog reports no lyrics) or `disabled`
(`embed_lyrics` is off and `lyrics_files` is empty).

## Simulate mode

`simulate.enabled` swaps the media backend, not the pipeline. Catalog metadata and
Enhanced HLS media selection run for real, and then the same pipeline code runs as for
a real download: the same statuses, progress bands, status messages, events, retries
and codec fallback. Only the backend's work is pretended: transfers and decryption are
paced by a speed drawn from `simulate.min_speed_kbps`..`max_speed_kbps`, cover art and
lyrics are stand-ins, and no media file is written or decrypted. A catalog playlist
is used as-is. If it's missing, a configured wrapper can be asked for a device
playlist. Without a manifest or usable account, AAC and HE-AAC can use simulated
renditions. Network errors, expired sessions and rate limits are reported instead
of being treated as missing renditions. No WebPlayback fallback or key request is
made for the simulated transfer. An output that already exists on disk is still
reported as skipped (with `download.overwrite_existing`, as downloaded again), and
simulate mode never deletes or replaces a real file. A simulated run records its slots as
downloaded like a real one, so a disk check finds their files missing.

## Output paths

Songs, albums and artists land in one library, laid out by `download.library_path_format`;
playlists and stations each keep their own template. Every template is resolved relative
to `download.downloads_dir`. The last segment is the file name and gets `.m4a` appended.
Every segment is sanitised independently, so a template value can never create extra
directories. How a segment is cleaned (reserved characters, leading and trailing dots, the
240-byte cap) is in [Architecture](architecture.md#5-output-paths).

| Key | Default |
| --- | --- |
| `download.library_path_format` | `library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}` |
| `download.playlist_path_format` | `playlists/{PlaylistName}/{SongNumber:02d}. {SongName}` |
| `download.station_path_format` | `stations/{StationName}/{SongNumber:02d}. {SongName}` |

A track copy has one library path per slot, whichever add downloads it; records, not
files, say what is downloaded ([Library, records and slots](#library-records-and-slots)).
The path comes from the
track's placement: its album and its position in that album's
track list (`internal/media#libraryTrackPath`).

- Folder segments take only the album's own values (`{AlbumArtist}`, `{PrimaryAlbumArtist}`, `{AlbumName}`,
  `{AlbumId}`, `{ReleaseDate}` — optionally formatted as `{ReleaseDate:<layout>}`, `{ReleaseYear}`), and one of them must name `{AlbumName}`
  or `{AlbumId}`, so one album is exactly one folder, known from an album summary alone.
  `{PrimaryAlbumArtist}` takes the first credited artist from Apple's structured artist
  relationship and falls back to `{AlbumArtist}` (for example on "Various Artists" compilations)
  without splitting band names containing `&`.
- The file name is expanded from the album's own entry for the track, with the album's
  values, so a single song lands where its album's download puts it even when its own
  song read names it differently. Use `{ArtistName}` in the file name when you want each
  track's performer rather than `{AlbumArtist}` (for example on compilation albums:
  `library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {ArtistName} - {SongName}`).
- Optional `download.disc_folder_format` (empty by default) inserts a single-segment disc
  subfolder under the album folder only when a library album spans multiple discs
  (`discCount > 1`), such as `CD{DiscNumber}` (`CD1`, `CD2`) or `Disc {DiscNumber}`
  (`Disc 1`, `Disc 2`). Single-disc albums stay flat, standalone album covers (`cover.*`)
  stay in the parent album folder (matching Navidrome, Jellyfin, Emby and Plex), and
  setting `disc_folder_format` also allows `{TrackNumber}` alone in the library file name.
- In **Storage & files → Embedded tags**, uncheck the tags to omit from new
  downloads. The equivalent `download.disabled_tags` list uses uppercase Vorbis
  names for both containers, e.g. `[ARTISTSORT, TITLESORT]`. The default empty
  list writes all available tags. Lyrics, artwork, naming, lyrics refreshes and
  existing files are independent. ALAC-to-FLAC migration preserves existing tags.
- **Quality → File verification → Mark files with damaged source audio** controls the
  diagnostic tag independently of the regular tag grid. When
  `download.check_integrity` detects damaged Apple Music ALAC frames, AMDL
  embeds a semicolon-delimited report
  (`----:com.apple.iTunes:AlacBroken` in M4A, `ALACBROKEN` in FLAC, omitted on
  clean tracks and non-ALAC codecs) using 0-based `#<frame>@<sec>:<verdict>`
  coordinates. Turning off the marker adds `ALACBROKEN` to
  `download.disabled_tags` without changing the other tags.
- The optional [Multi-artist separator rule](processing-rules.md) joins structured multi-artist
  lists in `{ArtistName}` and `{AlbumArtist}` output path templates as well as embedded
  M4A `©ART` and `aART` tags (for example `"; "` turns two credited artists into
  `Calvin Harris; Disciples`, while leaving single artist names such as `Simon & Garfunkel`,
  compilations, and sort/performer tags unchanged). Whenever Apple returns multiple
  structured artists, tagging by default also embeds single-atom multi-value `ARTISTS` and
  `ALBUMARTISTS` iTunes freeform atoms (`----:com.apple.iTunes:ARTISTS` / `ALBUMARTISTS`)
  and repeated Vorbis fields in FLAC. Indexers that use the display string alone
  may group all artists under one name. See the [scanner results](media-compatibility-2026-12.md).
- `{SongNumber}` is the track's number in its album as released: Apple's track number,
  counting on across the disc boundary instead of restarting (disc 2 of a 12-track first
  disc starts at 13). A storefront can withhold a track from the album's track list (cn
  lists 9 of the 10 tracks of album 1524443761); the tracks after it keep their numbers,
  so track 3 is still `03.`. Withheld tracks are not counted as missing: an album is
  complete when every track the list names is downloaded. A track withheld last on a disc
  moves the next disc's numbers, which the list cannot show, and an album whose tracks
  carry no track numbers is numbered in list order. The file name must contain
  `{SongNumber}`, or both `{DiscNumber}` and
  `{TrackNumber}`: `{TrackNumber}` alone repeats `01, 02, …` once per disc, and two
  identically titled tracks on different discs would share a path.
- `{Tag}` expands Apple Digital Master (`[M]`) and content rating (`[E]` / `[C]`),
  space-joined when both apply — using album metadata in folder segments and track metadata
  in the file name. Playlist and station variables are rejected; `{Codec}` (and `{Quality}`
  only alongside `{Codec}`) are allowed in the file name only, never in folder segments, so
  every quality of an album shares its folder.
- A single song job reads the song's album to find its position; that read is required,
  and a song without an album, or missing from its album's track list, fails.
- An artist job files each album under its own album artist, so a compilation the artist
  appears on lands in the compilation's folder.

Names come from the album in `catalog.language` (or the storefront's default language when
empty), so changing the language, Apple renaming
an album or editing the template makes files at the old paths count as missing, and they
download again.

With defaults, a library track lands at:

```text
data/downloads/library/{AlbumArtist}/{AlbumName}/{SongNumber:02d}. {SongName}.m4a
```

In a playlist or station, `{SongNumber}` is the position in the list. The full variable
list is in the `download` section of
[`configs/config.example.yaml`](../configs/config.example.yaml). Numeric variables —
`{SongNumber}`, `{DiscNumber}`, `{DiscCount}`, `{TrackNumber}`, `{TrackCount}` — support
`:02d` padding. `{ReleaseDate}` supports an optional bounded date layout made of `YYYY`, `YY`,
`MM`, `DD` and `-`, `.`, `_`, or space separators (for example `{ReleaseDate:YYYY.MM.DD}`,
`{ReleaseDate:YYYYMMDD}`, `{ReleaseDate:YYMMDD}`, `{ReleaseDate:YYYY.MM}`): ISO timestamps
have their time suffix stripped and partial dates omit missing components without dangling
separators. `{TrackCount}` is the number of tracks on that track's disc, not the whole
release. Unknown variables without a format spec are preserved literally.

### Library, records and slots

An album or catalog playlist that amdl downloads is a record, and its records alone say
what is downloaded: no search, lookup or plan stats a file. A run of a record resolves it
in its pinned storefront (the link's when an account serves it, else the default account's; one
that storefront does not have is looked for in the other accounts' storefronts and pinned to
the first that has it, `internal/media#Downloader.resolveRecord`) and plans its slots from the records
(`internal/jobs#Manager.PlanRun`): the main quality of each wanted track that is pending,
or failed with its backoff over. Each slot claims its path in the store before anything
is downloaded (`internal/jobs#Manager.ClaimSlot`), so two records whose templates give
the same path fail the second with `path_taken` instead of overwriting the first.

The one stat left is at that claim (`internal/media#trackRun.handleExistingOutput`): a
file already at the slot's path, put there by hand or by an earlier install, is adopted as
the slot's file, `skipped_existing`, without a download. The slot records the file's
quality: the selected stream's when the file's audio sample entry is of the selected
codec's kind, else the codec the entry names (`internal/media#adoptedCodec`); an entry it
cannot read, or an AAC one under another selected codec, leaves the quality unknown. With `download.overwrite_existing`
on, every run (an add, a retry, the library monitor) downloads the track instead and
replaces that file. A reset of a done slot downloads it again to its stored path whatever
the key. Either way the new file replaces the old one only once it is complete, then its
lyrics files, so a failed or paused run leaves the old file as it was.

A library track copy has one path per slot: the main slot takes the plain template name,
and another quality of a downloaded track is named after it with a quality suffix,
`01. Song [ALAC 24-bit_96 kHz].m4a` (`internal/media#qualitySuffixedPath`), unless the
file name names `{Codec}` or `{Quality}`. The path of a file a slot completed stays its
path when the template changes; a slot that never completed is named by the template
again on each attempt. Playlists keep their own copies in their folders. A station is a
one-off run that downloads every track of its feed.

### Standalone covers

- `download.save_album_cover: true` — `cover.jpg` (or `.png`) in the album directory.
- `download.save_artist_cover: true` — `artist.jpg` (or `.png`) in the artist directory.
- `download.save_playlist_cover: true` — `cover.jpg` (or `.png`) in the playlist directory.
- `download.motion_cover_files: []` — optional animated cover `.mp4` loops (`square` writes
  `cover.mp4`, `tall` writes `cover_tall.mp4`) in the album directory (for album and library
  song downloads) or the playlist directory (for Apple curated playlists), using the rendition
  selected by `download.motion_cover_quality` (`hevc`, `h264`, or `balanced`). A covers reset
  rewrites enabled motion cover files alongside static covers; failures emit
  `standalone_cover_failed` (`phase: "motion_cover"`) without failing audio downloads.

Cover destinations are located through the library template's folders
(`internal/media#libraryCoverDirs`): the album cover goes into the deepest folder naming
`{AlbumName}` or `{AlbumId}`, and the artist cover into the deepest folder naming
`{AlbumArtist}` or `{PrimaryAlbumArtist}` — if no folder names the album artist, the artist
cover is skipped. Both
are the album's: the album artwork, and the album artist's picture, whichever job type
wrote the track. The extension and resolution follow `download.cover_format` and
`download.cover_size`. Embedded track artwork inherits those values by default, and can
optionally override them via `download.embed_cover_size` and `download.embed_cover_format`.
Playlists and stations are
flat directories: they can hold their own cover, but no album or artist covers are written
there.
