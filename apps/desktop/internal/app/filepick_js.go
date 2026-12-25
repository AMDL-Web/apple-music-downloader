//go:build js

package app

import (
	"strings"
	"syscall/js"

	appui "amdl/apps/desktop/internal/ui"
	"amdl/apps/desktop/locales"
	"amdl/internal/cloudprobe"
	"amdl/internal/domain"
	"amdl/internal/drm"
)

func (a *App) pickImageFile(done func(name, contentType string, data []byte, err string)) {
	a.pickImageWithSpec(wallpaperImageSpec(), done)
}

func (a *App) pickCoverImageFile(done func(name, contentType string, data []byte, err string)) {
	a.pickImageWithSpec(cloudCoverImageSpec(), done)
}

func (a *App) pickImageWithSpec(spec imagePickSpec, done func(name, contentType string, data []byte, err string)) {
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
	input.Set("accept", strings.Join(spec.mimeTypes, ","))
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
		size := int64(file.Get("size").Float())
		cleanup()
		if msg := validatePickedImageSize(size, spec); msg != "" {
			go a.post(func() { done("", "", nil, msg) })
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
			if msg := validatePickedImageSize(int64(len(buf)), spec); msg != "" {
				go a.post(func() { done("", "", nil, msg) })
				return nil
			}
			go a.post(func() { done(name, ct, buf, "") })
			return nil
		})
		onErr = js.FuncOf(func(_ js.Value, args []js.Value) any {
			onLoad.Release()
			onErr.Release()
			msg := spec.invalid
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

func (a *App) pickAudioFiles(done func(appui.AudioSelection)) {
	a.pickBrowserAudio(false, done)
}

func (a *App) pickAudioFolder(done func(appui.AudioSelection)) {
	a.pickBrowserAudio(true, done)
}

func (a *App) scanAudioPaths(paths []string, done func(appui.AudioSelection)) {
	if done == nil || len(paths) == 0 {
		return
	}
	copied := append([]string(nil), paths...)
	go func() {
		sel := scanAudioPathsFS(copied, true)
		a.post(func() { done(sel) })
	}()
}

func (a *App) pickBrowserAudio(directory bool, done func(appui.AudioSelection)) {
	if done == nil {
		return
	}
	doc := js.Global().Get("document")
	if doc.IsUndefined() || doc.IsNull() {
		done(appui.AudioSelection{Err: "browser document unavailable"})
		return
	}
	input := doc.Call("createElement", "input")
	input.Set("type", "file")
	input.Set("multiple", true)
	if directory {
		input.Set("webkitdirectory", true)
	} else {
		input.Set("accept", ".m4a,.mp3,.flac")
	}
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
		list := input.Get("files")
		n := 0
		if !list.IsUndefined() && !list.IsNull() {
			n = list.Length()
		}
		if n == 0 {
			cleanup()
			return nil
		}
		type candidate struct {
			file    js.Value
			name    string
			isCover bool
		}
		var queue []candidate
		var sel appui.AudioSelection
		rootDirs := map[string]bool{}
		hasCover := false
		for i := 0; i < n; i++ {
			f := list.Index(i)
			name := f.Get("name").String()
			size := int64(f.Get("size").Float())
			rel := ""
			if rv := f.Get("webkitRelativePath"); !rv.IsUndefined() && !rv.IsNull() {
				rel = rv.String()
			}
			if rel != "" {
				parts := strings.Split(rel, "/")
				skip := false
				for _, seg := range parts {
					if shouldSkipEntry(seg) {
						skip = true
						break
					}
				}
				if skip {
					continue
				}
				if len(parts) > 1 && parts[0] != "" {
					rootDirs[parts[0]] = true
				}
			} else if shouldSkipEntry(name) {
				continue
			}
			if !isSupportedAudioExt(name) {
				if !hasCover && isFolderCoverName(name) && size > 0 && size <= maxFolderCoverBytes {
					hasCover = true
					queue = append(queue, candidate{file: f, name: name, isCover: true})
				}
				continue
			}
			if size <= 0 || size > domain.MaxCloudUploadFileBytes {
				sel.Skipped++
				continue
			}
			if len(queue) >= domain.MaxCloudUploadBatchFiles+1 {
				sel.Truncated = true
				continue
			}
			queue = append(queue, candidate{file: f, name: name})
		}
		cleanup()
		if len(rootDirs) == 1 {
			for k := range rootDirs {
				sel.FolderName = k
			}
		}
		if len(queue) == 0 {
			sel.Err = locales.CloudNoAudioFound()
			go a.post(func() { done(sel) })
			return nil
		}

		capturedArt := false
		var readNext func(idx int)
		readNext = func(idx int) {
			if idx >= len(queue) {
				if len(sel.Files) == 0 && sel.Err == "" {
					sel.Err = locales.CloudNoAudioFound()
				}
				go a.post(func() { done(sel) })
				return
			}
			cand := queue[idx]
			if !cand.isCover && len(sel.Files) >= domain.MaxCloudUploadBatchFiles {
				sel.Truncated = true
				readNext(idx + 1)
				return
			}
			var onLoad, onErr js.Func
			onLoad = js.FuncOf(func(_ js.Value, args []js.Value) any {
				onLoad.Release()
				onErr.Release()
				if len(args) > 0 {
					u8 := js.Global().Get("Uint8Array").New(args[0])
					buf := make([]byte, u8.Get("byteLength").Int())
					js.CopyBytesToGo(buf, u8)
					if cand.isCover {
						if norm, err := cloudprobe.NormalizeArtwork(buf); err == nil {
							sel.FolderCover = norm
						}
					} else if picked, ok := probePickedAudioBytes(cand.name, "", buf, true, !capturedArt); ok {
						if len(picked.Artwork) > 0 {
							capturedArt = true
						}
						sel.Files = append(sel.Files, picked)
					} else {
						sel.Skipped++
					}
				}
				readNext(idx + 1)
				return nil
			})
			onErr = js.FuncOf(func(js.Value, []js.Value) any {
				onLoad.Release()
				onErr.Release()
				if !cand.isCover {
					sel.Skipped++
				}
				readNext(idx + 1)
				return nil
			})
			cand.file.Call("arrayBuffer").Call("then", onLoad, onErr)
		}
		readNext(0)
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
