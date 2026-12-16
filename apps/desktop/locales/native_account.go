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
	return pickLang("Remote wrapper (decryption backend)", "远程 Wrapper（解密后端）", "遠端 Wrapper（解密後端）", "リモート Wrapper（復号バックエンド）")
}

func FieldWrapperEnabledLabel() string {
	return pickLang("Use remote wrapper", "启用远程 Wrapper", "啟用遠端 Wrapper", "リモート Wrapper を有効にする")
}

func FieldWrapperAddressLabel() string {
	return pickLang("Remote wrapper URL", "远程 Wrapper 地址", "遠端 Wrapper 位址", "リモート Wrapper URL")
}

func FieldRemoteWrapperTokenLabel() string {
	return pickLang("Access token", "访问密钥（Token）", "存取金鑰（Token）", "アクセストークン")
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
		"Add decrypt-only remote wrapper",
		"添加仅解密远程 Wrapper",
		"新增僅解密遠端 Wrapper",
		"復号専用リモート Wrapper を追加",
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

func SetupRemoteWrapperTitle() string {
	return pickLang("Connect Remote Wrapper", "连接远程 Wrapper", "連線至遠端 Wrapper", "リモート Wrapper に接続")
}

func SetupRemoteWrapperSubtitle() string {
	return pickLang(
		"Use a remote wrapper for decryption without signing in.",
		"使用远程 Wrapper 作为解密后端，无需本机登录。",
		"使用遠端 Wrapper 作為解密後端，無需本機登入。",
		"本機サインイン不要でリモート Wrapper を復号に使用します。",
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
		"Remote wrapper unreachable: %s",
		"远程 Wrapper 不可用：%s",
		"遠端 Wrapper 無法連線：%s",
		"リモート Wrapper に接続できません: %s",
	), reason)
}

