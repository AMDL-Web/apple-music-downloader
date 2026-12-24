package ui

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// transitionGateCoveredPrefixes lists every flight-source prefix covered by
// TestTransitionGateAlbumOpenMidFlightMatrix. tools/repocheck/desktop_test.go
// AST-checks that every openingFrom / flySource prefix in production desktop
// UI code is present in this list so new album-page entry points cannot bypass
// the mid-flight transition pixel gate.
var transitionGateCoveredPrefixes = []string{
	"hero:",
	"hit:",
	"lib:",
	"now:",
	"row:",
	"song:",
	"wall:",
}

// TestTransitionGateAlbumOpenMidFlightMatrix enforces the desktop album-page
// transition contract across every production flight source prefix (both
// growing surfaces and Queue-hero morphs) when SearchReady arrives mid-flight
// (~220-240ms, f.moving == true):
//   - late-arriving backdrop palettes ease smoothly without snapping on frame 1
//     or jumping across the flight-to-rest boundary;
//   - newly resolved hero stats, quality/explicit tags, and tracklist rows fade
//     in instead of snapping at full opacity on frame 1;
//   - pressing Back mid-fade or at rest settles cleanly with zero exit ghosts.
func TestTransitionGateAlbumOpenMidFlightMatrix(t *testing.T) {
	t.Parallel()
	type gateCase struct {
		prefix        string
		wantGrow      bool
		checkBackdrop bool
		checkStats    bool
		newTag        string
		trackText     string
		open          func(a *App, tt *ui.Tester) Screen
		resolve       func(a *App)
	}

	albumTracks := []client.AlbumTrack{
		{ID: "t-1", DiscNumber: 1, TrackNumber: 1, Name: "Star way to heaven", DurationMS: 255_000},
		{ID: "t-2", DiscNumber: 1, TrackNumber: 2, Name: "Secret of sensation", DurationMS: 209_000},
	}
	resolvedAlbum := func(id, title, artist string) client.Album {
		return client.Album{
			ID:                id,
			Title:             title,
			ArtistName:        artist,
			ArtworkBgColor:    "c85a98",
			ArtworkTextColor1: "1a0d16",
			ArtworkTextColor2: "3d1e32",
			ArtworkTextColor3: "6a2d52",
			ArtworkTextColor4: "8a3c6a",
			ReleaseDate:       "2010-02-24",
			Genre:             "Anime",
			AudioTraits:       []string{"lossless"},
			ContentRating:     "explicit",
			TrackCount:        len(albumTracks),
			DiscCount:         1,
			Tracks:            albumTracks,
		}
	}

	cases := []gateCase{
		{
			prefix:        "hit:",
			wantGrow:      true,
			checkBackdrop: true,
			checkStats:    true,
			newTag:        "Lossless",
			trackText:     "Star way to heaven",
			open: func(a *App, tt *ui.Tester) Screen {
				s := a.Store
				a.Screen = ScreenLibrary
				s.Server.Accounts = []client.Account{{ID: "a1", Region: "cn", Default: true, Enabled: true, AppleLibrary: true}}
				s.Library.AppleStatus = store.SearchReady
				s.Library.AppleKind = "albums"
				it := domain.AppleLibraryItem{
					Kind: "albums", ID: "l.1880587441", CatalogID: "1880587441",
					URL:  "https://music.apple.com/jp/album/enoz/1880587441",
					Name: "Imaginary ENOZ - EP", ArtistName: "Suzumiya Haruhi", TrackCount: 2,
				}
				s.Library.Apple = client.AppleLibraryPage{Items: []domain.AppleLibraryItem{it}}
				tt.Frame()
				a.openingFrom(a.appleFrom("albums", it))
				a.openAppleAlbum(it)
				s.Search.Album.Status = store.SearchLoading
				return ScreenLibrary
			},
			resolve: func(a *App) {
				a.Store.Search.Album.Status = store.SearchReady
				a.Store.Search.Album.Album = resolvedAlbum("1880587441", "Imaginary ENOZ - EP", "Suzumiya Haruhi")
			},
		},
		{
			prefix:        "lib:",
			wantGrow:      true,
			checkBackdrop: true,
			checkStats:    false,
			newTag:        "Lossless",
			trackText:     "Star way to heaven",
			open: func(a *App, tt *ui.Tester) Screen {
				s := a.Store
				a.Screen = ScreenLibrary
				s.Server.Accounts = []client.Account{{ID: "a1", Region: "cn", Default: true, Enabled: true, AppleLibrary: true}}
				s.Library.AppleStatus = store.SearchReady
				s.Library.AppleKind = "playlists"
				it := domain.AppleLibraryItem{
					Kind: "playlists", ID: "p.local1",
					Name: "Late Night Mix", ArtistName: "lyjw", TrackCount: 2,
				}
				s.Library.Apple = client.AppleLibraryPage{Items: []domain.AppleLibraryItem{it}}
				tt.Frame()
				a.openingFrom(a.appleFrom("playlists", it))
				a.openApplePlaylist(it)
				s.Search.Album.Status = store.SearchLoading
				return ScreenLibrary
			},
			resolve: func(a *App) {
				a.Store.Search.Album.Status = store.SearchReady
				a.Store.Search.Album.Album = resolvedAlbum("p.local1", "Late Night Mix", "lyjw")
			},
		},
		{
			prefix:        "song:",
			wantGrow:      true,
			checkBackdrop: true,
			checkStats:    true,
			newTag:        "Lossless",
			trackText:     "Star way to heaven",
			open: func(a *App, tt *ui.Tester) Screen {
				a.Screen = ScreenHome
				tt.Frame()
				h := client.SearchHit{
					Type: "album", ID: "1880587442", Name: "Song Album", ArtistName: "Band",
					URL: "https://music.apple.com/jp/album/song-album/1880587442",
				}
				a.openingFrom("song:" + store.HitKey(h))
				a.OpenAlbum(h)
				a.Store.Search.Album.Status = store.SearchLoading
				return ScreenHome
			},
			resolve: func(a *App) {
				a.Store.Search.Album.Status = store.SearchReady
				a.Store.Search.Album.Album = resolvedAlbum("1880587442", "Song Album", "Band")
			},
		},
		{
			prefix:        "row:",
			wantGrow:      true,
			checkBackdrop: true,
			checkStats:    false,
			newTag:        "Lossless",
			trackText:     "Star way to heaven",
			open: func(a *App, tt *ui.Tester) Screen {
				s := a.Store
				a.Screen = ScreenQueue
				j := domain.Job{
					ID: "j-row", Type: "album", Status: domain.JobQueued,
					Input:        "https://music.apple.com/jp/album/row-album/1880587443",
					ResourceKind: domain.ResourceAlbum, ResourceID: "1880587443",
					Title: "Row Album", ArtistName: "Band", Storefront: "jp",
				}
				s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{j}})
				tt.Frame()
				a.openingFrom("row:" + j.ID)
				a.OpenJob(j.ID)
				s.Search.Album.Status = store.SearchLoading
				return ScreenQueue
			},
			resolve: func(a *App) {
				a.Store.Search.Album.Status = store.SearchReady
				a.Store.Search.Album.Album = resolvedAlbum("1880587443", "Row Album", "Band")
			},
		},
		{
			prefix:        "wall:",
			wantGrow:      true,
			checkBackdrop: true,
			checkStats:    false,
			newTag:        "Lossless",
			trackText:     "Star way to heaven",
			open: func(a *App, tt *ui.Tester) Screen {
				s := a.Store
				a.Screen = ScreenQueue
				j := domain.Job{
					ID: "j-wall", Type: "album", Status: domain.JobCompleted,
					Input:        "https://music.apple.com/jp/album/wall-album/1880587444",
					ResourceKind: domain.ResourceAlbum, ResourceID: "1880587444",
					Title: "Wall Album", ArtistName: "Band", Storefront: "jp",
				}
				s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{j}})
				tt.Frame()
				a.openingFrom("wall:" + j.ID)
				a.OpenJob(j.ID)
				s.Search.Album.Status = store.SearchLoading
				return ScreenQueue
			},
			resolve: func(a *App) {
				a.Store.Search.Album.Status = store.SearchReady
				a.Store.Search.Album.Album = resolvedAlbum("1880587444", "Wall Album", "Band")
			},
		},
		{
			prefix:        "now:",
			wantGrow:      true,
			checkBackdrop: true,
			checkStats:    false,
			newTag:        "Lossless",
			trackText:     "Star way to heaven",
			open: func(a *App, tt *ui.Tester) Screen {
				s := a.Store
				a.Screen = ScreenLibrary
				s.Server.Accounts = []client.Account{{ID: "a1", Region: "jp", Default: true, Enabled: true, AppleLibrary: true}}
				j := domain.Job{
					ID: "j-now", Type: "album", Status: domain.JobRunning,
					Input:        "https://music.apple.com/jp/album/now-album/1880587445",
					ResourceKind: domain.ResourceAlbum, ResourceID: "1880587445",
					Title: "Now Album", ArtistName: "Band", Storefront: "jp",
				}
				s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{j}})
				tt.Frame()
				a.openingFrom("now:" + j.ID)
				a.OpenJob(j.ID)
				s.Search.Album.Status = store.SearchLoading
				return ScreenLibrary
			},
			resolve: func(a *App) {
				a.Store.Search.Album.Status = store.SearchReady
				a.Store.Search.Album.Album = resolvedAlbum("1880587445", "Now Album", "Band")
			},
		},
		{
			prefix:        "hero:",
			wantGrow:      false,
			checkBackdrop: true,
			checkStats:    false,
			newTag:        "Lossless",
			trackText:     "Star way to heaven",
			open: func(a *App, tt *ui.Tester) Screen {
				s := a.Store
				a.Screen = ScreenQueue
				j := domain.Job{
					ID: "j-hero", Type: "album", Status: domain.JobRunning,
					Input:        "https://music.apple.com/jp/album/hero-album/1880587446",
					ResourceKind: domain.ResourceAlbum, ResourceID: "1880587446",
					Title: "Hero Album", ArtistName: "Band", Storefront: "jp",
				}
				s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{j}})
				tt.Frame()
				a.openingFrom(heroFrom(s.Job(j.ID)))
				a.OpenJob(j.ID)
				s.Search.Album.Status = store.SearchLoading
				return ScreenQueue
			},
			resolve: func(a *App) {
				a.Store.Search.Album.Status = store.SearchReady
				a.Store.Search.Album.Album = resolvedAlbum("1880587446", "Hero Album", "Band")
			},
		},
	}

	// Keep transitionGateCoveredPrefixes in exact 1:1 lockstep with the matrix.
	seen := make(map[string]bool, len(cases))
	for _, tc := range cases {
		seen[tc.prefix] = true
	}
	for _, p := range transitionGateCoveredPrefixes {
		if !seen[p] {
			t.Fatalf("transitionGateCoveredPrefixes lists %q but no gateCase tests it", p)
		}
	}

	for _, tc := range cases {
		t.Run(tc.prefix, func(t *testing.T) {
			t.Parallel()
			ui.TakeTurn(t)
			a, _ := newTestApp(remoteSettings())
			a.Theme = "light"
			a.PageMotion = true
			a.FlatBackdrop = true

			tt := ui.NewTester(a.View, 1280, 800)
			defer tt.Close()
			tt.SetScale(1)
			tt.SetDark(false)

			under := tc.open(a, tt)

			// Advance through the 2 invisible layout frames plus ~240ms into the
			// opening flight so f.moving is still true when SearchReady arrives.
			tt.Frame()
			tt.Frame()
			for range 5 {
				tt.Advance(40 * time.Millisecond)
			}
			a.FlatBackdrop = !tc.checkBackdrop
			tt.Advance(40 * time.Millisecond)

			if key, ok := strings.CutPrefix(a.fly.from, tc.prefix); !ok || key == "" {
				t.Fatalf("flight source %q, want %q with an item ID", a.fly.from, tc.prefix)
			}
			if a.Screen != ScreenAlbum || a.Store.Search.Album.Status != store.SearchLoading || tt.HasText(tc.trackText) {
				t.Fatalf("expected pending detail page before resolution: screen=%v status=%v", a.Screen, a.Store.Search.Album.Status)
			}
			if !a.fly.moving {
				t.Fatalf("expected flight still moving at ~240ms: q=%.4f grow=%v", a.fly.q, a.fly.grow)
			}
			if a.fly.growing() != tc.wantGrow {
				t.Fatalf("growing() = %v, want %v (from=%q)", a.fly.growing(), tc.wantGrow, a.fly.from)
			}
			beforeImg := captureFrameForPixelCheck(t, tt)

			tc.resolve(a)
			a.Sync()

			// Frame 1 on SearchReady arrival.
			tt.Advance(16 * time.Millisecond)
			frame1Img := captureFrameForPixelCheck(t, tt)

			// +96ms mid-fade sample (keep FlatBackdrop=true on intermediate steps).
			a.FlatBackdrop = true
			a.Sync()
			for range 2 {
				tt.Advance(32 * time.Millisecond)
			}
			a.FlatBackdrop = !tc.checkBackdrop
			a.Sync()
			tt.Advance(32 * time.Millisecond)
			midImg := captureFrameForPixelCheck(t, tt)

			// Settle completely.
			a.FlatBackdrop = true
			a.Sync()
			for i := range 12 {
				tt.Advance(100 * time.Millisecond)
				if i >= 5 && !a.fly.moving {
					break
				}
			}
			a.FlatBackdrop = !tc.checkBackdrop
			a.Sync()
			tt.Frame()
			if a.fly.moving || a.Screen != ScreenAlbum || a.Store.Search.Album.Status != store.SearchReady {
				t.Fatalf("album did not settle after resolution: screen=%v moving=%t status=%v", a.Screen, a.fly.moving, a.Store.Search.Album.Status)
			}
			settledImg := captureFrameForPixelCheck(t, tt)
			a.FlatBackdrop = true
			a.Sync()

			regions := map[string]ui.Rect{}
			if r, ok := tt.Find(tc.newTag); !ok {
				t.Fatalf("missing newly resolved tag %q after SearchReady: %q", tc.newTag, tt.Texts())
			} else {
				regions["tag:"+tc.newTag] = r
			}
			if r, ok := tt.Find(tc.trackText); !ok {
				t.Fatalf("missing track %q after SearchReady: %q", tc.trackText, tt.Texts())
			} else {
				regions["tracklist"] = r
			}
			if tc.checkStats {
				for _, txt := range []string{"2010", "Anime", "8", "2"} {
					if r, ok := tt.Find(txt); !ok {
						t.Fatalf("missing stat %q after SearchReady: %q", txt, tt.Texts())
					} else {
						regions["stat:"+txt] = r
					}
				}
			}
			t.Run("pixels", func(t *testing.T) {
				skipHeadlessPixelProbe(t)
				if tc.checkBackdrop {
					bBefore := int(beforeImg.RGBAAt(520, 90).G)
					bFrame1 := int(frame1Img.RGBAAt(520, 90).G)
					bMid := int(midImg.RGBAAt(520, 90).G)
					bSettled := int(settledImg.RGBAAt(520, 90).G)
					total := bBefore - bSettled
					if total < 10 {
						t.Fatalf("backdrop did not visibly tint hero: before=%d settled=%d", bBefore, bSettled)
					}
					if bBefore-bFrame1 > total/3 {
						t.Errorf("backdrop snapped on mid-flight SearchReady frame 1: before=%d frame1=%d settled=%d", bBefore, bFrame1, bSettled)
					}
					if bMid <= bSettled+2 || bMid >= bBefore-2 {
						t.Errorf("backdrop not mid-fade at +96ms: before=%d mid=%d settled=%d", bBefore, bMid, bSettled)
					}
				}

				for name, r := range regions {
					if regionDiffPixels(t, frame1Img, midImg, r) == 0 {
						t.Errorf("%s did not begin fading in by +96ms mid-flight", name)
					}
					if regionDiffPixels(t, midImg, settledImg, r) == 0 {
						t.Errorf("%s snapped immediately instead of continuing to fade after +96ms", name)
					}
				}
				// Background-subtracted foreground ink check on stats so a
				// tinting backdrop cannot mask a stat snapping to full opacity
				// on frame 1 (PR #499 regression).
				if tc.checkStats {
					var f1Ratios []float64
					for _, txt := range []string{"2010", "Anime"} {
						r := regions["stat:"+txt]
						f1Ink := regionForegroundInk(frame1Img, r)
						settledInk := regionForegroundInk(settledImg, r)
						if settledInk <= 0 {
							t.Fatalf("stat:%s settled ink is zero at %+v", txt, r)
						}
						ratio := f1Ink / settledInk
						f1Ratios = append(f1Ratios, ratio)
						if ratio > 0.55 {
							t.Errorf("stat:%s snapped to %.0f%% foreground ink on frame 1 (f1=%.1f settled=%.1f); backdrop tinting must not mask instant snap",
								txt, ratio*100, f1Ink, settledInk)
						}
					}
					if len(f1Ratios) == 2 && math.Abs(f1Ratios[0]-f1Ratios[1]) > 0.30 {
						t.Errorf("mid-flight stats desynced on frame 1: 2010=%.2f vs Anime=%.2f", f1Ratios[0], f1Ratios[1])
					}
				}

			})
			// Round-trip Back must settle cleanly with zero lingering album texts.
			a.Back()
			tt.Frame()
			for range 12 {
				tt.Advance(100 * time.Millisecond)
				if a.Screen == under && !a.fly.moving {
					break
				}
			}
			if a.Screen != under || a.fly.moving {
				t.Fatalf("Back did not settle cleanly: screen=%v (want %v) moving=%v", a.Screen, under, a.fly.moving)
			}
			if tt.HasText(tc.trackText) {
				t.Errorf("lingering album track %q after Back settled: %q", tc.trackText, tt.Texts())
			}
		})
	}
}

