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

**最快的 Apple Music 下载器——纯 Go 零 CGO 引擎，零 FFmpeg、零外置 wrapper。**

实测下载一首 Dolby Atmos 单曲仅 **0.99 秒**，无损 ALAC **仅 1.3 秒**，**24-bit/192 kHz Hi-Res 单曲仅 4.49 秒**。

将单曲、专辑、歌单、艺人、电台及 `isrc:` 检索结果直接保存到本地磁盘（最高 24-bit/192 kHz 无损 ALAC、可选纯 Go 无损转 FLAC 与 Dolby Atmos）。一套纯 Go 引擎同时驱动原生桌面应用、内嵌网页控制台、脚本化 CLI/TUI 以及覆盖 71 项能力的 4 工具渐进式 MCP 服务。

<p align="center">
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/macOS_Apple_Silicon-.dmg-111827?style=for-the-badge&logo=apple&logoColor=white" alt="下载 macOS Apple Silicon (.dmg)"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/Windows_x64-setup.exe-0078D4?style=for-the-badge&logo=windows&logoColor=white" alt="下载 Windows x64 (setup.exe)"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/badge/Windows_x64_Portable-.tar.gz-0369A1?style=for-the-badge&logo=windows&logoColor=white" alt="下载 Windows x64 便携版 (.tar.gz)"></a>
</p>
<p align="center">
  <sub>无需 Docker、QEMU 或 FFmpeg · <a href="#linux-install">Linux 终端安装</a> · <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest">所有版本与 SHA256</a> · <a href="#docker-compose">Docker / NAS</a> · <a href="#cloudflare-web">Cloudflare 个人网页自托管</a></sub>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-hero-dark.webp">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-hero-light.webp">
    <img src="./docs/assets/desktop-hero-dark.webp" width="100%" alt="AMDL 桌面应用深浅色自适应界面预览：展示 5 秒完成 1.1 GB 40 首 24-bit/48 kHz ALAC 原声带实测下载结果、左下角迷你播放器、逐曲状态与双账号负载均衡活动日志">
  </picture>
  <br>
  <sub>测试环境：2 Gbps 带宽，双账号跨区负载均衡（JP 22 · CN 20 次请求，总耗时 4.68 秒），左下角展示迷你播放条。</sub>
</p>

<p align="center">
  <!-- 重截规格：1920×1200，YOASOBI《アイドル》13.80 秒，「天才的なアイドル」高亮、「様」未亮，隐藏三个角的悬浮控件。 -->
  <img src="./docs/assets/desktop-player.webp" width="100%" alt="AMDL 桌面端以 24-bit/96 kHz ALAC 播放 YOASOBI 的《アイドル》，封面右侧显示逐字同步歌词">
  <br>
  <sub>内置无损播放器，支持逐字同步歌词和随封面变色的流光背景。</sub>
</p>

## 为什么这么快

**核心思路是把除必要网络传输之外的本地开销压到近乎为零，再把其余请求通过并行藏进下载时间里，所以总的下载速度几乎只取决于你的网速。**

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/download-pipeline-speed-zh-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/download-pipeline-speed-zh-light.svg">
    <img src="./docs/assets/download-pipeline-speed-zh-dark.svg" width="100%" alt="AMDL 并行下载流水线实测泳道图：245.1 MiB Hotel California 4.49 s、Dolby Atmos Blinding Lights 0.99 s（3 轮干净实测中位值），任务 T=0ms 封面抢跑预热命中头部预留槽，歌词、密钥预取与边下边解全部与 CDN 下载重叠，faststart 零拷贝打标与落盘收尾仅 3.5–5.5 ms">
  </picture>
</p>

