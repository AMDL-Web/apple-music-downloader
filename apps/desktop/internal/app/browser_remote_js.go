//go:build js

package app

import (
	"os"
	"strings"
	"syscall/js"
)

const (
	browserThemeKey               = "amdl:wasm:theme"
	browserNotifyKey              = "amdl:wasm:notify"
	browserWelcomeVerKey          = "amdl:wasm:welcomeSeenVersion"
	browserPlayerPrefsKey         = "amdl:wasm:playerPrefs"
	browserReleaseDateYearOnlyKey = "amdl:wasm:releaseDateYearOnly"
	consolePrefCookie             = "amdl_console"
	consolePrefMaxAge             = "31536000"
	classicConsoleRelTo           = "../console/"
)

// browserRemoteURL computes the backend URL for js/wasm builds. When hosted
// under /wasm/ (AMDL_WASM_CONSOLE=1), it always locks to the same-origin
// parent above /wasm/ (ignoring ?remote= overrides). In standalone dev/preview
// builds, it honors ?remote= from window.location.search.
func browserRemoteURL() string {
	loc := js.Global().Get("location")
	if loc.IsUndefined() || loc.IsNull() {
		return ""
	}
	return resolveBrowserTarget(
		loc.Get("href").String(),
		loc.Get("search").String(),
		loc.Get("origin").String(),
		os.Getenv("AMDL_WASM_CONSOLE") == "1",
	)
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

func loadBrowserNotify() (bool, bool) {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return false, false
	}
	v := storage.Call("getItem", browserNotifyKey)
	if v.Type() != js.TypeString {
		return false, false
	}
	switch v.String() {
	case "1":
		return true, true
	case "0":
		return false, true
	default:
		return false, false
	}
}

func saveBrowserNotify(on bool) {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	if on {
		storage.Call("setItem", browserNotifyKey, "1")
	} else {
		storage.Call("setItem", browserNotifyKey, "0")
	}
}

func loadBrowserWASMWelcomeVersion() string {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return ""
	}
	v := storage.Call("getItem", browserWelcomeVerKey)
	if v.Type() != js.TypeString {
		return ""
	}
	return strings.TrimSpace(v.String())
}

func saveBrowserWASMWelcomeVersion(version string) {
	defer func() { _ = recover() }()
	v := strings.TrimSpace(version)
	if v == "" {
		return
	}
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	storage.Call("setItem", browserWelcomeVerKey, v)
}

func loadBrowserPlayerPrefs() string {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return ""
	}
	v := storage.Call("getItem", browserPlayerPrefsKey)
	if v.Type() != js.TypeString {
		return ""
	}
	return v.String()
}

func saveBrowserPlayerPrefs(raw string) {
	defer func() { _ = recover() }()
	if raw == "" {
		return
	}
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	storage.Call("setItem", browserPlayerPrefsKey, raw)
}

func loadBrowserReleaseDateYearOnly() bool {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return false
	}
	v := storage.Call("getItem", browserReleaseDateYearOnlyKey)
	return v.Type() == js.TypeString && v.String() == "1"
}

func saveBrowserReleaseDateYearOnly(yearOnly bool) {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	if yearOnly {
		storage.Call("setItem", browserReleaseDateYearOnlyKey, "1")
	} else {
		storage.Call("setItem", browserReleaseDateYearOnlyKey, "0")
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
