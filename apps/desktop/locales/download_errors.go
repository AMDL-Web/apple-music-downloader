package locales

import "fmt"

// DownloadErrPathTaken describes a path_taken collision with another library entry.
func DownloadErrPathTaken(holderKind, holderID string) string {
	if holderID != "" {
		switch holderKind {
		case "album":
			return fmt.Sprintf(pickLang(
				"Save path already used by another album (ID %s). Add {AlbumId} to the path template in Settings → Files to keep both editions",
				"保存路径已被另一专辑（ID %s）占用，如需保留同名多版本请在「设置 → 文件」的路径模板中加入 {AlbumId}",
				"儲存路徑已被另一專輯（ID %s）佔用，如需保留同名多版本請在「設定 → 檔案」的路徑範本中加入 {AlbumId}",
				"保存先パスは別のアルバム（ID %s）で使用中です。同名版を両方残すには「設定 → ファイル」のパス形式に {AlbumId} を追加してください",
			), holderID)
		case "playlist":
			return fmt.Sprintf(pickLang(
				"Save path already used by another playlist (ID %s). Adjust the path template in Settings → Files to avoid conflicts",
				"保存路径已被另一歌单（ID %s）占用，请在「设置 → 文件」中调整路径模板以避免冲突",
				"儲存路徑已被另一歌單（ID %s）佔用，請在「設定 → 檔案」中調整路徑範本以避免衝突",
				"保存先パスは別のプレイリスト（ID %s）で使用中です。「設定 → ファイル」でパス形式を調整してください",
			), holderID)
		}
	}
	return pickLang(
		"Save path already used by another library item. Add {AlbumId} to the path template in Settings → Files to separate same-name editions",
		"保存路径已被曲库中其他条目占用，可在「设置 → 文件」的路径模板中加入 {AlbumId} 区分同名版本",
		"儲存路徑已被資料庫中其他項目佔用，可在「設定 → 檔案」的路徑範本中加入 {AlbumId} 區分同名版本",
		"保存先パスは他の項目で使用中です。「設定 → ファイル」のパス形式に {AlbumId} を追加して区別してください",
	)
}

func DownloadErrSubscriptionInactive(account string) string {
	if account != "" {
		return fmt.Sprintf(pickLang(
			"%s has no active Apple Music subscription",
			"%s 的 Apple Music 订阅未生效或已过期",
			"%s 的 Apple Music 訂閱未生效或已過期",
			"%s の Apple Music サブスクリプションが有効ではありません",
		), account)
	}
	return pickLang(
		"No active Apple Music subscription on this Apple ID",
		"当前 Apple ID 的 Apple Music 订阅未生效或已过期",
		"目前 Apple ID 的 Apple Music 訂閱未生效或已過期",
		"この Apple ID に有効な Apple Music サブスクリプションがありません",
	)
}

func DownloadErrNoAccount() string {
	return pickLang(
		"No signed-in Apple ID or engine not ready — open Settings → Account to sign in",
		"尚未登录 Apple ID 或引擎未就绪，请前往「设置 → 账号」登录",
		"尚未登入 Apple ID 或引擎未就緒，請前往「設定 → 帳號」登入",
		"Apple ID 未サインインまたはエンジン未準備です。「設定 → アカウント」からサインインしてください",
	)
}

func DownloadErrStorefrontExpired(storefront, account string) string {
	if account != "" && storefront != "" {
		return pickLang(
			fmt.Sprintf("Account %s for storefront %s needs re-login under Settings → Account", account, storefront),
			fmt.Sprintf("%s 区账号 %s 授权已失效，请前往「设置 → 账号」重新登录", storefront, account),
			fmt.Sprintf("%s 區帳號 %s 授權已失效，請前往「設定 → 帳號」重新登入", storefront, account),
			fmt.Sprintf("%s ストアのアカウント %s は再サインインが必要です（「設定 → アカウント」）", storefront, account),
		)
	}
	return DownloadErrSessionExpired(account)
}

