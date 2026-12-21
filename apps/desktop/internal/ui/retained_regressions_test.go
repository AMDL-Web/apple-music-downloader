package ui

import (
	"fmt"
	"testing"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func makeAlbumTracks(prefix string, n int, sharedID string, sharedNum, sharedDurMS int) []client.AlbumTrack {
	out := make([]client.AlbumTrack, n)
	for i := range n {
		tr := client.AlbumTrack{
			ID:          fmt.Sprintf("%s-tr-%d", prefix, i),
			DiscNumber:  1,
			TrackNumber: i + 1,
			Name:        fmt.Sprintf("%s Track %d", prefix, i+1),
			ArtistName:  "Artist",
			DurationMS:  200_000,
		}
		if i == 0 && sharedID != "" {
			tr.ID = sharedID
			tr.TrackNumber = sharedNum
			tr.DurationMS = sharedDurMS
		}
		out[i] = tr
	}
	return out
}

// Switching directly between two cached SearchReady albums on ScreenAlbum must
// remount the track pane so shared track IDs show the new album's metadata and
// the track list starts at scroll Y=0 with the new albumListKey.
func TestAlbumSwitchCachedUpdatesTrackMetaAndResetsScroll(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := store.New(nil, nil)
	hitA := client.SearchHit{Type: "album", ID: "alb-A", Name: "Album Alpha", ArtistName: "Artist", TrackCount: 25}
	hitB := client.SearchHit{Type: "album", ID: "alb-B", Name: "Album Beta", ArtistName: "Artist", TrackCount: 25}
	tracksA := makeAlbumTracks("A", 25, "tr-shared", 1, 180_000) // 3:00
	tracksB := makeAlbumTracks("B", 25, "tr-shared", 7, 305_000) // 5:05

	p := &s.Search.Album
	p.ID, p.Hit, p.Status = hitA.ID, hitA, store.SearchReady
	p.Album = client.Album{ID: hitA.ID, Title: hitA.Name, ArtistName: "Artist", DiscCount: 1, Tracks: tracksA}

	a := &App{Store: s, Screen: ScreenAlbum, PageMotion: false, pageKey: "album:" + hitA.ID}
	tt := stillTester(a.View, 1280, 800)
	tt.Frame()

	if !tt.HasText("3:00") {
		t.Fatalf("expected Album A track duration 3:00; texts=%v", tt.Texts())
	}
	if a.albumListKey != "page:album:"+hitA.ID {
		t.Fatalf("albumListKey = %q, want %q", a.albumListKey, "page:album:"+hitA.ID)
	}
	a.albumListState(a.albumListKey).ScrollTo(0, 300)
	tt.Frame()

	if y := a.albumListState(a.albumListKey).Y(); y <= 0 {
		t.Fatal("Album A never scrolled before the switch")
	}
	// Switch directly to cached Album B without leaving ScreenAlbum.
	p.ID, p.Hit, p.Status = hitB.ID, hitB, store.SearchReady
	p.Album = client.Album{ID: hitB.ID, Title: hitB.Name, ArtistName: "Artist", DiscCount: 1, Tracks: tracksB}
	a.pageKey = "album:" + hitB.ID
	a.Sync()
	tt.Frame()

	if a.albumListKey != "page:album:"+hitB.ID {
		t.Fatalf("stale albumListKey after switching cached albums: got %q, want %q", a.albumListKey, "page:album:"+hitB.ID)
	}
	if !tt.HasText("5:05") {
		t.Fatalf("stale mount-time track duration: expected Album B's 5:05; has 3:00=%v", tt.HasText("3:00"))
	}
	if y := a.albumListState(a.albumListKey).Y(); y != 0 {
		t.Fatalf("switched cached album inherited previous scroll offset Y=%v, want 0", y)
	}
}

// Queue jobRow, recordRow, and failedAdds region tags must react to
// DirtyServer|DirtySearch when multi-region accounts arrive after Queue mounts.
func TestQueueRegionPillsUpdateWhenAccountsLoadViaSyncStore(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen, a.Tab, a.PageMotion = ScreenQueue, int(store.TabAll), false
	s := a.Store
	s.Server.Accounts = []client.Account{
		{ID: "acc-us", Region: "us", Enabled: true, State: client.AccountActive, Default: true},
	}
	s.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		Downloads: []domain.Job{
			{
				ID:         "job-station-jp",
				Type:       "station",
				Title:      "Tokyo Radio",
				ArtistName: "Apple Music",
				Storefront: "jp",
				Status:     domain.JobCompleted,
				TotalItems: 1,
			},
		},
	})
	s.SeedQueue([]store.Record{
		{
			Ref:        domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-jp-1"},
			Name:       "Tokyo Album",
			By:         "Tokyo Artist",
			Storefront: "jp",
			Rollup: domain.Rollup{
				State:        domain.RecordComplete,
				TracksWanted: 10,
				TracksDone:   10,
			},
		},
	})
	s.Queue.Adds = []domain.PendingAdd{
		{
			ID:         42,
			Kind:       domain.PendingAddKind("album"),
			CatalogID:  "alb-jp-fail",
			Storefront: "jp",
			LastError:  "boom",
		},
	}

	tt := stillTester(a.View, 1280, 800)
	tt.Frame()

	if tt.HasText("JP") {
		t.Fatalf("expected no JP region tag while only 1 account is active")
	}

	// Second region account arrives via DirtyServer | DirtySearch only.
	s.Server.Accounts = append(s.Server.Accounts, client.Account{
		ID: "acc-jp", Region: "jp", Enabled: true, State: client.AccountActive,
	})
	a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyServer | store.DirtySearch})
	tt.Frame()

	if !tt.HasText("JP") {
		t.Fatalf("Queue TabAll recordRow/jobRow did not show JP region tag after DirtyServer|DirtySearch flush; texts=%v", tt.Texts())
	}

	// Verify failedAdds on TabFailed reacts to account removal & re-addition.
	a.Tab = int(store.TabFailed)
	a.Sync()
	tt.Frame()
	if !tt.HasText("JP") {
		t.Fatalf("Queue TabFailed failedAdds missing JP region tag; texts=%v", tt.Texts())
	}
	s.Server.Accounts = s.Server.Accounts[:1]
	a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyServer | store.DirtySearch})
	tt.Frame()
	if tt.HasText("JP") {
		t.Fatalf("Queue TabFailed failedAdds kept stale JP region tag after returning to single region; texts=%v", tt.Texts())
	}
}

