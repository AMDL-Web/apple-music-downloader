package locales

import "fmt"

func pickLang(en, zhHans, zhHant, ja string) string {
	switch Current() {
	case "zh-Hans":
		return zhHans
	case "zh-Hant":
		return zhHant
	case "ja":
		return ja
	default:
		return en
	}
}

func AccountManageDevicesEllipsis() string {
	return pickLang("Manage Devices…", "管理设备…", "管理裝置…", "デバイスを管理…")
}

func AccountManageDevices() string {
	return pickLang("Manage Devices", "管理设备", "管理裝置", "デバイスを管理")
}

func AccountManageDevicesFor(name string) string {
	return fmt.Sprintf(pickLang(
		"Manage devices for %s",
		"管理 %s 的设备",
		"管理 %s 的裝置",
		"%s のデバイスを管理",
	), name)
}

func AccountStatusDeviceLimit() string {
	return pickLang("Device limit", "设备已达上限", "裝置已達上限", "デバイス上限")
}

func SidebarAccountDeviceLimit() string {
	return pickLang("Device limit reached", "设备已达上限", "裝置已達上限", "デバイス上限")
}

func AccountNoticeDeviceLimit() string {
	return pickLang(
		"10-device limit reached (3058). Open Manage Devices to unbind an unused device.",
		"已达 10 台设备上限（3058），请点「管理设备」解绑旧设备。",
		"已達 10 台裝置上限（3058），請點「管理裝置」解除舊裝置。",
		"10 台の上限（3058）に到達。「デバイスを管理」から不要な端末を解除してください。",
	)
}

func AccountNoticeNeedsLogin() string {
	return pickLang(
		"Session rejected (expired or 10-device limit). Sign in again or open Manage Devices.",
		"授权被拒（可能过期或满 10 台设备），请重新登录或点「管理设备」解绑旧设备。",
		"授權被拒（可能過期或滿 10 台裝置），請重新登入或點「管理裝置」解除舊裝置。",
		"認証が拒否されました（期限切れ／10 台上限）。再ログインか「デバイスを管理」をお試しください。",
	)
}

func DownloadErrDeviceLimit(account string) string {
	if account != "" {
		return fmt.Sprintf(pickLang(
			"%s reached Apple's 10-device limit (3058). Open Settings → Account → Manage Devices to unbind an unused device.",
			"%s 已达 Apple ID 10 台设备上限（3058），请前往设置 → 账号点击「管理设备」删除不再使用的设备",
			"%s 已達 Apple ID 10 台裝置上限（3058），請前往設定 → 帳號點擊「管理裝置」移除未使用的裝置",
			"%s はデバイス上限（10 台・3058）に達しました。「設定 → アカウント → デバイスを管理」から不要なデバイスを解除してください",
		), account)
	}
	return pickLang(
		"Apple ID reached the 10-device limit (3058). Open Settings → Account → Manage Devices to unbind an unused device.",
		"Apple ID 已达 10 台设备上限（3058），请前往设置 → 账号点击「管理设备」删除不再使用的设备",
		"Apple ID 已達 10 台裝置上限（3058），請前往設定 → 帳號點擊「管理裝置」移除未使用的裝置",
		"Apple ID のデバイス上限（10 台・3058）に達しました。「設定 → アカウント → デバイスを管理」から不要なデバイスを解除してください",
	)
}

func DownloadErrSessionExpired(account string) string {
	if account != "" {
		return fmt.Sprintf(pickLang(
			"%s session expired or hit the 10-device limit. Open Settings → Account to sign in again or unbind an unused device in Manage Devices.",
			"%s 授权已失效或已达 10 台设备上限，请前往设置 → 账号重新登录，或点「管理设备」删除不再使用的设备",
			"%s 授權已失效或已達 10 台裝置上限，請前往設定 → 帳號重新登入，或點「管理裝置」移除未使用的裝置",
			"%s の認証が失効したかデバイス上限（10 台）に達しました。「設定 → アカウント」で再ログインするか「デバイスを管理」で不要なデバイスを解除してください",
		), account)
	}
	return pickLang(
		"Apple ID session expired or hit the 10-device limit. Open Settings → Account to sign in again or unbind an unused device in Manage Devices.",
		"Apple ID 授权已失效或已达 10 台设备上限，请前往设置 → 账号重新登录，或点「管理设备」删除不再使用的设备",
		"Apple ID 授權已失效或已達 10 台裝置上限，請前往設定 → 帳號重新登入，或點「管理裝置」移除未使用的裝置",
		"Apple ID の認証が失効したかデバイス上限（10 台）に達しました。「設定 → アカウント」で再ログインするか「デバイスを管理」で不要なデバイスを解除してください",
	)
}

func AccountDevicesTitle(name string) string {
	return fmt.Sprintf(pickLang(
		"Authorized Devices — %s",
		"已授权设备 — %s",
		"已授權裝置 — %s",
		"認証済みデバイス — %s",
	), name)
}

func AccountDevicesSummary(total, limit int) string {
	return fmt.Sprintf(pickLang(
		"%d / %d device slots used — unbinding frees a slot immediately.",
		"已用 %d / %d 个设备槽位，解绑旧设备立即释放。",
		"已用 %d / %d 個裝置槽位，解除舊裝置立即釋放。",
		"デバイス枠 %d / %d 使用中。解除すると即時に空きます。",
	), total, limit)
}

func AccountDevicesLoading() string {
	return pickLang("Loading devices…", "正在读取设备列表…", "正在讀取裝置列表…", "デバイスを読み込み中…")
}

func AccountDevicesEmpty() string {
	return pickLang("No bound devices reported.", "未查询到已绑定设备。", "未查詢到已綁定裝置。", "関連付けられたデバイスはありません。")
}

func AccountDevicesReauthRequired() string {
	return pickLang(
		"Apple requires a fresh sign-in to manage devices; list reopens after.",
		"Apple 要求重新登录后方可管理设备，验证后将自动打开列表。",
		"Apple 要求重新登入後方可管理裝置，驗證後將自動開啟列表。",
		"デバイス管理には再認証が必要です。完了後に一覧が自動で開きます。",
	)
}

func AccountReauthAction() string {
	return pickLang("Re-authenticate & open devices", "重新登录并打开设备列表", "重新登入並開啟裝置列表", "再認証して一覧を開く")
}

func AccountDeviceCurrent() string {
	return pickLang("This Device", "当前设备", "目前裝置", "このデバイス")
}

func AccountDeviceLocked(days string) string {
	if days != "" {
		return fmt.Sprintf(pickLang("Locked (%s d)", "锁定中（余 %s 天）", "鎖定中（餘 %s 天）", "ロック中（残 %s 日）"), days)
	}
	return pickLang("Locked", "锁定中", "鎖定中", "ロック中")
}

func AccountDeviceUnbind() string {
	return pickLang("Unbind", "解绑", "解除綁定", "解除")
}

func AccountDeviceUnbinding() string {
	return pickLang("Unbinding…", "解绑中…", "解除中…", "解除中…")
}

func AccountDeviceRemovedNotice(name string) string {
	return fmt.Sprintf(pickLang("Unbound device %s.", "已解绑设备 %s。", "已解除綁定裝置 %s。", "デバイス %s を解除しました。"), name)
}

func AccountDeviceRemoveFailed(reason string) string {
	return fmt.Sprintf(pickLang("Couldn't unbind device: %s", "无法解绑设备：%s", "無法解除綁定裝置：%s", "デバイスを解除できませんでした: %s"), reason)
}

func AccountSubActive() string {
	return pickLang("Subscribed", "已订阅", "已訂閱", "登録中")
}

func AccountSubInactive() string {
	return pickLang("No Subscription", "未订阅", "未訂閱", "未登録")
}

func AccountSubExpired() string {
	return pickLang("Sub Expired", "订阅已过期", "訂閱已過期", "期限切れ")
}

func AccountSubExpiresTip(date string) string {
	return fmt.Sprintf(pickLang("Apple Music subscription active until %s", "Apple Music 订阅有效期至 %s", "Apple Music 訂閱有效期限至 %s", "Apple Music サブスクリプション有効期限: %s"), date)
}

