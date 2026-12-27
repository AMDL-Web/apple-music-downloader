<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./apps/desktop/internal/brand/assets/mark-dark.png">
    <img src="./apps/desktop/internal/brand/assets/mark-light.png" width="96" height="96" alt="">
  </picture>
  <br>
  AMDL
</h1>

<p align="center">
  <strong>Build a local library from Apple Music.</strong><br>
  Download lossless ALAC or FLAC with cover art, tags, and synced lyrics.
</p>

<p align="center">
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/github/v/release/AMDL-Web/apple-music-downloader?label=Release&amp;logo=github&amp;logoColor=white&amp;labelColor=24292F&amp;color=D63863" alt="Latest stable release"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases"><img src="https://img.shields.io/github/downloads/AMDL-Web/apple-music-downloader/total?label=Downloads&amp;labelColor=24292F&amp;color=B46A05" alt="Total GitHub release downloads"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/AMDL-Web/apple-music-downloader?labelColor=24292F&amp;color=087CB8" alt="Go version"></a>
  <a href="https://mygo.run/"><img src="https://img.shields.io/badge/UI-MyGo-007F89?labelColor=24292F" alt="Desktop UI built with MyGo"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/actions/workflows/main.yml"><img src="https://img.shields.io/github/actions/workflow/status/AMDL-Web/apple-music-downloader/main.yml?branch=main&amp;label=CI&amp;logo=githubactions&amp;logoColor=white&amp;labelColor=24292F" alt="Main workflow status"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-AGPL--3.0-7460D8?labelColor=24292F" alt="AGPL-3.0 license"></a>
</p>

<p align="center">
  <a href="https://amdl.dev/dl/mac-arm64"><picture><source media="(prefers-color-scheme: dark)" srcset="./docs/assets/download-mac-dark.svg"><img src="./docs/assets/download-mac-light.svg" width="200" height="40" alt="Download the macOS DMG for Apple Silicon"></picture></a>
  <a href="https://demo.amdl.dev"><picture><source media="(prefers-color-scheme: dark)" srcset="./docs/assets/demo-en.svg"><img src="./docs/assets/demo-en-light.svg" width="185" height="40" alt="Try AMDL online"></picture></a>
  <a href="https://amdl.dev/dl/win-x64"><picture><source media="(prefers-color-scheme: dark)" srcset="./docs/assets/download-windows-dark.svg"><img src="./docs/assets/download-windows-light.svg" width="200" height="40" alt="Download the Windows x64 installer"></picture></a>
  <br>
  <sub>
    <a href="#quick-start">All downloads</a> ·
    <a href="docs/README.md">Docs</a> ·
    <a href="https://amdl.dev">Website</a> ·
    <a href="README.zh-CN.md">简体中文</a>
  </sub>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-hero-dark.webp">
    <img src="./docs/assets/desktop-hero-light.webp" width="100%" alt="AMDL Desktop showing a completed soundtrack download, individual track status, and a music video playing in the sidebar">
  </picture>
  <br>
  <sub>48 ALAC tracks · 649.5 MB in 6.34 s · Two accounts on a 2 Gbps connection</sub>
</p>

## Quick start

Downloads require an active **Apple Music subscription**. The desktop app includes the download engine.

