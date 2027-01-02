//go:build js

package app

import (
	"context"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"syscall/js"
	"time"

	appui "amdl/apps/desktop/internal/ui"
)

const (
	browserFontKey            = "amdl:wasm:font"
	browserNotifyKey          = "amdl:wasm:notify"
	browserWelcomeVerKey      = "amdl:wasm:welcomeSeenVersion"
	browserSetupDoneKey       = "amdl:wasm:setupDone"
	browserPlayerPrefsKey     = "amdl:wasm:playerPrefs"
	browserReleaseDateFullKey = "amdl:wasm:releaseDateFull"
	browserRecognizeAutoKey   = "amdl:wasm:recognizeAutoPlay"
	browserHideHomeLogoKey    = "amdl:wasm:hideHomeLogo"
	browserHomeLogoStyleKey   = "amdl:wasm:homeLogoStyle"
	consolePrefCookie         = "amdl_console"
	consolePrefMaxAge         = "31536000"
	classicConsoleRelTo       = "../console/"
	browserHealthProbeTimeout = 3 * time.Second
	browserHealthProbeMinGap  = 5 * time.Second
)

// browserRemoteURL computes the backend URL for js/wasm builds. When hosted
// under /wasm/ (AMDL_WASM_CONSOLE=1), it always locks to the same-origin
// parent above /wasm/ (ignoring ?remote= overrides). In standalone dev/preview
// builds, it honors ?remote= from window.location.search.
func browserDemoRequested() bool {
	loc := js.Global().Get("location")
	if loc.IsUndefined() || loc.IsNull() {
		return false
	}
	raw := strings.TrimPrefix(strings.TrimSpace(loc.Get("search").String()), "?")
	if raw == "" {
		return false
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return false
	}
	v := strings.ToLower(strings.TrimSpace(q.Get("demo")))
	return v == "1" || v == "true" || v == "yes"
}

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

// The public standalone host selects a build and route before starting Wasm.
// Both stay fixed until reload; no JS reads are needed during rendering.
func browserDemoSettings(onUpdate func()) *appui.BrowserDemo {
	host := js.Global().Get("__amdlDemo")
	if host.Type() != js.TypeObject || host.Get("apply").Type() != js.TypeFunction ||
		host.Get("welcome").Type() != js.TypeFunction || host.Get("clear").Type() != js.TypeFunction {
		return nil
	}
	versions := host.Get("versions")
	if !js.Global().Get("Array").Call("isArray", versions).Bool() {
		return nil
	}
	str := func(obj js.Value, key string) string {
		if v := obj.Get(key); v.Type() == js.TypeString {
			return strings.TrimSpace(v.String())
		}
		return ""
	}
	wisp := str(host, "wisp")
	if strings.EqualFold(wisp, "disabled") {
		wisp = ""
	}
	d := &appui.BrowserDemo{
		SelfHosted:    strings.EqualFold(str(host, "mode"), "self-hosted"),
		HasWrapperURL: str(host, "wrapperUrl") != "",
		Label:         str(host, "label"), Current: str(host, "current"), Wisp: wisp, Database: str(host, "database"),
		AvailableUpdate: func() *appui.BrowserDemoUpdate {
			u := host.Get("availableUpdate")
			if u.Type() != js.TypeObject {
				return nil
			}
			ver := str(u, "version")
			if ver == "" {
				return nil
			}
			return &appui.BrowserDemoUpdate{
				ID:      str(u, "id"),
				Version: ver,
				Label:   str(u, "label"),
			}
		},
		InstallUpdate: func() bool {
			if host.Get("installUpdate").Type() != js.TypeFunction {
				return false
			}
			return host.Call("installUpdate").Truthy()
		},
		Apply:         func(id, wisp string) bool { return host.Call("apply", id, wisp).Truthy() },
		ApplyDatabase: func(id, wisp, db string) bool { return host.Call("apply", id, wisp, db).Truthy() },
		Welcome:       func() { host.Call("welcome") },
		Clear:         func() { host.Call("clear") },
	}
	if onUpdate != nil && host.Get("onUpdate").Type() == js.TypeFunction {
		cb := js.FuncOf(func(js.Value, []js.Value) any {
			onUpdate()
			return nil
		})
		host.Call("onUpdate", cb)
	}
	for i := range versions.Length() {
		v := versions.Index(i)
		if v.Type() != js.TypeObject {
			continue
		}
		if id := str(v, "id"); id != "" {
			d.Versions = append(d.Versions, appui.BrowserDemoVersion{ID: id, Label: str(v, "label")})
		}
	}
	if databases := host.Get("databases"); js.Global().Get("Array").Call("isArray", databases).Bool() {
		for i := range databases.Length() {
			db := databases.Index(i)
			if db.Type() != js.TypeObject {
				continue
			}
			if id := str(db, "id"); id != "" {
				d.Databases = append(d.Databases, appui.BrowserDemoVersion{ID: id, Label: str(db, "label")})
			}
		}
	}
	if d.Current == "" || len(d.Versions) == 0 {
		return nil
	}
	return d
}

