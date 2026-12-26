package app

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	appui "amdl/apps/desktop/internal/ui"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestBrowserRouteControllerPushReplaceDedupAndHistoryNav(t *testing.T) {
	t.Parallel()

	type histOp struct {
		op   string
		hash string
	}
	var ops []histOp
	cur := appui.Route{Kind: appui.RouteHome}
	var applied []appui.Route

	ctrl := newBrowserRouteController(browserRouteHooks{
		pushState:    func(h string) { ops = append(ops, histOp{"push", h}) },
		replaceState: func(h string) { ops = append(ops, histOp{"replace", h}) },
		currentRoute: func() (appui.Route, bool) { return cur, true },
		applyRoute: func(r appui.Route, _ bool) appui.RouteApplyResult {
			applied = append(applied, r)
			cur = r
			return appui.RouteApplied
		},
	})

	// Initial empty hash settles with replaceState("#/"), never pushing a duplicate.
	ctrl.CaptureInitial("")
	ctrl.Start()
	ctrl.OnViewRoute(appui.Route{Kind: appui.RouteHome}, true)
	want := []histOp{{"replace", "#/"}}
	if !slices.Equal(ops, want) {
		t.Fatalf("initial ops = %v, want %v", ops, want)
	}

	// Typing search text replaces in place instead of pushing per keystroke.
	cur = appui.Route{Kind: appui.RouteHome, Query: "a"}
	ctrl.OnViewRoute(cur, true)
	cur = appui.Route{Kind: appui.RouteHome, Query: "ado"}
	ctrl.OnViewRoute(cur, true)
	// Identical emission is a no-op.
	ctrl.OnViewRoute(cur, true)

	// Navigating across screens/entities pushes onto browser history.
	cur = appui.Route{Kind: appui.RouteAlbum, Storefront: "jp", ID: "1547281498"}
	ctrl.OnViewRoute(cur, true)
	cur = appui.Route{Kind: appui.RouteSettings}
	ctrl.OnViewRoute(cur, true)
	// Scrolling/selecting sections in Settings replaces in place.
	cur = appui.Route{Kind: appui.RouteSettings, Section: "quality"}
	ctrl.OnViewRoute(cur, true)
	cur = appui.Route{Kind: appui.RouteSettings, Section: "files"}
	ctrl.OnViewRoute(cur, true)

	want = []histOp{
		{"replace", "#/"},
		{"replace", "#/?q=a"},
		{"replace", "#/?q=ado"},
		{"push", "#/album/jp/1547281498"},
		{"push", "#/settings"},
		{"replace", "#/settings/quality"},
		{"replace", "#/settings/files"},
	}
	if !slices.Equal(ops, want) {
		t.Fatalf("navigation ops = %v, want %v", ops, want)
	}

	// Browser Back fires popstate + hashchange for the same entry: must apply
	// once and must NOT push back into history.
	ops = nil
	applied = nil
	ctrl.OnBrowserHash("#/album/jp/1547281498")
	ctrl.OnBrowserHash("#/album/jp/1547281498")
	if len(applied) != 1 || applied[0] != (appui.Route{Kind: appui.RouteAlbum, Storefront: "jp", ID: "1547281498"}) {
		t.Fatalf("popstate+hashchange applied = %+v", applied)
	}
	if len(ops) != 0 {
		t.Fatalf("browser Back must not push/replace canonical hash, got %v", ops)
	}

	// Browser Forward returns to Settings -> Files cleanly.
	ctrl.OnBrowserHash("#/settings/files")
	if len(applied) != 2 || applied[1] != (appui.Route{Kind: appui.RouteSettings, Section: "files"}) {
		t.Fatalf("browser Forward applied = %+v", applied)
	}
	if len(ops) != 0 {
		t.Fatalf("browser Forward emitted unexpected history ops: %v", ops)
	}
}

func TestBrowserRouteControllerColdStartDeferredUntilConnectedAndSetupDone(t *testing.T) {
	t.Parallel()

	var ops []string
	connected := false
	setupBlocked := true
	cur := appui.Route{Kind: appui.RouteHome}

	ctrl := newBrowserRouteController(browserRouteHooks{
		pushState:      func(h string) { ops = append(ops, "push:"+h) },
		replaceState:   func(h string) { ops = append(ops, "replace:"+h) },
		currentRoute:   func() (appui.Route, bool) { return cur, !setupBlocked },
		isSetupBlocked: func() bool { return setupBlocked },
		applyRoute: func(r appui.Route, _ bool) appui.RouteApplyResult {
			if setupBlocked || !connected {
				return appui.RoutePending
			}
			cur = r
			return appui.RouteApplied
		},
	})

	ctrl.CaptureInitial("#/album/jp/1547281498")
	ctrl.Start()
	// Initial Home render while setup is active must NOT clobber the URL hash.
	ctrl.OnViewRoute(appui.Route{}, false)
	if len(ops) != 0 {
		t.Fatalf("setup clobbered cold-start hash: %v", ops)
	}

	// Setup finishes while still disconnected: still pending, hash untouched.
	setupBlocked = false
	ctrl.OnViewRoute(appui.Route{Kind: appui.RouteHome}, true)
	if cur.Kind != appui.RouteHome || len(ops) != 0 {
		t.Fatalf("disconnected view clobbered pending route: cur=%+v ops=%v", cur, ops)
	}

	// Backend connects: WatchRoute triggers pending flush to the deep-linked album.
	connected = true
	ctrl.OnViewRoute(appui.Route{Kind: appui.RouteHome}, true)
	if cur != (appui.Route{Kind: appui.RouteAlbum, Storefront: "jp", ID: "1547281498"}) {
		t.Fatalf("cold-start route did not restore after connect: cur=%+v", cur)
	}
	if !slices.Equal(ops, []string{"replace:#/album/jp/1547281498"}) {
		t.Fatalf("cold-start ops = %v", ops)
	}
}

