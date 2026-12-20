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
    "在浏览器中运行 AMDL，账号、设置与任务记录全部留在本地。",
    "在瀏覽器中運行 AMDL，帳號、設定與任務紀錄全部留在本機。",
    "ブラウザで AMDL を起動します。アカウントや設定はローカルに保存されます。",
    "Run AMDL directly in your browser with local-only data.",
  ],

  // Page 1 · Overview
  title: ["在浏览器里体验 AMDL", "在瀏覽器裡體驗 AMDL", "ブラウザで AMDL を試す", "Try AMDL in your browser"],
  lead1: [
    "无需安装即可运行完整桌面界面，启动前请先了解本地运行与加密连接方式。",
    "無需安裝即可運行完整桌面介面，啟動前請先了解本機運行與加密連線方式。",
    "インストール不要でデスクトップ版を体験できます。起動前に仕組みを確認してください。",
    "Run the full desktop UI without installing. Review how data and relays work first.",
  ],
  ovTitle1: ["完整桌面体验", "完整桌面體驗", "フルデスクトップ体験", "Full desktop interface"],
  ovBody1: [
    "直接搜索公开目录、浏览专辑与歌词，试听并体验全部交互细节。",
    "直接搜尋公開目錄、瀏覽專輯與歌詞，試聽並體驗全部互動細節。",
    "公開カタログの検索・閲覧・再生まで、デスクトップ版そのままの操作感です。",
    "Search the public catalog, browse albums and lyrics, and test the full UI.",
  ],
  ovTitle2: ["浏览器沙箱运行", "瀏覽器沙箱運行", "ブラウザ内サンドボックス", "Runs in browser sandbox"],
  ovBody2: [
    "界面与后端均编译为 WebAssembly，无需本地安装，关闭页面即停。",
    "介面與後端皆編譯為 WebAssembly，無需本機安裝，關閉分頁即停。",
    "UI とバックエンドは WebAssembly で動作し、タブを閉じると停止します。",
    "Both UI and backend run as WebAssembly locally and stop when you close the tab.",
  ],
  ovTitle3: ["公开目录免登录", "公開目錄免登入", "公開カタログはログイン不要", "No sign-in for catalog"],
  ovBody3: [
    "浏览目录无需账号；如需下载或访问资料库，可在应用内按需登录。",
    "瀏覽目錄無需帳號；如需下載或存取資料庫，可在應用內按需登入。",
    "カタログ閲覧はアカウント不要です。ダウンロード時のみアプリ内でログインします。",
    "Browse without an account; sign in inside the app only for downloads or library.",
  ],

  // Page 2 · Local & privacy
  privacyTitle: ["所有业务与数据留在本地", "所有業務與資料留在本機", "すべての処理とデータはローカル完結", "Everything runs and stays locally"],
  privacyLead: [
    "前端与后端都在当前浏览器沙箱运行，演示站点不接收任何账号或曲库数据。",
    "前端與後端皆在目前瀏覽器沙箱運行，演示站點不接收任何帳號或曲庫資料。",
    "すべての処理はブラウザ内で完結し、サイト側へアカウントや履歴は送信されません。",
    "Both UI and backend run in your browser sandbox; the host receives zero app data.",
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
    "設定や履歴は IndexedDB のみに保存され、設定からいつでも一括消去できます。",
    "Sessions, keys and history stay in IndexedDB and clear anytime in Settings.",
  ],
  privTitle2: ["成品直落磁盘", "成品直落磁碟", "音声は直接保存", "Direct file export"],
  privBody2: [
    "授权目录后直写硬盘，未授权按任务导出 ZIP，音轨不会写入浏览器库。",
    "授權目錄後直寫硬碟，未授權依任務匯出 ZIP，音軌不會寫入瀏覽器資料庫。",
    "許可フォルダへ直接保存（未許可時は ZIP 出力）し、音声は DB へ書きません。",
    "Tracks write straight to your folder or per-job ZIPs, never into IndexedDB.",
  ],
  privTitle3: ["无业务追踪", "無業務追蹤", "業務ログ収集なし", "No app telemetry"],
  privBody3: [
    "不采集账号、曲库与下载记录，零 Cookie，也不向站点上报运行状态。",
    "不蒐集帳號、曲庫與下載紀錄，零 Cookie，也不向站點回報執行狀態。",
    "アカウントや履歴は収集せず、Cookie も不要。稼働状況も送信しません。",
    "Zero cookies and no account, library or download telemetry of any kind.",
  ],

  // Page 3 · Encrypted relay
  relayTitle: ["中继只转发密文，无任何业务状态", "中繼只轉發密文，無任何業務狀態", "暗号文のみ中継、業務状態なし", "Zero-knowledge, stateless relay"],
  relayLead: [
    "受浏览器跨域限制，控制请求经 Wisp 转发密文，音轨与封面仍直连 CDN。",
    "受瀏覽器跨來源限制，控制請求經 Wisp 轉發密文，音軌與封面仍直連 CDN。",
    "CORS 制約のため制御通信のみ Wisp で暗号転送し、音声と画像は CDN へ直結します。",
    "Control traffic tunnels encrypted bytes over Wisp; audio and art fetch directly.",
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
    "TLS 在 WASM 内直连 Apple 根证书，中继无法读取密码、Token 或密钥。",
    "TLS 在 WASM 內直連 Apple 根憑證，中繼無法讀取密碼、Token 或金鑰。",
    "TLS 終端はブラウザ内で完結し、中継はパスワードや Token・鍵を読めません。",
    "TLS terminates inside WebAssembly; the relay cannot read passwords or tokens.",
  ],
  relayTitle2: ["无状态边缘转发", "無狀態邊緣轉發", "ステートレス・保存なし", "Stateless edge worker"],
  relayBody2: [
    "纯内存转发无数据库与日志存储，仅做单连接 24 并发与 120 秒空闲限流。",
    "純記憶體轉發無資料庫與日誌儲存，僅做單連線 24 並發與 120 秒閒置限流。",
    "DB・KV・ログなしの純メモリ転送で、24 並列・120 秒無通信で切断します。",
    "No DO, KV or DB storage; only per-socket limits (24 streams, 120 s idle).",
  ],
  relayTitle3: ["白名单与自建中继", "白名單與自建中繼", "宛先制限と自前リレー", "Allowlist & custom relay"],
  relayBody3: [
    "出口仅放行白名单域名（默认 %），支持在设置中换用自建 wss://。",
    "出口僅放行白名單網域（預設 %），支援在設定中換用自建 wss://。",
    "宛先は許可リスト（既定 %）のみ。設定で自前 wss:// に切替可能です。",
    "Outbound allows only allowlisted hosts (default %), or your own wss:// relay.",
  ],

  // Page 4 · Hosting & launch
  deployTitle: ["开源透明，准备启动", "開源透明，準備啟動", "オープンソースで透明、起動準備完了", "Open source & ready to launch"],
  deployLead: [
    "演示站与公共中继部署于 Cloudflare 边缘网络，全部源码公开且支持自行托管。",
    "演示站與公共中繼部署於 Cloudflare 邊緣網路，全部原始碼公開且支援自行託管。",
    "デモサイトと公開リレーは Cloudflare エッジ稼働、全ソース公開で自前構築可能です。",
    "Hosted on Cloudflare edge with fully open source code ready to self-host.",
  ],
  depTitle1: ["Cloudflare 边缘托管", "Cloudflare 邊緣託管", "Cloudflare エッジ配信", "Cloudflare edge hosting"],
  depBody1: [
    "仅分发静态包与无状态同源 /wisp/ 密文转发，无任何 Apple 代理接口。",
    "僅分發靜態包與無狀態同源 /wisp/ 密文轉發，無任何 Apple 代理介面。",
    "静的配信とステートレスな同一オリジン /wisp/ 転送のみで Apple 代理はありません。",
    "Serves static builds and stateless /wisp/ forwarding with zero Apple proxy.",
  ],
  depTitle2: ["远程解密默认关闭", "遠端解密預設關閉", "リモート復号は既定オフ", "Remote wrapper off by default"],
  depBody2: [
    "仅在你手动填写远程 Wrapper 地址与密钥后启用，并由浏览器直连该节点。",
    "僅在你手動填寫遠端 Wrapper 位址與金鑰後啟用，並由瀏覽器直連該節點。",
    "設定で Wrapper の URL と鍵を入力した場合のみ有効になり、ブラウザから直結します。",
    "Only active if you configure your own Wrapper URL and token, connected directly.",
  ],
  depTitle2Proxy: ["共享演示解密代理", "共享示範解密代理", "共有デモ用復号プロキシ", "Shared demo decrypt proxy"],
  depBody2Proxy: [
    "默认预填限流演示代理（%），不经过账号密钥，可随时在设置中关闭或替换。",
    "預設預填限流示範代理（%），不經帳號金鑰，可隨時在設定中關閉或替換。",
    "レート制限付きデモ代理（%）を既定設定。設定でいつでも無効化・変更できます。",
    "Pre-filled with rate-limited proxy (%) so you can try playback; disable or swap anytime.",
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
  confirm: ["删除所有版本共用的账号、设置和任务记录？已导出的文件会保留。", "刪除所有版本共用的帳號、設定和任務記錄？已匯出的檔案會保留。", "全バージョン共通のアカウント、設定、履歴を削除しますか？保存済みのファイルは残ります。", "Delete accounts, settings and history shared by all builds? Exported files are kept."],
  confirmSelfHosted: ["清除此浏览器中保存的账号、设置和任务记录？已导出的文件会保留。", "清除此瀏覽器中儲存的帳號、設定和任務紀錄？已匯出的檔案會保留。", "このブラウザに保存されたアカウント、設定、履歴を消去しますか？保存済みのファイルは残ります。", "Clear accounts, settings and history stored in this browser? Exported files are kept."],
  blocked: ["请先关闭正在运行 AMDL 的其他标签页，再重试。", "請先關閉正在執行 AMDL 的其他分頁，再重試。", "AMDL を実行中の他のタブを閉じてから再試行してください。", "Close the other AMDL tab and try again."],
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

export function translator(index) {
  const safe = index >= 0 && index < locales.length ? index : 3;
  return (key, arg) => strings[key][safe].replace("%", arg ?? "");
}

const browserIndex = pickLocale(
  (typeof document !== "undefined" && document.documentElement?.lang)
  || (typeof navigator !== "undefined" && navigator.language)
  || "en"
);
export const t = translator(browserIndex);