func loadBrowserTheme() string {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return ""
	}
	return resolveAndMigrateBrowserTheme(
		func(key string) (string, bool) {
			v := storage.Call("getItem", key)
			if v.Type() != js.TypeString {
				return "", false
			}
			return v.String(), true
		},
		func(key, value string) { storage.Call("setItem", key, value) },
		func(key string) { storage.Call("removeItem", key) },
	)
}

func saveBrowserTheme(theme string) {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	persistBrowserTheme(
		theme,
		func(key, value string) { storage.Call("setItem", key, value) },
		func(key string) { storage.Call("removeItem", key) },
	)
}

func browserNavigatorOffline() bool {
	defer func() { _ = recover() }()
	nav := js.Global().Get("navigator")
	if nav.IsUndefined() || nav.IsNull() {
		return false
	}
	onLine := nav.Get("onLine")
	return onLine.Type() == js.TypeBoolean && !onLine.Bool()
}

func browserDocumentHidden() bool {
	defer func() { _ = recover() }()
	doc := js.Global().Get("document")
	if doc.IsUndefined() || doc.IsNull() {
		return false
	}
	hidden := doc.Get("hidden")
	return hidden.Type() == js.TypeBoolean && hidden.Bool()
}

func (a *App) canPostBrowserUpdate() bool {
	return !a.quitting && (a.preview != nil || a.headless != nil || a.win != nil)
}

func (a *App) watchBrowserConnectivity() {
	if a.demo != nil {
		return
	}
	win := js.Global().Get("window")
	if win.IsUndefined() || win.IsNull() || win.Get("addEventListener").Type() != js.TypeFunction {
		return
	}
	doc := js.Global().Get("document")
	var browserOffline atomic.Bool
	browserOffline.Store(browserNavigatorOffline())
	// connState is mutated exclusively on the UI thread via a.post / a.runOnMain.
	connState := &browserConnState{}

	launchOnlineProbe := func(act browserProbeAction) {
		if act.kind != browserProbeUp || act.client == nil {
			return
		}
		go func(probe browserProbeAction) {
			ctx, cancel := context.WithTimeout(context.Background(), browserHealthProbeTimeout)
			defer cancel()
			list, err := executeBrowserOnlineProbe(ctx, probe.client)
			if !a.canPostBrowserUpdate() {
				return
			}
			a.post(func() {
				a.finishBrowserOnlineRecovery(connState, probe, browserNavigatorOffline(), list, err)
			})
		}(act)
	}

	onOffline := js.FuncOf(func(js.Value, []js.Value) any {
		browserOffline.Store(true)
		if a.canPostBrowserUpdate() {
			go a.post(func() { a.applyBrowserOffline(connState) })
		}
		return nil
	})
	onOnline := js.FuncOf(func(js.Value, []js.Value) any {
		browserOffline.Store(false)
		if a.canPostBrowserUpdate() {
			go a.post(func() {
				launchOnlineProbe(a.beginBrowserOnlineRecovery(connState))
			})
		}
		return nil
	})
	onVisibility := js.FuncOf(func(js.Value, []js.Value) any {
		if browserDocumentHidden() || !a.canPostBrowserUpdate() {
			return nil
		}
		if browserNavigatorOffline() {
			browserOffline.Store(true)
			go a.post(func() { a.applyBrowserOffline(connState) })
			return nil
		}
		if browserOffline.Swap(false) {
			go a.post(func() {
				launchOnlineProbe(a.beginBrowserOnlineRecovery(connState))
			})
			return nil
		}
		go a.post(func() {
			launchOnlineProbe(a.applyBrowserResume(connState))
		})
		return nil
	})

	win.Call("addEventListener", "offline", onOffline)
	win.Call("addEventListener", "online", onOnline)
	hasVis := !doc.IsUndefined() && !doc.IsNull() && doc.Get("addEventListener").Type() == js.TypeFunction
	if hasVis {
		doc.Call("addEventListener", "visibilitychange", onVisibility)
	}

	stop := a.stopCh()
	go func() {
		ticker := time.NewTicker(2 * time.Second)
		defer ticker.Stop()
		defer func() {
			win.Call("removeEventListener", "offline", onOffline)
			win.Call("removeEventListener", "online", onOnline)
			if hasVis {
				doc.Call("removeEventListener", "visibilitychange", onVisibility)
			}
			onOffline.Release()
			onOnline.Release()
			onVisibility.Release()
		}()

		var (
			bootChecked bool
			lastProbe   time.Time
			probing     atomic.Bool
		)
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if !a.canPostBrowserUpdate() || a.store == nil {
					continue
				}
				if !bootChecked {
					bootChecked = true
					if browserNavigatorOffline() {
						browserOffline.Store(true)
						a.post(func() { a.applyBrowserOffline(connState) })
						continue
					}
				}
				if browserDocumentHidden() {
					continue
				}
				navOff := browserNavigatorOffline()
				var act browserProbeAction
				if !a.runOnMain(func() {
					act = a.planBrowserConnTick(connState, navOff)
				}) {
					return
				}
				if act.kind == browserProbeNone || act.client == nil {
					continue
				}
				if time.Since(lastProbe) >= browserHealthProbeMinGap && probing.CompareAndSwap(false, true) {
					lastProbe = time.Now()
					go func(probe browserProbeAction) {
						defer probing.Store(false)
						ctx, cancel := context.WithTimeout(context.Background(), browserHealthProbeTimeout)
						defer cancel()
						if probe.kind == browserProbeUp {
							list, err := executeBrowserOnlineProbe(ctx, probe.client)
							if !a.canPostBrowserUpdate() {
								return
							}
							a.post(func() {
								a.finishBrowserOnlineRecovery(connState, probe, browserNavigatorOffline(), list, err)
							})
							return
						}
						_, err := probe.client.Health(ctx)
						if !a.canPostBrowserUpdate() {
							return
						}
						a.post(func() {
							a.finishBrowserDownProbe(connState, probe, browserNavigatorOffline(), err)
						})
					}(act)
				}
			}
		}
	}()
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

