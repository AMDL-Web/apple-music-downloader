# AMDL

<p align="center">
  <a href="https://amdl.dev"><img src="https://img.shields.io/badge/website-amdl.dev-111827" alt="Website"></a>
  <a href="https://demo.amdl.dev"><img src="https://img.shields.io/badge/live_demo-demo.amdl.dev-2563EB" alt="Try Live Demo"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases"><img src="https://img.shields.io/github/v/release/AMDL-Web/apple-music-downloader?label=release" alt="Latest release"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/actions/workflows/main.yml"><img src="https://github.com/AMDL-Web/apple-music-downloader/actions/workflows/main.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/pkgs/container/apple-music-downloader"><img src="https://img.shields.io/badge/ghcr.io-amd64%20%2B%20arm64-blue" alt="GHCR"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/AMDL-Web/apple-music-downloader" alt="Go version">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0-green" alt="AGPL-3.0"></a>
</p>

<p align="center"><strong>English</strong> · <a href="README.zh-CN.md">简体中文</a></p>

**The fastest Apple Music downloader — pure Go, zero CGO, zero FFmpeg, zero external wrapper.**

Downloads songs, albums, music videos, playlists, artists, stations, and `isrc:` lookups directly to local disk (up to 24-bit/192 kHz Lossless ALAC, optional pure-Go lossless FLAC conversion, Dolby Atmos, and up to 4K/HDR/Dolby Vision/Atmos HLS Music Videos). One pure-Go engine powers a native desktop app, an embedded web console, a scriptable CLI/TUI, and a 4-tool progressive-disclosure MCP server covering 73 capabilities.

<p align="center">
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/macOS_Apple_Silicon-.dmg-111827?style=for-the-badge&logo=apple&logoColor=white" alt="Download macOS Apple Silicon (.dmg)"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/Windows_x64-setup.exe-0078D4?style=for-the-badge&logo=windows&logoColor=white" alt="Download Windows x64 (setup.exe)"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/Windows_x64_Portable-.tar.gz-0369A1?style=for-the-badge&logo=windows&logoColor=white" alt="Download Windows x64 Portable (.tar.gz)"></a>
</p>
<p align="center">
  <sub><a href="#linux-install">Linux CLI install</a> · <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest">All releases &amp; SHA256</a> · <a href="#docker-compose">Docker / NAS</a> · <a href="#cloudflare-web">Cloudflare Web</a></sub>
</p>
<p align="center">
  <strong>Want to try it first?</strong> Open the live WebAssembly web demo at <a href="https://demo.amdl.dev"><strong>demo.amdl.dev</strong></a> — runs right in your browser with zero install.
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-hero-dark.webp">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-hero-light.webp">
    <img src="./docs/assets/desktop-hero-dark.webp" width="100%" alt="AMDL Desktop App in Album Glass theme showing a completed 48-track 16-bit/44.1 kHz ALAC soundtrack download (649.5 MB in 6 seconds) with active sidebar Music Video mini-player, per-track status, 2-account cross-region load-balancing activity log, and adaptive dark and light themes">
  </picture>
  <br>
  <sub>Measured on a 2 Gbps link with 2-account cross-region load balancing (JP 39 · CN 10 requests, 6.34 s total) — Album Glass theme with live Music Video mini-player</sub>
</p>

<table>
  <tr>
    <td width="50%" align="center">
      <!-- Recapture at 1920×1200: YOASOBI アイドル, 13.80 s (天才的なアイドル lit, 様 dim), all three corner controls hidden. -->
      <img src="./docs/assets/desktop-player.webp" width="100%" alt="AMDL Desktop playing YOASOBI’s アイドル in 24-bit/96 kHz ALAC, with word-synced lyrics beside the cover art">
      <br>
      <sub>Built-in lossless player with word-synced lyrics and adaptive cover-art glow</sub>
    </td>
    <td width="50%" align="center">
      <img src="./docs/assets/desktop-player-spatial.webp" width="100%" alt="AMDL Desktop Dolby Atmos Spatial Stage in Orbit view playing Hitsujibungaku’s Burning with 15 live decoded audio objects, 3D speaker layout, and per-object spectrum ribbon">
      <br>
      <sub>Dolby Atmos Spatial Stage (Orbit view) with real-time object tracking and binaural rendering</sub>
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
      <sub>Download queue in Album Glass theme with cover strip and synchronized mini-player</sub>
    </td>
    <td width="50%" align="center">
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-mv-detail-dark.webp">
        <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-mv-detail-light.webp">
        <img src="./docs/assets/desktop-mv-detail-dark.webp" width="100%" alt="AMDL Desktop full-bleed 16:9 Music Video download detail theater showing YOASOBI’s 祝福 alongside a live sidebar Music Video mini-player">
      </picture>
      <br>
      <sub>Full-bleed 16:9 Music Video download theater with live sidebar mini-video playback</sub>
    </td>
  </tr>
