package ui

import (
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
				for _, txt := range []string{"2010", "Anime"} {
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