| [Stable desktop](https://github.com/AMDL-Web/apple-music-downloader/releases/latest) | x64 | ARM64 |
| --- | --- | --- |
| **Windows** | [Installer .exe](https://amdl.dev/dl/win-x64) · [Portable .tar.gz](https://amdl.dev/dl/win-x64-portable) | [Installer .exe](https://amdl.dev/dl/win-arm64) · [Portable .tar.gz](https://amdl.dev/dl/win-arm64-portable) |
| **macOS** | [Intel .dmg](https://amdl.dev/dl/mac-intel) | [Apple Silicon .dmg](https://amdl.dev/dl/mac-arm64) |
| **Linux** | [.deb](https://amdl.dev/dl/deb-x64) · [.tar.gz](https://amdl.dev/dl/linux-x64) | [.deb](https://amdl.dev/dl/deb-arm64) · [.tar.gz](https://amdl.dev/dl/linux-arm64) |

1. Download a package from the table. Choose x64 for most Windows PCs or Apple Silicon for M-series Macs.
2. Open the app, sign in with your Apple ID, and choose a folder for your music.
3. Paste an album or playlist link on the Home screen, or search for a song. Select **Download**.

[Desktop setup](docs/install.md#the-desktop-app) · [Linux CLI](#linux-install) · [Docker / NAS](#docker-compose) · [Cloudflare Workers](#cloudflare-web)

<a id="other-highlights"></a>

## Highlights

- **Music and videos.** Download lossless ALAC up to 24-bit/192 kHz (with optional [remote lossless ALAC repair](docs/alac-repair-protocol.md)), convert to FLAC, or choose Dolby Atmos or AAC. Music videos support HDR, Dolby Vision, and captions. [4K has additional requirements](#limits).
- **Artwork and lyrics.** Save cover art up to 5000 px or download animated artwork. Embed lyrics or save `.lrc` and `.ttml` files with word timing, translations, and romanization.
- **Library organization.** Download songs, albums, personal and catalog playlists, user-uploaded iCloud tracks, artist catalogs, and stations. Use `isrc:` to find a specific recording and preview custom [naming and tagging rules](docs/processing-rules.md) on tracks in your library.
- **Cloud Library & cross-region transfer.** Upload local audio files, album folders, or downloaded albums to Apple Music iCloud Music Library, edit 14 cloud metadata fields, and transfer albums or playlists across storefronts.
- **Song recognition & quick capture.** Identify tracks from clips, microphone, or system audio across Desktop and WebAssembly with synced playback, and queue background downloads from the macOS Share menu or `amdl://` deep links.
- **Automatic sync.** With [library sync](docs/automation.md#library-sync) enabled, adding a song to your Apple Music library on your phone prompts AMDL to download the whole album.

<table>
  <tr>
    <td width="50%" align="center">
      <!-- Recapture at 1920×1200: YOASOBI アイドル, 13.80 s (天才的なアイドル lit, 様 dim), all three corner controls hidden. -->
      <img src="./docs/assets/desktop-player.webp" width="100%" alt="AMDL Desktop playing YOASOBI’s アイドル in 24-bit/96 kHz ALAC, with word-synced lyrics beside the cover art">
      <br>
      <sub>Lossless playback with word-synced lyrics</sub>
    </td>
    <td width="50%" align="center">
      <img src="./docs/assets/desktop-player-spatial.webp" width="100%" alt="AMDL Desktop Dolby Atmos Spatial Stage in Orbit view playing Hitsujibungaku’s Burning with 15 live decoded audio objects, 3D speaker layout, and per-object spectrum ribbon">
      <br>
      <sub>Live 3D view of Dolby Atmos audio objects</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-queue-dark.webp">
        <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-queue-light.webp">
        <img src="./docs/assets/desktop-queue-dark.webp" width="100%" alt="AMDL Desktop Queue screen in Album Glass theme showing recent completed Hi-Res ALAC downloads and the active sidebar audio mini-player">
      </picture>
      <br>
      <sub>Download queue and mini-player</sub>
    </td>
    <td width="50%" align="center">
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-mv-detail-dark.webp">
        <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-mv-detail-light.webp">
        <img src="./docs/assets/desktop-mv-detail-dark.webp" width="100%" alt="AMDL Desktop full-bleed 16:9 Music Video download detail theater showing YOASOBI’s 祝福 alongside a live sidebar Music Video mini-player">
      </picture>
      <br>
      <sub>Widescreen music videos and sidebar playback</sub>
    </td>
  </tr>
  <tr>
    <td colspan="2" align="center">
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-recognize-dark.webp">
        <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-recognize-light.webp">
        <img src="./docs/assets/desktop-recognize-light.webp" width="100%" alt="AMDL Desktop Recognize screen showing YOASOBI’s アイドル matched via system audio with Hi-Res Lossless, Dolby Atmos, and alternate editions">
      </picture>
      <br>
      <sub>Four-platform song recognition with Hi-Res catalog matching</sub>
    </td>
  </tr>
</table>

<a id="web-console"></a>

## Four ways to use one engine

AMDL’s pure-Go engine supports multiple accounts and two-factor authentication. It runs without FFmpeg or an external wrapper.

| Interface | What you can do | Guide |
| --- | --- | --- |
| **Desktop app** | Download locally or on a remote server, play lossless music and videos, and customize themes and wallpapers. Available in English, Simplified and Traditional Chinese, and Japanese. | [Desktop](docs/install.md#the-desktop-app) |
| **Web console** | Open the classic console at `/console/` or enable the WebAssembly app at `/wasm/` for built-in playback. | [Deployment](docs/deployment.md) · [Standalone web app](#cloudflare-web) |
| **CLI & TUI** | Run `amdl` for an interactive terminal or use `amdl cli` for JSON output in scripts. | [CLI & TUI](docs/cli.md) |
| **API & MCP** | Track jobs over `/api/v1` and SSE, or connect an AI assistant through `amdl mcp`. | [API](docs/api.md) · [OpenAPI](internal/api/openapi.yaml) · [MCP](docs/cli.md#mcp-server) |

## More ways to install

Find other versions and `SHA256SUMS` on [GitHub Releases](https://github.com/AMDL-Web/apple-music-downloader/releases). The desktop app supports in-app updates. The macOS builds are notarized by Apple. Windows installers are unsigned, and a portable `.tar.gz` is also available. See the [desktop installation guide](docs/install.md#the-desktop-app) for system requirements and package names.

Choose Stable (default), RC, or Main in **Settings › Updates**. Main builds are available for Apple Silicon and Linux x86-64. Switching channels keeps your data and never downgrades the app.

<a id="linux-install"></a>

### Linux CLI

Install the CLI and embedded web console, enable the background service, and sign in. The installer checks the download against `SHA256SUMS`.

```bash
curl -fsSL https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/main/deploy/install/install.sh | sh
amdl service install
amdl wrapper login
```

You can also install the CLI via [Homebrew, Scoop, or PowerShell](docs/install.md#install-the-binary). If you already have the desktop app, install its bundled CLI from **Settings › General › Command-line tool**.

<a id="docker-compose"></a>

### Docker Compose (NAS / server)

Copy [`deploy/docker-compose.yml`](deploy/docker-compose.yml) into an empty directory. Create the downloads folder before starting the [container](https://github.com/AMDL-Web/apple-music-downloader/pkgs/container/apple-music-downloader) so Docker doesn’t create it as `root`.

```bash
mkdir -p data/downloads
docker compose up -d
```

Open <http://localhost:18080/console/> and sign in under **Settings › Account**. Files go to `./data/downloads`. See the [deployment guide](docs/deployment.md) for permissions, reverse proxies, and network settings.

<a id="cloudflare-web"></a>

### Cloudflare Workers personal web app

<p>
  <a href="https://deploy.workers.cloudflare.com/?url=https://github.com/AMDL-Web/apple-music-downloader/tree/main/workers/web"><img src="https://deploy.workers.cloudflare.com/button" alt="Deploy to Cloudflare"></a>
</p>

Deploy AMDL to your Cloudflare account without a VPS, NAS, or R2 bucket. Both the interface and the Go backend run in your browser via WebAssembly. Chromium browsers can write directly to a local folder. Other browsers download one ZIP per job.

The app follows stable releases by default. See the [self-hosting guide](workers/web/README.md) for update channels, themes, Cloudflare Access, and optional private R2 storage.

<details>
<summary>Common Cloudflare settings</summary>

Change these variables under **Settings › Variables and Secrets** in your Worker.

| Variable | Default | Purpose |
| --- | --- | --- |
| `AMDL_CHANNELS` | `stable` | Comma-separated channels to follow (`stable`, `rc`, `main` — e.g. `stable,rc`). |
| `AMDL_TITLE` | `AMDL` | Browser tab and launcher title. |
| `AMDL_DEFAULT_THEME` | `album-glass` | Initial theme preset (`default`, `apple-music`, `album-glass`, `oled`, `warm-vinyl`). |
| `WISP_ALLOWED_HOSTS` | `*.apple.com,s.mzstatic.com` | TCP 443 allowlist for the built-in `/wisp/` relay (append your remote wrapper host if needed). |
| `WISP_ENABLED` | `true` | Set `false` to disable the built-in `/wisp/` endpoint (`WISP_URL` sets an external `wss://` relay). |
| `AMDL_WRAPPER_URL` | *(empty)* | Optional credential-free remote wrapper URL seeded once on fresh browser DB init. |

</details>

## Library layout & automation

AMDL groups tracks by album artist and album. Song, album, and artist downloads share one deduplicated library. Playlists and stations get separate folders. The [default paths](docs/download-pipeline.md#output-paths) below start at `download.downloads_dir` (`./data/downloads` in Docker).

```text
downloads/
├── library/{AlbumArtist}/{AlbumName}/
│   ├── cover.jpg
│   └── 01. {SongName}.m4a        # or .flac (lossless_format=flac) + optional .lrc / .ttml and CD1/ disc subfolders
├── playlists/{PlaylistName}/
└── stations/{StationName}/
```

- **Files and tags.** Use `download.disc_folder_format` to split multi-disc albums into folders and `download.disabled_tags` to omit tags. Customize file names and tags with [processing rules](docs/processing-rules.md) or the [guide for AI agents](docs/processing-rules-ai.md).
- **Lyrics and volume.** Set timing and extra lines for `.lrc` files separately from embedded lyrics. [ReplayGain](docs/download-pipeline.md#replaygain) is off by default. In `album` mode, completing a partial album updates tags on previously downloaded stereo tracks of the same quality.
- **Automation.** [Built-in webhooks](docs/automation.md) refresh Plex, Jellyfin, Emby, and Navidrome. Send notifications via ntfy, Bark, Telegram, Discord, Slack, or Gotify. You can also [run your own commands](configs/hooks.example.yaml).

## Why it's so fast

While tracks download, AMDL verifies the audio and fetches artwork and lyrics in parallel. In a [four-album benchmark](docs/hiro-benchmarks.md) capped at 55 MB/s, **74 tracks (3.94 GiB) took 77.39 seconds**. The theoretical minimum was 76.96 seconds.

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/download-pipeline-speed-en-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/download-pipeline-speed-en-light.svg">
    <img src="./docs/assets/download-pipeline-speed-en-dark.svg" width="100%" alt="AMDL parallel download pipeline trace: 245.1 MiB Hotel California in 4.49 s and Dolby Atmos Blinding Lights in 0.99 s (median of 3 clean runs), with T=0ms cover prefetch warming the head free slot, lyrics, FairPlay key prefetch, and live decrypt+verify all overlapping CDN transfer and only 3.5–5.5 ms of zero-copy faststart tagging and commit">
  </picture>
</p>

<details>
<summary>Download pipeline and file layout</summary>

- **Everything parallelizable hides behind CDN transfer:** At job `T = 0 ms` right after metadata resolves, **artwork prefetches into memory** so track 1 already knows the cover size before opening `.m4a`; meanwhile **FairPlay keys and lyrics** fetch concurrently in the background, and decryption and verification start immediately once keys arrive, running **live as chunks download** with `0 ms` extra wait when the download finishes.
- **Saturate your bandwidth:** Tracks ≥16 MiB automatically use **4-stream concurrent Range transfers** with slow-edge tail hedging, bypassing single-stream throttling and stall spikes while preserving resumable encrypted checkpoints.
- **Millisecond local overhead & streaming-ready M4A:** In-process pure-Go engine via [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) (no external wrapper or QEMU); hot paths for **FairPlay AES decryption, ALAC packet scanning, and Atmos CRC-16 verification** are hand-written zero-CGO `amd64` / `arm64` **Plan 9 assembly** (AVX-512 / AVX2 / AES-NI / ARMv8 Crypto & PMULL). Pure-Go M4A muxing reserves space at the front and tags **faststart files (`ftyp → moov → mdat`) in place** without rewriting `mdat` when the tags fit. Remaining space sits beside `ilst` for compatible tag editors. See [historical benchmarks](docs/benchmarks.md).

</details>

## Architecture & verified performance

<p align="center">
  <img src="./docs/assets/architecture.svg" width="100%" alt="AMDL pure-Go architecture: four client surfaces talk over /api/v1 REST and SSE to a single zero-FFmpeg, zero-external-wrapper Go binary backed by SQLite Schema v22, adaptive 4-stream Range transfers, in-process amcore-hiro-go Apple Music provisioning and FairPlay decryption, and pure-Go progressive M4A muxing and verification">
</p>

AMDL runs Apple Music provisioning, FairPlay key acquisition, and hardware-accelerated AES-128-CBC decryption natively in-process via [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) and streams samples directly into the pure-Go progressive M4A muxer so no whole-track plaintext ever touches disk. See [docs/architecture.md](docs/architecture.md) and [docs/download-pipeline.md](docs/download-pipeline.md) for the full track statechart, concurrency pools, and codec fallback chain.

<details>
<summary>Benchmark results and comparisons with earlier versions</summary>

The [benchmark report](docs/benchmarks.md) gives the hardware, methodology, and historical baselines.

| Area | Measured result |
| --- | --- |
| **Pure-Go in-process end-to-end download** | 4 full albums (`74 tracks / 3.94 GiB`) in **77.39 s** (99.4% of `55 MB/s` wire limit, **4.97×** vs G0), **308 MiB** local peak RSS; 5-track calibrated **13.11 s**; post-CDN tail **2–9 ms** |
| **Pure-Go muxing & zero-CGO assembly kernels** | Hardware AES decrypt **12–46 GB/s** (`0 allocs/op`); ALAC Rice asm scan **1.1 GB/s**; Atmos CRC-16 asm verify up to **76 GB/s**; pure-Go M4A mux **8.6× faster** than FFmpeg, heap **-74.7%**, faststart head-`moov` in-place tagging **27.1×** |
| **Single-process runtime vs historical wrappers** | **0 external processes** (`CGO_ENABLED=0` static binary); cold start **49.7 ms** P50 (**98×** vs `v1` container, **188×** vs QEMU, **62×** vs `native-lite`); idle RSS **34.7–47.1 MiB** (**-81%** vs QEMU); 30s idle CPU **0.03 s** (**33×** less vs QEMU) |
| **SQLite Schema v10 (133k rows)** | `43.1 ms` atomic migration; `canonical_key` `58.00 → 0.68 ms` (**85.3×**), `ListJobs` top 50 `479 → 17.5 µs` (**27.4×**), `MilestonesAfter(95k)` **5.7×**, per-track WAL commits **-50%** |
| **Clients & I/O** | Web Console gzip `1,254 → 419 KiB` (**-66.6%**), Desktop tray hide frees up to **384 MiB** & `<= 3 allocs/row`, TUI ANSI **-4.7% to -18.5%** |

</details>

## Documentation

| Topic | Guides |
| --- | --- |
| Installation | [Desktop and CLI](docs/install.md) · [Docker and NAS](docs/deployment.md) · [Cloudflare Workers](workers/web/README.md) |
| Library setup | [Configuration](docs/configuration.md) · [Example config](configs/config.example.yaml) · [Processing rules](docs/processing-rules-examples.md) · [Automation](docs/automation.md) |
| Integration | [CLI](docs/cli.md) · [MCP](docs/cli.md#mcp-server) · [REST and SSE](docs/api.md) · [OpenAPI](internal/api/openapi.yaml) |
| Development | [Repository layout](docs/architecture.md#repository-layout) · [Reading map](docs/architecture.md#reading-map) · [Download pipeline](docs/download-pipeline.md) · [Benchmarks](docs/benchmarks.md) |

[Browse all documentation](docs/README.md)

## Limits

- **Music video quality.** Built-in FairPlay already supports Enhanced HLS (`.mp4`) up to **1080p** (including HEVC, HDR / Dolby Vision, and Dolby Atmos / AC-3 / AAC), with Classic FairPlay (`.m4v`, up to 1080p SDR/AAC) as fallback when Enhanced HLS is unavailable. Only **4K (2160p)** requires an enabled PlayReady SL3000 or Widevine L1 credential. Within `download.music_video_quality`, downloads try compatible Enhanced HLS tiers from highest to lowest before falling back to Classic. This applies to standalone videos and videos in albums and playlists.
- **Single user, no auth.** Every API endpoint is intentionally unauthenticated. Place access control in a reverse proxy or gateway in front of it.
- **Radio has no fixed tracklist.** Curated and personalized stations resolve to whatever rolling tracks Apple offers right now; live broadcasts such as Apple Music 1 record a time-bounded `.m4a` clip controlled by `download.radio_duration_seconds` (default 30 s, 1–3600 s).
- **Undocumented Apple catalog.** `amp-api.music.apple.com` serves Enhanced HLS manifests and motion covers with a scraped web token and may change without notice.

## Contributing

Requires Go (version in [`go.mod`](go.mod)) and Node.js 26 for script tests (`ffmpeg` is only used by optional test-only golden reference checks in `internal/media`). Run `make dev` for a no-login simulate backend on `127.0.0.1:18080`, `make verify-changed` for routine scoped edits (`make verify` for full local verification), and `make check` for the local equivalent of the core CI jobs. Submit pull requests from feature branches with DCO sign-off (`git commit -s`); see [CONTRIBUTING.md](CONTRIBUTING.md).

## Credits & License

[AGPL-3.0](LICENSE).

- Native Apple Music protocol, FairPlay key acquisition, and hardware-accelerated decryption are powered by [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go), whose original implementation comes from [Hiro](https://github.com/SyngUp/Hiro) (named after [Hiro Shinosawa (篠澤広)](https://bangumi.tv/character/153582)).
