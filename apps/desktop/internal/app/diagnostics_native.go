//go:build !js

package app

import (
	"fmt"
	"os"
	"time"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/locales"
)

// ExportDiagnostics opens the native save dialog and writes a sanitized
// troubleshooting .zip bundle (backend flight-recorder bundle + desktop client
// log, with local disk fallback if the backend is unreachable).
func (a *App) ExportDiagnostics(done func(path, err string)) {
	now := time.Now().UTC()
	defaultName := fmt.Sprintf("amdl-diagnostics-%s.zip", now.Format("20060102-150405"))
	cli := a.store.Client()
	startErr := a.startErr
	dataDir := a.dirs.Data
	isDemo := a.demo != nil

	go func() {
		dest, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent:      a.win,
			Title:       locales.DialogExportLogs(),
			DefaultPath: defaultDiagnosticsExportPath(defaultName),
			Filters: []mygo.FileFilter{
				{Name: "ZIP Archive", Extensions: []string{"zip"}},
			},
		})
		if err != nil {
			a.log.Warn("export diagnostics dialog failed", "error", err)
			a.post(func() { done("", err.Error()) })
			return
		}
		if dest == "" {
			a.post(func() { done("", "") })
			return
		}

		bundle, err := a.buildDiagnosticBundle(cli, startErr, dataDir, isDemo, now)
		if err != nil {
			a.post(func() { done("", err.Error()) })
			return
		}

		if err := os.WriteFile(dest, bundle, 0o600); err != nil {
			a.log.Error("write diagnostic bundle failed", "error", err)
			a.post(func() { done("", err.Error()) })
			return
		}
		a.log.Info("exported diagnostic bundle", "bytes", len(bundle))
		a.post(func() { done(dest, "") })
	}()
}