func TestBrowserRouteControllerPreservesDeepLinkAndHandlesAsyncJobFallback(t *testing.T) {
	t.Parallel()

	var ops []string
	cur := appui.Route{Kind: appui.RouteHome}
	ctrl := newBrowserRouteController(browserRouteHooks{
		pushState:    func(h string) { ops = append(ops, "push:"+h) },
		replaceState: func(h string) { ops = append(ops, "replace:"+h) },
		currentRoute: func() (appui.Route, bool) { return cur, true },
		applyRoute: func(r appui.Route, _ bool) appui.RouteApplyResult {
			if r.Kind == appui.RouteQueueJob {
				return appui.RouteAsync
			}
			cur = r
			return appui.RouteApplied
		},
	})

	// Wrapper-connect deep links must never be consumed or overwritten.
	ctrl.CaptureInitial("#wrapper-connect?server=https://hm.amdl.dev&ticket=abc")
	ctrl.OnBrowserHash("#wrapper-connect?server=https://hm.amdl.dev&ticket=abc")
	if len(ops) != 0 {
		t.Fatalf("wrapper-connect deep link touched history: %v", ops)
	}

	// Async missing job holds its hash during load, then replaces to #/queue on 404.
	ctrl.OnBrowserHash("#/queue/missing_job")
	ctrl.OnViewRoute(appui.Route{Kind: appui.RouteHome}, true)
	if len(ops) != 0 {
		t.Fatalf("pre-load Home overwrote async job hash: %v", ops)
	}
	cur = appui.Route{Kind: appui.RouteQueue}
	ctrl.OnViewRoute(cur, true)
	if !slices.Equal(ops, []string{"replace:#/queue"}) {
		t.Fatalf("missing job fallback ops = %v, want [replace:#/queue]", ops)
	}
}

func TestBrowserRouteControllerMissingJobOnQueueClearsAsyncHashAndSyncsHome(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads":
			testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{}})
		case "/api/v1/downloads/job_missing":
			testkit.Fail(w, http.StatusNotFound, "not_found", "job not found")
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	th := testkit.NewThread(t)
	s := store.New(th.Post, nil)
	defer s.Close()
	cl, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	s.Connect(cl)
	th.Until(func() bool { return s.Loaded })

	a := &appui.App{
		Store:        s,
		Art:          artwork.New(th.Post),
		Settings:     mode.Settings{Mode: mode.Remote, RemoteURL: srv.URL},
		Act:          shotActions{},
		Theme:        "dark",
		FlatBackdrop: true,
	}
	a.Go(appui.ScreenQueue)

	var ops []string
	var curHash string
	ctrl := newBrowserRouteController(browserRouteHooks{
		pushState: func(h string) {
			curHash = h
			ops = append(ops, "push:"+h)
		},
		replaceState: func(h string) {
			curHash = h
			ops = append(ops, "replace:"+h)
		},
		currentRoute:        a.CurrentRoute,
		applyRoute:          a.ApplyRoute,
		isSetupBlocked:      a.SetupBlocksNavigation,
		isRouteAsyncPending: a.RouteAsyncPending,
	})

	tt := ui.NewTester(func() {
		a.View()
		a.WatchRoute(func(r appui.Route, ok bool) {
			ctrl.OnViewRoute(r, ok)
		})
	}, 1280, 800)
	defer tt.Close()
	tt.Frame()
	ctrl.Start()
	tt.Frame()
	if curHash != "#/queue" {
		t.Fatalf("initial hash on Queue = %q, want #/queue (ops=%v)", curHash, ops)
	}

	// Visit nonexistent #/queue/job_missing while ALREADY on Queue -> 404.
	ops = nil
	curHash = "#/queue/job_missing"
	ctrl.OnBrowserHash("#/queue/job_missing")
	th.Until(func() bool { return !a.RouteAsyncPending() })
	tt.Frame()

	if curHash != "#/queue" {
		t.Fatalf("after 404 on Queue, address bar stuck at %q, want #/queue (ops=%v)", curHash, ops)
	}
	if !slices.Equal(ops, []string{"replace:#/queue"}) {
		t.Fatalf("404 fallback ops = %v, want [replace:#/queue]", ops)
	}

	// Clicking Home afterward must cleanly update address bar to "#/"!
	a.Go(appui.ScreenHome)
	tt.Frame()
	if curHash != "#/" {
		t.Fatalf("after clicking Home, address bar = %q, want #/ (ops=%v)", curHash, ops)
	}
}
