package ui

import (
	"image"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/widgets"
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

	// Start on Done so Clear All also exercises resetting back to TabAll.
	a.Tab = int(store.TabDone)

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

	// Mid-collapse: showcase + toolbar collapse smoothly together, so the
	// centered empty state enters below its final centered Y and glides upward.
	tt.Advance(60 * time.Millisecond)
	emptyMid, ok := tt.Find(locales.StateNothingDownloading())
	if !ok {
		t.Fatalf("expected empty state mid-collapse")
	}

	// Settle completely.
	for range 25 {
		tt.Advance(20 * time.Millisecond)
	}
	if _, ok := tt.Find(locales.QueueTabAll()); ok {
		t.Fatalf("expected Queue filter capsule to hide when queue is completely empty")
	}
	emptyAfter, ok := tt.Find(locales.StateNothingDownloading())
	if !ok {
		t.Fatalf("expected empty state after collapse")
	}
	if _, ok := tt.Find(locales.StateNewDownload()); !ok {
		t.Fatalf("expected New download action on empty queue after clearing from Done")
	}
	if !(emptyMid.Y > emptyAfter.Y+20) {
		t.Fatalf("expected smooth upward glide of empty state during header collapse: mid=%.1f after=%.1f", emptyMid.Y, emptyAfter.Y)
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
	// The recent wall repeats the same album name above the toolbar.
	earlierRow := func() ui.Rect {
		t.Helper()
		for _, src := range a.fly.sources {
			if src.part == partCover && src.from == a.recordFrom(oldRec.Ref) && src.el.Valid() {
				if r := src.el.Bounds(); r.W > 0 && r.H > 0 {
					return r
				}
			}
		}
		t.Fatal("missing Earlier Album queue row")
		return ui.Rect{}
	}
	checkHero := func(want domain.Job) {
		t.Helper()
		b, ok := tt.AccessByRole(ui.RoleButton, locales.TileOpenItem(want.Title))
		if !ok || b.Offscreen || b.Bounds.W <= 0 || b.Bounds.H <= 0 || !a.queueHeroCoverEl.Valid() || b.Bounds != a.queueHeroCoverEl.Bounds() {
			t.Fatalf("expected hero cover for %q, got %v (found=%v)", want.Title, b.Bounds, ok)
		}
	}
	checkHero(runJob)
	heldCover := a.queueHeroCoverEl
	earlierRow0 := earlierRow()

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
	if j := a.effectiveNowJob(); j == nil || j.ID != runJob.ID {
		t.Fatal("expected running album to hold during queued promotion gap")
	}
	checkHero(runJob)
	if a.queueHeroCoverEl != heldCover {
		t.Fatal("running cover was replaced during the promotion gap")
	}
	if barGap, ok := tt.Find(locales.QueueTabAll()); !ok || math.Abs(float64(barGap.Y-bar0.Y)) > 0.5 {
		t.Fatalf("toolbar Y jumped during handoff gap: before=%.1f gap=%.1f", bar0.Y, barGap.Y)
	}
	if rGap := earlierRow(); rGap.Y > earlierRow0.Y+8 {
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
		if r := earlierRow(); r.Y > earlierRow0.Y+8 {
			t.Fatalf("frame %d: Earlier Album dropped down (yoyo bounce): before=%.1f now=%.1f", i, earlierRow0.Y, r.Y)
		}
	}
	if j := a.effectiveNowJob(); j == nil || j.ID != queuedJob.ID {
		t.Fatal("queued job did not take over")
	}
	checkHero(queuedJob)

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
	if a.effectiveNowJob() != nil || !tt.HasText(strings.ToUpper(latestKicker(a.Store.Job(qDone.ID)))) {
		t.Fatal("queue did not switch to the latest completed download")
	}
	checkHero(qDone)
}

// The queue feather can span just a few levels on a muted cover. Even where
// individual pixels round to the same byte, the row mean should follow the
// fade instead of jumping from one whole level to the next.
func TestQueueFeatherKeepsFractionalLevels(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const width = 128
	for _, theme := range []*Tokens{&DarkTokens, &LightTokens} {
		ground := theme.Ground
		delta := 8
		if !theme.Dark {
			delta = -8
		}
		bg := style.RGB(ground.R, ground.G, uint8(int(ground.B)+delta))
		tt := stillTester(func() {
			ui.Current().SetThemes(lightThemeRef, darkThemeRef)
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(bg)).Children(func() {
				ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Draw(widgets.GroundFeather(adaptiveInk.Ground))
			})
		}, width, queueGroundFeatherH)
		t.Cleanup(tt.Close)
		tt.SetScale(1)
		tt.SetDark(theme.Dark)
		tt.Frame()
		img := testImage(t, tt)
		for y := range int(queueGroundFeatherH) {
			sum := 0
			for x := range width {
				sum += int(img.RGBAAt(x, y).B)
			}
			u := (float64(y) + 0.5) / float64(queueGroundFeatherH)
			fade := u * u * u * (10 - 15*u + 6*u*u)
			want := float64(ground.B) + float64(delta)*(1-fade)
			if diff := float64(sum)/width - want; math.Abs(diff) > 0.1 {
				t.Errorf("dark=%v: queue feather row %d mean off by %.3f levels", theme.Dark, y, diff)
				break
			}
		}
	}
}

