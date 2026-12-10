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
		"Apple ID reached the 10-device limit (3058). Click Manage Devices to unbind unused devices (re-authenticate first if prompted).",
		"账号已达 Apple ID 10 台设备上限（3058）。点击「管理设备」解绑不再使用的旧设备（如提示需验证，重登后会自动打开设备列表）。",
		"帳號已達 Apple ID 10 台裝置上限（3058）。點擊「管理裝置」解除未使用的舊裝置（如提示需驗證，重登後會自動開啟裝置列表）。",
		"Apple ID の 10 台デバイス上限（3058）に達しました。「デバイスを管理」から不要なデバイスを解除してください（再認証が必要な場合は完了後に自動で開きます）。",
	)
}

func AccountNoticeNeedsLogin() string {
	return pickLang(
		"Apple rejected this session, which may be an expired login or the 10-device limit. Sign in again, or click Manage Devices to unbind unused devices.",
		"账号授权被拒，可能是会话过期或已绑满 10 台设备。可点「重新登录」，若仍失败请点「管理设备」（重登验证后会自动打开设备列表）删除不再使用的设备。",
		"帳號授權被拒，可能是工作階段過期或已綁滿 10 台裝置。可點「重新登入」，若仍失敗請點「管理裝置」（重登驗證後會自動開啟裝置列表）移除未使用的裝置。",
		"セッション期限切れ、または 10 台デバイス上限により認証が拒否されました。再ログインしても解消しない場合は「デバイスを管理」から不要なデバイスを解除してください。",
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
		"%d of %d Apple ID device slots used. Unbinding an unused device frees a slot immediately.",
		"已使用 %d / %d 个 Apple ID 设备槽位。解绑未使用的旧设备可立即释放名额。",
		"已使用 %d / %d 個 Apple ID 裝置槽位。解除綁定未使用的舊裝置可立即釋放名額。",
		"Apple ID のデバイス枠 %d / %d を使用中。不要なデバイスを解除するとすぐに空きができます。",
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
		"Apple only allows viewing or unbinding authorized devices right after a fresh sign-in. Click below to re-authenticate and the device list will open automatically.",
		"Apple 仅在刚重新登录后的短时间内允许查看或解绑已授权设备。点击下方按钮完成验证后，会自动打开设备列表。",
		"Apple 僅在剛重新登入後的短時間內允許檢視或解除綁定已授權裝置。點擊下方按鈕完成驗證後，會自動開啟裝置列表。",
		"認証済みデバイスの確認・解除は再認証直後のみ可能です。下のボタンからサインインすると、完了後にデバイス一覧が自動で開きます。",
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
		"Native lossless ALAC, Dolby Atmos & Apple Music library downloads.",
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
		"Sign in with your Apple ID directly on this computer.",
		"在本机直接使用 Apple ID 登录，无需配置任何外部服务。",
		"在本機直接使用 Apple ID 登入，無需設定任何外部服務。",
		"外部ツールなしでこのパソコンから Apple ID でサインインします。",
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
		"Apple Music アカウントと保存先フォルダの準備ができています。",
	)
}

func SetupRemoteTitle() string {
	return pickLang("Connect to Remote AMDL", "连接远程 AMDL", "連線至遠端 AMDL", "リモート AMDL に接続")
}

