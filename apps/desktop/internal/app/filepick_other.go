//go:build !js

package app

import (
	"net/http"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"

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
