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
	return pickLang("Connect to a library to enable playback.", "连接到资料库后即可启用播放。", "連線到資料庫後即可啟用播放。", "ライブラリに接続すると再生を利用できます。")
}
func PlayerSoundCheck() string {
	return pickLang("Sound Check", "音量平衡", "音量平衡", "音量を自動調整")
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
func PlayerPreview() string {
	return pickLang("Preview", "预览", "預覽", "プレビュー")
}
func PlayerPiP() string {
	return pickLang("Picture in Picture", "画中画", "子母畫面", "ピクチャ・イン・ピクチャ")
}
func PlayerVideoQuality() string {
	return pickLang("Video Quality", "视频画质", "影片畫質", "画質")
}
func PlayerVideoUnavailable() string {
	return pickLang("Source unavailable", "片源不可用", "片源無法使用", "再生元を利用できません")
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
func PlayerAudioQuality() string {
	return pickLang("Audio Quality", "音频质量", "音訊品質", "音質")
}
func PlayerQualitySettings() string {
	return pickLang("Audio Quality Settings", "音频质量设置", "音訊品質設定", "音質設定")
}
func PlayerMoreCodecs() string {
	return pickLang("More codecs", "更多编码", "更多編碼", "その他のコーデック")
}
func PlayerHiddenInMore() string {
	return pickLang("In More", "收在更多", "收在更多", "その他")
}
func PlayerNotAvailableOnTrack() string {
	return pickLang("Not available", "此曲暂无", "此曲暫無", "対象外")
}
func PlayerAtmosHeadphones() string {
	return pickLang("Dolby Atmos · Headphones", "Dolby Atmos · 耳机", "Dolby Atmos · 耳機", "Dolby Atmos・ヘッドフォン")
}
func PlayerAtmosSpeakers() string {
	return pickLang("Dolby Atmos · Speakers", "Dolby Atmos · 扬声器", "Dolby Atmos · 揚聲器", "Dolby Atmos・スピーカー")
}
func PlayerPinToMenu(name string) string {
	return pickLang("Show "+name+" in menu", "将"+name+"放到外层", "將"+name+"放到外層", name+"を外側に表示")
}
func PlayerMoveToMore(name string) string {
	return pickLang("Move "+name+" to More", "将"+name+"收进更多", "將"+name+"收進更多", name+"をその他へ移動")
}
func PlayerStreamQuality() string {
	return pickLang("Streaming quality", "在线音质", "串流音質", "ストリーミング音質")
}
func PlayerStreamHelp() string {
	return pickLang("Applies from the next song. Downloads play first.", "从下一首生效，优先播放已下载的文件。", "從下一首生效，優先播放已下載的檔案。", "次の曲から適用し、ダウンロード済みの曲を優先します。")
}
func PlayerStreamAppliesNext() string {
	return pickLang("Applies from the next song.", "从下一首生效。", "從下一首生效。", "次の曲から適用されます。")
}
func PlayerEfficient() string {
	return pickLang("Data Saver", "节省流量", "節省流量", "データ節約")
}
func PlayerHigh() string {
	return pickLang("High Quality", "高音质", "高音質", "高音質")
}
func PlayerLossless() string {
	return pickLang("Lossless", "无损", "無損", "ロスレス")
}
func PlayerHiRes() string {
	return pickLang("Hi-Res Lossless", "高解析度无损", "高解析度無損", "ハイレゾロスレス")
}
func PlayerPolicy() string {
	return pickLang("Streaming preference", "播放偏好", "播放偏好", "再生時の優先設定")
}
func PlayerPreferQuality() string {
	return pickLang("Prefer quality", "音质优先", "音質優先", "音質優先")
}
func PlayerPreferStable() string {
	return pickLang("Prefer stability", "流畅优先", "順暢優先", "安定性優先")
}
func PlayerStrict() string {
	return pickLang("Selected quality only", "仅限所选音质", "僅限所選音質", "選択した音質のみ")
}
func PlayerQualityHelp() string {
	return pickLang("Use another available quality when needed.", "所选音质不可用时，尝试其他可用音质。", "所選音質無法使用時，嘗試其他可用音質。", "選んだ音質がない場合は、ほかの音質で再生します。")
}
func PlayerStableHelp() string {
	return pickLang("Try stereo AAC first to reduce buffering.", "优先播放立体声 AAC，减少缓冲。", "優先播放立體聲 AAC，減少緩衝。", "ステレオ AAC を優先し、読み込み待ちを減らします。")
}
func PlayerStrictHelp() string {
	return pickLang("Playback stops if the requested quality is unavailable.", "歌曲没有所选音质时停止播放。", "歌曲沒有所選音質時停止播放。", "選んだ音質がない曲は再生しません。")
}
func PlayerUnavailable() string {
	return pickLang("Selected quality unavailable", "所选音质不可用", "所選音質無法使用", "選んだ音質は利用できません")
}
func PlayerOff() string {
	return pickLang("Off", "关闭", "關閉", "オフ")
}
func PlayerHeadphones() string {
	return pickLang("Headphones", "耳机", "耳機", "ヘッドフォン")
}
func PlayerSpeakers() string {
	return pickLang("Speakers", "扬声器", "揚聲器", "スピーカー")
}
func PlayerAtmosHelp() string {
	return pickLang("When available, use the stereo AAC mix for your listening setup.", "开启后，支持的歌曲使用对应的立体声 AAC 混音。", "開啟後，支援的歌曲會以對應的立體聲 AAC 混音播放。", "対応する曲を、選んだ機器向けのステレオ AAC で再生します。")
}
func PlayerOutput() string {
	return pickLang("Audio output", "输出设备", "輸出裝置", "出力デバイス")
}
func PlayerSystemOutput() string {
	return pickLang("System default", "跟随系统", "跟隨系統", "システムデフォルト")
}
func PlayerOutputHelp() string {
	return pickLang("Applies to this player only.", "仅切换播放器的输出设备。", "只切換播放器的輸出裝置。", "このプレーヤーの出力先だけを変更します。")
}
func PlayerOutputMissing() string {
	return pickLang("Device unavailable", "设备不可用", "裝置無法使用", "デバイスが見つかりません")
}
func PlayerOutputError() string {
	return pickLang("Couldn’t switch output. Choose another device.", "输出切换失败，请选择其他设备。", "輸出切換失敗，請選擇其他裝置。", "出力を切り替えられません。ほかの機器を選んでください。")
}
func PlayerOutputMix() string {
	return pickLang("Mixer", "混音", "混音", "ミキサー")
}
func PlayerOutputDevice() string {
	return pickLang("Device", "设备", "裝置", "デバイス")
}
func PlayerFallback() string {
	return pickLang("Alternative quality", "已切换音质", "已切換音質", "別の音質")
}
func PlayerTransition() string {
	return pickLang("Track transitions", "歌曲衔接", "歌曲銜接", "曲の切り替え")
}
func PlayerTransitionHelp() string {
	return pickLang("Applies when you start a new queue.", "下次开始播放新队列时生效。", "下次開始播放新佇列時套用。", "次に新しいキューを再生するときに適用します。")
}
func PlayerGapless() string {
	return pickLang("Gapless", "无缝播放", "無縫播放", "ギャップレス")
}
func PlayerCrossfade() string {
	return pickLang("Crossfade", "交叉淡化", "交叉淡化", "クロスフェード")
}
func PlayerSoundHelp() string {
	return pickLang("Reduce loudness differences between songs.", "减小歌曲之间的音量差异。", "減少歌曲之間的音量差異。", "曲ごとの音量差を抑えます。")
}
func PlayerHistory() string {
	return pickLang("Use Listening History", "使用收听历史记录", "使用聆聽記錄", "再生履歴を使用")
}
func PlayerHistoryHelp() string {
	return pickLang("Share new plays with Apple Music for recommendations and Replay.", "向 Apple Music 同步播放记录，用于推荐和年度回顾。", "向 Apple Music 同步播放記錄，用於推薦和年度回顧。", "再生した曲を Apple Music のおすすめとリプレイに反映します。")
}
func PlayerRateTitle() string {
	return pickLang("Match sample rate", "匹配采样率", "符合取樣率", "サンプルレートを合わせる")
}
func PlayerRateHelp() string {
	return pickLang("Changing the Mac’s output rate may briefly interrupt other audio.", "让 Mac 跟随歌曲采样率，切换时其他声音可能短暂停顿。", "讓 Mac 跟隨歌曲取樣率，切換時其他聲音可能短暫中斷。", "Mac の出力を曲に合わせます。切り替え時にほかの音が一時的に途切れる場合があります。")
}
func PlayerLyricDetail() string {
	return pickLang("Second lyric line", "歌词副行", "歌詞副行", "歌詞の補助表示")
}
func PlayerTranslation() string {
	return pickLang("Translation", "翻译", "翻譯", "翻訳")
}
func PlayerPronunciation() string {
	return pickLang("Pronunciation", "注音", "注音", "読み方")
}
func PlayerCache() string {
	return pickLang("Streaming cache", "播放缓存", "播放快取", "ストリーミングキャッシュ")
}
func PlayerCacheHelp() string {
	return pickLang("Clearing this cache keeps your downloads.", "清理缓存会保留已下载的歌曲。", "清除快取會保留已下載的歌曲。", "キャッシュを消去してもダウンロード済みの曲は残ります。")
}
func PlayerCacheError() string {
	return pickLang("Couldn’t access the cache. Try again.", "无法读写缓存，请重试。", "無法存取快取，請再試一次。", "キャッシュにアクセスできません。もう一度お試しください。")
}
func PlayerFollowsApp() string {
	return pickLang("The player updates automatically with AMDL.", "播放器随 AMDL 自动更新。", "播放器隨 AMDL 自動更新。", "プレーヤーは AMDL と一緒に自動更新されます。")
}
func PlayerUpdating() string {
	return pickLang("Updating the player for this version of AMDL…", "正在更新与当前 AMDL 版本匹配的播放器…", "正在更新與目前 AMDL 版本相符的播放器…", "このバージョンの AMDL 用にプレーヤーを更新中…")
}
func PlayerRetryUpdate() string {
	return pickLang("Update failed. Retry to resume playback.", "播放器更新失败，重试成功后可继续播放。", "播放器更新失敗，請重試以繼續播放。", "更新できませんでした。再生するには再試行してください。")
}
func PlayerFullscreen() string {
	return pickLang("Fullscreen", "全屏", "全螢幕", "フルスクリーン")
}
func PlayerExitFullscreen() string {
	return pickLang("Exit fullscreen", "退出全屏", "結束全螢幕", "フルスクリーンを終了")
}
