package ui

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestSelectedTrackHeroShowsAlbumIdentityAndCoverage(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		Downloads: []domain.Job{{
			ID: "j-single", Type: "album", Status: domain.JobCompleted,
			Title: "SCIENCE FICTION", ArtistName: "Hikaru Utada",
			ResourceKind: domain.ResourceAlbum, ResourceID: "1736889999",
			TotalItems: 1, CompletedItems: 1, CreatedAt: now, StartedAt: &now, FinishedAt: &now,
		}},
	})
	a.Store.Job("j-single").Items = []domain.JobItem{{
		ID: "it-1", JobID: "j-single", Index: 1, Title: "One Last Kiss",
		Status: domain.ItemCompleted, FileSize: 88_500_000,
	}}
	a.Store.SeedQueue([]store.Record{{
		Ref:               domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "1736889999"},
		Name:              "SCIENCE FICTION",
		By:                "Hikaru Utada",
		ResolvedAt:        true,
		WantedAll:         false,
		ReleaseTrackCount: 26,
		ActivityAt:        now,
		Rollup:            domain.Rollup{State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1},
	}})
	a.Sync()

	j := a.Store.Job("j-single")
	if got := a.heroTrackCount(j); got != 26 || j.TotalItems != 1 {
		t.Fatalf("album count = %d, run count = %d", got, j.TotalItems)
	}
	if got := a.heroDisplayName(j); got != "SCIENCE FICTION" {
		t.Fatalf("heroDisplayName = %q", got)
	}
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("SCIENCE FICTION"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if a.Screen != ScreenAlbum || a.openedByJob || a.Store.DetailID != "" || a.Store.Search.Album.ID != "1736889999" || !tt.HasText(locales.AlbumDownloadRest()) {
		t.Fatalf("selection should open album with remaining tracks action: %q", tt.Texts())
	}
}

func TestAlbumQueueProgressSurvivesRunCompletion(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	j := &store.Job{Job: domain.Job{ID: "run", Type: "album", ResourceKind: domain.ResourceAlbum, ResourceID: "album", Status: domain.JobRunning, TotalItems: 1, AlbumProgress: &domain.AlbumProgress{TracksWanted: 1, ReleaseTrackCount: 14, WithheldCount: 2, InFlight: 0.5}}}
	if bar, _ := a.jobAlbum(j); bar.Live != 0.5/12 || bar.Total != 12 || a.jobCount(j) != "0/12 · 4%" {
		t.Fatalf("live bar %+v, count %q", bar, a.jobCount(j))
	}
	if hit, ok := a.Store.JobAlbum(j); !ok || hit.TrackCount != 14 {
		t.Fatalf("catalog hit %+v", hit)
	}
	j.Status, j.CompletedItems, j.Progress = domain.JobCompleted, 1, 1
	j.AlbumProgress.InFlight, j.AlbumProgress.TracksDone = 0, 1
	if bar, _ := a.jobAlbum(j); bar.Live != 1.0/12 || a.jobCount(j) != "1/12" {
		t.Fatalf("settled bar %+v, count %q", bar, a.jobCount(j))
	}
	j.AlbumProgress.ReleaseTrackCount = 0
	if got := a.jobCount(j); got != "1/—" {
		t.Fatalf("unknown total: %s", got)
	}
}

func TestClearQueueResetsScrollOffsetToKeepRunningVisible(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	var jobs []domain.Job
	jobs = append(jobs, domain.Job{
		ID: "run-1", Type: "album", Status: domain.JobRunning,
		Title: "Running Alpha", ArtistName: "Band", TotalItems: 5, CompletedItems: 1, CreatedAt: now,
	})
	for i := range 25 {
		jobs = append(jobs, domain.Job{
			ID: fmt.Sprintf("q-%02d", i), Type: "album", Status: domain.JobQueued,
			Title: fmt.Sprintf("Queued %02d", i), ArtistName: "Band", TotalItems: 5, CreatedAt: now.Add(-time.Duration(i+1) * time.Second),
		})
	}
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 25, Total: 26},
		Downloads:    jobs,
	})
	a.Store.SeedQueue(nil)
	a.Sync()

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	st := a.queueListState(store.TabAll)
	st.ScrollTo(0, 480)
	tt.Frame()
	if st.Y() <= 0 {
		t.Fatalf("expected non-zero scroll before clear, got %.1f", st.Y())
	}
	// Simulate clearing all queued runs while 1 job remains running.
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
		Downloads:    jobs[:1],
	})
	a.Sync()
	tt.Frame()
	if st.Y() != 0 {
		t.Fatalf("scroll offset after clearing queued jobs = %.1f, want 0", st.Y())
	}
}

