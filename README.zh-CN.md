<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./apps/desktop/internal/brand/assets/mark-dark.png">
    <img src="./apps/desktop/internal/brand/assets/mark-light.png" width="96" height="96" alt="">
  </picture>
  <br>
  AMDL
</h1>

<p align="center">
  <strong>把 Apple Music 里的歌存进本地曲库。</strong><br>
  下载无损 ALAC 或 FLAC，保留封面、曲目标签和同步歌词。
</p>

<p align="center">
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases/latest"><img src="https://img.shields.io/github/v/release/AMDL-Web/apple-music-downloader?label=Release&amp;logo=github&amp;logoColor=white&amp;labelColor=24292F&amp;color=D63863" alt="Latest stable release"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/releases"><img src="https://img.shields.io/github/downloads/AMDL-Web/apple-music-downloader/total?label=Downloads&amp;labelColor=24292F&amp;color=B46A05" alt="Total GitHub release downloads"></a>
  <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/AMDL-Web/apple-music-downloader?labelColor=24292F&amp;color=087CB8" alt="Go version"></a>
  <a href="https://mygo.run/zh"><img src="https://img.shields.io/badge/UI-MyGo-007F89?labelColor=24292F" alt="Desktop UI built with MyGo"></a>
  <a href="https://github.com/AMDL-Web/apple-music-downloader/actions/workflows/main.yml"><img src="https://img.shields.io/github/actions/workflow/status/AMDL-Web/apple-music-downloader/main.yml?branch=main&amp;label=CI&amp;logo=githubactions&amp;logoColor=white&amp;labelColor=24292F" alt="Main workflow status"></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/License-AGPL--3.0-7460D8?labelColor=24292F" alt="AGPL-3.0 license"></a>
</p>

<p align="center">
  <a href="https://amdl.dev/dl/mac-arm64"><picture><source media="(prefers-color-scheme: dark)" srcset="./docs/assets/download-mac-dark.svg"><img src="./docs/assets/download-mac-light.svg" width="200" height="40" alt="Download the macOS DMG for Apple Silicon"></picture></a>
  <a href="https://demo.amdl.dev"><picture><source media="(prefers-color-scheme: dark)" srcset="./docs/assets/demo-en.svg"><img src="./docs/assets/demo-en-light.svg" width="185" height="40" alt="Try AMDL online"></picture></a>
  <a href="https://amdl.dev/dl/win-x64"><picture><source media="(prefers-color-scheme: dark)" srcset="./docs/assets/download-windows-dark.svg"><img src="./docs/assets/download-windows-light.svg" width="200" height="40" alt="Download the Windows x64 installer"></picture></a>
  <br>
  <sub>
    <a href="#快速开始">全部下载</a> ·
    <a href="docs/README.md">文档</a> ·
    <a href="https://amdl.dev">官网</a> ·
    <a href="README.md">English</a>
  </sub>
</p>

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-hero-dark.webp">
    <img src="./docs/assets/desktop-hero-light.webp" width="100%" alt="AMDL 桌面端已下载整张原声带，列表显示每首歌的保存状态，左下角正在播放 MV">
  </picture>
  <br>
  <sub>48 首 ALAC · 649.5 MB · 6.34 秒（双账号，2 Gbps）</sub>
</p>

## 快速开始

下载需有效的 **Apple Music 订阅**。桌面端无需安装 FFmpeg 或单独运行 wrapper。