func loadBrowserSetupDone() bool {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return false
	}
	v := storage.Call("getItem", browserSetupDoneKey)
	return v.Type() == js.TypeString && v.String() == "1"
}

func saveBrowserSetupDone() {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	storage.Call("setItem", browserSetupDoneKey, "1")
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

func loadBrowserReleaseDateFull() bool {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return false
	}
	v := storage.Call("getItem", browserReleaseDateFullKey)
	return v.Type() == js.TypeString && v.String() == "1"
}

func saveBrowserReleaseDateFull(full bool) {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	if full {
		storage.Call("setItem", browserReleaseDateFullKey, "1")
	} else {
		storage.Call("setItem", browserReleaseDateFullKey, "0")
	}
}

func loadBrowserRecognizeAutoPlay() bool {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return false
	}
	v := storage.Call("getItem", browserRecognizeAutoKey)
	return v.Type() == js.TypeString && v.String() == "1"
}

func saveBrowserRecognizeAutoPlay(on bool) {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	if on {
		storage.Call("setItem", browserRecognizeAutoKey, "1")
	} else {
		storage.Call("setItem", browserRecognizeAutoKey, "0")
	}
}

func loadBrowserHideHomeLogo() bool {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return false
	}
	v := storage.Call("getItem", browserHideHomeLogoKey)
	return v.Type() == js.TypeString && v.String() == "1"
}

func saveBrowserHideHomeLogo(hide bool) {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	if hide {
		storage.Call("setItem", browserHideHomeLogoKey, "1")
	} else {
		storage.Call("setItem", browserHideHomeLogoKey, "0")
	}
}

func loadBrowserHomeLogoStyle() int {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return 0
	}
	v := storage.Call("getItem", browserHomeLogoStyleKey)
	if v.Type() != js.TypeString {
		return 0
	}
	n := 0
	for _, ch := range strings.TrimSpace(v.String()) {
		if ch < '0' || ch > '9' {
			return 0
		}
		n = n*10 + int(ch-'0')
		if n > 99 {
			return 0
		}
	}
	if n < 1 || n > 6 {
		return 0
	}
	return n
}

func saveBrowserHomeLogoStyle(style int) {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	if style >= 1 && style <= 6 {
		storage.Call("setItem", browserHomeLogoStyleKey, string(rune('0'+style)))
	} else {
		storage.Call("removeItem", browserHomeLogoStyleKey)
	}
}

