package ui

import (
	"image"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func flightTestApp(t *testing.T, screen Screen, focus string) *App {
	t.Helper()
	if screen == ScreenQueue {
		a, _ := newTestApp(remoteSettings())
		a.Theme, a.PageMotion, a.FlatBackdrop, a.Screen = "light", true, true, ScreenQueue
		a.Store.Loaded, a.Store.Conn.Phase = true, client.Live
		a.Store.ApplySnapshot(client.DownloadList{
			StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
			Downloads: []domain.Job{{
				ID: "j-hero-q0", Type: "album", Status: domain.JobRunning,
				Title: "Hero Q0 Album", ArtistName: "YOASOBI", TotalItems: 3,
				ArtworkBgColor: "cc1122", ArtworkTextColor1: "ffffff",
			}},
		})
		return a
	}
	a, _ := searchApp(t)
	a.Theme, a.PageMotion, a.FlatBackdrop = "light", true, true
	a.Store.Loaded, a.Store.Conn.Phase = true, client.Live
	a.Store.Search.Focus = focus
	a.Store.Search.Result.Artists = &client.HitGroup{Items: []client.SearchHit{{
		ID: "art-1", Type: "artist", Name: "YOASOBI",
		URL: "https://music.apple.com/us/artist/yoasobi/art-1",
	}}}
	return a
}

func hiddenFlightCount(f *flight) int {
	n := 0
	for _, r := range f.sources {
		if r.hidden {
			n++
		}
	}
	for _, r := range f.badges {
		if r.hidden {
			n++
		}
	}
	return n
}

func stepFlightToRest(tt *ui.Tester, moving func() bool, q func() float32) bool {
	sawMid := false
	for range 60 {
		tt.Advance(16 * time.Millisecond)
		if moving() && q() > 0 && q() < 1 {
			sawMid = true
		}
		if !moving() {
			break
		}
	}
	return sawMid
}

func TestEarlyBackAtQ0CleansFlights(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	for _, tc := range []struct {
		name, focus string
		screen      Screen
		frames      int
		reduce      bool
	}{
		{"hero_f0", "", ScreenQueue, 0, false},
		{"hero_f2", "", ScreenQueue, 2, false},
		{"hero_reduce_f0", "", ScreenQueue, 0, true},
		{"tile_f0", "", ScreenHome, 0, false},
		{"tile_f2", "", ScreenHome, 2, false},
		{"artist_f0", "artists", ScreenHome, 0, false},
		{"artist_f2", "artists", ScreenHome, 2, false},
		{"artist_reduce_f0", "artists", ScreenHome, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := flightTestApp(t, tc.screen, tc.focus)
			tt := ui.NewTester(a.View, 1280, 800)
			defer tt.Close()
			tt.SetScale(1)
			tt.SetDark(false)
			tt.SetReduceMotion(tc.reduce)
			tt.Frame()
			tt.Frame()

			if tc.focus == "artists" {
				art := a.Store.Search.Result.Artists.Items[0]
				artR, ok := tt.Find(art.Name)
				if !ok {
					t.Fatalf("missing artist tile %q", art.Name)
				}
				openArtist := func() {
					a.openArtist(art, artR, 192)
					a.Store.Search.Artist.Status = store.SearchReady
					a.Sync()
				}
				openArtist()
				for range tc.frames {
					tt.Frame()
				}
				a.closeArtist(false)
				for range 6 {
					tt.Frame()
				}
				f := &a.artistFly
				if a.Store.Search.Artist.ID != "" || f.moving || f.q != 0 || f.artistID != "" || f.from != "" || f.leaving.ID != "" || f.ready || f.out || f.srcOK || f.dstOK {
					t.Fatalf("artistFlight leaked: store=%q moving=%v q=%.3f id=%q leaving=%q ready=%v",
						a.Store.Search.Artist.ID, f.moving, f.q, f.artistID, f.leaving.ID, f.ready)
				}
				if tc.frames == 2 {
					openArtist()
					if !stepFlightToRest(tt, func() bool { return f.moving }, func() float32 { return f.q }) || f.q != 1 {
						t.Fatalf("post-abort artist reopen failed: moving=%v q=%.3f", f.moving, f.q)
					}
					a.closeArtist(false)
					if !stepFlightToRest(tt, func() bool { return f.moving }, func() float32 { return f.q }) || f.q != 0 || f.leaving.ID != "" {
						t.Fatalf("post-abort artist close failed: moving=%v q=%.3f leaving=%q", f.moving, f.q, f.leaving.ID)
					}
				}
				assertZeroDiagnostics(t, tt, tc.name)
				return
			}

			var coverRect image.Rectangle
			var baseImg *image.RGBA
			if tc.screen == ScreenQueue && tc.frames == 2 {
				for _, reg := range a.fly.sources {
					if reg.part == partCover && reg.from == "hero:j-hero-q0" && reg.el.Valid() {
						b := reg.el.Bounds()
						coverRect = image.Rect(int(b.X)+20, int(b.Y)+20, int(b.X+b.W)-20, int(b.Y+b.H)-20)
						break
					}
				}
				if coverRect.Empty() {
					t.Fatal("missing hero cover before launching detail")
				}
				baseImg = captureForPixelCheck(t, tt, coverRect)
			}
			open := func() {
				if tc.screen == ScreenQueue {
					a.openingFrom("hero:j-hero-q0")
					a.OpenJob("j-hero-q0")
				} else {
					h := a.Store.Search.Result.Albums.Items[0]
					a.openingFrom(a.hitFrom(h))
					a.OpenAlbum(h)
				}
				a.Sync()
			}
			open()
			for range tc.frames {
				tt.Frame()
			}
			if a.fly.q != 0 {
				t.Fatalf("expected q=0 at f=%d, got %.4f", tc.frames, a.fly.q)
			}
			a.Back()
			for range 6 {
				tt.Frame()
			}
			f := &a.fly
			if a.Screen != tc.screen || len(a.trail) != 0 || a.Store.Detail() != nil || f.closeDetail ||
				hiddenFlightCount(f) != 0 || f.moving || f.q != 0 || f.ready || f.out || f.animStarted || f.grow || f.pick.W != 0 {
				t.Fatalf("early Back leaked: screen=%v detail=%v closeDetail=%v hidden=%d moving=%v q=%.3f ready=%v grow=%v",
					a.Screen, a.Store.Detail() != nil, f.closeDetail, hiddenFlightCount(f), f.moving, f.q, f.ready, f.grow)
			}
			if !coverRect.Empty() {
				t.Run("cover restored", func(t *testing.T) {
					skipHeadlessPixelProbe(t)
					after := testRegion(t, tt, coverRect)
					if mad, _ := regionMAD(t, baseImg, after, coverRect.Min.X, coverRect.Max.X, coverRect.Min.Y, coverRect.Max.Y); mad > 2 {
						t.Errorf("hero cover remained invisible after early Back: MAD=%.2f", mad)
					}
				})
			}
			if tc.frames == 2 || tc.reduce {
				open()
				if tc.reduce {
					tt.Advance(60 * time.Millisecond)
				} else if !stepFlightToRest(tt, func() bool { return f.moving }, func() float32 { return f.q }) || f.q != 1 {
					t.Fatalf("post-abort reopen failed: moving=%v q=%.3f", f.moving, f.q)
				}
				a.Back()
				if !stepFlightToRest(tt, func() bool { return f.moving }, func() float32 { return f.q }) || f.q != 0 || a.Store.Detail() != nil || hiddenFlightCount(f) != 0 {
					t.Fatalf("post-abort close failed: moving=%v q=%.3f detail=%v hidden=%d", f.moving, f.q, a.Store.Detail() != nil, hiddenFlightCount(f))
				}
			}
			assertZeroDiagnostics(t, tt, tc.name)
		})
	}
}