func DownloadErrStorefrontNotServed(storefront, available string) string {
	if storefront != "" && available != "" {
		return fmt.Sprintf(pickLang(
			"No signed-in Apple ID for storefront %s (available: %s) — add one under Settings → Account",
			"当前未登录 %s 区 Apple ID（已有：%s），请前往「设置 → 账号」添加",
			"目前未登入 %s 區 Apple ID（已有：%s），請前往「設定 → 帳號」新增",
			"%s ストアの Apple ID が未ログインです（利用可能: %s）。「設定 → アカウント」で追加してください",
		), storefront, available)
	}
	if storefront != "" {
		return fmt.Sprintf(pickLang(
			"No signed-in Apple ID for storefront %s — add one under Settings → Account",
			"当前未登录 %s 区 Apple ID，请前往「设置 → 账号」添加",
			"目前未登入 %s 區 Apple ID，請前往「設定 → 帳號」新增",
			"%s ストアの Apple ID が未ログインです。「設定 → アカウント」で追加してください",
		), storefront)
	}
	return pickLang(
		"No signed-in Apple ID covers this region — add one under Settings → Account",
		"当前没有已登录账号覆盖该内容所属区域，请前往「设置 → 账号」添加",
		"目前沒有已登入帳號涵蓋該內容所屬區域，請前往「設定 → 帳號」新增",
		"この地域に対応する Apple ID がサインインされていません。「設定 → アカウント」で追加してください",
	)
}

func DownloadErrNoStorefront() string {
	return pickLang(
		"No default storefront configured — sign in with an Apple ID or set a default region in Settings",
		"无法确定默认商店区域，请登录 Apple ID 或在设置中指定默认区域",
		"無法確定預設商店區域，請登入 Apple ID 或在設定中指定預設區域",
		"デフォルトのストア地域が未設定です。Apple ID でサインインするか設定で指定してください",
	)
}

func DownloadErrUnavailableInRegion() string {
	return pickLang(
		"Rights or regional restriction",
		"版权或区域限制",
		"版權或地區限制",
		"権利または地域の制限",
	)
}

func DownloadErrNotFound(storefront string) string {
	if storefront != "" {
		return fmt.Sprintf(pickLang(
			"Not found on Apple Music (%s) — it may have been removed or is region-exclusive",
			"Apple Music（%s 区）未找到该内容，可能已下架或仅限其他区域",
			"Apple Music（%s 區）找不到該內容，可能已下架或僅限其他區域",
			"Apple Music（%s）にコンテンツが見つかりません。削除済みか地域限定の可能性があります",
		), storefront)
	}
	return pickLang(
		"Not found on Apple Music — it may have been removed or the link is invalid",
		"Apple Music 未找到该内容，可能已下架或链接无效",
		"Apple Music 找不到該內容，可能已下架或連結無效",
		"Apple Music にコンテンツが見つかりません。削除済みかリンクが無効です",
	)
}

func DownloadErrNoDownloadableSongs() string {
	return pickLang(
		"No downloadable tracks found in this release or playlist",
		"未找到可下载的曲目（专辑或歌单为空，或曲目暂未开放）",
		"找不到可下載的曲目（專輯或歌單為空，或曲目暫未開放）",
		"ダウンロード可能なトラックが見つかりません",
	)
}

func DownloadErrLiveStationUnsupported() string {
	return pickLang(
		"Live radio stations cannot be downloaded as individual tracks",
		"该电台为直播流，暂不支持按曲目下载",
		"該電台為直播串流，暫不支援按曲目下載",
		"ライブ配信ステーションは個別トラックとしてダウンロードできません",
	)
}

func DownloadErrUnsupportedLink() string {
	return pickLang(
		"This Apple Music link type is not supported for download",
		"暂不支持下载此类型的 Apple Music 链接",
		"暫不支援下載此類型的 Apple Music 連結",
		"この種類の Apple Music リンクはダウンロードに対応していません",
	)
}

func DownloadErrCodecNotOffered(codec string) string {
	if codec != "" {
		return fmt.Sprintf(pickLang(
			"%s is not offered for this track",
			"该曲目未提供 %s 音质",
			"該曲目未提供 %s 音質",
			"このトラックでは %s は提供されていません",
		), codec)
	}
	return pickLang(
		"Requested audio quality is not offered for this track",
		"该曲目未提供所请求的音质",
		"該曲目未提供所請求的音質",
		"指定された音質はこのトラックでは提供されていません",
	)
}

func DownloadErrNoEnhancedHLS() string {
	return pickLang(
		"No lossless or spatial audio stream available for this track",
		"该曲目未提供无损或空间音频流",
		"該曲目未提供無損或空間音訊串流",
		"このトラックにはロスレスまたは空間オーディオストリームがありません",
	)
}

