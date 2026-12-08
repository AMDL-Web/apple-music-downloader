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
	return pickLang("Manage Devices…", "管理设备槽位…", "管理裝置槽位…", "デバイスを管理…")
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
		"Apple requires a fresh Apple ID sign-in before viewing or unbinding authorized devices. Normal downloads are unaffected — sign in again to continue.",
		"Apple 要求刚刚完成 Apple ID 重新验证后才能查看或解绑已授权设备（不影响正常下载）。请点击下方「重新登录验证」后重试。",
		"Apple 要求剛完成 Apple ID 重新驗證後才能檢視或解除綁定已授權裝置（不影響正常下載）。請點擊下方「重新登入驗證」後重試。",
		"認証済みデバイスの確認・解除には直近の Apple ID 再認証が必要です（通常のダウンロードには影響しません）。下の「再認証して続行」からサインインしてください。",
	)
}

func AccountReauthAction() string {
	return pickLang("Re-authenticate", "重新登录验证", "重新登入驗證", "再認証して続行")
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
		"该 Apple ID 已达苹果 10 台设备上限（3058），请打开「管理设备槽位」解绑旧设备。",
		"此 Apple ID 已達蘋果 10 台裝置上限（3058），請開啟「管理裝置槽位」解除舊裝置。",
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

func FieldRadioDurationLabel() string {
	return pickLang("Live radio recording length", "直播电台录制时长", "直播電台錄製時長", "ライブラジオ録音時間")
}

func FieldRadioDurationHelp() string {
	return pickLang(
		"Seconds to capture from a live Apple Music radio station (0 defaults to 30, max 3600).",
		"从 Apple Music 直播电台录制的秒数（0 默认 30 秒，最长 3600 秒）。",
		"從 Apple Music 直播電台錄製的秒數（0 預設 30 秒，最長 3600 秒）。",
		"Apple Music ライブラジオ局から録音する秒数（0 で既定 30 秒、最大 3600 秒）。",
	)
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

func SetupUseRemoteLink() string {
	return pickLang(
		"Connect to a LAN or remote server…",
		"连接局域网或远程服务器…",
		"連接區域網路或遠端伺服器…",
		"LAN・リモートサーバーに接続…",
	)
}

func SetupUseLocalLink() string {
	return pickLang(
		"← Set up on this computer instead",
		"← 返回在本机运行",
		"← 返回在本機執行",
		"← このパソコンでセットアップする",
	)
}
