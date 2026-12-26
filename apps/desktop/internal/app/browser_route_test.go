package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

func TestBrowserRouteControllerCursorResetUnblocksAsyncJobHashAndAllowsRetry(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	job1Started := make(chan struct{}, 1)
	releaseJob1 := make(chan struct{})
	var closeJob1 sync.Once
	t.Cleanup(func() { closeJob1.Do(func() { close(releaseJob1) }) })

	triggerSSEClose := make(chan struct{})
	var closeSSE1 sync.Once
	t.Cleanup(func() { closeSSE1.Do(func() { close(triggerSSEClose) }) })

	var jobCalls atomic.Int32
	var listCalls atomic.Int32
	var eventsCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads":
			if listCalls.Add(1) == 1 {
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10, Downloads: []domain.Job{}})
				return
			}
			// Replacement DB has rolled-back EventCursor=1.
			testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1, Downloads: []domain.Job{}})
		case "/api/v1/downloads/events":
			n := eventsCalls.Add(1)
			if n == 1 {
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				if fl, ok := w.(http.Flusher); ok {
					fl.Flush()
				}
				select {
				case <-triggerSSEClose:
				case <-r.Context().Done():
				}
				return
			}
			if n == 2 {
				// Signal confirmed CursorReset (410 Gone with cursor_reset).
				testkit.Fail(w, http.StatusGone, "cursor_reset", "event cursor reset")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		case "/api/v1/downloads/job_missing":
			n := jobCalls.Add(1)
			if n == 1 {
				select {
				case job1Started <- struct{}{}:
				default:
				}
				select {
				case <-releaseJob1:
				case <-r.Context().Done():
					return
				}
			}
			testkit.Fail(w, http.StatusNotFound, "not_found", fmt.Sprintf("missing #%d", n))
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
	th.Until(func() bool { return s.Loaded && s.Conn.Phase == client.Live })
	initialEpoch := s.DBEpoch()

	a := &appui.App{
		Store:        s,
		Art:          artwork.New(th.Post),
		Settings:     mode.Settings{Mode: mode.Remote, RemoteURL: srv.URL},
		Act:          shotActions{},
		Theme:        "dark",
		FlatBackdrop: true,
	}
	a.Go(appui.ScreenQueue)

	var mu sync.Mutex
	var ops []string
	var curHash string
	ctrl := newBrowserRouteController(browserRouteHooks{
		pushState: func(h string) {
			mu.Lock()
			curHash = h
			ops = append(ops, "push:"+h)
			mu.Unlock()
		},
		replaceState: func(h string) {
			mu.Lock()
			curHash = h
			ops = append(ops, "replace:"+h)
			mu.Unlock()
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

	// 1. Visit #/queue/job_missing while on Queue; first GET blocks.
	mu.Lock()
	ops = nil
	curHash = "#/queue/job_missing"
	mu.Unlock()
	ctrl.OnBrowserHash("#/queue/job_missing")
	testkit.Await(t, job1Started)
	if !a.RouteAsyncPending() {
		t.Fatal("expected RouteAsyncPending() == true while GET #1 is blocked")
	}

	// 2. Trigger real SSE CursorReset (410 -> replacement snapshot) BEFORE GET #1 returns.
	closeSSE1.Do(func() { close(triggerSSEClose) })
	th.Until(func() bool { return s.DBEpoch() > initialEpoch })
	a.SyncStore()
	tt.Frame()

	// Release old-epoch 404 response.
	closeJob1.Do(func() { close(releaseJob1) })
	// Pump thread briefly so old callback executes cleanly.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		th.Drain()
		a.SyncStore()
		tt.Frame()
		mu.Lock()
		h := curHash
		mu.Unlock()
		if !a.RouteAsyncPending() && h == "#/queue" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if a.RouteAsyncPending() {
		t.Fatal("RouteAsyncPending() permanently stuck true after CursorReset")
	}
	mu.Lock()
	gotHash := curHash
	gotOps := slices.Clone(ops)
	mu.Unlock()
	if gotHash != "#/queue" {
		t.Fatalf("address bar stuck at %q after CursorReset, want #/queue (ops=%v)", gotHash, gotOps)
	}

	// 3. Revisiting #/queue/job_missing MUST issue a fresh GET #2 against the new DB!
	ctrl.OnBrowserHash("#/queue/job_missing")
	th.Until(func() bool { return jobCalls.Load() >= 2 && !a.RouteAsyncPending() })
	a.SyncStore()
	tt.Frame()
	mu.Lock()
	gotHash2 := curHash
	mu.Unlock()
	if gotHash2 != "#/queue" {
		t.Fatalf("after second 404, address bar = %q, want #/queue", gotHash2)
	}
}
