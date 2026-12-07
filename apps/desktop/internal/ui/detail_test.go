package ui

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// longActivity is a retry line as the backend wrote it before its messages
// got plainer: one long token the column has to break.
const longActivity = `Track 2: retrying — lyrics attempt failed: wrapper /lyrics: Get "http://127.0.0.1:12340/lyrics?adamId=1858184007&storefront=cn&language=zh-Hans-CN": context deadline exceeded`

// detailFixture is a 13-track album under way: finished and skipped tracks,
// two adjacent downloads, one decrypting, one resolving, waiting and failed
// ones, and an activity log with a long retry line.
func detailFixture(now time.Time) *store.Job {
	started := now.Add(-3 * time.Minute)
	j := &store.Job{Job: domain.Job{ID: "job", Type: "album", Status: domain.JobRunning, Title: "Midnight Archive", ArtistName: "The Long Signal",
		TotalItems: 13, CompletedItems: 5, SkippedItems: 1, FailedItems: 1, CreatedAt: started, StartedAt: &started,
		ArtworkBgColor: "2b2350", ArtworkTextColor1: "f4eefc", ArtworkTextColor2: "d9cff0", ArtworkTextColor3: "c4b6e8", ArtworkTextColor4: "b0a2d6"}}
	item := func(i int, st domain.ItemStatus, p domain.ItemProgress) domain.JobItem {
		return domain.JobItem{ID: fmt.Sprintf("it%d", i), Index: i, Title: fmt.Sprintf("Track Number %d", i), Status: st, Progress: p,
			Codec: "alac", BitDepth: 24, SampleRate: 96000}
	}
	done := domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 1, Remuxed: true, Verified: true, Tagged: true, Saved: true}
	for i := 1; i <= 5; i++ {
		it := item(i, domain.ItemCompleted, done)
		it.FileSize = 92_000_000
		j.Items = append(j.Items, it)
	}
	j.Items = append(j.Items,
		item(6, domain.ItemSkipped, domain.ItemProgress{Resolved: true}),
		item(7, domain.ItemDownloading, domain.ItemProgress{Resolved: true, Download: 0.42}),
		item(8, domain.ItemDownloading, domain.ItemProgress{Resolved: true, Download: 0.18}),
		item(9, domain.ItemDecrypting, domain.ItemProgress{Resolved: true, Download: 1, Decrypt: 0.6}),
		item(10, domain.ItemResolving, domain.ItemProgress{}),
		item(11, domain.ItemWaitingDownload, domain.ItemProgress{Resolved: true}),
		item(12, domain.ItemFailed, domain.ItemProgress{Resolved: true}),
		item(13, domain.ItemQueued, domain.ItemProgress{}),
	)
	j.Items[11].StatusMessage = "wrapper /lyrics: context deadline exceeded"
	j.Items[1].Attempt, j.Items[1].MaxAttempts = 2, 3
	j.Activity = []store.Activity{
		{At: now.Add(-5 * time.Second), Text: longActivity, Kind: store.ActivityWarn},
		{At: now.Add(-20 * time.Second), Text: "Track 12 failed — wrapper /lyrics: context deadline exceeded", Kind: store.ActivityFailed},
		{At: now.Add(-40 * time.Second), Text: "Track 5 saved · 92 MB", Kind: store.ActivityDone},
		{At: now.Add(-2 * time.Minute), Text: "Picked ALAC 24/96", Kind: store.ActivityInfo},
		{At: now.Add(-3 * time.Minute), Text: "Found 13 tracks", Kind: store.ActivityInfo},
		{At: now.Add(-3 * time.Minute), Text: "Started", Kind: store.ActivityInfo},
	}
	return j
}

// detailView is the main window's column showing the album screen, without
// the sidebar: the backdrop, the title strip and the page.
func detailView(a *App) func() {
	return func() {
		a.ensureSignals()
		c := ui.Current()
		k := a.tokens()
		applyTheme(k)
		c.Root().Style(s.Background(k.Ground))
		size := c.Size()
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill), s.Background(k.Ground), s.Overflow(s.Clip)).Children(func() {
			paletteBackdrop(k, a.pagePalette(), false).Show()
			ui.Column().Key("content").Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Right(0), s.Bottom(0)).Children(func() {
				ui.Row().Style(s.Height(52))
				ui.Column().Style(s.Grow(1), s.MinHeight(0)).Children(func() { a.albumScreen(k, size.Peek().Width) })
			})
		})
		a.scrollbars()
	}
}

