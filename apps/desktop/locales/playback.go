package locales

func PlayerTitle() string { return pickLang("Playback", "播放", "播放", "再生") }
func PlayerInstall() string {
	return pickLang("Install player", "安装播放器", "安裝播放器", "プレーヤーを追加")
}
func PlayerUpdate() string {
	return pickLang("Update player", "更新播放器", "更新播放器", "プレーヤーを更新")
}
func PlayerRemove() string { return pickLang("Uninstall", "卸载", "解除安裝", "削除") }
func PlayerBusy() string {
	return pickLang("Working…", "处理中…", "處理中…", "処理中…")
}
func PlayerInstallError() string {
	return pickLang("Couldn’t change the installation. Try again.", "操作失败，请重试。", "操作失敗，請重試。", "処理に失敗しました。もう一度お試しください。")
}
func PlayerHelp() string {
	return pickLang("Play downloads first, then stream with your subscription.", "优先播放已下载的歌曲，其余使用订阅在线播放。", "優先播放已下載的歌曲，其餘使用訂閱串流播放。", "ダウンロード済みの曲を優先し、他の曲はサブスクリプションで再生します。")
}
func PlayerLocalOnly() string {
	return pickLang("Available when this app runs the local library.", "仅在桌面应用直接管理本机资料库时可用。", "只在桌面應用程式直接管理本機資料庫時可用。", "デスクトップアプリでローカルライブラリを管理する場合に利用できます。")
}
func PlayerSoundCheck() string {
	return pickLang("Sound Check", "音量平衡", "音量平衡", "音量を自動調整")
}
func PlayerMatchRate() string {
	return pickLang("Match the device sample rate to the music", "让设备采样率跟随歌曲", "讓裝置取樣率跟隨歌曲", "曲に合わせてデバイスのサンプルレートを変更")
}
func PlayerPlayAll() string {
	return pickLang("Play all", "播放全部", "播放全部", "すべて再生")
}
func PlayerPlay() string  { return pickLang("Play", "播放", "播放", "再生") }
func PlayerPause() string { return pickLang("Pause", "暂停", "暫停", "一時停止") }
func PlayerStop() string {
	return pickLang("Stop and close", "停止并关闭", "停止並關閉", "再生を停止して閉じる")
}
func PlayerNext() string { return pickLang("Next track", "下一首", "下一首", "次の曲") }
func PlayerPrevious() string {
	return pickLang("Previous track", "上一首", "上一首", "前の曲")
}
func PlayerVolume() string { return pickLang("Volume", "音量", "音量", "音量") }
func PlayerSeek() string {
	return pickLang("Playback position", "播放进度", "播放進度", "再生位置")
}
func PlayerShuffle() string {
	return pickLang("Shuffle", "随机播放", "隨機播放", "シャッフル")
}
func PlayerRepeat() string { return pickLang("Repeat", "循环播放", "循環播放", "リピート") }
func PlayerRepeatOne() string {
	return pickLang("Repeat one", "单曲循环", "單曲循環", "1曲リピート")
}
func PlayerCollapse() string {
	return pickLang("Minimize player", "收起播放器", "收起播放器", "プレーヤーをたたむ")
}
func PlayerMute() string { return pickLang("Mute", "静音", "靜音", "消音") }
func PlayerUnmute() string {
	return pickLang("Unmute", "取消静音", "取消靜音", "消音を解除")
}
func PlayerNow() string { return pickLang("Now Playing", "正在播放", "現正播放", "再生中") }
func PlayerQueue() string {
	return pickLang("Play Queue", "播放队列", "播放佇列", "再生キュー")
}
func PlayerLyrics() string { return pickLang("Lyrics", "歌词", "歌詞", "歌詞") }
func PlayerNoLyrics() string {
	return pickLang("No lyrics available", "暂无歌词", "尚無歌詞", "歌詞がありません")
}
func PlayerLocal() string {
	return pickLang("Downloaded", "已下载", "已下載", "ダウンロード済み")
}
func PlayerOnline() string { return pickLang("Streaming", "在线", "線上", "ストリーミング") }
func PlayerFailed() string {
	return pickLang("Can’t play this track", "无法播放此曲", "無法播放這首歌", "この曲を再生できません")
}
func PlayerAccount() string {
	return pickLang("Sign in to stream", "登录后可在线播放", "登入後即可線上播放", "サインインして再生")
}
func PlayerReinstall() string {
	return pickLang("Reinstall the player in Settings", "请在设置中重新安装播放器", "請在設定中重新安裝播放器", "設定でプレーヤーを再インストール")
}
