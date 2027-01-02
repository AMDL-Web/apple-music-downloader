export const locales = ["zh-Hans", "zh-Hant", "ja", "en"];

const strings = {
  // Eyebrows & navigation
  eyebrow1: ["步骤 1 / 4 · 概览", "步驟 1 / 4 · 概覽", "ステップ 1 / 4 · 概要", "Step 1 of 4 · Overview"],
  eyebrow2: ["步骤 2 / 4 · 本地与隐私", "步驟 2 / 4 · 本機與隱私", "ステップ 2 / 4 · ローカルとプライバシー", "Step 2 of 4 · Local & privacy"],
  eyebrow3: ["步骤 3 / 4 · 加密中继", "步驟 3 / 4 · 加密中繼", "ステップ 3 / 4 · 暗号化リレー", "Step 3 of 4 · Encrypted relay"],
  eyebrow4: ["步骤 4 / 4 · 部署与启动", "步驟 4 / 4 · 部署與啟動", "ステップ 4 / 4 · デプロイと起動", "Step 4 of 4 · Hosting & launch"],
  tabOverview: ["概览", "概覽", "概要", "Overview"],
  tabPrivacy: ["本地与隐私", "本機與隱私", "ローカルとプライバシー", "Local & privacy"],
  tabRelay: ["加密中继", "加密中繼", "暗号化リレー", "Encrypted relay"],
  tabDeploy: ["部署与启动", "部署與啟動", "デプロイと起動", "Hosting & launch"],
  prev: ["上一步", "上一步", "戻る", "Back"],
  next: ["下一步", "下一步", "次へ", "Continue"],
  github: ["前往 GitHub", "前往 GitHub", "GitHub へ", "GitHub"],
  pagerLabel: ["引导步骤", "引導步驟", "案内ステップ", "Onboarding steps"],

  // Self-hosted single-step launch
  selfHostedTitle: ["AMDL", "AMDL", "AMDL", "AMDL"],
  selfHostedLead: [
    "在浏览器中运行 AMDL，账号与数据全部留在本地。",
    "在瀏覽器中運行 AMDL，帳號與資料全部留在本機。",
    "ブラウザで AMDL を起動。アカウントとデータはローカル完結。",
    "Run AMDL directly in your browser with local-only data.",
  ],

  // Social preview metadata (Open Graph / Twitter Card)
  ogDemoTitle: [
    "AMDL Demo — 在浏览器里体验 AMDL",
    "AMDL Demo — 在瀏覽器裡體驗 AMDL",
    "AMDL Demo — ブラウザで AMDL を試す",
    "AMDL Demo — Try AMDL in your browser",
  ],
  ogDemoDesc: [
    "免安装，在浏览器内通过 WebAssembly 运行完整 AMDL 桌面界面：支持无损听歌、MV 播放与下载，数据纯本地留存。",
    "免安裝，在瀏覽器內透過 WebAssembly 運行完整 AMDL 桌面介面：支援無損聽歌、MV 播放與下載，資料純本機留存。",
    "インストール不要。WebAssembly で完全な AMDL デスクトップ UI をブラウザ実行。ロスレス再生・MV・ダウンロードに対応、データはローカル完結。",
    "Run the full AMDL desktop UI in your browser via WebAssembly — zero install, lossless & MV playback, downloads, and local-only data.",
  ],
  ogDemoAlt: [
    "AMDL Demo 预览卡片：在浏览器里免安装运行纯本地双 WebAssembly 架构的 AMDL。",
    "AMDL Demo 預覽卡片：在瀏覽器裡免安裝運行純本機雙 WebAssembly 架構的 AMDL。",
    "AMDL Demo プレビューカード：ローカル完結の WebAssembly 構成でブラウザ上から AMDL を体験。",
    "AMDL Demo preview card: try the full AMDL desktop UI in your browser via WebAssembly with local-only data.",
  ],
  ogSelfHostedDesc: [
    "在浏览器中通过 WebAssembly 运行 AMDL，免安装，账号与下载数据全部留在本地。",
    "在瀏覽器中透過 WebAssembly 運行 AMDL，免安裝，帳號與下載資料全部留在本機。",
    "インストール不要でブラウザ上から AMDL を起動。アカウントとデータはすべてローカル完結。",
    "Run AMDL directly in your browser via WebAssembly — zero install and local-only data.",
  ],
  ogSelfHostedAlt: [
    "AMDL 网页版：在浏览器里运行的纯本地 WebAssembly 应用。",
    "AMDL 網頁版：在瀏覽器裡運行的純本機 WebAssembly 應用。",
    "AMDL Web アプリ：ローカル完結でブラウザ上から動作する WebAssembly アプリ。",
    "AMDL browser app running locally in WebAssembly.",
  ],

  // Page 1 · Overview
  title: ["在浏览器里体验 AMDL", "在瀏覽器裡體驗 AMDL", "ブラウザで AMDL を試す", "Try AMDL in your browser"],
  lead1: [
    "免安装体验完整桌面界面，启动前先了解本地运行与加密连接。",
    "免安裝體驗完整桌面介面，啟動前先了解本機運行與加密連線。",
    "インストール不要でデスクトップ版を体験。先に仕組みを確認。",
    "Run the full desktop UI without installing. Review data & relay first.",
  ],
  ovTitle1: ["完整桌面体验", "完整桌面體驗", "フルデスクトップ体験", "Full desktop interface"],
  ovBody1: [
    "搜索公开目录、浏览专辑与歌词，听无损、播 MV 并体验全部交互。",
    "搜尋公開目錄、瀏覽專輯與歌詞，聽無損、播 MV 並體驗全部互動。",
    "公開カタログの検索・閲覧に加え、ロスレス再生や MV までそのまま体験できます。",
    "Search the catalog, browse albums and lyrics, play lossless & MVs, and test the UI.",
  ],
  ovTitle2: ["浏览器沙箱运行", "瀏覽器沙箱運行", "ブラウザ内サンドボックス", "Runs in browser sandbox"],
  ovBody2: [
    "前后端均编译为 WebAssembly，免安装，关闭标签页即停。",
    "前後端皆編譯為 WebAssembly，免安裝，關閉分頁即停。",
    "UI・バックエンドとも WebAssembly 動作。タブを閉じると停止。",
    "UI and backend run in WebAssembly and stop when you close the tab.",
  ],
  ovTitle3: ["公开目录免登录", "公開目錄免登入", "公開カタログはログイン不要", "No sign-in for catalog"],
  ovBody3: [
    "浏览目录无需账号，下载或访问资料库时再按需登录。",
    "瀏覽目錄無需帳號，下載或存取資料庫時再按需登入。",
    "閲覧はアカウント不要。ダウンロード時のみアプリ内でログイン。",
    "Browse freely; sign in inside the app only for downloads or library.",
  ],
  ovTitle3Proxy: ["免登录即刻体验", "免登入即刻體驗", "ログイン不要ですぐ体験", "No sign-in needed to try"],
  ovBody3Proxy: [
    "已接共享演示后端，听歌、播 MV 与下载均可直用；个人资料库再登录。",
    "已接共享示範後端，聽歌、播 MV 與下載皆可直用；個人資料庫再登入。",
    "共有デモバックエンド接続済み。再生・MV・保存はそのまま利用可能。",
    "Shared demo backend pre-connected for music, MVs & downloads; sign in for library.",
  ],

  // Page 2 · Local & privacy
  privacyTitle: ["所有业务与数据留在本地", "所有業務與資料留在本機", "すべての処理とデータはローカル完結", "Everything runs and stays locally"],
  privacyLead: [
    "前后端都在浏览器沙箱内运行，站点不接收任何账号或曲库数据。",
    "前後端皆在瀏覽器沙箱內運行，站點不接收任何帳號或曲庫資料。",
    "処理はブラウザ内で完結し、サイトへアカウントや履歴は送信しません。",
    "Everything runs in your browser sandbox; the host sees zero app data.",
  ],
  diagLocalBadge: ["当前浏览器 · 本地沙箱", "目前瀏覽器 · 本機沙箱", "ブラウザ内ローカルサンドボックス", "Browser · Local sandbox"],
  diagLocalTag: ["数据不离开设备", "資料不離開裝置", "端末外へ送信なし", "Stays on device"],
  diagUI: ["前端 UI", "前端 UI", "UI", "UI"],
  diagWorker: ["Worker 后端", "Worker 後端", "Worker バックエンド", "Worker backend"],
  diagLocalStore: ["IndexedDB / 磁盘", "IndexedDB / 磁碟", "IndexedDB / 端末", "IndexedDB / Disk"],
  diagSiteBadge: ["托管站点 · %", "託管站點 · %", "配信サイト · %", "Host · %"],
  diagSiteTag: ["仅分发静态程序包", "僅分發靜態程式包", "静的配信のみ", "Static assets only"],
  diagWorkers: ["Cloudflare Workers", "Cloudflare Workers", "Cloudflare Workers", "Cloudflare Workers"],
  diagBundle: ["不可变 WASM 构建包", "不可變 WASM 建置包", "不変 WASM ビルド", "Immutable WASM bundle"],
  privTitle1: ["纯本地存储", "純本機儲存", "ローカル保存のみ", "Local storage only"],
  privBody1: [
    "会话、密钥与队列仅存 IndexedDB，随时可在设置中一键清除。",
    "工作階段、金鑰與佇列僅存 IndexedDB，隨時可在設定中一鍵清除。",
    "設定や履歴は IndexedDB のみに保存、設定からいつでも消去可能。",
    "Sessions, keys and history stay in IndexedDB; clear anytime in Settings.",
  ],
  privTitle2: ["成品直落磁盘", "成品直落磁碟", "音声は直接保存", "Direct file export"],
  privBody2: [
    "授权目录直写硬盘，否则按任务导出 ZIP，音轨不入库。",
    "授權目錄直寫硬碟，否則依任務匯出 ZIP，音軌不入庫。",
    "許可フォルダへ直接保存（未許可時は ZIP）、音声は DB 非保存。",
    "Writes directly to your folder or per-job ZIPs, never into IndexedDB.",
  ],
  privTitle3: ["无业务追踪", "無業務追蹤", "業務ログ収集なし", "No app telemetry"],
  privBody3: [
    "零 Cookie，不采集账号、曲库与下载记录，不上报运行状态。",
    "零 Cookie，不蒐集帳號、曲庫與下載紀錄，不上報執行狀態。",
    "Cookie なし。アカウント・履歴・稼働状況はいずれも収集しません。",
    "Zero cookies and no account, library or download telemetry.",
  ],

  // Page 3 · Encrypted relay
  relayTitle: ["中继只转发密文，无任何业务状态", "中繼只轉發密文，無任何業務狀態", "暗号文のみ中継、業務状態なし", "Zero-knowledge, stateless relay"],
  relayLead: [
    "受跨域限制，控制请求经 Wisp 转发密文，音轨与封面直连 CDN。",
    "受跨來源限制，控制請求經 Wisp 轉發密文，音軌與封面直連 CDN。",
    "CORS 制約のため制御通信のみ Wisp 経由、音声と画像は CDN 直結。",
    "Control traffic tunnels over Wisp; audio and art fetch directly.",
  ],
  diagControlBadge: ["控制面 · 端到端 TLS 密文", "控制面 · 端對端 TLS 密文", "制御面 · E2E TLS 暗号文", "Control plane · E2E TLS"],
  diagControlTag: ["中继不可解密", "中繼無法解密", "復号不可", "Blind forward"],
  diagWasmBackend: ["WASM 后端", "WASM 後端", "WASM バックエンド", "WASM backend"],
  diagRelayNode: ["同源 /wisp/", "同源 /wisp/", "同一オリジン /wisp/", "Same-origin /wisp/"],
  diagApple: ["Apple API :443", "Apple API :443", "Apple API :443", "Apple API :443"],
  diagMediaBadge: ["媒体面 · 浏览器 HTTPS 直连", "媒體面 · 瀏覽器 HTTPS 直連", "メディア面 · HTTPS 直接接続", "Media plane · Direct HTTPS"],
  diagMediaTag: ["绕过中继", "繞過中繼", "リレー経由なし", "Bypasses relay"],
  diagFetch: ["浏览器 fetch()", "瀏覽器 fetch()", "ブラウザ fetch()", "Browser fetch()"],
  diagCDN: ["Apple 媒体 CDN", "Apple 媒體 CDN", "Apple メディア CDN", "Apple Media CDN"],
  relayTitle1: ["端到端加密", "端對端加密", "エンドツーエンド暗号化", "End-to-end TLS"],
  relayBody1: [
    "TLS 在 WASM 内直连 Apple 根证书，中继无法读取密码与密钥。",
    "TLS 在 WASM 內直連 Apple 根憑證，中繼無法讀取密碼與金鑰。",
    "TLS はブラウザ内で終端し、中継はパスワードや鍵を読めません。",
    "TLS terminates in WebAssembly; the relay cannot read secrets.",
  ],
  relayTitle2: ["无状态边缘转发", "無狀態邊緣轉發", "ステートレス・保存なし", "Stateless edge worker"],
  relayBody2: [
    "纯内存转发，无库无日志，仅限单连接 24 并发与 120 秒空闲。",
    "純記憶體轉發，無庫無日誌，僅限單連線 24 並發與 120 秒閒置。",
    "DB・KV・ログなしの純メモリ転送（24 並列・120 秒無通信切断）。",
    "No DO, KV or DB storage; only 24 streams and 120 s idle limits.",
  ],
  relayTitle3: ["白名单与自建中继", "白名單與自建中繼", "宛先制限と自前リレー", "Allowlist & custom relay"],
  relayBody3: [
    "仅放行白名单域名（%），可在设置中更换自建 wss://。",
    "僅放行白名單網域（%），可在設定中更換自建 wss://。",
    "許可リスト（%）のみ接続。設定で自前 wss:// に切替可能。",
    "Allowlisted hosts only (%), or switch to your own wss:// relay.",
  ],

  // Page 4 · Hosting & launch
  deployTitle: ["开源透明，准备启动", "開源透明，準備啟動", "オープンソースで透明、起動準備完了", "Open source & ready to launch"],
  deployLead: [
    "部署于 Cloudflare 边缘网络，全部源码公开且支持自行托管。",
    "部署於 Cloudflare 邊緣網路，全部原始碼公開且支援自行託管。",
    "Cloudflare エッジで稼働。全ソース公開で自前構築も可能です。",
    "Hosted on Cloudflare edge, open source and ready to self-host.",
  ],
  depTitle1: ["Cloudflare 边缘托管", "Cloudflare 邊緣託管", "Cloudflare エッジ配信", "Cloudflare edge hosting"],
  depBody1: [
    "仅分发静态包与无状态 /wisp/ 密文转发，无 Apple 代理接口。",
    "僅分發靜態包與無狀態 /wisp/ 密文轉發，無 Apple 代理介面。",
    "静的配信と無状態 /wisp/ 転送のみで、Apple 代理はありません。",
    "Serves static builds and stateless /wisp/ relay, zero Apple proxy.",
  ],
  depTitle2: ["远程解密后端默认关闭", "遠端解密後端預設關閉", "リモート復号バックエンドは既定オフ", "Remote decryption backend off by default"],
  depBody2: [
    "仅在填写远程解密后端地址与密钥后启用，由浏览器直连。",
    "僅在填寫遠端解密後端位址與金鑰後啟用，由瀏覽器直連。",
    "設定でバックエンド URL と鍵を入力したときのみ直接接続します。",
    "Active only if you enter a backend URL and token, connected directly.",
  ],
  depTitle2Proxy: ["共享演示解密后端", "共享示範解密後端", "共有デモ用復号バックエンド", "Shared demo decryption backend"],
  depBody2Proxy: [
    "默认接入限流后端 %，免登录可听无损、播 MV 与下载，可在设置关闭。",
    "預設接入限流後端 %，免登入可聽無損、播 MV 與下載，可在設定關閉。",
    "制限付き % に既定接続。ログイン不要で再生・MV・保存が可能（設定で解除可）。",
    "Uses rate-limited % for sign-in-free playback, MVs & downloads; toggle in Settings.",
  ],
  linkRepo: ["主仓库源码", "主儲存庫原始碼", "リポジトリ", "Repository"],
  linkWisp: ["Wisp 中继源码", "Wisp 中繼原始碼", "Wisp リレー", "Wisp relay"],
  linkDemo: ["边缘模板源码", "邊緣模板原始碼", "エッジテンプレート", "Edge template"],

  // Build picker & launcher states
  choose: ["选择版本", "選擇版本", "バージョンを選択", "Choose a version"],
  stable: ["正式版", "正式版", "安定版", "Stable"],
  rc: ["候选版", "候選版", "候補版", "RC"],
  main: ["开发版", "開發版", "開発版", "Development"],
  history: ["历史版本", "歷史版本", "以前のバージョン", "Older builds"],
  start: ["下载并启动", "下載並啟動", "ダウンロードして起動", "Download & start"],
  updateStart: ["更新并启动", "更新並啟動", "更新して起動", "Update & start"],
  size: ["首次需下载约 % MB 的 WebAssembly 模块", "首次需下載約 % MB 的 WebAssembly 模組", "初回は約 % MB の WebAssembly をダウンロード", "First download: about % MB of WebAssembly"],
  cached: ["已缓存在此浏览器", "已快取在此瀏覽器", "このブラウザに保存済み", "Cached in this browser"],
  open: ["启动", "啟動", "起動", "Start"],
  loading: ["正在启动", "正在啟動", "起動中", "Starting"],
  download: ["正在下载", "正在下載", "ダウンロード中", "Downloading"],
  update: ["有新版本：%", "有新版本：%", "新しいバージョン：%", "Update available: %"],
  missing: ["指定版本不可用，请重新选择。", "指定版本無法使用，請重新選擇。", "指定したバージョンを選び直してください。", "Build unavailable. Choose another version."],
  failed: ["无法启动，请重试或选择其他版本。", "無法啟動，請重試或選擇其他版本。", "起動できません。再試行するか別のバージョンを選択してください。", "Could not start. Retry or choose another build."],
  retry: ["重试", "重試", "再試行", "Retry"],
  wisp: ["自定义 Wisp", "自訂 Wisp", "カスタム Wisp", "Custom Wisp"],
  default: ["内置 Wisp", "內建 Wisp", "内蔵 Wisp", "Built-in Wisp"],
  wispOff: ["无 Wisp", "無 Wisp", "Wisp なし", "No Wisp"],
  dbDefault: ["默认数据库", "預設資料庫", "既定データベース", "Default database"],
  dbProfile: ["数据库", "資料庫", "データベース", "Database"],
  dbNew: ["新建空白数据库", "新建空白資料庫", "新しい空データベース", "New blank database"],
  confirm: ["删除所有版本共用的账号、设置和任务记录？已导出的文件会保留。", "刪除所有版本共用的帳號、設定和任務記錄？已匯出的檔案會保留。", "全バージョン共通のアカウント、設定、履歴を削除しますか？保存済みのファイルは残ります。", "Delete accounts, settings and history shared by all builds? Exported files are kept."],
  confirmSelfHosted: ["清除此浏览器中保存的账号、设置和任务记录？已导出的文件会保留。", "清除此瀏覽器中儲存的帳號、設定和任務紀錄？已匯出的檔案會保留。", "このブラウザに保存されたアカウント、設定、履歴を消去しますか？保存済みのファイルは残ります。", "Clear accounts, settings and history stored in this browser? Exported files are kept."],
  blocked: ["请先关闭正在运行 AMDL 的其他标签页，再重试。", "請先關閉正在執行 AMDL 的其他分頁，再重試。", "AMDL を実行中の他のタブを閉じてから再試行してください。", "Close the other AMDL tab and try again."],
};

