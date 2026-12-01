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

// An artist's Download all opens the parts of the discography it offers, and
// choosing one starts that download: the menu is the confirmation, since the
// whole discography can be hundreds of tracks.
func TestArtistDownloadAllOffersThePartsOfTheDiscography(t *testing.T) {
	artist := client.SearchHit{Type: "artist", ID: "9", Name: "An Artist", URL: "https://music.apple.com/us/artist/x/9"}
	var mu sync.Mutex
	var submitted map[string]any
	a, run := demoOver(t, map[string]http.HandlerFunc{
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
	s.SetOmniText("an artist")
	s.WantSearch("an artist")
	s.Search.Artist = store.ArtistPages{ID: artist.ID, Status: store.SearchReady, Artist: artist,
		Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "90", Name: "An Album", ArtistName: artist.Name}}}}
	tt := ui.NewTester(a.View, 1280, 800)
	a.FocusField()
	tt.Frame()
	if err := tt.Click("Download all"); err != nil {
		t.Fatalf("no Download all: %v in %q", err, tt.Texts())
	}
	if err := tt.ChooseMenuItem("Singles & EPs only"); err != nil {
		t.Fatalf("%v in %q", err, tt.Menu())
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