</table>

## Why it's so fast

**The core idea is to push every local cost outside necessary network transfers close to zero, and hide the remaining requests behind the download via parallelism — so total download speed depends almost entirely on your bandwidth.**

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/download-pipeline-speed-en-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/download-pipeline-speed-en-light.svg">
    <img src="./docs/assets/download-pipeline-speed-en-dark.svg" width="100%" alt="AMDL parallel download pipeline trace: 245.1 MiB Hotel California in 4.49 s and Dolby Atmos Blinding Lights in 0.99 s (median of 3 clean runs), with T=0ms cover prefetch warming the head free slot, lyrics, FairPlay key prefetch, and live decrypt+verify all overlapping CDN transfer and only 3.5–5.5 ms of zero-copy faststart tagging and commit">
  </picture>
</p>

- **Everything parallelizable hides behind CDN transfer:** At job `T = 0 ms` right after metadata resolves, **artwork prefetches into memory** so track 1 already knows the cover size before opening `.m4a`; meanwhile **FairPlay keys and lyrics** fetch concurrently in the background, and decryption and verification start immediately once keys arrive, running **live as chunks download** with `0 ms` extra wait when the download finishes.
- **Saturate your bandwidth:** Tracks ≥16 MiB automatically use **4-stream concurrent Range transfers** with slow-edge tail hedging, bypassing single-stream throttling and stall spikes while preserving resumable encrypted checkpoints.
- **Millisecond local overhead & streaming-ready M4A:** In-process pure-Go engine via [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) (no external wrapper or QEMU); hot paths for **FairPlay AES decryption, ALAC packet scanning, and Atmos CRC-16 verification** are hand-written zero-CGO `amd64` / `arm64` **Plan 9 assembly** (AVX-512 / AVX2 / AES-NI / ARMv8 Crypto & PMULL). Pure-Go M4A muxing reserves space at the front and tags **faststart files (`ftyp → moov → mdat`) in place** without rewriting `mdat` when the tags fit. Remaining space sits beside `ilst` for compatible tag editors. See [historical benchmarks](docs/benchmarks.md).

## Other highlights

- **Full-fidelity audio, Music Videos, optional FLAC, artwork & lyrics:** Lossless ALAC (up to 24-bit/192 kHz), built-in pure-Go lossless ALAC → FLAC conversion, Dolby Atmos (`ec3` / `ac3`), Classic AAC (`aac-classic`) & AAC fallback, Classic `.m4v` and up to **4K / HDR / Dolby Vision / Dolby Atmos HLS `.mp4` Music Videos** with closed captions, up to 5000px static & motion artwork, and word-synced `.lrc` / `.ttml` lyrics (with translations and romanization).
- **Built-in lossless & MV playback, AI-assisted processing rules & custom themes:** The desktop app (local or remote) and the WebAssembly web console at `/wasm/` share the same Go audio/video playback engine (with Dolby Atmos Spatial Stage, word-synced lyrics, and 16:9 cinema MV playback) and stream directly from Apple’s CDN. Other features include visual/JSON processing rules with presets, real-library preview, localized AI prompt/error-fix export, pre-save CLI/HTTP/MCP validation, and rule bundles; custom themes, 16-bit blurred wallpapers, and one-click `amdl` CLI installation from Desktop.
- **In-process multi-account native engine:** Built directly on [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) across macOS, Windows, and Linux (`amd64` / `arm64`) — sign in directly with Apple ID + 2FA with zero external wrapper daemon, QEMU, Docker, or Linux user namespaces.
- **Hands-free automation & diagnostics:** Automated Apple Music library sync, 10 built-in webhook presets (**Plex**, **Jellyfin**, **Emby**, **Navidrome**, **ntfy**, **Bark**, **Telegram**, **Discord**, **Slack**, **Gotify**) with debouncing, system alerts, and custom exec hooks, plus one-click sanitized diagnostic ZIP export.

