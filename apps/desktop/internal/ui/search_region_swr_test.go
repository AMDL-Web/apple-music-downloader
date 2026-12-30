package ui

import (
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/themes"
)

func TestSearchRegionSwitchBlocksStaleClicksAndRemountsUnderReducedMotion(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	jpStarted := make(chan struct{}, 1)
	mux1 := http.NewServeMux()
	mux1.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux1.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	mux1.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "default"}})
	})
	mux1.HandleFunc("GET /api/v1/search", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("storefront") == "jp" {
			select {
			case jpStarted <- struct{}{}:
			default:
			}
			<-r.Context().Done()
			return
		}
		testkit.Reply(w, http.StatusOK, client.SearchResult{
			Term:       "yorushika",
			Storefront: "us",
			Albums: &client.HitGroup{
				Items: []client.SearchHit{{
					Type:       "album",
					ID:         "alb-same",
					Name:       "US Same-ID Album",
					ArtistName: "Yorushika",
					URL:        "https://music.apple.com/us/album/x/alb-same",
				}},
			},
		})
	})

	mux2 := http.NewServeMux()
	mux2.HandleFunc("GET /api/v1/downloads", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, client.DownloadList{})
	})
	mux2.HandleFunc("GET /api/v1/downloads/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		<-r.Context().Done()
	})
	mux2.HandleFunc("GET /api/v1/themes", func(w http.ResponseWriter, _ *http.Request) {
		testkit.Reply(w, http.StatusOK, themes.Snapshot{Active: themes.Selection{ThemeID: "default"}})
	})
	mux2.HandleFunc("GET /api/v1/search", func(w http.ResponseWriter, _ *http.Request) {
		// Same Album ID ("alb-same") with JP localized title & storefront URL
		// proves ReduceMotion=true truly remounts retained tiles instead of keeping US copy.
		testkit.Reply(w, http.StatusOK, client.SearchResult{
			Term:       "yorushika",
			Storefront: "jp",
			Albums: &client.HitGroup{
				Items: []client.SearchHit{{
					Type:       "album",
					ID:         "alb-same",
					Name:       "JP 同一IDアルバム",
					ArtistName: "ヨルシカ",
					URL:        "https://music.apple.com/jp/album/x/alb-same",
				}},
			},
		})
	})

	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, _ := newTestApp(prefs)
	th := testkit.NewThread(t)
	a.Store = store.New(th.Post, nil)
	a.Store.SetAfter(testkit.Soon)
	c1 := testkit.Serve(t, mux1)
	c2 := testkit.Serve(t, mux2)
	t.Cleanup(a.Store.Close)

	a.Store.Connect(c1)
	th.Until(func() bool { return a.Store.Conn.Phase == client.Live || a.Store.Loaded })
	a.Store.Server.Accounts = []client.Account{
		{ID: "a-us", Region: "us", Default: true, Enabled: true, State: client.AccountActive},
		{ID: "a-jp", Region: "jp", Enabled: true, State: client.AccountActive},
	}
	a.Store.SetOmniText("yorushika")
	a.Store.SearchNow("yorushika")
	th.Until(func() bool { return a.Store.Search.Status == store.SearchReady && a.Store.Search.Result != nil })

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetReduceMotion(true)
	a.Sync()
	tt.Frame()
	if !tt.HasText("US Same-ID Album") {
		t.Fatalf("initial US search result did not render: texts=%v", tt.Texts())
	}

	// Real SetSearchRegion("jp") keeps US result visible as stale while JP blocks.
	a.Store.SetSearchRegion("jp")
	select {
	case <-jpStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for JP search request")
	}

	// Same-target DetachForRebind mid-switch must keep stale guard active across multiple frames.
	a.Store.DetachForRebind()
	a.Sync()
	tt.Frame()
	tt.Frame()
	if !a.Store.Search.Stale {
		t.Fatal("DetachForRebind cleared Stale mid-region-switch")
	}
	_ = tt.Click("US Same-ID Album")
	tt.Frame()
	if a.Screen != ScreenHome || a.Store.Search.Album.ID != "" {
		t.Fatalf("stale search card click navigated during mid-switch detach: screen=%v album=%q", a.Screen, a.Store.Search.Album.ID)
	}

	// Rebind resumes JP search automatically; under ReduceMotion=true the same-ID card remounts with JP copy.
	a.Store.Rebind(c2)
	th.Until(func() bool { return !a.Store.Search.Stale && a.Store.Search.Status == store.SearchReady })
	a.Sync()
	tt.Frame()
	if !tt.HasText("JP 同一IDアルバム") || tt.HasText("US Same-ID Album") {
		t.Fatalf("JP same-ID result did not replace stale US result under ReduceMotion: texts=%v", tt.Texts())
	}
}

func TestSyncSettingsConnGenPreservesSavedHomeAcrossRebindAndClearsOnReset(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, _ := newTestApp(prefs)
	a.Sync()
	a.savedHomeView = &navSnapshot{}
	a.pendingScrolls = map[string]pendingScrollTarget{"home-body": {y: 120}}

	// Same-target DetachForRebind bumps ConnGen without bumping ResetGen -> keeps savedHomeView.
	a.Store.DetachForRebind()
	a.SyncStore()
	if a.savedHomeView == nil || a.pendingScrolls["home-body"].y != 120 {
		t.Fatal("same-target rebind unexpectedly wiped savedHomeView/pendingScrolls")
	}

	// Full Connect(nil) bumps ResetGen -> clears savedHomeView and pendingScrolls.
	a.Store.Connect(nil)
	a.SyncStore()
	if a.savedHomeView != nil || a.pendingScrolls != nil {
		t.Fatal("full reset did not clear savedHomeView/pendingScrolls")
	}
}