func LoginErrSessionExpired() string {
	return pickLang(
		"Your Apple ID session expired. Sign in again to refresh it.",
		"Apple ID 会话已过期，请重新登录以刷新授权。",
		"Apple ID 工作階段已過期，請重新登入以重新整理授權。",
		"Apple ID のセッション期限が切れました。再度サインインしてください。",
	)
}

func LoginErrDeviceLimit() string {
	return pickLang(
		"This Apple ID reached Apple's 10-device limit (3058). Open Manage Devices to unbind an older device.",
		"该 Apple ID 已达苹果 10 台设备上限（3058），请打开「管理设备」解绑旧设备。",
		"此 Apple ID 已達蘋果 10 台裝置上限（3058），請開啟「管理裝置」解除舊裝置。",
		"この Apple ID は上限（10 台・3058）に達しています。「デバイスを管理」から古いデバイスを解除してください。",
	)
}

func ActionRefresh() string {
	return pickLang("Refresh", "刷新", "重新整理", "更新")
}

func FieldOptHEBinaural() string {
	return pickLang("HE-AAC binaural", "HE-AAC 双耳声道", "HE-AAC 雙耳音訊", "HE-AAC バイノーラル")
}

func FieldOptHEDownmix() string {
	return pickLang("HE-AAC Dolby downmix", "HE-AAC 杜比混缩", "HE-AAC 杜比混縮", "HE-AAC Dolby ダウンミックス")
}

func StatusDownloadPool(dl int) string {
	return fmt.Sprintf(pickLang(
		"Max %d parallel downloads",
		"并发下载上限 %d",
		"同時下載上限 %d",
		"同時ダウンロード上限 %d",
	), dl)
}

func FieldOptALACEscapeNone() string {
	return pickLang(
		"Keep as-is (untouched)",
		"保持原样（不修改）",
		"保持原樣（不修改）",
		"元のまま（無変更）",
	)
}

func ActivityTrackALACDamagedUntouched(track string, count int, where string) string {
	enNoun := "frames"
	if count == 1 {
		enNoun = "frame"
	}
	return pickLang(
		fmt.Sprintf("%s: %d Apple source ALAC escape %s damaged (%s) — kept untouched as configured (not lossless)", track, count, enNoun, where),
		fmt.Sprintf("%s：%d 个苹果源端 ALAC 逃逸帧受损（%s）— 已按设置保持原样未修改，末尾采样已损（非无损）", track, count, where),
		fmt.Sprintf("%s：%d 個 Apple 來源 ALAC 逃逸幀受損（%s）— 已按設定保持原樣未修改，末尾取樣已損（非無損）", track, count, where),
		fmt.Sprintf("%s: Apple ソースの ALAC エスケープフレーム %d 件が破損（%s）— 設定に従い無変更で保持（非ロスレス）", track, count, where),
	)
}

func TrackALACDamageUntouchedNote(count int, where string) string {
	enNoun := "escape frames"
	if count == 1 {
		enNoun = "escape frame"
	}
	return pickLang(
		fmt.Sprintf("Apple source: %d %s damaged (%s) · kept untouched as configured, not lossless", count, enNoun, where),
		fmt.Sprintf("苹果源端 %d 个逃逸帧受损（%s）· 已按设置保持原样未修改，末尾采样已损（非无损）", count, where),
		fmt.Sprintf("Apple 來源 %d 個逃逸幀受損（%s）· 已按設定保持原樣未修改，末尾取樣已損（非無損）", count, where),
		fmt.Sprintf("Apple ソースのエスケープフレーム %d 件が破損（%s）· 設定に従い無変更で保持（非ロスレス）", count, where),
	)
}

func TrackALACDamageUntouchedNotePlain(count int) string {
	enNoun := "escape frames"
	if count == 1 {
		enNoun = "escape frame"
	}
	return pickLang(
		fmt.Sprintf("Apple source: %d %s damaged · kept untouched as configured, not lossless", count, enNoun),
		fmt.Sprintf("苹果源端 %d 个逃逸帧受损 · 已按设置保持原样未修改，末尾采样已损（非无损）", count),
		fmt.Sprintf("Apple 來源 %d 個逃逸幀受損 · 已按設定保持原樣未修改，末尾取樣已損（非無損）", count),
		fmt.Sprintf("Apple ソースのエスケープフレーム %d 件が破損 · 設定に従い無変更で保持（非ロスレス）", count),
	)
}

func SetupUseRemoteLink() string {
	return pickLang(
		"Connect to remote AMDL server",
		"连接远程 AMDL 服务端",
		"連接遠端 AMDL 伺服器",
		"リモート AMDL サーバーに接続",
	)
}

func SetupUseLocalLink() string {
	return pickLang(
		"Set up on this computer instead",
		"返回在本机运行",
		"返回在本機執行",
		"このパソコンでセットアップする",
	)
}

func SetupWelcomeTitle() string {
	return pickLang("Welcome to AMDL", "欢迎使用 AMDL", "歡迎使用 AMDL", "AMDL へようこそ")
}

func SetupWelcomeSubtitle() string {
	return pickLang(
		"Lossless ALAC, Dolby Atmos, and library downloads.",
		"原生无损 ALAC、杜比全景声与 Apple Music 资料库本地归档。",
		"原生無損 ALAC、杜比全景聲與 Apple Music 資料庫本機歸檔。",
		"ネイティブ ALAC ロスレス・Dolby Atmos・ライブラリ保存。",
	)
}

func SetupSignInTitle() string {
	return pickLang("Sign in to Apple Music", "登录 Apple Music", "登入 Apple Music", "Apple Music にサインイン")
}

func SetupSignInSubtitle() string {
	return pickLang(
		"Use your Apple ID directly — no external service needed.",
		"在本机直接使用 Apple ID 登录，无需外部服务。",
		"在本機直接使用 Apple ID 登入，無需外部服務。",
		"外部ツール不要で、この PC から直接サインインできます。",
	)
}

func SetupReadyTitle() string {
	return pickLang("You’re all set", "一切就绪", "一切就緒", "準備が整いました")
}

func SetupReadySubtitle() string {
	return pickLang(
		"Your Apple Music account and downloads folder are ready.",
		"你的 Apple Music 账号与下载目录均已配置妥当。",
		"你的 Apple Music 帳號與下載目錄皆已設定完成。",
		"アカウントと保存先フォルダの準備が完了しました。",
	)
}

func SetupRemoteTitle() string {
	return pickLang("Connect to Remote AMDL", "连接远程 AMDL", "連線至遠端 AMDL", "リモート AMDL に接続")
}

func SetupRemoteSubtitle() string {
	return pickLang(
		"Enter the address of an AMDL server on your network.",
		"输入局域网或远程主机上的 AMDL 服务器地址。",
		"輸入區域網路或遠端主機上的 AMDL 伺服器位址。",
		"接続先の AMDL サーバーアドレスを入力してください。",
	)
}

func SetupStartAccountHint() string {
	return pickLang(
		"Sign in with your Apple ID right after starting.",
		"点击下方启动后即可直接登录你的 Apple ID。",
		"點擊下方啟動後即可直接登入你的 Apple ID。",
		"起動後すぐに Apple ID でサインインできます。",
	)
}

func FieldGroupRemoteWrapper() string {
	return pickLang("Remote decryption backend", "远程解密后端", "遠端解密後端", "リモート復号バックエンド")
}

func FieldWrapperEnabledLabel() string {
	return pickLang("Use remote decryption backend", "启用远程解密后端", "啟用遠端解密後端", "リモート復号バックエンドを有効にする")
}

func FieldWrapperAddressLabel() string {
	return pickLang("Remote decryption backend URL", "远程解密后端地址", "遠端解密後端位址", "リモート復号バックエンド URL")
}

func FieldRemoteWrapperTokenLabel() string {
	return pickLang("Access token", "访问密钥（Token）", "存取金鑰（Token）", "アクセストークン")
}

func FieldWrapperRateLimitLabel() string {
	return pickLang("Request rate limit", "请求速率上限", "請求速率上限", "リクエスト速度上限")
}

