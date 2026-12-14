//go:build js

package app

import (
	"os"
	"strings"
	"syscall/js"
)

const (
	browserThemeKey     = "amdl:wasm:theme"
	consolePrefCookie   = "amdl_console"
	consolePrefMaxAge   = "31536000"
	classicConsoleRelTo = "../console/"
)

// browserRemoteURL reads ?remote= from window.location.search in WASM builds,
// resolving same-origin shorthands against window.location.origin. When hosted
// under /wasm/ (AMDL_WASM_CONSOLE=1), it defaults to the parent server root
// above /wasm/ so reverse-proxy subpaths work without query parameters.
func browserRemoteURL() string {
	loc := js.Global().Get("location")
	if loc.IsUndefined() || loc.IsNull() {
		return ""
	}
	search := loc.Get("search").String()
	origin := loc.Get("origin").String()
	if remote := resolveBrowserRemote(search, origin); remote != "" {
		return remote
	}
	if os.Getenv("AMDL_WASM_CONSOLE") == "1" {
		if base := resolveBrowserConsoleBase(loc.Get("href").String()); base != "" {
			return base
		}
		return strings.TrimRight(origin, "/")
	}
	return ""
}

func loadBrowserTheme() string {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return ""
	}
	v := storage.Call("getItem", browserThemeKey)
	if v.Type() != js.TypeString {
		return ""
	}
	switch v.String() {
	case "system", "light", "dark":
		return v.String()
	default:
		return ""
	}
}

func saveBrowserTheme(theme string) {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	switch theme {
	case "system", "light", "dark":
		storage.Call("setItem", browserThemeKey, theme)
	default:
		storage.Call("removeItem", browserThemeKey)
	}
}

func switchToClassicConsole() {
	defer func() { _ = recover() }()
	doc := js.Global().Get("document")
	loc := js.Global().Get("location")
	if doc.IsUndefined() || loc.IsUndefined() {
		return
	}
	cookiePath := "/"
	if urlCtor := js.Global().Get("URL"); !urlCtor.IsUndefined() {
		baseURI := doc.Get("baseURI")
		if baseURI.Type() == js.TypeString && baseURI.String() != "" {
			if p := urlCtor.New("../", baseURI.String()).Get("pathname").String(); p != "" {
				cookiePath = p
			}
		}
	}
	doc.Set("cookie", consolePrefCookie+"=console; Path="+cookiePath+"; Max-Age="+consolePrefMaxAge+"; SameSite=Lax")
	loc.Call("assign", classicConsoleRelTo)
}
