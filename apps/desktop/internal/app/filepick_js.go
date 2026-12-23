//go:build js

package app

import (
	"syscall/js"

	"amdl/apps/desktop/locales"
	"amdl/internal/drm"
	"amdl/internal/themes"
)

func (a *App) pickImageFile(done func(name, contentType string, data []byte, err string)) {
	if done == nil {
		return
	}
	doc := js.Global().Get("document")
	if doc.IsUndefined() || doc.IsNull() {
		done("", "", nil, "browser document unavailable")
		return
	}
	input := doc.Call("createElement", "input")
	input.Set("type", "file")
	input.Set("accept", "image/png,image/jpeg,image/webp")
	input.Get("style").Set("display", "none")

	var onChange, onCancel js.Func
	cleanup := func() {
		input.Call("remove")
		onChange.Release()
		onCancel.Release()
	}

	onCancel = js.FuncOf(func(js.Value, []js.Value) any {
		cleanup()
		return nil
	})

	onChange = js.FuncOf(func(js.Value, []js.Value) any {
		files := input.Get("files")
		if files.IsUndefined() || files.IsNull() || files.Length() == 0 {
			cleanup()
			return nil
		}
		file := files.Index(0)
		name := file.Get("name").String()
		ct := file.Get("type").String()
		size := file.Get("size").Int()
		cleanup()
		if size > themes.MaxAssetBytes {
			go a.post(func() { done("", "", nil, "Image exceeds 12 MiB limit") })
			return nil
		}
		var onLoad, onErr js.Func
		onLoad = js.FuncOf(func(_ js.Value, args []js.Value) any {
			onLoad.Release()
			onErr.Release()
			if len(args) == 0 {
				return nil
			}
			u8 := js.Global().Get("Uint8Array").New(args[0])
			buf := make([]byte, u8.Get("byteLength").Int())
			js.CopyBytesToGo(buf, u8)
			go a.post(func() { done(name, ct, buf, "") })
			return nil
		})
		onErr = js.FuncOf(func(_ js.Value, args []js.Value) any {
			onLoad.Release()
			onErr.Release()
			msg := "failed to read image"
			if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
				msg = args[0].Call("toString").String()
			}
			go a.post(func() { done("", "", nil, msg) })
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

func (a *App) pickDRMFile(done func(name string, data []byte, err string)) {
	a.pickBinaryFile(".prd,.wvd", "failed to read credential file", func(_ string, size int64) string {
		if size > int64(drm.MaxFileBytes) {
			return drm.ErrTooLarge.Error()
		}
		return ""
	}, done)
}

func (a *App) pickAudioFile(done func(string, []byte, string)) {
	a.pickBinaryFile(".m4a,.mp3,.flac", locales.CloudReadFailed(), validateAudioFile, done)
}

func (a *App) pickBinaryFile(accept, readFailed string, validate func(string, int64) string, done func(string, []byte, string)) {
	if done == nil {
		return
	}
	doc := js.Global().Get("document")
	if doc.IsUndefined() || doc.IsNull() {
		done("", nil, "browser document unavailable")
		return
	}
	input := doc.Call("createElement", "input")
	input.Set("type", "file")
	input.Set("accept", accept)
	input.Get("style").Set("display", "none")

	var onChange, onCancel js.Func
	cleanup := func() {
		input.Call("remove")
		onChange.Release()
		onCancel.Release()
	}

	onCancel = js.FuncOf(func(js.Value, []js.Value) any {
		cleanup()
		return nil
	})

	onChange = js.FuncOf(func(js.Value, []js.Value) any {
		files := input.Get("files")
		if files.IsUndefined() || files.IsNull() || files.Length() == 0 {
			cleanup()
			return nil
		}
		file := files.Index(0)
		name := file.Get("name").String()
		size := int64(file.Get("size").Float())
		cleanup()
		if msg := validate(name, size); msg != "" {
			go a.post(func() { done("", nil, msg) })
			return nil
		}
		var onLoad, onErr js.Func
		onLoad = js.FuncOf(func(_ js.Value, args []js.Value) any {
			onLoad.Release()
			onErr.Release()
			if len(args) == 0 {
				return nil
			}
			u8 := js.Global().Get("Uint8Array").New(args[0])
			buf := make([]byte, u8.Get("byteLength").Int())
			js.CopyBytesToGo(buf, u8)
			go a.post(func() { done(name, buf, "") })
			return nil
		})
		onErr = js.FuncOf(func(_ js.Value, args []js.Value) any {
			onLoad.Release()
			onErr.Release()
			msg := readFailed
			if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
				msg = args[0].Call("toString").String()
			}
			go a.post(func() { done("", nil, msg) })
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