// TestQueueEmptyTabBelowHeroHasNoBackdropCutSeam verifies that switching to an
// empty filter tab (e.g. Active 0 or Failed 0) while a vibrant hero backdrop
// sits above leaves zero leaked backdrop glow below the Queue toolbar and a
// smooth gradient across the toolbar's upper edge.
func TestQueueEmptyTabBelowHeroHasNoBackdropCutSeam(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = false
	a.FlatBackdrop = false
	a.Screen = ScreenQueue
	a.Tab = int(store.TabActive)

	now := time.Now()
	t1, t2 := now.Add(-1*time.Minute), now.Add(-2*time.Minute)
	j1 := domain.Job{
		ID: "j1", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "a1",
		Title: "Album One", ArtistName: "Artist", Storefront: "jp",
		ArtworkBgColor: "2868d8", TotalItems: 8, CompletedItems: 8,
		CreatedAt: t1, UpdatedAt: t1, FinishedAt: &t1,
	}
	j2 := domain.Job{
		ID: "j2", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "a2",
		Title: "Album Two", ArtistName: "Artist", Storefront: "jp",
		ArtworkBgColor: "4080e0", TotalItems: 10, CompletedItems: 10,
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

	tt := stillTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	t.Cleanup(tt.Close)
	for range 20 {
		tt.Advance(25 * time.Millisecond)
	}

	bar, ok := tt.Find(locales.QueueTabAll())
	if !ok {
		t.Fatalf("expected Queue toolbar tab")
	}
	img := testImage(t, tt)
	// Sample an open background column to the right of the tab pills and left
	// of the Clear button, plus one right below the Queue title on the left.
	ground := img.RGBAAt(900, 760)
	barBottom := int(math.Ceil(float64(bar.Y + bar.H + 10)))

	// 1. Below the toolbar (barBottom .. 560, where the 560-DIP backdrop still
	//    extends behind queue-stage), every background pixel must match Ground
	//    with zero leaked backdrop glow seam.
	for _, x := range []int{250, 520, 860} {
		for y := barBottom + 2; y <= 560; y += 6 {
			px := img.RGBAAt(x, y)
			dr := absInt(int(px.R) - int(ground.R))
			dg := absInt(int(px.G) - int(ground.G))
			db := absInt(int(px.B) - int(ground.B))
			if dr > 2 || dg > 2 || db > 2 {
				t.Fatalf("backdrop glow leaked below toolbar at (%d,%d): got rgb(%d,%d,%d), ground rgb(%d,%d,%d) (barBottom=%d)",
					x, y, px.R, px.G, px.B, ground.R, ground.G, ground.B, barBottom)
			}
		}
	}

	// 2. Along the open column x=860 across the 160-DIP feather down to
	//    barBottom, adjacent 2px rows must have no sudden step/crease (> 3/255).
	prev := img.RGBAAt(860, barBottom-int(queueGroundFeatherH))
	for y := barBottom - int(queueGroundFeatherH) + 2; y <= barBottom+4; y += 2 {
		cur := img.RGBAAt(860, y)
		step := max(absInt(int(cur.R)-int(prev.R)), max(absInt(int(cur.G)-int(prev.G)), absInt(int(cur.B)-int(prev.B))))
		if step > 3 {
			t.Fatalf("abrupt gradient step at y=%d (barBottom=%d): prev=rgb(%d,%d,%d) cur=rgb(%d,%d,%d)",
				y, barBottom, prev.R, prev.G, prev.B, cur.R, cur.G, cur.B)
		}
		prev = cur
	}
}

// TestHomeToEmptyQueueHasNoTopBarBackdropSeam reproduces the sharp horizontal
// seam at the titleBar bottom (y=52) when switching from a lit Home screen
// (e.g. search results with an album palette) to an empty Queue screen.
// Without a hero showcase, queue-stage must stay transparent so the fading
// backdrop dissolves smoothly across the full 560-DIP height instead of being
// clipped below the 52-DIP title bar.
func TestHomeToEmptyQueueHasNoTopBarBackdropSeam(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, tc := range []struct {
		name string
		dark bool
		bg   string
	}{
		{name: "dark", dark: true, bg: "d8dce4"},
		{name: "light", dark: false, bg: "2868d8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			if tc.dark {
				a.Theme = "dark"
			} else {
				a.Theme = "light"
			}
			a.PageMotion = true
			a.FlatBackdrop = false
			a.Screen = ScreenHome
			a.Store.Loaded = true
			a.Store.SeedQueue(nil)
			a.Store.SetOmniText("mygo")
			a.Store.WantSearch("mygo")
			a.Store.Search.Status = store.SearchReady
			a.Store.Search.Result = &client.SearchResult{
				Albums: &client.HitGroup{Items: []client.SearchHit{{
					ID: "a1", Type: "album", Name: "Album One",
					ArtistName: "Artist", ArtworkBgColor: tc.bg,
				}}},
			}
			a.Sync()

			tt := ui.NewTester(a.View, 1280, 800)
			tt.SetScale(1)
			tt.SetDark(tc.dark)
			t.Cleanup(tt.Close)
			for range 12 {
				tt.Advance(20 * time.Millisecond)
			}

			if a.Screen != ScreenHome || !tt.HasText("Album One") {
				t.Fatal("expected home search results before leaving")
			}
			a.Go(ScreenQueue)
			a.Sync()

			// Sample across the 52-DIP titleBar -> empty queue-stage boundary
			// throughout the backdrop fade-out. Adjacent vertical pixels must
			// follow the smooth Gaussian disc without a hard horizontal step.
			var frames [25]*image.RGBA
			for frame := range frames {
				tt.Advance(16 * time.Millisecond)
				if a.Screen != ScreenQueue || !tt.HasText(locales.StateNothingDownloading()) {
					t.Fatalf("frame %d: expected the empty queue, got %q", frame, tt.Texts())
				}
				frames[frame] = captureForPixelCheck(t, tt, image.Rect(400, 49, 621, 56))
			}
			t.Run("seam-pixels", func(t *testing.T) {
				skipHeadlessPixelProbe(t)
				for frame, img := range frames {
					for _, x := range []int{400, 620} {
						above := img.RGBAAt(x, 49)
						below := img.RGBAAt(x, 55)
						step := max(absInt(int(above.R)-int(below.R)),
							max(absInt(int(above.G)-int(below.G)), absInt(int(above.B)-int(below.B))))
						if step > 3 {
							t.Fatalf("frame %d (%s) at x=%d: sharp horizontal seam across titleBar/queue-stage boundary (y=49 rgb=%d,%d,%d vs y=55 rgb=%d,%d,%d, step=%d)",
								frame, tc.name, x, above.R, above.G, above.B, below.R, below.G, below.B, step)
						}
					}
				}
			})
		})
	}
}

