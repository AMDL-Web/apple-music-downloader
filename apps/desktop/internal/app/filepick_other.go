//go:build !js

package app

import (
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"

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

func (a *App) pickAudioFile(done func(string, []byte, string)) {
	if done == nil {
		return
	}
	title := locales.CloudMenuUpload()
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent: a.win, Title: title,
			Filters: []mygo.FileFilter{{Name: "M4A, MP3, FLAC", Extensions: []string{"m4a", "mp3", "flac"}, MIMETypes: []string{"audio/mp4", "audio/mpeg", "audio/flac"}}},
		})
		fail := func(msg string) { a.post(func() { done("", nil, msg) }) }
		if err != nil {
			fail(err.Error())
			return
		}
		if len(paths) == 0 {
			return
		}
		f, err := os.Open(paths[0])
		if err != nil {
			fail(err.Error())
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			fail(err.Error())
			return
		}
		name := filepath.Base(paths[0])
		if msg := validateAudioFile(name, info.Size()); msg != "" {
			fail(msg)
			return
		}
		// Allocate once for large files and detect a resize during the read.
		raw := make([]byte, info.Size()+1)
		n, err := io.ReadFull(f, raw)
		if err != nil && err != io.ErrUnexpectedEOF {
			fail(err.Error())
			return
		}
		if int64(n) != info.Size() {
			fail(locales.CloudReadFailed())
			return
		}
		raw = raw[:n]
		a.post(func() { done(name, raw, "") })
	}()
}