func TestPartialAlbumFailedRunPreservesDetailJob(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	a, _ := newTestApp(remoteSettings())
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Failed: 1, Total: 1},
		Downloads: []domain.Job{{
			ID: "j-fail-2", Type: "album", Status: domain.JobFailed,
			Title: "Re:Kessoku", ArtistName: "Kessoku Band",
			ResourceKind: domain.ResourceAlbum, ResourceID: "alb-part-fail",
			TotalItems: 1, FailedItems: 1, Error: "permission denied",
			CreatedAt: now, UpdatedAt: now,
		}},
	})
	a.Store.SeedQueue([]store.Record{{
		Ref:               domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-part-fail"},
		Name:              "Re:Kessoku",
		By:                "Kessoku Band",
		ResolvedAt:        true,
		WantedAll:         false,
		ReleaseTrackCount: 6,
		ActivityAt:        now,
		Rollup:            domain.Rollup{State: domain.RecordPartial, TracksDone: 1, TracksWanted: 2, TracksFailed: 1},
	}})
	a.OpenAlbum(client.SearchHit{
		Type: "album", ID: "alb-part-fail", Name: "Re:Kessoku", TrackCount: 6,
		Resource: &domain.ResourceMark{
			Kind: domain.ResourceAlbum, ID: "alb-part-fail", State: domain.RecordPartial,
			TracksDone: 1, TracksWanted: 2, WantedAll: false,
		},
	})
	if a.Store.DetailID != "j-fail-2" {
		t.Fatalf("openAlbumFrom cleared failed partial album DetailID = %q, want %q", a.Store.DetailID, "j-fail-2")
	}
}

func TestActivityLogReRendersOnDynamicLocaleSwitch(t *testing.T) {
	// Not t.Parallel(): mutates process-wide locale via SetLocale.
	ui.TakeTurn(t)
	now := time.Now()
	a, _ := newTestApp(remoteSettings())
	a.Store.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{{
			ID: "j-loc", Type: "album", Status: domain.JobCompleted,
			Title: "Locale Album", ArtistName: "Artist", TotalItems: 1, CompletedItems: 1,
			CreatedAt: now, StartedAt: &now, FinishedAt: &now,
		}},
	})
	setTestLocale(t, "zh-Hant")
	a.Store.ApplyEvent("j-loc", domain.Event{ID: 1, Type: domain.EventJobFinished, CreatedAt: now})
	a.OpenJob("j-loc")
	a.Sync()

	tt := stillTester(a.View, 1280, 800)
	defer func() { tt.SetLocale(""); tt.Close() }()
	tt.SetLocale("zh-Hant")
	tt.Frame()
	if !tt.HasText(locales.In("zh-Hant").ActivityFinished()) {
		t.Fatalf("missing zh-Hant activity line in %q", tt.Texts())
	}

	setTestLocale(t, "en")
	a.ClearTextCache()
	tt.SetLocale("en")
	tt.Frame()
	if !tt.HasText(locales.In("en").ActivityFinished()) {
		t.Fatalf("activity log stayed stale after switch to en: %q", tt.Texts())
	}
	if tt.HasText(locales.In("zh-Hant").ActivityFinished()) {
		t.Fatalf("old zh-Hant activity text lingered after switch to en: %q", tt.Texts())
	}
}

func TestOpenArtistFromQueueClearsStaleLinksAndFixesBackLabel(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/artists/art-1/albums": func(w http.ResponseWriter, r *http.Request) {
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Artist: client.SearchHit{Type: "artist", ID: "art-1", Name: "YOASOBI"},
				Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "al-1", Name: "THE BOOK"}}},
			})
		},
	})
	run(func() bool { return a.Store.Loaded })
	// Seed stale multiline pasted links on Home, then navigate to Queue.
	a.Store.SetOmniText("https://music.apple.com/jp/album/a/1\nhttps://music.apple.com/jp/album/b/2\nhttps://music.apple.com/jp/album/c/3")
	a.Go(ScreenQueue)
	a.Sync()

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	a.openArtistDirect(client.SearchHit{Type: "artist", ID: "art-1", Name: "YOASOBI"}, "jp")
	run(func() bool { return a.Store.Search.Artist.Status == store.SearchReady })
	tt.Frame()

	if a.Store.Omni.Text != "" || len(a.Store.Omni.Links) != 0 {
		t.Fatalf("stale Home links survived jump from Queue: text=%q links=%d", a.Store.Omni.Text, len(a.Store.Omni.Links))
	}
	if tt.HasText(locales.NavLinks()) {
		t.Fatalf("back button falsely labeled Links after opening artist from Queue: %q", tt.Texts())
	}
	if !tt.HasText(locales.NavQueue()) {
		t.Fatalf("back button missing Queue label: %q", tt.Texts())
	}
	a.closeArtist(false)
	tt.Frame()
	if a.Screen != ScreenQueue {
		t.Fatalf("closing artist opened from Queue landed on %v, want ScreenQueue", a.Screen)
	}
}

