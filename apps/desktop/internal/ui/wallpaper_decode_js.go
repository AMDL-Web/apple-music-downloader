//go:build js

package ui

import (
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/browserimage"
)

const wallpaperMaxSideJS = 1920

// Keep only a thumbnail while blur is on. The user can still turn it off
// later, at which point the full image is decoded from the retained bytes.
func decodeWallpaperEntry(raw []byte, needFull bool) (*wallpaperEntry, error) {
	if err := validateWallpaperDimensions(raw); err != nil {
		return nil, err
	}
	limit := wallpaperSmallSide
	if needFull {
		limit = wallpaperMaxSideJS
	}
	ib, err := browserimage.Decode(raw, limit)
	if err != nil {
		return decodeWallpaperEntryGo(raw, needFull)
	}
	defer ib.Close()
	small, err := ib.Fit(wallpaperSmallSide)
	if err != nil {
		return decodeWallpaperEntryGo(raw, needFull)
	}
	sw, sh := small.Rect.Dx(), small.Rect.Dy()
	entry := &wallpaperEntry{small: rgbaBytesToFloatRGB(small.Pix, sw, sh), sw: sw, sh: sh, loaded: true}
	if needFull {
		full, err := ib.Fit(wallpaperMaxSideJS)
		if err != nil {
			return decodeWallpaperEntryGo(raw, true)
		}
		entry.bmp = ui.NewBitmap(full)
	} else {
		entry.raw = raw
	}
	return entry, nil
}

func decodeWallpaperFull(raw []byte) (*ui.Bitmap, error) {
	if err := validateWallpaperDimensions(raw); err != nil {
		return nil, err
	}
	ib, err := browserimage.Decode(raw, wallpaperMaxSideJS)
	if err != nil {
		return decodeWallpaperFullGo(raw)
	}
	defer ib.Close()
	full, err := ib.Fit(wallpaperMaxSideJS)
	if err != nil {
		return decodeWallpaperFullGo(raw)
	}
	return ui.NewBitmap(full), nil
}
