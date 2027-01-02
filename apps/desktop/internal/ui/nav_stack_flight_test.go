package ui

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/themes"
)

func assertCloseFlightPairsFromFirstMove(t *testing.T, tt *ui.Tester, a *App, wantScreen Screen, wantGrow bool) {
	t.Helper()
	f := &a.fly
	sawMoving := false
	for range 120 {
		tt.Advance(16 * time.Millisecond)
		if !f.moving {
			break
		}
		if f.q < 1 {
			if !sawMoving {
				sawMoving = true
				if !f.out {
					t.Fatalf("first moving close frame has out=false (q=%.4f)", f.q)
				}
				if f.grow != wantGrow {
					t.Fatalf("first moving close frame grow=%v, want %v (from=%q)", f.grow, wantGrow, f.from)
				}
				if f.paired[partCover] != flies || !f.src[partCover].Ok {
					t.Fatalf("first moving close frame dropped hero cover flight: from=%q q=%.4f paired=%v srcOk=%v",
						f.from, f.q, f.paired[partCover], f.src[partCover].Ok)
				}
			}
		}
	}
	if !sawMoving {
		t.Fatalf("close flight never moved (screen=%v q=%.4f from=%q)", a.Screen, f.q, f.from)
	}
	if a.Screen != wantScreen || f.moving || f.q != 0 || hiddenFlightCount(f) != 0 {
		t.Fatalf("close flight failed to settle: screen=%v (want %v) moving=%v q=%.4f hidden=%d",
			a.Screen, wantScreen, f.moving, f.q, hiddenFlightCount(f))
	}
}

func TestAlbumReturnFlightPreservedAfterArtistDrillIn(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	for _, tc := range []struct {
		name     string
		themeID  string
		wantGrow bool
	}{
		{name: "wallpaper_direct", themeID: "album-glass", wantGrow: false},
		{name: "classic_grow", themeID: "", wantGrow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			albumHit := client.SearchHit{
				Type:       "album",
				ID:         "1707001460",
				Name:       "Yuusha",
				ArtistName: "YOASOBI",
				ArtistID:   "1490256993",
				URL:        "https://music.apple.com/cn/album/yuusha/1707001460",
			}
			artistHit := client.SearchHit{
				Type: "artist",
				ID:   "1490256993",
				Name: "YOASOBI",
				URL:  "https://music.apple.com/cn/artist/yoasobi/1490256993",
			}
			libItem := domain.AppleLibraryItem{
				Kind:       "albums",
				ID:         "l.1707001460",
				CatalogID:  albumHit.ID,
				URL:        albumHit.URL,
				Name:       albumHit.Name,
				ArtistName: albumHit.ArtistName,
				TrackCount: 1,
			}

			activeTheme := tc.themeID
			if activeTheme == "" {
				activeTheme = "default"
			}
			a, run := demoOver(t, map[string]http.HandlerFunc{
				"GET /api/v1/themes": func(w http.ResponseWriter, _ *http.Request) {
					testkit.Reply(w, http.StatusOK, themes.Snapshot{
						Active: themes.Selection{ThemeID: activeTheme},
					})
				},
				"GET /api/v1/apple-library/albums": appleAlbums([]domain.AppleLibraryItem{libItem}),
				"GET /api/v1/albums/1707001460": func(w http.ResponseWriter, r *http.Request) {
					testkit.Reply(w, http.StatusOK, client.Album{
						ID:         albumHit.ID,
						Title:      albumHit.Name,
						ArtistName: albumHit.ArtistName,
						ArtistID:   albumHit.ArtistID,
						Storefront: "cn",
						TrackCount: 1,
						DiscCount:  1,
						Tracks:     makeNamedTracks("yuusha", 1),
					})
				},
				"GET /api/v1/artists/1490256993/albums": func(w http.ResponseWriter, r *http.Request) {
					testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
						Storefront:   "cn",
						Include:      domain.ArtistIncludeAll,
						PrimaryTotal: 1,
						Artist:       artistHit,
						Sections:     []client.ArtistSection{{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1}},
						Albums:       client.HitGroup{Items: []client.SearchHit{albumHit}},
					})
				},
			})
			a.Art = nil
			a.PageMotion = true
			a.FlatBackdrop = true
			s := a.Store
			run(func() bool { return s.Loaded && s.Themes.Loaded })

			a.Go(ScreenLibrary)
			tt := ui.NewTester(a.View, 1280, 800)
			defer tt.Close()
			run(func() bool {
				tt.Frame()
				return s.Library.AppleStatus == store.SearchReady && len(s.Library.Apple.Items) == 1
			})
			tt.Frame()
			tt.Frame()

			// 1. Open album from Library with hero flight.
			wantFrom := a.appleFrom("albums", libItem)
			a.openingFrom(wantFrom)
			a.openAppleAlbum(libItem)
			run(func() bool {
				tt.Frame()
				return s.Search.Album.ID == albumHit.ID && s.Search.Album.Status == store.SearchReady
			})
			if !stepFlightToRest(tt, func() bool { return a.fly.moving }, func() float32 { return a.fly.q }) || a.fly.q != 1 {
				t.Fatalf("open flight did not settle: moving=%v q=%.4f", a.fly.moving, a.fly.q)
			}

			// 2. Drill into Artist from Album.
			a.openArtistDirect(artistHit, "cn")
			run(func() bool {
				tt.Frame()
				return s.Search.Artist.ID == artistHit.ID && s.Search.Artist.Status == store.SearchReady
			})
			tt.Frame()
			if a.Screen != ScreenHome || s.Search.Artist.ID != artistHit.ID {
				t.Fatalf("expected Artist screen, got screen=%v artist=%q", a.Screen, s.Search.Artist.ID)
			}

			// 3. Back from Artist -> restores Album and its Library hero flight origin.
			a.closeArtist(false)
			tt.Frame()
			tt.Frame()
			if a.Screen != ScreenAlbum || s.Search.Album.ID != albumHit.ID {
				t.Fatalf("closeArtist did not restore Album: screen=%v album=%q stack=%d", a.Screen, s.Search.Album.ID, len(a.navStack))
			}
			if a.fly.from != wantFrom || a.fly.under != ScreenLibrary || a.fly.grow != tc.wantGrow {
				t.Fatalf("restored Album lost flight origin: from=%q (want %q) under=%v grow=%v (want %v)",
					a.fly.from, wantFrom, a.fly.under, a.fly.grow, tc.wantGrow)
			}

			// 4. Back from Album -> must fly cover cleanly back to Library from frame 0.
			a.Back()
			assertCloseFlightPairsFromFirstMove(t, tt, a, ScreenLibrary, tc.wantGrow)
			assertZeroDiagnostics(t, tt, tc.name)
		})
	}
}

