package ui

import (
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// demoAlbum is the demo catalog's "Salt & Static", which it has no download
// of, as search finds it.
var demoAlbum = client.SearchHit{Type: "album", ID: "920004", Name: "Salt & Static", ArtistName: "Nightjar Coast",
	URL: "https://music.apple.com/us/album/salt-static/920004", TrackCount: 9}

// jobOf is the demo's download of album id in status, or nil.
func jobOf(s *store.Store, album string, status domain.JobStatus) *store.Job {
	for _, j := range s.Jobs {
		if j.Status == status && j.Input != "" && j.Input[len(j.Input)-len(album):] == album {
			return j
		}
	}
	return nil
}

func TestADownloadStartedFromAnAlbumTakesItsPage(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.OpenAlbum(demoAlbum)
	run(func() bool { return s.Search.Album.Status == store.SearchReady })
	tt := stillTester(a.View, 1280, 800)
	for _, want := range []string{"RELEASED", "GENRE", "2023", "Harbor Lights"} {
		if !tt.HasText(want) {
			t.Errorf("no %q on the album's page: %q", want, tt.Texts())
		}
	}
	if tt.HasText("ACTIVITY") || tt.HasText("Delete") {
		t.Errorf("an album without a download shows a download's parts: %q", tt.Texts())
	}
	if err := tt.Click("Download Salt & Static"); err != nil {
		t.Fatal(err)
	}
	// The songs stay through the start.
	run(func() bool {
		tt.Frame()
		if !tt.HasText("Harbor Lights") {
			t.Fatalf("the songs left as the download started: %q", tt.Texts())
		}
		return s.Detail() != nil
	})
	tt.Frame()
	if j := s.Detail(); j.Status.IsTerminal() || a.Screen != ScreenAlbum {
		t.Fatalf("the page shows %v on screen %v", j.Status, a.Screen)
	}
	for _, want := range []string{"SIZE", "SPEED", "LEFT", "TRACKS", "ACTIVITY", "Pause", "Harbor Lights", "ALBUM"} {
		if !tt.HasText(want) {
			t.Errorf("no %q once the album downloads: %q", want, tt.Texts())
		}
	}
	if _, ok := tt.Find("Download Salt & Static"); ok || tt.HasText("RELEASED") {
		t.Errorf("the album's figures or its download stay beside the download's: %q", tt.Texts())
	}
	if a.backLabel() != "Home" || a.navScreen() != ScreenHome {
		t.Errorf("opened from home, Back says %q", a.backLabel())
	}
}

func TestAFailedAlbumDownloadOpensOnItsAlbum(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenQueue)
	failed := jobOf(s, "920002", domain.JobFailed)
	if failed == nil {
		t.Fatal("the demo has no failed download of Tidal Rooms")
	}
	a.OpenJob(failed.ID)
	run(func() bool { return s.Search.Album.Status == store.SearchReady && len(s.Detail().Items) > 0 })
	tt := stillTester(a.View, 1280, 800)
	for _, want := range []string{"Tidal Rooms", "Seaglass", "Retry", "Remove", "ACTIVITY", "Failed", "Saved"} {
		if !tt.HasText(want) {
			t.Errorf("no %q on a failed download's page: %q", want, tt.Texts())
		}
	}
	if tt.HasText("Download again") || tt.HasText("RELEASED") {
		t.Errorf("a failed download's page offers %q", tt.Texts())
	}
	// Its two failed tracks are not on disk: the tracks figure says 8 of 10,
	// and the bar says how many finished and failed.
	if !tt.HasText("8 / 10") || !tt.HasText("8 / 10 finished · 2 failed") {
		t.Errorf("a failed download's tracks figure says %q", tt.Texts())
	}
	if a.backLabel() != "Queue" {
		t.Errorf("from the queue, Back says %q", a.backLabel())
	}
}

