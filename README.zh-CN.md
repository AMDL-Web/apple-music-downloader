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

AMDL 将 Apple Music 上的单曲、专辑、歌单、艺人、电台及 `isrc:` 检索结果直接下载到你的本地磁盘，生成标签完整的 `.m4a` 文件——支持无损 ALAC、最高 24-bit/192 kHz Hi-Res、杜比全景声（Dolby Atmos）、最高 5000px 封面与逐字同步歌词。一套零外部 `ffmpeg` 依赖的纯 Go 引擎，同时驱动原生桌面应用、内嵌网页控制台、脚本化 CLI/TUI 以及 39 工具 MCP 服务。

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-hero-dark.webp">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-hero-light.webp">
    <img src="./docs/assets/desktop-hero-dark.webp" width="100%" alt="AMDL 桌面应用深浅色自适应界面预览：展示 Hi-Res Lossless 与 Dolby Atmos 专辑详情页">
  </picture>
</p>

## 核心亮点（`v2.2`）

- **全规格音频、封面与歌词：** 支持无损 ALAC（最高 24-bit/192 kHz）、Dolby Atmos（`ec3` / `ac3`）与 AAC 兜底，支持最高 5000px 静态与动态封面，以及逐字同步的 `.lrc` / `.ttml` 歌词（含翻译与罗马音）。
- **100% 纯 Go、零 FFmpeg 媒体引擎：** 纯 Go 流式渐进式 M4A 封装器、流内逐包校验（ALAC Rice 熵编码与终止符修复、Atmos CRC-16、AAC 帧头）以及尾部 `moov` 快速打标签，完全不依赖外部 `ffmpeg`（`ffmpeg` 仅在启用 `integrity_mode: full` 时可选使用）。
- **免 QEMU 内置多账号 wrapper：** 在 macOS `arm64`、Windows `x64` 与 Linux `x64` 上直接原生运行 `native-lite`（无需 QEMU、Docker 或 Linux user namespaces）；其他架构及 NAS 环境支持 QEMU 或 Docker `wrapper-manager v2`。
- **自适应并发 Range 与尾部对冲下载：** 4 路自适应并发 Range 下载配合无损尾部对冲（tail hedging），消除 60–90 秒慢边缘节点卡顿，同时保持逐比特一致的 PCM 校验与可断点续传的加密检查点。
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
| **REST / SSE API 与 MCP** | `internal/api` | 版本化 `/api/v1` REST + SSE（[OpenAPI](internal/api/openapi.yaml)），以及为 AI Agent 提供 **39 个 MCP 工具**的 `amdl mcp` | [API](docs/api.md) · [MCP](docs/cli.md#mcp-server) |

## 快速开始

需要有效的 Apple Music 订阅。按你的使用环境选择其一：

### 1. 桌面应用（推荐 macOS / Windows / Linux 用户）

前往 [GitHub Releases](https://github.com/AMDL-Web/apple-music-downloader/releases) 下载对应平台安装包。首次启动引导会自动安装原生 `native-lite` wrapper 并引导登录 Apple Music——无需 Docker、QEMU 或 `ffmpeg`。详见 [docs/install.md](docs/install.md#the-desktop-app)。

### 2. Docker Compose（NAS / 服务器）

将 [`deploy/docker-compose.yml`](deploy/docker-compose.yml) 复制到空目录，取消注释 `wrapper-manager` 服务与文件末尾的 `volumes:` 块，随后启动：

```bash
docker compose up -d
```

打开 `http://localhost:18080/`，进入 **Settings › Account**，将 **Session service** 设为 `http://wrapper-manager:8080`，保存后按提示重启并登录 Apple ID。成品文件保存在 `./data/downloads`。完整 Docker、`PUID`/`PGID`、反向代理及裸 `wrapper-lite` 部署说明见 [docs/deployment.md](docs/deployment.md)。

### 3. 单文件二进制 CLI 与后台服务

```bash
curl -fsSL https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/main/deploy/install/install.sh | sh
amdl wrapper install
amdl service install
```

PowerShell、Homebrew、Scoop 安装及免 wrapper 模拟模式（`make dev`）见 [docs/install.md](docs/install.md)。从源码运行（Go 版本见 [`go.mod`](go.mod)）：`go run ./apps/amdl serve`。

> **升级提示：** 从 `1.x` 升级前请先备份 SQLite 数据库并阅读 [docs/upgrading-to-2.0.md](docs/upgrading-to-2.0.md)。已有 QEMU wrapper 的用户可执行 `amdl wrapper switch --native` 无痛切换至原生运行时（保留已登录账号）。

## 架构与 `v2.2` 实测性能

<p align="center">
  <img src="./docs/assets/architecture.svg" width="100%" alt="AMDL v2.2 纯 Go 架构图：四种客户端经 /api/v1 REST 与 SSE 访问零 FFmpeg 单体 Go 引擎，后端由 SQLite Schema v10、4 路自适应 Range 传输、进程内 FairPlay 解密、纯 Go 渐进式 M4A 封装校验与内置 native-lite wrapper 组成">
</p>

AMDL 本身不保存 Apple 密码与密钥：wrapper 仅提供白盒密钥模板（`/key`）与 Hi-Res 设备清单（`/m3u8`），`internal/fairplay` 在进程内完成解密并直接流式写入纯 Go 渐进式 M4A 封装器，整首曲目的明文从不落盘。完整单曲状态图、并发池与编码回退链见 [docs/architecture.md](docs/architecture.md) 与 [docs/download-pipeline.md](docs/download-pipeline.md)。

`v2.2.0` 实测数据摘要（完整测试环境、硬件口径与历史基线见 [docs/benchmarks.md](docs/benchmarks.md)）：

| 维度 | `v2.2.0` 实测表现 |
| --- | --- |
| **纯 Go M4A 封装与流内校验** | `24.09 ms → 2.81 ms`（Ryzen 9 9900X 上较 FFmpeg **快 8.6×**），堆内存 **-74.7%**（`1,370 → 347 KB`），`0` 外部进程、`0` 次 `mdat` 回读，保留 **27.2×** 尾部 `moov` 快速打标签 |
| **Hi-Res 24/96 CDN 并发 Range + 对冲** | `164 MiB` 单曲 `35.6 s → 10.5 s`（**3.38×**），`145 MiB` 单曲 **2.78×**，`311 MiB` 专辑 **2.63×**，`853 MiB` EP **1.58×**；14 首曲目 100% PCM SHA-256 逐比特一致，消除 60–90 秒卡顿 |
| **三系统 60 分钟实号长稳压测** | Apple Silicon P50 内存 `222.1 → 50.0 MB`（**-77.5%**）、CPU **降 24.5×**、冷启动 **快 5.0×**；Win11 CPU `265.3 → 29.0 s`（**降 9.16×**）、冷启动 **快 2.36×**；硬件 AES 解密 **12–46 GB/s**（`0 allocs/op`） |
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
| [docs/cli.md](docs/cli.md) | `amdl` 命令行 JSON 契约、退出码、20 Hz TUI 与 39 工具 MCP 服务 |
| [docs/api.md](docs/api.md) | `/api/v1` curl 示例、作业覆盖参数、错误码与 SSE 断线续传（[OpenAPI](internal/api/openapi.yaml)） |
| [docs/architecture.md](docs/architecture.md) | 进程生命周期、包边界、存储、[仓库结构](docs/architecture.md#repository-layout)与[阅读地图](docs/architecture.md#reading-map) |
| [docs/download-pipeline.md](docs/download-pipeline.md) | 单曲状态图、纯 Go 封装与校验、并发 Range、并发池、歌词与输出路径 |
| [docs/automation.md](docs/automation.md) | 作业钩子（7 套内置预设 + 命令执行）与 Apple Music 资料库同步 |
| [docs/benchmarks.md](docs/benchmarks.md) | `v2.2.0` 实测性能基准与 v2.0 / v1.x 历史基线记录 |
| [docs/README.md](docs/README.md) | `docs/` 全量文档索引 |

## 已知限制

- **仅支持音频。** 不支持音乐视频：在 L3 级别下流水线只能获取低分辨率视频。
- **单用户、无鉴权。** 所有 API 端点均为有意设计的开放接口，请在反向代理或网关层自行配置访问控制。
- **电台为滚动列表。** 电台解析返回的是 Apple 当前提供的曲目而非固定曲目表；Apple Music 1 等直播电台会明确报错。
- **曲库接口无公开文档。** `amp-api.music.apple.com` 使用抓取的网页令牌提供 Enhanced HLS 清单与动态封面，可能随时变动。

## 参与贡献

开发需准备 Go（版本见 [`go.mod`](go.mod)）与用于脚本测试的 Node.js 26（`ffmpeg` 仅在运行可选完整解码测试时需要）。使用 `make dev` 可免 wrapper 在 `127.0.0.1:18080` 启动模拟后端，提交前运行 `make verify`，完整 CI 门禁见 `make check`。请从功能分支发起 PR 并附带 DCO 签名（`git commit -s`），详见 [CONTRIBUTING.md](CONTRIBUTING.md)。

## 许可证

[AGPL-3.0](LICENSE)。`internal/fairplay` 为 [Temari](https://github.com/WorldObservationLog/Temari)（MIT 许可）的纯 Go 翻译，许可声明见 [`internal/fairplay/doc.go`](internal/fairplay/doc.go)。