func UpgradeGuideSubtitle() string {
	return pickLang(
		"One migration improves streaming and tag editing. New downloads are ready.",
		"一次迁移就能让旧歌更快起播，也更方便改标签。新下载的歌曲已采用新布局。",
		"一次移轉就能讓舊歌更快播放，也更方便改標籤。新下載的歌曲已採用新配置。",
		"再生開始とタグ編集を一度で最適化。新規分は適用済みです。",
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

func UpgradeTagNotice() string {
	return pickLang(
		"Optimize older files in Settings › Migrations so tag edits skip full rewrites.",
		"可在设置的「迁移工具」中优化旧歌，改歌名或歌词时只需读写文件头。",
		"可在設定的「遷移工具」中最佳化舊歌，改歌名或歌詞時只需讀寫檔頭。",
		"「設定 › 移行ツール」で既存曲を最適化すると、先頭だけの編集で済みます。",
	)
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
		"Optional tools to migrate existing library files in the background.",
		"按需迁移存量曲库文件，支持后台运行。",
		"按需遷移現有曲庫檔案，支援背景執行。",
		"既存のライブラリファイルをバックグラウンドで移行します。",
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
		"音乐文件、数据库、命名模板、音质偏好与 Hook 均不会改动。",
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

func UpgradeStageWelcomeLabel() string {
	return pickLang("What's New", "2.6 新特性", "2.6 新特性", "2.6 の新機能")
}

func UpgradeStageRulesLabel() string {
	return pickLang("Rules & AI (Optional)", "处理规则与 AI（可选）", "處理規則與 AI（可選）", "処理ルールと AI（任意）")
}

func UpgradeStageChangesLabel() string {
	return pickLang("Final Setup", "收尾确认", "收尾確認", "仕上げ")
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

func UpgradeWelcomeFactPlayerTitle() string {
	return pickLang(
		"Lossless playback",
		"无损音乐播放",
		"無損音樂播放",
		"ロスレス音楽再生",
	)
}

func UpgradeWelcomeFactPlayerBody() string {
	return pickLang(
		"Optional player core (not downloaded by default) for desktop, remote, and web.",
		"播放核心可选且默认不下载，启用后支持桌面、远程与网页端收听。",
		"播放核心可選且預設不下載，啟用後支援桌面、遠端與網頁端收聽。",
		"再生コアは任意導入で既定は未ダウンロード。有効化すると各環境で聴けます。",
	)
}

func UpgradeWelcomeFactRulesTitle() string {
	return pickLang(
		"Processing rules & AI",
		"处理规则与 AI 编排",
		"處理規則與 AI 編排",
		"処理ルールと AI 作成",
	)
}

func UpgradeWelcomeFactRulesBody() string {
	return pickLang(
		"Clean tags and paths before saving using presets, live preview, and prompts.",
		"落盘前自动清理标签与保存路径，内置常用预设、真曲库预演与提示词生成。",
		"落盤前自動清理標籤與儲存路徑，內建常用預設、實庫預演與提示詞產生。",
		"保存前にタグや出力パスを自動整形。プリセット・実庫確認・プロンプト出力に対応。",
	)
}

func UpgradeWelcomeFactThemesTitle() string {
	return pickLang(
		"Custom themes & wallpapers",
		"自定义主题与壁纸",
		"自訂主題與桌布",
		"カスタムテーマと壁紙",
	)
}

func UpgradeWelcomeFactThemesBody() string {
	return pickLang(
		"Edit palette colors live, switch presets, or pair 16-bit cover blur backdrops.",
		"内置多套配色方案并支持实时调色，封面背景采用 16-bit 柔和模糊。",
		"內建多套配色方案並支援即時調色，封面背景採用 16-bit 柔和模糊。",
		"プリセット切替やリアルタイム配色編集に加え、16-bit ぼかし背景に対応。",
	)
}

func UpgradeWelcomeFactRoutingTitle() string {
	return pickLang(
		"Faster delivery & companion tools",
		"下载加速与可选扩展",
		"下載加速與可選擴充",
		"配信高速化と周辺ツール",
	)
}

func UpgradeWelcomeFactRoutingBody() string {
	return pickLang(
		"CDN routing, Classic AAC & CLI; optional WASM console isn’t downloaded by default.",
		"新增 CDN 测速优选、Classic AAC 与 CLI 安装；WASM 控制台可选、默认不下载。",
		"新增 CDN 測速優選、Classic AAC 與 CLI 安裝；WASM 控制台可選、預設不下載。",
		"CDN 自動選定・Classic AAC・CLI 導入に対応。WASM コンソールは任意・既定未導入。",
	)
}

func UpgradeWelcomeOpenRules() string {
	return pickLang("Open rules", "前往处理规则", "前往處理規則", "処理ルールを開く")
}

func UpgradeWelcomeRulesTitle() string {
	return pickLang(
		"Try processing rules",
		"试玩处理规则",
		"試玩處理規則",
		"処理ルールを試す",
	)
}

func UpgradeWelcomeRulesSubtitle() string {
	return pickLang(
		"Pick a preset or edit the sample below. Demo only; never changes your config.",
		"点选预设或改写下方文本即可看到效果，仅供体验，不会修改真实配置。",
		"點選預設或改寫下方文字即可看到效果，僅供體驗，不會修改真實設定。",
		"プリセット選択や入力編集で動作を確認できます。設定は一切変わりません。",
	)
}

func UpgradeWelcomeRuleInputPlaceholder() string {
	return pickLang("Edit sample value...", "输入示例文字试试…", "輸入範例文字試試…", "サンプルを入力…")
}

func UpgradeWelcomeRuleSepPlaceholder() string {
	return pickLang("Separator", "分隔符", "分隔符", "区切り")
}

func UpgradeWelcomeRulePresetSuffix() string {
	return pickLang("Strip EP/Single", "清理 EP/Single", "清理 EP/Single", "EP/Single 削除")
}

func UpgradeWelcomeRulePresetArtist() string {
	return pickLang("Artist separator", "多艺人分隔", "多藝人分隔", "アーティスト区切り")
}

func UpgradeWelcomeRulePresetYear() string {
	return pickLang("Year-only DATE", "仅留年份", "僅留年份", "年のみ DATE")
}

func UpgradeWelcomeRulePresetFeat() string {
	return pickLang("Filename feat.", "文件名去 feat.", "檔名去 feat.", "ファイル名 feat.")
}

func UpgradeWelcomeRuleRowTag() string {
	return pickLang("Tag", "音频标签", "音訊標籤", "タグ")
}

func UpgradeWelcomeRuleRowPath() string {
	return pickLang("Save path", "保存路径", "儲存路徑", "保存パス")
}

func UpgradeWelcomeRuleUnchanged() string {
	return pickLang("Unchanged", "保持原值", "保持原值", "変更なし")
}

func UpgradeWelcomeRuleFactVisualTitle() string {
	return pickLang(
		"Visual & JSON editors",
		"可视与 JSON 双模式",
		"視覺與 JSON 雙模式",
		"ビジュアル・JSON 編集",
	)
}

func UpgradeWelcomeRuleFactVisualBody() string {
	return pickLang(
		"Chain conditions and actions, share rule bundles, and run tests before saving.",
		"点选条件与操作即可编排，也能导入导出整套规则包并在保存前跑自测。",
		"點選條件與操作即可編排，也能匯入匯出整套規則包並在儲存前跑自測。",
		"条件と操作を組むだけでなく、ルールパック共有や保存前テストにも対応。",
	)
}

func UpgradeWelcomeRuleFactLibraryTitle() string {
	return pickLang(
		"Live library preview",
		"真曲库实时预演",
		"實庫即時預演",
		"実ライブラリで事前確認",
	)
}

func UpgradeWelcomeRuleFactLibraryBody() string {
	return pickLang(
		"Check matches against your own downloaded tracks without re-downloading.",
		"直接拉取已下载曲目对照命中的前后变化，无需反复重下验证。",
		"直接拉取已下載曲目對照命中的前後變化，無需反覆重下驗證。",
		"ダウンロード済み楽曲で変換前後を照合でき、再取得なしで検証できます。",
	)
}

func UpgradeWelcomeAITitle() string {
	return pickLang(
		"Draft rules with AI",
		"用 AI 写规则",
		"用 AI 寫規則",
		"AI でルールを作成",
	)
}

func UpgradeWelcomeAIStep1() string {
	return pickLang("Copy prompt", "复制下方提示词", "複製下方提示詞", "プロンプトをコピー")
}

func UpgradeWelcomeAIStep2() string {
	return pickLang("Describe goal to any AI", "告诉任意 AI 需求", "告訴任意 AI 需求", "AI に要望を伝える")
}

func UpgradeWelcomeAIStep3() string {
	return pickLang("Paste JSON & verify", "导入 JSON 自测保存", "匯入 JSON 自測儲存", "JSON を貼付して検証")
}

func UpgradeWelcomeAIPromptBadge() string {
	return pickLang(
		"Rule authoring prompt",
		"规则专用提示词",
		"規則專用提示詞",
		"ルール作成プロンプト",
	)
}

func UpgradeWelcomeAICopy() string {
	return pickLang("Copy AI prompt", "复制 AI 提示词", "複製 AI 提示詞", "AI プロンプトをコピー")
}

// UpgradeWelcomeAIPromptBody matches internal/outputrule.AgentPrompt verbatim
// so users can copy and immediately test the real AI authoring prompt right
// from the welcome screen.
func UpgradeWelcomeAIPromptBody() string {
	return pickLang(
		"Help me create an AMDL rule for file paths or audio tags. Read the guide below and ask what I want to change if I haven't specified it yet.\n\nReturn one importable JSON rule with tests for what should change and what should stay the same. Run the tests and fix any failures. If you can't run them, say so.",
		"请先阅读下面的指南，帮我写一条 AMDL 规则来整理文件路径或音频标签。如果我还没说想改什么，请先问我。\n\n请返回一条可直接导入的 JSON 规则，附上测试，验证哪些内容应该修改、哪些应该保留。请运行测试并修正问题，无法运行时请说明。",
		"請先閱讀下方指南，幫我寫一條 AMDL 規則來整理檔案路徑或音訊標籤。如果我還沒說想改什麼，請先問我。\n\n請回傳一條可直接匯入的 JSON 規則，附上測試，驗證哪些內容應該修改、哪些應該保留。請執行測試並修正問題，若無法執行，請說明。",
		"以下のガイドを読んで、ファイルパスや音声タグを整理する AMDL のルールを 1 つ作成してください。変更内容が不明な場合は、先に私に確認してください。\n\nそのままインポートできる JSON で、変更する内容と維持する内容を確認するテストも含めてください。テストを実行し、失敗したらルールを修正してください。実行できない場合はその旨を伝えてください。",
	)
}

func UpgradeWelcomeAIFactTitle() string {
	return pickLang(
		"Error feedback & agent automation",
		"闭环纠错与 Agent 托管",
		"閉環糾錯與 Agent 託管",
		"エラー修正支援と Agent 連携",
	)
}

func UpgradeWelcomeAIFactBody() string {
	return pickLang(
		"Copy failed diffs back for fixes, or let amdl mcp author and save directly.",
		"自测失败可一键复制差异让 AI 修正；连上 amdl mcp 即可直接编排并保存。",
		"自測失敗可一鍵複製差異讓 AI 修正；連上 amdl mcp 即可直接編排並儲存。",
		"検証失敗時は差分をコピーして再依頼でき、amdl mcp 経由の自動反映にも対応。",
	)
}

func UpgradeWelcomeChangesTitle() string {
	return pickLang(
		"Settings, defaults & add-ons",
		"设置迁移与可选组件",
		"設定遷移與可選元件",
		"設定の移行と追加機能",
	)
}

func UpgradeWelcomeArtistSepTitle() string {
	return pickLang(
		"Artist separator moved to Processing rules",
		"艺人分隔符已迁入处理规则",
		"藝人分隔符已遷入處理規則",
		"アーティスト区切りを処理ルールへ移行",
	)
}

func UpgradeWelcomeArtistSepBody() string {
	return pickLang(
		"Your saved choice is now an active rule; adjust or chain more steps anytime.",
		"原有配置已自动转为启用项，可随时调整分隔方式或叠加更多清理动作。",
		"原有設定已自動轉為啟用項，可隨時調整分隔方式或疊加更多清理動作。",
		"元の設定は有効な項目へ変換済み。いつでも変更や他ルールの追加ができます。",
	)
}

func UpgradeWelcomeALACBrokenTitle() string {
	return pickLang(
		"ALACBROKEN marker",
		"ALACBROKEN 标记",
		"ALACBROKEN 標記",
		"ALACBROKEN マーカー",
	)
}

func UpgradeWelcomeALACBrokenBody() string {
	return pickLang(
		"On by default; written only for damaged Apple sources, never on clean tracks.",
		"默认开启；仅苹果源音频损坏时写入，正常歌曲不写。",
		"預設開啟；僅蘋果來源音訊損壞時寫入，正常歌曲不寫。",
		"既定でオン。Apple 側の音源破損時のみ記録し、正常な曲には書き込みません。",
	)
}

func UpgradeWelcomePlayerTitle() string {
	return pickLang(
		"Lossless player add-on",
		"无损播放器组件",
		"無損播放器元件",
		"ロスレス再生コンポーネント",
	)
}

func UpgradeWelcomePlayerBody() string {
	return pickLang(
		"Not downloaded by default; install to play local or Apple Music tracks.",
		"默认不下载；按需安装后即可直接收听本地与 Apple Music 曲目。",
		"預設不下載；按需安裝後即可直接收聽本機與 Apple Music 曲目。",
		"既定では未導入。導入するとローカルや Apple Music を直接再生できます。",
	)
}

func UpgradeWelcomePlayerInstallingBody() string {
	return pickLang(
		"Downloading and verifying in the background; you can enter AMDL now.",
		"正在后台下载并校验播放器组件，无需等待可直接进入 AMDL。",
		"正在背景下載並校驗播放器元件，無需等待可直接進入 AMDL。",
		"バックグラウンドで導入・検証中。完了を待たずに AMDL へ入れます。",
	)
}

func UpgradeWelcomePlayerInstalledBody() string {
	return pickLang(
		"Installed and ready to play from albums, playlists, and your library.",
		"已安装就绪，可在专辑、歌单与本地曲库直接点击播放。",
		"已安裝就緒，可在專輯、歌單與本機曲庫直接點擊播放。",
		"導入済みです。アルバムやライブラリからすぐ再生できます。",
	)
}

func UpgradeWelcomePlayerErrBody() string {
	return pickLang(
		"Download failed. Retry here or install later in Settings › Playback.",
		"下载失败，可在此重试或稍后在设置的「播放」中安装。",
		"下載失敗，可在此重試或稍後在設定的「播放」中安裝。",
		"導入に失敗しました。再試行するか設定の「再生」から導入できます。",
	)
}

func UpgradeWelcomePlayerInstalled() string {
	return pickLang("Installed", "已安装", "已安裝", "導入済み")
}