func FieldWrapperRateLimitHelp() string {
	return pickLang(
		"Total requests per second across all endpoints. Set 0 for unlimited.",
		"远程解密器全端点总请求速率上限，设为 0 则不限制。",
		"遠端解密器全端點總請求速率上限，設為 0 則不限制。",
		"全エンドポイント合計の上限。0 で無制限。",
	)
}

func RemoteWrapperLimitsConcurrency(n int) string {
	return fmt.Sprintf(pickLang("%d concurrent", "%d 并发", "%d 並行", "同時 %d"), n)
}

func WrapperConnectTitle() string {
	return pickLang(
		"Connect remote decryption backend",
		"连接远程解密后端",
		"連線至遠端解密後端",
		"リモート復号バックエンドに接続",
	)
}

func WrapperConnectBody() string {
	return pickLang(
		"Review the server domain before connecting AMDL.",
		"确认服务器域名后再将 AMDL 连接到该远程解密服务。",
		"確認伺服器網域後再將 AMDL 連線至此遠端解密服務。",
		"接続前にサーバードメインを確認してください。",
	)
}

func WrapperConnectReplaceWarning(existingHost string) string {
	return fmt.Sprintf(
		pickLang(
			"Replaces current backend (%s).",
			"将替换当前远程后端（%s）。",
			"將取代目前的遠端後端（%s）。",
			"現在の設定（%s）を置き換えます。",
		),
		existingHost,
	)
}

func WrapperConnectUpdateWarning(existingHost string) string {
	return fmt.Sprintf(
		pickLang(
			"Updates access credentials for %s.",
			"将更新 %s 的访问凭据。",
			"將更新 %s 的存取憑證。",
			"%s のアクセス認証情報を更新します。",
		),
		existingHost,
	)
}

func WrapperConnectAction() string {
	return pickLang("Connect", "连接", "連線", "接続")
}

func WrapperConnectConnecting() string {
	return pickLang("Connecting…", "正在连接…", "正在連線…", "接続中…")
}

func WrapperConnectSuccess(host string) string {
	return fmt.Sprintf(
		pickLang("Connected to %s", "已连接到 %s", "已連線至 %s", "%s に接続しました"),
		host,
	)
}

func WrapperConnectInvalidLink() string {
	return pickLang(
		"Invalid remote backend connect link",
		"无效的远程解密后端连接链接",
		"無效的遠端解密後端連線連結",
		"無効なリモートバックエンド接続リンクです",
	)
}

func WrapperConnectErrExpired() string {
	return pickLang(
		"This connect link has expired or was already used.",
		"该连接链接已过期或已被使用，请重新获取。",
		"此連線連結已過期或已被使用，請重新取得。",
		"この接続リンクは期限切れか使用済みです。",
	)
}

func WrapperConnectErrForbidden() string {
	return pickLang(
		"This remote backend account is suspended.",
		"该远程后端账号已被封禁或停用。",
		"此遠端後端帳號已被停用。",
		"このアカウントは停止されています。",
	)
}

func WrapperConnectErrRateLimited() string {
	return pickLang(
		"Too many attempts. Please wait and try again.",
		"请求过于频繁，请稍后再试。",
		"請求過於頻繁，請稍後再試。",
		"試行が多すぎます。少し待って再試行してください。",
	)
}

func WrapperConnectErrBadRequest() string {
	return pickLang(
		"The server rejected this connect link.",
		"服务端拒绝了该连接链接，请检查链接是否完整。",
		"伺服器拒絕了此連線連結，請檢查連結是否完整。",
		"サーバーがこの接続リンクを拒否しました。",
	)
}

func FieldUnitReqPerSec() string {
	return pickLang("req/s", "次/秒", "次/秒", "回/秒")
}

func FieldWrapperRateLimitServerManaged() string {
	return pickLang(
		"Limited by the remote backend.",
		"受当前远程后端限制，不可编辑。",
		"受目前遠端後端限制，無法編輯。",
		"リモートバックエンドにより制限されています。",
	)
}

func RemoteWrapperConnected() string {
	return pickLang("Connected", "已连接", "已連線", "接続済み")
}

func RemoteWrapperPaused() string {
	return pickLang("Paused", "已暂停", "已暫停", "一時停止")
}

func RemoteWrapperPausedDetail() string {
	return pickLang("Saved address and token are kept", "已保留地址与密钥", "已保留位址與金鑰", "アドレスとトークンは保持されます")
}

func RemoteWrapperUnavailable() string {
	return pickLang("Unavailable", "不可用", "無法連線", "利用不可")
}

func RemoteWrapperRegionsCount(n int) string {
	if n == 1 {
		return pickLang("1 region", "1 个区域", "1 個區域", "1 地域")
	}
	return fmt.Sprintf(pickLang("%d regions", "%d 个区域", "%d 個區域", "%d 地域"), n)
}

func RemoteWrapperExtraRegions(n int) string {
	return fmt.Sprintf(pickLang("+ %d remote regions", "+ %d 个远程区域", "+ %d 個遠端區域", "+ リモート %d 地域"), n)
}

func RemoteWrapperNodes(total, degraded int) string {
	if degraded > 0 {
		return fmt.Sprintf(pickLang("%d nodes (%d degraded)", "%d 节点（%d 降级）", "%d 節點（%d 降級）", "%d ノード（%d 低下）"), total, degraded)
	}
	return fmt.Sprintf(pickLang("%d nodes", "%d 节点", "%d 節點", "%d ノード"), total)
}

func SetupUseRemoteWrapperLink() string {
	return pickLang(
		"Add remote decryption backend",
		"添加远程解密后端",
		"新增遠端解密後端",
		"リモート復号バックエンドを追加",
	)
}

func SetupBackToAppleIDLink() string {
	return pickLang(
		"Sign in with Apple ID instead",
		"返回使用 Apple ID 登录",
		"返回使用 Apple ID 登入",
		"Apple ID サインインに戻る",
	)
}

func SetupSignInOwnAppleIDLink() string {
	return pickLang(
		"Sign in with your own Apple ID",
		"登录自己的 Apple ID",
		"登入自己的 Apple ID",
		"自分の Apple ID でサインイン",
	)
}

func SetupRemoteWrapperTitle() string {
	return pickLang("Connect Remote Decryption Backend", "连接远程解密后端", "連線至遠端解密後端", "リモート復号バックエンドに接続")
}

func SetupRemoteWrapperSubtitle() string {
	return pickLang(
		"Use a remote decryption backend without signing in.",
		"使用远程解密后端，无需本机登录。",
		"使用遠端解密後端，無需本機登入。",
		"本機サインイン不要でリモート復号バックエンドを使用します。",
	)
}

func SetupRemoteWrapperTokenPlaceholder() string {
	return pickLang("Access token (optional, or embed in URL)", "访问密钥（可选，或直接写在 URL 中）", "存取金鑰（選填，或直接寫在 URL 中）", "アクセストークン（任意・URL 埋込可）")
}

func SetupReadyRemoteWrapperSubtitle() string {
	return pickLang(
		"Your remote decryption backend and downloads folder are ready.",
		"远程解密后端与下载目录均已配置妥当。",
		"遠端解密後端與下載目錄皆已設定完成。",
		"リモート復号と保存先フォルダの準備が整いました。",
	)
}

func ActionConnect() string {
	return pickLang("Connect", "连接并继续", "連線並繼續", "接続して続行")
}

func ActionConnecting() string {
	return pickLang("Connecting…", "连接中…", "連線中…", "接続中…")
}

func ActionTestFailed() string {
	return pickLang("Failed", "失败", "失敗", "失敗")
}

func SetupUpgradeTitle(version string) string {
	if version != "" {
		return fmt.Sprintf(pickLang(
			"Welcome to AMDL %s",
			"欢迎升级到 AMDL %s",
			"歡迎升級到 AMDL %s",
			"AMDL %s へようこそ",
		), version)
	}
	return pickLang(
		"Welcome to the new AMDL",
		"欢迎升级到新版 AMDL",
		"歡迎升級到新版 AMDL",
		"新しい AMDL へようこそ",
	)
}