func loadBrowserFont() string {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return ""
	}
	v := storage.Call("getItem", browserFontKey)
	if v.Type() != js.TypeString {
		return ""
	}
	switch v.String() {
	case "system", "plex":
		return v.String()
	default:
		return ""
	}
}

func saveBrowserFont(font string) {
	defer func() { _ = recover() }()
	storage := js.Global().Get("localStorage")
	if storage.IsUndefined() || storage.IsNull() {
		return
	}
	switch font {
	case "system", "plex":
		storage.Call("setItem", browserFontKey, font)
	default:
		storage.Call("removeItem", browserFontKey)
	}
}

// loadBrowserPlexFonts attaches the same-origin /wasm/fonts/plex-fonts.css
// stylesheet and waits for the browser to load the four weights of IBM Plex
// Sans SC and JP so Canvas 2D renders them without a flash of fallback glyphs.
func loadBrowserPlexFonts(done func(err string)) {
	doc := js.Global().Get("document")
	if doc.IsUndefined() || doc.IsNull() {
		if done != nil {
			done("document unavailable")
		}
		return
	}
	finish := func(errMsg string) {
		if done != nil {
			done(errMsg)
		}
	}
	loadFaces := func() {
		fonts := doc.Get("fonts")
		if fonts.IsUndefined() || fonts.IsNull() || fonts.Get("load").Type() != js.TypeFunction {
			finish("")
			return
		}
		specs := []string{
			`400 14px "IBM Plex Sans"`,
			`500 14px "IBM Plex Sans"`,
			`600 14px "IBM Plex Sans"`,
			`700 14px "IBM Plex Sans"`,
			`400 14px "IBM Plex Sans SC"`,
			`500 14px "IBM Plex Sans SC"`,
			`600 14px "IBM Plex Sans SC"`,
			`700 14px "IBM Plex Sans SC"`,
			`400 14px "IBM Plex Sans JP"`,
			`500 14px "IBM Plex Sans JP"`,
			`600 14px "IBM Plex Sans JP"`,
			`700 14px "IBM Plex Sans JP"`,
		}
		promises := make([]any, 0, len(specs))
		for _, spec := range specs {
			promises = append(promises, fonts.Call("load", spec, "中文日本語Aa"))
		}
		arr := js.Global().Get("Array").New(promises...)
		var okFn, errFn js.Func
		okFn = js.FuncOf(func(js.Value, []js.Value) any {
			okFn.Release()
			errFn.Release()
			finish("")
			return nil
		})
		errFn = js.FuncOf(func(_ js.Value, args []js.Value) any {
			okFn.Release()
			errFn.Release()
			msg := "failed to load browser fonts"
			if len(args) > 0 && !args[0].IsUndefined() && !args[0].IsNull() {
				msg = args[0].Call("toString").String()
			}
			finish(msg)
			return nil
		})
		js.Global().Get("Promise").Call("all", arr).Call("then", okFn, errFn)
	}

	existing := doc.Call("querySelector", `link[data-amdl-plex="1"]`)
	if !existing.IsUndefined() && !existing.IsNull() {
		loadFaces()
		return
	}
	head := doc.Get("head")
	if head.IsUndefined() || head.IsNull() {
		finish("document head unavailable")
		return
	}
	link := doc.Call("createElement", "link")
	link.Set("rel", "stylesheet")
	link.Set("href", "fonts/plex-fonts.css")
	link.Call("setAttribute", "data-amdl-plex", "1")
	var onLoad, onErr js.Func
	onLoad = js.FuncOf(func(js.Value, []js.Value) any {
		onLoad.Release()
		onErr.Release()
		loadFaces()
		return nil
	})
	onErr = js.FuncOf(func(js.Value, []js.Value) any {
		onLoad.Release()
		onErr.Release()
		if !link.Get("parentNode").IsNull() && !link.Get("parentNode").IsUndefined() {
			link.Get("parentNode").Call("removeChild", link)
		}
		finish("failed to load same-origin font stylesheet")
		return nil
	})
	link.Call("addEventListener", "load", onLoad)
	link.Call("addEventListener", "error", onErr)
	head.Call("appendChild", link)
}

func resetBrowserPlexFonts() {
	defer func() { _ = recover() }()
	doc := js.Global().Get("document")
	if doc.IsUndefined() || doc.IsNull() {
		return
	}
	existing := doc.Call("querySelector", `link[data-amdl-plex="1"]`)
	if !existing.IsUndefined() && !existing.IsNull() {
		if parent := existing.Get("parentNode"); !parent.IsUndefined() && !parent.IsNull() {
			parent.Call("removeChild", existing)
		}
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