// regionForegroundInk measures background-subtracted foreground ink energy in r
// by referencing each frame's own local background sampled 3px above r. That
// strips out backdrop color transitions so an instant-snapping stat cannot
// masquerade as fading when the backdrop behind it eases.
func regionForegroundInk(img *image.RGBA, r ui.Rect) float64 {
	b := img.Bounds()
	x0, y0 := max(int(math.Floor(float64(r.X))), b.Min.X), max(int(math.Floor(float64(r.Y))), b.Min.Y)
	x1, y1 := min(int(math.Ceil(float64(r.X+r.W))), b.Max.X), min(int(math.Ceil(float64(r.Y+r.H))), b.Max.Y)
	if x0 >= x1 || y0 >= y1 {
		return 0
	}
	bgY := max(b.Min.Y, y0-3)
	bg := img.RGBAAt(x0, bgY)
	var sum float64
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := img.RGBAAt(x, y)
			sum += rgbaL1(c, bg)
		}
	}
	return sum / float64((x1-x0)*(y1-y0))
}

func rgbaL1(a, b color.RGBA) float64 {
	d := func(u, v uint8) float64 {
		if u > v {
			return float64(u - v)
		}
		return float64(v - u)
	}
	return (d(a.R, b.R) + d(a.G, b.G) + d(a.B, b.B)) / 3.0
}