// TestQueueClearAllHasNoTitleBarBackdropSeam verifies that clearing all items
// from a hero-lit Queue screen dissolves the header Ground mask in lockstep
// with the collapsing header so no hard horizontal seam appears at y=52 while
// the hero backdrop finishes fading out.
func TestQueueClearAllHasNoTitleBarBackdropSeam(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = false
	a.Screen = ScreenQueue
	a.Tab = int(store.TabAll)

	now := time.Now()
	t1 := now.Add(-1 * time.Minute)
	j1 := domain.Job{
		ID: "j1", Type: "album", Status: domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum, ResourceID: "a1",
		Title: "Album One", ArtistName: "Artist", Storefront: "jp",
		ArtworkBgColor: "2868d8", TotalItems: 8, CompletedItems: 8,
		CreatedAt: t1, UpdatedAt: t1, FinishedAt: &t1,
	}
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Completed: 1, Total: 1},
		Downloads:    []domain.Job{j1},
	})
	rec1 := store.Record{Ref: domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "a1"}, Name: "Album One", By: "Artist", ResolvedAt: true, ActivityAt: t1}
	rec1.State, rec1.TracksDone, rec1.TracksWanted = domain.RecordComplete, 8, 8
	a.Store.SeedQueue([]store.Record{rec1})
	a.Sync()

	tt := ui.NewTester(a.View, 1280, 800)
	tt.SetScale(1)
	tt.SetDark(true)
	t.Cleanup(tt.Close)
	for range 15 {
		tt.Advance(20 * time.Millisecond)
	}

	// Clear All -> header collapses (220ms) while backdrop eases out (~450ms).
	a.Store.ApplySnapshot(client.DownloadList{})
	a.Store.SeedQueue(nil)
	a.Sync()

	for frame := range 35 {
		tt.Advance(16 * time.Millisecond)
		img := testImage(t, tt)
		// x=1020 is an open background column clear of latestHero's cover and
		// copy; once the header finishes collapsing (frame >= 15, ~240ms),
		// x=400 is also bare background over the fading backdrop.
		xs := []int{1020}
		if frame >= 15 {
			xs = append(xs, 400)
		}
		for _, x := range xs {
			above := img.RGBAAt(x, 49)
			below := img.RGBAAt(x, 55)
			step := max(absInt(int(above.R)-int(below.R)),
				max(absInt(int(above.G)-int(below.G)), absInt(int(above.B)-int(below.B))))
			if step > 3 {
				t.Fatalf("frame %d at x=%d: sharp seam at y=52 during Clear All (y=49 rgb=%d,%d,%d vs y=55 rgb=%d,%d,%d, step=%d)",
					frame, x, above.R, above.G, above.B, below.R, below.G, below.B, step)
			}
		}
	}
}