func TestAlbumReturnFlightPreservedAfterHomeTabKeepalive(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a := flightTestApp(t, ScreenHome, "")
	a.Store.Themes.Active.ThemeID = "album-glass"
	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	h := a.Store.Search.Result.Albums.Items[0]
	wantFrom := a.hitFrom(h)
	a.openingFrom(wantFrom)
	a.OpenAlbum(h)
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = client.Album{
		ID: h.ID, Title: h.Name, ArtistName: h.ArtistName, TrackCount: 1, DiscCount: 1,
		Tracks: makeNamedTracks("home", 1),
	}
	a.Sync()
	if !stepFlightToRest(tt, func() bool { return a.fly.moving }, func() float32 { return a.fly.q }) {
		t.Fatal("open flight did not settle")
	}

	// Switch away to Queue and back to Home (restoring savedHomeView).
	a.Go(ScreenQueue)
	tt.Frame()
	a.Go(ScreenHome)
	tt.Frame()
	tt.Frame()
	if a.Screen != ScreenAlbum || a.fly.from != wantFrom {
		t.Fatalf("kept-alive Home album lost flight origin: screen=%v from=%q (want %q)", a.Screen, a.fly.from, wantFrom)
	}

	a.Back()
	assertCloseFlightPairsFromFirstMove(t, tt, a, ScreenHome, false)
	assertZeroDiagnostics(t, tt, "home-tab-keepalive")
}

