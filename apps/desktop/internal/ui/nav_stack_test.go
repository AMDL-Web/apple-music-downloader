package ui

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func makeNamedTracks(prefix string, count int) []client.AlbumTrack {
	out := make([]client.AlbumTrack, count)
	for i := range count {
		out[i] = client.AlbumTrack{
			ID:          fmt.Sprintf("%s-t%d", prefix, i+1),
			TrackNumber: i + 1,
			DiscNumber:  1,
			Name:        fmt.Sprintf("%s Track %02d", prefix, i+1),
			DurationMS:  210_000,
		}
	}
	return out
}

func makeArtistReleaseHits(prefix string, count int) []client.SearchHit {
	out := make([]client.SearchHit, count)
	for i := range count {
		out[i] = client.SearchHit{
			Type:        "album",
			ID:          fmt.Sprintf("%s-rel-%d", prefix, i+1),
			Name:        fmt.Sprintf("%s Release %02d", prefix, i+1),
			ArtistName:  "Hikaru Utada",
			ArtistID:    "art-utada",
			URL:         fmt.Sprintf("https://music.apple.com/jp/album/%s-rel-%d", prefix, i+1),
			ReleaseKind: domain.ArtistIncludeAlbums,
		}
	}
	return out
}

func TestPlaylistTabSwitchKeepaliveAndDoubleClickHomeReset(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	playlistHit := client.SearchHit{
		Type:       "playlist",
		ID:         "pl.u-big-100",
		Name:       "J-Pop Essentials",
		ArtistName: "Apple Music",
		URL:        "https://music.apple.com/jp/playlist/j-pop/pl.u-big-100",
		TrackCount: 60,
	}
	otherJob := domain.Job{
		ID:     "job-other-song",
		Type:   "song",
		Status: domain.JobCompleted,
		Title:  "Unrelated Song",
		Input:  "https://music.apple.com/jp/song/999",
	}

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/search": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.SearchResult{
				Term:       r.URL.Query().Get("term"),
				Storefront: "jp",
				Playlists:  &client.HitGroup{Items: []client.SearchHit{playlistHit}},
			})
		},
		"GET /api/v1/playlists/pl.u-big-100": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.Album{
				ID:         "pl.u-big-100",
				Title:      "J-Pop Essentials",
				ArtistName: "Apple Music",
				Storefront: "jp",
				Tracks:     makeNamedTracks("pl", 60),
			})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })
	s.Jobs = append(s.Jobs, &store.Job{Job: otherJob})

	// Search on Home and open the 60-track playlist.
	a.Go(ScreenHome)
	s.SetOmniText("jpop")
	s.SearchNow("jpop")
	run(func() bool { return s.Search.Status == store.SearchReady })

	a.OpenAlbum(playlistHit)
	run(func() bool {
		return s.Search.Album.Status == store.SearchReady && len(s.Search.Album.Album.Tracks) == 60
	})

	tt := stillTester(a.View, 1280, 720)
	defer tt.Close()
	tt.Frame()

	if a.albumList == nil || a.albumList.MaxY() <= 0 {
		t.Fatalf("expected scrollable playlist track list, got albumList=%v", a.albumList)
	}
	wantY := min(float32(600), a.albumList.MaxY())
	a.albumList.ScrollTo(0, wantY)
	tt.Frame()
	if got := a.albumList.Y(); got < wantY-5 {
		t.Fatalf("playlist did not scroll to %v, got %v", wantY, got)
	}

	// Switch away to Queue -> inspect another job -> Settings -> back to Home.
	a.Go(ScreenQueue)
	tt.Frame()
	if a.Screen != ScreenQueue {
		t.Fatalf("expected ScreenQueue, got %v", a.Screen)
	}
	a.OpenJob(otherJob.ID)
	tt.Frame()
	a.Go(ScreenSettings)
	tt.Frame()

	// Returning to Home restores the kept-alive playlist and its scroll position.
	a.Go(ScreenHome)
	tt.Frame()
	tt.Frame()
	if a.Screen != ScreenAlbum || s.Search.Album.ID != playlistHit.ID {
		t.Fatalf("returning to Home lost kept-alive playlist: screen=%v album=%q", a.Screen, s.Search.Album.ID)
	}
	if a.navScreen() != ScreenHome {
		t.Fatalf("sidebar should highlight Home for kept-alive playlist, got %v", a.navScreen())
	}
	if a.backLabel() != "Results" {
		t.Fatalf("kept-alive playlist backLabel = %q, want Results", a.backLabel())
	}
	if got := a.albumList.Y(); got < wantY-10 {
		t.Fatalf("kept-alive playlist lost scroll position: got %v, want ~%v", got, wantY)
	}

	// Clicking Home a second time while already on Home's playlist resets to Home search results.
	a.Go(ScreenHome)
	tt.Frame()
	if a.Screen != ScreenHome || s.Search.Artist.ID != "" || s.Search.Term != "jpop" {
		t.Fatalf("second Home tap did not reset to search results: screen=%v artist=%q term=%q", a.Screen, s.Search.Artist.ID, s.Search.Term)
	}
	// Switching Queue -> Home now stays on Home search results (keepalive cleared).
	a.Go(ScreenQueue)
	a.Go(ScreenHome)
	if a.Screen != ScreenHome {
		t.Fatalf("stale playlist resurrected after Home root reset: screen=%v", a.Screen)
	}
}