func DownloadErrNoCodecSucceeded() string {
	return pickLang(
		"None of the configured audio qualities succeeded for this track",
		"所选音质均无法下载该曲目",
		"所選音質皆無法下載該曲目",
		"設定された音質はいずれもダウンロードできませんでした",
	)
}

func DownloadErrRateLimited() string {
	return pickLang(
		"Rate limited by Apple Music (HTTP 429) — retrying shortly",
		"Apple Music 请求过于频繁（HTTP 429），稍后自动重试",
		"Apple Music 請求過於頻繁（HTTP 429），稍後自動重試",
		"Apple Music のレート制限（HTTP 429）に達しました。しばらくして再試行します",
	)
}

func DownloadErrUpstreamServer(status int) string {
	if status > 0 {
		return fmt.Sprintf(pickLang(
			"Apple server temporarily unavailable (HTTP %d) — try again later",
			"Apple 服务器暂时异常（HTTP %d），请稍后重试",
			"Apple 伺服器暫時異常（HTTP %d），請稍後重試",
			"Apple サーバーが一時的に利用できません（HTTP %d）。時間をおいて再試行してください",
		), status)
	}
	return pickLang(
		"Apple server temporarily unavailable — try again later",
		"Apple 服务器暂时异常，请稍后重试",
		"Apple 伺服器暫時異常，請稍後重試",
		"Apple サーバーが一時的に利用できません。時間をおいて再試行してください",
	)
}

func DownloadErrAccessDenied(status int) string {
	if status > 0 {
		return fmt.Sprintf(pickLang(
			"Server denied access (HTTP %d) — check account or network region",
			"服务器拒绝访问（HTTP %d），请检查账号或网络区域",
			"伺服器拒絕存取（HTTP %d），請檢查帳號或網路區域",
			"サーバーにアクセスを拒否されました（HTTP %d）。アカウントや地域を確認してください",
		), status)
	}
	return pickLang(
		"Server denied access — check account or network region",
		"服务器拒绝访问，请检查账号或网络区域",
		"伺服器拒絕存取，請檢查帳號或網路區域",
		"サーバーにアクセスを拒否されました。アカウントや地域を確認してください",
	)
}

func DownloadErrRemoteWrapperBusy() string {
	return pickLang(
		"Remote wrapper decryption slots are busy (timed out)",
		"远程 Wrapper 解密并发已满，等待超时",
		"遠端 Wrapper 解密並行已滿，等待逾時",
		"リモート Wrapper の復号スロットが混雑してタイムアウトしました",
	)
}

func DownloadErrRemoteWrapperHTTP(status int) string {
	if status > 0 {
		return fmt.Sprintf(pickLang(
			"Remote wrapper returned an error (HTTP %d)",
			"远程 Wrapper 返回异常（HTTP %d）",
			"遠端 Wrapper 回傳異常（HTTP %d）",
			"リモート Wrapper がエラーを返しました（HTTP %d）",
		), status)
	}
	return pickLang(
		"Remote wrapper returned an unexpected response",
		"远程 Wrapper 返回了异常响应",
		"遠端 Wrapper 回傳了異常回應",
		"リモート Wrapper から予期しない応答が返されました",
	)
}

func DownloadErrRemoteWrapperUnreachable() string {
	return pickLang(
		"Could not reach remote wrapper — check its address and network",
		"连接远程 Wrapper 超时或失败，请检查地址与网络",
		"連線遠端 Wrapper 逾時或失敗，請檢查位址與網路",
		"リモート Wrapper に接続できませんでした。アドレスとネットワークを確認してください",
	)
}

func DownloadErrEngineUnreachable() string {
	return pickLang(
		"Cannot reach the Apple Music engine",
		"无法连接到 Apple Music 解密引擎",
		"無法連線至 Apple Music 解密引擎",
		"Apple Music エンジンに接続できません",
	)
}

func DownloadErrTransferStalled() string {
	return pickLang(
		"Download stalled (no data received)",
		"下载连接卡住（长时间无数据传输）",
		"下載連線卡住（長時間無資料傳輸）",
		"ダウンロードが停滞しました（データ受信なし）",
	)
}

func DownloadErrNetworkTimeout() string {
	return pickLang(
		"Network request timed out — check your connection or proxy",
		"网络请求超时，请检查网络连接或代理设置",
		"網路請求逾時，請檢查網路連線或代理設定",
		"ネットワークリクエストがタイムアウトしました。接続またはプロキシを確認してください",
	)
}