func SetupUpgradeWrapperAddrTitle() string {
	return pickLang(
		"Legacy wrapper address",
		"旧版 Wrapper 地址",
		"舊版 Wrapper 位址",
		"旧 Wrapper アドレス",
	)
}

func SetupUpgradeAccountsTitle() string {
	return pickLang(
		"Legacy accounts",
		"旧版账号记录",
		"舊版帳號記錄",
		"旧アカウント記録",
	)
}

func SetupUpgradeAccountsMany(first string, count int) string {
	return fmt.Sprintf(pickLang(
		"%s and %d more",
		"%s 等 %d 个账号",
		"%s 等 %d 個帳號",
		"%s ほか %d 件",
	), first, count-1)
}

func SetupUpgradeAccountsCount(count int) string {
	if count == 1 {
		return pickLang("1 legacy account", "1 个旧版账号", "1 個舊版帳號", "旧アカウント 1 件")
	}
	return fmt.Sprintf(pickLang("%d legacy accounts", "%d 个旧版账号", "%d 個舊版帳號", "旧アカウント %d 件"), count)
}

func SetupUpgradeWrapperDirTitle() string {
	return pickLang(
		"Legacy wrapper files",
		"旧版 Wrapper 运行文件",
		"舊版 Wrapper 執行檔案",
		"旧 Wrapper ランタイム",
	)
}

func SetupUpgradeWrapperDirSub() string {
	return pickLang(
		"Local wrapper folder (removed to free space)",
		"本地 wrapper 目录（清除后释放空间）",
		"本機 wrapper 目錄（清除後釋放空間）",
		"ローカル wrapper フォルダ（削除して空き容量を確保）",
	)
}

func SetupUpgradeClearAction() string {
	return pickLang(
		"Clear legacy config and continue",
		"一键清除旧版配置并继续",
		"一鍵清除舊版設定並繼續",
		"旧設定を消去して続行",
	)
}

func SetupUpgradeClearing() string {
	return pickLang(
		"Clearing…",
		"正在清除…",
		"正在清除…",
		"消去中…",
	)
}

func SetupUpgradeKeepLink() string {
	return pickLang(
		"Keep current config",
		"保留当前配置并进入",
		"保留目前設定並進入",
		"現在の設定を保持して進む",
	)
}

func ActionShow() string {
	return pickLang("Show", "显示", "顯示", "表示")
}

func ActionHide() string {
	return pickLang("Hide", "隐藏", "隱藏", "非表示")
}

func StatusEngineNative() string {
	return pickLang("Native", "原生", "原生", "ネイティブ")
}

func StatusEngineHybrid() string {
	return pickLang("Hybrid", "混合", "混合", "ハイブリッド")
}

func StatusEngineRemote() string {
	return pickLang("Remote", "远程", "遠端", "リモート")
}

func StatusEngineNotReady() string {
	return pickLang("Apple Music engine is not ready", "Apple Music 引擎尚未就绪", "Apple Music 引擎尚未就緒", "Apple Music エンジンの準備ができていません")
}

func StatusNoAppleIDSignedIn() string {
	return pickLang("No Apple ID signed in", "未登录 Apple ID", "尚未登入 Apple ID", "Apple ID にサインインしていません")
}

func StatusRemoteWrapperUnreachable(reason string) string {
	return fmt.Sprintf(pickLang(
		"Remote decryption backend unreachable: %s",
		"远程解密后端不可用：%s",
		"遠端解密後端無法連線：%s",
		"リモート復号バックエンドに接続できません: %s",
	), reason)
}

func DrmPoolNeedsLicenseBackend() string {
	return pickLang(
		"External DRM keys require a local account or a license-capable remote decryption backend.",
		"导入外部 DRM 密钥需要本地账号或支持 DRM 许可证的远程解密后端。",
		"匯入外部 DRM 金鑰需要本地帳號或支援 DRM 授權的遠端解密後端。",
		"外部 DRM 鍵にはローカルアカウントまたはライセンス対応のリモート復号バックエンドが必要です。",
	)
}

func UpgradeGuideSubtitle() string {
	return pickLang(
		"One migration improves streaming and tag editing. New downloads are ready.",
		"一次迁移就能让旧歌更快起播，也更方便改标签。新下载的歌曲已采用新布局。",
		"一次移轉就能讓舊歌更快播放，也更方便改標籤。新下載的歌曲已採用新配置。",
		"再生開始とタグ編集を一度で最適化。新規分は適用済みです。",
	)
}

func UpgradeLegacyGuideSubtitle() string {
	return pickLang(
		"Migration helps older songs start faster. New downloads already do.",
		"一次迁移就能让旧歌更快起播。新下载的歌曲已采用新布局。",
		"一次移轉就能讓舊歌更快播放。新下載的歌曲已採用新配置。",
		"一度の移行で再生開始を最適化。新規分は適用済みです。",
	)
}

func UpgradeGuideScanningSubtitle() string {
	return pickLang(
		"Inspecting M4A box headers in your library without decoding audio.",
		"正在检查曲库封装盒头，仅读文件头，不解码音频。",
		"正在檢查曲庫封裝盒頭，僅讀取檔頭，不解碼音訊。",
		"音声をデコードせず、M4A ヘッダーのみ高速に検査しています。",
	)
}

func UpgradeGuideRunningTitle() string {
	return pickLang("Upgrading Library Containers", "正在迁移曲库封装", "正在遷移曲庫封裝", "ライブラリを最適化中")
}

func UpgradeGuideRunningSubtitle() string {
	return pickLang(
		"Completed tracks apply immediately; safe to run in background.",
		"已完成曲目实时生效，可随时转入后台继续。",
		"已完成曲目即時生效，可隨時轉入背景繼續。",
		"完了した曲から即時反映されます。バックグラウンドで続行できます。",
	)
}

func UpgradeGuideDoneTitle() string {
	return pickLang("Migration Complete", "迁移已完成", "遷移已完成", "移行が完了しました")
}

func UpgradeGuideDoneSubtitle() string {
	return pickLang(
		"Tracks now stream instantly and update tags in place.",
		"存量曲库已升级，后续歌词与标签更新将原地零拷贝完成。",
		"現有曲庫已升級，後續歌詞與標籤更新將原地零拷貝完成。",
		"即再生とゼロコピーのタグ・歌詞更新に対応しました。",
	)
}

func UpgradeFaststartTitle() string {
	return pickLang("Faststart M4A migration", "Faststart M4A 封装迁移", "Faststart M4A 封裝遷移", "Faststart M4A 移行")
}

func UpgradeLegacyFaststartSub() string {
	return pickLang("Move the index to the front for faster playback.", "将索引移到文件开头，让歌曲更快起播。", "將索引移到檔案開頭，讓歌曲更快播放。", "索引を先頭に移して再生開始を速くします。")
}

func UpgradeTagTitle() string {
	return pickLang("Faster M4A tag editing", "更快地编辑 M4A 标签", "更快地編輯 M4A 標籤", "M4A タグ編集を高速化")
}

func UpgradeTagOptional() string {
	return pickLang("Optional", "可选优化", "選用最佳化", "任意の最適化")
}

func UpgradeTagSubtitle() string {
	return pickLang("Playback is already optimized. Skip this if you rarely use external tag editors.",
		"上次迁移已优化起播。如果你很少用外部工具改标签，可以跳过这次优化。",
		"上次移轉已加快播放。如果很少用外部工具改標籤，可以略過這次最佳化。",
		"再生は最適化済みです。外部タグ編集を使わなければ不要です。")
}

func UpgradeTagOldCaption() string {
	return pickLang("Some editors cannot use this space and rewrite the whole file for small edits.",
		"预留空间和标签分开，部分工具即使只改歌名，也可能重写整个文件。",
		"預留空間和標籤分開，部分工具即使只改歌名，也可能重寫整個檔案。",
		"余白がタグと離れており、曲名変更でもファイル全体の書き換えが起こります。")
}

func UpgradeTagNewCaption() string {
	return pickLang("With space next to tags, supported editors update titles or lyrics in the header.",
		"把预留空间移到标签旁边。以后改歌名或歌词时，部分外部工具通常只需读写文件头。",
		"將預留空間移到標籤旁。日後改歌名或歌詞時，部分外部工具通常只需讀寫檔頭。",
		"タグの隣に余白を移し、対応ツールでは先頭だけで曲名や歌詞を編集できます。")
}