func regionMeanAbsDiff(a, b *image.RGBA, r ui.Rect) float64 {
	bnds := a.Bounds().Intersect(b.Bounds())
	x0, y0 := max(int(math.Floor(float64(r.X)))-1, bnds.Min.X), max(int(math.Floor(float64(r.Y)))-1, bnds.Min.Y)
	x1, y1 := min(int(math.Ceil(float64(r.X+r.W)))+1, bnds.Max.X), min(int(math.Ceil(float64(r.Y+r.H)))+1, bnds.Max.Y)
	if x0 >= x1 || y0 >= y1 {
		return 0
	}
	var sum float64
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			sum += rgbaL1(a.RGBAAt(x, y), b.RGBAAt(x, y))
		}
	}
	return sum / float64((x1-x0)*(y1-y0))
}

// TestAlbumFiguresSearchReadyLockstepFade verifies that when an album opened
// from Apple Library resolves SearchReady at rest (after the opening cover
// flight has settled), all four hero figures (RELEASED, GENRE, LENGTH, TRACKS)
// share the exact same restFadeTransition timeline:
//   - RELEASED (whose toggle interactivity flips false -> true on SearchReady
//     when a full YYYY-MM-DD date arrives) must NOT remount and snap at frame 1;
//   - all four columns stay in lockstep across the 90ms fade-out, 55ms delay
//     trough, and 200ms fade-in, both in default YYYY mode and ReleaseDateFull.
func TestAlbumFiguresSearchReadyLockstepFade(t *testing.T) {
	t.Parallel()
	for _, fullDate := range []bool{false, true} {
		name := "year-default"
		if fullDate {
			name = "full-date"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ui.TakeTurn(t)
			a, _ := newTestApp(remoteSettings())
			a.Settings.ReleaseDateFull = fullDate
			a.Theme = "light"
			a.PageMotion = true
			a.FlatBackdrop = true
			a.Screen = ScreenLibrary

			s := a.Store
			s.Server.Accounts = []client.Account{{ID: "a1", Region: "cn", Default: true, Enabled: true, AppleLibrary: true}}
			s.Library.AppleStatus = store.SearchReady
			s.Library.AppleKind = "albums"
			it := domain.AppleLibraryItem{
				Kind: "albums", ID: "l.1880587450", CatalogID: "1880587450",
				URL:  "https://music.apple.com/jp/album/pinky-finger/1880587450",
				Name: "Let's give them the pinky finger", ArtistName: "TOGENASHI TOGEARI", TrackCount: 7,
			}
			s.Library.Apple = client.AppleLibraryPage{Items: []domain.AppleLibraryItem{it}}

			tt := ui.NewTester(a.View, 1280, 800)
			defer tt.Close()
			tt.SetScale(1)
			tt.SetDark(false)
			tt.Frame()

			a.openingFrom(a.appleFrom("albums", it))
			a.openAppleAlbum(it)
			s.Search.Album.Status = store.SearchLoading
			a.Sync()

			// Settle the opening cover flight completely so the screen is at
			// rest with 4 dashes ("—") before SearchReady arrives.
			tt.Frame()
			tt.Frame()
			for range 15 {
				tt.Advance(80 * time.Millisecond)
			}
			if a.fly.moving {
				t.Fatalf("expected opening flight settled at rest before SearchReady")
			}

			labels := []string{"RELEASED", "GENRE", "LENGTH", "TRACKS"}
			slotRects := make([]ui.Rect, len(labels))
			for i, lbl := range labels {
				lr, ok := tt.Find(lbl)
				if !ok {
					t.Fatalf("missing figure label %q before SearchReady: %q", lbl, tt.Texts())
				}
				slotRects[i] = ui.Rect{X: lr.X, Y: lr.Y + lr.H + 2, W: 140, H: 28}
			}
			kickerRect, okKicker := tt.Find("ALBUM")
			if !okKicker {
				t.Fatalf("missing hero kicker ALBUM before SearchReady: %q", tt.Texts())
			}
			beforeImg := captureFrameForPixelCheck(t, tt)

			tracks := make([]client.AlbumTrack, 7)
			for i := range tracks {
				tracks[i] = client.AlbumTrack{
					ID: fmt.Sprintf("t-%d", i+1), DiscNumber: 1, TrackNumber: i + 1,
					Name: fmt.Sprintf("Track %d", i+1), DurationMS: 188_000,
				}
			}
			s.Search.Album.Status = store.SearchReady
			s.Search.Album.Album = client.Album{
				ID: "1880587450", Title: it.Name, ArtistName: it.ArtistName,
				ReleaseDate: "2025-05-10", Genre: "Anime",
				ArtworkBgColor: "f2eeea", ArtworkTextColor1: "161822",
				ArtworkTextColor2: "555b6e", ArtworkTextColor3: "dcd6d0",
				AudioTraits: []string{"lossless"}, TrackCount: len(tracks), DiscCount: 1, Tracks: tracks,
			}
			s.MarkDirty(store.DirtyAlbum)
			a.SyncStore()

			// Frame 1 (~17ms): old "—" barely started fading; new values must not have appeared.
			tt.Frame()
			f1Img := captureFrameForPixelCheck(t, tt)

			// Frame 4 (~67ms): inside the fade-out / 55ms enter-delay trough.
			for range 3 {
				tt.Frame()
			}
			f4Img := captureFrameForPixelCheck(t, tt)

			// Frame 8 (~133ms): mid fade-in; all four new values fade in together.
			for range 4 {
				tt.Frame()
			}
			f8Img := captureFrameForPixelCheck(t, tt)

			// Settle completely.
			for range 10 {
				tt.Advance(80 * time.Millisecond)
			}
			settledImg := captureFrameForPixelCheck(t, tt)

			wantRel := "2025"
			if fullDate {
				wantRel = "2025.05.10"
			}
			if got := valueUnder(t, tt, "RELEASED"); got != wantRel {
				t.Fatalf("settled RELEASED = %q, want %q", got, wantRel)
			}
			if node, ok := tt.AccessNamed(wantRel); !ok || node.Role != ui.RoleButton {
				t.Fatalf("expected interactive RoleButton for %q after SearchReady, got ok=%v node=%+v", wantRel, ok, node)
			}

			t.Run("pixels", func(t *testing.T) {
				skipHeadlessPixelProbe(t)
				// Compute each slot's settled distance from beforeImg, then check
				// remaining distance to settledImg at frames 1, 4, and 8.
				// A slot that snaps at frame 1 drops rem/base immediately to ~0
				// while normal restFadeTransition slots stay in lockstep.
				checkCheckpoint := func(tag string, img *image.RGBA, minRemRatio, maxRemRatio, maxSpread float64) {
					t.Helper()
					ratios := make([]float64, len(labels))
					for i, lbl := range labels {
						r := slotRects[i]
						base := regionMeanAbsDiff(beforeImg, settledImg, r)
						if base < 0.5 {
							t.Fatalf("%s: no visible settled change in slot %+v (base=%.3f)", lbl, r, base)
						}
						rem := regionMeanAbsDiff(img, settledImg, r)
						ratios[i] = rem / base
						if minRemRatio > 0 && ratios[i] < minRemRatio {
							t.Errorf("%s at %s snapped too early: remaining=%.2f (want >= %.2f)", lbl, tag, ratios[i], minRemRatio)
						}
						if maxRemRatio > 0 && ratios[i] > maxRemRatio {
							t.Errorf("%s at %s stalled too late: remaining=%.2f (want <= %.2f)", lbl, tag, ratios[i], maxRemRatio)
						}
					}
					lo, hi := ratios[0], ratios[0]
					for _, v := range ratios[1:] {
						lo = min(lo, v)
						hi = max(hi, v)
					}
					if hi-lo > maxSpread {
						t.Errorf("figures desynced at %s: remaining ratios [RELEASED=%.2f GENRE=%.2f LENGTH=%.2f TRACKS=%.2f] spread=%.2f > %.2f",
							tag, ratios[0], ratios[1], ratios[2], ratios[3], hi-lo, maxSpread)
					}
				}
				checkCheckpoint("frame1(~17ms)", f1Img, 0.70, 0, 0.20)
				checkCheckpoint("frame4(~67ms)", f4Img, 0.50, 0, 0.20)
				checkCheckpoint("frame8(~133ms)", f8Img, 0.10, 0.70, 0.20)

				// Hero kicker ("ALBUM") must not flash accent blue (#3d58e0)
				// before SearchReady delivers the cover palette.
				for _, snap := range []struct {
					name string
					img  *image.RGBA
				}{
					{"before", beforeImg},
					{"frame1", f1Img},
					{"settled", settledImg},
				} {
					bnds := snap.img.Bounds()
					x0, y0 := max(int(kickerRect.X)-1, bnds.Min.X), max(int(kickerRect.Y)-1, bnds.Min.Y)
					x1, y1 := min(int(math.Ceil(float64(kickerRect.X+kickerRect.W)))+1, bnds.Max.X), min(int(math.Ceil(float64(kickerRect.Y+kickerRect.H)))+1, bnds.Max.Y)
					for y := y0; y < y1; y++ {
						for x := x0; x < x1; x++ {
							px := snap.img.RGBAAt(x, y)
							if int(px.B)-int(px.R) > 45 {
								t.Fatalf("hero kicker flashed accent blue on %s at (%d,%d): rgb(%d,%d,%d)", snap.name, x, y, px.R, px.G, px.B)
							}
						}
					}
				}
			})
		})
	}
}
