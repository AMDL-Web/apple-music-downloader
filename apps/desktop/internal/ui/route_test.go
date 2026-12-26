package ui

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/artwork"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestParseAndFormatRouteHash(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name     string
		raw      string
		want     Route
		wantOK   bool
		wantHash string
	}{
		{"empty", "", Route{Kind: RouteHome}, true, "#/"},
		{"bare-hash", "#", Route{Kind: RouteHome}, true, "#/"},
		{"root", "#/", Route{Kind: RouteHome}, true, "#/"},
		{"home-query", "#/?q=YOASOBI+%E5%A4%9C%E3%81%AB%E9%A7%86%E3%81%91%E3%82%8B", Route{Kind: RouteHome, Query: "YOASOBI 夜に駆ける"}, true, "#/?q=YOASOBI+%E5%A4%9C%E3%81%AB%E9%A7%86%E3%81%91%E3%82%8B"},
		{"queue", "#/queue", Route{Kind: RouteQueue}, true, "#/queue"},
		{"queue-job", "#/queue/job_abc123", Route{Kind: RouteQueueJob, ID: "job_abc123"}, true, "#/queue/job_abc123"},
		{"library", "#/library", Route{Kind: RouteLibrary}, true, "#/library"},
		{"recognize", "#/recognize", Route{Kind: RouteRecognize}, true, "#/recognize"},
		{"settings", "#/settings", Route{Kind: RouteSettings}, true, "#/settings"},
		{"settings-status-alias", "#/settings/status", Route{Kind: RouteSettings}, true, "#/settings"},
		{"settings-section", "#/settings/quality", Route{Kind: RouteSettings, Section: "quality"}, true, "#/settings/quality"},
		{"settings-unknown-section", "#/settings/does-not-exist", Route{Kind: RouteSettings}, true, "#/settings"},
		{"album-sf", "#/album/jp/1547281498", Route{Kind: RouteAlbum, Storefront: "jp", ID: "1547281498"}, true, "#/album/jp/1547281498"},
		{"album-no-sf", "#/album/1547281498", Route{Kind: RouteAlbum, ID: "1547281498"}, true, "#/album/1547281498"},
		{"playlist-sf", "#/playlist/us/pl.u-abc123", Route{Kind: RoutePlaylist, Storefront: "us", ID: "pl.u-abc123"}, true, "#/playlist/us/pl.u-abc123"},
		{"artist-sf", "#/artist/jp/1490256993", Route{Kind: RouteArtist, Storefront: "jp", ID: "1490256993"}, true, "#/artist/jp/1490256993"},
		{"artist-shelf", "#/artist/jp/1490256993?include=singles", Route{Kind: RouteArtist, Storefront: "jp", ID: "1490256993", Include: "singles"}, true, "#/artist/jp/1490256993?include=singles"},
		{"artist-default-include-elided", "#/artist/jp/1490256993?include=all", Route{Kind: RouteArtist, Storefront: "jp", ID: "1490256993"}, true, "#/artist/jp/1490256993"},
		{"unknown-fallback", "#/not-a-route/123", Route{Kind: RouteHome}, true, "#/"},
		{"deep-link-ignored-dash", "#wrapper-connect?server=https://hm.amdl.dev&ticket=t1", Route{}, false, ""},
		{"deep-link-ignored-slash", "#wrapper/connect?server=https://hm.amdl.dev&ticket=t1", Route{}, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ParseRouteHash(tc.raw)
			if ok != tc.wantOK {
				t.Fatalf("ParseRouteHash(%q) ok = %v, want %v", tc.raw, ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if got != tc.want {
				t.Fatalf("ParseRouteHash(%q) = %+v, want %+v", tc.raw, got, tc.want)
			}
			if hash := got.Hash(); hash != tc.wantHash {
				t.Fatalf("Route.Hash() = %q, want %q", hash, tc.wantHash)
			}
			// Canonical hash must round-trip cleanly.
			round, rok := ParseRouteHash(tc.wantHash)
			if !rok || round != got {
				t.Fatalf("round-trip ParseRouteHash(%q) = (%+v, %v), want (%+v, true)", tc.wantHash, round, rok, got)
			}
		})
	}
}

