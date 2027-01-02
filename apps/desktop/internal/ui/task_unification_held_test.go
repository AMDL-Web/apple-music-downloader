package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// Held ATDD tests: running partial album transition (0/12 -> 1/12), unknown
// release_track_count conservative partial display, and album page navigation.
func TestRunningPartialAlbumShowsAlbumCountNotOneOfOne(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	p := 0.5
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
		Downloads: []domain.Job{{
			ID: "j-run-part", Type: "album", Status: domain.JobRunning,
			Title: "Midnights", ArtistName: "Taylor Swift",
			ResourceKind: domain.ResourceAlbum, ResourceID: "alb-mid",
			TotalItems: 1, Progress: &p, CreatedAt: now, StartedAt: &now,
		}},
	})
	a.Store.Job("j-run-part").Items = []domain.JobItem{{
		ID: "it-1", JobID: "j-run-part", Index: 1, AdamID: "s-1", Title: "Lavender Haze",
		Status: domain.ItemDownloading, Progress: domain.ItemProgress{Download: 0.5},
	}}
	a.Store.SeedQueue([]store.Record{{
		Ref:               domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-mid"},
		Name:              "Midnights",
		By:                "Taylor Swift",
		ResolvedAt:        true,
		WantedAll:         false,
		ReleaseTrackCount: 12,
		ActiveJobID:       "j-run-part",
		ActivityAt:        now,
		Rollup:            domain.Rollup{State: domain.RecordNone, TracksDone: 0, TracksWanted: 1},
	}})
	a.Sync()

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	texts := tt.Texts()
	if !tt.HasText("Midnights") {
		t.Errorf("running partial album missing album title Midnights: %q", texts)
	}
	if tt.HasText("Lavender Haze") {
		t.Errorf("running partial album Hero masqueraded as single track title Lavender Haze: %q", texts)
	}
	hasExact := func(want string) bool {
		for _, s := range texts {
			if s == want {
				return true
			}
		}
		return false
	}
	if hasExact("0 of 1") || hasExact("0/1") {
		t.Errorf("running partial album displayed run-only 0/1 instead of whole-album 0/12: %q", texts)
	}
	if !tt.HasText("0/12 · 4%") {
		t.Errorf("running partial album row should display live fallback 0/12 · 4%%: %q", texts)
	}
	if !hasExact("0 of 12") {
		t.Errorf("sidebar Downloading now card should display album coverage 0 of 12: %q", texts)
	}
}

func TestUnknownReleaseCountPartialAlbumDoesNotClaimDone(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		Downloads: []domain.Job{{
			ID: "j-lib-unk", Type: "album", Status: domain.JobCompleted,
			Title: "My Library Album", ArtistName: "Artist",
			ResourceKind: domain.ResourceAlbum, ResourceID: "l.unknown1",
			TotalItems: 1, CompletedItems: 1, CreatedAt: now, StartedAt: &now, FinishedAt: &now,
		}},
	})
	a.Store.SeedQueue([]store.Record{{
		Ref:               domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "l.unknown1"},
		Name:              "My Library Album",
		By:                "Artist",
		ResolvedAt:        true,
		WantedAll:         false,
		ReleaseTrackCount: 0,
		ActivityAt:        now,
		Rollup:            domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
	}})
	a.Sync()

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	texts := tt.Texts()
	if !tt.HasText("My Library Album") {
		t.Fatalf("record row My Library Album not rendered: %q", texts)
	}
	if tt.HasText(locales.QueueStatusDone()) {
		t.Errorf("unresolved release_track_count partial album must not show Done: %q", texts)
	}
	if tt.HasText("1/1") {
		t.Errorf("unresolved release_track_count partial album must not fake 1/1: %q", texts)
	}
}