func TestCloudTransferHiddenForLibraryAlbumAndShortDurationAndDeadClick(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())

	// 1. Library-only album (l.*) must never expose cross-region catalog Transfer.
	libPage := &store.AlbumPage{
		ID:     "l.DM9yNdn",
		Status: store.SearchReady,
		From:   store.PageSource{LibraryAlbum: "l.DM9yNdn", Account: "acc-cn"},
		Hit:    client.SearchHit{Type: "album", ID: "l.DM9yNdn", URL: "https://music.apple.com/cn/album/uploaded/l.DM9yNdn", Name: "Uploaded"},
		Album:  client.Album{ID: "l.DM9yNdn", Title: "Uploaded", Tracks: []client.AlbumTrack{{ID: "i.1", Name: "Short Clip", DurationMS: 16_000}}},
	}
	if _, ok := a.cloudTransferSourceFor(libPage, nil); ok {
		t.Fatalf("cloudTransferSourceFor accepted private library album l.DM9yNdn")
	}

	// 2. Short album (<30s) must format duration as 0:16 instead of "—".
	a.Store.Search.Album = *libPage
	a.Screen = ScreenAlbum
	a.Sync()
	albumTT := stillTester(a.View, 1280, 800)
	defer albumTT.Close()
	albumTT.Frame()
	if !albumTT.HasText("0:16") {
		t.Fatalf("short album (<30s) missing 0:16 duration figure in %q", albumTT.Texts())
	}

	// 3. Clicking an unlinked 0-track library album surfaces feedback instead of a silent dead click.
	now := time.Now()
	a.Store.Library.AppleKind = "albums"
	a.Store.Library.AppleStatus = store.SearchReady
	a.Store.Library.Apple = client.AppleLibraryPage{
		Kind: "albums", Total: 1, SyncedAt: &now,
		Items: []domain.AppleLibraryItem{{
			Kind: "albums", ID: "l.qBn8mZq", CatalogID: "", URL: "",
			Name: "Empty Library Shell", ArtistName: "Artist", TrackCount: 0,
		}},
	}
	a.Screen = ScreenLibrary
	a.Sync()
	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()
	if err := tt.Click("Empty Library Shell"); err != nil {
		t.Fatalf("click unlinked album tile: %v", err)
	}
	tt.Frame()
	if !strings.Contains(a.Store.Notice.Text, locales.LibraryAlbumUnavailableTip()) {
		t.Fatalf("unlinked 0-track tile click produced notice %q, want %q", a.Store.Notice.Text, locales.LibraryAlbumUnavailableTip())
	}
}

func TestSmartHeroSwitchAndRowFocusButtonDoNotConflictWithRowClick(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	early, late := now.Add(-2*time.Minute), now.Add(-time.Minute)
	prog := 0.45

	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	a.Settings.HideSidebar = true
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 2, Total: 2},
		Downloads: []domain.Job{
			{
				ID: "run-0", Type: "album", Status: domain.JobRunning,
				Title: "Stalled Zero", ArtistName: "Artist A",
				TotalItems: 10, CompletedItems: 0, StartedAt: &early, CreatedAt: early, UpdatedAt: early,
			},
			{
				ID: "run-1", Type: "album", Status: domain.JobRunning,
				Title: "Active FortyFive", ArtistName: "Artist B",
				TotalItems: 10, CompletedItems: 4, Progress: &prog, StartedAt: &late, CreatedAt: late, UpdatedAt: late,
			},
		},
	})
	a.Store.SeedQueue(nil)
	a.Sync()

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	// Smart Hero locks onto the job with real progress ("run-1") and shows switcher 2/2.
	if got := a.Store.Now(); got == nil || got.ID != "run-1" {
		t.Fatalf("Smart Hero selected %v, want run-1", got)
	}
	if !tt.HasText("2/2") {
		t.Fatalf("Hero switcher missing 2/2 indicator: %q", tt.Texts())
	}

	// Clicking Previous in Hero switcher switches Hero to run-0 without leaving Queue.
	if err := tt.Click(locales.QueueHeroPrev()); err != nil {
		t.Fatalf("click hero prev: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if a.Screen != ScreenQueue || a.Store.Now() == nil || a.Store.Now().ID != "run-0" || !tt.HasText("1/2") {
		t.Fatalf("after hero prev: screen=%v now=%v texts=%q", a.Screen, a.Store.Now(), tt.Texts())
	}

	// Clicking the row focus button on run-1 focuses Hero back to run-1 without opening Detail.
	if err := tt.Click(locales.QueueFocusHero()); err != nil {
		t.Fatalf("click row focus hero button: %v in %q", err, tt.Texts())
	}
	tt.Frame()
	if a.Screen != ScreenQueue || a.Store.Now() == nil || a.Store.Now().ID != "run-1" || a.Store.DetailID != "" {
		t.Fatalf("row focus button disturbed navigation: screen=%v now=%v detail=%q", a.Screen, a.Store.Now(), a.Store.DetailID)
	}

	// Clicking the row body itself still opens Job Detail cleanly.
	if err := tt.Click("Stalled Zero"); err != nil {
		t.Fatalf("click running row body: %v", err)
	}
	tt.Frame()
	if a.Screen != ScreenAlbum || a.Store.DetailID != "run-0" {
		t.Fatalf("clicking row body did not open run-0 detail: screen=%v detail=%q", a.Screen, a.Store.DetailID)
	}
}

