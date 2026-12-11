//go:build js

package app

import "syscall/js"

// browserRemoteURL reads ?remote= from window.location.search in WASM builds,
// resolving same-origin shorthands against window.location.origin.
func browserRemoteURL() string {
	loc := js.Global().Get("location")
	if loc.IsUndefined() || loc.IsNull() {
		return ""
	}
	return resolveBrowserRemote(loc.Get("search").String(), loc.Get("origin").String())
}
