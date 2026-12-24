//go:build !js

package app

import (
	"net/http"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"

	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/drm"
	"amdl/internal/themes"
)

func (a *App) pickImageFile(done func(name, contentType string, data []byte, err string)) {
	if done == nil {
		return
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent: a.win,
			Title:  "Choose background image",
			Filters: []mygo.FileFilter{{
				Name:       "Images",
				Extensions: []string{"png", "jpg", "jpeg", "webp"},
				MIMETypes:  []string{"image/png", "image/jpeg", "image/webp"},
			}},
		})
		if err != nil {
			a.post(func() { done("", "", nil, err.Error()) })
			return
		}
		if len(paths) == 0 {
			return
		}
		raw, err := os.ReadFile(paths[0])
		if err != nil {
			a.post(func() { done("", "", nil, err.Error()) })
			return
		}
		if len(raw) > themes.MaxAssetBytes {
			a.post(func() { done("", "", nil, "Image exceeds 12 MiB limit") })
			return
		}
		ct := http.DetectContentType(raw)
		name := filepath.Base(paths[0])
		a.post(func() { done(name, ct, raw, "") })
	}()
}

func (a *App) pickDRMFile(done func(name string, data []byte, err string)) {
	if done == nil {
		return
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent: a.win,
			Title:  "Import PlayReady (.prd) or Widevine (.wvd) credential",
			Filters: []mygo.FileFilter{{
				Name:       "DRM credentials (.prd, .wvd)",
				Extensions: []string{"prd", "wvd"},
			}},
		})
		if err != nil {
			a.post(func() { done("", nil, err.Error()) })
			return
		}
		if len(paths) == 0 {
			return
		}
		raw, err := os.ReadFile(paths[0])
		if err != nil {
			a.post(func() { done("", nil, err.Error()) })
			return
		}
		if len(raw) > drm.MaxFileBytes {
			a.post(func() { done("", nil, drm.ErrTooLarge.Error()) })
			return
		}
		name := filepath.Base(paths[0])
		a.post(func() { done(name, raw, "") })
	}()
}

func (a *App) pickAudioFiles(done func(appui.AudioSelection)) {
	if done == nil {
		return
	}
	title := locales.CloudChooseFiles()
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:   a.win,
			Title:    title,
			Multiple: true,
			Filters:  []mygo.FileFilter{{Name: "M4A, MP3, FLAC", Extensions: []string{"m4a", "mp3", "flac"}, MIMETypes: []string{"audio/mp4", "audio/mpeg", "audio/flac"}}},
		})
		if err != nil {
			a.post(func() { done(appui.AudioSelection{Err: err.Error()}) })
			return
		}
		if len(paths) == 0 {
			return
		}
		sel := scanAudioPathsFS(paths, false)
		a.post(func() { done(sel) })
	}()
}

func (a *App) pickAudioFolder(done func(appui.AudioSelection)) {
	if done == nil {
		return
	}
	title := locales.CloudChooseFolder()
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:    a.win,
			Title:     title,
			Directory: true,
			Multiple:  true,
		})
		if err != nil {
			a.post(func() { done(appui.AudioSelection{Err: err.Error()}) })
			return
		}
		if len(paths) == 0 {
			return
		}
		sel := scanAudioPathsFS(paths, false)
		a.post(func() { done(sel) })
	}()
}

func (a *App) scanAudioPaths(paths []string, done func(appui.AudioSelection)) {
	if done == nil || len(paths) == 0 {
		return
	}
	copied := append([]string(nil), paths...)
	go func() {
		sel := scanAudioPathsFS(copied, false)
		a.post(func() { done(sel) })
	}()
}
