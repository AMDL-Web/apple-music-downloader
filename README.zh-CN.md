# AMDL

<p align="center">
  <a href="https://amdl.dev"><img src="https://img.shields.io/badge/website-amdl.dev-111827" alt="官网"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases"><img src="https://img.shields.io/github/v/release/AMDL-Web/apple-music-downloader?label=release" alt="最新版本"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/actions/workflows/ci.yml"><img src="https://github.com/AMDL-Web/apple-music-downloader/actions/workflows/ci.yml/badge.svg" alt="CI"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/pkgs/container/apple-music-downloader"><img src="https://img.shields.io/badge/ghcr.io-amd64%20%2B%20arm64-blue" alt="GHCR 容器镜像"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/AMDL-Web/apple-music-downloader" alt="Go 版本">
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-AGPL--3.0-green" alt="AGPL-3.0"></a>
</p>

<p align="center"><a href="README.md">English</a> · <strong>简体中文</strong></p>

**最快的 Apple Music 下载器——纯 Go 零 CGO 引擎，零 FFmpeg、零 QEMU。**
使用 AMDL 桌面端与内置 `native-lite` 实测（3 轮零本地缓存）：下载一首 Dolby Atmos 单曲仅 **0.94 秒**，无损 ALAC **1.3–2.0 秒**，**245 MiB 的 24-bit/192 kHz Hi-Res 单曲仅 5.34 秒**——下载完成 **2–9 毫秒内** 即生成带 5000px 封面、歌词与完整校验的 `.m4a` 文件。

AMDL 将 Apple Music 上的单曲、专辑、歌单、艺人、电台及 `isrc:` 检索结果直接保存到本地磁盘（最高 24-bit/192 kHz 无损 ALAC 与 Dolby Atmos）。一套纯 Go 引擎同时驱动原生桌面应用、内嵌网页控制台、脚本化 CLI/TUI 以及覆盖 39 项能力的 4 工具渐进式 MCP 服务。

<p align="center">
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/macOS_Apple_Silicon-.dmg-111827?style=for-the-badge&logo=apple&logoColor=white" alt="下载 macOS Apple Silicon (.dmg)"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/macOS_Intel-.dmg-374151?style=for-the-badge&logo=apple&logoColor=white" alt="下载 macOS Intel (.dmg)"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/Windows_x64-setup.exe-0078D4?style=for-the-badge&logo=windows&logoColor=white" alt="下载 Windows x64 (setup.exe)"></a>
</p>
<p align="center">
  <sub>无需 Docker、QEMU 或 FFmpeg · <a href="#linux-install">Linux 终端安装</a> · <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest">所有版本与 SHA256</a> · <a href="#docker-compose">Docker / NAS</a></sub>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-hero-dark.webp">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-hero-light.webp">
    <img src="./docs/assets/desktop-hero-dark.webp" width="100%" alt="AMDL 桌面应用深浅色自适应界面预览：展示 Hi-Res Lossless 与 Dolby Atmos 专辑详情页">
  </picture>
</p>

## 为什么这么快

**核心思路很简单：把除必要网络传输之外的本地开销压到近乎为零，再把其余请求通过并行藏进下载时间里——整首歌下多快，几乎只取决于你的网速。**

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/download-pipeline-speed-zh-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/download-pipeline-speed-zh-light.svg">
    <img src="./docs/assets/download-pipeline-speed-zh-dark.svg" width="100%" alt="AMDL 并行下载流水线实测泳道图：245 MiB Hotel California 5.34 s、Dolby Atmos Blinding Lights 0.94 s，封面、歌词、密钥预取与边下边解全部与 CDN 下载重叠，收尾仅 4–9 ms">
  </picture>
</p>

- **能并行的全藏进下载时间：** 音频开下的同一刻，**FairPlay 密钥、5000px 封面与歌词** 在后台同步拉取，解密与校验也**边下边跑**；同时单次专辑元数据请求即带回曲目流信息，减少多余网络往返，下载结束时额外等待为 `0 ms`。
- **拉流吃满带宽：** ≥16 MiB 曲目自动 **4 路并发 Range 分段** + 慢节点尾部对冲，绕开单流限速与慢边缘卡顿，同时保留可断点续传的加密检查点。
- **本地开销压进毫秒级：** 内置原生 `native-lite`（免 QEMU）；核心的 **FairPlay AES 解密、ALAC 逐包扫描、Atmos CRC-16 校验** 全部手写零 CGO 的 `amd64` / `arm64` Plan 9 汇编（AVX-512 / AVX2 / AES-NI / ARMv8 Crypto & PMULL）；零 FFmpeg 纯 Go 流式封装 + 尾部 `moov` 原地打标不重写整首歌——下载完成 **2–9 ms** 原子落盘（详见 [完整实测数据](docs/benchmarks.md)）。

