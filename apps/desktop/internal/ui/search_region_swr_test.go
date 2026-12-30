package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
)

func TestSearchRegionSwitchBlocksStaleClicksAndRemountsUnderReducedMotion(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, _ := newTestApp(prefs)
	a.PageMotion = false // exercises reduced-motion path too
	a.Store.Server.Accounts = []client.Account{
		{ID: "a-us", Region: "us", Default: true, Enabled: true, State: client.AccountActive},
		{ID: "a-jp", Region: "jp", Enabled: true, State: client.AccountActive},
	}
	a.Store.SetOmniText("yorushika")
	a.Store.WantSearch("yorushika")
	a.Store.Search.Status = store.SearchReady
	a.Store.Search.Result = &client.SearchResult{
		Term:       "yorushika",
		Storefront: "us",
		Albums: &client.HitGroup{
			Items: []client.SearchHit{{
				Type:       "album",
				ID:         "alb-us",
				Name:       "US Album",
				ArtistName: "Yorushika",
				URL:        "https://music.apple.com/us/album/x/alb-us",
			}},
		},
	}

	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	if !tt.HasText("US Album") {
		t.Fatal("initial US search result did not render")
	}

	// Simulate an in-flight region switch keeping the previous US result as stale.
	a.Store.Search.Region = "jp"
	a.Store.Search.Status = store.SearchLoading
	a.Store.Search.Stale = true
	a.Sync()
	tt.Frame()

	// Clicking the stale album card must NOT navigate into the old US album.
	_ = tt.Click("US Album")
	tt.Frame()
	if a.Screen != ScreenHome || a.Store.Search.Album.ID != "" {
		t.Fatalf("stale search card click navigated: screen=%v album=%q", a.Screen, a.Store.Search.Album.ID)
	}

	// Once JP lands, the reduced-motion stage remounts cleanly to the JP result.
	a.Store.Search.Status = store.SearchReady
	a.Store.Search.Stale = false
	a.Store.Search.Result = &client.SearchResult{
		Albums: &client.HitGroup{
			Items: []client.SearchHit{{
				Type:       "album",
				ID:         "alb-jp",
				Name:       "JP Album",
				ArtistName: "Yorushika",
				URL:        "https://music.apple.com/jp/album/x/alb-jp",
			}},
		},
	}
	a.Sync()
	tt.Frame()
	if !tt.HasText("JP Album") || tt.HasText("US Album") {
		t.Fatalf("JP result did not replace stale US result: texts=%v", tt.Texts())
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