func DownloadErrConnectionDropped() string {
	return pickLang(
		"Connection dropped before the transfer finished",
		"网络连接意外中断，数据传输未完成",
		"網路連線意外中斷，資料傳輸未完成",
		"転送完了前にネットワーク接続が切断されました",
	)
}

func DownloadErrProxyFailed() string {
	return pickLang(
		"Failed to connect to proxy server — check proxy settings",
		"代理服务器连接失败，请检查代理地址与端口",
		"代理伺服器連線失敗，請檢查代理位址與連接埠",
		"プロキシサーバーへの接続に失敗しました。プロキシ設定を確認してください",
	)
}

func DownloadErrDNSFailed() string {
	return pickLang(
		"DNS lookup failed — check your network or DNS settings",
		"域名解析失败，请检查 DNS 或网络连接",
		"網域名稱解析失敗，請檢查 DNS 或網路連線",
		"DNS 名前解決に失敗しました。ネットワークまたは DNS 設定を確認してください",
	)
}

func DownloadErrConnectFailed() string {
	return pickLang(
		"Unable to connect to server — check your network or proxy",
		"无法连接到服务器，请检查网络或代理设置",
		"無法連線至伺服器，請檢查網路或代理設定",
		"サーバーに接続できません。ネットワークまたはプロキシを確認してください",
	)
}

func DownloadErrTLSFailed() string {
	return pickLang(
		"TLS certificate check failed — check system clock or proxy",
		"安全连接（TLS/证书）校验失败，请检查系统时间或网络代理",
		"安全連線（TLS/憑證）驗證失敗，請檢查系統時間或網路代理",
		"TLS 証明書検証に失敗しました。システム時刻やプロキシを確認してください",
	)
}

func DownloadErrPlaybackLicenseRejected() string {
	return pickLang(
		"Apple denied playback authorization (3062)",
		"Apple 拒绝播放授权（3062）",
		"Apple 拒絕播放授權（3062）",
		"Apple が再生を許可しませんでした（3062）",
	)
}

func DownloadErrDecryptFailed() string {
	return pickLang(
		"Audio decryption failed (FairPlay key error)",
		"音频解密失败（FairPlay 密钥获取或解密出错）",
		"音訊解密失敗（FairPlay 金鑰取得或解密出錯）",
		"音声の復号に失敗しました（FairPlay キーエラー）",
	)
}

func DownloadErrIntegrityFailed() string {
	return pickLang(
		"Downloaded audio failed integrity check (corrupted data)",
		"音频文件完整性校验未通过（下载数据可能损坏）",
		"音訊檔案完整性驗證未通過（下載資料可能損壞）",
		"音声ファイルの整合性チェックに失敗しました（データ破損の可能性）",
	)
}

func DownloadErrMuxTagFailed() string {
	return pickLang(
		"Failed to mux audio or write metadata tags",
		"写入音频封装或标签元数据失败",
		"寫入音訊封裝或標籤中繼資料失敗",
		"音声のマルチプレクスまたはタグ書き込みに失敗しました",
	)
}

func DownloadErrDiskFull() string {
	return pickLang(
		"Disk full — free up space on the downloads or temp drive",
		"磁盘空间不足，请清理下载目录或临时目录所在磁盘",
		"磁碟空間不足，請清理下載目錄或暫存目錄所在磁碟",
		"ディスク容量が不足しています。保存先または一時フォルダの空き容量を確保してください",
	)
}

func DownloadErrPermissionDenied() string {
	return pickLang(
		"Permission denied writing to folder — check directory permissions",
		"无权写入目标目录，请检查文件夹权限或更换保存路径",
		"無權寫入目標目錄，請檢查資料夾權限或更換儲存路徑",
		"フォルダへの書き込み権限がありません。ディレクトリの権限を確認してください",
	)
}

func DownloadErrPathTooLong() string {
	return pickLang(
		"Output file path is too long — shorten the downloads folder or path template in Settings → Files",
		"生成的文件路径过长，请缩短「设置 → 文件」的路径模板或下载目录",
		"產生的檔案路徑過長，請縮短「設定 → 檔案」的路徑範本或下載目錄",
		"出力ファイルパスが長すぎます。「設定 → ファイル」のパス形式または保存先を短くしてください",
	)
}

