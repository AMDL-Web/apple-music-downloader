# Benchmarks

> Type: record
>
> Verified at 16d14b41 on 2026-12-31 (v2.8.3 massive-batch local CDN replay A/B benchmarks vs v2.8.2 across 6 realistic/adversarial network profiles, 184 real tracks / 8.11 GiB per run, 24 ABBA runs = 4,416 tracks / ~195 GiB), at 1be87326 on 2026-12-26 (v2.8.0+ FLAC in-place tagger, pure-Go ALAC→FLAC single-track and 8-track batch migration, and SQLite Schema v18–v21 query/index benchmarks), at 638055be on 2026-12-10 (faststart M4A branch on in-process `amcore-hiro-go`:
> live 3-run `perftrace` & `BenchmarkWriteMP4TagsIO`), at 99406277 on 2026-12-08 (v2.3.0 3-run
> clean live perftrace downloads & zero-CGO Plan 9 assembly kernels), at 71b51d3b on 2026-12-06
> (v2.2.1 5-host/6-tier fused decryption & Enhanced HLS overlap benchmarks), at a1c1a39c on
> 2026-12-05 (v2.2.0 verified benchmarks), at 72994e3 on 2026-11-01 (memory modes after
> in-process decryption), and at a6a6b46 on 2026-08-10 (earlier baseline sections); snapshot, not
> maintained.

Verified performance measurements across v2.8.3 (planar SIMD FLAC encoder with fused MD5, SIMD
ReplayGain 2.0 + fused ALAC inline verification, streaming HLS MV muxing, incremental batch
catalog start, and batch Range worker coordination under realistic simulated handshake/RTT/tail
replay), v2.8.0+ (in-place FLAC metadata padding reuse,
pure-Go lossless ALAC→FLAC transcoding & parallel library migration, and SQLite Schema v18–v21
composite/materialized query indexes), v2.4.x (default faststart M4A `ftyp → moov → free → mdat`,
`T = 0ms` job cover prefetch, and zero-copy head-`moov` tagging on in-process `amcore-hiro-go`),
v2.3.0 (3-run clean live end-to-end `perftrace` benchmarks with the historical `native-lite`
runtime, `extend[songs]=extendedAssetUrls` album fast path, and all three zero-CGO Plan 9
`amd64`/`arm64` assembly kernels), v2.2.1 (fused fragment decryption, parallel ALAC Rice
verification, converged Enhanced HLS download/decrypt overlap across 5 hosts and 6 storage
tiers), v2.2.0 (pure-Go muxing/verification, live CDN adaptive concurrent Range downloading, 3-OS
wrapper soak, SQLite Schema v10, and Synology DS923+ weak-CPU NAS benchmarks), followed by the
historical v2.0 and v1.x baseline snapshots.

> **Current pure-Go in-process (`amcore-hiro-go`, G4) benchmarks**: AMDL now embeds
> [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) directly in-process with zero
> external wrapper, zero `native-lite`, and zero QEMU (while retaining all three zero-CGO
> Plan 9 assembly kernels below). For full 4-album (`4,036.5 MiB` / 74-track) multi-generation
> comparisons (`G0`–`G4`), cold start (`49.7 ms`), RSS, and live Hiro download traces, see
> [docs/hiro-benchmarks.md](hiro-benchmarks.md).

## v2.8.3 massive-batch local CDN replay benchmarks (`v2.8.2` vs `v2.8.3-rc.1`)

Measured on 2026-12-31 comparing clean builds of `v2.8.2` (`aa7ebc4b6`) against `v2.8.3-rc.1`
(`16d14b41a`, including PR `#865` planar SIMD FLAC + SIMD ReplayGain + fused ALAC verification +
MV/I/O optimizations and PR `#866` incremental batch track starts + Range worker coordination +
`amcore-hiro-go v1.47.0`) on an **AMD Ryzen 9 9900X** (12C/24T, Linux `amd64`, Btrfs NVMe,
`memory_mode: low`, `check_integrity: true`, `embed_cover: true`, `embed_lyrics: true`,
`replaygain: track`).

### Methodology & real recorded corpus

- **Corpus**: 9 complete real Apple Music JP storefront albums recorded once through a strict
  local HTTPS replay proxy — **184 distinct real tracks (`8,306.71 MiB` / `8.11 GiB` per run)**
  spanning 16-bit/44.1 kHz Lossless, 24-bit/48 kHz and 24-bit/96 kHz Hi-Res ALAC, plus a
  separate 14-track Dolby Atmos (`ec3`, `366.25 MiB`) live `ffmpeg` decode smoke check (0 errors).
  The frozen offline cache holds **783 objects (`8,314.72 MiB`)** covering catalog API responses,
  HLS master/media playlists, encrypted `.mp4` assets, artwork, lyrics, and `subPlaybackDispatch`
  manifests, paired with **194 pre-warmed FairPlay keys** in an isolated `KeyCacheDir`.
- **Realistic network physics**: Each scenario runs in strict offline replay mode (**0 origin
  media/catalog/manifest misses**) with deterministic seeded per-connection TCP+TLS handshake
  delays on new `CONNECT` tunnels, per-host TTFB/RTT + jitter (`api`, `m3u8`, `media`, `artwork`),
  dual-tier per-connection + global link bandwidth caps, and deterministic slow-edge chunks.
- **Scale & fairness**: **6 scenarios × 2 ABBA interleaved rounds = 24 complete 184-track runs**
  (**4,416 tracks / ~195 GiB total audio processed**), each in a fresh isolated `amdl serve`
  process, empty SQLite DB, and empty `downloads`/`tmp` directories.
- **Bit-exact integrity**: 0 failed jobs across all 216 submitted album jobs; **144 / 144**
  sampled tracks (24/24 per scenario) matched **100% bit-exact decoded PCM SHA-256** (`ffmpeg -map 0:a:0 -f hash`)
  between `v2.8.2` and `v2.8.3-rc.1` (including ALAC→FLAC `go-flac` vs planar SIMD `flacenc`).