## 核心亮点（`v2.2`）

- **全规格音频、封面与歌词：** 支持无损 ALAC（最高 24-bit/192 kHz）、Dolby Atmos（`ec3` / `ac3`）与 AAC 兜底，支持最高 5000px 静态与动态封面，以及逐字同步的 `.lrc` / `.ttml` 歌词（含翻译与罗马音）。
- **免 QEMU 内置多账号 wrapper：** 在 macOS `arm64`、Windows `x64` 与 Linux `x64` 上直接原生运行 `native-lite`（无需 QEMU、Docker 或 Linux user namespaces）；其他架构及 NAS 环境支持 QEMU 或 Docker `wrapper-manager v2`。
- **丰富的曲库浏览与队列控制：** 原生 5 栏艺人页视图、`isrc:` 检索与直下（`isrc:<code>` 或 `isrc:<sf>:<code>`）、多账号跨区路由，以及全端一键清空队列与历史记录。
- **全自动资料库同步与钩子：** 支持 Apple Music 资料库自动同步，内置 7 套常用 Webhook 预设（**Plex**、**Jellyfin**、**Emby**、**Navidrome**、**Telegram**、**Bark**、**ntfy**）与自定义命令钩子。

<a id="web-console"></a>

## 一套引擎，四种用法

所有客户端均通过 `/api/v1` REST 与 Server-Sent Events 复用同一套 Go 核心（`internal/`）：