func TestActiveTabMergesPausedSectionWithBadgeAndInlineResume(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	var (
		resumedMu sync.Mutex
		resumed   []string
	)
	albumItem := func(id, name string, state domain.RecordState, paused bool, done, wanted int, dt time.Duration) client.AlbumRecord {
		return client.AlbumRecord{
			Album: domain.Album{
				ID: id, Name: name, ArtistName: "Band",
				ResolvedAt: &now, Paused: paused,
				Rollup: domain.Rollup{State: state, TracksDone: done, TracksWanted: wanted},
			},
			ActivityAt: now.Add(-dt),
		}
	}
	a, run := queueRegApp(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/resume"):
			resumedMu.Lock()
			resumed = append(resumed, r.URL.Path)
			resumedMu.Unlock()
			testkit.Reply(w, http.StatusOK, domain.ResourceMark{
				Kind: domain.ResourceAlbum, ID: "p1",
				State: domain.RecordPartial, TracksDone: 3, TracksWanted: 10, Paused: false,
			})
			return true
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/summary":
			resumedMu.Lock()
			nResumed := len(resumed)
			resumedMu.Unlock()
			paused := 2 - nResumed
			if paused < 0 {
				paused = 0
			}
			testkit.Reply(w, http.StatusOK, client.LibrarySummary{
				Albums: client.RecordCounts{
					Total:  4,
					States: map[domain.RecordState]int{domain.RecordComplete: 2, domain.RecordPartial: 1, domain.RecordNone: 1},
					Flags:  map[string]int{"paused": paused},
				},
			})
			return true
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/library/albums":
			resumedMu.Lock()
			nResumed := len(resumed)
			resumedMu.Unlock()
			p1 := albumItem("p1", "Paused Alpha", domain.RecordPartial, nResumed == 0, 3, 10, time.Minute)
			p2 := albumItem("p2", "Paused Beta", domain.RecordNone, true, 0, 5, 2*time.Minute)
			doneP := albumItem("done-p", "Completed Stale Paused", domain.RecordComplete, true, 6, 6, 3*time.Minute)
			d1 := albumItem("d1", "Finished Clean", domain.RecordComplete, false, 4, 4, 4*time.Minute)
			switch {
			case r.URL.Query().Get("flag") == "paused":
				items := []client.AlbumRecord{p2}
				if nResumed == 0 {
					items = append([]client.AlbumRecord{p1}, items...)
				}
				testkit.Reply(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
				return true
			case r.URL.Query().Get("state") == "complete":
				items := []client.AlbumRecord{doneP, d1}
				testkit.Reply(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
				return true
			case r.URL.Query().Get("flag") == "":
				items := []client.AlbumRecord{p1, p2, doneP, d1}
				testkit.Reply(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
				return true
			}
		}
		return false
	})
	a.Screen = ScreenQueue
	a.Tab = int(store.TabActive)

	// 1 running + 2 paused incomplete + 1 paused-but-complete (should stay Done, not Paused) + 1 done.
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
		Downloads: []domain.Job{{
			ID: "run-a", Type: "album", Status: domain.JobRunning,
			ResourceKind: domain.ResourceAlbum, ResourceID: "act-1",
			Title: "Running Live", ArtistName: "Band", TotalItems: 8, CompletedItems: 2,
			CreatedAt: now, UpdatedAt: now,
		}},
	})
	a.Store.SeedQueue([]store.Record{
		{
			Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "p1"}, Name: "Paused Alpha", By: "Band",
			ResolvedAt: true, Paused: true, ActivityAt: now.Add(-time.Minute),
			Rollup: domain.Rollup{State: domain.RecordPartial, TracksDone: 3, TracksWanted: 10},
		},
		{
			Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "p2"}, Name: "Paused Beta", By: "Band",
			ResolvedAt: true, Paused: true, ActivityAt: now.Add(-2 * time.Minute),
			Rollup: domain.Rollup{State: domain.RecordNone, TracksDone: 0, TracksWanted: 5},
		},
		{
			Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "done-p"}, Name: "Completed Stale Paused", By: "Band",
			ResolvedAt: true, Paused: true, ActivityAt: now.Add(-3 * time.Minute),
			Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 6, TracksWanted: 6},
		},
		{
			Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "d1"}, Name: "Finished Clean", By: "Band",
			ResolvedAt: true, ActivityAt: now.Add(-4 * time.Minute),
			Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 4, TracksWanted: 4},
		},
	})
	a.Sync()

	// Active tab count = 1 running + 2 paused incomplete = 3.
	if got := a.Store.QueueCount(store.TabActive); got != 3 {
		t.Fatalf("QueueCount(TabActive) = %d, want 3 (1 running + 2 paused)", got)
	}
	if got := a.Store.PausedCount(); got != 2 {
		t.Fatalf("PausedCount() = %d, want 2", got)
	}
	// Clear All history must exclude paused incomplete records (only 2 complete records remain).
	if clearCounts := a.Store.QueueClearCounts(); clearCounts.History != 2 {
		t.Fatalf("QueueClearCounts().History = %d, want 2 (excluding paused incomplete)", clearCounts.History)
	}

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	for _, want := range []string{
		locales.QueueTabActive("3"),
		"Running Live",
		locales.QueueSectionPaused(),
		"Paused Alpha",
		"Paused Beta",
	} {
		if !tt.HasText(want) {
			t.Fatalf("Active tab missing %q in %q", want, tt.Texts())
		}
	}
	if tt.HasText("Finished Clean") || tt.HasText("Completed Stale Paused") {
		t.Fatalf("Completed records leaked into Active tab: %q", tt.Texts())
	}

	// Clicking inline Resume button triggers /resume without navigating away from Queue.
	if err := tt.Click(locales.ActionResume()); err != nil {
		t.Fatalf("click inline Resume: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		resumedMu.Lock()
		defer resumedMu.Unlock()
		return len(resumed) == 1
	})
	resumedMu.Lock()
	gotResumed := append([]string(nil), resumed...)
	resumedMu.Unlock()
	if gotResumed[0] != "/api/v1/library/albums/p1/resume" {
		t.Fatalf("inline Resume called %v, want /resume on p1", gotResumed)
	}
	if a.Screen != ScreenQueue {
		t.Fatalf("inline Resume navigated away to screen %v", a.Screen)
	}

	// Even with 0 running/queued jobs, paused records keep Active tab non-empty (no empty state).
	a.Store.ApplySnapshot(client.DownloadList{})
	a.Sync()
	tt.Frame()
	if !tt.HasText(locales.QueueSectionPaused()) || !tt.HasText("Paused Beta") {
		t.Fatalf("Active tab with only paused items lost Paused section: %q", tt.Texts())
	}
}

