package locales

func DownloadOverwriteChanged() string {
	return pickLang(
		"The files have changed. Review them before downloading again.",
		"待覆盖文件已变化，请重新确认。",
		"要覆寫的檔案已變更，請重新確認。",
		"上書きするファイルが変わりました。もう一度確認してください。",
	)
}

func DownloadOverwriteNeedsUpgrade() string {
	return pickLang(
		"Update the server to confirm which files to replace.",
		"请更新服务端以确认覆盖范围。",
		"請更新伺服器以確認覆寫範圍。",
		"上書きするファイルを確認するにはサーバーを更新してください。",
	)
}
