package locales

import "fmt"

func PlayerTitle() string { return pickLang("Playback", "播放", "播放", "再生") }
func PlayerSoundCheck() string {
	return pickLang("Sound Check", "音量平衡", "音量平衡", "音量を自動調整")
}
func PlayerPlayAll() string {
	return pickLang("Play all", "播放全部", "播放全部", "すべて再生")
}
func PlayerNoPlayableSongs() string {
	return pickLang("No playable songs", "没有可播放的歌曲", "沒有可播放的歌曲", "再生できる曲がありません")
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
func PlayerVideoPreviewAccount() string {
	return pickLang(
		"Preview only · Full video requires a local account",
		"仅预览 · 完整 MV 需登录本地账号",
		"僅預覽 · 完整 MV 需登入本機帳號",
		"プレビューのみ · フル再生にはローカルアカウントが必要",
	)
}
func PlayerVideoPreviewBrowser() string {
	return pickLang(
		"Preview only · Full video unsupported in this browser",
		"仅预览 · 当前浏览器不支持完整视频",
		"僅預覽 · 目前瀏覽器不支援完整影片",
		"プレビューのみ · このブラウザはフル再生に非対応です",
	)
}
func PlayerVideoPreviewUnavailable() string {
	return pickLang(
		"Preview only · Full video unavailable",
		"仅预览 · 完整 MV 暂不可用",
		"僅預覽 · 完整 MV 暫時無法使用",
		"プレビューのみ · フル映像を利用できません",
	)
}
func PlayerVideoPreviewSignIn() string {
	return pickLang("Sign in", "去登录", "去登入", "サインイン")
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
func PlayerSlowConnection() string {
	return pickLang("Slow connection", "连接较慢", "連線較慢", "接続が遅い")
}
func PlayerSlowBuffering() string {
	return pickLang("Slow connection, buffering", "当前连接较慢，正在缓冲", "目前連線較慢，正在緩衝", "接続が遅いためバッファ中")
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
func PlayerAtmosSpatial() string {
	return pickLang("Dolby Atmos · Spatial", "Dolby Atmos · 空间音频", "Dolby Atmos · 空間音訊", "Dolby Atmos・空間オーディオ")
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
	return pickLang("Use Dolby Atmos when available, with native 3D rendering or stereo mix.", "优先播放 Dolby Atmos，可选原生 3D 渲染或立体声混音。", "優先播放 Dolby Atmos，可選原生 3D 渲染或立體聲混音。", "対応曲で Dolby Atmos（ネイティブ3Dまたはステレオ）を再生します。")
}
func PlayerSpatial() string {
	return pickLang("Spatial Stage", "全景声舞台", "全景聲舞台", "空間ステージ")
}
func PlayerSpatialMode() string {
	return pickLang("Spatial (EC-3)", "原生空间 (EC-3)", "原生空間 (EC-3)", "空間 (EC-3)")
}
func PlayerSpatialOutput() string {
	return pickLang("Spatial output", "空间声道输出", "空間聲道輸出", "空間オーディオ出力")
}
func PlayerSpatialOutputHelp() string {
	return pickLang("Output layout for Dolby Atmos (EC-3). Binaural works with any headphones.", "Dolby Atmos (EC-3) 输出布局，双耳模式支持任意耳机。", "Dolby Atmos (EC-3) 輸出配置，雙耳模式支援任意耳機。", "Dolby Atmos (EC-3) の出力構成。バイノーラルは任意のヘッドフォンに対応。")
}
func PlayerBinaural() string {
	return pickLang("Binaural", "耳机双耳", "耳機雙耳", "バイノーラル")
}
func PlayerSpatialOrbit() string {
	return pickLang("Orbit", "轨道", "軌道", "オービット")
}
func PlayerSpatialFirstPerson() string {
	return pickLang("First person", "第一人称", "第一人稱", "一人称")
}
func PlayerSpatialTour() string {
	return pickLang("Tour", "环游", "環遊", "ツアー")
}
func PlayerSpatialWalk() string {
	return pickLang("Walk", "漫步", "漫步", "移動")
}
func PlayerSpatialFocus() string {
	return pickLang("Focus", "聚焦", "聚焦", "フォーカス")
}
func PlayerSpatialHeight() string {
	return pickLang("Height", "高度", "高度", "高さ")
}
func PlayerSpatialReset() string {
	return pickLang("Reset", "重置", "重設", "リセット")
}
func PlayerSpatialRestoreAll() string {
	return pickLang("Restore all", "恢复全部", "恢復全部", "すべて戻す")
}
func PlayerSpatialMuteAll() string {
	return pickLang("Mute all", "关闭全部", "關閉全部", "すべてオフ")
}
func PlayerSpatialRoom() string {
	return pickLang("Room", "空间", "空間", "空間")
}
func PlayerSpatialRoomDry() string {
	return pickLang("Dry", "干声", "乾聲", "ドライ")
}
func PlayerSpatialRoomNear() string {
	return pickLang("Near", "近场", "近場", "近")
}
func PlayerSpatialRoomMid() string {
	return pickLang("Mid", "中场", "中場", "中")
}
func PlayerSpatialRoomFar() string {
	return pickLang("Far", "远场", "遠場", "遠")
}
func PlayerSpatialDynamics() string {
	return pickLang("Dynamics", "动态响度", "動態響度", "ダイナミクス")
}
func PlayerSpatialHeadModel() string {
	return pickLang("Head model", "人头模型", "人頭模型", "頭部モデル")
}
func PlayerSpatialHeadTrack() string {
	return pickLang("Head tracking", "头部追踪", "頭部追蹤", "ヘッドトラッキング")
}
func PlayerSpatialControls() string {
	return pickLang("Spatial controls", "声场调校", "聲場調校", "音場コントロール")
}
func PlayerSpatialFront() string {
	return pickLang("FRONT", "正前", "正前", "前方")
}
func PlayerSpatialBack() string {
	return pickLang("BACK", "后方", "後方", "後方")
}
func PlayerSpatialLeft() string {
	return pickLang("LEFT", "左侧", "左側", "左")
}
func PlayerSpatialRight() string {
	return pickLang("RIGHT", "右侧", "右側", "右")
}
func PlayerSpatialSwitchPrompt() string {
	return pickLang("Switch this track to Dolby Atmos (EC-3) for live 3D object audio.", "将此曲切换至 Dolby Atmos (EC-3)，开启实时 3D 对象声场。", "將此曲切換至 Dolby Atmos (EC-3)，開啟即時 3D 物件聲場。", "Dolby Atmos (EC-3) に切り替えるとリアルタイム 3D 音場を体験できます。")
}
func PlayerSpatialSwitchAction() string {
	return pickLang("Switch to Dolby Atmos", "切换至 Dolby Atmos", "切換至 Dolby Atmos", "Dolby Atmos に切り替え")
}
func PlayerSpatialUnavailable() string {
	return pickLang("This track has no Dolby Atmos (EC-3) stream.", "此曲暂未提供 Dolby Atmos (EC-3) 音轨。", "此曲暫未提供 Dolby Atmos (EC-3) 音軌。", "この曲には Dolby Atmos (EC-3) 音源がありません。")
}
func PlayerSpatialLoading() string {
	return pickLang("Checking Dolby Atmos streams…", "正在检测 Dolby Atmos 音轨…", "正在偵測 Dolby Atmos 音軌…", "Dolby Atmos 音源を確認中…")
}
func PlayerSpatialHint() string {
	return pickLang("Drag to turn · Right-drag to orbit · Click to solo · Alt-click to mute · WASD", "左键转头 · 右键旋转视角 · 点击光球独奏 · Alt 点击静音 · WASD 漫步", "左鍵轉頭 · 右鍵旋轉視角 · 點擊光球獨奏 · Alt 點擊靜音 · WASD 漫步", "ドラッグで回転・右で旋回・クリックでソロ・Alt併用で消音・WASD移動")
}
func PlayerSpatialSolo() string {
	return pickLang("Solo", "独奏", "獨奏", "ソロ")
}
func PlayerSpatialMute() string {
	return pickLang("Mute", "静音", "靜音", "ミュート")
}
func PlayerSpatialObjectLabel(n int) string {
	return fmt.Sprintf(pickLang("Obj %d", "对象 %d", "物件 %d", "オブジェクト %d"), n)
}
func PlayerSpatialStatus(objects int, target string) string {
	return fmt.Sprintf(pickLang(
		"Dolby Atmos · %d Obj · %s",
		"Dolby Atmos · %d 对象 · %s",
		"Dolby Atmos · %d 物件 · %s",
		"Dolby Atmos · %d オブジェクト · %s",
	), objects, target)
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
func PlayerLyricSize() string {
	return pickLang("Lyric text size", "歌词字号", "歌詞字號", "歌詞の文字サイズ")
}
func PlayerLyricSizeHelp() string {
	return pickLang("50–200% of standard size; applies immediately.", "支持 50–200% 自由调节，修改后立即生效。", "支援 50–200% 自由調整，修改後立即生效。", "50〜200% の範囲で調整でき、即座に反映します。")
}
func PlayerLyricSizeHint() string {
	return pickLang("Enter a percentage between 50 and 200.", "请输入 50–200 之间的整数百分比。", "請輸入 50–200 之間的整數百分比。", "50〜200 の整数パーセントを入力してください。")
}
func PlayerLyricSizeSmall() string {
	return pickLang("Small · 85%", "较小 · 85%", "較小 · 85%", "小 · 85%")
}
func PlayerLyricSizeStandard() string {
	return pickLang("Standard · 100%", "标准 · 100%", "標準 · 100%", "標準 · 100%")
}
func PlayerLyricSizeLarge() string {
	return pickLang("Large · 115%", "较大 · 115%", "較大 · 115%", "大 · 115%")
}
func PlayerLyricSizeExtraLarge() string {
	return pickLang("Extra Large · 130%", "特大 · 130%", "特大 · 130%", "特大 · 130%")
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
func PlayerFullscreen() string {
	return pickLang("Fullscreen", "全屏", "全螢幕", "フルスクリーン")
}
func PlayerExitFullscreen() string {
	return pickLang("Exit fullscreen", "退出全屏", "結束全螢幕", "フルスクリーンを終了")
}
func PlayerNotchTitle() string {
	return pickLang("Notch Player", "刘海播放器", "劉海播放器", "ノッチプレーヤー")
}
func PlayerNotchShow() string {
	return pickLang("Show Notch Player", "显示刘海播放器", "顯示劉海播放器", "ノッチプレーヤーを表示")
}
func PlayerNotchShowHelp() string {
	return pickLang("Hover the top notch to control playback.", "悬停屏幕顶部刘海即可展开控制播放。", "懸停螢幕頂部劉海即可展開控制播放。", "画面上部のノッチにカーソルを合わせて再生を操作します。")
}
func PlayerNotchActivity() string {
	return pickLang("Live activity while playing", "播放时显示实时活动", "播放時顯示即時活動", "再生中にライブアクティビティを表示")
}
func PlayerNotchActivityHelp() string {
	return pickLang("Show artwork and levels beside the notch; may cover menu bar icons.", "在刘海两侧显示封面与实时波形，可能遮挡菜单栏图标。", "在劉海兩側顯示封面與即時波形，可能遮擋選單列圖示。", "ノッチ横にアートワークと波形を表示（メニューバーと重なる場合があります）。")
}
func PlayerNotchVirtual() string {
	return pickLang("Keep visible without a notch", "无刘海屏幕常驻显示", "無劉海螢幕常駐顯示", "ノッチのない画面でも常時表示")
}
func PlayerNotchVirtualHelp() string {
	return pickLang("When off, rest the pointer at the top center to open it.", "关闭后，将指针停在屏幕顶部中央即可展开，不遮挡菜单栏。", "關閉後，將游標停在螢幕頂部中央即可展開，不遮擋選單列。", "オフ時は画面上部中央にカーソルを置くと展開します。")
}
func PlayerNotchMiniTitle() string {
	return pickLang("AMDL Mini Player", "AMDL 迷你播放器", "AMDL 迷你播放器", "AMDL ミニプレーヤー")
}
func PlayerNotchGreetTitle() string {
	return pickLang("Control playback from the notch", "在刘海处即可控制播放", "在劉海處即可控制播放", "ノッチから再生を操作")
}
func PlayerNotchGreetHint() string {
	return pickLang("Rest the pointer here to pause or skip", "将指针停在这里即可暂停或切歌", "將游標停在這裡即可暫停或切歌", "カーソルを置くと操作可能")
}
func PlayerNotchGreetTopTitle() string {
	return pickLang("Control playback from the top edge", "在屏幕顶部即可控制播放", "在螢幕頂部即可控制播放", "画面上部から再生を操作")
}
func PlayerNotchGreetTopHint() string {
	return pickLang("Rest at top center to pause or skip", "停在顶部中央即可暂停或切歌", "停在頂部中央即可暫停或切歌", "上部中央に置くと操作可能")
}
func PlayerNotchTurnOn() string {
	return pickLang("Turn On", "开启", "開啟", "オンにする")
}
func PlayerNotchTurnOnLabel() string {
	return pickLang("Turn on Notch Player", "开启刘海播放器", "開啟劉海播放器", "ノッチプレーヤーをオンにする")
}
func PlayerNotchNotPlaying() string {
	return pickLang("Not Playing", "未在播放", "未在播放", "停止中")
}
func PlayerNotchOpen() string {
	return pickLang("Open", "打开", "開啟", "開く")
}
func PlayerNotchOpenNowPlaying() string {
	return pickLang("Open Now Playing", "打开正在播放", "開啟現正播放", "再生中画面を開く")
}
func PlayerNotchBuffering() string {
	return pickLang("Buffering…", "正在缓冲…", "正在緩衝…", "バッファ中…")
}