func TestQueueHeroReturnFlightPreservedAfterArtistDrillIn(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	artistHit := client.SearchHit{
		Type: "artist",
		ID:   "art-q-hero",
		Name: "YOASOBI",
		URL:  "https://music.apple.com/jp/artist/yoasobi/art-q-hero",
	}
	a := flightTestApp(t, ScreenQueue, "")
	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	tt.Frame()

	wantFrom := "hero:j-hero-q0"
	a.openingFrom(wantFrom)
	a.OpenJob("j-hero-q0")
	a.Store.Search.Album.Status = store.SearchReady
	a.Store.Search.Album.Album = client.Album{
		ID: "alb-hero-q0", Title: "Hero Album", ArtistName: "YOASOBI", ArtistID: artistHit.ID,
		Storefront: "jp", TrackCount: 1, DiscCount: 1,
		Tracks: makeNamedTracks("qh", 1),
	}
	a.Sync()
	if !stepFlightToRest(tt, func() bool { return a.fly.moving }, func() float32 { return a.fly.q }) {
		t.Fatal("queue hero open flight did not settle")
	}

	a.openArtistDirect(artistHit, "jp")
	tt.Frame()
	a.closeArtist(false)
	tt.Frame()
	tt.Frame()
	if a.Screen != ScreenAlbum || a.fly.from != wantFrom || a.fly.under != ScreenQueue {
		t.Fatalf("restored Queue album lost hero origin: screen=%v from=%q under=%v", a.Screen, a.fly.from, a.fly.under)
	}

	a.Back()
	assertCloseFlightPairsFromFirstMove(t, tt, a, ScreenQueue, false)
	assertZeroDiagnostics(t, tt, "queue-hero-after-artist")
}

func TestReplayReturnFlightsPreservedAcrossNestedArtist(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	t.Run("replay_album_artist_back_back", func(t *testing.T) {
		a, tt, button := replayMediaFixture(t, "album")
		tt.ClickAt(button.Center())
		tt.Advance(time.Second)
		if !strings.HasPrefix(a.fly.from, "replay:") {
			t.Fatalf("expected replay flight origin, got %q", a.fly.from)
		}
		wantFrom := a.fly.from

		a.openArtistDirect(client.SearchHit{Type: "artist", ID: "art-nested", Name: "Nested Artist"}, "jp")
		tt.Frame()
		a.closeArtist(false)
		tt.Frame()
		tt.Frame()

		if a.Screen != ScreenAlbum || a.fly.from != wantFrom || a.fly.sourceMask == nil {
			t.Fatalf("restored Replay album lost flight origin/mask: screen=%v from=%q mask=%v",
				a.Screen, a.fly.from, a.fly.sourceMask != nil)
		}

		a.Back()
		assertCloseFlightPairsFromFirstMove(t, tt, a, ScreenLibrary, true)
		if !a.libraryReplayActive() {
			t.Fatal("expected Replay tab active after return")
		}
	})

	t.Run("replay_artist_album_artist2_back_back_back", func(t *testing.T) {
		a, tt, button := replayMediaFixture(t, "artist")
		tt.ClickAt(button.Center())
		tt.Advance(time.Second)
		if !a.artistFly.fromReplay() {
			t.Fatalf("expected Replay artist origin, got %q", a.artistFly.from)
		}

		a.OpenAlbum(client.SearchHit{Type: "album", ID: "98765", Name: "Record"})
		tt.Advance(time.Second)
		a.openArtistDirect(client.SearchHit{Type: "artist", ID: "art-second", Name: "Second Artist"}, "jp")
		tt.Frame()

		// Back: Artist2 -> Album -> Artist1 -> Replay.
		a.closeArtist(false)
		tt.Frame()
		a.Back()
		tt.Advance(time.Second)
		if a.Screen != ScreenHome || a.Store.Search.Artist.ID != "12345" || !a.artistFly.fromReplay() {
			t.Fatalf("restored Replay Artist1 lost avatar origin: screen=%v artist=%q from=%q",
				a.Screen, a.Store.Search.Artist.ID, a.artistFly.from)
		}

		tt.Key(0, ui.KeyEscape)
		tt.Advance(110 * time.Millisecond)
		if !a.artistFly.active() || !a.artistFly.out {
			t.Fatalf("missing avatar flight back to Replay: active=%v out=%v q=%.3f from=%q",
				a.artistFly.active(), a.artistFly.out, a.artistFly.q, a.artistFly.from)
		}
		tt.Advance(time.Second)
		if !a.libraryReplayActive() || a.Store.Search.Artist.ID != "" {
			t.Fatalf("did not settle back on Replay: replay=%v artist=%q", a.libraryReplayActive(), a.Store.Search.Artist.ID)
		}
	})
}