func DownloadErrFolderUnavailable() string {
	return pickLang(
		"Downloads or temp folder unavailable — check paths in Settings → Files",
		"下载目录或临时目录不可用，请在「设置 → 文件」中检查路径",
		"下載目錄或暫存目錄不可用，請在「設定 → 檔案」中檢查路徑",
		"保存先または一時フォルダが利用できません。「設定 → ファイル」でパスを確認してください",
	)
}

func DownloadErrDBBusy() string {
	return pickLang(
		"Local database is busy — retry shortly",
		"本地数据库正忙，请稍后重试",
		"本機資料庫忙碌中，請稍後重試",
		"ローカルデータベースが使用中です。しばらくして再試行してください",
	)
}

func DownloadErrCoverNotProvided() string {
	return pickLang(
		"No artwork provided by Apple Music",
		"Apple Music 未提供此封面素材",
		"Apple Music 未提供此封面素材",
		"Apple Music からアートワークが提供されていません",
	)
}

func DownloadErrCoverBgTimeout() string {
	return pickLang(
		"Background cover save timed out (audio unaffected)",
		"后台保存封面超时（不影响已下载音频）",
		"背景儲存封面逾時（不影響已下載音訊）",
		"バックグラウンドでのカバー保存がタイムアウトしました（音声には影響なし）",
	)
}

func DownloadErrNoLyrics() string {
	return pickLang(
		"No lyrics available on Apple Music for this track",
		"Apple Music 未提供该曲目的歌词",
		"Apple Music 未提供該曲目的歌詞",
		"Apple Music にこのトラックの歌詞がありません",
	)
}

func DownloadErrHookShutdown() string {
	return pickLang(
		"Not run because the backend shut down",
		"后端已关闭，未执行",
		"後端已關閉，未執行",
		"バックエンド終了のため未実行",
	)
}

func DownloadErrHookHTTP(status int) string {
	return fmt.Sprintf(pickLang(
		"Endpoint returned HTTP %d",
		"接口返回 HTTP %d",
		"端點回傳 HTTP %d",
		"エンドポイントが HTTP %d を返しました",
	), status)
}

func DownloadErrTracksFailedCount(n int) string {
	if n == 1 {
		return pickLang("1 track failed", "有 1 首曲目下载失败", "有 1 首曲目下載失敗", "1 曲のダウンロードに失敗")
	}
	return fmt.Sprintf(pickLang(
		"%d tracks failed",
		"有 %d 首曲目下载失败",
		"有 %d 首曲目下載失敗",
		"%d 曲のダウンロードに失敗",
	), n)
}

func DownloadErrStoredSettingsUnreadable() string {
	return pickLang(
		"Stored job settings are unreadable — remove and re-add the link",
		"该任务的配置记录已损坏，请删除后重新添加链接",
		"該任務的設定記錄已損毀，請刪除後重新加入連結",
		"保存されたジョブ設定を読み取れません。削除してリンクを再追加してください",
	)
}

func DownloadErrInternalPanic() string {
	return pickLang(
		"Internal processing error — retry or check Logs for details",
		"内部处理异常，请重试或在日志页查看详情",
		"內部處理異常，請重試或在日誌頁檢視詳情",
		"内部処理エラーが発生しました。再試行するかログを確認してください",
	)
}

func DownloadErrRunIncomplete() string {
	return pickLang(
		"Run ended unexpectedly before finishing — please retry",
		"任务意外中断，未能完成全部曲目，请重试",
		"任務意外中斷，未能完成全部曲目，請重試",
		"完了前に処理が中断されました。再試行してください",
	)
}

func ActivityRetryingAttempt(track string, attempt, maxAttempts int) string {
	if track == "" {
		if attempt > 0 && maxAttempts > 0 {
			return fmt.Sprintf(pickLang(
				"Retrying (%d/%d)",
				"正在重试（%d/%d）",
				"正在重試（%d/%d）",
				"再試行中（%d/%d）",
			), attempt, maxAttempts)
		}
		return pickLang("Retrying", "正在重试", "正在重試", "再試行中")
	}
	if attempt > 0 && maxAttempts > 0 {
		return fmt.Sprintf(pickLang(
			"%s: retrying (%d/%d)",
			"%s：正在重试（%d/%d）",
			"%s：正在重試（%d/%d）",
			"%s: 再試行中（%d/%d）",
		), track, attempt, maxAttempts)
	}
	return ActivityTrackRetrying(track)
}

func ActivityGaveUpJob() string {
	return pickLang("Gave up", "重试耗尽", "重試耗盡", "再試行上限に到達")
}
