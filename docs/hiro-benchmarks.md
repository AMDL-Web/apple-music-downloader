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

## 2. 四代（7 阶段）全栈演进总表（`evoreplay` 同口径 5 首 `462.1 MiB`，3 轮中位数）

> 标定网络口径与公开 6 代压测完全一致：单流 `18.9 MB/s`、总带宽 `55.0 MB/s`、`amp-api` `180 ms`、`mzstatic` `130 ms`、`aod` `110 ms`、`music.apple.com` `120 ms`，严格 `0` GET 缓存穿透。
> `AMDL Hiro` 在标定网络中 **不模拟 wrapper**：其 `subPlaybackDispatch` 与 FairPlay `/fps` 均在进程内纯 Go **真实直连 Apple 现网**，每轮清空 `keys/` 磁盘缓存（`calibrated_cold`）。

| 版本 / 方案 | 解密代际 + 运行时架构 | 标定 5 首 | 本地 5 首 | 245M 后处理尾延迟 | 系统总 CPU | 整机峰值 RSS（含运行时） | 磁盘写盘（写放大） |
| --- | --- | ---: | ---: | ---: | ---: | ---: | ---: |
| `v1.0.0` | G1 远端逐帧 · 特权 `wrapper v1` 容器 | `48.66 s` | `16.45 s` | `6,632 ms` | `22.12 s` *(11.78 + 10.34)* | `2.45 GiB` *(2286 + 220M)* | `2.23 GiB` (`4.94×`) |
| `v1.7.2` | G1 流式管道 · 特权 `wrapper v1` 容器 | `44.69 s` | `15.41 s` | `5,972 ms` | `20.88 s` *(10.52 + 10.36)* | `308 MiB` *(88 + 220M)* | `948 MiB` (`2.05×`) |
| `v2.0.0` | G2 本地白盒 · QEMU `wrapper-lite` | `35.14 s` | `3.13 s` | `1,232 ms` | `10.62 s` | `326 MiB` *(90 + 236M)* | `952 MiB` (`2.06×`) |
| `v2.1.2` | G2 本地白盒 · QEMU `wrapper-lite` | `35.37 s` | `3.22 s` | `1,222 ms` | `10.59 s` | `335 MiB` *(99 + 236M)* | `952 MiB` (`2.06×`) |
| `v2.2.0` | G3 AES 硬件加速 · `native-lite` v2 | `17.51 s` | `1.99 s` | `831 ms` | `2.58 s` | `223 MiB` *(173 + 50M)* | `953 MiB` (`2.06×`) |
| `main` (`v2.2.3`) | G3 边下边解 · `native-lite` v2 | **`13.55 s`** | **`0.84 s`** | `2.4 ms` | **`2.00 s`** | `244 MiB` *(194 + 50M)* | `953 MiB` (`2.06×`) |
| **`AMDL Hiro`** | **G4 纯 Go 进程内原生（零 Wrapper/QEMU/ELF）** | **`14.24 s`** *(暖 Key `14.15 s`)* | **`0.95 s`** *(首轮 `0.57 s`)* | **`2.2 ms`** | `2.36 s` *(本地 `1.65 s`)* | **`217 MiB`** *(单进程 `217 + 0M`)* | `954 MiB` (`2.06×`) |

### 逐曲对照（`evoreplay` 标定网络：公开 `main` vs 私有 `AMDL Hiro`）