func TestActiveTabPausedSectionVirtualizesWithLargeUpNext(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	a.Tab = int(store.TabActive)
	a.Settings.HideSidebar = true

	var jobs []domain.Job
	for i := range 100 {
		st := domain.JobQueued
		if i == 0 {
			st = domain.JobRunning
		}
		ord := int64(i + 1)
		jobs = append(jobs, domain.Job{
			ID:           fmt.Sprintf("q-%03d", i),
			Type:         "album",
			Status:       st,
			QueueOrder:   &ord,
			Title:        fmt.Sprintf("Queued Album %03d", i),
			ArtistName:   "Band",
			TotalItems:   5,
			ResourceKind: domain.ResourceAlbum,
			ResourceID:   fmt.Sprintf("qa-%03d", i),
			CreatedAt:    now.Add(-time.Duration(100-i) * time.Minute),
			UpdatedAt:    now,
		})
	}
	var recs []store.Record
	for i := range 50 {
		recs = append(recs, store.Record{
			Ref:        domain.ResourceRef{Kind: domain.ResourceAlbum, ID: fmt.Sprintf("pa-%03d", i)},
			Name:       fmt.Sprintf("Paused Album %03d", i),
			By:         "Band",
			ResolvedAt: true,
			Paused:     true,
			ActivityAt: now.Add(-time.Duration(i) * time.Minute),
			Rollup:     domain.Rollup{State: domain.RecordPartial, TracksDone: 1, TracksWanted: 5},
		})
	}
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 99, Total: 100},
		Downloads:    jobs,
	})
	a.Store.SeedQueue(recs)
	a.Sync()

	tt := stillTester(a.View, 1280, 800)
	defer tt.Close()
	tt.Frame()

	// Total logical items in Active tab: 1 up-next header + 100 jobs + 1 paused header + 50 paused rows = 152.
	// Virtualized mounted elements must stay far below total logical items.
	if got := len(a.qf.rowItems); got != 152 {
		t.Fatalf("len(a.qf.rowItems) = %d, want 152", got)
	}
	if mounted := len(a.qf.rowEls); mounted > 40 {
		t.Fatalf("virtualized Active tab mounted %d rows out of 152, expected <= 40", mounted)
	}
	if got := a.Store.QueueCount(store.TabActive); got != 150 {
		t.Fatalf("QueueCount(TabActive) = %d, want 150", got)
	}
}