func TestShouldReplaceRoute(t *testing.T) {
	t.Parallel()
	if !ShouldReplaceRoute(Route{Kind: RouteHome}, Route{Kind: RouteHome, Query: "ado"}) {
		t.Fatal("search query update on Home should replaceState")
	}
	if !ShouldReplaceRoute(Route{Kind: RouteSettings}, Route{Kind: RouteSettings, Section: "files"}) {
		t.Fatal("settings section change should replaceState")
	}
	if !ShouldReplaceRoute(Route{Kind: RouteArtist, Storefront: "jp", ID: "1"}, Route{Kind: RouteArtist, Storefront: "jp", ID: "1", Include: "singles"}) {
		t.Fatal("same artist shelf change should replaceState")
	}
	if !ShouldReplaceRoute(Route{Kind: RouteAlbum, ID: "10"}, Route{Kind: RouteAlbum, Storefront: "jp", ID: "10"}) {
		t.Fatal("same album storefront fill-in should replaceState")
	}
	if ShouldReplaceRoute(Route{Kind: RouteHome}, Route{Kind: RouteQueue}) {
		t.Fatal("Home -> Queue should pushState")
	}
	if ShouldReplaceRoute(Route{Kind: RouteAlbum, Storefront: "jp", ID: "10"}, Route{Kind: RouteAlbum, Storefront: "jp", ID: "20"}) {
		t.Fatal("different album IDs should pushState")
	}
	if ShouldReplaceRoute(Route{Kind: RouteQueue}, Route{Kind: RouteQueueJob, ID: "j1"}) {
		t.Fatal("Queue -> QueueJob should pushState")
	}
}

