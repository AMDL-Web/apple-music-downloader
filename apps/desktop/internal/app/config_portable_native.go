//go:build !js

package app

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/config"
)

// ExportPortableConfig fetches portable preferences JSON from the connected
// backend and writes it to the file chosen in the native save dialog.
func (a *App) ExportPortableConfig(done func(savedName, errText string)) {
	if done == nil {
		return
	}
	cli := a.store.Client()
	if cli == nil {
		done("", "backend is offline")
		return
	}
	title := locales.DialogExportConfig()
	go func() {
		data, filename, err := cli.ExportConfig(context.Background())
		if err != nil {
			a.post(func() { done("", store.Reason(err)) })
			return
		}
		if filename == "" {
			filename = "amdl-config.json"
		}
		dest, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent:      a.win,
			Title:       title,
			DefaultPath: defaultDiagnosticsExportPath(filename),
			Filters:     []mygo.FileFilter{{Name: "JSON", Extensions: []string{"json"}}},
		})
		if err != nil {
			a.post(func() { done("", err.Error()) })
			return
		}
		if dest == "" {
			a.post(func() { done("", "") })
			return
		}
		if err := os.WriteFile(dest, data, 0o600); err != nil {
			a.post(func() { done("", err.Error()) })
			return
		}
		a.post(func() { done(filepath.Base(dest), "") })
	}()
}

// ImportPortableConfig opens a native JSON file picker, reads the chosen
// portable configuration, and imports it into the connected backend.
func (a *App) ImportPortableConfig(done func(res client.ConfigImportResult, cancelled bool, errText string)) {
	if done == nil {
		return
	}
	if a.store.Client() == nil {
		done(client.ConfigImportResult{}, false, "backend is offline")
		return
	}
	title := locales.DialogImportConfig()
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Parent:  a.win,
			Title:   title,
			Filters: []mygo.FileFilter{{Name: "JSON", Extensions: []string{"json"}}},
		})
		if err != nil {
			a.post(func() { done(client.ConfigImportResult{}, false, err.Error()) })
			return
		}
		if len(paths) == 0 {
			a.post(func() { done(client.ConfigImportResult{}, true, "") })
			return
		}
		f, err := os.Open(paths[0])
		if err != nil {
			a.post(func() { done(client.ConfigImportResult{}, false, err.Error()) })
			return
		}
		raw, err := io.ReadAll(io.LimitReader(f, config.MaxPortableExportBytes+1))
		_ = f.Close()
		if err != nil {
			a.post(func() { done(client.ConfigImportResult{}, false, err.Error()) })
			return
		}
		if len(raw) > config.MaxPortableExportBytes {
			a.post(func() {
				done(client.ConfigImportResult{}, false, fmt.Sprintf("file exceeds %d KiB limit", config.MaxPortableExportBytes>>10))
			})
			return
		}
		a.post(func() {
			a.store.ImportConfig(raw, func(res client.ConfigImportResult, err error) {
				if err != nil {
					done(client.ConfigImportResult{}, false, store.Reason(err))
					return
				}
				done(res, false, "")
			})
		})
	}()
}