func TestAllQueueRowStatesUniformlyOpenJobDetailWithAlbumJump(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Date(2026, 12, 26, 11, 0, 0, 0, time.UTC)

	a, _ := newTestApp(remoteSettings())
	a.Screen = ScreenQueue
	a.Tab = int(store.TabAll)
	a.Settings.HideSidebar = true

	runOrd, qOrd := int64(1), int64(2)
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 1, Total: 2},
		Downloads: []domain.Job{
			{
				ID: "run-live", Type: "album", Status: domain.JobRunning, QueueOrder: &runOrd,
				Title: "Live Running Album", ArtistName: "Band", TotalItems: 10, CompletedItems: 4,
				ResourceKind: domain.ResourceAlbum, ResourceID: "alb-run", CreatedAt: now, UpdatedAt: now,
			},
			{
				ID: "run-queued", Type: "album", Status: domain.JobQueued, QueueOrder: &qOrd,
				Title: "Queued Waiting Album", ArtistName: "Band", TotalItems: 8,
				ResourceKind: domain.ResourceAlbum, ResourceID: "alb-queued", CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
			},
		},
	})
	a.Store.SeedQueue([]store.Record{
		{
			Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-paused"}, Name: "Paused Record Album", By: "Band",
			ResolvedAt: true, Paused: true, ActivityAt: now.Add(-2 * time.Minute),
			Rollup: domain.Rollup{State: domain.RecordPartial, TracksDone: 2, TracksWanted: 10},
		},
		{
			Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-done"}, Name: "Completed Record Album", By: "Band",
			ResolvedAt: true, WantedAll: true, ActivityAt: now.Add(-3 * time.Minute),
			Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 6, TracksWanted: 6},
		},
		{
			Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-failed"}, Name: "Failed Record Album", By: "Band",
			ResolvedAt: true, ActivityAt: now.Add(-4 * time.Minute),
			Rollup: domain.Rollup{State: domain.RecordPartial, TracksDone: 3, TracksFailed: 2, TracksWanted: 5},
		},
		{
			Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-unres"}, Name: "", By: "",
			ResolvedAt: false, ActivityAt: now.Add(-5 * time.Minute),
			Rollup: domain.Rollup{State: domain.RecordNone},
		},
		{
			Ref: domain.ResourceRef{Kind: domain.ResourcePlaylist, ID: "pl-done"}, Name: "Completed Playlist", By: "Curator",
			ResolvedAt: true, ActivityAt: now.Add(-6 * time.Minute),
			Rollup: domain.Rollup{State: domain.RecordComplete, TracksDone: 12, TracksWanted: 12},
		},
	})
	a.Sync()

	tt := stillTester(a.View, 1280, 900)
	defer tt.Close()
	tt.Frame()

	cases := []struct {
		name           string
		clickLabel     string
		wantDetailID   string
		wantStatus     domain.JobStatus
		wantAlbumID    string
		wantOpenAction string
	}{
		{"running", "Live Running Album", "run-live", domain.JobRunning, "alb-run", locales.ActionOpenAlbum()},
		{"queued", "Queued Waiting Album", "run-queued", domain.JobQueued, "alb-queued", locales.ActionOpenAlbum()},
		{"paused", "Paused Record Album", "record:album:alb-paused", domain.JobCancelled, "alb-paused", locales.ActionOpenAlbum()},
		{"completed", "Completed Record Album", "record:album:alb-done", domain.JobCompleted, "alb-done", locales.ActionOpenAlbum()},
		{"failed", "Failed Record Album", "record:album:alb-failed", domain.JobFailed, "alb-failed", locales.ActionOpenAlbum()},
		{"unresolved", locales.RecordNotReadYetID("alb-unres"), "record:album:alb-unres", domain.JobFailed, "alb-unres", locales.ActionOpenAlbum()},
		{"playlist", "Completed Playlist", "record:playlist:pl-done", domain.JobCompleted, "pl-done", locales.ActionOpenPlaylist()},
	}

	for _, tc := range cases {
		if err := tt.Click(tc.clickLabel); err != nil {
			t.Fatalf("%s: click %q: %v in %q", tc.name, tc.clickLabel, err, tt.Texts())
		}
		tt.Frame()
		if a.Screen != ScreenAlbum {
			t.Fatalf("%s: Screen = %v, want ScreenAlbum", tc.name, a.Screen)
		}
		if !a.openedByJob {
			t.Fatalf("%s: openedByJob = false, want true (must enter Job Detail)", tc.name)
		}
		got := a.Store.Detail()
		if got == nil || got.ID != tc.wantDetailID || got.Status != tc.wantStatus {
			t.Fatalf("%s: Detail() = %+v, want id=%q status=%v", tc.name, got, tc.wantDetailID, tc.wantStatus)
		}
		if a.Store.Search.Album.ID != tc.wantAlbumID {
			t.Fatalf("%s: Search.Album.ID = %q, want %q", tc.name, a.Store.Search.Album.ID, tc.wantAlbumID)
		}
		if !tt.HasText(tc.wantOpenAction) {
			t.Fatalf("%s: Job Detail missing secondary %q button in %q", tc.name, tc.wantOpenAction, tt.Texts())
		}
		// Clicking secondary Open album/playlist jumps to clean catalog view without Detail.
		if tc.name == "completed" || tc.name == "playlist" {
			if err := tt.Click(tc.wantOpenAction); err != nil {
				t.Fatalf("%s: click %q: %v", tc.name, tc.wantOpenAction, err)
			}
			tt.Frame()
			if a.Store.Detail() != nil || a.openedByJob || !a.albumCatalogOnly {
				t.Fatalf("%s: OpenAlbumCatalog failed: detail=%v openedByJob=%v catalogOnly=%v", tc.name, a.Store.Detail(), a.openedByJob, a.albumCatalogOnly)
			}
			if a.Store.Search.Album.ID != tc.wantAlbumID {
				t.Fatalf("%s: OpenAlbumCatalog lost album ID: got %q, want %q", tc.name, a.Store.Search.Album.ID, tc.wantAlbumID)
			}
		}
		a.Back()
		tt.Frame()
		if a.Screen != ScreenQueue {
			t.Fatalf("%s: Back() returned to %v, want ScreenQueue", tc.name, a.Screen)
		}
	}
}

