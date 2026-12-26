//go:build js

package app

import (
	"strings"
	"syscall/js"

	appui "amdl/apps/desktop/internal/ui"
)

func browserLocationHash() string {
	defer func() { _ = recover() }()
	loc := js.Global().Get("location")
	if loc.IsUndefined() || loc.IsNull() {
		return ""
	}
	return loc.Get("hash").String()
}

func browserHistoryEntryID(rawHash string) string {
	defer func() { _ = recover() }()
	win := js.Global().Get("window")
	if win.IsUndefined() || win.IsNull() {
		return ""
	}
	hist := win.Get("history")
	if hist.IsUndefined() || hist.IsNull() {
		return ""
	}
	st := hist.Get("state")
	if st.IsUndefined() || st.IsNull() || st.Type() != js.TypeObject {
		return ""
	}
	entryVal := st.Get("amdlEntry")
	if entryVal.Type() != js.TypeString {
		return ""
	}
	entryID := strings.TrimSpace(entryVal.String())
	if entryID == "" {
		return ""
	}
	routeVal := st.Get("amdlRoute")
	if routeVal.Type() != js.TypeString {
		return ""
	}
	stateRoute := strings.TrimSpace(routeVal.String())
	trimmedRaw := strings.TrimSpace(rawHash)
	if stateRoute != trimmedRaw {
		return ""
	}
	return entryID
}

func browserVideoReturn(key string) appui.Route {
	if key == "" || browserHistoryEntryID(browserLocationHash()) != key {
		return appui.Route{}
	}
	value := js.Global().Get("window").Get("history").Get("state").Get("amdlReturn")
	if value.Type() != js.TypeString {
		return appui.Route{}
	}
	r, _ := appui.ParseRouteHash(value.String())
	return r
}

func browserHistoryWrite(method, hash, entryID, videoReturn string) {
	defer func() { _ = recover() }()
	win := js.Global().Get("window")
	loc := js.Global().Get("location")
	if win.IsUndefined() || win.IsNull() || loc.IsUndefined() || loc.IsNull() {
		return
	}
	hist := win.Get("history")
	if hist.IsUndefined() || hist.IsNull() || hist.Get(method).Type() != js.TypeFunction {
		return
	}
	base := loc.Get("pathname").String() + loc.Get("search").String()
	if base == "" {
		base = "/"
	}
	state := map[string]any{"amdlRoute": hash}
	if entryID != "" {
		state["amdlEntry"] = entryID
	}
	if videoReturn != "" {
		state["amdlReturn"] = videoReturn
	}
	hist.Call(method, state, "", base+hash)
}

func (a *App) initBrowserRouter() {
	if a.opts.Shots != "" || a.opts.Preview != "" || a.view == nil {
		return
	}
	write := func(method, hash, entryID string) {
		var back string
		if strings.HasPrefix(hash, "#/music-video/") && a.view != nil {
			back = a.view.VideoReturnRoute().Hash()
		}
		browserHistoryWrite(method, hash, entryID, back)
	}
	ctrl := newBrowserRouteController(browserRouteHooks{
		pushStateWithEntry:    func(hash, entryID string) { write("pushState", hash, entryID) },
		replaceStateWithEntry: func(hash, entryID string) { write("replaceState", hash, entryID) },
		currentRoute: func() (appui.Route, bool) {
			if a.view == nil {
				return appui.Route{}, false
			}
			return a.view.CurrentRoute()
		},
		applyRouteWithState: func(r appui.Route, fromBrowser bool, stateKey string) appui.RouteApplyResult {
			if a.view == nil {
				return appui.RoutePending
			}
			var back appui.Route
			if r.Kind == appui.RouteMusicVideo {
				back = browserVideoReturn(stateKey)
			}
			return a.view.ApplyHistoryRoute(r, fromBrowser, stateKey, back)
		},
		bindRouteState: func(stateKey string) {
			if a.view != nil {
				a.view.BindRouteState(stateKey)
			}
		},
		isSetupBlocked: func() bool {
			return a.view == nil || a.view.SetupBlocksNavigation()
		},
		isRouteAsyncPending: func() bool {
			return a.view != nil && a.view.RouteAsyncPending()
		},
		deferPost: func(fn func()) {
			if a.canPostBrowserUpdate() {
				go a.post(fn)
			}
		},
	})
	hash := browserLocationHash()
	ctrl.CaptureInitial(hash, browserHistoryEntryID(hash))
	a.browserRouter = ctrl
}

func (a *App) startBrowserRouter() func() {
	if a.browserRouter == nil {
		return nil
	}
	win := js.Global().Get("window")
	if win.IsUndefined() || win.IsNull() || win.Get("addEventListener").Type() != js.TypeFunction {
		return nil
	}
	a.browserRouter.Start()

	handleNav := func() {
		rawHash := browserLocationHash()
		entryID := browserHistoryEntryID(rawHash)
		if !a.canPostBrowserUpdate() {
			return
		}
		go a.post(func() {
			if a.browserRouter != nil {
				a.browserRouter.OnBrowserNav(rawHash, entryID)
			}
		})
	}
	onPopState := js.FuncOf(func(js.Value, []js.Value) any {
		handleNav()
		return nil
	})
	onHashChange := js.FuncOf(func(js.Value, []js.Value) any {
		handleNav()
		return nil
	})
	win.Call("addEventListener", "popstate", onPopState)
	win.Call("addEventListener", "hashchange", onHashChange)
	return func() {
		win.Call("removeEventListener", "popstate", onPopState)
		win.Call("removeEventListener", "hashchange", onHashChange)
		onPopState.Release()
		onHashChange.Release()
	}
}