| [桌面稳定版](https://github.com/AMDL-Web/apple-music-downloader/releases/latest) | x64 | ARM64 |
| --- | --- | --- |
| **Windows** | [安装版 .exe](https://amdl.dev/dl/win-x64) · [便携版 .tar.gz](https://amdl.dev/dl/win-x64-portable) | [安装版 .exe](https://amdl.dev/dl/win-arm64) · [便携版 .tar.gz](https://amdl.dev/dl/win-arm64-portable) |
| **macOS** | [Intel .dmg](https://amdl.dev/dl/mac-intel) | [Apple Silicon .dmg](https://amdl.dev/dl/mac-arm64) |
| **Linux** | [.deb](https://amdl.dev/dl/deb-x64) · [.tar.gz](https://amdl.dev/dl/linux-x64) | [.deb](https://amdl.dev/dl/deb-arm64) · [.tar.gz](https://amdl.dev/dl/linux-arm64) |

1. 从上表下载安装包。大多数 Windows 电脑选 x64，M 系列芯片的 Mac 选 Apple Silicon。
2. 首次打开 AMDL，登录 Apple ID，选择保存音乐的文件夹。
3. 在首页粘贴链接或搜索音乐，点击 **下载**。

[桌面安装指南](docs/install.md#the-desktop-app) · [Linux 命令行](#linux-install) · [Docker / NAS](#docker-compose) · [Cloudflare 网页版](#cloudflare-web)

<a id="其它亮点"></a>

## 功能一览

- **音乐与 MV**　支持最高 24-bit/192 kHz 的无损 ALAC（支持可选[远程无损 ALAC 修复](docs/alac-repair-protocol.md)）、无损转 FLAC、杜比全景声和 AAC。MV 支持 HDR、杜比视界和字幕，[4K 画质有额外要求](#已知限制)。
- **封面与歌词**　静态封面最高支持 5000 像素，也可保存动态封面。歌词可写入音频文件，也可另存为 `.lrc` 或 `.ttml`，支持逐字同步、翻译和罗马音。
- **曲库整理**　按歌曲、专辑、歌单（含个人私密歌单与自上传曲目）、艺人或电台下载，也能用 `isrc:` 查找特定录音，并用[处理规则](docs/processing-rules.md)自定义文件名和标签。
- **云端资料库与跨区迁移**　支持将本地音频、整个专辑文件夹或已下载专辑上传至 Apple Music 云端资料库、编辑 14 项云端曲目信息，并跨商店地区迁移专辑与歌单。
- **听歌识曲与快捷入口**　桌面端与浏览器均支持通过音频片段、麦克风或系统内录识曲并实时续播；macOS 另提供系统分享扩展与 `amdl://` 深度链接后台直下。
- **自动同步**　开启[资料库同步](docs/automation.md#library-sync)后，在手机上把一首歌加入 Apple Music 资料库，AMDL 就会下载它所在的整张专辑。

<table>
  <tr>
    <td width="50%" align="center">
      <!-- 重截规格：1920×1200，YOASOBI《アイドル》13.80 秒，「天才的なアイドル」高亮、「様」未亮，隐藏三个角的悬浮控件。 -->
      <img src="./docs/assets/desktop-player.webp" width="100%" alt="AMDL 桌面端以 24-bit/96 kHz ALAC 播放 YOASOBI 的《アイドル》，封面右侧显示逐字同步歌词">
      <br>
      <sub>无损播放与逐字歌词</sub>
    </td>
    <td width="50%" align="center">
      <img src="./docs/assets/desktop-player-spatial.webp" width="100%" alt="AMDL 桌面端杜比全景声房间轨道视图播放羊文学《Burning》，实时呈现 15 个动态音频对象、3D 扬声器阵列与对象频谱条">
      <br>
      <sub>杜比全景声与实时三维声场</sub>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center">
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-queue-dark.webp">
        <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-queue-light.webp">
        <img src="./docs/assets/desktop-queue-dark.webp" width="100%" alt="AMDL 桌面端专辑玻璃主题下载队列页面，展示近期完成的 Hi-Res ALAC 专辑与侧栏正在播放的迷你播放器">
      </picture>
      <br>
      <sub>下载队列与迷你播放器</sub>
    </td>
    <td width="50%" align="center">
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-mv-detail-dark.webp">
        <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-mv-detail-light.webp">
        <img src="./docs/assets/desktop-mv-detail-dark.webp" width="100%" alt="AMDL 桌面端全出血 16:9 音乐视频下载影院详情页，展示 YOASOBI《祝福》MV 与左下角侧栏正在播放的《アドレナ》迷你视频窗">
      </picture>
      <br>
      <sub>宽屏 MV 与侧栏迷你播放器</sub>
    </td>
  </tr>
  <tr>
    <td colspan="2" align="center">
      <picture>
        <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/desktop-recognize-dark.webp">
        <source media="(prefers-color-scheme: light)" srcset="./docs/assets/desktop-recognize-light.webp">
        <img src="./docs/assets/desktop-recognize-light.webp" width="100%" alt="AMDL 桌面端听歌识曲页面，展示通过系统内录识别出 YOASOBI 的《アイドル》，附带高解析度无损、杜比全景声与其他版本">
      </picture>
      <br>
      <sub>四端听歌识曲与高解析度曲库版本匹配</sub>
    </td>
  </tr>
</table>

<a id="web-console"></a>

## 一套引擎，四种用法

AMDL 是一款纯 Go 编写的 Apple Music 下载器，支持多账号和双重认证。

| 使用方式 | 适合的场景 | 指南 |
| --- | --- | --- |
| **桌面应用** | 在本机或远程服务器上下载，播放无损音乐和 MV，自定义主题与壁纸。支持简中、繁中、英语和日语。 | [桌面端](docs/install.md#the-desktop-app) |
| **网页控制台** | 打开内嵌的经典版 `/console/`，也可按需启用带播放器的 WebAssembly 版 `/wasm/`。 | [部署](docs/deployment.md) · [独立网页版](#cloudflare-web) |
| **CLI 与 TUI** | 运行 `amdl` 打开交互式终端，或用 `amdl cli` 在脚本里读取 JSON 结果。 | [命令行](docs/cli.md) |
| **API 与 MCP** | 用 `/api/v1` 和 SSE 跟踪任务，或通过 `amdl mcp` 接入 AI 助手。 | [API](docs/api.md) · [OpenAPI](internal/api/openapi.yaml) · [MCP](docs/cli.md#mcp-server) |

## 更多安装方式

[GitHub Releases](https://github.com/AMDL-Web/apple-music-downloader/releases) 提供各版本的安装包及 `SHA256SUMS` 校验文件。桌面端支持应用内更新。macOS 版已通过 Apple 公证。Windows 安装包尚未签名，也可选择便携版 `.tar.gz`。各平台的安装步骤与系统要求见[安装指南](docs/install.md#the-desktop-app)。

在**设置 › 更新**里可以选择正式版（默认）、RC 或 Main。Main 支持 Apple Silicon 和 Linux x86-64。切换通道会保留数据，应用不会自动降级。

<a id="linux-install"></a>

### Linux 命令行

安装脚本会校验 `SHA256SUMS`。以下命令安装 CLI 和网页控制台，启用后台服务并登录账号。

```bash
curl -fsSL https://raw.githubusercontent.com/AMDL-Web/apple-music-downloader/main/deploy/install/install.sh | sh
amdl service install
amdl wrapper login
```

也可以通过 [Homebrew、Scoop 或 PowerShell](docs/install.md#install-the-binary) 安装 CLI。如果已有桌面端，在 **设置 › 通用 › 命令行工具** 中即可安装。

<a id="docker-compose"></a>

### Docker Compose（NAS / 服务器）

将 [`deploy/docker-compose.yml`](deploy/docker-compose.yml) 复制到空目录。先创建下载目录，避免 Docker 以 `root` 身份创建它，再启动[容器](https://github.com/AMDL-Web/apple-music-downloader/pkgs/container/apple-music-downloader)。

```bash
mkdir -p data/downloads
docker compose up -d
```

打开 <http://localhost:18080/console/>，在 **Settings › Account** 中登录。文件保存在 `./data/downloads`。目录权限、反向代理和网络设置见[部署指南](docs/deployment.md)。

<a id="cloudflare-web"></a>

### Cloudflare Workers 个人网页版

<p>
  <a href="https://deploy.workers.cloudflare.com/?url=https://github.com/AMDL-Web/apple-music-downloader/tree/main/workers/web"><img src="https://deploy.workers.cloudflare.com/button" alt="Deploy to Cloudflare"></a>
</p>

把 AMDL 部署到自己的 Cloudflare 账号，无需 VPS、NAS 或 R2。界面和 Go 后端都通过 WebAssembly 在浏览器里运行。Chromium 系浏览器可直接写入本地文件夹，其他浏览器按任务下载 ZIP。

默认跟随稳定版更新。切换更新通道、设置主题、启用 Cloudflare Access 或自管 R2 资源，详见[个人网页版部署指南](workers/web/README.md)。

<details>
<summary>Cloudflare 常用设置</summary>

在 Worker 的 **Settings › Variables and Secrets** 中修改以下变量。

| 环境变量 | 默认值 | 说明 |
| --- | --- | --- |
| `AMDL_CHANNELS` | `stable` | 要跟随的更新通道，逗号分隔（支持 `stable`、`rc`、`main`，如 `stable,rc`）。 |
| `AMDL_TITLE` | `AMDL` | 页面标签与启动页标题。 |
| `AMDL_DEFAULT_THEME` | `album-glass` | 首次打开的默认内置主题（`default`、`apple-music`、`album-glass`、`oled`、`warm-vinyl`）。 |
| `WISP_ALLOWED_HOSTS` | `*.apple.com,s.mzstatic.com` | 内置 `/wisp/` 中继 443 端口白名单（需转发自建远程 Wrapper 时追加对应域名）。 |
| `WISP_ENABLED` | `true` | 设为 `false` 可关闭内置 `/wisp/` 端点（`WISP_URL` 可指定外部 `wss://` 中继）。 |
| `AMDL_WRAPPER_URL` | *（留空）* | 可选无凭据远程 Wrapper 地址，仅在首次初始化浏览器库时预填一次。 |

</details>

## 目录结构与自动化

AMDL 按专辑艺人和专辑名整理曲目。单曲、专辑和艺人下载共用一份去重曲库，歌单与电台分别存放。默认[目录结构](docs/download-pipeline.md#output-paths)以 `download.downloads_dir` 为根目录，Docker 下对应 `./data/downloads`。

```text
downloads/
├── library/{AlbumArtist}/{AlbumName}/
│   ├── cover.jpg
│   └── 01. {SongName}.m4a        # 或 .flac（lossless_format=flac），可选 .lrc / .ttml 歌词及 CD1/ 多碟子目录
├── playlists/{PlaylistName}/
└── stations/{StationName}/
```

- **文件和标签**　可用 `download.disc_folder_format` 分碟存放，用 `download.disabled_tags` 排除指定标签。文件名与标签支持[自定义规则](docs/processing-rules.md)和 [AI 辅助编写](docs/processing-rules-ai.md)。
- **歌词和音量**　`.lrc` 文件可单独设置时间轴和附加行。[ReplayGain](docs/download-pipeline.md#replaygain) 默认关闭。启用 `album` 模式后，补齐专辑也会更新该专辑同音质的已有立体声曲目的标签。
- **自动化**　通过[内置 Webhook](docs/automation.md) 刷新 Plex、Jellyfin、Emby 或 Navidrome，或通过 ntfy、Bark、Telegram、Discord、Slack 和 Gotify 接收通知。也可以[运行自定义命令](configs/hooks.example.yaml)。

## 为什么这么快

AMDL 在下载音频的同时获取封面和歌词、校验音频数据。在[四张专辑的实测](docs/hiro-benchmarks.md)中，带宽上限为 55 MB/s，下载 **74 首歌（3.94 GiB）用时 77.39 秒**，接近理论下限 76.96 秒。

<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="./docs/assets/download-pipeline-speed-zh-dark.svg">
    <source media="(prefers-color-scheme: light)" srcset="./docs/assets/download-pipeline-speed-zh-light.svg">
    <img src="./docs/assets/download-pipeline-speed-zh-dark.svg" width="100%" alt="AMDL 并行下载流水线实测泳道图：245.1 MiB Hotel California 4.49 s、Dolby Atmos Blinding Lights 0.99 s（3 轮干净实测中位值），任务 T=0ms 封面抢跑预热命中头部预留槽，歌词、密钥预取与边下边解全部与 CDN 下载重叠，faststart 零拷贝打标与落盘收尾仅 3.5–5.5 ms">
  </picture>
</p>

<details>
<summary>下载流水线与封装细节</summary>

- **能并行的全藏进下载时间：** 任务拿到元数据的 `T = 0 ms` 即异步**预热封面**入缓存，首曲开写 `.m4a` 前即命中封面体积；同时 **FairPlay 密钥与歌词** 在后台并行拉取，解密与校验等到密钥之后立即开始**边下边跑**，下载结束时额外等待为 `0 ms`。
- **拉流吃满带宽：** ≥16 MiB 曲目自动 **4 路并发 Range 分段** + 慢节点尾部对冲，绕开单流限速与慢边缘卡顿，同时保留可断点续传的加密检查点。
- **本地开销压进毫秒级，默认输出 faststart M4A：** 内置纯 Go 进程内引擎 [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go)（无需外部 wrapper 或 QEMU）；核心的 **FairPlay AES 解密、ALAC 逐包扫描、Atmos CRC-16 校验** 全部手写零 CGO 的 `amd64` / `arm64` **Plan 9 汇编**（AVX-512 / AVX2 / AES-NI / ARMv8 Crypto & PMULL）。纯 Go 流式封装时在文件头预留空间，标签放得下就能在 **faststart 布局（`ftyp → moov → mdat`）原地打标**，无需重写音频数据。剩余空间紧邻 `ilst`，方便兼容的外部标签工具复用。详见[历次实测数据](docs/benchmarks.md)。

</details>

## 架构与实测性能

<p align="center">
  <img src="./docs/assets/architecture.svg" width="100%" alt="AMDL 纯 Go 架构图：四种客户端经 /api/v1 REST 与 SSE 访问零 FFmpeg、零外部 wrapper 单体 Go 引擎，后端由 SQLite Schema v22、4 路自适应 Range 传输、amcore-hiro-go 进程内设备注册与 FairPlay 解密及纯 Go 渐进式 M4A 封装校验组成">
</p>

AMDL 通过 [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) 在进程内原生完成 Apple Music 设备注册、FairPlay 密钥获取与硬件加速 AES-128-CBC 解密，并直接流式写入纯 Go 渐进式 M4A 封装器，整首曲目的明文从不落盘。完整单曲状态图、并发池与编码回退链见 [docs/architecture.md](docs/architecture.md) 与 [docs/download-pipeline.md](docs/download-pipeline.md)。

<details>
<summary>各项性能数据与历史版本对比</summary>

[基准测试报告](docs/benchmarks.md)记录了测试环境、硬件配置和各版本的测量方法。

| 维度 | 实测表现 |
| --- | --- |
| **纯 Go 进程内端到端下载** | 4 张完整专辑（`74 首 / 3.94 GiB`）**77.39 s**（吃满 `55 MB/s` 理论线速 99.4%，较 G0 **快 4.97×**）、本地峰值 RSS **308 MiB**；5 首单曲标定 **13.11 s**；下载结束收尾 **2–9 ms** |
| **纯 Go 封装与零 CGO 汇编加速** | 硬件 AES 解密 **12–46 GB/s**（`0 allocs/op`）；ALAC Rice 汇编扫描 **1.1 GB/s**；Atmos CRC-16 汇编校验最高 **76 GB/s**；纯 Go M4A 封装较 FFmpeg **快 8.6×**、堆内存 **-74.7%**，faststart 头置 `moov` 原地打标 **27.1×** |
| **单进程运行时对比历史 wrapper** | **0 外部进程**（`CGO_ENABLED=0` 静态二进制）；冷启动 P50 **49.7 ms**（较 `v1` 容器 **快 98×**、较 QEMU **快 188×**、较 `native-lite` **快 62×**）；空转 RSS **34.7–47.1 MiB**（较 QEMU **-81%**）；30 秒空转 CPU **0.03 s**（较 QEMU **省 33×**） |
| **SQLite Schema v10（13.3 万行库）** | `43.1 ms` 原子迁移；`canonical_key` `58.00 → 0.68 ms`（**85.3×**），`ListJobs` 前 50 条 `479 → 17.5 µs`（**27.4×**），`MilestonesAfter(95k)` **5.7×**，单曲 WAL 提交 **-50%** |
| **客户端与 I/O 优化** | 网页控制台预压缩 gzip `1,254 → 419 KiB`（**-66.6%**），桌面端隐藏至托盘最高释放 **384 MiB** 且列表虚拟化 `<= 3 allocs/row`，TUI ANSI 输出 **-4.7% 至 -18.5%** |

</details>

## 文档（英文）

| 主题 | 指南 |
| --- | --- |
| 安装与部署 | [桌面与命令行](docs/install.md) · [Docker 与 NAS](docs/deployment.md) · [Cloudflare Workers](workers/web/README.md) |
| 配置与整理 | [配置参考](docs/configuration.md) · [示例配置](configs/config.example.yaml) · [处理规则示例](docs/processing-rules-examples.md) · [自动化](docs/automation.md) |
| 脚本与集成 | [CLI](docs/cli.md) · [MCP](docs/cli.md#mcp-server) · [REST 与 SSE](docs/api.md) · [OpenAPI](internal/api/openapi.yaml) |
| 开发与性能 | [仓库结构](docs/architecture.md#repository-layout) · [源码导读](docs/architecture.md#reading-map) · [下载流程](docs/download-pipeline.md) · [基准测试](docs/benchmarks.md) |

[查看全部文档](docs/README.md)

## 已知限制

- **音乐视频画质。** 内置 FairPlay 开箱即支持最高 **1080p** 的增强 HLS 流（`.mp4`，含 HEVC、HDR / 杜比视界与杜比全景声 / 杜比数字 / AAC 音轨），仅 **4K（2160p）** 需要额外导入已启用的 PlayReady SL3000 或 Widevine L1 密钥。独立 MV 与专辑、歌单内嵌 MV 均在 `download.music_video_quality` 上限内，优先从高到低尝试兼容的增强 HLS 档位，仅在增强 HLS 不可用时才回退内置 Classic FairPlay（`.m4v`，最高 1080p SDR/AAC）。
- **单用户、无鉴权。** 所有 API 端点均为有意设计的开放接口，请在反向代理或网关层自行配置访问控制。
- **电台无固定曲目表。** 点播与个性化电台解析返回的是 Apple 当前提供的滚动曲目列表；Apple Music 1 等直播电台按 `download.radio_duration_seconds`（默认 30 秒，支持 1–3600 秒）限时录制为 `.m4a` 片段。
- **曲库接口无公开文档。** `amp-api.music.apple.com` 使用抓取的网页令牌提供 Enhanced HLS 清单与动态封面，可能随时变动。

## 参与贡献

开发需准备 Go（版本见 [`go.mod`](go.mod)）与用于脚本测试的 Node.js 26（`ffmpeg` 仅在运行 `internal/media` 可选外部黄金对照测试时需要）。使用 `make dev` 可免登录在 `127.0.0.1:18080` 启动模拟后端，常规改动提交前运行 `make verify-changed`（跨模块大改或依赖升级运行全量 `make verify`），使用 `make check` 在本地运行 CI 核心检查。请从功能分支发起 PR 并附带 DCO 签名（`git commit -s`），详见 [CONTRIBUTING.md](CONTRIBUTING.md)。

## 致谢与许可证

[AGPL-3.0](LICENSE)。

- 原生 Apple Music 协议、FairPlay 密钥获取与硬件加速解密由 [amcore-hiro-go](https://github.com/SyngUp/amcore-hiro-go) 提供；其原始实现来自 [Hiro](https://github.com/SyngUp/Hiro)（项目名来自 [Hiro Shinosawa (篠澤広)](https://bangumi.tv/character/153582)）。
