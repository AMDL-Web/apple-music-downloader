package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// TestTransientSingleFrameLifecyclesWithMotionEnabled drives App.View with
// production motion and backdrop rendering enabled (FlatBackdrop=false,
// PageMotion=true, ReduceMotion=false) across rapid 16ms frame-by-frame state
// perturbations: single-frame failing runs, mid-flight SearchReady + immediate
// Back, rapid Library tab switches, and fast item stage progressions.
func TestTransientSingleFrameLifecyclesWithMotionEnabled(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	const frameStep = 16 * time.Millisecond

	t.Run("now_card_ends_on_opening_frame", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.FlatBackdrop = false
		a.PageMotion = true
		a.Screen = ScreenHome
		tt := ui.NewTester(a.View, 1280, 800)
		tt.Frame()

		// Frame 1: job starts running -> nowSlot begins animating open.
		running := domain.Job{ID: "j-flash", Type: "album", Status: domain.JobRunning, Title: "Instant Fail", TotalItems: 1}
		a.Store.ApplySnapshot(client.DownloadList{
			StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
			Downloads:    []domain.Job{running},
		})
		tt.Frame()

		// Frame 2 (16ms later): job fails immediately while nowSlot anim is mid-open.
		failed := running
		failed.Status = domain.JobFailed
		failed.Error = "path_taken"
		a.Store.ApplySnapshot(client.DownloadList{
			StatusCounts: domain.JobStatusCounts{Failed: 1, Total: 1},
			Downloads:    []domain.Job{failed},
		})
		for range 12 {
			tt.Advance(frameStep)
			tt.Frame()
		}
		tt.Advance(500 * time.Millisecond)
		tt.Frame()
		if a.Store.Now() != nil {
			t.Fatalf("Store.Now() = %+v, want nil after failure", a.Store.Now())
		}
		if a.nowShown != nil {
			t.Fatalf("nowShown = %+v after close animation settled, want nil", a.nowShown)
		}
	})

	t.Run("album_midflight_search_ready_and_immediate_back", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.FlatBackdrop = false
		a.PageMotion = true
		a.Screen = ScreenLibrary
		s := a.Store
		s.Server.Accounts = []client.Account{{ID: "a1", Region: "us", Default: true, Enabled: true, AppleLibrary: true}}
		s.Library.AppleStatus = store.SearchReady
		s.Library.AppleKind = "albums"
		it := domain.AppleLibraryItem{
			Kind: "albums", ID: "l.9001", CatalogID: "9001",
			URL: "https://music.apple.com/us/album/transient/9001", Name: "Transient Album", ArtistName: "Artist", TrackCount: 2,
		}
		s.Library.Apple = client.AppleLibraryPage{Items: []domain.AppleLibraryItem{it}}

		tt := ui.NewTester(a.View, 1280, 800)
		tt.Frame()

		// Frame 1: start opening flight in SearchLoading state.
		a.openingFrom(a.appleFrom("albums", it))
		a.openAppleAlbum(it)
		s.Search.Album.Status = store.SearchLoading
		tt.Frame()

		// Frame 2 (+16ms): SearchReady lands mid-flight with a bright palette and tracks.
		tt.Advance(frameStep)
		s.Search.Album.Status = store.SearchReady
		s.Search.Album.Album = client.Album{
			ID: "9001", Title: "Transient Album", ArtistName: "Artist",
			ArtworkBgColor: "f8f8f8", ArtworkTextColor1: "111111",
			Tracks: []client.AlbumTrack{
				{ID: "t1", DiscNumber: 1, TrackNumber: 1, Name: "Track One", DurationMS: 180_000},
				{ID: "t2", DiscNumber: 1, TrackNumber: 2, Name: "Track Two", DurationMS: 190_000},
			},
		}
		a.Sync()
		tt.Frame()

		// Frame 3 (+16ms): user immediately hits Escape mid-fade/mid-flight.
		tt.Advance(frameStep)
		tt.Key(0, ui.KeyEscape)
		tt.Frame()
		for range 8 {
			tt.Advance(40 * time.Millisecond)
			tt.Frame()
		}
		if a.Screen != ScreenLibrary {
			t.Fatalf("after mid-flight Escape: screen = %v, want ScreenLibrary", a.Screen)
		}
	})

	t.Run("library_rapid_tab_switches_and_stage_progressions", func(t *testing.T) {
		a, _ := newTestApp(remoteSettings())
		a.FlatBackdrop = false
		a.PageMotion = true
		a.Screen = ScreenLibrary
		a.Store.Library.AppleStatus = store.SearchReady
		a.Store.Library.AppleKind = "albums"
		tt := ui.NewTester(a.View, 1280, 800)
		tt.Frame()

		// Rapid consecutive 16ms tab switches across Library kinds.
		for _, kind := range []string{"songs", "playlists", "albums", "songs", "albums"} {
			a.Store.Library.AppleKind = kind
			a.Sync()
			tt.Advance(frameStep)
			tt.Frame()
		}
		tt.Advance(250 * time.Millisecond)
		tt.Frame()
		if a.Store.Library.AppleKind != "albums" {
			t.Fatalf("final library kind = %q, want albums", a.Store.Library.AppleKind)
		}

		// Rapid consecutive 16ms item stage transitions on an open running album page.
		job := domain.Job{ID: "j-stages", Type: "album", Status: domain.JobRunning, Title: "Stages", TotalItems: 2}
		a.Store.ApplySnapshot(client.DownloadList{
			StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
			Downloads:    []domain.Job{job},
		})
		a.OpenJob(job.ID)
		for _, st := range []domain.ItemStatus{domain.ItemQueued, domain.ItemDownloading, domain.ItemDecrypting, domain.ItemCompleted} {
			a.Store.Job(job.ID).Items = []domain.JobItem{
				{ID: "i1", Index: 1, Title: "One", Status: st, Codec: "alac", BitDepth: 24, SampleRate: 96000},
				{ID: "i2", Index: 2, Title: "Two", Status: domain.ItemQueued},
			}
			a.Sync()
			tt.Advance(frameStep)
			tt.Frame()
		}
		if !tt.HasText("Stages") {
			t.Fatalf("running album page lost title after rapid stage transitions: %q", tt.Texts())
		}
	})
}