func TestAnAlbumDownloadedAgainShowsTheNewDownload(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	s := a.Store
	run(func() bool { return s.Loaded })
	a.Go(ScreenQueue)
	done := jobOf(s, "920005", domain.JobCompleted)
	if done == nil {
		t.Fatal("the demo has no finished download of Orchard Lights")
	}
	a.OpenJob(done.ID)
	tt := stillTester(a.View, 1280, 800)
	if !tt.HasText("Download again") || !tt.HasText("REGION") {
		t.Errorf("a finished download's page: %q", tt.Texts())
	}
	// A plain submission preserves completed files. Download again resets them.
	s.Reset(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: done.ResourceID}, nil, nil, done.Name())
	// The page follows its album's downloads as it builds.
	run(func() bool { a.followAlbumJob(); return s.DetailID != done.ID })
	again := s.Detail()
	if again == nil || again.Status.IsTerminal() {
		t.Fatalf("the page moved to %+v", again)
	}
	// Opened from the queue, the earlier download stays on its page beside
	// the one that runs.
	a.Back()
	a.OpenJob(done.ID)
	tt.Frame()
	if s.DetailID != done.ID {
		t.Errorf("the finished download's page moved to %q", s.DetailID)
	}
	// From search, the album shows the download that runs.
	a.Back()
	a.OpenAlbum(s.Search.Album.Hit)
	if s.DetailID != again.ID {
		t.Errorf("from search, the album shows download %q, want the running %q", s.DetailID, again.ID)
	}
}

func TestAnAlbumReadThatFailsLeavesTheDownloadsTracks(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Settings.HideSidebar = true
	j := detailFixture(time.Now())
	j.Input = "https://music.apple.com/us/album/midnight-archive/1700000001"
	j.ResourceKind, j.ResourceID = domain.ResourceAlbum, "1700000001"
	for i := range j.Items {
		j.Items[i].AdamID = "t" + j.Items[i].ID
	}
	j = openFixture(a, j)
	p := &a.Store.Search.Album
	if p.ID != "1700000001" || p.Status != store.SearchFailed {
		t.Fatalf("the album page holds %q in %v", p.ID, p.Status)
	}
	tt := stillTester(detailView(a), 1280, 1000)
	if tt.HasText(p.Err) || !tt.HasText("Track Number 3") || !tt.HasText("Saved") {
		t.Errorf("with the album unread, the page shows %q", tt.Texts())
	}
	// Read later, the album's songs take the rows, in the download's states.
	p.Status, p.Album = store.SearchReady, client.Album{ID: "1700000001", Title: "Midnight Archive", ArtistName: "The Long Signal"}
	for _, it := range j.Items {
		p.Album.Tracks = append(p.Album.Tracks, client.AlbumTrack{ID: it.AdamID, TrackNumber: it.Index, DiscNumber: 1, Name: "Song " + it.Title, DurationMS: 200_000})
	}
	a.Sync()
	tt.Frame()
	for _, want := range []string{"Song Track Number 3", "Saved", "Failed", "3:20"} {
		if !tt.HasText(want) {
			t.Errorf("no %q once the album is read: %q", want, tt.Texts())
		}
	}
}

func TestBackToTheQueueKeepsItsTabAndPlace(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	now := time.Now()
	var jobs []domain.Job
	for i := range 40 {
		done := now.Add(-time.Duration(i) * time.Minute)
		jobs = append(jobs, domain.Job{ID: string(rune('a'+i%26)) + string(rune('a'+i/26)), Type: "album", Status: domain.JobCompleted,
			Title: "Album " + string(rune('A'+i%26)) + string(rune('A'+i/26)), ArtistName: "Artist", TotalItems: 5, CreatedAt: done, FinishedAt: &done})
	}
	a.Store.ApplySnapshot(client.DownloadList{StatusCounts: domain.JobStatusCounts{Completed: 40, Total: 40}, Downloads: jobs})
	a.Store.SeedQueue(nil)
	a.Tab = int(store.TabDone)
	tt := ui.NewTester(a.View, 1280, 800)
	// Over the list, under the hero and the covers.
	tt.Scroll(ui.Point{X: 700, Y: 720}, 0, 600)
	tt.Frame()
	first := a.queueListState(store.TabDone).Y()
	if first <= 0 {
		t.Fatalf("the queue did not scroll: %q", tt.Texts())
	}
	a.OpenJob("ka")
	tt.Frame()
	if a.Screen != ScreenAlbum || a.Store.DetailID != "ka" {
		t.Fatalf("before Escape: screen=%v detail=%q, want album ka", a.Screen, a.Store.DetailID)
	}
	tt.Key(0, ui.KeyEscape)
	tt.Frame()
	if again := a.queueListState(store.TabDone).Y(); a.Screen != ScreenQueue || a.Tab != int(store.TabDone) || abs32(again-first) > 1 {
		t.Errorf("back on screen %v, tab %v, scroll %.1f: want the queue on Done at %.1f", a.Screen, a.Tab, again, first)
	}
}

