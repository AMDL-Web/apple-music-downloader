//go:build js

package app

import (
	"net/http"
	"strings"
	"syscall/js"
	"testing"
	"time"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/client"
	"amdl/internal/demo"
)

func installBrowserHistory(t *testing.T) (js.Value, js.Value, *string) {
	t.Helper()
	global := js.Global()
	prevWin := global.Get("window")
	prevLoc := global.Get("location")
	t.Cleanup(func() {
		global.Set("window", prevWin)
		global.Set("location", prevLoc)
	})

	loc := global.Get("Object").New()
	loc.Set("pathname", "/wasm/")
	loc.Set("search", "")
	loc.Set("hash", "#/")

	hist := global.Get("Object").New()
	hist.Set("state", js.Null())

	var lastMethod string
	writeFn := func(method string) js.Func {
		return js.FuncOf(func(_ js.Value, args []js.Value) any {
			lastMethod = method
			hist.Set("state", args[0])
			if len(args) >= 3 {
				urlStr := args[2].String()
				for i := 0; i < len(urlStr); i++ {
					if urlStr[i] == '#' {
						loc.Set("hash", urlStr[i:])
						break
					}
				}
			}
			return nil
		})
	}
	pushFn := writeFn("pushState")
	replaceFn := writeFn("replaceState")
	t.Cleanup(pushFn.Release)
	t.Cleanup(replaceFn.Release)
	hist.Set("pushState", pushFn)
	hist.Set("replaceState", replaceFn)

	win := global.Get("Object").New()
	win.Set("history", hist)
	global.Set("window", win)
	global.Set("location", loc)

	return loc, hist, &lastMethod
}

func TestBrowserHistoryWriteAndEntryIDMatchingInWasm(t *testing.T) {
	loc, _, lastMethod := installBrowserHistory(t)
	browserHistoryWrite("pushState", "#/music-video/jp/910", "e4", "#/library")
	if *lastMethod != "pushState" || browserLocationHash() != "#/music-video/jp/910" {
		t.Fatalf("pushState failed: method=%q hash=%q", *lastMethod, browserLocationHash())
	}
	if got := browserHistoryEntryID("#/music-video/jp/910"); got != "e4" {
		t.Fatalf("browserHistoryEntryID matching hash = %q, want e4", got)
	}
	// Legacy hash parsing to the same canonical route? Different storefront -> must NOT match.
	if got := browserHistoryEntryID("#/music-video/us/910"); got != "" {
		t.Fatalf("browserHistoryEntryID matched different storefront: %q", got)
	}
	// Manual URL edit to an unrelated hash must NOT reuse e4's history.state entry token.
	loc.Set("hash", "#/playlist/jp/pl.u-other")
	if got := browserHistoryEntryID(browserLocationHash()); got != "" {
		t.Fatalf("manual URL hash edit reused stale entry ID %q", got)
	}
}

func TestBrowserHistoryVideoReloadInWasm(t *testing.T) {
	_, history, _ := installBrowserHistory(t)
	rt := testkit.Override(demo.New(time.Now).Transport(), map[string]http.HandlerFunc{
		"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, 200, client.Lookup{Input: "https://music.apple.com/jp/music-video/910", Type: "music-video", Storefront: "jp", ID: "910", Title: "Catalog"})
		},
	})
	openDocument := func() (*appui.App, *browserRouteController, *testkit.Thread) {
		th := testkit.NewThread(t)
		s := store.New(th.Post, nil)
		t.Cleanup(s.Close)
		s.Connect(testkit.Client(t, demo.Address, rt))
		th.Until(func() bool { return s.Loaded })
		a := &appui.App{Store: s, Settings: mode.Settings{Mode: mode.Remote, RemoteURL: demo.Address}, Act: shotActions{}}
		a.Go(appui.ScreenHome)
		shell := &App{view: a}
		shell.initBrowserRouter()
		shell.browserRouter.Start()
		return a, shell.browserRouter, th
	}
	a, c, _ := openDocument()
	a.Go(appui.ScreenLibrary)
	c.OnViewRoute(a.CurrentRoute())
	a.Store.Library.AppleAccount = "jp2"
	j := a.Store.OpenVideoPreviewFor(client.SearchHit{ID: "910", Name: "Private", Type: "music-video", URL: "https://music.apple.com/jp/music-video/910"}, "jp2")
	a.OpenJob(j.ID)
	c.OnViewRoute(a.CurrentRoute())
	id := browserHistoryEntryID(browserLocationHash())
	state := js.Global().Get("JSON").Call("stringify", history.Get("state")).String()
	if id == "" || strings.Contains(state, "jp2") || strings.Contains(state, "Private") {
		t.Fatalf("invalid history state: %s", state)
	}

	fresh, router, th := openDocument()
	th.Until(func() bool { return !fresh.RouteAsyncPending() })
	router.OnViewRoute(fresh.CurrentRoute())
	if d := fresh.Store.Detail(); d == nil || d.Title != "Catalog" || d.PreviewAccount != "" || browserHistoryEntryID(browserLocationHash()) != id {
		t.Fatalf("reload lost entry or revived private data: id=%q detail=%+v", browserHistoryEntryID(browserLocationHash()), d)
	}
	fresh.Back()
	router.OnViewRoute(fresh.CurrentRoute())
	if fresh.Screen != appui.ScreenLibrary || browserLocationHash() != "#/library" || browserHistoryEntryID(browserLocationHash()) == id {
		t.Fatalf("Back after reload: screen=%v hash=%s", fresh.Screen, browserLocationHash())
	}
}