<a id="web-console"></a>

## Four ways to use one engine

Every surface talks to the same Go core (`internal/`) over `/api/v1` REST and Server-Sent Events:

| Surface | Directory | What you get | Guide |
| --- | --- | --- | --- |
| **Desktop App** | `apps/desktop` | Native macOS / Windows / Linux app (EN / 简体中文 / 繁體中文 / 日本語), macOS Developer ID signed & notarized, built-in lossless player, custom themes & wallpapers, one-click CLI install, standalone or remote mode, tray panel, Ed25519-verified auto-updates | [Desktop app](docs/install.md#the-desktop-app) |
| **Web Console & Standalone Web** | `apps/console`, `workers/web` | On-demand WebAssembly Web Console at `/wasm/` with pure-Go lossless & MV playback, plus the zero-build classic Preact console embedded at `/console/` (`476 KiB` pre-compressed gzip, kept in maintenance mode) and a one-click Cloudflare Workers personal web app template | [Deployment](docs/deployment.md) · [Cloudflare Web](#cloudflare-web) |
| **CLI & TUI** | `apps/amdl` | JSON-first CLI for scripts (`amdl cli search "<task>"`), 20 Hz interactive terminal UI (`amdl`), login background service (`amdl service install`) | [CLI & TUI](docs/cli.md) |
| **REST / SSE API & MCP** | `internal/api` | Versioned `/api/v1` REST + SSE ([OpenAPI](internal/api/openapi.yaml)) and `amdl mcp` exposing **4 progressive-disclosure MCP tools** covering 73 capabilities | [API](docs/api.md) · [MCP](docs/cli.md#mcp-server) |

## Quick start

You need an active Apple Music subscription. Pick whichever setup fits your machine:

### 1. Desktop app (recommended for macOS / Windows)

Click a download badge above to grab the package for your platform from [GitHub Releases](https://github.com/AMDL-Web/apple-music-downloader/releases/latest) (macOS `.dmg` / Windows `setup.exe` / Windows portable `.tar.gz`). macOS builds are notarized by Apple and support Ed25519-verified in-app auto-updates (Windows installers are not signed yet; choose *More info › Run anyway* on SmartScreen). On first launch, sign straight into your Apple Music account in-app. See [docs/install.md](docs/install.md#the-desktop-app).

<a id="linux-install"></a>

### 2. Linux (recommended via terminal)

Single-binary CLI, embedded web console, and login background service (automatically verifies `SHA256SUMS`):

```bash
curl -fsSL https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/main/deploy/install/install.sh | sh
amdl service install
amdl wrapper login
```

For the Linux desktop GUI, download the `.deb` package (Debian / Ubuntu) from [GitHub Releases](https://github.com/AMDL-Web/apple-music-downloader/releases/latest) and install via terminal:

```bash
sudo apt install ./amdl-desktop_<version>_amd64.deb
```

On other distros, unpack `amdl-desktop-<version>-linux-<arch>.tar.gz` (`amd64` or `arm64`) and run `amdl-desktop` (requires GTK 4.14+, with in-app delta auto-updates). PowerShell, Homebrew, Scoop, simulate mode (`make dev`, no Apple ID required), and running from source (`go run ./apps/amdl serve`): [docs/install.md](docs/install.md).

<a id="docker-compose"></a>

### 3. Docker Compose (NAS / server)

Copy [`deploy/docker-compose.yml`](deploy/docker-compose.yml) to an empty directory, create `./data/downloads` first so Docker does not auto-create it as `root:root`, and start the container:

```bash
mkdir -p data/downloads
docker compose up -d
```

Open `http://localhost:18080/`, go to **Settings › Account**, and sign in directly with your Apple ID (you can switch to the WebAssembly desktop-grade Web Console at `/wasm/` from the Console banner or Settings; the classic `/console/` remains available under maintenance). Finished files land in `./data/downloads`. Full Docker, `PUID`/`PGID`, prerelease tag, `/wasm/`, reverse-proxy, and Cloudflare WARP options: [docs/deployment.md](docs/deployment.md).

<a id="cloudflare-web"></a>

### 4. Cloudflare Workers (one-click personal web app)

<p>
  <a href="https://deploy.workers.cloudflare.com/?url=https://github.com/AMDL-Web/apple-music-downloader/tree/main/workers/web"><img src="https://deploy.workers.cloudflare.com/button" alt="Deploy to Cloudflare"></a>
</p>

Deploy your own standalone AMDL browser app on your personal Cloudflare account in one click (**no VPS, no NAS, no R2 bucket, and no CLI required**). Both the UI and pure-Go backend run locally inside your browser via WebAssembly:

- **Full personal app experience:** On first launch, sign in to your Apple Music account and pick a local downloads folder (Chromium File System Access API, or automatic per-job ZIPs in other browsers) just like the desktop app — sessions, keys, settings, and history stay strictly in browser IndexedDB.
- **Follows AMDL releases automatically:** Defaults to the `stable` release channel via edge-cached upstream delivery, showing one-click sidebar update prompts whenever a new AMDL version ships. Your Worker runs its own isolated, zero-knowledge same-origin `/wisp/` relay (port 443 allowlist only; audio and cover art fetch directly from Apple’s CDN).
- **Customize anytime in Cloudflare Dashboard:** To follow prereleases or tweak settings after deploying, add plain variables under your Worker’s **Settings › Variables and Secrets** (takes effect immediately, no CLI needed):

| Variable | Default | Purpose |
| --- | --- | --- |
| `AMDL_CHANNELS` | `stable` | Comma-separated channels to follow (`stable`, `rc`, `main` — e.g. `stable,rc`). |
| `AMDL_TITLE` | `AMDL` | Browser tab and launcher title. |
| `AMDL_DEFAULT_THEME` | `album-glass` | Initial theme preset (`default`, `apple-music`, `album-glass`, `oled`, `warm-vinyl`). |
| `WISP_ALLOWED_HOSTS` | `*.apple.com,s.mzstatic.com` | TCP 443 allowlist for the built-in `/wisp/` relay (append your remote wrapper host if needed). |
| `WISP_ENABLED` | `true` | Set `false` to disable the built-in `/wisp/` endpoint (`WISP_URL` sets an external `wss://` relay). |
| `AMDL_WRAPPER_URL` | *(empty)* | Optional credential-free remote wrapper URL seeded once on fresh browser DB init. |

To keep a personal custom-domain instance private, place **Cloudflare Access** in front of it. Full variable reference, `seedConfig` defaults, and the optional **self-managed private R2 bucket** mode (100% independent of `demo.amdl.dev` via `publish.mjs`): [workers/web/README.md](workers/web/README.md).

## Architecture & verified performance

<p align="center">
  <img src="./docs/assets/architecture.svg" width="100%" alt="AMDL pure-Go architecture: four client surfaces talk over /api/v1 REST and SSE to a single zero-FFmpeg, zero-external-wrapper Go binary backed by SQLite Schema v15, adaptive 4-stream Range transfers, in-process amcore-hiro-go Apple Music provisioning and FairPlay decryption, and pure-Go progressive M4A muxing and verification">
</p>

AMDL runs Apple Music provisioning, FairPlay key acquisition, and hardware-accelerated AES-128-CBC decryption natively in-process via [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) and streams samples directly into the pure-Go progressive M4A muxer so no whole-track plaintext ever touches disk. See [docs/architecture.md](docs/architecture.md) and [docs/download-pipeline.md](docs/download-pipeline.md) for the full track statechart, concurrency pools, and codec fallback chain.

Measured performance summary (full methodology, hardware provenance, and historical baselines in [docs/benchmarks.md](docs/benchmarks.md)):

| Area | Measured result |
| --- | --- |
| **Pure-Go in-process end-to-end download** | 4 full albums (`74 tracks / 3.94 GiB`) in **77.39 s** (99.4% of `55 MB/s` wire limit, **4.97×** vs G0), **308 MiB** local peak RSS; 5-track calibrated **13.11 s**; post-CDN tail **2–9 ms** |
| **Pure-Go muxing & zero-CGO assembly kernels** | Hardware AES decrypt **12–46 GB/s** (`0 allocs/op`); ALAC Rice asm scan **1.1 GB/s**; Atmos CRC-16 asm verify up to **76 GB/s**; pure-Go M4A mux **8.6× faster** than FFmpeg, heap **-74.7%**, faststart head-`moov` in-place tagging **27.1×** |
| **Single-process runtime vs historical wrappers** | **0 external processes** (`CGO_ENABLED=0` static binary); cold start **49.7 ms** P50 (**98×** vs `v1` container, **188×** vs QEMU, **62×** vs `native-lite`); idle RSS **34.7–47.1 MiB** (**-81%** vs QEMU); 30s idle CPU **0.03 s** (**33×** less vs QEMU) |
| **SQLite Schema v10 (133k rows)** | `43.1 ms` atomic migration; `canonical_key` `58.00 → 0.68 ms` (**85.3×**), `ListJobs` top 50 `479 → 17.5 µs` (**27.4×**), `MilestonesAfter(95k)` **5.7×**, per-track WAL commits **-50%** |
| **Clients & I/O** | Web Console gzip `1,254 → 419 KiB` (**-66.6%**), Desktop tray hide frees up to **384 MiB** & `<= 3 allocs/row`, TUI ANSI **-4.7% to -18.5%** |

## Library layout & automation

You can omit individual M4A and FLAC tags with `download.disabled_tags` and configure `.lrc` timing and extra lines separately from embedded lyrics. [ReplayGain](docs/download-pipeline.md#replaygain) is off by default. In `album` mode, completing a partial album also updates the tags of previously downloaded stereo tracks of the same quality.

Songs, albums, and artists converge into one deduplicated library under `download.downloads_dir` (`./data/downloads` in Docker), with optional multi-disc folders (`download.disc_folder_format`), [processing rules for names and tags](docs/processing-rules.md) with [a guide for AI agents](docs/processing-rules-ai.md), standalone covers, and `.lrc` / `.ttml` sidecars:

```text
downloads/
├── library/{PrimaryAlbumArtist}/{AlbumName}/
│   ├── cover.jpg
│   └── 01. {SongName}.m4a        # or .flac (lossless_format=flac) + optional .lrc / .ttml and CD1/ disc subfolders
├── playlists/{PlaylistName}/
└── stations/{StationName}/
```

Runtime settings and webhooks live in SQLite (`amdl.db`) with optional partial overrides in `configs/config.yaml` (full reference in [`configs/config.example.yaml`](configs/config.example.yaml), [docs/configuration.md](docs/configuration.md), and [docs/download-pipeline.md#output-paths](docs/download-pipeline.md#output-paths)). Trigger media-server refreshes or notifications on job and system events with 10 built-in webhook presets or optional exec hooks ([`configs/hooks.example.yaml`](configs/hooks.example.yaml)), or auto-download newly added Apple Music library songs via **Library sync** ([docs/automation.md](docs/automation.md)).

## Documentation

| Page | Covers |
| --- | --- |
| [docs/install.md](docs/install.md) | Desktop app, binary install scripts, Homebrew / Scoop, in-process account login, background service |
| [docs/deployment.md](docs/deployment.md) | Docker Compose, single-container NAS/VPS image, Cloudflare WARP `catalog.proxy`, mounts, `PUID`/`PGID`, reverse proxies |
| [workers/web/README.md](workers/web/README.md) | One-click Cloudflare Workers personal web app template, runtime variables, Cloudflare Access privacy setup, and optional self-managed R2 archive |
| [docs/configuration.md](docs/configuration.md) | SQLite runtime config (`amdl.db`), optional `config.yaml` overrides, `AMDL_*` env vars, live vs restart keys |
| [docs/cli.md](docs/cli.md) | `amdl` CLI JSON contracts, exit codes, 20 Hz TUI, and 4-tool progressive-disclosure MCP server |
| [docs/api.md](docs/api.md) | `/api/v1` curl examples, job overrides, error codes, SSE resumption ([OpenAPI](internal/api/openapi.yaml)) |
| [docs/architecture.md](docs/architecture.md) | Process lifecycle, package boundaries, storage, [repository layout](docs/architecture.md#repository-layout), and [reading map](docs/architecture.md#reading-map) |
| [docs/download-pipeline.md](docs/download-pipeline.md) | Track statechart, pure-Go mux & verify, adaptive Range, concurrency pools, lyrics, output paths |
| [docs/automation.md](docs/automation.md) | Job & system hooks (10 built-in presets + exec) and Apple Music library sync |
| [docs/benchmarks.md](docs/benchmarks.md) | Verified performance benchmarks and historical v2.0 / v1.x snapshots |
| [docs/README.md](docs/README.md) | Complete index of all documentation pages |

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
