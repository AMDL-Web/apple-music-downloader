# AMDL

<p align="center">
  <a href="https://amdl.dev"><img src="https://img.shields.io/badge/website-amdl.dev-111827" alt="Website"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases"><img src="https://img.shields.io/github/v/release/AMDL-Web/apple-music-downloader?label=release" alt="Latest release"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/actions/workflows/ci.yml"><img src="https://github.com/AMDL-Web/apple-music-downloader/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/pkgs/container/apple-music-downloader"><img src="https://img.shields.io/badge/ghcr.io-amd64%20%2B%20arm64-blue" alt="GHCR"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/AMDL-Web/apple-music-downloader" alt="Go version">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0-green" alt="AGPL-3.0"></a>
</p>

<p align="center"><strong>English</strong> · <a href="README.zh-CN.md">简体中文</a></p>

**The fastest Apple Music downloader — pure Go, zero CGO, zero FFmpeg, zero external wrapper.**

Measured live: **0.99 s** for a Dolby Atmos track, **1.3 s** for Lossless ALAC, and **4.49 s** for a **24-bit/192 kHz Hi-Res** track.

Downloads songs, albums, playlists, artists, stations, and `isrc:` lookups directly to local disk (up to 24-bit/192 kHz Lossless ALAC, optional pure-Go lossless FLAC conversion, and Dolby Atmos). One pure-Go engine powers a native desktop app, an embedded web console, a scriptable CLI/TUI, and a 4-tool progressive-disclosure MCP server covering 71 capabilities.

<p align="center">
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/macOS_Apple_Silicon-.dmg-111827?style=for-the-badge&logo=apple&logoColor=white" alt="Download macOS Apple Silicon (.dmg)"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/Windows_x64-setup.exe-0078D4?style=for-the-badge&logo=windows&logoColor=white" alt="Download Windows x64 (setup.exe)"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/Windows_x64_Portable-.tar.gz-0369A1?style=for-the-badge&logo=windows&logoColor=white" alt="Download Windows x64 Portable (.tar.gz)"></a>
</p>
<p align="center">
  <sub>No Docker, QEMU, or FFmpeg required · <a href="#linux-install">Linux CLI install</a> · <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest">All releases &amp; SHA256</a> · <a href="#docker-compose">Docker / NAS</a> · <a href="#cloudflare-web">Cloudflare Web</a></sub>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-hero-dark.webp">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-hero-light.webp">
    <img src="./docs/assets/desktop-hero-dark.webp" width="100%" alt="AMDL Desktop App showing a completed 40-track 24-bit/48 kHz ALAC soundtrack download (1.1 GB in 5 seconds) with Play all, active sidebar mini-player, per-track status, 2-account load-balancing activity log, and adaptive dark and light themes">
  </picture>
  <br>
  <sub>Measured on a 2 Gbps link with 2-account cross-region load balancing (JP 22 · CN 20 requests, 4.68 s total), with the sidebar mini-player active.</sub>
</p>

<p align="center">
  <!-- Recapture at 1920×1200: YOASOBI アイドル, 13.80 s (天才的なアイドル lit, 様 dim), all three corner controls hidden. -->
  <img src="./docs/assets/desktop-player.webp" width="100%" alt="AMDL Desktop playing YOASOBI’s アイドル in 24-bit/96 kHz ALAC, with word-synced lyrics beside the cover art">
  <br>
  <sub>Built-in lossless player with word-synced lyrics and a backdrop that matches the cover art.</sub>
</p>

## Why it's so fast

**The core idea is to push every local cost outside necessary network transfers close to zero, and hide the remaining requests behind the download via parallelism — so total download speed depends almost entirely on your bandwidth.**

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/download-pipeline-speed-en-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/download-pipeline-speed-en-light.svg">
    <img src="./docs/assets/download-pipeline-speed-en-dark.svg" width="100%" alt="AMDL parallel download pipeline trace: 245.1 MiB Hotel California in 4.49 s and Dolby Atmos Blinding Lights in 0.99 s (median of 3 clean runs), with T=0ms cover prefetch warming the head free slot, lyrics, FairPlay key prefetch, and live decrypt+verify all overlapping CDN transfer and only 3.5–5.5 ms of zero-copy faststart tagging and commit">
  </picture>
