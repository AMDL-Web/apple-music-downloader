//go:build js

package app

import (
	"errors"
	"syscall/js"

	appui "amdl/apps/desktop/internal/ui"
)

// Read only the summary, never the list of paths. The host supplies a fresh
// snapshot with each notification; rendering doesn't need to call into JS.
func browserFileStatus(s js.Value) appui.BrowserFileStatus {
	status := appui.BrowserFileStatus{
		Supported: s.Get("dirSupported").Truthy(),
		State:     s.Get("dirState").String(),
		Name:      s.Get("dirName").String(),
		Count:     s.Get("musicFileCount").Int(),
	}
	if v := s.Get("pendingWrites"); v.Type() == js.TypeNumber {
		status.Pending = v.Int()
	}
	if v := s.Get("mirrorError"); v.Type() == js.TypeString {
		status.MirrorError = v.String()
	}
	if v := s.Get("zipError"); v.Type() == js.TypeString {
		status.ZipError = v.String()
	}
	return status
}

func browserFileSettings() *appui.BrowserFiles {
	fs := js.Global().Get("__amdlFS")
	if fs.Type() != js.TypeObject {
		return &appui.BrowserFiles{}
	}
	for _, method := range []string{"getStatus", "onChange", "pickMusicDirectory", "resumeMusicDirectory", "forgetMusicDirectory", "hasJobZip", "downloadJob"} {
		if fs.Get(method).Type() != js.TypeFunction {
			return &appui.BrowserFiles{}
		}
	}
	action := func(method string) func(func(error)) {
		return func(done func(error)) {
			// Start on the click stack: directory access needs user activation.
			promise := fs.Call(method)
			var ok, fail js.Func
			finish := func(err error) {
				ok.Release()
				fail.Release()
				done(err)
			}
			ok = js.FuncOf(func(js.Value, []js.Value) any {
				finish(nil)
				return nil
			})
			fail = js.FuncOf(func(_ js.Value, args []js.Value) any {
				var reason js.Value
				if len(args) != 0 {
					reason = args[0]
				}
				if reason.Type() == js.TypeObject && reason.Get("name").String() == "AbortError" {
					finish(nil)
				} else {
					finish(errors.New(js.Global().Get("String").Invoke(reason).String()))
				}
				return nil
			})
			js.Global().Get("Promise").Call("resolve", promise).Call("then", ok, fail)
		}
	}
	return &appui.BrowserFiles{
		Watch: func(change func(appui.BrowserFileStatus)) (appui.BrowserFileStatus, func()) {
			fn := js.FuncOf(func(_ js.Value, args []js.Value) any {
				change(browserFileStatus(args[0]))
				return nil
			})
			stop := fs.Call("onChange", fn)
			return browserFileStatus(fs.Call("getStatus")), func() {
				stop.Invoke()
				fn.Release()
			}
		},
		Pick:   action("pickMusicDirectory"),
		Resume: action("resumeMusicDirectory"),
		Forget: action("forgetMusicDirectory"),
		RetryZip: func(id string) func() {
			if !fs.Call("hasJobZip", id).Bool() {
				return nil
			}
			return func() { fs.Call("downloadJob", id) }
		},
	}
}
