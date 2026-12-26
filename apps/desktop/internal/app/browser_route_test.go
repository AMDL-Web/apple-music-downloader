package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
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
		pushStateWithEntry:    func(h, _ string) { ops = append(ops, histOp{"push", h}) },
		replaceStateWithEntry: func(h, _ string) { ops = append(ops, histOp{"replace", h}) },
		currentRoute:          func() (appui.Route, bool) { return cur, true },
		applyRouteWithState: func(r appui.Route, _ bool, _ string) appui.RouteApplyResult {
			applied = append(applied, r)
			cur = r
			return appui.RouteApplied
		},
	})

	// Initial empty hash settles with replaceState("#/"), never pushing a duplicate.
	ctrl.CaptureInitial("", "")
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
	albumID := ctrl.last.id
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
	settingsID := ctrl.last.id
	ops = nil
	applied = nil
	ctrl.OnBrowserNav("#/album/jp/1547281498", albumID)
	ctrl.OnBrowserNav("#/album/jp/1547281498", albumID)
	if len(applied) != 1 || applied[0] != (appui.Route{Kind: appui.RouteAlbum, Storefront: "jp", ID: "1547281498"}) {
		t.Fatalf("popstate+hashchange applied = %+v", applied)
	}
	if len(ops) != 0 {
		t.Fatalf("browser Back must not push/replace canonical hash, got %v", ops)
	}

	// Browser Forward returns to Settings -> Files cleanly.
	ctrl.OnBrowserNav("#/settings/files", settingsID)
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
		pushStateWithEntry:    func(h, _ string) { ops = append(ops, "push:"+h) },
		replaceStateWithEntry: func(h, _ string) { ops = append(ops, "replace:"+h) },
		currentRoute:          func() (appui.Route, bool) { return cur, !setupBlocked },
		isSetupBlocked:        func() bool { return setupBlocked },
		applyRouteWithState: func(r appui.Route, _ bool, _ string) appui.RouteApplyResult {
			if setupBlocked || !connected {
				return appui.RoutePending
			}
			cur = r
			return appui.RouteApplied
		},
	})

	ctrl.CaptureInitial("#/album/jp/1547281498", "")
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
	pending := true
	ctrl := newBrowserRouteController(browserRouteHooks{
		pushStateWithEntry:    func(h, _ string) { ops = append(ops, "push:"+h) },
		replaceStateWithEntry: func(h, _ string) { ops = append(ops, "replace:"+h) },
		isRouteAsyncPending:   func() bool { return pending },
		currentRoute:          func() (appui.Route, bool) { return cur, true },
		applyRouteWithState: func(r appui.Route, _ bool, _ string) appui.RouteApplyResult {
			if r.Kind == appui.RouteQueueJob {
				return appui.RouteAsync
			}
			cur = r
			return appui.RouteApplied
		},
	})

	// Wrapper-connect deep links must never be consumed or overwritten.
	ctrl.CaptureInitial("#wrapper-connect?server=https://hm.amdl.dev&ticket=abc", "")
	ctrl.OnBrowserNav("#wrapper-connect?server=https://hm.amdl.dev&ticket=abc", "")
	if len(ops) != 0 {
		t.Fatalf("wrapper-connect deep link touched history: %v", ops)
	}

	// Async missing job holds its hash during load, then replaces to #/queue on 404.
	ctrl.OnBrowserNav("#/queue/missing_job", "")
	ctrl.OnViewRoute(appui.Route{Kind: appui.RouteHome}, true)
	if len(ops) != 0 {
		t.Fatalf("pre-load Home overwrote async job hash: %v", ops)
	}
	pending = false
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
		pushStateWithEntry: func(h, _ string) {
			curHash = h
			ops = append(ops, "push:"+h)
		},
		replaceStateWithEntry: func(h, _ string) {
			curHash = h
			ops = append(ops, "replace:"+h)
		},
		currentRoute:        a.CurrentRoute,
		applyRouteWithState: a.ApplyRouteWithState,
		bindRouteState:      a.BindRouteState,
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
	ctrl.OnBrowserNav("#/queue/job_missing", "")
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
		pushStateWithEntry: func(h, _ string) {
			mu.Lock()
			curHash = h
			ops = append(ops, "push:"+h)
			mu.Unlock()
		},
		replaceStateWithEntry: func(h, _ string) {
			mu.Lock()
			curHash = h
			ops = append(ops, "replace:"+h)
			mu.Unlock()
		},
		currentRoute:        a.CurrentRoute,
		applyRouteWithState: a.ApplyRouteWithState,
		bindRouteState:      a.BindRouteState,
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
	ctrl.OnBrowserNav("#/queue/job_missing", "")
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
	ctrl.OnBrowserNav("#/queue/job_missing", "")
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