| # | Recorded Real Album (JP Storefront) | Tracks | Workload Profile |
| --- | --- | ---: | --- |
| 1 | *Fate/stay night [Realta Nua] Soundtrack Reproduction* (`1576634760`) | 62 | High track-count short/medium Lossless OST |
| 2 | *THE TORTURED POETS DEPARTMENT: THE ANTHOLOGY* (`1742057774`) | 31 | Large anthology (`subPlaybackDispatch` manifest path) |
| 3 | *1989 (Taylor's Version) [Deluxe]* (`1713845538`) | 22 | Hi-Res Lossless deluxe album |
| 4 | *STRAY SHEEP* (`1538265733`) | 15 | Standard Lossless album |
| 5 | *After Hours* (`1499378108`) | 14 | Lossless (+ separate 14-track Dolby Atmos `ec3` smoke) |
| 6 | *迷跡波* (`1783644603`) | 13 | Hi-Res 24-bit/48 kHz ALAC |
| 7 | *THE BOOK 3* (`1707581102`) | 10 | Hi-Res 24-bit/96 kHz ALAC |
| 8 | *THE BOOK* (`1542182291`) | 9 | Hi-Res 24-bit/96 kHz ALAC |
| 9 | *月姫 -A piece of blue glass moon- THEME SONG E.P* (`1580904295`) | 8 | Long Hi-Res 24-bit/96 kHz tracks |
| **Total** | **9 albums submitted concurrently per run** | **184** | **`8,306.71 MiB` (`8.11 GiB`) per run** |

### 1. End-to-end 6-scenario ABBA comparison (`v2.8.2` → `v2.8.3-rc.1`, 2-round means)

| Scenario (184 Tracks / 8.11 GiB per run) | Simulated Network & Runtime Profile | Wall Time (`v2.8.2` → `v2.8.3-rc.1`) | Effective Throughput | Process CPU Time | 1st Track Done | Peak RSS | Peak `tmp` | Conns / Reqs | PCM Parity |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | :---: |
| **S1 · Realistic WAN (ALAC+RG)** | `80 MB/s` link, `18 MB/s`/conn, `80±20 ms` HS, `70 ms` API / `35 ms` CDN RTT, `8%` slow (`+350 ms`, `2.5 MB/s`), `9` jobs / `8` parallel | `107.18 s` → **`106.33 s`** (`-0.8%`) | `77.5` → **`78.1 MiB/s`** *(98% link)* | `110.7 s` → **`52.8 s`** (**`-52.3%`**) | `1.87 s` → `1.94 s` | `667.9` → **`646.4 MiB`** (`-3.2%`) | `1,009.8` → **`914.2 MiB`** (`-9.5%`) | `212 / 1,599` → `216 / 1,596` | `24/24` |
| **S2 · Fast CDN (FLAC L5+RG)** | `250 MB/s` link, `45 MB/s`/conn, `50±10 ms` HS, `45 ms` API / `20 ms` CDN RTT, `4%` slow (`+200 ms`, `5 MB/s`), `9` jobs / `12` parallel | `37.41 s` → **`35.46 s`** (**`-5.2%`**) | `217.9` → **`230.1 MiB/s`** (`+5.6%`) | `169.2 s` → **`92.1 s`** (**`-45.6%`**) | `1.02 s` → **`0.86 s`** (`-15.6%`) | `598.7` → **`573.7 MiB`** (`-4.2%`) | `1,335.7` → **`1,218.7 MiB`** (`-8.8%`) | `214 / 1,483` → **`209 / 1,466`** | `24/24` |
| **S3 · Cross-Region High-RTT + Slow-Tail (ALAC+RG)** | `100 MB/s` link, `15 MB/s`/conn, `140±30 ms` HS, `120 ms` API / `85 ms` m3u8 / `70 ms` CDN RTT, `15%` slow (`+550 ms`, `1.8 MB/s`), `9` jobs / `8` parallel | `114.04 s` → **`112.87 s`** (`-1.0%`) | `73.0` → **`73.8 MiB/s`** | `109.7 s` → **`53.0 s`** (**`-51.7%`**) | `2.17 s` → **`1.94 s`** (`-10.7%`) | `583.2` → **`556.4 MiB`** (`-4.6%`) | `822.3` → `931.0 MiB` | `189 / 1,386` → `186 / 1,404` | `24/24` |
| **S4 · Unthrottled Ceiling (ALAC+RG)** | Unlimited BW, `60±15 ms` HS, `55 ms` API / `25 ms` m3u8 / `20 ms` CDN RTT, `9` jobs / `12` parallel | `12.21 s` → **`12.05 s`** (`-1.3%`, NVMe ceiling) | `680.5` → **`689.5 MiB/s`** (`916 trk/m`) | `118.5 s` → **`55.8 s`** (**`-52.9%`**) | `1.04 s` → **`0.95 s`** (`-8.6%`) | `571.6` → `582.3 MiB` | `1,690.5` → `2,103.7 MiB` | `236 / 1,445` → **`209 / 1,287`** (**`-11.4% / -10.9%`**) | `24/24` |
| **S5 · Unthrottled Ceiling (FLAC L5+RG)** | Unlimited BW, `60±15 ms` HS, `55 ms` API / `25 ms` m3u8 / `20 ms` CDN RTT, `9` jobs / `12` parallel | `28.55 s` → **`17.24 s`** (**`1.66×` / `-39.6%`**) | `285.9` → **`474.3 MiB/s`** (**`+65.9%`**, `642 trk/m`) | `171.9 s` → **`95.8 s`** (**`-44.3%`**) | `1.31 s` → **`0.96 s`** (**`-26.2%`**) | `444.6` → `480.9 MiB` | `1,197.3` → `1,370.7 MiB` | `224 / 1,670` → **`217 / 1,510`** (`-9.6%` reqs) | `24/24` |
| **S6 · 4-Core Constrained CPU (FLAC L5+RG)** | `GOMAXPROCS=4`, `120 MB/s` link, `30 MB/s`/conn, `60±15 ms` HS, `55 ms` API / `25 ms` CDN RTT, `5%` slow (`+250 ms`, `4 MB/s`), `9` jobs / `8` parallel | `72.85 s` → **`71.58 s`** (`-1.7%`) | `111.9` → **`114.0 MiB/s`** *(99% link)* | `157.1 s` → **`84.4 s`** (**`-46.3%`**) | `1.32 s` → **`1.09 s`** (**`-17.5%`**) | `567.5` → **`564.7 MiB`** | `1,036.2` → `1,038.1 MiB` | `218 / 1,612` → `220 / 1,616` | `24/24` |

### 2. Per-stage `perftrace` breakdown (`v2.8.2` → `v2.8.3-rc.1`, 2-round means)

| Scenario | `decrypt_tail` Mean (Post-CDN Tail) | `decrypt_tail` P95 | `decrypt_mux` Mean (Non-Overlapped) | `decrypt_mux` Sum (184 Tracks) | `cdn_download` P95 | `tag` Mean |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| **S1 · Realistic WAN (ALAC+RG)** | `11.66` → **`2.16 ms`** (**`5.4×`**) | `39.96` → **`9.95 ms`** | `125.61` → **`59.34 ms`** (**`2.12×`**) | `5.96` → **`2.70 s`** | `10,218` → **`10,036 ms`** | `0.53` → **`0.48 ms`** |
| **S2 · Fast CDN (FLAC L5+RG)** | `217.28` → **`62.34 ms`** (**`3.5×`**) | `462.15` → **`153.27 ms`** | `860.28` → **`434.53 ms`** (**`1.98×`**) | `83.04` → **`42.13 s`** | `4,154` → `4,263 ms` | `0.57` → `0.65 ms` |
| **S3 · Cross-Region Slow-Tail (ALAC+RG)** | `8.90` → **`1.56 ms`** (**`5.7×`**) | `33.22` → **`4.30 ms`** | `140.28` → **`82.33 ms`** (**`1.70×`**) | `6.17` → **`3.53 s`** | `12,684` → **`11,841 ms`** (`-6.6%`) | `0.62` → **`0.59 ms`** |
| **S4 · Unthrottled Ceiling (ALAC+RG)** | `50.84` → **`28.85 ms`** (**`1.8×`**) | `160.17` → **`123.88 ms`** | `378.00` → **`278.43 ms`** (**`1.36×`**) | `27.67` → **`20.59 s`** | `956` → `1,011 ms` | `2.41` → `2.62 ms` |
| **S5 · Unthrottled Ceiling (FLAC L5+RG)** | `771.46` → **`284.56 ms`** (**`2.7×`**) | `1,663.96` → **`614.71 ms`** | `805.25` → **`520.04 ms`** (**`1.55×`**) | `29.61` → `33.51 s` *(more tracks off live path)* | `506` → `879 ms` | `0.74` → `1.06 ms` |
| **S6 · 4-Core Constrained (FLAC L5+RG)** | `144.68` → **`63.75 ms`** (**`2.3×`**) | `362.48` → **`156.03 ms`** | `843.32` → **`417.51 ms`** (**`2.02×`**) | `88.55` → **`42.58 s`** | `6,531` → `6,726 ms` | `0.61` → **`0.53 ms`** |

### Reading the v2.8.3 numbers

- **Universal 44%–53% CPU reduction across every workload**: Fusing progressive M4A ALAC
  verification with SIMD ReplayGain (`OnDecodedALAC`) eliminates the second ALAC decode pass and
  cuts total ALAC+RG CPU time by **51.7%–52.9%** (`S1`, `S3`, `S4`). Switching ALAC→FLAC to the
  planar SIMD `flacenc` encoder with fused planar MD5 and overlap-warmup SIMD ReplayGain cuts
  total FLAC+RG CPU time by **44.3%–46.3%** (`S2`, `S5`, `S6`) and slashes non-overlapped
  `decrypt_mux` latency in half (`~850 ms → ~425 ms`).
- **1.66× end-to-end FLAC throughput ceiling (`S5`)**: Removing the bandwidth cap unmasks the
  compute speedup directly—184 tracks (`8.11 GiB`) transcode to FLAC L5 with ReplayGain and full
  integrity verification in **`17.24 s`** vs `28.55 s` (`474.3` vs `285.9 MiB/s`, `642` vs `387`
  tracks/min). On unthrottled ALAC (`S4`), both builds saturate the Btrfs NVMe write ceiling
  (`~16.6 GiB` written in `12.0 s` ≈ `1.38 GiB/s` under `memory_mode: low`), while `v2.8.3-rc.1`
  uses **52.9% less CPU**, **11.4% fewer TCP+TLS handshakes**, and **10.9% fewer HTTP requests**.
- **Link-bound WAN & 4-core profiles (`S1`, `S3`, `S6`)**: When capped at `80–120 MB/s`, both
  builds saturate 95%–99% of the simulated WAN pipe; `v2.8.3-rc.1` holds that saturation with
  roughly half the CPU headroom, **2.3×–5.7× shorter post-CDN `decrypt_tail`**, and lower peak
  RSS (`-3.2%` to `-4.6%`) and `tmp` (`-8.8%` to `-9.5%` in `S1`/`S2`). Note that `S1`/`S3` slow
  edges simulated steady `1.8–2.5 MB/s` streams rather than hard stalls (`0 B/s`), so guarded
  final-chunk hedging (`hedged_attempts`) was not triggered in these runs.

## v2.8.0+ FLAC in-place tagging, ALAC→FLAC migration & SQLite Schema v18–v21 benchmarks

Measured on 2026-12-26 at `1be87326` on an AMD Ryzen 9 9900X (24 threads, Linux `amd64`,
`go1.27.5`, Btrfs NVMe) via 3-round `go test -run=^$ -bench=... -benchmem -count=3`:

### 1. Pure-Go FLAC in-place tagging & lossless ALAC→FLAC migration (`internal/media`, `internal/upgrade`)

| Benchmark | 3 Rounds (`ns/op`) | Median | Throughput (Median) | Alloc / op |
| --- | --- | ---: | ---: | ---: |
| `BenchmarkWriteFLACMetadataInPlace` (padding-reusing FLAC re-tag) | `18.82 / 10.72 / 11.50 µs` | **`11.50 µs`** | — | `24.8 KiB` (`34 allocs`) |
| `BenchmarkTranscodeALACToFLAC24Bit48k` (single 24-bit/48 kHz track) | `39.68 / 54.93 / 57.54 ms` | **`54.93 ms`** | **`138.4 MB/s`** | `44.9 MiB` (`1,819 allocs`) |
| `BenchmarkALACToFLACToolBatch8Tracks` (`alac-to-flac-v1` 8-track batch) | `125.5 / 109.7 / 123.3 ms` | **`123.3 ms`** | **`328.8 MB/s`** | `342.7 MiB` (`8,323 allocs`) |

### 2. SQLite Schema v18–v21 Apple Library & activity-sort query benchmarks (`internal/db`)

| Benchmark | 3 Rounds | Median | Alloc / op | Speed-up / Note |
| --- | --- | ---: | ---: | --- |
| `BenchmarkAppleLibraryScanVsOffset` (`5,000` items, `offset_200` vs `single_pass`) | `29.13 / 30.03 / 18.71 ms` vs `4.50 / 3.65 / 8.09 ms` | `29.13 ms` → **`4.50 ms`** | `9.75 MiB` → **`2.56 MiB`** | **`6.5×` faster**, `-73.8%` alloc |
| `BenchmarkAppleLibraryScanVsOffset` (`25,000` items, `offset_200` vs `single_pass`) | `294.7 / 316.5 / 491.1 ms` vs `70.0 / 70.6 / 63.4 ms` | `316.5 ms` → **`70.0 ms`** | `48.76 MiB` → **`12.79 MiB`** | **`4.5×` faster**, `-73.8%` alloc |
| `BenchmarkListAlbumsSortActivityVsAdded` (`5,000` albums / `20,000` runs, `added` vs `activity`) | `619.3 / 717.1 / 594.1 µs` vs `531.7 / 520.6 / 571.0 µs` | `619.3 µs` → **`531.7 µs`** | `589 KiB` (`3,958 allocs`) | Flat early-stop via v19 `activity_at` index |
| `BenchmarkMarkFileDonePlaylist5000` (`5,000`-track playlist rollup) | `691.1 / 832.8 / 1,101.6 ms` | **`832.8 ms`** | `51.66 MiB` | Full 5,000-track rollup pass |

## v2.4.x faststart M4A & `T = 0ms` cover prefetch benchmarks (in-process `amcore-hiro-go`)

Measured on 2026-12-10 on an AMD Ryzen 9 9900X (24 threads, Linux `amd64`, Btrfs NVMe) running
the pure-Go in-process `amcore-hiro-go` backend (`embed_cover: true`, `embed_lyrics: true`,
`save_album_cover: false`, `check_integrity: true`, zero external wrapper, zero FFmpeg).

### 1. Zero-copy head-`moov` faststart tagger (`BenchmarkWriteMP4TagsIO`, 3 rounds)

Workload: `64 MiB` media payload + `1 MiB` embedded JPEG cover (`go test -run=^$ -bench=BenchmarkWriteMP4TagsIO -benchmem -count=3 ./internal/media`):

| Implementation | 3 Rounds (`ns/op`) | Median | Mean | Throughput (Median) | Speed-up |
| --- | --- | ---: | ---: | ---: | ---: |
| `legacy-whole-file` (`go-mp4tag` `/tmp` copy) | `37.70 / 37.66 / 38.65 ms` | `37.70 ms` | `38.00 ms` | `1,780 MB/s` | `1.0×` |
| `head-moov-inplace-fast` (`ftyp → moov → free → mdat`) | `1.393 / 1.403 / 1.409 ms` | **`1.40 ms`** | **`1.40 ms`** | **`47,839 MB/s`** | **`26.9×` median (`27.1×` mean)** |

### 2. Live 3-run clean end-to-end `perftrace` downloads (JP storefront, README traces)

Methodology: 1 CDN warmup pass followed by **3 independent clean runs** per track (fresh backend
process, empty SQLite DB, empty output/temp directory on Btrfs NVMe), traced end-to-end with
`tools/perftrace -submit`. Every finished `.m4a` was verified on disk for canonical faststart
box order (`ftyp ('M4A ') → moov → free → mdat`, 32-bit `stco`, zero `co64`) and full
`ffmpeg -v error -f null -` decode (0 errors).

| Track | Codec / Size | 3 Runs (Wall from `record_resolve`) | Median | Mean | `T = 0ms` `prefetch_cover` (Median) | Post-CDN Tail (Median) | Verified Faststart Layout |
| --- | --- | ---: | ---: | ---: | ---: | ---: | --- |
| *Hotel California* (Eagles) | ALAC 24-bit/192 kHz (`245.1 MiB`) | `4.44 / 4.49 / 5.50 s` | **`4.49 s`** | `4.81 s` | `175.3 ms` *(0.02 ms `enrich_cover`)* | **`3.5 ms`** (`tag 2.3 ms`) | `ftyp (28 B) → moov (1.02 MiB) → free (28.0 KiB) → mdat (244.0 MiB)` (`stco`) |
| *Blinding Lights* (The Weeknd) | Dolby Atmos E-AC-3 (`22.4 MiB`) | `1.04 / 0.86 / 0.99 s` | **`0.99 s`** | `0.96 s` | `145.4 ms` *(4.1 MiB 5000px art)* | **`5.5 ms`** (`tag 4.5 ms`) | `ftyp (28 B) → moov (4.09 MiB) → free (24.5 KiB) → mdat (18.3 MiB)` (`stco`, `edts`) |

> Note: On *Blinding Lights* Run 1, the `mzstatic` CDN edge stalled for `984.7 ms` on the `4.1 MiB`
> 5000×5000px cover; `peekOrWaitSize` respected its `300 ms` probe cap without deadlocking the mux
> and `mp4tag_fast` transparently completed via the pure-Go single-pass streaming faststart fallback
> (`tag = 9.98 ms`). On Runs 2 and 3 (including the `0.99 s` median run), `prefetch_cover` finished
> `118–145 ms` after `record_resolve` and both tracks hit the zero-copy head-`moov` in-place fast
> path (`tag = 4.48–4.75 ms`, `commit = 0.04–0.07 ms`).

These exact median-run spans back the transparent dark/light swimlane SVGs in
[`README.md`](../README.md) and [`README.zh-CN.md`](../README.zh-CN.md):

| Stage | *Hotel California* (`245.1 MiB`, `4.49 s` median, Run 2) | *Blinding Lights* (`22.4 MiB`, `0.99 s` median, Run 3) | Path |
| --- | ---: | ---: | --- |
| `record_resolve` + `plan_run` | `37.7 ms` (`0 → 38 ms`) | `36.9 ms` (`0 → 37 ms`) | Critical path |
| `select_stream` (`/m3u8`) | `712.0 ms` (`38 → 750 ms`) | `130.6 ms` (`37 → 168 ms`) | Critical path |
| `cdn_download` (4-stream Range) | `3,737.3 ms` (`65.3 MiB/s`, `750 → 4,488 ms`) | `815.4 ms` (`22.5 MiB/s`, `168 → 983 ms`) | Critical path |
| `prefetch_cover` (`T = 0ms` warmup) | `175.3 ms` (`38 → 213 ms`, `enrich_cover 0.02 ms`) | `145.4 ms` (`37 → 183 ms`, 4.1 MiB art) | Parallel (hidden before mux) |
| `enrich_lyrics` | *(no lyrics)* | `260.4 ms` (`168 → 428 ms`, `0 ms` wait) | Parallel (hidden) |
| `prefetch_keys` (in-process Hiro) | `341.7 ms` (`750 → 1,092 ms`, `0 ms` wait) | `418.8 ms` (`168 → 587 ms`, `0 ms` wait) | Parallel (hidden) |
| `live_decrypt_mux` (head `free` reserve) | `144 ms` compute (`1,092 → 4,458 ms`) | `5 ms` compute (`587 → 977 ms`, finished `6 ms` before CDN) | Parallel (hidden) |
| `decrypt_tail` + `verify` + `tag` + `commit` | `0.29 + 0.07 + 2.29 + 0.05 ms` = **`3.5 ms`** *(incl. inter-stage)* | `0.22 + 0.08 + 4.48 + 0.04 ms` = **`5.5 ms`** *(incl. inter-stage)* | Post-CDN tail (zero-copy faststart) |

## v2.3.0 live end-to-end download & zero-CGO assembly benchmarks

Measured on 2026-12-08 at `99406277` (`amcore-go v0.2.3`, `wrapperhost v0.3.2`, including
PR `#315`, `#316`, `#318`, `#319`) on an AMD Ryzen 9 9900X (24 threads, Linux `amd64`, Btrfs
NVMe) running the built-in `native-lite` runtime (zero QEMU, zero FFmpeg).

- **Methodology**: 1 CDN warmup pass followed by **3 independent clean runs** per track
  (fresh backend process, empty SQLite DB, empty output directory on real Btrfs NVMe for
  each run), traced end-to-end with `tools/perftrace -submit` debug spans.
- **Integrity**: Every downloaded `.m4a` passed full `ffmpeg -v error -f null -` decoding
  with zero errors.

### 1. 3-run clean single-track end-to-end downloads (Desktop + `native-lite`)

| Track | Codec / Size | 3 Runs (Wall) | Median | Mean | CDN Mean | Live Decrypt Compute | Post-CDN Tail (`decrypt_tail + verify + enrich_wait + tag + commit`) |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| *Blinding Lights* (The Weeknd) | Dolby Atmos E-AC-3 (`22.4 MiB`) | `0.99 / 0.94 / 0.90 s` | **0.94 s** | **0.94 s** | `715.8 ms` (`25.8 MiB/s`) | `5.3 ms` *(finished 6 ms before CDN)* | **4.0 ms** (`0.24 + 0.05 + 0.0 + 3.62 + 0.04 ms`) |
| *夜に駆ける* (YOASOBI) | ALAC 16-bit/44.1 kHz (`34.7 MiB`) | `1.09 / 1.33 / 3.15 s` | **1.33 s** | `1.86 s` | `1,705.9 ms` (`23.6 MiB/s`) | `13.0 ms` | **2.2 ms** (`0.21 + 0.02 + 0.0 + 1.97 + 0.03 ms`) |
| *群青* (YOASOBI) | ALAC 24-bit/48 kHz (`60.2 MiB`) | `3.32 / 1.49 / 1.97 s` | **1.97 s** | `2.26 s` | `2,041.6 ms` (`31.4 MiB/s`) | `18.3 ms` | **9.5 ms** (`2.34 + 0.04 + 0.0 + 7.09 + 0.04 ms`) |
| *生命線* (ReoNa) | ALAC 24-bit/96 kHz (`99.7 MiB`) | `2.55 / 2.80 / 4.08 s` | **2.80 s** | `3.14 s` | `2,418.1 ms` (`43.6 MiB/s`) | `31.7 ms` | **2.3 ms** (`0.30 + 0.04 + 0.0 + 1.88 + 0.03 ms`) |
| *Hotel California* (Eagles) | ALAC 24-bit/192 kHz (`245.0 MiB`) | `5.55 / 5.01 / 5.47 s` | `5.47 s` | **5.34 s** | `4,325.0 ms` (`56.5 MiB/s`) | `89.4 ms` | **8.7 ms** (`5.29 + 0.11 + 0.0 + 3.30 + 0.03 ms`) |

> Note: Across all 5 tracks and all 15 clean runs, `enrich_wait` averaged **`0.0 ms`** —
> FairPlay key prefetch (`422–463 ms`), 5000px standalone/embedded artwork (`178–499 ms`),
> TTML/LRC lyrics (`311–584 ms`), and live decrypt+verify (`5.3–89.4 ms` compute) all
> finished inside the CDN transfer window.

### 2. Stage-by-stage parallel swimlane breakdown (3-run means, README traces)

These exact 3-run mean spans back the transparent dark/light swimlane SVGs in
[`README.md`](../README.md) and [`README.zh-CN.md`](../README.zh-CN.md):

| Stage | *Hotel California* (`245.0 MiB`, `5.34 s`) | *Blinding Lights* (`22.4 MiB`, `0.94 s`) | Path |
| --- | ---: | ---: | --- |
| `record_resolve` (metadata) | `361.4 ms` | `40.1 ms` | Critical path |
| `select_stream` (HLS / m3u8) | `640.8 ms` | `161.4 ms` | Critical path |
| `cdn_download` (4-stream Range) | `4,325.0 ms` (`56.5 MiB/s`) | `715.8 ms` (`25.8 MiB/s`) | Critical path |
| `save_album_cover` + `save_artist_cover` | `408.8 + 90.3 ms` | `272.5 + 174.6 ms` | Parallel (hidden) |
| `enrich_cover` + `enrich_lyrics` | `0.01 ms` / *(no lyrics)* | `120.9 + 312.6 ms` | Parallel (hidden, `enrich_wait = 0 ms`) |
| `prefetch_keys` (FairPlay `/key`) | `462.6 ms` | `422.2 ms` | Parallel (hidden, `0 ms` wait) |
| `live_decrypt_mux` (in-process compute) | `89.4 ms` *(across `3,859 ms` window)* | `5.3 ms` *(finished `6 ms` before CDN)* | Parallel (hidden) |
| `decrypt_tail` + `verify` + `tag` + `commit` | `5.29 + 0.11 + 3.30 + 0.03 ms` = **`8.7 ms`** | `0.24 + 0.05 + 3.62 + 0.04 ms` = **`4.0 ms`** | Post-CDN tail |

### 3. Zero-CGO Plan 9 `amd64` / `arm64` assembly kernels

All three media hot paths compile with `CGO_ENABLED=0` and select the widest supported
instruction set at runtime with pure-Go fallbacks (now carried directly by
`amcore-hiro-go` and `internal/media`):

| Kernel | Source | ISA Dispatch | Measured Throughput (Ryzen 9 9900X) | Speed-up vs Pure Go |
| --- | --- | --- | --- | --- |
| **FairPlay AES-128-CBC** | `amcore-hiro-go/fairplay/aescbc_{amd64,arm64}.s` *(measured at `amcore-go v0.2.3`)* | 32-way AVX-512 VAES / 16-way AVX2 VAES / 8-way AES-NI / 8-way ARMv8 Crypto | **12–46 GB/s** (`0 allocs/op`) | Hardware multi-block parallel CBC |
| **ALAC Rice entropy scan** | `amcore-hiro-go/mp4/alacrice_{amd64,arm64}.s` *(measured at `amcore-go v0.2.3`)* | 2×-unrolled BMI2 / LZCNT / MOVBE & ARMv8 | **1,110 MB/s** | **1.56–1.71×** over pure Go |
| **Dolby Atmos / AC-3 CRC-16** | `internal/media/ac3_crc16_{amd64,arm64}.s` | AVX-512 VPCLMULQDQ / PCLMULQDQ / ARMv8 PMULL | **75.6 GB/s** (`40.6 ns` per `3,070 B` 768k Atmos frame; **84.0 GB/s** at `64 KiB`) | **26.5×** vs slicing-by-8 Go (`2,846 MB/s`), **126×** vs byte-at-a-time (`599 MB/s`) |

## v2.2.1 verified performance benchmarks

Measured on 2026-12-06 across 5 real hosts / 6 storage tiers (`rog-nvme`, `macos-m4pro`,
`z16-ntfs`, `n100`, `dsm-nvme`, `dsm-hdd`) comparing the `v2.2.0` baseline against `v2.2.1`
(`#266` `memBudget` spin fix, `#267` fused direct decrypt + parallel ALAC Rice scanner +
256 KiB chunked writes, `#268` converged Enhanced HLS overlap with `liveDecrypt <= 2`, and
`#269` consolidated `amcore-go v0.2.1` `mp4.DecryptFragments`). Every workload across all
6 tiers verified **100% bit-exact output SHA-256 parity**.

### 1. 5-host / 6-storage-tier decrypt & Enhanced HLS overlap matrix (~99 MiB Hi-Res ALAC, 3-round medians)

| Host / Storage Tier | W1 Pure Decrypt + Verify (`v2.2.0` → `v2.2.1`) | W4 Single @ 50 MB/s (`v2.2.0` → `v2.2.1`) | W6 4-Track Album @ 50 MB/s (`v2.2.0` → `v2.2.1`) | W7 Unthrottled Peak (`v2.2.0` → `v2.2.1`) | W6 Peak Temp vs Unbounded Overlap |
| --- | ---: | ---: | ---: | ---: | ---: |
| `rog-nvme` (Ryzen 9 9900X 24T, Btrfs) | `226 → 35.5 ms` (**6.4×**, `2,789 MB/s`) | `2,222 → 2,003 ms` (`-9.9%`, tail `0.0 ms`) | `8,185 → 7,987 ms` (`-2.4%`) | `299 → 84.9 ms` (**3.5×**) | `658 → 523 MiB` (`-135 MiB`) |
| `macos-m4pro` (Apple M4 Pro 12T, APFS) | `236 → 51.5 ms` (**4.6×**, `1,925 MB/s`) | `2,247 → 2,002 ms` (`-10.9%`, tail `10.4 ms`) | `8,190 → 8,014 ms` (`-2.1%`) | `299 → 104 ms` (**2.9×**) | `653 → 539 MiB` (`-114 MiB`) |
| `z16-ntfs` (Windows 11 16T, NTFS) | `362 → 177 ms` (**2.0×**, `560 MB/s`) | `2,419 → 2,035 ms` (`-15.9%`, tail `0.0 ms`) | `8,481 → 8,159 ms` (`-3.8%`) | `585 → 194 ms` (**3.0×**) | `413 → 397 MiB` (`-16 MiB`) |
| `n100` (Intel N100 4T, SA6400 Btrfs) | `590 → 198 ms` (**3.0×**, `500 MB/s`) | `2,819 → 2,141 ms` (`-24.1%`, tail `0.0 ms`) | `10,832 → 10,753 ms` (`-0.7%`) | `1,428 → 962 ms` (**1.5×**) | `705 → 647 MiB` (`-58 MiB`) |
| `dsm-nvme` (DS923+ Ryzen R1600 4T, `/volume3`) | `829 → 420 ms` (**2.0×**, `236 MB/s`) | `3,009 → 2,117 ms` (`-29.6%`, tail `42.3 ms`) | `9,741 → 8,879 ms` (`-8.8%`) | `1,170 → 623 ms` (**1.9×**) | `643 → 535 MiB` (`-108 MiB`) |
| `dsm-hdd` (DS923+ Ryzen R1600 4T, HDD) | — *(same CPU)* | `3,248 → 2,318 ms` (`-28.6%`, tail `0.0 ms`) | `11,917 → 10,070 ms` (`-15.5%`) | `2,075 → 1,062 ms` (**2.0×**) | `727 → 552 MiB` (`-175 MiB`) |

### 2. Live Apple Music CDN verification at `71b51d3b` (Ryzen 9 9900X, `wrapper.lan`)

| Track | Codec / Size | Total Wall | Download | Decrypt Tail (Overlapped Work) | Verify / Tag / `enrich_wait` | Full FFmpeg Decode |
| --- | --- | ---: | ---: | ---: | ---: | --- |
| *Hotel California* (Eagles) | ALAC 24-bit/192 kHz (`256.9 MB`) | `7,818 ms` | `6,889 ms` | **`19 ms`** (`121 ms` work) | `0 ms` / `1 ms` / `0 ms` | **PASS (0 errors)** |
| *Blinding Lights* (The Weeknd) | Dolby Atmos E-AC-3 (`23.4 MB`) | `2,840 ms` | `1,927 ms` | **`5 ms`** (`12 ms` work) | `0 ms` / `4 ms` / **`0 ms`** (`enrich 468 ms` hidden) | **PASS (0 errors)** |

## v2.2.0 verified performance benchmarks

Measured across the v2.2.0 release series through `a1c1a39c`. Every audio benchmark
verified bit-exact PCM equivalence against decoded reference outputs.

### 1. Pure-Go streaming progressive M4A muxer & inline verification vs FFmpeg

- **Hardware & workload**: AMD Ryzen 9 9900X, 12 s 24-bit/48 kHz ALAC fixture.
- **Path**: encrypted input → fragment-by-fragment in-process decrypt → pure-Go streaming
  progressive M4A muxer with inline packet verification (ALAC Rice entropy & END terminator
  repair, Dolby AC-3/E-AC-3 ETSI TS 102 366 CRC-16, AAC `raw_data_block` header checks) →
  tail-`moov` fast tagger.

| Metric | FFmpeg pipeline | Pure-Go v2.2 | Delta |
| --- | ---: | ---: | ---: |
| Mux + verify wall time | 24.09 ms | 2.81 ms | **8.6× faster** |
| Go heap allocated | 1,370 KB | 347 KB | **-74.7%** |
| External processes spawned | 1 (`ffmpeg`) | 0 | **Zero FFmpeg** |
| `mdat` re-reads for verification | 1 | 0 (inline) | **-100%** |
| Tail-`moov` in-place tagger | baseline | preserved | **27.2× faster** |

### 2. Live Apple Music CDN 24-bit/96 kHz Hi-Res adaptive concurrent Range

- **Workload**: Live Apple Music CDN 24-bit/96 kHz Hi-Res ALAC downloads comparing single-stream
  fetches against v2.2 adaptive 4-stream concurrent Range fetching with non-destructive tail
  hedging.
- **Integrity**: **100% bit-exact PCM SHA-256** match across all 14 tested tracks; tail
  hedging eliminates 60–90 s slow-edge stalls without corrupting partial checkpoints.

| Fixture | Payload size | Single-stream | Adaptive 4-stream + hedge | Speed-up |
| --- | ---: | ---: | ---: | ---: |
| Single Hi-Res track A | 164 MiB | 35.6 s | 10.5 s | **3.38×** |
| Single Hi-Res track B | 145 MiB | 11.64 s | 4.19 s | **2.78×** |
| 3-track Hi-Res album | 311 MiB | 20.58 s | 7.82 s | **2.63×** |
| 8-track Hi-Res EP | 853 MiB | 35.65 s | 22.50 s | **1.58×** |

### 3. 3-OS 60-minute real-account soak (`native-lite` v2 + `amcore-go v0.2.0`)

- **Setup**: 60-minute continuous real-account soak comparing the v2.2 built-in multi-account
  `native-lite` runtime (no QEMU, no Linux user namespaces) plus `amcore-go v0.2.0` against
  the prior QEMU / legacy wrapper runtime.
- **Crypto micro-benchmark**: Lifted hardware AES decryption sustains **12–46 GB/s** on a
  single core with **`0 allocs/op`**.

| Platform | Metric | Legacy / QEMU | `native-lite` v2 + `amcore-go` | Delta |
| --- | --- | ---: | ---: | ---: |
| macOS Apple Silicon (`arm64`) | P50 RAM | 222.1 MB | 50.0 MB | **-77.5%** |
| macOS Apple Silicon (`arm64`) | 60-min CPU time | baseline | — | **24.5× less** |
| macOS Apple Silicon (`arm64`) | Cold start | baseline | — | **5.0× faster** |
| Windows 11 (`x64`) | 60-min CPU time | 265.3 s | 29.0 s | **9.16× less** |
| Windows 11 (`x64`) | Cold start | baseline | — | **2.36× faster** |
| Windows 11 (`x64`) | WorkingSet | baseline | ~94 MB lower | **-94 MB** |
| Single-core AES decryption | Throughput / allocs | — | 12–46 GB/s | **`0 allocs/op`** |

### 4. SQLite Schema v10 (`runs.scope` & query indexes)

- **Dataset**: 133,000-row production-scale SQLite database; atomic schema v10 migration
  completed in **43.1 ms**.

| Query / workload | Before (Schema v9) | After (Schema v10) | Delta |
| --- | ---: | ---: | ---: |
| `canonical_key` lookup | 58.00 ms | 0.68 ms | **85.3× faster** |
| `ListJobs` top 50 | 479 µs | 17.5 µs | **27.4× faster** |
| `MilestonesAfter(95k)` | 94.1 µs | 16.4 µs | **5.7× faster** |
| Per-track WAL commits | baseline | batched | **-50%** |

### 5. Client, TUI & I/O wins

| Surface | Measurement | Result |
| --- | --- | --- |
| Web Console (`apps/console`) | Pre-compressed zero-build gzip payload | `1,254 KiB → 419 KiB` (**-66.6%**) |
| Desktop App (`apps/desktop`) | Tray hide decoded artwork trim | Frees up to **384 MiB** |
| Desktop App (`apps/desktop`) | Virtualized track & activity lists | **`<= 3 allocs/row`** |
| Wrapper host (`ext4` migration) | Disk read operations | **>15× fewer reads** |
| Interactive TUI (`apps/amdl`) | Emitted ANSI bytes | **-4.7% to -18.5%** |

### 6. Synology DS923+ weak-CPU NAS benchmark (all-in-one `native-lite` + v2.2 vs QEMU KVM + v2.0)

Measured on 2026-12-05 on a live **Synology DS923+** (`AMD Ryzen Embedded R1600`, 2 cores /
4 threads, 2.6 GHz Zen 1 with AVX2 & AES-NI, **no AVX-512 / VAES**; 20 GiB RAM running ~45
production containers; DSM `7.4.1-90080`, Linux kernel `4.4.302+`, NVMe `/volume3` + HDD
`/volume1`).

- **Compatibility boundary verified on hardware**: Synology kernel `4.4.302+` disables
  `CONFIG_USER_NS` (`unshare(CLONE_NEWUSER)` returns `EINVAL`), blocking
  `wrapper-lite-rootless`, and DSM host `glibc 2.36` / `libstdc++ 6.0.31` is older than
  official `native-lite`'s `GLIBC_2.38` / `GLIBCXX_3.4.32` build baseline. Inside an
  unprivileged **Ubuntu 24.04** container (the historical all-in-one NAS Dockerfile, **zero
  `--privileged`, zero `/dev/kvm`, zero user namespaces**), `native-lite`
  (`runtime-0ac3c62cb78f`) + `amcore-go/wrapperhost v0.3.1` (`NativeHub`) ran cleanly on
  DSM kernel `4.4.302+`.
- **Stacks compared serially** (same JP account and frozen 161-sample ALAC payload
  `1720704575`, SHA-256 prefix `7d72326b81953a4e`):
  - **Legacy DSM stack**: `wrapper-manager-qemu` (KVM, `lite-8885e67ac96b`) + `amcore-go v0.1.3`
    (white-box) + `amdl:2.0-dev-8a76903a` (FFmpeg 8.1.3).
  - **Latest stack**: `NativeHub` (`wrapperhost v0.3.1`, default 512 MiB Linux RSS recycle) +
    `native-lite` (`runtime-0ac3c62cb78f`) + `amcore-go v0.2.0` + `amdl` (`73d615d0`,
    pure-Go streaming muxer & inline verify, zero FFmpeg).

#### Wrapper runtime & 5-minute continuous soak on DS923+

| Metric | Legacy QEMU KVM + `v0.1.3` | Latest `NativeHub` + `native-lite` + `v0.2.0` | Delta |
| --- | ---: | ---: | ---: |
| Privileges / virtualization | `/dev/kvm` + 256 MB ext4 image | **Unprivileged, zero KVM** | No VM |
| Cold start P50 / P95 (5 runs) | 9,350.9 / 12,274.6 ms | **3,065.5 / 3,317.1 ms** | **3.05× faster** |
| Idle 30s RSS (tree / child) | 235.78 / 233.89 MB | **46.33 / 38.54 MB** | **-80.4% RSS** |
| Idle 30s CPU time | 0.99 s (~3.3% of 1 core) | **0.05 s** (~0.17% of 1 core) | **19.8× less idle CPU** |
| `/key:prefetch` P50 (wire size) | 859.7 ms (55,799 B) | **2.34 ms** (**119 B**) | **367× faster / 469× smaller** |
| `/key:track` wire / `DirStore` cache | 55,752 B / 55,752 B | **85 B / 81 B** | **656× / 688× smaller** |
| 40 MiB ALAC 1C decrypt (20-round P50) | 1,162.2 ms (33.7 MB/s) | **11.04 ms (3,549.6 MB/s)** | **105.3× faster** (`20/20` SHA-256 match) |
| 5-min soak RSS (start → end / peak) | 248.27 → 253.48 / 253.48 MB | **63.94 → 67.69 / 67.69 MB** | **-73.3% (-185.8 MB)** |
| 5-min soak child `Private_Dirty` | 222.14 → 227.20 MB | **10.19 → 11.16 MB** (`+2.65 MB/hr`) | Flat FDs (`37 → 35`) |
| 5-min soak total CPU time | 14.01 s | **1.66 s** | **8.44× less CPU** |
| 30s 4-worker concurrency (`/status` P95) | 70 reqs / 1 err (6.23 ms) | **136 reqs / 0 err (3.08 ms)** | **1.94× throughput / 0 err** |
| Poison URI (`×3`) / `SIGKILL` recovery | Alive (743.4 ms) / — | **Alive (521.9 ms) / 3.99 s** (`OnEpochChange`, `[stats] rss_kb=60368`, decrypt PASS) | Full self-healing |

#### Weak-CPU micro-benchmarks on Ryzen R1600 (2C/4T)

| Micro-benchmark | Legacy path (R1600) | Latest v2.2 path (R1600) | Delta |
| --- | ---: | ---: | ---: |
| `fairplay` 64 KiB 1C decrypt | 16.87 MB/s (`WhiteBoxX86`) | **3,045.40 MB/s** (`AESNI`, `0 allocs/op`) | **180.5× faster** |
| `fairplay` 64 KiB 4T parallel decrypt | — | **6,106.66 MB/s** (`0 allocs/op`) | Saturates any NAS I/O |
| `fairplay` `ParseTemplate` | 504.8 µs (64.6 KB / 13 allocs) | **3.36 µs** (264 B / 2 allocs) | **150.1× faster / 245× less alloc** |
| `mp4` `DecryptStreamFairPlay` (4.47 MiB) | ~17–36 MB/s (white-box bound) | **1,646.0 MB/s** (passthrough) / **1,411.6 MB/s** (refragment) | **~45×–90× faster** |
| 12s 24-bit/48 kHz ALAC mux + quick verify | 73.63 ms (1,329 KB + FFmpeg 8.1.3) | **16.45 ms** (387.7 KB, zero FFmpeg) | **4.48× faster / -70.8% heap** |
| 64 MiB M4A tagging on NVMe (`/volume3`) | 152.68 ms (439.6 MB/s) | **54.47 ms** (1,232.0 MB/s, tail-`moov`) | **2.80× faster** |

#### End-to-end 3-track live ALAC download on DS923+ (`118.66 MB` total)

Three real JP ALAC tracks downloaded concurrently (`max_parallel_downloads: 4`,
`integrity_mode: quick`, NVMe temp): `東風` (23.74 MB, 44.1 kHz/16-bit), `夜に駆ける`
(34.69 MB, 44.1 kHz/16-bit), and `群青` (60.23 MB, 48 kHz/24-bit). Independent FFmpeg
decode confirmed **3/3 bit-exact PCM SHA-256 matches** between both stacks:

| End-to-end metric | Legacy (`amdl:2.0-dev` + FFmpeg + QEMU KVM) | Latest (`amdl` pure-Go + `NativeHub` + `native-lite`) | Delta |
| --- | ---: | ---: | ---: |
| Combined idle RSS (`amdl` + wrapper) | 252.98 MB (18.35 + 234.63) | **87.64 MB** (40.29 + 47.35) | **-65.4% (-165.3 MB)** |
| 3-track wall time (118.66 MB) | 12.61 s | **8.26 s** | **1.53× faster (-34.5%)** |
| Combined peak RSS | 405.28 MB (157.06 + 248.22) | **198.75 MB** (146.05 + 52.85) | **-51.0% (-206.5 MB)** |
| Combined CPU time on R1600 | 10.37 s (`amdl` 8.71 s + wrapper 1.66 s) | **2.41 s** (`amdl` 2.16 s + wrapper 0.25 s) | **4.30× less CPU (-76.8%)** |
| Peak `data/tmp` usage | 212.43 MB | **121.38 MB** | **-42.9% (-91.1 MB)** |
| PCM SHA-256 parity (`ffmpeg` decode) | 3/3 OK | **3/3 bit-exact match** (zero FFmpeg used) | **100% parity** |

## Memory modes after in-process decryption

Measured on 2026-11-01 at `72994e3`, where the backend decrypts in-process and sizes its
decrypt pool to `GOMAXPROCS`.

- The two albums of the 2026-08 run were recorded once through
  [`tools/mediareplay`](../tools/mediareplay/main.go) and replayed into a fresh
  `amdl serve` process with an empty queue for every unit. The wrapper stayed live:
  wrapper-lite on rog, `wrapper-manager` on the NAS.
- A unit counts only if every track was ALAC on its first attempt and no media came from
  Apple. wrapper-lite stops serving keys after about 1024 per start, so the wrapper was
  restarted between batches, and the units it failed were discarded and run again.
- Matrix: four rounds per album, `max_parallel_downloads` 4 and 16, low and high in ABBA
  order. The other scenarios ran one to three rounds at 16. They were the proxy capping
  total bandwidth at 12 MB/s, both albums submitted together, `temp_dir` on a slow volume,
  and a memory limit on the process with swap off.
- Time runs from submission to the last job finishing. Anon is the peak of the cgroup's
  anonymous memory (page cache excluded), sampled every 0.1 s on rog and 0.2 s on the NAS.
  Temp is the peak size of `temp_dir`. Written is the process's block-device writes,
  final files included. On rog's Windows volume these miss the 9p writes.
- Per-track audio packet SHA-256 (`ffmpeg -map 0:a -c copy -f hash`) matched across both
  modes and every counted unit on both hosts.

Hosts:

- **rog**: Ryzen 9 9900X in WSL2 with 24 threads, so 24 decrypt slots, and 15 GB. Temp
  and downloads sit on WSL ext4.
- **NAS**: Synology DS923+ with a Ryzen R1600 (2 cores, 4 threads) and 20 GB, in Docker,
  so 4 decrypt slots. Temp sits on an NVMe volume and downloads on the HDD volume, as in
  the test deployment there. Other services ran on the NAS throughout. Fate's time there
  jumped between about 115 s and 150–215 s in both modes while its CPU time stayed at
  140–145 s, so the NAS cannot separate the modes on Fate by less than about 30%.

Medians, low / high, times in seconds and sizes in MiB:

| Host | Scenario | Album | Pool | Runs | Time | Anon | Temp | Written |
| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| rog | matrix | 月姫 | 4 | 4 / 4 | 29.1 / 30.1 | 78 / 634 | 540 / 120 | 1,711 / 869 |
| rog | matrix | 月姫 | 16 | 4 / 4 | 27.9 / 28.7 | 63 / 583 | 383 / 120 | 1,711 / 869 |
| rog | matrix | Fate | 4 | 4 / 4 | 140.7 / 147.8 | 204 / 1,180 | 827 / 72 | 2,586 / 1,414 |
| rog | matrix | Fate | 16 | 4 / 4 | 138.3 / 129.4 | 187 / 1,589 | 836 / 72 | 2,585 / 1,413 |
| rog | 12 MB/s | 月姫 | 16 | 2 / 2 | 76.4 / 76.3 | 89 / 1,538 | 765 / 218 | 1,730 / 888 |
| rog | 12 MB/s | Fate | 16 | 2 / 2 | 105.4 / 106.8 | 187 / 887 | 276 / 72 | 2,656 / 1,486 |
| rog | both albums | both | 16 | 2 / 2 | 102.8 / 153.6 | 188 / 1,890 | 1,061 / 130 | 4,294 / 2,280 |
| rog | temp on Windows volume (9p) | 月姫 | 16 | 3 / 3 | 25.1 / 25.0 | 71 / 874 | 684 / 224 | — |
| rog | temp on Windows volume (9p) | Fate | 16 | 2 / 2 | 113.6 / 103.2 | 177 / 1,748 | 791 / 165 | — |
| NAS | matrix | 月姫 | 4 | 4 / 4 | 42.6 / 42.5 | 168 / 1,264 | 1,105 / 382 | 2,594 / 1,744 |
| NAS | matrix | 月姫 | 16 | 4 / 4 | 46.2 / 46.2 | 112 / 1,497 | 858 / 461 | 2,593 / 1,743 |
| NAS | matrix | Fate | 4 | 4 / 4 | 117.0 / 122.4 | 193 / 506 | 261 / 73 | 3,909 / 2,722 |
| NAS | matrix | Fate | 16 | 4 / 4 | 150.0 / 176.1 | 193 / 881 | 456 / 83 | 3,911 / 2,723 |
| NAS | 12 MB/s | 月姫 | 16 | 1 / 1 | 93.9 / 96.1 | 167 / 1,580 | 996 / 446 | 2,612 / 1,763 |
| NAS | both albums | both | 16 | 1 / 1 | 148.0 / 232.2 | 201 / 2,235 | 1,575 / 472 | 6,508 / 4,466 |
| NAS | temp on the HDD volume | 月姫 | 16 | 2 / 2 | 42.6 / 37.8 | 176 / 1,432 | 1,154 / 484 | 2,590 / 1,740 |
| NAS | temp on the HDD volume | Fate | 16 | 2 / 2 | 185.5 / 146.1 | 187 / 910 | 457 / 81 | 3,900 / 2,714 |

Under a memory limit (NAS, pool 16), low finished every run in its usual time: 月姫 in
45.9 s at 1 GiB and 39.9 s at 512 MiB, Fate in 117.2 s at 1 GiB and 146.5 s at 512 MiB.
High ran out of memory and was killed on 月姫 at 1 GiB (both runs) and on both albums at
512 MiB. It finished Fate at 1 GiB in 112.0 s.

### Reading the numbers

- With decryption in-process, high is no faster than low wherever the network or the CPU is
  the limit. The two modes were within noise on the matrix, at 12 MB/s and with temp on
  rog's Windows volume. With both albums submitted at once, high took about 50% longer on
  both hosts at equal CPU time; the cause was not determined.
- High was ahead only with temp on the NAS's HDD at unthrottled replay speed: 11% on 月姫
  (37.8 s against 42.6 s, two runs each). The Fate difference there is inside that host's
  noise.
- High keeps every downloaded track that has not been decrypted yet as a whole buffer.
  The pipeline allows `max_parallel_downloads` plus `GOMAXPROCS` of those in flight, so its
  peak grows with the CPU count: 1.6 GiB of anonymous memory for Fate on rog, against
  about 0.2 GiB for low on both hosts.
- Low pays with one encrypted checkpoint per track on `temp_dir`. That costs temp peaks of
  0.3–1.6 GiB and, per album, writing the album's encrypted size once more, about
  0.85–1.2 GiB here.

## Post-decrypt disk path

The optimised path is: encrypted input → fragment-by-fragment decrypt → `ffmpeg` stdin →
flattened file → integrity check → tagging → final save. Tagging rewrites only the smaller
`moov` and artwork region for the tail-`moov` layout `ffmpeg` normally produces, leaving
the media in place; compatible layouts that cannot be updated safely in place fall back to
the previous whole-track rewrite.

ROG (Ryzen 9 9900X, WSL Docker) ran an interleaved A/B of the pre-optimisation baseline
against the current implementation, using an offline 192 kHz/24-bit ALAC fixture of about
70.1 MB, 45 segments, roughly 90 seconds. Both ran in the same production image with
`ffmpeg` 6.1.2. Five runs per mode on the same-volume Windows layout after warm-up, three
per mode on the deployment-like layout. Temporary space is the simultaneous peak of
`download.temp_dir` and the system temp directory, excluding the final downloads directory.

| Layout | Mode | Before | Now | Speed-up | Temp before | Temp now |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Temp and output both on the Windows volume | Low | 4774.6 ms | 2585.3 ms | 45.9% | 267.3 MiB | 133.7 MiB |
| Temp and output both on the Windows volume | High | 2962.0 ms | 1341.0 ms | 54.7% | 133.6 MiB | 66.8 MiB |
| WSL-local temp → Windows output volume | Low | 1989.0 ms | 1911.5 ms | 3.9% | 267.3 MiB | 133.7 MiB |
| WSL-local temp → Windows output volume | High | 1947.0 ms | 1845.9 ms | 5.2% | 133.6 MiB | 66.8 MiB |

Every run had external network access blocked and produced no unexpected HTTP requests.
The final files decode completely and their 32-bit PCM SHA-256 matched the golden file on
every run. A tagging micro-benchmark over 64 MiB of media plus a 1 MiB cover went from a
median of 46.0 ms to 11.4 ms (about 4.0×) on the same machine; that gain comes from not
copying the media region and does not translate directly into whole-pipeline speed-up.

Both memory modes have eliminated plaintext intermediate files, so `high` now differs from
`low` by exactly one encrypted checkpoint. On the cross-filesystem layout that resembles a
real deployment, High finished this single-track fixture only about 3.4% faster than Low
while a whole encrypted track raises the heap peak substantially. `low` remains the safer
default. If your temp directory sits on a slow download volume, memory is plentiful and
concurrency is controlled, `high` can still remove that checkpoint I/O. The final
cross-filesystem save still keeps one `.part` copy to preserve complete-file publication
and failure-cleanup semantics; putting `download.temp_dir` on the same filesystem as the
downloads directory degrades that step to an atomic rename.

## End-to-end, by memory mode

To remove Apple CDN variance, the raw encrypted ALAC media for two real albums was cached
first, then replayed read-only with origin fetches forbidden. Everything else is the full
production path: job creation through the API, metadata resolution, `wrapper-manager`
decryption, `ffmpeg` remux, integrity decode, tagging and the final save. Each unit used a
fresh backend container, database, temp directory and output directory, and the clock
started only after `wrapper-manager` had two Ready instances again.

- The formal matrix ran on v1.3.2 / `59befc1`. v1.3.3 / `13c49a7`, merged during testing,
  only refactored the media-discovery code shared by the download paths — source
  resolution, variant selection and transfer logic are equivalent, confirmed with paired
  Low/High smoke runs on the same cache, unit tests and audio verification.
- [月姫 -A piece of blue glass moon- THEME SONG E.P](https://music.apple.com/cn/album/1580904295):
  8 tracks, about 841 MiB of raw media.
  [Fate/stay night [Realta Nua] Soundtrack Reproduction](https://music.apple.com/cn/album/1576634760):
  62 tracks, about 1.14 GiB.
- `download.max_parallel_downloads` and `download.max_parallel_decrypts` were both set to
  1, 2, 4 and 8. Each album × mode × D/X combination ran three interleaved rounds; the
  tables are three-round averages.
- D/X are process-wide pools shared across jobs, not "at most p tracks per job". The
  internal in-flight ceiling is D+X, so at D=X=p the pipeline allows up to 2p downloaded
  but not yet decrypted tracks.
- Memory is the whole container's cgroup peak, including process memory and the file page
  cache charged to the cgroup. Temporary space is the simultaneous peak of
  `download.temp_dir` and the system temp directory, excluding the downloads directory.
- All 48 units completed, ALAC was forced throughout, and there were zero failed tracks and
  zero cache origin fetches. Per-track audio packet SHA-256 matched across both modes at
  every concurrency.

**月姫** — long Hi-Res tracks, which amplify whole-track memory and checkpoint costs:

| D/X | Low time | High time | High gain | Low cgroup peak | High cgroup peak | Low temp peak | High temp peak |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1/1 | 51.3 s | 44.6 s | 13.0% | 137 MiB | 772 MiB | 394 MiB | 135 MiB |
| 2/2 | 32.1 s | 26.7 s | 16.9% | 150 MiB | 1,345 MiB | 714 MiB | 233 MiB |
| 4/4 | 23.8 s | 19.3 s | 19.2% | 227 MiB | 1,931 MiB | 1,260 MiB | 446 MiB |
| 8/8 | 22.1 s | 18.8 s | 14.8% | 344 MiB | 2,017 MiB | 1,550 MiB | 677 MiB |

**Fate** — many short tracks, so fixed session, `ffmpeg` startup, verification and tagging
overheads weigh more:

| D/X | Low time | High time | High gain | Low cgroup peak | High cgroup peak | Low temp peak | High temp peak |
| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| 1/1 | 157.1 s | 134.3 s | 14.5% | 210 MiB | 369 MiB | 144 MiB | 72 MiB |
| 2/2 | 75.6 s | 69.4 s | 8.2% | 218 MiB | 485 MiB | 217 MiB | 72 MiB |
| 4/4 | 63.1 s | 58.7 s | 6.9% | 214 MiB | 641 MiB | 245 MiB | 98 MiB |
| 8/8 | 59.1 s | 56.0 s | 5.3% | 266 MiB | 960 MiB | 382 MiB | 106 MiB |

Fate 1/1 High was 160.2 s on the first round and 121.6 s / 121.0 s on the next two — a
wall-clock coefficient of variation of 16.7%; an extra run measured 119.9 s. The table
keeps the pre-agreed three-round average without discarding the cold sample. Every other
combination had a three-round CV between 0.2% and 8.5%.

### Reading the numbers

High does not use a faster decryption algorithm. Both modes decrypt fragment by fragment
straight into `ffmpeg`. The difference is that Low writes a resumable encrypted `raw-*`
checkpoint to the temp volume and reads it back, while High substitutes an in-memory whole
track for that write and re-read. That is why High is roughly 5–19% faster here with about
5–9% less container CPU time — the saving is filesystem I/O and syscalls, which
Windows/WSL mounted volumes amplify. On a slow public download or with the temp directory
on fast local storage, that I/O is hidden behind network or CPU work and the gap usually
narrows.

For a track being remuxed, Low's temp directory holds similarly sized `raw-*` and `flat-*`
files at once, so about twice a single track's size is expected — it is not a plaintext
`dec-*` reappearing. Across a concurrent album the peak also depends on which tracks happen
to be in which stage, so it is not strictly double. High mostly keeps only `flat-*`.

High's memory cost cannot be estimated per worker or per average album track: every
downloaded-but-not-yet-decrypted track keeps a complete encrypted buffer until decryption
consumes it, on top of Go's GC allocation headroom. At D=X=p the internal ceiling allows
D+X media in flight, so the peak grows quickly at high concurrency. Keep the default `low`
when the memory budget is unclear; with `high`, start at 1/1 or 2/2 and raise it only after
confirming that temp-disk I/O is the bottleneck and that the peak fits. Local replay shows
the backend's processing ceiling, not absolute download times on an ordinary CDN.