func UpgradeTagOldBadge() string {
	return pickLang("After the first migration", "上次迁移后", "上次移轉後", "前回の移行後")
}

func UpgradeTagOldTag() string {
	return pickLang("Playback optimized", "起播已优化", "播放已最佳化", "再生は最適化済み")
}

func UpgradeTagNewTag() string {
	return pickLang("Same file size", "文件大小不变", "檔案大小不變", "サイズは変わりません")
}

func UpgradeTagNewMoov() string {
	return pickLang("moov · index + tag space", "moov · 索引与标签预留空间", "moov · 索引與標籤預留空間", "moov · 索引とタグ用余白")
}

func UpgradeTagSub(size string) string {
	return fmt.Sprintf(pickLang("Move tag space · Rewrite %s once", "仅移动标签预留空间 · 本次需重写 %s", "僅移動標籤預留空間 · 本次需重寫 %s", "タグ用余白を移動 · 今回のみ %s 書き換え"), size)
}

func UpgradeTagHashBody() string {
	return pickLang("This one-time rewrite changes the checksum and may trigger a cloud sync.",
		"这次优化需要重写一次文件，校验值会变化，云盘可能会重新同步。",
		"這次最佳化需重寫一次檔案，校驗值會變更，雲端硬碟可能會重新同步。",
		"ハッシュ値が変わり、クラウド再同期が走る場合があります。")
}

func UpgradeTagLater() string {
	return pickLang("Not now", "暂不优化", "暫不最佳化", "今はしない")
}

func UpgradeFaststartSub(sizeText string) string {
	return fmt.Sprintf(pickLang(
		"Head moov + tag buffer · %s",
		"优化起播和标签编辑 · 预计重写 %s",
		"頭置 moov 與標籤緩衝 · 預計重寫 %s",
		"moov 先頭配置 + バッファ · %s",
	), sizeText)
}

func UpgradeLegacyFaststartStatusSub(sizeText string) string {
	return fmt.Sprintf(pickLang(
		"Faster playback start · %s to rewrite",
		"优化起播 · 预计重写 %s",
		"加快起播 · 預計重寫 %s",
		"再生開始を高速化 · 書き換え予定 %s",
	), sizeText)
}

func UpgradeFaststartAllCompliantSub(total int) string {
	return fmt.Sprintf(pickLang(
		"All %d M4A files already use the golden faststart layout",
		"全部 %d 首 M4A 均已符合黄金格式，无需迁移",
		"全部 %d 首 M4A 皆已符合黃金格式，無需遷移",
		"全 %d 件の M4A はすでに faststart 形式です",
	), total)
}

func UpgradeFaststartStat(actionable, total int) string {
	return fmt.Sprintf(pickLang("%d / %d", "%d / %d 首", "%d / %d 首", "%d / %d 曲"), actionable, total)
}

func UpgradeFaststartAllCompliantStat() string {
	return pickLang("Up to date", "全部合规", "全部合規", "適合済み")
}

func UpgradeFaststartInterruptedStat() string {
	return pickLang("Stopped", "已中断", "已中斷", "中断")
}

func UpgradeFaststartMigratedStat(migrated int) string {
	return fmt.Sprintf(pickLang("%d upgraded", "%d 首已升级", "%d 首已升級", "%d 曲完了"), migrated)
}

func UpgradeScanningStat() string {
	return pickLang("Scanning", "扫描中", "掃描中", "スキャン中")
}

func UpgradeScanningMeta(processed, total int) string {
	if total > 0 {
		return fmt.Sprintf(pickLang("Scanned %d / %d files", "已扫描 %d / %d 个文件", "已掃描 %d / %d 個檔案", "%d / %d 件をスキャン済み"), processed, total)
	}
	return pickLang("Reading top-level MP4 box headers", "正在读取顶层盒头", "正在讀取頂層盒頭", "MP4 ボックスヘッダーを読み取り中")
}

func UpgradeDoneSub(skipped, failed int, durationText string, preserveMtime bool) string {
	suffix := ""
	if preserveMtime {
		suffix = pickLang(" · timestamps kept", " · 已保留修改时间", " · 已保留修改時間", " · 更新日時を保持")
	}
	return fmt.Sprintf(pickLang(
		"%d already compliant · %d failed · %s%s",
		"%d 首原已合规 · %d 失败 · %s%s",
		"%d 首原已合規 · %d 失敗 · %s%s",
		"%d 曲は既存適合 · %d 失敗 · %s%s",
	), skipped, failed, durationText, suffix)
}

func UpgradeOptionsOpen() string {
	return pickLang("Migration options", "迁移选项", "遷移選項", "移行オプション")
}

func UpgradeOptionsClose() string {
	return pickLang("Hide options", "收起选项", "收合選項", "オプションを閉じる")
}

func UpgradeScopeLabel() string {
	return pickLang("Scan scope", "扫描范围", "掃描範圍", "スキャン対象")
}

func UpgradeScopeDB() string {
	return pickLang("AMDL library", "AMDL 曲库", "AMDL 曲庫", "AMDL ライブラリ")
}

func UpgradeScopeDir() string {
	return pickLang("Full folder", "整个目录", "整個目錄", "フォルダ全体")
}

func UpgradeScopeDBDesc() string {
	return pickLang("Only completed tracks recorded in amdl.db", "仅处理 AMDL 已记录的完成曲目", "僅處理 AMDL 已記錄的完成曲目", "amdl.db に記録された完了トラックのみ")
}

func UpgradeScopeDirDesc() string {
	return pickLang("Walk all .m4a files in your downloads folder", "遍历下载目录内全部 .m4a 文件", "遍歷下載目錄內全部 .m4a 檔案", "保存先フォルダ内の全 .m4a を走査")
}

func UpgradePreserveMtimeLabel() string {
	return pickLang("Keep original modified date", "保留原文件修改时间", "保留原檔案修改時間", "元の更新日時を保持")
}

func UpgradePreserveMtimeDesc() string {
	return pickLang("Prevents media servers from reordering Recently Added", "避免媒体库打乱「最近添加」排序", "避免媒體庫打亂「最近加入」排序", "メディアサーバーの「最近追加」順を崩しません")
}

func UpgradeStartAction(count int) string {
	return fmt.Sprintf(pickLang("Upgrade %d files", "开始迁移 %d 首文件", "開始遷移 %d 首檔案", "%d 件のファイルを移行"), count)
}

func UpgradeRetryAction(count int) string {
	if count > 0 {
		return fmt.Sprintf(pickLang("Retry remaining %d files", "继续迁移剩余 %d 首", "繼續遷移剩餘 %d 首", "残り %d 件を再試行"), count)
	}
	return pickLang("Retry migration", "重新尝试迁移", "重新嘗試遷移", "移行を再試行")
}

func UpgradeRescanAction() string {
	return pickLang("Scan again", "重新扫描", "重新掃描", "再スキャン")
}

func UpgradeScanningBtn() string {
	return pickLang("Scanning library…", "正在扫描曲库…", "正在掃描曲庫…", "ライブラリをスキャン中…")
}

func UpgradeMoveBackgroundAction() string {
	return pickLang("Continue in background", "转入后台并进入 AMDL", "轉入背景並進入 AMDL", "バックグラウンドで続行して開く")
}

func UpgradeMoveBackgroundContinue() string {
	return pickLang("Background & continue", "转入后台并继续", "轉入背景並繼續", "バックグラウンドで次へ")
}

func UpgradeEnterAMDLAction() string {
	return pickLang("Open AMDL", "进入 AMDL", "進入 AMDL", "AMDL を開く")
}

func UpgradeSkipFootnote() string {
	return pickLang("Skip for now, run later in Settings", "暂时跳过，稍后在设置中运行", "暫時略過，稍後在設定中執行", "今はスキップして後で設定から実行")
}

func UpgradeSkipScanFootnote() string {
	return pickLang("Skip scan and open AMDL", "跳过扫描并进入 AMDL", "略過掃描並進入 AMDL", "スキャンをスキップして開く")
}