// openFixture puts j in the store, as the feed would, and opens its page.
func openFixture(a *App, j *store.Job) *store.Job {
	a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{j.Job}})
	held := a.Store.Job(j.ID)
	held.Items, held.Activity = j.Items, j.Activity
	a.OpenJob(j.ID)
	return held
}

func newDetailTester(t *testing.T, w, h int) (*App, *store.Job, *ui.Tester) {
	t.Helper()
	a, _ := newTestApp(remoteSettings())
	a.Settings.HideSidebar = true
	j := openFixture(a, detailFixture(time.Now()))
	return a, j, stillTester(detailView(a), float32(w), float32(h))
}

func TestActivityWrapsLongLines(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const w = 1280
	_, _, tt := newDetailTester(t, w, 800)
	r, ok := tt.Find(longActivity)
	if !ok {
		t.Fatalf("no long activity line in %q", tt.Texts())
	}
	// The column's padding and the scroll gutter stay clear.
	if right := r.X + r.W; right > w-20-scrollGutter+0.5 {
		t.Errorf("the line runs to %v, past the column's text edge %v", right, w-20-scrollGutter)
	}
	if r.H < 40 {
		t.Errorf("the line is %v tall: not wrapped", r.H)
	}
}

// A run's page shows its record's row of the queue, so its Delete removes
// the record, as the row's Remove from amdl does; a station run's goes alone.
func TestARunPagesDeleteRemovesItsRecord(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	for _, tc := range []struct {
		job    domain.Job
		button string
		want   string
	}{
		{domain.Job{ID: "r", Type: "album", Status: domain.JobCompleted, Title: "Glass Weather", ResourceKind: domain.ResourceAlbum, ResourceID: "7", CreatedAt: now, FinishedAt: &now},
			"Remove from amdl", "Remove “Glass Weather” from amdl?"},
		{domain.Job{ID: "s", Type: "station", Status: domain.JobCompleted, Title: "Chill Radio", CreatedAt: now, FinishedAt: &now},
			"Delete this download", "Delete “Chill Radio”?"},
	} {
		a, _ := newTestApp(remoteSettings())
		openFixture(a, &store.Job{Job: tc.job})
		tt := ui.NewTester(a.View, 1280, 800)
		tt.Frame()
		if err := tt.Click(tc.button); err != nil {
			t.Fatalf("%s: no %q: %v in %q", tc.job.Type, tc.button, err, tt.Texts())
		}
		tt.Frame()
		if !tt.HasText(tc.want) {
			t.Errorf("%s: no %q in %q", tc.job.Type, tc.want, tt.Texts())
		}
	}
}

// An album downloaded in part opens on the album's page, with its record's
// share and the rest to download, not on the page of the run that holds
// only the songs added by hand ("1 / 1 finished"); a whole album opens on
// its run as before.
func TestAPartAlbumOpensItsRecordsPageNotItsRun(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	now := time.Now()
	for _, tc := range []struct {
		name string
		mark domain.ResourceMark
		part bool
		run  domain.JobStatus
	}{
		{"part, its song's run queued", domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "7", State: domain.RecordNone, TracksWanted: 1, ActiveJobID: "r"}, true, domain.JobQueued},
		{"part", domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "7", State: domain.RecordComplete, TracksDone: 1, TracksWanted: 1}, true, ""},
		{"whole", domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "7", State: domain.RecordComplete, TracksDone: 6, TracksWanted: 6, WantedAll: true}, false, ""},
	} {
		a, _ := newTestApp(remoteSettings())
		run := domain.Job{ID: "r", Type: "album", Status: domain.JobCompleted, Title: "Glass Weather",
			ResourceKind: domain.ResourceAlbum, ResourceID: "7", TotalItems: 1, CreatedAt: now, FinishedAt: &now}
		if tc.run != "" {
			run.Status, run.FinishedAt = tc.run, nil
		}
		a.Store.ApplySnapshot(client.DownloadList{Downloads: []domain.Job{run}})
		mark := tc.mark
		a.OpenAlbum(client.SearchHit{Type: "album", ID: "7", Name: "Glass Weather", URL: "https://music.apple.com/us/album/x/7", TrackCount: 6, Resource: &mark})
		tt := ui.NewTester(a.View, 1280, 800)
		tt.Frame()
		if got := tt.HasText("Remove from amdl") || tt.HasText("Delete this download") || tt.HasText("Cancel"); got == tc.part {
			t.Errorf("%s: the run's page shows %v, want %v: %q", tc.name, got, !tc.part, tt.Texts())
		}
		share := false
		for _, txt := range tt.Texts() {
			share = share || strings.HasSuffix(txt, " / 6")
		}
		if share != tc.part {
			t.Errorf("%s: the share shows %v: %q", tc.name, share, tt.Texts())
		}
		if _, ok := tt.Find("Download the rest of Glass Weather"); ok != tc.part {
			t.Errorf("%s: the rest's button shows %v: %q", tc.name, ok, tt.Texts())
		}
	}
}

