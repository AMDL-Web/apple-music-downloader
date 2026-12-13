package ui

import (
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestQueueClearButtonAndConfirmDialog(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, run := demoApp(t)
	run(func() bool { return a.Store.Loaded && a.Store.QueueCount(1) > 0 })
	a.Go(ScreenQueue)
	tt := stillTester(a.View, 1280, 800)
	tt.SetScale(1)
	for range 10 {
		run(func() bool { return true })
		tt.Frame()
	}
	if _, ok := tt.Find(locales.ActionClear()); !ok {
		t.Fatalf("expected Clear button on Queue bar; texts=%q", tt.Texts())
	}

	doneBefore := a.Store.QueueCount(2)
	if doneBefore == 0 {
		t.Fatalf("demo should seed completed records")
	}

	// Open the Clear popover menu and pick "Clear completed (N)".
	if err := tt.Click(locales.ActionClear()); err != nil {
		t.Fatalf("click Clear: %v", err)
	}
	tt.Frame()
	if err := tt.Click(locales.QueueClearCompletedItem(doneBefore)); err != nil {
		t.Fatalf("click Clear completed menu item: %v (texts=%q)", err, tt.Texts())
	}
	tt.Frame()
	if !tt.HasText(locales.QueueClearCompletedTitle(doneBefore)) {
		t.Fatalf("expected completed clear dialog title; texts=%q", tt.Texts())
	}
	if !tt.HasText(locales.QueueClearHistoryBody()) {
		t.Fatalf("expected disk-files-stay warning copy in dialog")
	}

	// Cancel closes without clearing.
	if err := tt.Click(locales.ActionCancel()); err != nil {
		t.Fatalf("click Cancel: %v", err)
	}
	tt.Frame()
	if a.clearOpen {
		t.Fatalf("Cancel should close clear dialog")
	}

	// Re-open via menu and confirm; demo backend removes completed records.
	if err := tt.Click(locales.ActionClear()); err != nil {
		t.Fatalf("re-open Clear: %v", err)
	}
	tt.Frame()
	if err := tt.Click(locales.QueueClearCompletedItem(doneBefore)); err != nil {
		t.Fatalf("re-pick Clear completed: %v", err)
	}
	tt.Frame()
	if err := tt.Click(locales.QueueClearConfirmCount(doneBefore)); err != nil {
		t.Fatalf("click Confirm: %v", err)
	}
	tt.Frame()
	run(func() bool { return a.Store.QueueCount(2) == 0 })
}

// TestQueueClearAllCollapsesShowcaseSmoothly verifies that clearing all history
// under PageMotion=true smoothly collapses the top hero+recentWall showcase
// over multiple frames instead of snapping the Queue toolbar ~314px in 1 frame.
func TestQueueClearAllCollapsesShowcaseSmoothly(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.Screen = ScreenQueue
	a.Tab = int(store.TabAll)

	now := time.Now()
	t1, t2 := now.Add(-1*time.Minute), now.Add(-2*time.Minute)
	j1 := domain.Job{
		ID: "j1", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "a1",
		Title: "Album One", ArtistName: "Artist", Storefront: "jp",
		ArtworkBgColor: "3050a0", TotalItems: 8, CompletedItems: 8,
		CreatedAt: t1, UpdatedAt: t1, FinishedAt: &t1,
	}
	j2 := domain.Job{
		ID: "j2", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "a2",
		Title: "Album Two", ArtistName: "Artist", Storefront: "jp",
		ArtworkBgColor: "a03050", TotalItems: 10, CompletedItems: 10,
		CreatedAt: t2, UpdatedAt: t2, FinishedAt: &t2,
	}
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Completed: 2, Total: 2},
		Downloads:    []domain.Job{j1, j2},
	})
	rec1 := store.Record{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "a1"}, Name: "Album One", By: "Artist", ResolvedAt: true, ActivityAt: t1}
	rec1.State, rec1.TracksDone, rec1.TracksWanted = domain.RecordComplete, 8, 8
	rec2 := store.Record{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "a2"}, Name: "Album Two", By: "Artist", ResolvedAt: true, ActivityAt: t2}
	rec2.State, rec2.TracksDone, rec2.TracksWanted = domain.RecordComplete, 10, 10
	a.Store.SeedQueue([]store.Record{rec1, rec2})
	a.Sync()

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	t.Cleanup(tt.Close)
	for range 12 {
		tt.Advance(20 * time.Millisecond)
	}

	barBefore, ok := tt.Find(locales.QueueTabAll())
	if !ok {
		t.Fatalf("expected Queue toolbar tab before clear")
	}
	if barBefore.Y < 250 {
		t.Fatalf("expected showcase above Queue toolbar before clear, got tab Y=%.1f", barBefore.Y)
	}

	// Atomically clear all history (matching ClearHistory / batched SSE).
	a.Store.ApplySnapshot(client.DownloadList{})
	a.Store.SeedQueue(nil)
	a.Sync()

	// Mid-collapse frames must step smoothly between barBefore.Y and settled Y.
	tt.Advance(40 * time.Millisecond)
	barMid, ok := tt.Find(locales.QueueTabAll())
	if !ok {
		t.Fatalf("expected Queue toolbar tab mid-collapse")
	}

	// Settle completely.
	for range 25 {
		tt.Advance(20 * time.Millisecond)
	}
	barAfter, ok := tt.Find(locales.QueueTabAll())
	if !ok {
		t.Fatalf("expected Queue toolbar tab after collapse")
	}
	if barAfter.Y >= barBefore.Y-150 {
		t.Fatalf("expected toolbar to move up after clearing showcase: before=%.1f after=%.1f", barBefore.Y, barAfter.Y)
	}
	if !(barMid.Y < barBefore.Y-10 && barMid.Y > barAfter.Y+10) {
		t.Fatalf("expected smooth intermediate collapse Y at +40ms: before=%.1f mid=%.1f after=%.1f", barBefore.Y, barMid.Y, barAfter.Y)
	}
}

