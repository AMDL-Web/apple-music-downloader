//go:build js

package app

import (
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

func browserHistoryWrite(method, hash string) {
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
	if method == "pushState" && loc.Get("hash").String() == hash {
		return
	}
	state := map[string]any{"amdlRoute": hash}
	hist.Call(method, state, "", base+hash)
}

func (a *App) initBrowserRouter() {
	if a.opts.Shots != "" || a.opts.Preview != "" || a.view == nil {
		return
	}
	ctrl := newBrowserRouteController(browserRouteHooks{
		pushState:    func(hash string) { browserHistoryWrite("pushState", hash) },
		replaceState: func(hash string) { browserHistoryWrite("replaceState", hash) },
		currentRoute: func() (appui.Route, bool) {
			if a.view == nil {
				return appui.Route{}, false
			}
			return a.view.CurrentRoute()
		},
		applyRoute: func(r appui.Route, fromBrowser bool) appui.RouteApplyResult {
			if a.view == nil {
				return appui.RoutePending
			}
			return a.view.ApplyRoute(r, fromBrowser)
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
	ctrl.CaptureInitial(browserLocationHash())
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
		if !a.canPostBrowserUpdate() {
			return
		}
		go a.post(func() {
			if a.browserRouter != nil {
				a.browserRouter.OnBrowserHash(rawHash)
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