func TestPausedRowWithFailedTrackOpensRealCancelledJobWithErrorLogs(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	const (
		albumID = "123"
		jobID   = "job-paused-123"
	)
	realJob := domain.Job{
		ID: jobID, Type: "album", Status: domain.JobCancelled,
		ResourceKind: domain.ResourceAlbum, ResourceID: albumID,
		Title: "Paused With Error", ArtistName: "Band",
		TotalItems: 4, CompletedItems: 1, FailedItems: 1, CancelledItems: 2,
		Error: "paused", CreatedAt: now, UpdatedAt: now, FinishedAt: &now,
	}
	realItems := []domain.JobItem{
		{ID: "it-1", JobID: jobID, Index: 1, Title: "Track One", Status: domain.ItemCompleted},
		{ID: "it-2", JobID: jobID, Index: 2, Title: "Track Two", Status: domain.ItemFailed, Error: "drm license timeout"},
		{ID: "it-3", JobID: jobID, Index: 3, Title: "Track Three", Status: domain.ItemCancelled},
		{ID: "it-4", JobID: jobID, Index: 4, Title: "Track Four", Status: domain.ItemCancelled},
	}

	a, run := queueRegApp(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads" && r.URL.Query().Get("resource_id") == albumID:
			testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{realJob}, Total: 1})
			return true
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/"+jobID:
			testkit.Reply(w, http.StatusOK, client.DownloadDetail{Job: realJob, Items: realItems, EventCursor: 10})
			return true
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/"+jobID+"/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "event: detail\ndata: {\"job\":{\"id\":%q,\"type\":\"album\",\"status\":\"cancelled\",\"resource_kind\":\"album\",\"resource_id\":%q,\"title\":\"Paused With Error\",\"artist_name\":\"Band\",\"total_items\":4,\"completed_items\":1,\"failed_items\":1,\"cancelled_items\":2,\"error\":\"paused\"},\"items\":[{\"id\":\"it-1\",\"job_id\":%q,\"index\":1,\"title\":\"Track One\",\"status\":\"completed\"},{\"id\":\"it-2\",\"job_id\":%q,\"index\":2,\"title\":\"Track Two\",\"status\":\"failed\",\"error\":\"drm license timeout\"},{\"id\":\"it-3\",\"job_id\":%q,\"index\":3,\"title\":\"Track Three\",\"status\":\"cancelled\"},{\"id\":\"it-4\",\"job_id\":%q,\"index\":4,\"title\":\"Track Four\",\"status\":\"cancelled\"}],\"event_cursor\":10}\n\n", jobID, albumID, jobID, jobID, jobID, jobID)
			_, _ = fmt.Fprintf(w, "id: 9\nevent: item_failed\ndata: {\"id\":9,\"job_id\":%q,\"type\":\"item_failed\",\"message\":\"drm license timeout\"}\n\n", jobID)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
			return true
		}
		return false
	})

	a.Screen = ScreenQueue
	a.Tab = int(store.TabActive)
	// Seed paused record with 4 tracks: 1 done, 1 failed -> TracksFailed=1, Paused=true.
	// Real cancelled job is NOT in the recent snapshot so read-back is exercised too.
	a.Store.SeedQueue([]store.Record{{
		Ref:        domain.ResourceRef{Kind: domain.ResourceAlbum, ID: albumID},
		Name:       "Paused With Error",
		By:         "Band",
		ResolvedAt: true,
		Paused:     true,
		ActivityAt: now,
		Rollup:     domain.Rollup{State: domain.RecordPartial, TracksWanted: 4, TracksDone: 1, TracksFailed: 1},
	}})
	a.Sync()

	tt := stillTester(a.View, 1280, 900)
	defer tt.Close()
	tt.Frame()

	if err := tt.Click("Paused With Error"); err != nil {
		t.Fatalf("click paused row: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		j := a.Store.Detail()
		return a.Screen == ScreenAlbum && j != nil && j.ID == jobID && len(j.Items) == 4 && len(j.Activity) > 0
	})
	a.Sync()
	tt.Frame()

	got := a.Store.Detail()
	if got == nil || got.ID != jobID || got.RecordOnly {
		t.Fatalf("paused row opened %+v, want real job %q (not record:album:123)", got, jobID)
	}
	if !tt.HasText("drm license timeout") {
		t.Fatalf("real cancelled job detail lost track error log: %q", tt.Texts())
	}
}