func TestBrowserRouteControllerEntryStateDistinguishesLibraryVsCatalogAndMVPreviewLifecycle(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	var (
		libCalls     atomic.Int32
		catalogCalls atomic.Int32
		lookupCalls  atomic.Int32
		dlCalls      atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/accounts":
			testkit.Reply(w, http.StatusOK, client.AccountList{Accounts: []client.Account{
				{ID: "jp1", Region: "jp", Default: true, Enabled: true, AppleLibrary: true, State: client.AccountActive},
				{ID: "jp2", Region: "jp", Enabled: true, AppleLibrary: true, State: client.AccountActive},
			}})
		case "/api/v1/downloads":
			testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10, Downloads: []domain.Job{}})
		case "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		case "/api/v1/apple-library/playlists/p.lib-hist/tracks":
			libCalls.Add(1)
			testkit.Reply(w, http.StatusOK, client.AppleLibraryTracks{
				Items: []domain.AppleLibraryTrack{{SongID: "i.lib", CatalogID: "1", Name: "Lib Track"}},
			})
		case "/api/v1/playlists/pl.u-hist":
			catalogCalls.Add(1)
			testkit.Reply(w, http.StatusOK, client.Album{
				ID: "pl.u-hist", Title: "Catalog Mix", Storefront: "jp",
				Tracks: []client.AlbumTrack{{ID: "2", Name: "Catalog Track"}},
			})
		case "/api/v1/lookup":
			var req struct {
				URL string `json:"url"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			lookupCalls.Add(1)
			if strings.Contains(req.URL, "/910") {
				testkit.Reply(w, http.StatusOK, client.Lookup{
					Input:      "https://music.apple.com/jp/music-video/demo/910",
					Type:       "music-video",
					Storefront: "jp",
					ID:         "910",
					Title:      "Recovered Clip",
					ArtistName: "Artist",
					DurationMS: 205000,
				})
				return
			}
			testkit.Fail(w, http.StatusNotFound, "catalog_not_found", "missing mv")
		default:
			if strings.HasPrefix(r.URL.Path, "/api/v1/downloads/") {
				dlCalls.Add(1)
			}
			testkit.Fail(w, http.StatusNotFound, "not_found", "not found")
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
	s.WatchAccounts()
	th.Until(func() bool { return s.Loaded && len(s.Server.Accounts) == 2 })
	s.Library.AppleAccount = "jp2"

	a := &appui.App{
		Store:        s,
		Art:          artwork.New(th.Post),
		Settings:     mode.Settings{Mode: mode.Remote, RemoteURL: srv.URL},
		Act:          shotActions{},
		Theme:        "dark",
		FlatBackdrop: true,
	}

	type histItem struct {
		hash  string
		entry string
	}
	var stack []histItem
	idx := -1
	ctrl := newBrowserRouteController(browserRouteHooks{
		pushStateWithEntry: func(h, e string) {
			if idx+1 < len(stack) {
				stack = stack[:idx+1]
			}
			stack = append(stack, histItem{hash: h, entry: e})
			idx = len(stack) - 1
		},
		replaceStateWithEntry: func(h, e string) {
			if idx < 0 {
				stack = []histItem{{hash: h, entry: e}}
				idx = 0
				return
			}
			stack[idx] = histItem{hash: h, entry: e}
		},
		currentRoute:        a.CurrentRoute,
		applyRouteWithState: a.ApplyRouteWithState,
		bindRouteState:      a.BindRouteState,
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

	back := func() {
		t.Helper()
		if idx <= 0 {
			t.Fatal("history back underflow")
		}
		idx--
		ctrl.OnBrowserNav(stack[idx].hash, stack[idx].entry)
		tt.Frame()
	}
	forward := func() {
		t.Helper()
		if idx+1 >= len(stack) {
			t.Fatal("history forward overflow")
		}
		idx++
		ctrl.OnBrowserNav(stack[idx].hash, stack[idx].entry)
		tt.Frame()
	}

	// 1. Library (jp2) -> open Library playlist (catalog ID pl.u-hist) -> Back -> Forward.
	a.Go(appui.ScreenLibrary)
	tt.Frame()
	s.OpenAlbumFrom(client.SearchHit{
		Type: "playlist", ID: "pl.u-hist", Name: "My Mix",
		URL: "https://music.apple.com/jp/playlist/my-mix/pl.u-hist",
	}, store.PageSource{Playlist: "p.lib-hist", Account: "jp2", Version: "v7"})
	a.Screen = appui.ScreenAlbum
	a.Sync()
	th.Until(func() bool {
		return s.Search.Album.Status == store.SearchReady && len(s.Search.Album.Album.Tracks) == 1
	})
	tt.Frame()

	// Verify URL hash has no sensitive account info.
	if got := stack[idx].hash; got != "#/playlist/jp/pl.u-hist" {
		t.Fatalf("library playlist hash = %q, want #/playlist/jp/pl.u-hist", got)
	}
	libEntryIdx := idx

	// An equal URL at the same ordinal in an older document must not
	// resolve to this document's private playlist.
	var old histItem
	write := func(h, id string) { old = histItem{hash: h, entry: id} }
	prev := newBrowserRouteController(browserRouteHooks{pushStateWithEntry: write, replaceStateWithEntry: write})
	for _, item := range stack {
		r, ok := appui.ParseRouteHash(item.hash)
		prev.OnViewRoute(r, ok)
	}
	if old.hash != stack[idx].hash || old.entry == stack[idx].entry {
		t.Fatalf("documents aliased public and private entries: old=%+v private=%+v", old, stack[idx])
	}

	// Open the SAME catalog playlist from Home -> creates a distinct history entry!
	a.Go(appui.ScreenHome)
	tt.Frame()
	a.OpenAlbum(client.SearchHit{
		Type: "playlist", ID: "pl.u-hist", Name: "Catalog Mix",
		URL: "https://music.apple.com/jp/playlist/catalog-mix/pl.u-hist",
	})
	th.Until(func() bool {
		return s.Search.Album.Status == store.SearchReady && s.Search.Album.From == (store.PageSource{})
	})
	tt.Frame()
	catEntryIdx := idx
	if stack[catEntryIdx].entry == stack[libEntryIdx].entry {
		t.Fatalf("catalog and library entries shared entry ID %q", stack[catEntryIdx].entry)
	}

	// Back to Home, Forward to Catalog -> still catalog copy.
	back()
	forward()
	if s.Search.Album.From != (store.PageSource{}) || s.Search.Album.Album.Tracks[0].Name != "Catalog Track" {
		t.Fatalf("catalog forward wrongly used library copy: from=%+v tracks=%+v", s.Search.Album.From, s.Search.Album.Album.Tracks)
	}

	// Step back to Library playlist entry -> restores exact jp2 library copy!
	back() // Home
	back() // Library playlist entry
	if s.Search.Album.From.Account != "jp2" || s.Search.Album.From.Playlist != "p.lib-hist" || s.Search.Album.From.Version != "v7" {
		t.Fatalf("stepping back to library playlist entry lost PageSource: %+v", s.Search.Album.From)
	}
	if len(s.Search.Album.Album.Tracks) != 1 || s.Search.Album.Album.Tracks[0].Name != "Lib Track" {
		t.Fatalf("stepping back to library playlist entry lost tracks: %+v", s.Search.Album.Album.Tracks)
	}

	back()
	ctrl.OnBrowserNav(old.hash, old.entry)
	th.Until(func() bool { return s.Search.Album.Status == store.SearchReady })
	if s.Search.Album.From != (store.PageSource{}) || s.Search.Album.Album.Tracks[0].Name != "Catalog Track" {
		t.Fatalf("old document opened the private source: %+v", s.Search.Album.From)
	}

	// 2. Legacy MV preview hash #/queue/preview%3Amusic-video%3A910 recovers via lookup
	// and canonicalizes in place to #/music-video/jp/910 without hitting /downloads/.
	a.Go(appui.ScreenHome)
	tt.Frame()
	ctrl.OnBrowserNav("#/queue/preview%3Amusic-video%3A910", "")
	th.Until(func() bool {
		return !a.RouteAsyncPending() && s.Detail() != nil && s.Detail().PreviewOnly && s.Detail().ResourceID == "910"
	})
	tt.Frame()
	if got := stack[idx].hash; got != "#/music-video/jp/910" {
		t.Fatalf("legacy MV hash did not canonicalize to #/music-video/jp/910, got %q", got)
	}
	if dlCalls.Load() != 0 {
		t.Fatalf("legacy MV preview called /downloads/ %d times, want 0", dlCalls.Load())
	}

	// 3. Missing MV preview #/music-video/jp/404 replaces dead hash back to #/ cleanly.
	a.Go(appui.ScreenHome)
	tt.Frame()
	stackLenBefore := len(stack)
	ctrl.OnBrowserNav("#/music-video/jp/404", "")
	th.Until(func() bool { return !a.RouteAsyncPending() })
	tt.Frame()
	if got := stack[idx].hash; got != "#/" {
		t.Fatalf("missing MV left address bar stuck at %q, want #/", got)
	}
	if len(stack) != stackLenBefore {
		t.Fatalf("missing MV pushed extra history entry: before=%d after=%d stack=%v", stackLenBefore, len(stack), stack)
	}
	if lookupCalls.Load() < 2 {
		t.Fatalf("expected >=2 lookup calls, got %d", lookupCalls.Load())
	}
}