// A protected wrapper has a separate session from the local Apple account.
const sessionStrings = {
  selfHostedLead: [
    "应用在浏览器中运行，仅使用防滥用会话 Cookie，不跟踪你。",
    "應用程式在瀏覽器中執行，僅使用防濫用工作階段 Cookie，不追蹤你。",
    "ブラウザで動作し、追跡せず、不正利用防止のみにセッション Cookie を使用します。",
    "No tracking cookies. A single session cookie helps prevent abuse.",
  ],
  privacyTitle: ["账号与曲库留在本地", "帳號與曲庫留在本機", "アカウントとライブラリは端末内に保存", "Your account and library stay local"],
  privacyLead: [
    "应用在浏览器中运行，Cloudflare Turnstile 验证演示访问。",
    "應用程式在瀏覽器中執行，Cloudflare Turnstile 驗證示範存取。",
    "ブラウザで動作し、Cloudflare Turnstile がデモへのアクセスを確認します。",
    "AMDL runs in your browser. Cloudflare Turnstile checks demo access.",
  ],
  diagLocalTag: ["本地存储", "本機儲存", "端末内に保存", "Local storage"],
  diagSiteTag: ["程序分发与访问验证", "程式分發與存取驗證", "配信とアクセス確認", "App delivery and verification"],
  privTitle1: ["浏览器存储", "瀏覽器儲存", "ブラウザ内の保存領域", "Browser storage"],
  privBody1: [
    "设置与队列保存在 IndexedDB，可随时在设置中清除。",
    "設定與佇列儲存在 IndexedDB，可隨時在設定中清除。",
    "設定やキューは IndexedDB に保存され、設定からいつでも消去できます。",
    "Preferences and queues stay in IndexedDB. Clear them anytime in Settings.",
  ],
  privTitle3: ["无跟踪 Cookie", "無追蹤 Cookie", "追跡用 Cookie は不使用", "No tracking cookies"],
  privBody3: [
    "仅使用一个会话 Cookie 防止演示服务被滥用。",
    "僅使用一個工作階段 Cookie 防止示範服務遭濫用。",
    "デモの不正利用を防ぐためにのみセッション Cookie を使用します。",
    "One session cookie helps prevent abuse of the demo.",
  ],
  depBody1: [
    "分发程序包，通过 Turnstile 验证访问，并提供 /wisp/ 加密中继。",
    "分發程式包，透過 Turnstile 驗證存取，並提供 /wisp/ 加密中繼。",
    "アプリ配信、Turnstile による確認、暗号化した /wisp/ 中継を提供します。",
    "Delivers the app, verifies access with Turnstile and relays encrypted traffic.",
  ],
  verifySession: ["请验证以继续使用演示", "請驗證以繼續使用示範", "デモを続けるには認証してください", "Verify to continue using the demo"],
};

export function pickLocale(raw) {
  if (!raw || typeof raw !== "string") return 3;
  // Parse Accept-Language / navigator.language in preference order.
  for (const part of raw.split(",")) {
    const tag = part.split(";")[0].trim().toLowerCase();
    if (!tag) continue;
    if (tag.startsWith("zh")) return /hant|tw|hk|mo/.test(tag) ? 1 : 0;
    if (tag.startsWith("ja")) return 2;
    if (tag.startsWith("en")) return 3;
  }
  return 3;
}

export function translator(index, demoSession = false) {
  const safe = index >= 0 && index < locales.length ? index : 3;
  const copy = demoSession ? { ...strings, ...sessionStrings } : strings;
  return (key, arg) => copy[key][safe].replace("%", arg ?? "");
}

const browserIndex = pickLocale(
  (typeof document !== "undefined" && document.documentElement?.lang)
  || (typeof navigator !== "undefined" && navigator.language)
  || "en"
);
export const t = translator(browserIndex);
