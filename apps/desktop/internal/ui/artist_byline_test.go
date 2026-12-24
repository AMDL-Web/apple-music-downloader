package ui

import (
	"net/http"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func waitForArtistLink(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		tt.Frame()
		if _, ok := tt.AccessByRole(ui.RoleLink, label); ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("queue did not expose artist link %q", label)
		}
	}
}

func TestHeroArtistLinksUseIndividualCatalogIDs(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const by = "A & B & A & B"
	credits := []client.ArtistCredit{{ID: "11", Name: "A & B"}, {ID: "22", Name: "A & B"}}
	for _, tc := range []struct {
		name   string
		status domain.JobStatus
		index  int
	}{
		{"album-first", "", 0}, {"album-second", "", 1},
		{"running", domain.JobRunning, 1}, {"latest", domain.JobCompleted, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, run := demoOver(t, map[string]http.HandlerFunc{
				"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
					testkit.Reply(w, http.StatusOK, client.Lookup{Type: "album", ID: "1888043999", Storefront: "cn", ArtistName: by, ArtistCredits: credits})
				},
			})
			a.PageMotion = false
			if tc.status == "" {
				a.OpenAlbum(client.SearchHit{Type: "album", ID: "1888043999", Name: "Duet"})
				p := &a.Store.Search.Album
				p.Status = store.SearchReady
				p.Album = client.Album{Storefront: "cn", Title: "Duet", ArtistName: by, ArtistID: "11", ArtistCredits: credits}
			} else {
				a.Screen = ScreenQueue
				run(func() bool { return a.Store.Loaded })
				seedLongArtistJob(a, tc.status, true)
				a.Store.Job("j-oshi").ArtistName = by
				a.Sync()
			}
			tt := stillTester(a.View, 1280, 800)
			defer tt.Close()
			tt.Frame()
			r, ok := tt.Find(by)
			if !ok {
				t.Fatalf("missing byline: %q", tt.Texts())
			}
			// The middle is Apple's separator, not part of either link.
			tt.ClickAt(r.Center())
			if got := a.Store.Search.Artist.ID; got != "" {
				t.Fatalf("separator opened %s", got)
			}
			if tc.status != "" {
				waitForArtistLink(t, tt, "Open A & B")
			}
			if after, _ := tt.Find(by); after != r {
				t.Fatalf("links shifted byline: %v -> %v", r, after)
			}
			tt.ClickAt(ui.Point{X: r.X + r.W*(0.25+0.5*float32(tc.index)), Y: r.Center().Y})
			if got := a.Store.Search.Artist; got.ID != credits[tc.index].ID || got.Storefront != "cn" || got.Artist.Name != "A & B" {
				t.Fatalf("opened %q (%s) in %s", got.Artist.Name, got.ID, got.Storefront)
			}
		})
	}
}

func TestSingleCreditAliasPreservesDisplayTextAndLinksToArtist(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const (
		display    = "B KOMACHI RUBY(CV: YURIE IGOMA), ARIMA KANA(CV: MEGUMI HAN), MEMCHO (CV: RUMI OKUBO)"
		artistID   = "1772823618"
		artistName = "B小町"
	)
	credits := []client.ArtistCredit{{ID: artistID, Name: artistName}}
	for _, tc := range []struct {
		name   string
		status domain.JobStatus
	}{
		{"album", ""},
		{"running", domain.JobRunning},
		{"latest", domain.JobCompleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, run := demoOver(t, map[string]http.HandlerFunc{
				"POST /api/v1/lookup": func(w http.ResponseWriter, r *http.Request) {
					testkit.Reply(w, http.StatusOK, client.Lookup{
						Type: "album", ID: "1888043999", Storefront: "cn",
						ArtistName: display, ArtistID: artistID, ArtistCredits: credits,
					})
				},
			})
			a.PageMotion = false
			if tc.status == "" {
				a.OpenAlbum(client.SearchHit{Type: "album", ID: "1888043999", Name: longHeroTitle})
				p := &a.Store.Search.Album
				p.Status = store.SearchReady
				p.Album = client.Album{
					Storefront: "cn", Title: longHeroTitle,
					ArtistName: display, ArtistID: artistID, ArtistCredits: credits,
				}
			} else {
				a.Screen = ScreenQueue
				run(func() bool { return a.Store.Loaded })
				seedLongArtistJob(a, tc.status, true)
				a.Sync()
			}
			tt := stillTester(a.View, 1280, 800)
			defer tt.Close()
			tt.Frame()
			r, ok := tt.Find(display)
			if !ok {
				t.Fatalf("missing full display byline: %q", tt.Texts())
			}
			if tc.status != "" {
				waitForArtistLink(t, tt, "Open "+artistName)
			} else if _, ok := tt.AccessByRole(ui.RoleLink, "Open "+artistName); !ok {
				t.Fatalf("missing single-credit alias link %q", "Open "+artistName)
			}
			if after, _ := tt.Find(display); after != r {
				t.Fatalf("alias link shifted byline: %v -> %v", r, after)
			}
			tt.ClickAt(r.Center())
			if got := a.Store.Search.Artist; got.ID != artistID || got.Storefront != "cn" || got.Artist.Name != artistName {
				t.Fatalf("opened %q (%s) in %s, want %q (%s) in cn", got.Artist.Name, got.ID, got.Storefront, artistName, artistID)
			}
		})
	}
}

func TestArtistLinksNeverTargetSubstrings(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, tc := range []struct {
		display string
		credits []client.ArtistCredit
		line    string
	}{
		{"BLACKPINK & PINK", []client.ArtistCredit{{ID: "22", Name: "PINK"}}, "BLACKPINK & PINK"},
		{"甲和和", []client.ArtistCredit{{ID: "11", Name: "甲"}, {ID: "22", Name: "和"}}, "甲 & 和"},
	} {
		t.Run(tc.display, func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			a.PageMotion = false
			a.OpenAlbum(client.SearchHit{Type: "album", ID: "1888043999", Name: "Duet"})
			p := &a.Store.Search.Album
			p.Status = store.SearchReady
			p.Album = client.Album{Storefront: "cn", Title: "Duet", ArtistName: tc.display, ArtistCredits: tc.credits}
			tt := stillTester(a.View, 1280, 800)
			defer tt.Close()
			tt.Frame()
			r, ok := tt.Find(tc.line)
			if !ok {
				t.Fatalf("missing byline: %q", tt.Texts())
			}
			if len(tc.credits) == 1 {
				// A lone credit links the entire preserved display label rather than
				// slicing or matching a substring inside it (e.g. "PINK" in "BLACKPINK").
				if _, ok := tt.AccessByRole(ui.RoleLink, "Open PINK"); !ok {
					t.Fatal("single credit missing whole-byline link")
				}
				tt.ClickAt(ui.Point{X: r.X + r.W*0.1, Y: r.Center().Y})
				if got := a.Store.Search.Artist; got.ID != "22" || got.Artist.Name != "PINK" {
					t.Fatalf("whole-byline click opened %q (%s)", got.Artist.Name, got.ID)
				}
				return
			}
			tt.ClickAt(r.Center())
			if got := a.Store.Search.Artist.ID; got != "" {
				t.Fatalf("conjunction opened %s", got)
			}
			tt.ClickAt(ui.Point{X: r.X + r.W*0.86, Y: r.Center().Y})
			if got := a.Store.Search.Artist.ID; got != "22" {
				t.Fatalf("second artist opened %q", got)
			}
		})
	}
}
