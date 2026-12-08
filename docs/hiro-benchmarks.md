# AMDL Hiro（G4 纯 Go 进程内原生方案）实测对比报告（私有）

> **保密声明（`SyngUp-Local-Only`）**：本文档仅用于 `lyjw` 本机私有验证与架构演进对照，**严禁**合入公开 `main` 分支、写入公开 `README.md` / `docs/benchmarks.md`、推送至公开远端或上传公网 Artideck。

## 1. 测试基线与同步状态

- **测试时间**：2026-12-08（UTC+8）
- **测试主机**：AMD Ryzen 9 9900X（24 线程，Linux `amd64`，Btrfs NVMe）
- **被测代码基线**：
  - `amdl-hiro-port` 分支 `local-private/hiro-port` @ `3cc2fd56`（已完整同步合并公开 `AMDL-Web/apple-music-downloader` 最新 `origin/main` = `ce58f7fc` / `v2.2.3-rc.4`，含 PR `#316`–`#321`）
  - `amcore-hiro-go` 分支 `main` @ `2b0e9e5`（已同步 `amcore-go v0.2.3` 三套零 CGO Plan 9 汇编内核：AVX-512 VAES、BMI2 ALAC Rice、AVX-512 VPCLMULQDQ AC-3 CRC-16）
  - 编译参数：`CGO_ENABLED=0` 单一静态二进制（`38 MiB`），外部依赖进程数 **`0`**（无 `wrapper`、无 QEMU、无 `native-lite`、无 FFmpeg）
- **对比基准**：与公开压测线程同口径的 5 首日区实曲（合计 `462.1 MiB`）：
  1. *Blinding Lights*（The Weeknd）— Dolby Atmos E-AC-3（`22.4 MiB`）
  2. *夜に駆ける*（YOASOBI）— ALAC 16-bit/44.1 kHz（`34.7 MiB`）
  3. *群青*（YOASOBI）— ALAC 24-bit/48 kHz（`60.2 MiB`）
  4. *生命線*（ReoNa）— ALAC 24-bit/96 kHz（`99.7 MiB`）
  5. *Hotel California*（Eagles）— ALAC 24-bit/192 kHz（`245.0 MiB`）
- **数据与一致性校验**：
  - 全部成品均通过 `ffmpeg -v error -f null -` 零错解码。
  - 与公开 `main`（`v2.2.3`）逐曲对拍：**5/5 文件字节数完全一致**，**5/5 音频流 `-map 0:a` PCM SHA-256 100% 逐比特一致**。
  - 受控压测原始数据：`/home/lyjw/.cache/amdl-hiro-bench/results_hiro_evo.json`、`results_hiro_live.json`（历史 6 代基线：`/home/lyjw/.cache/amdl-evo-bench/results.json`、`results_v1_real.json`）。

---

## 2. 五代（9 阶段）全谱系演进总表（2025.02 史前古董 → 2026.12 G4 `AMDL Hiro`，`evoreplay` 同口径 5 首 `462.1 MiB`）

