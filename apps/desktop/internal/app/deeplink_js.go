//go:build js

package app

import "syscall/js"

// watchBrowserDeepLinks checks window.location.hash on startup and listens for
// hashchange events in js/wasm builds (excluding the pure in-memory -demo mode)
// so links like https://demo.amdl.dev/#wrapper-connect?server=...&ticket=...
// reuse the exact same confirmation dialog, ticket redemption, and
// SetRemoteWrapper persistence flow as AMDL Desktop.
func (a *App) watchBrowserDeepLinks() func() {
	if a.demo != nil || a.opts.Shots != "" || a.opts.Preview != "" {
		return nil
	}
	win := js.Global().Get("window")
	loc := js.Global().Get("location")
	if win.IsUndefined() || win.IsNull() || loc.IsUndefined() || loc.IsNull() {
		return nil
	}

	consumeHash := func() {
		defer func() { _ = recover() }()
		rawHash := loc.Get("hash").String()
		deepURL, ok := parseBrowserHashDeepLink(rawHash)
		if !ok {
			return
		}
		if hist := win.Get("history"); !hist.IsUndefined() && !hist.IsNull() && hist.Get("replaceState").Type() == js.TypeFunction {
			cleanURL := loc.Get("pathname").String() + loc.Get("search").String()
			if cleanURL == "" {
				cleanURL = "/"
			}
			hist.Call("replaceState", js.Null(), "", cleanURL)
		}
		a.handleOpenURL(deepURL)
	}

	consumeHash()
	cb := js.FuncOf(func(js.Value, []js.Value) any {
		consumeHash()
		return nil
	})
	win.Call("addEventListener", "hashchange", cb)
	return func() {
		win.Call("removeEventListener", "hashchange", cb)
		cb.Release()
	}
}