func UpgradeCancelFootnote() string {
	return pickLang("Cancel migration", "取消迁移", "取消遷移", "移行をキャンセル")
}

func SettingsMaintenanceTitle() string {
	return pickLang("Library migration tools", "资料库迁移工具", "資料庫遷移工具", "ライブラリ移行ツール")
}

func SettingsMaintenanceAction() string {
	return pickLang("Open", "打开", "開啟", "開く")
}

func SettingsMaintenanceRunning(processed, total int) string {
	return fmt.Sprintf(pickLang("Migrating %d / %d", "后台迁移中 %d / %d", "背景遷移中 %d / %d", "移行中 %d / %d"), processed, total)
}

func SettingsMaintenancePending(count int) string {
	return fmt.Sprintf(pickLang("%d to upgrade", "%d 首待升级", "%d 首待升級", "%d 曲移行可"), count)
}

func SettingsNavMigrations() string {
	return pickLang("Migrations", "迁移工具", "遷移工具", "移行ツール")
}

func SettingsMigrationsSub() string {
	return pickLang(
		"Migrate library files or import legacy accounts locally.",
		"按需迁移存量曲库文件，或本地导入旧版账号数据。",
		"按需遷移現有曲庫檔案，或本機匯入舊版帳號資料。",
		"曲ライブラリファイルの移行や旧アカウントのローカル取込。",
	)
}

func DialogImportWrapperDir() string {
	return pickLang(
		"Select Wrapper or Native Lite data folder",
		"选择 Wrapper 或 Native Lite 数据目录",
		"選擇 Wrapper 或 Native Lite 資料目錄",
		"Wrapper / Native Lite のデータフォルダを選択",
	)
}

func MigrationWrapperTitle() string {
	return pickLang(
		"Import from Wrapper / Native Lite",
		"从 Wrapper / Native Lite 导入账号",
		"從 Wrapper / Native Lite 匯入帳號",
		"Wrapper / Native Lite からアカウント移行",
	)
}

func MigrationWrapperSub() string {
	return pickLang(
		"Read a legacy data folder locally without modifying source files.",
		"读取旧版数据目录并本地导入账号，不修改原文件。",
		"讀取舊版資料目錄並本機匯入帳號，不修改原檔案。",
		"旧データフォルダを読み取り、元ファイルを変更せず移行。",
	)
}

func MigrationWrapperAction() string {
	return pickLang("Import folder…", "选择目录…", "選擇目錄…", "フォルダを選択…")
}

func MigrationWrapperImporting() string {
	return pickLang("Importing…", "导入中…", "匯入中…", "移行中…")
}

func MigrationWrapperImported(label string) string {
	return fmt.Sprintf(pickLang("Imported · %s", "已导入 · %s", "已匯入 · %s", "移行済み · %s"), label)
}

func MigrationWrapperExpiredHint() string {
	return pickLang(
		"Account imported; its expired DEV_TOKEN refreshes automatically on use.",
		"账号已导入，原 DEV_TOKEN 已过期，后续使用将自动刷新。",
		"帳號已匯入，原 DEV_TOKEN 已過期，後續使用將自動重新整理。",
		"移行完了。期限切れの DEV_TOKEN は利用時に自動更新されます。",
	)
}

func SettingsMigrationsOpenGuide() string {
	return pickLang("Open guide", "打开引导", "開啟引導", "ガイドを開く")
}

func SettingsMigrationsViewProgress() string {
	return pickLang("View progress", "查看进度", "檢視進度", "進捗を見る")
}

func UpgradeStepNext() string {
	return pickLang("Continue", "继续", "繼續", "続ける")
}

func UpgradeStepPrev() string {
	return pickLang("Back", "上一步", "上一步", "戻る")
}

func UpgradeStepSkipStage() string {
	return pickLang("Skip this step", "跳过此项", "略過此項", "この項目をスキップ")
}

func UpgradeStageLegacyLabel() string {
	return pickLang("Retire Legacy Wrapper", "移除旧版 Wrapper", "移除舊版 Wrapper", "旧 Wrapper を解除")
}

func UpgradeStageFaststartLabel() string {
	return pickLang("Faststart M4A", "Faststart 封装迁移", "Faststart 封裝遷移", "Faststart 移行")
}

func UpgradeStageEyebrow(current, total int, name string) string {
	return fmt.Sprintf(pickLang(
		"Stage %d of %d · %s",
		"阶段 %d / %d · %s",
		"階段 %d / %d · %s",
		"ステップ %d / %d · %s",
	), current, total, name)
}

func UpgradeFaststartCompareOldCaption() string {
	return pickLang(
		"Index sits at the tail — NAS, Plex/Jellyfin, and car players must read to the end before starting.",
		"索引在文件末尾，从 NAS 串流播放时，播放器可能要先读取文件尾部。",
		"索引在檔案尾端，NAS / Emby / Plex 與車載播放器需先讀至尾端才能起播或拖曳。",
		"末尾に索引があるため、再生前に末尾読込が必要です。",
	)
}

func UpgradeFaststartCompareNewCaption() string {
	return pickLang(
		"Playback starts sooner, and supported editors update tags without rewriting files.",
		"索引移到文件开头，起播更快。部分外部工具改歌名或歌词时，不必重写整个文件。",
		"索引移到檔案開頭，播放更快。部分外部工具改歌名或歌詞時，不必重寫整個檔案。",
		"先頭索引で即再生。対応ツールなら全体書き換えなしで編集できます。",
	)
}

func UpgradeFaststartDetailOldBadge() string {
	return pickLang("Previous layout", "旧布局", "舊佈局", "旧レイアウト")
}

func UpgradeFaststartDetailNewBadge() string {
	return pickLang("After migration", "迁移后", "移轉後", "移行後")
}

func UpgradeFaststartDetailSegMdat() string {
	return pickLang("mdat · audio", "mdat · 音频数据", "mdat · 音訊資料", "mdat · 音声データ")
}

func UpgradeFaststartDetailSegMoov() string {
	return pickLang("moov · index", "moov · 索引", "moov · 索引", "moov · 索引")
}

func UpgradeStepEffectsTitle() string {
	return pickLang("Before you start", "迁移前了解这些影响", "遷移前了解這些影響", "開始前の確認")
}

func UpgradeStepEffectsSub() string {
	return pickLang(
		"Only container headers change — review key impacts before starting.",
		"仅重排容器结构、不重编码音频，开始前先确认影响。",
		"僅重排容器結構、不重編碼音訊，開始前先確認影響。",
		"コンテナ構造のみ最適化します。影響を確認してください。",
	)
}

func UpgradeStepConfirmTitle() string {
	return pickLang("Choose scope & start", "确认范围并开始", "確認範圍並開始", "範囲を確認して開始")
}

func UpgradeStepConfirmSub() string {
	return pickLang(
		"Pick scan scope and timestamp mode; safe to move to the background anytime.",
		"选好扫描范围与时间选项即可开始，过程可随时切入后台。",
		"選好掃描範圍與時間選項即可開始，過程可隨時切入背景。",
		"範囲と更新日時を選んで開始します。バックグラウンド実行も可能です。",
	)
}

func UpgradeFaststartFactLosslessTitle() string {
	return pickLang("Zero audio re-encoding", "音频零重编码", "音訊零重編碼", "音声の再エンコードなし")
}

func UpgradeFaststartFactLosslessBody() string {
	return pickLang(
		"ALAC / Atmos audio, artwork, and lyrics are copied byte-for-byte.",
		"仅重排索引，ALAC / 杜比音频、封面与歌词逐字节保留。",
		"僅重排索引，ALAC / 杜比音訊、封面與歌詞逐位元組保留。",
		"MP4 索引のみ変更。音声・カバー・歌詞は 1 バイトも変わりません。",
	)
}

func UpgradeFaststartFactHashTitle() string {
	return pickLang("File size & checksum change", "文件大小与校验值会变化", "檔案大小與校驗值會變化", "サイズとハッシュ値が変化")
}