func TestOlderFailedStationOutsideSnapshotOpensDetailOnClickAndMenu(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	finishedAt := now.Add(-2 * time.Hour)
	oldStation := domain.Job{
		ID: "st-old-201", Type: "station", Status: domain.JobFailed,
		Title: "Midnight Synth Radio", Storefront: "jp",
		TotalItems: 8, CompletedItems: 2, FailedItems: 1,
		Error: "station stream expired", CreatedAt: finishedAt, UpdatedAt: finishedAt, FinishedAt: &finishedAt,
	}
	stationItems := []domain.JobItem{
		{ID: "st-it-1", JobID: oldStation.ID, Index: 1, Title: "Neon Drift", Status: domain.ItemCompleted},
		{ID: "st-it-2", JobID: oldStation.ID, Index: 2, Title: "Broken Signal", Status: domain.ItemFailed, Error: "station stream expired"},
	}

	var detailCalls int
	var mu sync.Mutex
	a, run := queueRegApp(t, func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads":
			if r.URL.Query().Get("resource_kind") == "none" {
				st := r.URL.Query().Get("status")
				if st == "" || strings.Contains(st, string(domain.JobFailed)) {
					testkit.Reply(w, http.StatusOK, client.DownloadList{Downloads: []domain.Job{oldStation}, Total: 1})
					return true
				}
			}
			// Main 200-job feed snapshot does NOT contain oldStation.
			testkit.Reply(w, http.StatusOK, client.DownloadList{Total: 250, StatusCounts: domain.JobStatusCounts{Failed: 1, Total: 250}})
			return true
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/"+oldStation.ID:
			mu.Lock()
			detailCalls++
			mu.Unlock()
			testkit.Reply(w, http.StatusOK, client.DownloadDetail{Job: oldStation, Items: stationItems, EventCursor: 50})
			return true
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/"+oldStation.ID+"/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = fmt.Fprintf(w, "event: detail\ndata: {\"job\":{\"id\":%q,\"type\":\"station\",\"status\":\"failed\",\"title\":\"Midnight Synth Radio\",\"storefront\":\"jp\",\"total_items\":8,\"completed_items\":2,\"failed_items\":1,\"error\":\"station stream expired\"},\"items\":[{\"id\":\"st-it-1\",\"job_id\":%q,\"index\":1,\"title\":\"Neon Drift\",\"status\":\"completed\"},{\"id\":\"st-it-2\",\"job_id\":%q,\"index\":2,\"title\":\"Broken Signal\",\"status\":\"failed\",\"error\":\"station stream expired\"}],\"event_cursor\":50}\n\n", oldStation.ID, oldStation.ID, oldStation.ID)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
			return true
		}
		return false
	})

	a.Screen = ScreenQueue
	a.Tab = int(store.TabFailed)
	a.Store.OpenQueue(store.TabFailed)
	run(func() bool { return a.Store.Queue.FindRun(oldStation.ID) != nil })
	a.Sync()

	if a.Store.Job(oldStation.ID) != nil {
		t.Fatalf("precondition violated: %q should be outside the 200-job snapshot", oldStation.ID)
	}

	tt := stillTester(a.View, 1280, 900)
	defer tt.Close()
	tt.Frame()

	// 1. Clicking the station history row loads detail by job ID and opens Job Detail.
	if err := tt.Click("Midnight Synth Radio"); err != nil {
		t.Fatalf("click older failed station row: %v in %q", err, tt.Texts())
	}
	run(func() bool {
		return a.Screen == ScreenAlbum && a.Store.DetailID == oldStation.ID && a.Store.Detail() != nil
	})
	a.Sync()
	tt.Frame()
	if a.Screen != ScreenAlbum || a.Store.DetailID != oldStation.ID || a.Store.Detail() == nil {
		t.Fatalf("clicking older station row failed: screen=%v detailID=%q detail=%v", a.Screen, a.Store.DetailID, a.Store.Detail())
	}
	if !tt.HasText("Midnight Synth Radio") || !tt.HasText("station stream expired") {
		t.Fatalf("station detail missing title/error: %q", tt.Texts())
	}

	// 2. Return to Queue, evict oldStation back out of the snapshot, and verify context menu "Show details".
	a.Back()
	a.Store.ApplySnapshot(client.DownloadList{Total: 250, StatusCounts: domain.JobStatusCounts{Failed: 1, Total: 250}})
	a.Sync()
	tt.Frame()
	if a.Store.Job(oldStation.ID) != nil {
		t.Fatalf("expected %q evicted from snapshot before menu check", oldStation.ID)
	}
	openRowMenuItem(t, tt, "Midnight Synth Radio", locales.RecordMenuShowDetails())
	run(func() bool {
		return a.Screen == ScreenAlbum && a.Store.DetailID == oldStation.ID && a.Store.Detail() != nil
	})
	a.Sync()
	tt.Frame()
	if a.Screen != ScreenAlbum || a.Store.DetailID != oldStation.ID || a.Store.Detail() == nil {
		t.Fatalf("menu Show details on older station failed: screen=%v detailID=%q detail=%v", a.Screen, a.Store.DetailID, a.Store.Detail())
	}
	mu.Lock()
	gotDetailCalls := detailCalls
	mu.Unlock()
	if gotDetailCalls < 2 {
		t.Fatalf("expected GET /downloads/%s on both click and menu open, got %d calls", oldStation.ID, gotDetailCalls)
	}
}
