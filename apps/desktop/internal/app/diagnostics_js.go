package app

import (
	"fmt"
	"syscall/js"
	"time"
)

// ExportDiagnostics fetches the sanitized diagnostic .zip bundle off the UI
// thread, merges the browser client log, and triggers a browser file download.
func (a *App) ExportDiagnostics(done func(path, err string)) {
	now := time.Now().UTC()
	defaultName := fmt.Sprintf("amdl-diagnostics-%s.zip", now.Format("20060102-150405"))
	cli := a.store.Client()
	startErr := a.startErr
	isDemo := a.demo != nil

	go func() {
		bundle, err := a.buildDiagnosticBundle(cli, startErr, "", isDemo, now)
		if err != nil {
			a.log.Error("build diagnostic bundle failed", "error", err)
			a.post(func() { done("", err.Error()) })
			return
		}
		a.post(func() {
			if err := downloadDiagnosticZip(defaultName, bundle); err != nil {
				a.log.Error("download diagnostic bundle failed", "error", err)
				done("", err.Error())
				return
			}
			a.log.Info("exported diagnostic bundle", "bytes", len(bundle))
			done(defaultName, "")
		})
	}()
}

func downloadDiagnosticZip(filename string, data []byte) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("download diagnostic bundle: %v", r)
		}
	}()
	g := js.Global()
	u8 := g.Get("Uint8Array").New(len(data))
	js.CopyBytesToJS(u8, data)
	blob := g.Get("Blob").New([]any{u8}, map[string]any{"type": "application/zip"})
	urls := g.Get("URL")
	objectURL := urls.Call("createObjectURL", blob)
	// Browsers can read the blob after the click handler returns.
	time.AfterFunc(time.Minute, func() { urls.Call("revokeObjectURL", objectURL) })
	page := g.Get("document")
	anchor := page.Call("createElement", "a")
	anchor.Set("href", objectURL)
	anchor.Set("download", filename)
	page.Get("body").Call("appendChild", anchor)
	defer anchor.Call("remove")
	anchor.Call("click")
	return nil
}