// An album not downloaded yet plays the motion cover it is read with, in
// that cover's own palette; a download of it with a motion cover of its
// own plays that one.
func TestAnAlbumNotDownloadedPlaysItsMotionCover(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	p := &a.Store.Search.Album
	p.ID, p.Status = "1", store.SearchReady
	p.Album = client.Album{ID: "1", Title: "Album", ArtworkBgColor: "f4f0e8", ArtworkTextColor1: "101010",
		MotionArtworkURL: "https://mvod.example/album.m3u8", MotionArtworkBgColor: "102030", MotionArtworkTextColor1: "f0e0d0"}
	master, pal := a.pageMotion()
	if master != "https://mvod.example/album.m3u8" || !pal.OK || pal.Bg != style.Hex("102030") || pal.Text1 != style.Hex("f0e0d0") {
		t.Errorf("the album's page plays %q in %+v, want its motion cover in that cover's palette", master, pal)
	}

	a.Store.ApplySnapshot(client.DownloadList{StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1}, Downloads: []domain.Job{{
		ID: "j", Type: "album", Status: domain.JobCompleted, Title: "Album",
		MotionArtworkURL: "https://mvod.example/job.m3u8", MotionArtworkBgColor: "302010", MotionArtworkTextColor1: "e0f0d0"}}})
	a.Store.OpenDetail("j")
	if master, pal := a.pageMotion(); master != "https://mvod.example/job.m3u8" || pal.Bg != style.Hex("302010") {
		t.Errorf("with its download open the page plays %q in %+v, want the download's", master, pal)
	}
}

func TestDesktopETATickClearsStalledRemaining(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	tt := ui.NewTester(a.View, 1280, 800)
	tt.Frame()
	// Bind the store clock to the tester's virtual clock so tt.Advance drives
	// both sample timestamps and the 2s etaTick timer together.
	a.Store.SetClock(func() time.Time { return a.uiCtx().Now() })
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
		Downloads: []domain.Job{{
			ID: "j", Type: "album", Status: domain.JobRunning, Title: "Album",
			TotalItems: 10, CompletedItems: 0, Progress: ptrFloat(0.93),
		}},
	})
	a.Sync()
	tt.Frame()
	// Advance 4 tracks over 8s (2s/track -> 6 left = ~12s).
	for i := 1; i <= 4; i++ {
		tt.Advance(2 * time.Second)
		a.Store.ApplySnapshot(client.DownloadList{
			StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
			Downloads: []domain.Job{{
				ID: "j", Type: "album", Status: domain.JobRunning, Title: "Album",
				TotalItems: 10, CompletedItems: i, Progress: ptrFloat(0.96),
			}},
		})
	}
	a.Sync()
	tt.Frame()
	if texts := strings.Join(tt.Texts(), " "); !strings.Contains(texts, "~12 s") {
		t.Fatalf("queue hero missing initial ~12 s ETA: %q", texts)
	}
	// Stall silently past RateWindow without calling a.Sync(): the 2s etaTick
	// timer inside View() must refresh and clear the stale ETA on its own.
	tt.Advance(35 * time.Second)
	tt.Frame()
	if texts := strings.Join(tt.Texts(), " "); strings.Contains(texts, "left") || strings.Contains(texts, "~12 s") {
		t.Fatalf("queue hero still showed stale ETA after 35s silent stall: %q", texts)
	}
}