func TestMultiLevelReturnStackPreservesSourceAlbumAndScroll(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	album1 := client.SearchHit{
		Type:       "album",
		ID:         "alb-first-love",
		Name:       "First Love",
		ArtistName: "Hikaru Utada",
		ArtistID:   "art-utada",
		URL:        "https://music.apple.com/jp/album/first-love/alb-first-love",
		TrackCount: 45,
	}
	album2 := client.SearchHit{
		Type:       "album",
		ID:         "alb-bad-mode",
		Name:       "BAD MODE",
		ArtistName: "Hikaru Utada",
		ArtistID:   "art-utada",
		URL:        "https://music.apple.com/jp/album/bad-mode/alb-bad-mode",
		TrackCount: 45,
	}
	artistHit := client.SearchHit{
		Type: "artist",
		ID:   "art-utada",
		Name: "Hikaru Utada",
		URL:  "https://music.apple.com/jp/artist/hikaru-utada/art-utada",
	}
	artistReleases := append([]client.SearchHit{album2}, makeArtistReleaseHits("utada", 24)...)

	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/search": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.SearchResult{
				Term:       r.URL.Query().Get("term"),
				Storefront: "jp",
				Albums:     &client.HitGroup{Items: []client.SearchHit{album1}},
			})
		},
		"GET /api/v1/albums/alb-first-love": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.Album{
				ID:         album1.ID,
				Title:      album1.Name,
				ArtistName: album1.ArtistName,
				ArtistID:   album1.ArtistID,
				Storefront: "jp",
				Tracks:     makeNamedTracks("fl", 45),
			})
		},
		"GET /api/v1/albums/alb-bad-mode": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.Album{
				ID:         album2.ID,
				Title:      album2.Name,
				ArtistName: album2.ArtistName,
				ArtistID:   album2.ArtistID,
				Storefront: "jp",
				Tracks:     makeNamedTracks("bm", 45),
			})
		},
		"GET /api/v1/artists/art-utada/albums": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:   "jp",
				Include:      domain.ArtistIncludeAll,
				PrimaryTotal: len(artistReleases),
				Artist:       artistHit,
				Sections:     []client.ArtistSection{{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: len(artistReleases)}},
				Albums:       client.HitGroup{Items: artistReleases},
			})
		},
	})
	s := a.Store
	run(func() bool { return s.Loaded })

	tt := stillTester(a.View, 1280, 680)
	defer tt.Close()

	// 1. Search "utada" -> open Album 1 ("First Love") and scroll down.
	a.Go(ScreenHome)
	s.SetOmniText("utada")
	s.SearchNow("utada")
	run(func() bool { return s.Search.Status == store.SearchReady })

	a.OpenAlbum(album1)
	run(func() bool { return s.Search.Album.ID == album1.ID && s.Search.Album.Status == store.SearchReady })
	tt.Frame()

	album1Scroll := min(float32(420), a.albumList.MaxY())
	if album1Scroll <= 0 {
		t.Fatalf("Album 1 track list not scrollable: maxY=%v", a.albumList.MaxY())
	}
	a.albumList.ScrollTo(0, album1Scroll)
	tt.Frame()

	// 2. From Album 1 -> click Artist ("Hikaru Utada") and scroll down.
	a.openArtistDirect(artistHit, "jp")
	run(func() bool { return s.Search.Artist.ID == artistHit.ID && s.Search.Artist.Status == store.SearchReady })
	tt.Frame()

	if bc := a.artistBackCopy(); bc.text != "First Love" {
		t.Fatalf("artist Back button dropped source album: got %q, want %q", bc.text, "First Love")
	}
	artistScrollSt := a.scrollState("home-artist")
	artistScroll := min(float32(220), artistScrollSt.MaxY())
	if artistScroll <= 0 {
		t.Fatalf("artist view not scrollable: maxY=%v", artistScrollSt.MaxY())
	}
	artistScrollSt.ScrollTo(0, artistScroll)
	tt.Frame()

	// 3. From Artist -> open Album 2 ("BAD MODE").
	a.OpenAlbum(album2)
	run(func() bool { return s.Search.Album.ID == album2.ID && s.Search.Album.Status == store.SearchReady })
	tt.Frame()
	if a.backLabel() != "Hikaru Utada" {
		t.Fatalf("Album 2 backLabel = %q, want Hikaru Utada", a.backLabel())
	}

	// 4. Round-trip through Queue and back to Home mid-drill-down: Album 2 and
	// the full multi-level stack must survive intact.
	a.Go(ScreenQueue)
	tt.Frame()
	a.Go(ScreenHome)
	tt.Frame()
	if a.Screen != ScreenAlbum || s.Search.Album.ID != album2.ID {
		t.Fatalf("Queue round-trip lost Album 2: screen=%v album=%q", a.Screen, s.Search.Album.ID)
	}

	// 5. Back from Album 2 -> returns to Artist at saved scroll with Back still naming "First Love".
	a.Back()
	tt.Frame()
	tt.Frame()
	if a.Screen != ScreenHome || s.Search.Artist.ID != artistHit.ID {
		t.Fatalf("Back from Album 2 did not restore Artist: screen=%v artist=%q", a.Screen, s.Search.Artist.ID)
	}
	if bc := a.artistBackCopy(); bc.text != "First Love" {
		t.Fatalf("restored Artist Back label = %q, want First Love", bc.text)
	}
	if got := a.scrollState("home-artist").Y(); got < artistScroll-10 {
		t.Fatalf("restored Artist scroll = %v, want ~%v", got, artistScroll)
	}

	// 6. Back from Artist -> restores source Album 1 ("First Love") at its saved scroll offset!
	a.closeArtist(false)
	tt.Frame()
	tt.Frame()
	if a.Screen != ScreenAlbum || s.Search.Album.ID != album1.ID {
		t.Fatalf("Back from Artist did not restore Album 1: screen=%v album=%q", a.Screen, s.Search.Album.ID)
	}
	if a.backLabel() != "Results" {
		t.Fatalf("restored Album 1 backLabel = %q, want Results", a.backLabel())
	}
	if got := a.albumList.Y(); got < album1Scroll-10 {
		t.Fatalf("restored Album 1 scroll = %v, want ~%v", got, album1Scroll)
	}

	// 7. Back from Album 1 -> returns to Home search results.
	a.Back()
	tt.Frame()
	if a.Screen != ScreenHome || s.Search.Artist.ID != "" || s.Search.Term != "utada" {
		t.Fatalf("Back from Album 1 did not return to search results: screen=%v artist=%q term=%q", a.Screen, s.Search.Artist.ID, s.Search.Term)
	}
}