</p>

- **Everything parallelizable hides behind CDN transfer:** At job `T = 0 ms` right after metadata resolves, **5000px artwork prefetches into memory** so track 1 already knows the cover size before opening `.m4a`; meanwhile **FairPlay keys and lyrics** fetch concurrently in the background while decryption and verification run **live as chunks arrive**, leaving `0 ms` extra wait when the download finishes.
- **Saturate your bandwidth:** Tracks ≥16 MiB automatically use **4-stream concurrent Range transfers** with slow-edge tail hedging, bypassing single-stream throttling and stall spikes while preserving resumable encrypted checkpoints.
- **Millisecond local overhead & streaming-ready M4A:** In-process pure-Go engine via [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) (no external wrapper or QEMU); hot paths for **FairPlay AES decryption, ALAC packet scanning, and Atmos CRC-16 verification** are hand-written zero-CGO `amd64` / `arm64` Plan 9 assembly (AVX-512 / AVX2 / AES-NI / ARMv8 Crypto & PMULL). Pure-Go M4A muxing reserves space at the front and tags **faststart files (`ftyp → moov → mdat`) in place** without rewriting `mdat` when the tags fit. Remaining space sits beside `ilst` for compatible tag editors. See [historical benchmarks](docs/benchmarks.md).

## Other highlights

- **Full-fidelity audio, optional FLAC, artwork & lyrics:** Lossless ALAC (up to 24-bit/192 kHz), built-in pure-Go lossless ALAC → FLAC conversion (`download.lossless_format: "flac"` + opt-in library migration wizard, zero `ffmpeg`), Dolby Atmos (`ec3` / `ac3`), Classic AAC (`aac-classic`) & AAC fallback, up to 5000px static & motion artwork, and word-synced `.lrc` / `.ttml` lyrics (with translations and romanization).
- **Built-in lossless playback, AI-assisted processing rules & custom themes:** The desktop app (local or remote) and the optional `/wasm/` console share the same Go playback engine and stream directly from Apple’s CDN. Other features include visual/JSON processing rules with presets, real-library preview, localized AI prompt/error-fix export, pre-save CLI/HTTP/MCP validation, and rule bundles; custom themes, 16-bit blurred wallpapers, and one-click `amdl` CLI installation from Desktop.
- **In-process multi-account native engine:** Built directly on [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) across macOS, Windows, and Linux (`amd64` / `arm64`) — sign in directly with Apple ID + 2FA with zero external wrapper daemon, QEMU, Docker, or Linux user namespaces.
- **Hands-free automation & diagnostics:** Automated Apple Music library sync, 10 built-in webhook presets (**Plex**, **Jellyfin**, **Emby**, **Navidrome**, **ntfy**, **Bark**, **Telegram**, **Discord**, **Slack**, **Gotify**) with debouncing, system alerts, and custom exec hooks, plus an always-on Flight Recorder with one-click sanitized diagnostic ZIP export.

<a id="web-console"></a>

## Four ways to use one engine

Every surface talks to the same Go core (`internal/`) over `/api/v1` REST and Server-Sent Events:

| Surface | Directory | What you get | Guide |
| --- | --- | --- | --- |
| **Desktop App** | `apps/desktop` | Native macOS / Windows / Linux app (EN / 简体中文 / 繁體中文 / 日本語), macOS Developer ID signed & notarized, built-in lossless player, custom themes & wallpapers, one-click CLI install, standalone or remote mode, tray panel, Ed25519-verified auto-updates | [Desktop app](docs/install.md#the-desktop-app) |
| **Web Console & Standalone Web** | `apps/console`, `workers/web` | Zero-build Preact UI embedded into `amdl serve` at `/console/` (`476 KiB` pre-compressed gzip), optional on-demand Beta WASM UI at `/wasm/` with pure-Go playback, plus a serverless personal self-hosting template on Cloudflare Workers + R2 | [Deployment](docs/deployment.md) · [Cloudflare Web](#cloudflare-web) |
| **CLI & TUI** | `apps/amdl` | JSON-first CLI for scripts (`amdl cli search "<task>"`), 20 Hz interactive terminal UI (`amdl`), login background service (`amdl service install`) | [CLI & TUI](docs/cli.md) |
| **REST / SSE API & MCP** | `internal/api` | Versioned `/api/v1` REST + SSE ([OpenAPI](internal/api/openapi.yaml)) and `amdl mcp` exposing **4 progressive-disclosure MCP tools** covering 71 capabilities | [API](docs/api.md) · [MCP](docs/cli.md#mcp-server) |

## Quick start

You need an active Apple Music subscription. Pick whichever setup fits your machine:

### 1. Desktop app (recommended for macOS / Windows)

The [built-in player](docs/install.md#built-in-playback) works in both local and remote modes. Select a song’s artwork to play it, or choose **Play all** on an album. In local mode you can play downloaded ALAC, FLAC, and AAC tracks offline. Streaming requires an Apple Music subscription.

Click a download badge above to grab the package for your platform from [GitHub Releases](https://github.com/AMDL-Web/apple-music-downloader/releases/latest) (macOS `.dmg` / Windows `setup.exe` / Windows portable `.tar.gz`). macOS builds (Apple Silicon and Intel) are signed with an Apple Developer ID certificate and notarized by Apple, so they open directly and stay current via Ed25519-verified in-app auto-updates (Windows installers are not signed yet; choose *More info › Run anyway* on SmartScreen). On first launch, sign straight into your Apple Music account in-app — no external wrapper, Docker, QEMU, or `ffmpeg` needed. See [docs/install.md](docs/install.md#the-desktop-app).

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

Open `http://localhost:18080/`, go to **Settings › Account**, and sign in directly with your Apple ID (you can also opt into the Beta WASM desktop console at `/wasm/` from the Console banner or Settings). Finished files land in `./data/downloads`. Full Docker, `PUID`/`PGID`, prerelease tag, `/wasm/`, reverse-proxy, and Cloudflare WARP options: [docs/deployment.md](docs/deployment.md).

<a id="cloudflare-web"></a>

### 4. Cloudflare Workers + R2 (personal self-hosted web app)

Deploy your own browser-based AMDL on your personal Cloudflare account (**1 Worker + 1 private R2 bucket**, no VPS/NAS, no Durable Objects, and no local Go toolchain required). Both the desktop UI and pure-Go backend run locally in your browser via WebAssembly:

- **Your data stays in your browser:** Apple ID sessions, FairPlay keys, settings, and download history live only in browser IndexedDB (never sent to Cloudflare). Finished tracks write straight to a local folder you authorize (Chromium File System Access API) or export as per-job ZIPs.
- **Zero-knowledge built-in relay:** Apple control-plane traffic tunnels end-to-end encrypted TLS through the Worker's stateless same-origin `/wisp/` endpoint (port 443 allowlist only; cannot read credentials or keys), while audio and artwork stream directly from Apple’s CDN.

**Deploy in 5 steps** (requires Node.js and a Cloudflare account with R2 enabled):

```bash
cd workers/web
npm ci
npx cf auth login                                   # or export CLOUDFLARE_API_TOKEN & CLOUDFLARE_ACCOUNT_ID
npx cf r2 buckets create --name amdl-web-builds     # keep public r2.dev access disabled
cp profiles/self-hosted.json my-instance.json       # edit for custom domain, channels, theme, or defaults
AMDL_WEB_CONFIG=./my-instance.json npm run deploy
PATH="$PWD/node_modules/.bin:$PATH" node publish.mjs --config ./my-instance.json publish-release latest
```

**Key options in `my-instance.json`** (copied from [`workers/web/profiles/self-hosted.json`](workers/web/profiles/self-hosted.json)):

| Key | Default (`self-hosted`) | Personal self-hosting guidance |
| --- | --- | --- |
| `title` / `repoUrl` | `"AMDL Web"` / repo URL | Browser tab/launcher title; set `repoUrl` to `""` to hide the GitHub link. |
| `bucket` | `"amdl-web-builds"` | Private R2 bucket name storing `v1/index.json` and immutable WASM bundles. |
| `origin` & `zone` | `""` & `""` | Leave both empty for `*.workers.dev` (60 s edge HTML cache). Set **both** together (e.g. `https://amdl.example.com` + `example.com`) for a custom domain with 1-year edge cache and automatic purge on publish. |
| `channels` | `["stable"]` | Channels exposed in the launcher and **Settings › Update channel** (`stable`, `rc`, `main`). |
| `defaultTheme` | `"album-glass"` | Initial theme before you pick one (`default`, `apple-music`, `album-glass`, `oled`, `warm-vinyl`). |
| `wisp` | `enabled: true`, `url: "same-origin"` | Keep `allowedOrigins: ["same-origin"]` so other sites cannot use your relay; add a custom host to `allowedHosts` if tunneling a remote wrapper, or set `enabled: false` to disable. |
| `seedConfig` | `null` | Optional portable config export (`{ "schema": 1, "config": { ... } }`) seeded once on fresh browser DB init (`catalog`, `download`, `library_sync`, `apple_library` only; secrets/paths are rejected). |

To upgrade to a new AMDL release later, just re-run the `publish-release latest` command — your browser detects updates automatically in the sidebar without wiping IndexedDB, and no Worker redeploy is needed unless `workers/web` changed. To keep a personal custom-domain instance private, put **Cloudflare Access** in front of it. Full field reference, `seedConfig` examples, env overrides, Cloudflare Workers Builds, and maintenance commands: [workers/web/README.md](workers/web/README.md).

> **Upgrading:** Coming from `1.x`? Back up your SQLite DB and read [docs/upgrading-to-2.0.md](docs/upgrading-to-2.0.md) first.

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
| [workers/web/README.md](workers/web/README.md) | Personal Cloudflare Workers + R2 web self-hosting template, full instance config guide, Wisp allowlists, `seedConfig`, and release publishing |
| [docs/configuration.md](docs/configuration.md) | SQLite runtime config (`amdl.db`), optional `config.yaml` overrides, `AMDL_*` env vars, live vs restart keys |
| [docs/cli.md](docs/cli.md) | `amdl` CLI JSON contracts, exit codes, 20 Hz TUI, and 4-tool progressive-disclosure MCP server |
| [docs/api.md](docs/api.md) | `/api/v1` curl examples, job overrides, error codes, SSE resumption ([OpenAPI](internal/api/openapi.yaml)) |
| [docs/architecture.md](docs/architecture.md) | Process lifecycle, package boundaries, storage, [repository layout](docs/architecture.md#repository-layout), and [reading map](docs/architecture.md#reading-map) |
| [docs/download-pipeline.md](docs/download-pipeline.md) | Track statechart, pure-Go mux & verify, adaptive Range, concurrency pools, lyrics, output paths |
| [docs/automation.md](docs/automation.md) | Job & system hooks (10 built-in presets + exec) and Apple Music library sync |
| [docs/benchmarks.md](docs/benchmarks.md) | Verified performance benchmarks and historical v2.0 / v1.x snapshots |
| [docs/README.md](docs/README.md) | Complete index of all documentation pages |

## Limits

- **Audio only.** Music videos are not supported: under L3 the pipeline can only reach low-resolution video.
- **Single user, no auth.** Every API endpoint is intentionally unauthenticated. Place access control in a reverse proxy or gateway in front of it.
- **Radio has no fixed tracklist.** Curated and personalized stations resolve to whatever rolling tracks Apple offers right now; live broadcasts such as Apple Music 1 record a time-bounded `.m4a` clip controlled by `download.radio_duration_seconds` (default 30 s, 1–3600 s).
- **Undocumented Apple catalog.** `amp-api.music.apple.com` serves Enhanced HLS manifests and motion covers with a scraped web token and may change without notice.

## Contributing

Requires Go (version in [`go.mod`](go.mod)) and Node.js 26 for script tests (`ffmpeg` is only used by optional test-only golden reference checks in `internal/media`). Run `make dev` for a no-login simulate backend on `127.0.0.1:18080`, `make verify-changed` for routine scoped edits (`make verify` for full local verification), and `make check` for the local equivalent of the core CI jobs. Submit pull requests from feature branches with DCO sign-off (`git commit -s`); see [CONTRIBUTING.md](CONTRIBUTING.md).

## Credits & License

[AGPL-3.0](LICENSE).

- Native Apple Music protocol, FairPlay key acquisition, and hardware-accelerated decryption are powered by [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go), whose original implementation comes from [Hiro](https://github.com/SyngUp/Hiro) (named after [Hiro Shinosawa (篠澤広)](https://bangumi.tv/character/153582)).