- **能并行的全藏进下载时间：** 任务拿到元数据的 `T = 0 ms` 即异步**抢跑预热 5000px 封面**入缓存，首曲开写 `.m4a` 前即命中封面体积；同时 **FairPlay 密钥与歌词** 在后台并行拉取，解密与校验也**边下边跑**，下载结束时额外等待为 `0 ms`。
- **拉流吃满带宽：** ≥16 MiB 曲目自动 **4 路并发 Range 分段** + 慢节点尾部对冲，绕开单流限速与慢边缘卡顿，同时保留可断点续传的加密检查点。
- **本地开销压进毫秒级，默认输出 faststart M4A：** 内置纯 Go 进程内引擎 [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go)（无需外部 wrapper 或 QEMU）；核心的 **FairPlay AES 解密、ALAC 逐包扫描、Atmos CRC-16 校验** 全部手写零 CGO 的 `amd64` / `arm64` Plan 9 汇编（AVX-512 / AVX2 / AES-NI / ARMv8 Crypto & PMULL）。纯 Go 流式封装时在文件头预留空间，标签放得下就能在 **faststart 布局（`ftyp → moov → mdat`）原地打标**，无需重写音频数据。剩余空间紧邻 `ilst`，方便兼容的外部标签工具复用。详见[历次实测数据](docs/benchmarks.md)。

## 其它亮点

- **全规格音频、内置 FLAC、封面与歌词：** 支持无损 ALAC（最高 24-bit/192 kHz）、零 `ffmpeg` 的内置纯 Go 无损 ALAC → FLAC 转换（`download.lossless_format: "flac"` 与按需存量曲库迁移向导）、Dolby Atmos（`ec3` / `ac3`）、Classic AAC（`aac-classic`）与 AAC 兜底，支持最高 5000px 静态与动态封面，以及逐字同步的 `.lrc` / `.ttml` 歌词（含翻译与罗马音）。
- **内置无损播放器、AI 辅助处理规则引擎与自定义主题：** 桌面端的本机模式、远程模式和按需安装的 `/wasm/` 控制台共用同一套 Go 播放引擎，在线播放时直连 Apple CDN；内置可视/JSON 双模处理规则引擎、预设、真实曲库预览、多语言 AI 起草/修错提示词、CLI/HTTP/MCP 保存前校验与规则包导入导出；支持自定义主题、16-bit 封面氛围模糊壁纸及桌面端一键安装 `amdl` CLI。
- **纯 Go 进程内多账号引擎：** 基于 [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) 在 macOS、Windows 与 Linux（`amd64` / `arm64`）全平台原生运行，直接用 Apple ID + 双重认证登录，无需外部 wrapper 进程、QEMU、Docker 或 Linux user namespaces。
- **全自动资料库同步、钩子与诊断导出：** 支持 Apple Music 资料库自动同步、10 套常用 Webhook 预设（**Plex**、**Jellyfin**、**Emby**、**Navidrome**、**ntfy**、**Bark**、**Telegram**、**Discord**、**Slack**、**Gotify**，含防抖与系统告警）及自定义命令钩子，以及常驻飞行记录仪与一键脱敏诊断 ZIP 包导出。

<a id="web-console"></a>

## 一套引擎，四种用法

所有客户端均通过 `/api/v1` REST 与 Server-Sent Events 复用同一套 Go 核心（`internal/`）：