| 形态 | 目录 | 特性 | 文档 |
| --- | --- | --- | --- |
| **桌面应用** | `apps/desktop` | 原生 macOS / Windows / Linux 客户端（英 / 简 / 繁 / 日），支持单机或远程连接、托盘面板与 Ed25519 校验自动更新 | [桌面应用](docs/install.md#the-desktop-app) |
| **网页控制台** | `apps/console` | 内嵌于 `amdl serve` 的免构建 Preact 前端（`/console/`，预压缩 gzip 仅 `419 KiB`），自适应桌面与移动端 | [部署指南](docs/deployment.md) |
| **CLI 与 TUI** | `apps/amdl` | 面向脚本的 JSON 优先命令行（`amdl cli search "<任务>"`）、20 Hz 交互式终端界面（`amdl`）与开机后台服务（`amdl service install`） | [CLI 与 TUI](docs/cli.md) |
| **REST / SSE API 与 MCP** | `internal/api` | 版本化 `/api/v1` REST + SSE（[OpenAPI](internal/api/openapi.yaml)），以及暴露 **4 个渐进式 MCP 工具**覆盖 39 项能力的 `amdl mcp` | [API](docs/api.md) · [MCP](docs/cli.md#mcp-server) |

## 快速开始

需要有效的 Apple Music 订阅。按你的使用环境选择其一：

### 1. 桌面应用（推荐 macOS / Windows 用户）

点击顶部对应平台徽章前往 [GitHub Releases](https://github.com/AMDL-Web/apple-music-downloader/releases/latest) 下载安装包（macOS `.dmg` / Windows `setup.exe`）。首次启动引导会自动安装原生 `native-lite` wrapper 并引导登录 Apple Music——无需 Docker、QEMU 或 `ffmpeg`。详见 [docs/install.md](docs/install.md#the-desktop-app)。

<a id="linux-install"></a>

### 2. Linux（推荐终端安装）

单文件 CLI、内嵌网页控制台与开机后台服务（自动校验 `SHA256SUMS`）：

```bash
curl -fsSL https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/main/deploy/install/install.sh | sh
amdl wrapper install
amdl service install
```

如需在 Linux 上使用图形界面桌面端，从 [GitHub Releases](https://github.com/AMDL-Web/apple-music-downloader/releases/latest) 下载 `.deb`（Debian / Ubuntu）并在终端安装：

```bash
sudo apt install ./amdl-desktop_<version>_amd64.deb
```

其他发行版可直接下载 `amdl-desktop-<version>-linux-amd64.tar.gz` 解压运行 `amdl-desktop`（需 GTK 3，支持应用内自动增量更新）。PowerShell、Homebrew、Scoop 安装、免 wrapper 模拟模式（`make dev`）及从源码运行（`go run ./apps/amdl serve`）见 [docs/install.md](docs/install.md)。

<a id="docker-compose"></a>

### 3. Docker Compose（NAS / 服务器）

将 [`deploy/docker-compose.yml`](deploy/docker-compose.yml) 复制到空目录，取消注释 `wrapper-manager` 服务与文件末尾的 `volumes:` 块，随后启动：

```bash
docker compose up -d
```

打开 `http://localhost:18080/`，进入 **Settings › Account**，将 **Session service** 设为 `http://wrapper-manager:8080`，保存后按提示重启并登录 Apple ID。成品文件保存在 `./data/downloads`。完整 Docker、`PUID`/`PGID`、反向代理及裸 `wrapper-lite` 部署说明见 [docs/deployment.md](docs/deployment.md)。

> **升级提示：** 从 `1.x` 升级前请先备份 SQLite 数据库并阅读 [docs/upgrading-to-2.0.md](docs/upgrading-to-2.0.md)。已有 QEMU wrapper 的用户可执行 `amdl wrapper switch --native` 无痛切换至原生运行时（保留已登录账号）。

## 架构与 `v2.2` 实测性能

<p align="center">
  <img src="./docs/assets/architecture.svg" width="100%" alt="AMDL v2.2 纯 Go 架构图：四种客户端经 /api/v1 REST 与 SSE 访问零 FFmpeg 单体 Go 引擎，后端由 SQLite Schema v10、4 路自适应 Range 传输、进程内 FairPlay 解密、纯 Go 渐进式 M4A 封装校验与内置 native-lite wrapper 组成">
</p>

AMDL 本身不保存 Apple 密码与密钥：wrapper 仅提供白盒密钥模板（`/key`）与 Hi-Res 设备清单（`/m3u8`），`internal/fairplay` 在进程内完成解密并直接流式写入纯 Go 渐进式 M4A 封装器，整首曲目的明文从不落盘。完整单曲状态图、并发池与编码回退链见 [docs/architecture.md](docs/architecture.md) 与 [docs/download-pipeline.md](docs/download-pipeline.md)。

实测性能摘要（完整测试环境、硬件口径与历史基线见 [docs/benchmarks.md](docs/benchmarks.md)）：

| 维度 | 实测表现 |
| --- | --- |
| **端到端实机下载（Desktop + `native-lite`）** | Dolby Atmos `22.4 MiB` **0.94 s**；无损 ALAC **1.3–2.0 s**；24/96 Hi-Res `99.7 MiB` 中位数 **2.80 s**；24/192 Hi-Res `245 MiB` **5.34 s**（`56.5 MiB/s`）；下载结束收尾 **2–9 ms** |
| **纯 Go 封装与零 CGO 汇编加速** | 硬件 AES 解密 **12–46 GB/s**（`0 allocs/op`）；ALAC Rice 汇编扫描 **1.1 GB/s**；Atmos CRC-16 汇编校验最高 **76 GB/s**；纯 Go M4A 封装较 FFmpeg **快 8.6×**、堆内存 **-74.7%**，尾部 `moov` 快写 **27.2×** |
| **三系统 60 分钟实号长稳压测** | Apple Silicon P50 内存 `222.1 → 50.0 MB`（**-77.5%**）、CPU **降 24.5×**、冷启动 **快 5.0×**；Win11 CPU `265.3 → 29.0 s`（**降 9.16×**）、冷启动 **快 2.36×** |
| **SQLite Schema v10（13.3 万行库）** | `43.1 ms` 原子迁移；`canonical_key` `58.00 → 0.68 ms`（**85.3×**），`ListJobs` 前 50 条 `479 → 17.5 µs`（**27.4×**），`MilestonesAfter(95k)` **5.7×**，单曲 WAL 提交 **-50%** |
| **客户端与 I/O 优化** | 网页控制台预压缩 gzip `1,254 → 419 KiB`（**-66.6%**），桌面端隐藏至托盘最高释放 **384 MiB** 且列表虚拟化 `<= 3 allocs/row`，`ext4` 迁移磁盘读 **降 >15×**，TUI ANSI 输出 **-4.7% 至 -18.5%** |

## 目录结构与自动化

单曲、专辑与艺人共用 `download.downloads_dir`（Docker 默认 `./data/downloads`）下的去重资料库，支持多碟子目录（`download.disc_folder_format`）、多艺人分隔符（`download.artist_separator`）、独立封面以及 `.lrc` / `.ttml` 歌词附属文件：

```text
downloads/
├── library/{PrimaryAlbumArtist}/{AlbumName}/
│   ├── cover.jpg
│   └── 01. {SongName}.m4a        # 可选 .lrc / .ttml 歌词及 CD1/ 多碟子目录
├── playlists/{PlaylistName}/
└── stations/{StationName}/
```

路径模板与运行时配置详见 [`configs/config.example.yaml`](configs/config.example.yaml)（[docs/configuration.md](docs/configuration.md) · [docs/download-pipeline.md#output-paths](docs/download-pipeline.md#output-paths)）。作业事件钩子与 7 套内置预设见 [`configs/hooks.example.yaml`](configs/hooks.example.yaml)，配合**资料库同步**可自动下载新加入 Apple Music 资料库的专辑（[docs/automation.md](docs/automation.md)）。

## 文档（英文）

| 文档 | 内容 |
| --- | --- |
| [docs/install.md](docs/install.md) | 桌面应用、二进制安装脚本、Homebrew / Scoop、内置 wrapper 与后台服务 |
| [docs/deployment.md](docs/deployment.md) | Docker Compose、All-in-One 镜像、Cloudflare WARP 元数据代理（`catalog.proxy`）、`wrapper-manager v2`、目录挂载、`PUID`/`PGID` 与反向代理 |
| [docs/configuration.md](docs/configuration.md) | `configs/config.yaml` 全配置项、热更新 / 重启生效 / 仅文件项与重载机制 |
| [docs/cli.md](docs/cli.md) | `amdl` 命令行 JSON 契约、退出码、20 Hz TUI 与 4 工具渐进式 MCP 服务 |
| [docs/api.md](docs/api.md) | `/api/v1` curl 示例、作业覆盖参数、错误码与 SSE 断线续传（[OpenAPI](internal/api/openapi.yaml)） |
| [docs/architecture.md](docs/architecture.md) | 进程生命周期、包边界、存储、[仓库结构](docs/architecture.md#repository-layout)与[阅读地图](docs/architecture.md#reading-map) |
| [docs/download-pipeline.md](docs/download-pipeline.md) | 单曲状态图、纯 Go 封装与校验、并发 Range、并发池、歌词与输出路径 |
| [docs/automation.md](docs/automation.md) | 作业钩子（7 套内置预设 + 命令执行）与 Apple Music 资料库同步 |
| [docs/benchmarks.md](docs/benchmarks.md) | 实测性能基准与 v2.0 / v1.x 历史基线记录 |
| [docs/README.md](docs/README.md) | `docs/` 全量文档索引 |

## 已知限制

- **仅支持音频。** 不支持音乐视频：在 L3 级别下流水线只能获取低分辨率视频。
- **单用户、无鉴权。** 所有 API 端点均为有意设计的开放接口，请在反向代理或网关层自行配置访问控制。
- **电台为滚动列表。** 电台解析返回的是 Apple 当前提供的曲目而非固定曲目表；Apple Music 1 等直播电台会明确报错。
- **曲库接口无公开文档。** `amp-api.music.apple.com` 使用抓取的网页令牌提供 Enhanced HLS 清单与动态封面，可能随时变动。

## 参与贡献

开发需准备 Go（版本见 [`go.mod`](go.mod)）与用于脚本测试的 Node.js 26（`ffmpeg` 仅在运行 `internal/media` 可选外部黄金对照测试时需要）。使用 `make dev` 可免 wrapper 在 `127.0.0.1:18080` 启动模拟后端，提交前运行 `make verify`，完整 CI 门禁见 `make check`。请从功能分支发起 PR 并附带 DCO 签名（`git commit -s`），详见 [CONTRIBUTING.md](CONTRIBUTING.md)。

## 许可证

[AGPL-3.0](LICENSE)。`internal/fairplay` 为 [Temari](https://github.com/WorldObservationLog/Temari)（MIT 许可）的纯 Go 翻译，许可声明见 [`internal/fairplay/doc.go`](internal/fairplay/doc.go)。
