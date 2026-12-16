//go:build !js

package app

import (
	"os"

	"github.com/egoist/mygo"

	"amdl/apps/desktop/locales"
)

// ExportRuleJSON uses the client machine's file picker even with a remote server.
func (a *App) ExportRuleJSON(filename, data string, done func(bool, error)) {
	title := locales.RuleExport()
	go func() {
		dest, err := mygo.Dialog.Save(mygo.SaveDialogOptions{
			Parent: a.win, Title: title, DefaultPath: defaultDiagnosticsExportPath(filename),
			Filters: []mygo.FileFilter{{Name: "JSON", Extensions: []string{"json"}}},
		})
		if err == nil && dest != "" {
			err = os.WriteFile(dest, []byte(data), 0600)
		}
		a.post(func() { done(dest != "" && err == nil, err) })
	}()
}