| 形态 | 目录 | 特性 | 文档 |
| --- | --- | --- | --- |
| **桌面应用** | `apps/desktop` | 原生 macOS / Windows / Linux 客户端（英 / 简 / 繁 / 日），macOS 已获 Apple Developer ID 签名与公证，内置无损播放器，支持自定义主题与壁纸、一键安装 CLI、单机或远程连接、托盘面板与 Ed25519 校验自动更新 | [桌面应用](docs/install.md#the-desktop-app) |
| **网页控制台与独立网页版** | `apps/console`、`workers/web` | 内嵌于 `amdl serve` 的免构建 Preact 前端（`/console/`，预压缩 gzip 仅 `476 KiB`）、按需安装的桌面级 Beta WASM 控制台（`/wasm/`，含纯 Go 播放器），以及可部署到个人 Cloudflare Workers + R2 的无服务器独立网页自托管模板 | [部署指南](docs/deployment.md) · [Cloudflare 网页自托管](#cloudflare-web) |
| **CLI 与 TUI** | `apps/amdl` | 面向脚本的 JSON 优先命令行（`amdl cli search "<任务>"`）、20 Hz 交互式终端界面（`amdl`）与开机后台服务（`amdl service install`） | [CLI 与 TUI](docs/cli.md) |
| **REST / SSE API 与 MCP** | `internal/api` | 版本化 `/api/v1` REST + SSE（[OpenAPI](internal/api/openapi.yaml)），以及暴露 **4 个渐进式 MCP 工具**覆盖 71 项能力的 `amdl mcp` | [API](docs/api.md) · [MCP](docs/cli.md#mcp-server) |

## 快速开始

需要有效的 Apple Music 订阅。按你的使用环境选择其一：

### 1. 桌面应用（推荐 macOS / Windows 用户）

本机与远程模式均可直接使用[内置播放器](docs/install.md#built-in-playback)。点击歌曲封面即可播放，也可以在专辑页选择「播放全部」。本机模式支持离线播放已下载的 ALAC、FLAC 与 AAC 曲目，在线播放需要 Apple Music 订阅。

点击顶部对应平台徽章前往 [GitHub Releases](https://github.com/AMDL-Web/apple-music-downloader/releases/latest) 下载安装包（macOS `.dmg` / Windows `setup.exe` / Windows 便携版 `.tar.gz`）。macOS 安装包（Apple Silicon / Intel）已使用 Apple Developer ID 签名并经 Apple 公证，开箱即可直接打开并支持 Ed25519 校验的应用内自动更新（Windows 安装包暂未代码签名，若触发 SmartScreen 提示请选择「更多信息 › 仍要运行」）。首次启动即可直接在应用内登录 Apple Music 账号——无需外部 wrapper、Docker、QEMU 或 `ffmpeg`。详见 [docs/install.md](docs/install.md#the-desktop-app)。

<a id="linux-install"></a>

### 2. Linux（推荐终端安装）

单文件 CLI、内嵌网页控制台与开机后台服务（自动校验 `SHA256SUMS`）：

```bash
curl -fsSL https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/main/deploy/install/install.sh | sh
amdl service install
amdl wrapper login
```

如需在 Linux 上使用图形界面桌面端，从 [GitHub Releases](https://github.com/AMDL-Web/apple-music-downloader/releases/latest) 下载 `.deb`（Debian / Ubuntu）并在终端安装：

```bash
sudo apt install ./amdl-desktop_<version>_amd64.deb
```

其他发行版可直接下载 `amdl-desktop-<version>-linux-<arch>.tar.gz`（支持 `amd64` / `arm64`）解压运行 `amdl-desktop`（需 GTK 4.14 及以上，支持应用内自动增量更新）。PowerShell、Homebrew、Scoop 安装、免登录模拟模式（`make dev`）及从源码运行（`go run ./apps/amdl serve`）见 [docs/install.md](docs/install.md)。

<a id="docker-compose"></a>

### 3. Docker Compose（NAS / 服务器）

将 [`deploy/docker-compose.yml`](deploy/docker-compose.yml) 复制到空目录，先创建 `./data/downloads`（避免 Docker 自动以 `root:root` 创建导致无写权限），再启动容器：

```bash
mkdir -p data/downloads
docker compose up -d
```

打开 `http://localhost:18080/`，进入 **Settings › Account** 直接登录 Apple ID 即可（也可在控制台顶部横幅或设置中按需启用 `/wasm/` Beta 桌面控制台）。成品文件保存在 `./data/downloads`。完整 Docker、`PUID`/`PGID`、预览版镜像 tag、`/wasm/`、反向代理及 Cloudflare WARP 部署说明见 [docs/deployment.md](docs/deployment.md)。

<a id="cloudflare-web"></a>

### 4. Cloudflare Workers + R2（个人自托管网页版）

面向**个人自用**的无服务器部署模板：只需在自己的 Cloudflare 账号下创建 **1 个 Worker + 1 个私有 R2 存储桶**（无需 VPS/NAS、无需 Durable Objects，也无需本地 Go 环境），即可把完整的 AMDL 桌面端界面与纯 Go 后端以 WebAssembly 形态运行在浏览器中：

- **业务与隐私留在本地浏览器：** Apple ID 会话、FairPlay 密钥、设置与任务记录仅保存在浏览器 IndexedDB（不上传到 Cloudflare）；成品音轨支持直接写入授权的本地文件夹（Chromium File System Access API）或按任务导出 ZIP。
- **零知识内嵌同源中继：** Apple 控制面请求通过 Worker 内嵌的无状态同源 `/wisp/` 中继转发端到端 TLS 密文（仅放行 443 端口白名单域名，无法读取账号密码与密钥）；音频与封面仍由浏览器直连 Apple CDN 拉取。

**5 步完成部署**（需 Node.js 与已开通 R2 的 Cloudflare 账号）：

```bash
cd workers/web
npm ci
npx cf auth login                                   # 或设置 CLOUDFLARE_API_TOKEN 与 CLOUDFLARE_ACCOUNT_ID
npx cf r2 buckets create --name amdl-web-builds     # 保持关闭 r2.dev 公开访问
cp profiles/self-hosted.json my-instance.json       # 按需修改自定义域名、更新通道、主题或默认偏好
AMDL_WEB_CONFIG=./my-instance.json npm run deploy
PATH="$PWD/node_modules/.bin:$PATH" node publish.mjs --config ./my-instance.json publish-release latest
```

**个人部署常用配置项（`my-instance.json`，模板见 [`workers/web/profiles/self-hosted.json`](workers/web/profiles/self-hosted.json)）：**

| 配置项 | 默认值（`self-hosted`） | 个人自托管配置说明 |
| --- | --- | --- |
| `title` / `repoUrl` | `"AMDL Web"` / 仓库地址 | 页面标题与入口页名称；将 `repoUrl` 设为空字符串 `""` 可隐藏 GitHub 链接。 |
| `bucket` | `"amdl-web-builds"` | 存放 `v1/index.json` 与不可变 WASM 构建包的私有 R2 桶名。 |
| `origin` 与 `zone` | `""` 与 `""` | 同时留空则使用 `*.workers.dev`（首页边缘缓存 60 秒）；同时填写（如 `https://amdl.example.com` + `example.com`）则绑定自定义域名，开启 1 年边缘缓存并在发布时自动清理缓存。 |
| `channels` | `["stable"]` | 启动页与应用内 **设置 › 更新通道** 可选通道（支持 `stable`、`rc`、`main`）。 |
| `defaultTheme` | `"album-glass"` | 首次打开时的默认内置主题（`default`、`apple-music`、`album-glass`、`oled`、`warm-vinyl`），不覆盖用户手动选择。 |
| `wisp` | `enabled: true`、`url: "same-origin"` | 建议保持 `allowedOrigins: ["same-origin"]` 防止他人盗用中继；若需经同源中继转发自建远程 Wrapper，可把对应域名加入 `allowedHosts`，或设 `enabled: false` 关闭内置中继。 |
| `seedConfig` | `null` | 可选便携配置（`{ "schema": 1, "config": { ... } }`），仅在浏览器全新初始化数据库时写入一次默认偏好（仅允许 `catalog`、`download`、`library_sync`、`apple_library`，自动拒绝密钥与本机路径）。 |

后续 AMDL 发新版时，只需重新执行最后一条 `publish-release latest` 命令即可完成升级（除非 `workers/web` 模板本身有更新，否则无需重新部署 Worker）；浏览器会在侧栏自动提示更新且保留全部本地账号与设置。如需只允许自己访问，可在自定义域名外层套一层 **Cloudflare Access**。完整字段字典、`seedConfig` 示例、环境变量覆写、Workers Builds 接入与维护命令见 [workers/web/README.md](workers/web/README.md)。

> **升级提示：** 从 `1.x` 升级前请先备份 SQLite 数据库并阅读 [docs/upgrading-to-2.0.md](docs/upgrading-to-2.0.md)。

## 架构与实测性能

<p align="center">
  <img src="./docs/assets/architecture.svg" width="100%" alt="AMDL 纯 Go 架构图：四种客户端经 /api/v1 REST 与 SSE 访问零 FFmpeg、零外部 wrapper 单体 Go 引擎，后端由 SQLite Schema v15、4 路自适应 Range 传输、amcore-hiro-go 进程内设备注册与 FairPlay 解密及纯 Go 渐进式 M4A 封装校验组成">
</p>

AMDL 通过 [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) 在进程内原生完成 Apple Music 设备注册、FairPlay 密钥获取与硬件加速 AES-128-CBC 解密，并直接流式写入纯 Go 渐进式 M4A 封装器，整首曲目的明文从不落盘。完整单曲状态图、并发池与编码回退链见 [docs/architecture.md](docs/architecture.md) 与 [docs/download-pipeline.md](docs/download-pipeline.md)。

实测性能摘要（完整测试环境、硬件口径与历史基线见 [docs/benchmarks.md](docs/benchmarks.md)）：

| 维度 | 实测表现 |
| --- | --- |
| **纯 Go 进程内端到端下载** | 4 张完整专辑（`74 首 / 3.94 GiB`）**77.39 s**（吃满 `55 MB/s` 理论线速 99.4%，较 G0 **快 4.97×**）、本地峰值 RSS **308 MiB**；5 首单曲标定 **13.11 s**；下载结束收尾 **2–9 ms** |
| **纯 Go 封装与零 CGO 汇编加速** | 硬件 AES 解密 **12–46 GB/s**（`0 allocs/op`）；ALAC Rice 汇编扫描 **1.1 GB/s**；Atmos CRC-16 汇编校验最高 **76 GB/s**；纯 Go M4A 封装较 FFmpeg **快 8.6×**、堆内存 **-74.7%**，faststart 头置 `moov` 原地打标 **27.1×** |
| **单进程运行时对比历史 wrapper** | **0 外部进程**（`CGO_ENABLED=0` 静态二进制）；冷启动 P50 **49.7 ms**（较 `v1` 容器 **快 98×**、较 QEMU **快 188×**、较 `native-lite` **快 62×**）；空转 RSS **34.7–47.1 MiB**（较 QEMU **-81%**）；30 秒空转 CPU **0.03 s**（较 QEMU **省 33×**） |
| **SQLite Schema v10（13.3 万行库）** | `43.1 ms` 原子迁移；`canonical_key` `58.00 → 0.68 ms`（**85.3×**），`ListJobs` 前 50 条 `479 → 17.5 µs`（**27.4×**），`MilestonesAfter(95k)` **5.7×**，单曲 WAL 提交 **-50%** |
| **客户端与 I/O 优化** | 网页控制台预压缩 gzip `1,254 → 419 KiB`（**-66.6%**），桌面端隐藏至托盘最高释放 **384 MiB** 且列表虚拟化 `<= 3 allocs/row`，TUI ANSI 输出 **-4.7% 至 -18.5%** |

## 目录结构与自动化

可通过 `download.disabled_tags` 逐项排除不想写入 M4A 和 FLAC 的标签，也可为 `.lrc` 单独设置时间轴和附加行，不影响内嵌歌词。[ReplayGain](docs/download-pipeline.md#replaygain) 默认关闭。开启 `album` 模式后，补齐专辑时也会回写这张专辑同一音质下已有立体声曲目的标签。

单曲、专辑与艺人共用 `download.downloads_dir`（Docker 默认 `./data/downloads`）下的去重资料库，支持多碟子目录（`download.disc_folder_format`）、[处理规则（多艺人分隔符、文件命名与内嵌标签）](docs/processing-rules.md)及[给 AI 的规则编写与验证指南](docs/processing-rules-ai.md)、独立封面以及 `.lrc` / `.ttml` 歌词附属文件：

```text
downloads/
├── library/{PrimaryAlbumArtist}/{AlbumName}/
│   ├── cover.jpg
│   └── 01. {SongName}.m4a        # 或 .flac（lossless_format=flac），可选 .lrc / .ttml 歌词及 CD1/ 多碟子目录
├── playlists/{PlaylistName}/
└── stations/{StationName}/
```

运行时配置与 Webhook 统一存放在 SQLite（`amdl.db`）中，并支持以 `configs/config.yaml` 作为可选局部覆写文件（全量键位说明见 [`configs/config.example.yaml`](configs/config.example.yaml)、[docs/configuration.md](docs/configuration.md) 与 [docs/download-pipeline.md#output-paths](docs/download-pipeline.md#output-paths)）。作业与系统事件通知内置 10 套 Webhook 预设，并支持在 [`configs/hooks.example.yaml`](configs/hooks.example.yaml) 中配置自定义命令钩子，配合**资料库同步**可自动下载新加入 Apple Music 资料库的专辑（[docs/automation.md](docs/automation.md)）。

## 文档（英文）

| 文档 | 内容 |
| --- | --- |
| [docs/install.md](docs/install.md) | 桌面应用、二进制安装脚本、Homebrew / Scoop、进程内账号登录与后台服务 |
| [docs/deployment.md](docs/deployment.md) | Docker Compose、单容器 NAS/VPS 部署、Cloudflare WARP 元数据代理（`catalog.proxy`）、目录挂载、`PUID`/`PGID` 与反向代理 |
| [workers/web/README.md](workers/web/README.md) | 个人自托管 Cloudflare Workers + R2 网页版部署模板、完整配置指南、Wisp 白名单、`seedConfig` 与版本发布维护 |
| [docs/configuration.md](docs/configuration.md) | SQLite 运行时配置（`amdl.db`）、可选 `config.yaml` 局部覆写、`AMDL_*` 环境变量与热更新 / 重启键位 |
| [docs/cli.md](docs/cli.md) | `amdl` 命令行 JSON 契约、退出码、20 Hz TUI 与 4 工具渐进式 MCP 服务 |
| [docs/api.md](docs/api.md) | `/api/v1` curl 示例、作业覆盖参数、错误码与 SSE 断线续传（[OpenAPI](internal/api/openapi.yaml)） |
| [docs/architecture.md](docs/architecture.md) | 进程生命周期、包边界、存储、[仓库结构](docs/architecture.md#repository-layout)与[阅读地图](docs/architecture.md#reading-map) |
| [docs/download-pipeline.md](docs/download-pipeline.md) | 单曲状态图、纯 Go 封装与校验、并发 Range、并发池、歌词与输出路径 |
| [docs/automation.md](docs/automation.md) | 作业与系统钩子（10 套内置预设 + 命令执行）与 Apple Music 资料库同步 |
| [docs/benchmarks.md](docs/benchmarks.md) | 实测性能基准与 v2.0 / v1.x 历史基线记录 |
| [docs/README.md](docs/README.md) | `docs/` 全量文档索引 |

## 已知限制

- **仅支持音频。** 不支持音乐视频：在 L3 级别下流水线只能获取低分辨率视频。
- **单用户、无鉴权。** 所有 API 端点均为有意设计的开放接口，请在反向代理或网关层自行配置访问控制。
- **电台无固定曲目表。** 点播与个性化电台解析返回的是 Apple 当前提供的滚动曲目列表；Apple Music 1 等直播电台按 `download.radio_duration_seconds`（默认 30 秒，支持 1–3600 秒）限时录制为 `.m4a` 片段。
- **曲库接口无公开文档。** `amp-api.music.apple.com` 使用抓取的网页令牌提供 Enhanced HLS 清单与动态封面，可能随时变动。

## 参与贡献

开发需准备 Go（版本见 [`go.mod`](go.mod)）与用于脚本测试的 Node.js 26（`ffmpeg` 仅在运行 `internal/media` 可选外部黄金对照测试时需要）。使用 `make dev` 可免登录在 `127.0.0.1:18080` 启动模拟后端，常规改动提交前运行 `make verify-changed`（跨模块大改或依赖升级运行全量 `make verify`），使用 `make check` 在本地运行 CI 核心检查。请从功能分支发起 PR 并附带 DCO 签名（`git commit -s`），详见 [CONTRIBUTING.md](CONTRIBUTING.md)。

## 致谢与许可证

[AGPL-3.0](LICENSE)。

- 原生 Apple Music 协议、FairPlay 密钥获取与硬件加速解密由 [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) 提供；其原始实现来自 [Hiro](https://github.com/SyngUp/Hiro)（项目名来自 [Hiro Shinosawa (篠澤広)](https://bangumi.tv/character/153582)）。