// Album page pageBand REGION figure must update when Server.Accounts arrives
// via DirtyServer|DirtySearch and the album/job has no explicit storefront.
func TestAlbumPageRegionFigureUpdatesWhenAccountsLoad(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	s := store.New(nil, nil)
	hit := client.SearchHit{
		Type:       "album",
		ID:         "alb-noreg",
		Name:       "No Region Album",
		ArtistName: "Artist",
		TrackCount: 3,
		Resource: &domain.ResourceMark{
			Kind:         domain.ResourceAlbum,
			ID:           "alb-noreg",
			State:        domain.RecordComplete,
			TracksWanted: 3,
			TracksDone:   3,
		},
	}
	p := &s.Search.Album
	p.ID, p.Hit, p.Status = hit.ID, hit, store.SearchReady
	p.Album = client.Album{
		ID:         hit.ID,
		Title:      hit.Name,
		ArtistName: "Artist",
		DiscCount:  1,
		Tracks:     makeAlbumTracks("NR", 3, "", 0, 0),
	}

	a := &App{Store: s, Screen: ScreenAlbum, PageMotion: false, pageKey: "album:" + hit.ID}
	tt := stillTester(a.View, 1280, 800)
	tt.Frame()

	if !hasTextSequence(tt, "REGION", "—") {
		t.Fatal("missing region placeholder before accounts loaded")
	}
	s.Server.Accounts = []client.Account{
		{ID: "acc-jp", Region: "jp", Enabled: true, State: client.AccountActive, Default: true},
	}
	a.flushStoreDelta(store.DirtyDelta{Domains: store.DirtyServer | store.DirtySearch})
	tt.Frame()

	if got := valueUnder(t, tt, "REGION"); got != "Japan" && got != "JP" {
		t.Fatalf("Album page Region figure did not update after DirtyServer|DirtySearch flush; texts=%v", tt.Texts())
	}
}