> 标定网络口径与公开压测完全一致：单流 `18.9 MB/s`、总带宽 `55.0 MB/s`、`amp-api` `180 ms`、`mzstatic` `130 ms`、`aod` `110 ms`、`music.apple.com` `120 ms`，严格 `0` GET 缓存穿透。
> `G0` 古董实测数据来自同回放池 + 真实 `v1` wrapper 的 [antique_5track_bench.json](file:///home/lyjw/.cache/amdl-antiques/antique_5track_bench.json)（`ver2/3.0` 热 `GOCACHE`，冷编译另加 `+3.8 s / +31 s` 多核 CPU；`G0` 整机 RSS 未叠加上层 Flask/Python/Nginx/OAuth2/Redis 容器，写盘按 `runv2` + `MP4Box` + `go-mp4tag` 三次全写估算 `~1.32 GiB`）。
> `AMDL Hiro` 在标定网络中 **不模拟 wrapper**：其 `subPlaybackDispatch` 与 FairPlay `/fps` 均在进程内纯 Go **真实直连 Apple 现网**，每轮清空 `keys/` 磁盘缓存（`calibrated_cold`）。

| 版本 / 方案 | 解密代际 + 运行时架构 | 标定 5 首 | 本地 5 首 | 245M 后处理尾延迟 | 系统总 CPU | 整机峰值 RSS（含运行时） | 磁盘写盘（写放大） |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `ver2 / 3.0` *(2025.02)* | G0 史前 · `go run` + TCP `10020` + `MP4Box` | `43.09 s` *(热)* | `13.43 s` | — | `12.05 s` *(3.27 + 8.78)* | `1.56 GiB` *(1403 + 192M)* | `~1.32 GiB` (`~3.0×`) |
| `ver4.6.4` *(2025.05)* | G0 史前 · 静态 ELF + Python 栈 + `MP4Box` | `42.53 s` | `13.34 s` | — | `10.89 s` *(2.10 + 8.79)* | `1.56 GiB+` *(1416 + 184M)* | `~1.32 GiB` (`~3.0×`) |
| `v1.0.0` | G1 远端逐帧 · 特权 `wrapper v1` 容器（迁移谷） | `48.66 s` | `16.45 s` | `6,632 ms` | `22.12 s` *(11.78 + 10.34)* | `2.45 GiB` *(2286 + 220M)* | `2.23 GiB` (`4.94×`) |
| `v1.7.2` | G1 流式管道 · 特权 `wrapper v1` 容器 | `44.69 s` | `15.41 s` | `5,972 ms` | `20.88 s` *(10.52 + 10.36)* | `308 MiB` *(88 + 220M)* | `948 MiB` (`2.05×`) |
| `v2.0.0` | G2 本地白盒 · QEMU `wrapper-lite` | `35.14 s` | `3.13 s` | `1,232 ms` | `10.62 s` | `326 MiB` *(90 + 236M)* | `952 MiB` (`2.06×`) |
| `v2.1.2` | G2 本地白盒 · QEMU `wrapper-lite` | `35.37 s` | `3.22 s` | `1,222 ms` | `10.59 s` | `335 MiB` *(99 + 236M)* | `952 MiB` (`2.06×`) |
| `v2.2.0` | G3 AES 硬件加速 · `native-lite` v2 | `17.51 s` | `1.99 s` | `831 ms` | `2.58 s` | `223 MiB` *(173 + 50M)* | `953 MiB` (`2.06×`) |
| `main` (`v2.2.3`) | G3 边下边解 · `native-lite` v2 | `13.55 s` | **`0.84 s`** | `2.4 ms` | **`2.00 s`** | `244 MiB` *(194 + 50M)* | `953 MiB` (`2.06×`) |
| **`AMDL Hiro`** *(优化前纯原生选流)* | G4 纯 Go 进程内（全曲走 `subPlaybackDispatch`） | `14.24 s` *(暖 Key `14.15 s`)* | `0.95 s` *(首轮 `0.57 s`)* | `2.2 ms` | `2.36 s` *(本地 `1.65 s`)* | `217 MiB` *(217 + 0M)* | `954 MiB` (`2.06×`) |
| **`AMDL Hiro`（最新）** | **G4 纯 Go 进程内 + 非 Hi-Res `extendedAssetUrls` 快路径** | **`13.11 s`** *(暖 Key `13.04 s`)* | `1.14 s` *(首轮 `0.57 s`)* | **`2.1 ms`** | `2.39 s` *(本地 `1.66 s`)* | **`208 MiB`** *(单进程 `208 + 0M`)* | `953 MiB` (`2.06×`) |

### 逐曲对照（`evoreplay` 标定网络：公开 `main` vs `AMDL Hiro` 优化前后）

| 曲目 | 规格 / 大小 | `main` (`v2.2.3`) | `Hiro`（优化前） | **`Hiro`（快路径·冷 Key）** | **`Hiro`（快路径·暖 Key）** | 相对 `main` 变化 |
| --- | --- | ---: | ---: | ---: | ---: | --- |
| *Blinding Lights* | Atmos (`22.4 MiB`) | `1,400 ms` | `1,809 ms` | **`1,474 ms`** (`sel 222 / key 488`) | **`1,418 ms`** (`key 0.0`) | 选流 `-342 ms` 打平；仅冷启 2 枚 Atmos `/fps` 多 `47 ms` |
| ***夜に駆ける*** | **ALAC 16/44.1 (`34.7 MiB`)** | `1,314 ms` | `1,663 ms` | **`1,292 ms`** (`sel 221 / key 307`) | **`1,293 ms`** (`key 0.0`) | **反超 `main` `-22 ms`**（较优化前 **`-371 ms`**） |
| ***群青*** | **ALAC 24/48 (`60.2 MiB`)** | `1,757 ms` | `2,084 ms` | **`1,737 ms`** (`sel 222 / key 305`) | **`1,732 ms`** (`key 0.1`) | **反超 `main` `-20 ms`**（较优化前 **`-347 ms`**） |
| ***生命線*** | **ALAC 24/96 (`99.7 MiB`)** | `3,130 ms` | `2,886 ms` | **`2,916 ms`** (`sel 603 / key 309`) | **`2,889 ms`** (`key 0.1`) | **领先 `main` `-214 ms`（-6.8%）** |
| ***Hotel California*** | **ALAC 24/192 (`245.0 MiB`)** | `5,907 ms` | `5,709 ms` | **`5,725 ms`** (`sel 606 / key 332`) | **`5,713 ms`** (`key 0.0`) | **领先 `main` `-182 ms`（-3.1%）**，尾延迟 **`2.1 ms`** |
| **5 首合计（3 轮中位）** | **`462.1 MiB`** | `13.55 s` | `14.24 s` | **`13.11 s`** *(`13.18/13.11/13.08`)* | **`13.04 s`** *(`12.99/13.12/13.04`)* | **全面反超 `main` `-0.44 s`（-3.2%），相对 `v1.0.0` `3.71×`** |

> **优化实现说明**：在 `internal/media/enhanced.go` 恢复 `wantsDeviceManifest` 判定——非 Hi-Res ALAC / Atmos / AAC（及 `ALACMaxSampleRate <= 48000` 封顶场景）直接复用目录 `extendedAssetUrls.enhancedHls`（0 次 `subPlaybackDispatch`，失败时自动回退原生设备清单）；Hi-Res ALAC（`>48 kHz` 或不限速）、`he`（HE-AAC）及缺省 `enhancedHls` 直接走进程内 `subPlaybackDispatch`（跳过 `main` 先探 web 清单浪费的 ~200 ms）。实测 5 首中仅 2 首 Hi-Res 触发 `subPlaybackDispatch`，5/5 音轨文件字节与 `-map 0:a` PCM SHA-256 与优化前及 `main` 保持 100% 逐比特一致。原始复测数据：`/home/lyjw/.cache/amdl-hiro-bench/results_hiro_evo_v2.json`。

---

## 3. 运行时层代差：冷启动、空转资源与平台部署（QEMU → `native-lite` → `AMDL Hiro`）

| 指标 | G2：QEMU `wrapper-lite` | G3：`native-lite` v2 + `amdl` | **G4：`AMDL Hiro`（单进程纯 Go）** | 相比 G2 / G3 变化 |
| --- | ---: | ---: | ---: | --- |
| 外部进程 / 虚拟化 | QEMU VM + 256M ext4 镜像 | 外部兼容层（Android ELF 加载器） | **0 外部进程 / 0 虚拟化 / 0 ELF** | 彻底消除跨进程部署面 |
| 冷启动至就绪 P50 / P95 | `9,351 / 12,275 ms` *(DS923+)* | `3,066 / 3,317 ms` *(DS923+)* | **`49.7 / 59.5 ms`** *(10 轮实测)* | **快 188×（vs QEMU）/ ~62×（vs `native-lite`）** |
| 整机空转 30s RSS | `~253 MiB` *(18 + 235M)* | `~88 MiB` *(40 + 47M)* | **`34.7 → 47.1 MiB`** *(单进程全栈)* | **-81%（vs QEMU）/ -46% ~ -60%（vs G3）** |
| 空转 30s CPU | `0.99 s` *(仅 wrapper)* | `0.05 s` *(仅 wrapper)* | **`0.03 s`** *(含后端与协议栈)* | **省 33×（vs QEMU）** |
| 5 首 462 MiB 整机峰值 RSS | `326–335 MiB` | `223–244 MiB` | **`208 MiB`** *(单进程 `208 + 0M`)* | **全代最低整机峰值内存** |
| 内核 / 运行时依赖 | `/dev/kvm` 或软仿 QEMU | `GLIBC_2.38` + OS 专用加载器 | **纯 `CGO_ENABLED=0` 静态二进制** | 零 glibc/内核门槛（老群晖/Alpine/桌面全通） |

---

## 4. `AMDL Hiro` 实盘 3 轮干净下载（与 `docs/benchmarks.md` 第 1 节同口径）

> 测试条件：100% 直连 Apple 现网与真实 CDN（无代理），1 次 CDN 预热后每首执行 **3 轮完全独立干净下载**（全新 `amdl-hiro` 进程、空 SQLite DB、空 `keys/` 目录、空 Btrfs NVMe 输出目录），15/15 成品均通过 `ffmpeg -v error -f null -` 零错校验。
> 下表 Job 墙钟与 `docs/benchmarks.md` 第 1 节严格同口径（`record_resolve` 起始至 `commit` 结束）；单进程峰值 RSS 为整机全栈内存（无任何外部 wrapper 进程）。

| 曲目 | 规格 / 大小 | 3 轮 Job 墙钟 | 中位数 | 均值 | `select_stream` 均值 | `prefetch_keys` 均值 | CDN 均值 | 边下边解计算 | CDN 后尾延迟 | 整机峰值 RSS |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| *Blinding Lights* | Atmos (`22.4 MiB`) | `1.44 / 1.45 / 2.12 s` | **`1.45 s`** | `1.67 s` | `569.0 ms` | `410.6 ms` | `1,047.9 ms` | `5.5 ms` | **`7.0 ms`** | **`87 MiB`** |
| *夜に駆ける* | ALAC 16/44.1 (`34.7 MiB`) | `2.62 / 2.03 / 3.09 s` | **`2.62 s`** | `2.58 s` | `650.4 ms` | `400.1 ms` | `1,883.7 ms` | `31.3 ms` | **`8.6 ms`** | **`94 MiB`** |
| *群青* | ALAC 24/48 (`60.2 MiB`) | `2.98 / 2.57 / 3.34 s` | **`2.98 s`** | `2.96 s` | `599.5 ms` | `450.7 ms` | `2,306.1 ms` | `20.9 ms` | **`4.7 ms`** | **`125 MiB`** |
| *生命線* | ALAC 24/96 (`99.7 MiB`) | `3.81 / 3.39 / 4.43 s` | **`3.81 s`** | `3.87 s` | `571.1 ms` | `422.7 ms` | `3,263.5 ms` | `32.7 ms` | **`2.0 ms`** | **`154 MiB`** |
| *Hotel California* | ALAC 24/192 (`245.0 MiB`) | `7.02 / 5.91 / 5.54 s` | **`5.91 s`** | `6.15 s` | `601.9 ms` | `432.4 ms` | `5,427.0 ms` | `91.6 ms` | **`4.9 ms`** | **`183 MiB`** |

> 说明：实盘 15 轮全过程 `enrich_wait` 为 `0.0 ms`；在 *Hotel California*（`245 MiB`）上，Hiro 直连 `select_stream`（`601.9 ms`）、`prefetch_keys`（`432.4 ms`）与 CDN 后尾延迟（`4.9 ms`）均优于公开 `docs/benchmarks.md` 中 `v2.2.3 main` 实测值（`640.8 ms` / `462.6 ms` / `8.7 ms`），整机实盘总耗时差异主要受测试时段（18:22 晚高峰 vs 16:00）Apple CDN 实时带宽波动影响（`5,427 ms` vs `4,325 ms`）。