func UpgradeFaststartFactHashBody() string {
	return pickLang(
		"Adds ~16 KiB and changes hash; Syncthing/rclone will re-sync once.",
		"每首约增 16 KiB 且校验值变化，Syncthing / rclone 会重传一次。",
		"每首約增 16 KiB 且校驗值變化，Syncthing / rclone 會重傳一次。",
		"約 16 KiB 増えハッシュが変わるため、同期ツールは初回のみ再送します。",
	)
}

func UpgradeFaststartFactMtimeTitle() string {
	return pickLang("Original modified time kept by default", "默认保留原修改时间", "預設保留原修改時間", "更新日時（mtime）は既定で保持")
}

func UpgradeFaststartFactMtimeBody() string {
	return pickLang(
		"Keeps “Recently Added” order; toggle off next step for mtime scanners.",
		"避免打乱「最近添加」排序；若需按修改时间扫描，下一步可关闭。",
		"避免打亂「最近新增」排序；若需依修改時間掃描，下一步可關閉。",
		"「最近追加」順を保持します。mtime 監視向けには次でオフにできます。",
	)
}

func UpgradeFaststartFactSafetyTitle() string {
	return pickLang("Safe to cancel, minimal temp space", "无需双倍空间，随时可中止续跑", "無需雙倍空間，隨時可中止續跑", "最小一時容量・中断再開に対応")
}

func UpgradeFaststartFactSafetyBody() string {
	return pickLang(
		"Atomic per-track swap (max track + 64 MiB); compliant files auto-skip.",
		"逐首原子替换，峰值仅需单首 + 64 MiB；已合规与加密文件自动跳过。",
		"逐首原子替換，峰值僅需單首 + 64 MiB；已合規與加密檔案自動略過。",
		"1 曲ずつ安全置換（最大曲 + 64 MiB）。適合・暗号化済みは自動スキップ。",
	)
}

func SetupUpgradeStepOverviewSub() string {
	return pickLang(
		"Built-in native engine replaces the external Wrapper from v2.3 and earlier.",
		"新版已内置原生解密引擎，不再依赖 2.3 及以前的外部 Wrapper。",
		"新版已內建原生解密引擎，不再依賴 2.3 及以前的外部 Wrapper。",
		"内蔵復号エンジンにより、v2.3 以前の外部 Wrapper は不要になりました。",
	)
}

func SetupUpgradeStepConfirmTitle() string {
	return pickLang("Confirm legacy items to clear", "确认清理旧版配置", "確認清理舊版設定", "クリアする旧項目の確認")
}

func SetupUpgradeStepConfirmSub() string {
	return pickLang(
		"These retired items will be cleared before Apple ID sign-in.",
		"将清除以下本地旧版残留项，随后进入 Apple ID 登录。",
		"將清除以下本機舊版殘留項，隨後進入 Apple ID 登入。",
		"以下の旧設定とファイルを削除後、Apple ID サインインへ進みます。",
	)
}

func SetupUpgradeDetailOldBadge() string {
	return pickLang("v2.3 & earlier", "2.3 及以前", "2.3 及以前", "v2.3 以前")
}

func SetupUpgradeDetailOldTag() string {
	return pickLang("External service", "需独立维护外部进程", "需獨立維護外部程序", "外部プロセスが必要")
}

func SetupUpgradeDetailNewBadge() string {
	return pickLang("Current AMDL", "当前新版", "目前新版", "現在の AMDL")
}

func SetupUpgradeDetailNewTag() string {
	return pickLang("Built-in direct", "原生内置直连", "原生內建直連", "内蔵エンジン直結")
}

func SetupUpgradeDetailSegNative() string {
	return pickLang("AMDL · Native Engine", "AMDL · 原生引擎", "AMDL · 原生引擎", "AMDL · 内蔵エンジン")
}

func UpgradeFaststartOldTag() string {
	return pickLang("Index at the end", "索引在末尾", "索引在尾端", "索引は末尾")
}

func UpgradeFaststartNewTag() string {
	return pickLang("No re-encoding", "音质不变", "音質不變", "音質はそのまま")
}

func SetupUpgradeFactKeepTitle() string {
	return pickLang("Music, history & settings stay intact", "歌曲、下载历史与资料库设置完整保留", "歌曲、下載歷史與資料庫設定完整保留", "楽曲・履歴・設定はそのまま保持")
}

func SetupUpgradeFactKeepBody() string {
	return pickLang(
		"Music files, database, naming templates, codecs, and hooks are untouched.",
		"音乐文件、数据库、命名模板、音质偏好与钩子均不会改动。",
		"音樂檔案、資料庫、命名範本、音質偏好與 Hook 均不會改動。",
		"音楽ファイル・DB・命名規則・音質・フック設定は一切触れません。",
	)
}

func SetupUpgradeFactReloginTitle() string {
	return pickLang("One-time Apple ID sign-in required", "需清除旧凭据并重登一次", "需清除舊憑證並重登一次", "Apple ID の再ログインが必要")
}

func SetupUpgradeFactReloginBody() string {
	return pickLang(
		"Old sessions are incompatible; sign in next, or skip for remote Wrapper.",
		"旧凭据与原生引擎不兼容，清理后重登即可；远程 Wrapper 可跳过。",
		"舊憑證與原生引擎不相容，清理後重登即可；遠端 Wrapper 可略過。",
		"旧セッションは非互換のため再サインインが必要です（遠隔時はスキップ）。",
	)
}

func UpgradeStageWelcomeLabel(version string) string {
	if version != "" {
		return pickLang(
			"What's New",
			version+" 新特性",
			version+" 新特性",
			version+" の新機能",
		)
	}
	return pickLang("What's New", "新特性", "新特性", "新機能")
}

func UpgradeStageChangesLabel() string {
	return pickLang("Quick Setup", "快速配置与说明", "快速設定與說明", "初期設定とご案内")
}

func UpgradeWelcomeSkip() string {
	return pickLang("Skip guide", "跳过引导", "略過引導", "スキップ")
}

func UpgradeWelcomeMoreTitle(version string) string {
	if version != "" {
		return fmt.Sprintf(pickLang(
			"More in AMDL %s",
			"AMDL %s 还有这些更新",
			"AMDL %s 還有這些更新",
			"AMDL %s のその他の新機能",
		), version)
	}
	return pickLang("What else is new", "本次还有这些更新", "本次還有這些更新", "その他の新機能")
}

func UpgradeWelcomeFactCloudTitle() string {
	return pickLang(
		"Cloud Library upload & cross-region transfer",
		"云端资料库上传与跨区迁移",
		"雲端資料庫上傳與跨區遷移",
		"クラウドライブラリへのアップロードと地域間移行",
	)
}

func UpgradeWelcomeFactCloudBody() string {
	return pickLang(
		"Upload folders or albums, edit 14 metadata fields, and transfer across regions.",
		"支持拖拽文件夹或已下载专辑上传、编辑 14 项元数据与跨商店地区迁移。",
		"支援拖曳資料夾或已下載專輯上傳、編輯 14 項中繼資料與跨商店地區遷移。",
		"フォルダや取得済みアルバムをアップロードし、14 項目編集や地域間移行に対応。",
	)
}

func UpgradeWelcomeFactRecognizeTitle() string {
	return pickLang(
		"Four-platform song recognition",
		"四端听歌识曲与实时续播",
		"四端聽歌識曲與即時續播",
		"4 プラットフォーム対応の楽曲認識",
	)
}

func UpgradeWelcomeFactRecognizeBody() string {
	return pickLang(
		"Identify tracks from clips, mic, or system audio with synced live playback.",
		"支持音频片段、麦克风与系统内录本地算指纹，跨区匹配并支持实时同步续播。",
		"支援音訊片段、麥克風與系統內錄本地算指紋，跨區比對並支援即時同步續播。",
		"ファイル・マイク・システム音声から端末側で照合し、同期再生までシームレスに接続。",
	)
}

func UpgradeWelcomeFactALACRepairTitle() string {
	return pickLang(
		"Remote v2 lossless ALAC repair",
		"远程 v2 无损 ALAC 修复",
		"遠端 v2 無損 ALAC 修復",
		"リモート v2 ロスレス ALAC 修復",
	)
}