func TestApplyRouteColdStartFetchesDataAfterConnect(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/downloads":
			testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{}})
		case "/api/v1/downloads/job_cold_42":
			testkit.Reply(w, http.StatusOK, client.DownloadDetail{
				Job: domain.Job{
					ID:     "job_cold_42",
					Type:   "song",
					Status: domain.JobCompleted,
					Title:  "Idol",
					Input:  "https://music.apple.com/jp/song/1680896261",
				},
			})
		case "/api/v1/albums/1547281498":
			testkit.Reply(w, http.StatusOK, client.Album{
				ID:         "1547281498",
				Title:      "THE BOOK",
				ArtistName: "YOASOBI",
				Storefront: "jp",
				Tracks:     []client.AlbumTrack{{ID: "t1", TrackNumber: 1, DiscNumber: 1, Name: "Epilogue"}},
			})
		case "/api/v1/artists/1490256993/albums":
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:   "jp",
				Include:      r.URL.Query().Get("include"),
				PrimaryTotal: 2,
				Artist:       client.SearchHit{Type: "artist", ID: "1490256993", Name: "YOASOBI"},
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1},
				},
				Albums: client.HitGroup{
					Items: []client.SearchHit{{Type: "album", ID: "1547281498", Name: "THE BOOK"}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	th := testkit.NewThread(t)
	s := store.New(th.Post, nil)
	defer s.Close()
	a := &App{
		Store:        s,
		Art:          artwork.New(th.Post),
		Settings:     remoteSettings(),
		Act:          &fakeActions{},
		Theme:        "dark",
		FlatBackdrop: true,
	}

	// Before Connect, album/artist/job routes defer cleanly.
	if got := a.ApplyRoute(Route{Kind: RouteAlbum, Storefront: "jp", ID: "1547281498"}, true); got != RoutePending {
		t.Fatalf("disconnected album ApplyRoute = %v, want RoutePending", got)
	}
	if got := a.ApplyRoute(Route{Kind: RouteQueueJob, ID: "job_cold_42"}, true); got != RoutePending {
		t.Fatalf("disconnected job ApplyRoute = %v, want RoutePending", got)
	}
	// Static screen route works even before Connect.
	if got := a.ApplyRoute(Route{Kind: RouteSettings, Section: "quality"}, true); got != RouteApplied {
		t.Fatalf("settings ApplyRoute = %v, want RouteApplied", got)
	}
	if cur, ok := a.CurrentRoute(); !ok || cur != (Route{Kind: RouteSettings, Section: "quality"}) {
		t.Fatalf("CurrentRoute after settings = (%+v, %v)", cur, ok)
	}

	// Setup blocks navigation until dismissed.
	a.OpenFirstSetup()
	if got := a.ApplyRoute(Route{Kind: RouteQueue}, true); got != RoutePending {
		t.Fatalf("setup-blocked ApplyRoute = %v, want RoutePending", got)
	}
	if _, ok := a.CurrentRoute(); ok {
		t.Fatal("CurrentRoute should return ok=false while ScreenSetup is active")
	}
	a.finishFirstSetup()

	// Connect client and restore album, artist, and job detail routes.
	cl, err := client.New(srv.URL)
	if err != nil {
		t.Fatalf("client.New: %v", err)
	}
	s.Connect(cl)

	if got := a.ApplyRoute(Route{Kind: RouteAlbum, Storefront: "jp", ID: "1547281498"}, true); got != RouteApplied {
		t.Fatalf("connected album ApplyRoute = %v, want RouteApplied", got)
	}
	th.Until(func() bool {
		return s.Search.Album.Status == store.SearchReady && s.Search.Album.Album.Title == "THE BOOK"
	})
	if cur, ok := a.CurrentRoute(); !ok || cur != (Route{Kind: RouteAlbum, Storefront: "jp", ID: "1547281498"}) {
		t.Fatalf("CurrentRoute on album = (%+v, %v)", cur, ok)
	}

	if got := a.ApplyRoute(Route{Kind: RouteArtist, Storefront: "jp", ID: "1490256993", Include: "singles"}, true); got != RouteApplied {
		t.Fatalf("connected artist ApplyRoute = %v, want RouteApplied", got)
	}
	th.Until(func() bool {
		return s.Search.Artist.Status == store.SearchReady && s.Search.Artist.Artist.Name == "YOASOBI"
	})
	if cur, ok := a.CurrentRoute(); !ok || cur != (Route{Kind: RouteArtist, Storefront: "jp", ID: "1490256993", Include: "singles"}) {
		t.Fatalf("CurrentRoute on artist = (%+v, %v)", cur, ok)
	}

	// Cold-start job not in initial snapshot loads asynchronously and opens detail.
	if got := a.ApplyRoute(Route{Kind: RouteQueueJob, ID: "job_cold_42"}, true); got != RouteAsync {
		t.Fatalf("cold job ApplyRoute = %v, want RouteAsync", got)
	}
	th.Until(func() bool { return a.Screen == ScreenAlbum && s.DetailID == "job_cold_42" && s.Detail() != nil })
	if cur, ok := a.CurrentRoute(); !ok || cur != (Route{Kind: RouteQueueJob, ID: "job_cold_42"}) {
		t.Fatalf("CurrentRoute on job = (%+v, %v)", cur, ok)
	}
}

func TestApplyRouteHonorsSetupBlocksNavigation(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := mode.DefaultSettings()
	a, _ := newTestApp(s)
	a.OpenSetup("")
	if got := a.ApplyRoute(Route{Kind: RouteQueue}, true); got != RoutePending {
		t.Fatalf("ApplyRoute during first-run setup = %v, want RoutePending", got)
	}
	if a.Screen != ScreenSetup {
		t.Fatalf("screen escaped setup: %v", a.Screen)
	}
}
