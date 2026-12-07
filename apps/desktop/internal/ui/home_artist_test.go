package ui

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// An artist's download button follows the active native Apple Music shelf pill
// and asks for confirmation before queuing a bulk artist download.
func TestArtistDownloadAllOffersThePartsOfTheDiscography(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	artist := client.SearchHit{Type: "artist", ID: "9", Name: "Ado", URL: "https://music.apple.com/cn/artist/ado/9"}
	var mu sync.Mutex
	var submitted map[string]any
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/artists/9/albums": func(w http.ResponseWriter, r *http.Request) {
			inc := r.URL.Query().Get("include")
			if inc == "" {
				inc = domain.ArtistIncludeAll
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:   "cn",
				Artist:       artist,
				Include:      inc,
				PrimaryTotal: 73,
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 6},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 60},
					{ID: domain.ArtistIncludeLive, Label: "Live", Count: 6},
					{ID: domain.ArtistIncludeCompilations, Label: "Compilations", Count: 1},
					{ID: domain.ArtistIncludeAppearsOn, Label: "Appears On", Count: 14},
				},
				Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "90", Name: "Zanmu", ArtistName: artist.Name, ReleaseKind: inc}}},
			})
		},
		"POST /api/v1/downloads": func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			submitted = body
			mu.Unlock()
			testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: 1, Results: []domain.SubmitResult{{
				URL: artist.URL, Status: domain.SubmitPending,
			}}})
		},
	})
	s := a.Store
	s.SetOmniText("ado")
	s.WantSearch("ado")
	s.OpenArtistHit(artist)
	run(func() bool { return s.Search.Artist.Status == store.SearchReady })
	tt := stillTester(a.View, 1280, 800)
	a.FocusField()
	tt.Frame()

	// Primary button reflects the active shelf ("All" -> "Download All") and opens confirmation.
	if err := tt.Click("Download All"); err != nil {
		t.Fatalf("no download button: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if !a.artistConfirmOpen {
		t.Fatal("clicking primary split button did not open confirmation dialog")
	}
	if err := tt.Click("Cancel"); err != nil {
		t.Fatalf("cancel confirm: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if a.artistConfirmOpen {
		t.Fatal("Cancel did not close confirmation dialog")
	}

	// Switching to Singles & EPs pill updates the download button to that shelf.
	if err := tt.Click("Singles & EPs"); err != nil {
		t.Fatalf("click Singles & EPs pill: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		return s.Search.Artist.Include == domain.ArtistIncludeSingles && !s.Search.Artist.Switching
	})
	tt.Frame()
	if err := tt.Click("Download Singles & EPs"); err != nil {
		t.Fatalf("no singles download button: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if !a.artistConfirmOpen || a.artistConfirm.include != domain.ArtistIncludeSingles {
		t.Fatalf("confirm = open:%v include:%q, want singles", a.artistConfirmOpen, a.artistConfirm.include)
	}
	if err := tt.Click("Download Singles & EPs"); err != nil {
		t.Fatalf("confirm singles: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		mu.Lock()
		defer mu.Unlock()
		return submitted != nil
	})
	mu.Lock()
	body := submitted
	mu.Unlock()
	if body["include"] != domain.ArtistIncludeSingles {
		t.Fatalf("submitted %v, want include %q", body, domain.ArtistIncludeSingles)
	}
	if urls, _ := body["urls"].([]any); len(urls) != 1 || urls[0] != artist.URL {
		t.Fatalf("submitted %v, want the artist's link", body)
	}
}

// Switching a shelf pill updates the split button's default label/include and
// hides shelves the artist does not have.
func TestArtistShelfPillsHideEmptyAndSyncSplitButton(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	artist := client.SearchHit{Type: "artist", ID: "9", Name: "Yorushika", URL: "https://music.apple.com/cn/artist/yorushika/9"}
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/artists/9/albums": func(w http.ResponseWriter, r *http.Request) {
			inc := r.URL.Query().Get("include")
			if inc == "" {
				inc = domain.ArtistIncludeAll
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:   "cn",
				Artist:       artist,
				Include:      inc,
				PrimaryTotal: 41,
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 7},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 34},
				},
				Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "100", Name: "Elma", ArtistName: artist.Name, ReleaseKind: inc}}},
			})
		},
	})
	s := a.Store
	s.SetOmniText("yorushika")
	s.WantSearch("yorushika")
	s.OpenArtistHit(artist)
	run(func() bool { return s.Search.Artist.Status == store.SearchReady })

	tt := stillTester(a.View, 1280, 800)
	tt.Frame()
	// Assert exact shelf pills (avoid matching the sidebar's "Live" connection badge).
	opts := artistShelfOptions(&s.Search.Artist)
	if len(opts) != 3 || opts[0].id != domain.ArtistIncludeAll || opts[1].id != domain.ArtistIncludeAlbums || opts[2].id != domain.ArtistIncludeSingles {
		t.Fatalf("shelf options = %+v, want [all albums singles]", opts)
	}
	if _, ok := tt.Find("Compilations"); ok {
		t.Fatalf("empty Compilations shelf should be hidden in %q", tt.Texts())
	}
	if _, ok := tt.Find("Appears On"); ok {
		t.Fatalf("empty Appears On shelf should be hidden in %q", tt.Texts())
	}
	if err := tt.Click("Albums"); err != nil {
		t.Fatalf("click Albums pill: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		return s.Search.Artist.Include == domain.ArtistIncludeAlbums && !s.Search.Artist.Switching
	})
	tt.Frame()
	if _, ok := tt.Find("Download Albums"); !ok {
		t.Fatalf("expected download button to sync to Download Albums, got %q", tt.Texts())
	}
}
