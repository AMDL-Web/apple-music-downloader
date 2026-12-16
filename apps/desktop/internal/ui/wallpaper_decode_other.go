//go:build !js

package ui

import "github.com/egoist/mygo/ui"

func decodeWallpaperEntry(raw []byte, needFull bool) (*wallpaperEntry, error) {
	return decodeWallpaperEntryGo(raw, needFull)
}

func decodeWallpaperFull(raw []byte) (*ui.Bitmap, error) {
	return decodeWallpaperFullGo(raw)
}