func TestAlbumGrowWidePhoneResizeClearsGrow(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	for _, tc := range []struct {
		name                string
		frames              int
		closeMid, roundtrip bool
	}{
		{"at_rest_roundtrip", 0, false, true},
		{"midflight_f1", 1, false, false},
		{"midflight_f3", 3, false, false},
		{"midclose_to_phone", 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := flightTestApp(t, ScreenHome, "")
			tt := ui.NewTester(a.View, 1280, 800)
			defer tt.Close()
			tt.Frame()

			h := a.Store.Search.Result.Albums.Items[0]
			a.openingFrom(a.hitFrom(h))
			a.OpenAlbum(h)
			a.Store.Search.Album.Status = store.SearchReady
			a.Store.Search.Album.Album = client.Album{
				ID: h.ID, Title: h.Name, ArtistName: h.ArtistName, TrackCount: 1, DiscCount: 1,
				Tracks: []client.AlbumTrack{{ID: "t1", DiscNumber: 1, TrackNumber: 1, Name: "Roundtrip Track", DurationMS: 180000}},
			}
			a.Sync()

			f := &a.fly
			if tc.frames == 0 {
				stepFlightToRest(tt, func() bool { return f.moving }, func() float32 { return f.q })
			} else {
				for range tc.frames {
					tt.Advance(16 * time.Millisecond)
				}
			}
			if tc.closeMid {
				a.Back()
				tt.Advance(48 * time.Millisecond)
			}
			wantTrail, wantKey := slices.Clone(a.trail), a.pageKey
			if tc.roundtrip {
				tt.Resize(760, 800)
				tt.Frame()
				if !f.grow {
					t.Fatal("tablet 760 unexpectedly cleared f.grow")
				}
			}

			tt.Resize(390, 844)
			tt.Frame()
			tt.Frame()
			if tc.closeMid {
				if f.grow || f.moving || f.q != 0 || a.Store.Detail() != nil || hiddenFlightCount(f) != 0 {
					t.Fatalf("mid-close phone resize leaked: grow=%v moving=%v q=%.3f detail=%v hidden=%d",
						f.grow, f.moving, f.q, a.Store.Detail() != nil, hiddenFlightCount(f))
				}
				assertZeroDiagnostics(t, tt, tc.name)
				return
			}
			if f.grow || f.surfEl.Valid() || f.moving || f.q != 1 || !f.ready || !tt.HasText("Roundtrip Track") {
				t.Fatalf("phone resize leaked grow state: grow=%v surf=%v moving=%v q=%.3f ready=%v", f.grow, f.surfEl.Valid(), f.moving, f.q, f.ready)
			}
			before := tt.Stats()
			a.sig.revJobStatus.Set(a.sig.revJobStatus.Peek() + 1)
			tt.Frame()
			if delta := statsDelta(before, tt.Stats()); f.grow || delta.Made != 0 {
				t.Errorf("unrelated revJobStatus on phone flipped grow=%v or remounted +%d nodes", f.grow, delta.Made)
			}
			if tc.roundtrip {
				tt.Resize(1280, 800)
				tt.Frame()
				if a.Screen != ScreenAlbum || a.pageKey != wantKey || !slices.Equal(a.trail, wantTrail) {
					t.Fatalf("wide restore lost album identity: screen=%v key=%q trail=%v", a.Screen, a.pageKey, a.trail)
				}
				a.Back()
				if !stepFlightToRest(tt, func() bool { return f.moving }, func() float32 { return f.q }) || a.Screen != ScreenHome || f.q != 0 || hiddenFlightCount(f) != 0 {
					t.Fatalf("Back after roundtrip failed: screen=%v q=%.3f hidden=%d", a.Screen, f.q, hiddenFlightCount(f))
				}
			}
			assertZeroDiagnostics(t, tt, tc.name)
		})
	}
}