| 曲目 | 规格 / 大小 | `main` (`v2.2.3` + `native-lite`) | `AMDL Hiro`（冷 Key 真实直连 Store/FPS） | `AMDL Hiro`（暖磁盘 `KeyStore`） | 差值与归因 |
| --- | --- | ---: | ---: | ---: | --- |
| *Blinding Lights* | Atmos (`22.4 MiB`) | `1,400 ms` (`sel 223 / key 441`) | `1,809 ms` (`sel 564 / key 466`) | `1,754 ms` (`key 0.1 ms`) | Hiro 对非 Hi-Res 也走了 `subPlaybackDispatch`（`+341 ms`） |
| *夜に駆ける* | ALAC 16/44.1 (`34.7 MiB`) | `1,314 ms` (`sel 221 / key 441`) | `1,663 ms` (`sel 590 / key 310`) | `1,637 ms` (`key 0.0 ms`) | 同上（`+369 ms`），但直连 `/fps` 快 `131 ms` |
| *群青* | ALAC 24/48 (`60.2 MiB`) | `1,757 ms` (`sel 221 / key 441`) | `2,084 ms` (`sel 578 / key 298`) | `2,102 ms` (`key 0.0 ms`) | 同上（`+357 ms`），直连 `/fps` 快 `143 ms` |
| ***生命線*** | **ALAC 24/96 (`99.7 MiB`)** | `3,130 ms` (`sel 802 / key 441`) | **`2,886 ms`** (`sel 568 / key 320`) | **`2,888 ms`** (`key 0.1 ms`) | **Hiro 快 `244 ms`（-7.8%）**：免 wrapper 跳数，选流快 `234 ms`、拿 Key 快 `121 ms` |
| ***Hotel California*** | **ALAC 24/192 (`245.0 MiB`)** | `5,907 ms` (`sel 803 / key 441`) | **`5,709 ms`** (`sel 574 / key 305`) | **`5,704 ms`** (`key 0.1 ms`) | **Hiro 快 `198 ms`（-3.4%）**：选流快 `229 ms`、拿 Key 快 `136 ms`，尾延迟 **`2.2 ms`** |

> **关键发现（可立刻落地的下一步优化）**：
> 在必须调用原生播放下发的 **2 首 Hi-Res** 曲目上，`AMDL Hiro` 已全面反超 `main`（合计快 `442 ms`）；5 首总耗时略多出的 `0.69 s` 全部来自 `amdl-hiro-port` 提交 `9bce0016` 对 3 首非 Hi-Res 曲目也强制调用 `subPlaybackDispatch`（未复用 `main` PR `#316` 的 `extendedAssetUrls` 零额外往返快路径）。若后续仅在 `extendedAssetUrls` 未覆盖目标音质（如 Hi-Res 24/96、24/192）时回退 `subPlaybackDispatch`，5 首标定总耗时预计可再降 `~1.05 s`，压进 **`~13.1 s`**，实现全曲目反超 `main`。

---

## 3. 运行时层代差：冷启动、空转资源与平台部署（QEMU → `native-lite` → `AMDL Hiro`）

| 指标 | G2：QEMU `wrapper-lite` | G3：`native-lite` v2 + `amdl` | **G4：`AMDL Hiro`（单进程纯 Go）** | 相比 G2 / G3 变化 |
| --- | ---: | ---: | ---: | --- |
| 外部进程 / 虚拟化 | QEMU VM + 256M ext4 镜像 | 外部兼容层（Android ELF 加载器） | **0 外部进程 / 0 虚拟化 / 0 ELF** | 彻底消除跨进程部署面 |
| 冷启动至就绪 P50 / P95 | `9,351 / 12,275 ms` *(DS923+)* | `3,066 / 3,317 ms` *(DS923+)* | **`49.7 / 59.5 ms`** *(10 轮实测)* | **快 188×（vs QEMU）/ ~62×（vs `native-lite`）** |
| 整机空转 30s RSS | `~253 MiB` *(18 + 235M)* | `~88 MiB` *(40 + 47M)* | **`34.7 → 47.1 MiB`** *(单进程全栈)* | **-81%（vs QEMU）/ -46% ~ -60%（vs G3）** |
| 空转 30s CPU | `0.99 s` *(仅 wrapper)* | `0.05 s` *(仅 wrapper)* | **`0.03 s`** *(含后端与协议栈)* | **省 33×（vs QEMU）** |
| 5 首 462 MiB 整机峰值 RSS | `326–335 MiB` | `223–244 MiB` | **`217 MiB`** *(单进程 `217 + 0M`)* | **全代最低整机峰值内存** |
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