func UpgradeWelcomeFactALACRepairBody() string {
	return pickLang(
		"Opt-in challenge-response repair restores Apple ALAC escape-frame damage losslessly.",
		"可选开启远程挑战-响应修复，下载或批量迁移时无损还原 Apple 转义帧尾损。",
		"可選開啟遠端挑戰-回應修復，下載或批次遷移時無損還原 Apple 轉義幀尾損。",
		"任意のチャレンジ照合修復で、Apple 側の ALAC フレーム破損を無劣化復元。",
	)
}

func UpgradeWelcomeFactPersonalShareTitle() string {
	return pickLang(
		"Uploaded songs, personal playlists & Share",
		"自上传曲目、私密歌单与系统整合",
		"自上傳曲目、私密歌單與系統整合",
		"自前アップロード曲・個人プレイリストと連携",
	)
}

func UpgradeWelcomeFactPersonalShareBody() string {
	return pickLang(
		"Play or download iCloud uploads and private playlists, plus macOS Share & hooks.",
		"支持播放与下载自上传曲目和私密歌单，新增 macOS 分享扩展、深度链接与本地钩子。",
		"支援播放與下載自上傳曲目和私密歌單，新增 macOS 分享延伸、深度連結與本地鉤子。",
		"自前曲や非公開プレイリストの再生・保存に加え、macOS 共有とローカルフックに対応。",
	)
}

func UpgradeWelcomeOpenQualitySettings() string {
	return pickLang("Open Quality settings", "前往音质设置", "前往音質設定", "音質設定を開く")
}

func UpgradeStageALACInfoLabel() string {
	return pickLang("Remote ALAC Repair", "远程无损 ALAC 修复", "遠端無損 ALAC 修復", "リモート無劣化 ALAC 修復")
}

func UpgradeWelcomeALACPageTitle() string {
	return pickLang(
		"How it works & limitations",
		"原理与局限",
		"原理與限制",
		"仕組みと制限",
	)
}

func UpgradeWelcomeALACFlowSend() string {
	return pickLang("ISRC + anchor + nonce", "仅发 ISRC 与锚点", "僅傳 ISRC 與錨點", "ISRC・アンカー送信")
}

func UpgradeWelcomeALACFlowReply() string {
	return pickLang("Patch + proof_sha256", "返回补丁与哈希证明", "回傳補丁與雜湊證明", "パッチ・proof_sha256")
}

func UpgradeWelcomeALACFlowVerify() string {
	return pickLang("Local 4-gate verify", "本地四重校验写回", "本地四重校驗寫回", "端末 4 重検証・書込")
}

func UpgradeWelcomeALACHowChallengeTitle() string {
	return pickLang(
		"Challenge-response, no audio uploaded",
		"挑战-响应校验，不上传音频",
		"挑戰-回應校驗，不上傳音訊",
		"音声を送らないチャレンジ照合",
	)
}

func UpgradeWelcomeALACHowChallengeBody() string {
	return pickLang(
		"Apple clobbers 23 tail bits; AMDL sends only ISRC, anchors, and a random nonce.",
		"Apple 转义帧尾损覆盖 23 位末采样；本地仅发 ISRC、锚点与随机 nonce。",
		"Apple 轉義幀尾損覆蓋 23 位末採樣；本地僅傳 ISRC、錨點與隨機 nonce。",
		"破損した末尾 23bit に対し、ISRC・アンカー・乱数 nonce のみ送信します。",
	)
}

func UpgradeWelcomeALACHowVerifyTitle() string {
	return pickLang(
		"Four local checks verify the same master",
		"本地四重校验验证同母带，拦截错源与假冒",
		"本地四重校驗驗證同母帶，攔截錯源與假冒",
		"4 重検証で同一マスター確認・誤修復を遮断",
	)
}

func UpgradeWelcomeALACHowVerifyBody() string {
	return pickLang(
		"Checks proof_sha256, intact high bits, acoustics, and re-decode before patching.",
		"核验 proof_sha256、未损高位、声学检测与重解码，彻底拦截异母带与盲修。",
		"核驗 proof_sha256、未損高位、聲學檢測與重解碼，徹底攔截異母帶與盲修。",
		"proof_sha256・上位ビット・音響・再デコードで別マスターや誤補完を防止。",
	)
}

func UpgradeWelcomeALACLimitScopeTitle() string {
	return pickLang(
		"Matching masters & standard tail damage",
		"依赖同母带收录与标准单采样尾损",
		"依賴同母帶收錄與標準單採樣尾損",
		"同一マスター収録と標準破損が前提",
	)
}

func UpgradeWelcomeALACLimitScopeBody() string {
	return pickLang(
		"Needs an ISRC and 16/24-bit tail damage; misses or timeouts fall back to local.",
		"需有效 ISRC 且仅修 16/24-bit 单采样尾损；未收录或超时自动回退本地修复。",
		"需有效 ISRC 且僅修 16/24-bit 單採樣尾損；未收錄或逾時自動回退本地修復。",
		"有効な ISRC と 16/24bit 単一破損が条件。未収録や失敗時はローカル修復へ。",
	)
}

func UpgradeWelcomeALACLimitFallbackTitle() string {
	return pickLang(
		"Still requires trusting the repair service",
		"仍需信任所选的远程修复服务端",
		"仍需信任所選的遠端修復服務端",
		"修復サーバー自体への信頼は必要",
	)
}

func UpgradeWelcomeALACLimitFallbackBody() string {
	return pickLang(
		"Lost 23 bits can't be self-proven; enable only with a trusted or self-hosted server.",
		"丢失的 23 位无法本地自证，仅证服务端持有真母带；请只用可信或自建节点。",
		"遺失的 23 位無法本地自證，僅證服務端持有真母帶；請只用可信或自建節點。",
		"欠損 23bit 自体は証明不可。信頼できる公開または自前サーバーでのみ利用。",
	)
}

func UpgradeWelcomeChangesTitle() string {
	return pickLang(
		"Quick setup & upgrade notes",
		"快速配置与升级须知",
		"快速設定與升級須知",
		"初期設定とアップグレード案内",
	)
}

func UpgradeWelcomeALACRepairTitle() string {
	return pickLang(
		"Remote lossless ALAC repair (optional)",
		"远程无损 ALAC 修复（可选）",
		"遠端無損 ALAC 修復（可選）",
		"リモート無劣化 ALAC 修復（任意）",
	)
}

func UpgradeWelcomeALACRepairBody() string {
	return pickLang(
		"Off by default with repair.amdl.dev ready; opt in under Quality settings.",
		"默认关闭并预填 repair.amdl.dev，可在音质设置的文件校验中按需开启。",
		"預設關閉並預填 repair.amdl.dev，可在音質設定的檔案驗證中按需開啟。",
		"既定はオフ（repair.amdl.dev 設定済み）。音質設定のファイル検証から有効化できます。",
	)
}

func UpgradeWelcomeShareExtBody() string {
	return pickLang(
		"Share links from Apple Music to download silently in the background.",
		"在 Apple Music 中点「共享 → AMDL」即可静默后台下载，随时可在通用设置调整。",
		"在 Apple Music 點「分享 → AMDL」即可靜默背景下載，隨時可在一般設定調整。",
		"Apple Music の共有メニューから AMDL へ送り、バックグラウンドで自動保存。",
	)
}

func UpgradeWelcomeDBTitle() string {
	return pickLang(
		"Database upgraded to v21 & remote rate limit",
		"数据库自动升级至 v21 与远程后端限速",
		"資料庫自動升級至 v21 與遠端後端限速",
		"DB の v21 自動更新とリモート制限",
	)
}

func UpgradeWelcomeDBBody() string {
	return pickLang(
		"SQLite upgrades automatically; remote backends cap at 5 req/s by default.",
		"首次启动自动迁移至 v21 并保留数据；远程解密后端默认限速 5 次/秒（0 不限）。",
		"首次啟動自動遷移至 v21 並保留資料；遠端解密後端預設限速 5 次/秒（0 不限）。",
		"起動時に v21 へ自動移行。リモート復号バックエンドは既定 5 req/s（0 で無制限）。",
	)
}