// TestQueueCompletionHandoffNoHeroFlashOrYoyoBounce verifies that when a
// running download finishes while another queued job starts 16ms later:
//  1. The Queue toolbar Y stays constant (0px shift between hero and latestHero).
//  2. The 16ms handoff gap does not flash latestHero ("Latest download").
//  3. Existing earlier completed rows below do not drop down +65px (yoyo bounce).
func TestQueueCompletionHandoffNoHeroFlashOrYoyoBounce(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.Screen = ScreenQueue
	a.Tab = int(store.TabAll)

	now := time.Now()
	tOld := now.Add(-5 * time.Minute)
	order0 := int64(0)
	runJob := domain.Job{
		ID: "j-run", Type: "album", Status: domain.JobRunning,
		ResourceKind: domain.ResourceAlbum, ResourceID: "a-run",
		Title: "Running Album", ArtistName: "Artist", Storefront: "jp",
		ArtworkBgColor: "3060c0", TotalItems: 10, CompletedItems: 9,
		CreatedAt: now, UpdatedAt: now,
	}
	queuedJob := domain.Job{
		ID: "j-q", Type: "album", Status: domain.JobQueued,
		ResourceKind: domain.ResourceAlbum, ResourceID: "a-q",
		Title: "Queued Album", ArtistName: "Artist", Storefront: "jp",
		ArtworkBgColor: "30a060", TotalItems: 8, QueueOrder: &order0,
		CreatedAt: now.Add(time.Second), UpdatedAt: now.Add(time.Second),
	}
	oldJob := domain.Job{
		ID: "j-old", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "a-old",
		Title: "Earlier Album", ArtistName: "Artist", Storefront: "jp",
		ArtworkBgColor: "a03050", TotalItems: 6, CompletedItems: 6,
		CreatedAt: tOld, UpdatedAt: tOld, FinishedAt: &tOld,
	}
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Queued: 1, Completed: 1, Total: 3},
		Downloads:    []domain.Job{runJob, queuedJob, oldJob},
	})
	oldRec := store.Record{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "a-old"}, Name: "Earlier Album", By: "Artist", ResolvedAt: true, ActivityAt: tOld}
	oldRec.State, oldRec.TracksDone, oldRec.TracksWanted = domain.RecordComplete, 6, 6
	a.Store.SeedQueue([]store.Record{oldRec})
	a.Sync()

	tt := ui.NewTester(a.View, 1280, 900)
	tt.SetScale(1)
	tt.SetDark(true)
	t.Cleanup(tt.Close)
	for range 15 {
		tt.Advance(20 * time.Millisecond)
	}

	bar0, ok := tt.Find(locales.QueueTabAll())
	if !ok {
		t.Fatal("missing Queue toolbar before finish")
	}
	earlierRow0, ok := tt.Find("Earlier Album")
	if !ok {
		t.Fatal("missing Earlier Album row before finish")
	}

	// Step 1: Running job completes 16ms before the queued job is marked running.
	finAt := now.Add(2 * time.Second)
	runDone := runJob
	runDone.Status = domain.JobCompleted
	runDone.CompletedItems = 10
	runDone.FinishedAt = &finAt
	runDone.UpdatedAt = finAt
	a.Store.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &runDone,
		StatusCounts: domain.JobStatusCounts{Queued: 1, Completed: 2, Total: 3},
	})
	doneRec := store.Record{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "a-run"}, Name: "Running Album", By: "Artist", ResolvedAt: true, ActivityAt: finAt}
	doneRec.State, doneRec.TracksDone, doneRec.TracksWanted = domain.RecordComplete, 10, 10
	a.Store.SeedQueue([]store.Record{doneRec, oldRec})
	a.Sync()

	tt.Advance(16 * time.Millisecond)

	// During the 16ms handoff gap, latestHero must NOT flash and toolbar Y must not shift.
	if a.effectiveNowJob() == nil {
		t.Fatal("expected effectiveNowJob handoff hold during 16ms queued promotion gap")
	}
	if barGap, ok := tt.Find(locales.QueueTabAll()); !ok || math.Abs(float64(barGap.Y-bar0.Y)) > 0.5 {
		t.Fatalf("toolbar Y jumped during handoff gap: before=%.1f gap=%.1f", bar0.Y, barGap.Y)
	}
	if rGap, ok := tt.Find("Earlier Album"); ok && rGap.Y > earlierRow0.Y+8 {
		t.Fatalf("Earlier Album dropped down on completion (yoyo bounce): before=%.1f gap=%.1f", earlierRow0.Y, rGap.Y)
	}

	// Step 2: Queued job promotes to running 16ms later.
	qRunning := queuedJob
	qRunning.Status = domain.JobRunning
	qRunning.QueueOrder = nil
	qRunning.UpdatedAt = finAt.Add(16 * time.Millisecond)
	a.Store.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &qRunning,
		StatusCounts: domain.JobStatusCounts{Running: 1, Completed: 2, Total: 3},
	})
	a.Sync()

	// Advance through the slide animation and verify zero toolbar jitter and zero downward yoyo.
	for i := range 20 {
		tt.Advance(16 * time.Millisecond)
		if bar, ok := tt.Find(locales.QueueTabAll()); !ok || math.Abs(float64(bar.Y-bar0.Y)) > 0.5 {
			t.Fatalf("frame %d: toolbar Y drifted: before=%.1f now=%.1f", i, bar0.Y, bar.Y)
		}
		if r, ok := tt.Find("Earlier Album"); ok && r.Y > earlierRow0.Y+8 {
			t.Fatalf("frame %d: Earlier Album dropped down (yoyo bounce): before=%.1f now=%.1f", i, earlierRow0.Y, r.Y)
		}
	}

	// Step 3: Last running job completes -> latestHero must keep exact same toolbar Y (0px shift).
	finAt2 := finAt.Add(time.Second)
	qDone := qRunning
	qDone.Status = domain.JobCompleted
	qDone.CompletedItems = 8
	qDone.FinishedAt = &finAt2
	qDone.UpdatedAt = finAt2
	a.Store.ApplyMessage(domain.DownloadFeedMessage{
		Type:         "download_upserted",
		Job:          &qDone,
		StatusCounts: domain.JobStatusCounts{Completed: 3, Total: 3},
	})
	doneRec2 := store.Record{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "a-q"}, Name: "Queued Album", By: "Artist", ResolvedAt: true, ActivityAt: finAt2}
	doneRec2.State, doneRec2.TracksDone, doneRec2.TracksWanted = domain.RecordComplete, 8, 8
	a.Store.SeedQueue([]store.Record{doneRec2, doneRec, oldRec})
	a.Sync()

	for i := range 20 {
		tt.Advance(16 * time.Millisecond)
		if bar, ok := tt.Find(locales.QueueTabAll()); !ok || math.Abs(float64(bar.Y-bar0.Y)) > 0.5 {
			t.Fatalf("after last finish frame %d: toolbar Y drifted: before=%.1f now=%.1f", i, bar0.Y, bar.Y)
		}
	}
}
