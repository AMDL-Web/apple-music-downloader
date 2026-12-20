//go:build js

package app

import (
	"context"
	"fmt"
	"syscall/js"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/config"
)

// ExportPortableConfig fetches portable preferences JSON from the connected
// backend and triggers a browser file download.
func (a *App) ExportPortableConfig(done func(savedName, errText string)) {
	if done == nil {
		return
	}
	cli := a.store.Client()
	if cli == nil {
		done("", "backend is offline")
		return
	}
	go func() {
		data, filename, err := cli.ExportConfig(context.Background())
		if err != nil {
			a.post(func() { done("", store.Reason(err)) })
			return
		}
		if filename == "" {
			filename = "amdl-config.json"
		}
		a.post(func() {
			if err := downloadRule(filename, string(data)); err != nil {
				done("", err.Error())
				return
			}
			done(filename, "")
		})
	}()
}

// ImportPortableConfig opens a browser file picker synchronously inside the
// click gesture, reads the selected JSON file, and posts it to the backend.
func (a *App) ImportPortableConfig(done func(res client.ConfigImportResult, cancelled bool, errText string)) {
	if done == nil {
		return
	}
	if a.store.Client() == nil {
		done(client.ConfigImportResult{}, false, "backend is offline")
		return
	}
	doc := js.Global().Get("document")
	if doc.IsUndefined() || doc.IsNull() {
		done(client.ConfigImportResult{}, false, "browser document unavailable")
		return
	}
	input := doc.Call("createElement", "input")
	input.Set("type", "file")
	input.Set("accept", ".json,application/json")
	input.Get("style").Set("display", "none")

	var onChange, onCancel js.Func
	cleanup := func() {
		input.Call("remove")
		onChange.Release()
		onCancel.Release()
	}

	onCancel = js.FuncOf(func(js.Value, []js.Value) any {
		cleanup()
		go a.post(func() { done(client.ConfigImportResult{}, true, "") })
		return nil
	})

	onChange = js.FuncOf(func(js.Value, []js.Value) any {
		files := input.Get("files")
		if files.IsUndefined() || files.IsNull() || files.Length() == 0 {
			cleanup()
			go a.post(func() { done(client.ConfigImportResult{}, true, "") })
			return nil
		}
		file := files.Index(0)
		size := file.Get("size").Int()
		cleanup()
		if size > config.MaxPortableExportBytes {
			go a.post(func() {
				done(client.ConfigImportResult{}, false, fmt.Sprintf("file exceeds %d KiB limit", config.MaxPortableExportBytes>>10))
			})
			return nil
		}
		var onLoad, onErr js.Func
		onLoad = js.FuncOf(func(_ js.Value, args []js.Value) any {
			onLoad.Release()
			onErr.Release()
			if len(args) == 0 {
				go a.post(func() { done(client.ConfigImportResult{}, true, "") })
				return nil
			}
			u8 := js.Global().Get("Uint8Array").New(args[0])
			buf := make([]byte, u8.Get("byteLength").Int())
			js.CopyBytesToGo(buf, u8)
			go a.post(func() {
				a.store.ImportConfig(buf, func(res client.ConfigImportResult, err error) {
					if err != nil {
						done(client.ConfigImportResult{}, false, store.Reason(err))
						return
					}
					done(res, false, "")
				})
			})
			return nil
		})
		onErr = js.FuncOf(func(_ js.Value, args []js.Value) any {
			onLoad.Release()
			onErr.Release()
			msg := "failed to read file"
			if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
				msg = args[0].Call("toString").String()
			}
			go a.post(func() { done(client.ConfigImportResult{}, false, msg) })
			return nil
		})
		file.Call("arrayBuffer").Call("then", onLoad, onErr)
		return nil
	})

	input.Call("addEventListener", "change", onChange)
	input.Call("addEventListener", "cancel", onCancel)
	body := doc.Get("body")
	if !body.IsUndefined() && !body.IsNull() {
		body.Call("appendChild", input)
	}
	input.Call("click")
}