func SetupRemoteSubtitle() string {
	return pickLang(
		"Enter the address of an AMDL server on your network.",
		"输入局域网或远程主机上运行的 AMDL 服务器地址。",
		"輸入區域網路或遠端主機上執行的 AMDL 伺服器位址。",
		"LAN またはリモートホスト上の AMDL サーバーアドレスを入力してください。",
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
		"你的远程解密后端与下载目录均已配置妥当。",
		"你的遠端解密後端與下載目錄皆已設定完成。",
		"リモート復号バックエンドと保存先フォルダの準備ができています。",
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

func SetupUpgradeSubtitle() string {
	return pickLang(
		"Decryption is now built in — the legacy wrapper is no longer needed. Clear the old setup and sign in with your Apple ID; download history and library settings stay intact.",
		"解密引擎现已原生内置，不再需要旧版 Wrapper。清除旧配置后重新登录 Apple ID 即可，下载记录与资料库设置会自动保留。",
		"解密引擎現已原生內建，不再需要舊版 Wrapper。清除舊設定後重新登入 Apple ID 即可，下載記錄與資料庫設定會自動保留。",
		"復号エンジンがネイティブ内蔵され、旧 Wrapper は不要になりました。旧設定を消去して Apple ID で再サインインしてください。履歴とライブラリ設定は保持されます。",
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
		"New downloads default to faststart M4A. Upgrade your existing library losslessly.",
		"新下载已默认流式秒开，可顺手无损升级存量曲库。",
		"新下載已預設串流秒開，可順手無損升級現有曲庫。",
		"新規ダウンロードは faststart M4A が標準になりました。既存ライブラリも無劣化で移行できます。",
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
		"Completed tracks apply immediately. You can continue in the background anytime.",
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
		"Existing tracks now use head-placed moov for instant streaming and zero-copy tagging.",
		"存量曲库已升级为黄金格式，后续歌词与标签更新将直接原地零拷贝完成。",
		"現有曲庫已升級為黃金格式，後續歌詞與標籤更新將直接原地零拷貝完成。",
		"既存ライブラリが最適化され、今後のタグ・歌詞更新もゼロコピーで完了します。",
	)
}

func UpgradeFaststartTitle() string {
	return pickLang("Faststart M4A migration", "Faststart M4A 封装迁移", "Faststart M4A 封裝遷移", "Faststart M4A 移行")
}

func UpgradeFaststartSub(sizeText string) string {
	return fmt.Sprintf(pickLang(
		"Head moov + tag buffer · %s",
		"头置 moov 与标签缓冲 · 预计重写 %s",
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
		"Optional tools to upgrade existing library files and configuration to newer formats.",
		"按需将存量曲库或配置迁移到新版本格式，支持随时转入后台运行。",
		"按需將現有曲庫或設定遷移到新版本格式，支援隨時轉入背景執行。",
		"既存のライブラリや設定を新しい形式へ移行します。バックグラウンド実行に対応。",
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
		"索引在文件末尾，NAS / Emby / Plex 与车载播放器需先读到末尾才能起播或拖动。",
		"索引在檔案尾端，NAS / Emby / Plex 與車載播放器需先讀至尾端才能起播或拖曳。",
		"インデックスが末尾にあるため、NAS や車載機では再生前に末尾読み込みが必要です。",
	)
}

func UpgradeFaststartCompareNewCaption() string {
	return pickLang(
		"Index moves to byte 0 with ~16 KiB of free tag headroom — instant playback and in-place tagging.",
		"索引移至开头并预留 16 KiB 标签缓冲，播放秒开，日后改标签也无需整首重写。",
		"索引移至開頭並預留 16 KiB 標籤緩衝，播放秒開，日後改標籤也無需整首重寫。",
		"先頭にインデックスと 16 KiB のタグ余白を配置し、即座に再生・その場タグ編集できます。",
	)
}

func UpgradeFaststartDetailOldBadge() string {
	return pickLang("Previous layout", "旧布局", "舊佈局", "旧レイアウト")
}

func UpgradeFaststartDetailNewBadge() string {
	return pickLang("Golden layout", "黄金格式", "黃金格式", "ゴールデン形式")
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
		"Container headers are reordered losslessly — review how this affects files and sync tools.",
		"仅调整容器结构、不重编码音频；先看清对文件与同步工具的实际影响再决定。",
		"僅調整容器結構、不重編碼音訊；先看清對檔案與同步工具的實際影響再決定。",
		"コンテナ構造のみを無劣化で最適化します。ファイルや同期ツールへの影響を確認してから進められます。",
	)
}

func UpgradeStepConfirmTitle() string {
	return pickLang("Choose scope & start", "确认范围并开始", "確認範圍並開始", "範囲を確認して開始")
}

func UpgradeStepConfirmSub() string {
	return pickLang(
		"Pick which files to scan and whether to keep original timestamps. You can move it to the background anytime.",
		"选好扫描范围与时间选项即可开始，过程可随时转入后台继续。",
		"選好掃描範圍與時間選項即可開始，過程可隨時轉入背景繼續。",
		"スキャン範囲と更新日時の扱いを選んで開始します。いつでもバックグラウンドへ切り替えられます。",
	)
}

func UpgradeFaststartFactLosslessTitle() string {
	return pickLang("Zero audio re-encoding", "音频零重编码，音质与封面不变", "音訊零重編碼，音質與封面不變", "音声の再エンコードなし（完全ロスレス）")
}

func UpgradeFaststartFactLosslessBody() string {
	return pickLang(
		"ALAC / Atmos audio data, embedded artwork, and lyrics are copied byte-for-byte.",
		"仅重排 MP4 索引位置，ALAC / 杜比音频、封面与歌词逐字节原样复制。",
		"僅重排 MP4 索引位置，ALAC / 杜比音訊、封面與歌詞逐位元組原樣複製。",
		"MP4 インデックス位置のみ変更。ALAC / Atmos 音声・ジャケット・歌詞は 1 バイトも変えません。",
	)
}

func UpgradeFaststartFactHashTitle() string {
	return pickLang("File size & checksum change", "文件大小与校验值会变化", "檔案大小與校驗值會變化", "ファイルサイズとハッシュ値が変化")
}

func UpgradeFaststartFactHashBody() string {
	return pickLang(
		"Adds ~16 KiB per track and changes MD5/SHA256; Syncthing, rclone, or hash backups will re-sync migrated tracks once.",
		"每首约增 16 KiB 且 MD5/SHA256 改变，Syncthing / rclone 等增量同步会重传一次。",
		"每首約增 16 KiB 且 MD5/SHA256 改變，Syncthing / rclone 等增量同步會重傳一次。",
		"1 曲あたり約 16 KiB 増え MD5/SHA256 が変わるため、Syncthing や rclone 等では初回のみ再同期されます。",
	)
}

func UpgradeFaststartFactMtimeTitle() string {
	return pickLang("Original modified time kept by default", "默认保留原修改时间", "預設保留原修改時間", "更新日時（mtime）は既定で保持")
}

func UpgradeFaststartFactMtimeBody() string {
	return pickLang(
		"Preserves “Recently Added” order in media libraries; turn off on the next step if your scanner watches mtime.",
		"避免打乱媒体库「最近添加」排序；若需按修改时间扫描，下一步可关闭。",
		"避免打亂媒體庫「最近新增」排序；若需依修改時間掃描，下一步可關閉。",
		"「最近追加した項目」の並び替えを防ぎます。mtime 監視スキャナ向けに次ステップでオフにもできます。",
	)
}

func UpgradeFaststartFactSafetyTitle() string {
	return pickLang("Safe to cancel, minimal temp space", "无需双倍空间，随时安全中止与续跑", "無需雙倍空間，隨時安全中止與續跑", "一時容量は最小限・いつでも中断再開")
}

func UpgradeFaststartFactSafetyBody() string {
	return pickLang(
		"Peaks at one largest track + 64 MiB via atomic swap; compliant, symlinked, or encrypted files are skipped automatically.",
		"逐首原子替换，峰值仅需单首 + 64 MiB；已合规、软链接与加密文件自动跳过，可续跑。",
		"逐首原子替換，峰值僅需單首 + 64 MiB；已合規、符號連結與加密檔案自動略過，可續跑。",
		"1 曲ずつ安全に置換（必要空き容量は最大曲 + 64 MiB）。対応済み・暗号化ファイルは自動スキップされます。",
	)
}

func SetupUpgradeStepOverviewSub() string {
	return pickLang(
		"AMDL now ships a built-in native engine, replacing the external Wrapper service from v2.3 and earlier.",
		"新版 AMDL 已内置原生解密引擎，不再依赖 2.3 及以前的外部 Wrapper。",
		"新版 AMDL 已內建原生解密引擎，不再依賴 2.3 及以前的外部 Wrapper。",
		"新しい AMDL はネイティブ復号エンジンを内蔵し、v2.3 以前の外部 Wrapper を置き換えました。",
	)
}

func SetupUpgradeStepConfirmTitle() string {
	return pickLang("Confirm legacy items to clear", "确认清理旧版配置", "確認清理舊版設定", "クリアする旧項目の確認")
}

func SetupUpgradeStepConfirmSub() string {
	return pickLang(
		"These retired local files and settings will be removed before signing in with your Apple ID.",
		"将清除以下本地旧版残留项并释放空间，随后直接进入 Apple ID 登录。",
		"將清除以下本機舊版殘留項並釋放空間，隨後直接進入 Apple ID 登入。",
		"以下の不要になったローカル設定とファイルを削除し、Apple ID サインインへ進みます。",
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
	return pickLang("Seeks to end first", "起播需先读至末尾", "起播需先讀至尾端", "再生前に末尾読込")
}

func UpgradeFaststartNewTag() string {
	return pickLang("Starts at 0 B · +16 KiB headroom", "从 0 B 秒开 · 预留 16 KiB", "從 0 B 秒開 · 預留 16 KiB", "0 B 即再生 · 16 KiB 余白")
}

func SetupUpgradeFactKeepTitle() string {
	return pickLang("Music, history & settings stay intact", "歌曲、下载历史与资料库设置完整保留", "歌曲、下載歷史與資料庫設定完整保留", "楽曲・履歴・設定はそのまま保持")
}

func SetupUpgradeFactKeepBody() string {
	return pickLang(
		"Your downloaded files, database records, naming templates, codec preferences, and hooks are never touched.",
		"音乐目录、已下载数据库、命名模板、音质偏好与 Hook 配置均不会删改。",
		"音樂目錄、已下載資料庫、命名範本、音質偏好與 Hook 設定均不會刪改。",
		"音楽フォルダ、履歴 DB、命名規則、音質設定、フック設定には一切触れません。",
	)
}

func SetupUpgradeFactReloginTitle() string {
	return pickLang("One-time Apple ID sign-in required", "旧版账号缓存需清除并重登一次", "舊版帳號快取需清除並重登一次", "Apple ID の再ログインが 1 回必要")
}

func SetupUpgradeFactReloginBody() string {
	return pickLang(
		"Legacy Wrapper sessions aren't compatible with the built-in engine; sign in once on the next screen (or skip if using a remote Wrapper).",
		"旧版 Wrapper 凭据与原生引擎不兼容，清理后重新登录一次即可；若仍连接远程 Wrapper 可点底部跳过。",
		"舊版 Wrapper 憑證與原生引擎不相容，清理後重新登入一次即可；若仍連接遠端 Wrapper 可點底部略過。",
		"旧 Wrapper セッションは互換性がないため再サインインが必要です（リモート Wrapper 利用時はスキップ可）。",
	)
}