func TestQueueFailedWholeAlbumKeepsRunDetailAndStorefront(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	s := a.Store
	now := time.Now()
	failedJob := domain.Job{
		ID:             "job-jp-failed",
		Type:           "album",
		Status:         domain.JobFailed,
		Input:          "https://music.apple.com/jp/album/1802004324",
		Storefront:     "jp",
		ResourceKind:   domain.ResourceAlbum,
		ResourceID:     "1802004324",
		Title:          "Heaven's Feel Concert",
		ArtistName:     "Yuki Kajiura",
		TotalItems:     25,
		CompletedItems: 22,
		FailedItems:    3,
		StartedAt:      &now,
		FinishedAt:     &now,
	}
	s.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{failedJob}})
	rec := store.Record{
		Ref:               domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "1802004324"},
		Name:              "Heaven's Feel Concert",
		By:                "Yuki Kajiura",
		Storefront:        "jp",
		ResolvedAt:        true,
		WantedAll:         true,
		ReleaseTrackCount: 25,
		Rollup: domain.Rollup{
			State:        domain.RecordPartial,
			TracksWanted: 25,
			TracksDone:   22,
			TracksFailed: 3,
		},
	}

	a.Go(ScreenQueue)
	a.showDetails(&rec, nil, "row:jp-failed")

	if s.DetailID != failedJob.ID {
		t.Fatalf("showDetails on failed whole-album record bound DetailID = %q, want %q", s.DetailID, failedJob.ID)
	}
	if s.Search.Album.Storefront != "jp" {
		t.Fatalf("Album.Storefront = %q, want jp", s.Search.Album.Storefront)
	}
	if s.Search.Album.Hit.URL != "https://music.apple.com/jp/album/1802004324" {
		t.Fatalf("Album.Hit.URL = %q, want JP link", s.Search.Album.Hit.URL)
	}
	tt := stillTester(a.View, 1280, 800)
	for _, want := range []string{"Retry", "Remove", "ACTIVITY", "REGION"} {
		if !tt.HasText(want) {
			t.Errorf("failed whole-album detail missing %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("RELEASED") {
		t.Errorf("failed whole-album detail regressed to catalog search layout: %q", tt.Texts())
	}
}

func TestRightsRestrictedAlbumTracksShowNonErrorReason(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Settings.HideSidebar = true
	now := time.Now()
	j := &store.Job{
		Job: domain.Job{
			ID: "job-rights", Type: "album", Status: domain.JobCompleted,
			Input: "https://music.apple.com/jp/album/1802004324", Storefront: "jp",
			ResourceKind: domain.ResourceAlbum, ResourceID: "1802004324",
			Title: "Heaven's Feel Concert", ArtistName: "Yuki Kajiura",
			TotalItems: 2, CompletedItems: 1, SkippedItems: 1,
			StartedAt: &now, FinishedAt: &now,
		},
		Items: []domain.JobItem{
			{ID: "i1", Index: 1, AdamID: "1802004325", Title: "overture", Status: domain.ItemCompleted, Codec: "alac", BitDepth: 16, SampleRate: 44100, FileSize: 20 << 20},
			{ID: "i2", Index: 2, AdamID: "1802004514", Title: "I beg you[Live]", Artist: "Aimer", Status: domain.ItemUnavailable, StatusMessage: domain.RightsUnavailableMessage},
		},
	}
	openFixture(a, j)
	tt := stillTester(detailView(a), 1280, 800)
	for _, want := range []string{"1 / 2 finished · 1 rights restricted", "Rights restricted", "Rights or regional restriction"} {
		if !tt.HasText(want) {
			t.Errorf("rights-restricted album page missing %q: %q", want, tt.Texts())
		}
	}
	if tt.HasText("Failed") {
		t.Errorf("rights-restricted album page must not render Failed: %q", tt.Texts())
	}
}

func ptrFloat(v float64) *float64 { return &v }