// A song's run holds that one song of its album; the album's other songs
// are not waiting with it, whatever else the page knows of them.
func TestASongRunsPageLeavesTheOtherSongsOfItsAlbumOffTheQueue(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Settings.HideSidebar = true
	now := time.Now()
	j := &store.Job{Job: domain.Job{ID: "run", Type: "song", Status: domain.JobRunning, Title: "Two", ArtistName: "Someone",
		ResourceKind: domain.ResourceAlbum, ResourceID: "7", TotalItems: 1, CreatedAt: now, StartedAt: &now},
		Items: []domain.JobItem{{ID: "i2", Index: 1, AdamID: "b", Title: "Two", Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.3}}}}
	openFixture(a, j)
	p := &a.Store.Search.Album
	p.Status, p.Album = store.SearchReady, client.Album{ID: "7", Title: "Album", ArtistName: "Someone", Tracks: []client.AlbumTrack{
		{ID: "a", TrackNumber: 1, Name: "One", DurationMS: 61_000},
		{ID: "b", TrackNumber: 2, Name: "Two", DurationMS: 62_000},
		{ID: "c", TrackNumber: 3, Name: "Three", DurationMS: 63_000},
	}}
	tt := ui.NewTester(detailView(a), 1280, 800)
	tt.Frame()
	if tt.HasText("Waiting") {
		t.Errorf("a song's run shows songs it does not hold as waiting: %q", tt.Texts())
	}
	if !tt.HasText("30%") {
		t.Errorf("the run's own song does not show its progress: %q", tt.Texts())
	}
}

// Activity logs with hundreds of entries are virtualized by ui.List so only the
// visible rows are built per frame.
func TestDetailActivityListVirtualizesManyEvents(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Settings.HideSidebar = true
	now := time.Now()
	j := detailFixture(now)
	j.Activity = make([]store.Activity, 500)
	for i := range j.Activity {
		j.Activity[i] = store.Activity{
			At:   now.Add(-time.Duration(i) * time.Second),
			Text: fmt.Sprintf("Event number %03d", i),
			Kind: store.ActivityInfo,
		}
	}
	openFixture(a, j)
	tt := stillTester(detailView(a), 1280, 800)
	if !tt.HasText("Event number 000") {
		t.Fatalf("first activity row missing: %q", tt.Texts())
	}
	if tt.HasText("Event number 499") {
		t.Errorf("offscreen activity row 499 was built; activity list is not virtualized")
	}
}

// Hiding the window pauses the periodic ServerEvery timer so the hidden app
// does not poll the backend every 15s; showing it resumes polling.
func TestWindowHiddenPausesServerPolling(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	var polls atomic.Int32
	a, run := demoOver(t, map[string]http.HandlerFunc{
		"GET /api/v1/accounts": func(w http.ResponseWriter, _ *http.Request) {
			n := polls.Add(1)
			testkit.Reply(w, http.StatusOK, client.AccountList{
				Accounts: []client.Account{{ID: fmt.Sprintf("a%d", n), Region: "us", Default: true, State: client.AccountActive}},
			})
		},
	})
	now := time.Now()
	a.Store.SetClock(func() time.Time { return now })
	a.Screen = ScreenQueue

	tt := stillTester(a.View, 1280, 800)
	run(func() bool {
		tt.Frame()
		return len(a.Store.Server.Accounts) == 1 && a.Store.Server.Accounts[0].ID == "a1"
	})

	tt.SetWindowHidden(true)
	now = now.Add(2 * store.ServerEvery)
	tt.Advance(2 * store.ServerEvery)
	if got := polls.Load(); got != 1 {
		t.Errorf("hidden window polled accounts %d times over 2*ServerEvery, want 1 total", got)
	}

	tt.SetWindowHidden(false)
	now = now.Add(store.ServerEvery + time.Second)
	tt.Advance(store.ServerEvery + time.Second)
	run(func() bool {
		tt.Frame()
		return len(a.Store.Server.Accounts) == 1 && a.Store.Server.Accounts[0].ID == "a2"
	})
}
