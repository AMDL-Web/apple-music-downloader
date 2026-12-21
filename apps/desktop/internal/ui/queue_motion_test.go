package ui

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

func queueMotionFixture(t *testing.T) (*App, *ui.Tester, string, string) {
	t.Helper()
	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.EdgeFades = false
	a.Screen = ScreenQueue
	a.Tab = int(store.TabAll)

	now := time.Now()
	runJob := domain.Job{
		ID: "j-run", Type: "album", Status: domain.JobRunning,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-run",
		Title: "Active Motion Album", ArtistName: "Aimer", Storefront: "jp",
		ArtworkBgColor: "3050a0", TotalItems: 10, CompletedItems: 5,
		CreatedAt: now, UpdatedAt: now,
	}
	downloads := []domain.Job{runJob}
	recs := make([]store.Record, 0, 8)
	for i := range 8 {
		at := now.Add(-time.Duration(i+1) * time.Minute)
		id := fmt.Sprintf("alb-done-%d", i+1)
		title := fmt.Sprintf("Completed Motion Album %d", i+1)
		downloads = append(downloads, domain.Job{
			ID: fmt.Sprintf("j-done-%d", i+1), Type: "album", Status: domain.JobCompleted,
			ResourceKind: domain.ResourceAlbum, ResourceID: id,
			Title: title, ArtistName: "MyGO!!!!!", Storefront: "jp",
			ArtworkBgColor: "283048", TotalItems: 8, CompletedItems: 8,
			CreatedAt: at, UpdatedAt: at, FinishedAt: &at,
		})
		r := store.Record{
			Ref:        domain.ResourceRef{Kind: domain.ResourceAlbum, ID: id},
			Name:       title,
			By:         "MyGO!!!!!",
			ResolvedAt: true,
			Catalog:    domain.CatalogOK,
			ActivityAt: at,
		}
		r.State, r.TracksDone, r.TracksWanted, r.WantedAll = domain.RecordComplete, 8, 8, true
		recs = append(recs, r)
	}
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Running: 1, Completed: len(recs), Total: len(downloads)},
		Downloads:    downloads,
	})
	a.Store.SeedQueue(recs)
	a.Sync()

	tt := ui.NewTester(a.View, 1280, 900)
	tt.SetScale(1)
	tt.SetDark(true)
	t.Cleanup(tt.Close)
	for range 12 {
		tt.Advance(20 * time.Millisecond)
	}
	return a, tt, runJob.Title, recs[0].Name
}

func queueRowBounds(t *testing.T, a *App, key string) ui.Rect {
	t.Helper()
	el, ok := a.qf.rowEls[key]
	if !ok || !el.Valid() {
		t.Fatalf("missing mounted queue row %q (keys=%v)", key, mapKeys(a.qf.rowEls))
	}
	return el.Bounds()
}

func mapKeys(m map[string]ui.Element) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// TestQueueFilterCapsuleOverviewGlideVsSubtabStageSwitch verifies that Queue's
// filter capsule mirrors Search's two distinct motion paths:
//   - All <-> Subtab list switches keep the stage mounted (no stageGen remount,
//     no horizontal slide) so shared rows glide smoothly vertically while
//     departing visible items dissolve with blur in one viewport layer;
//   - Subtab <-> Subtab switches remount the stage with directional blur-out +
//     55 ms delayed crisp slide-in (stageSlideDir = ±1), preventing crisp
//     double-ghosting overlap;
//   - All <-> empty subset dissolves in place with stageSlideDir = 0.
func TestQueueFilterCapsuleOverviewGlideVsSubtabStageSwitch(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, activeTitle, doneTitle := queueMotionFixture(t)

	tabActiveLabel := locales.QueueTabActive("1")
	tabDoneLabel := locales.QueueTabDone("8")
	tabFailedLabel := locales.QueueTabFailed("0")
	const upNextKey = "up-next"
	const doneKey = "rec:album:alb-done-1"

	allActiveRect := queueRowBounds(t, a, upNextKey)
	allDoneRect := queueRowBounds(t, a, doneKey)
	if allDoneRect.Y <= allActiveRect.Y+60 {
		t.Fatalf("expected %q below %q in All: upNext=%.1f done=%.1f", doneTitle, activeTitle, allActiveRect.Y, allDoneRect.Y)
	}
	initialGen := a.qf.stageGen
	initialAllImg := captureFrameForPixelCheck(t, tt)

	// 1. All -> Done: shared completed rows glide UP while Up next + Earlier
	// dissolve smoothly behind them via the single-layer departing blur ghost.
	if err := tt.Click(tabDoneLabel); err != nil {
		t.Fatalf("click Done: %v", err)
	}
	adFirstFrameImg := captureFrameForPixelCheck(t, tt)
	if a.qf.stageGen != initialGen {
		t.Fatalf("All -> Done remounted stageGen (%d -> %d)", initialGen, a.qf.stageGen)
	}
	if a.qf.stageSlideDir != 0 {
		t.Fatalf("All -> Done set horizontal slideDir = %d, want 0", a.qf.stageSlideDir)
	}
	if !a.qf.glide.active {
		t.Fatalf("All -> Done did not activate overview glide")
	}
	var midUpY float32
	for frame := range 35 {
		tt.Advance(16 * time.Millisecond)
		if frame == 2 {
			midUpY = queueRowBounds(t, a, doneKey).Y
		}
	}
	settledDoneImg := captureFrameForPixelCheck(t, tt)
	settledDoneRect := queueRowBounds(t, a, doneKey)
	if settledDoneRect.Y >= allDoneRect.Y-80 {
		t.Fatalf("All -> Done did not move %q up: all=%.1f done=%.1f", doneTitle, allDoneRect.Y, settledDoneRect.Y)
	}
	if midUpY <= settledDoneRect.Y+10 || midUpY >= allDoneRect.Y-1 {
		t.Fatalf("All -> Done did not glide smoothly up: frame2=%.1f all=%.1f done=%.1f", midUpY, allDoneRect.Y, settledDoneRect.Y)
	}
	// Verify departing Up next was mid-dissolve on frame 1 (not popped out at 0 ms).
	t.Run("all-to-done-pixels", func(t *testing.T) {
		skipHeadlessPixelProbe(t)
		initUpNextDiff := rectMeanAbsDiff(t, initialAllImg, settledDoneImg, allActiveRect)
		firstUpNextDiff := rectMeanAbsDiff(t, adFirstFrameImg, settledDoneImg, allActiveRect)
		if initUpNextDiff <= 1 || (firstUpNextDiff < 1.5 || firstUpNextDiff >= initUpNextDiff*0.98) {
			t.Fatalf("All -> Done frame 1: departing Up next diff=%.2f (init=%.2f), expected smooth blur+fade exit", firstUpNextDiff, initUpNextDiff)
		}
	})
	if a.qf.ghost != nil {
		t.Fatalf("All -> Done departing ghost leaked after settle")
	}

	// 2. Done -> Active (Subtab <-> Subtab): directional stage remount (dir = -1)
	// with smooth blur-out on Done and 55 ms delayed crisp slide-in on Active.
	if err := tt.Click(tabActiveLabel); err != nil {
		t.Fatalf("click Active from Done: %v", err)
	}
	daFirstFrameImg := captureFrameForPixelCheck(t, tt)
	if a.qf.stageGen != initialGen+1 {
		t.Fatalf("Done -> Active stageGen = %d, want %d", a.qf.stageGen, initialGen+1)
	}
	if a.qf.stageSlideDir != -1 {
		t.Fatalf("Done -> Active slideDir = %d, want -1", a.qf.stageSlideDir)
	}
	if a.qf.glide.active {
		t.Fatalf("Done -> Active left overview glide active")
	}
	for range 30 {
		tt.Advance(16 * time.Millisecond)
	}
	settledActiveImg := captureFrameForPixelCheck(t, tt)
	if _, stillThere := a.qf.rowEls[doneKey]; stillThere {
		t.Fatalf("Done -> Active: outgoing %q still mounted after settle", doneTitle)
	}
	activeInActiveTab := queueRowBounds(t, a, upNextKey)
	// Verify Done stage was mid-fade-out on frame 1 (using a lower row band
	// that Active does not occupy so we measure pure departing Done pixels).
	lowerDoneBand := ui.Rect{X: settledDoneRect.X, Y: settledDoneRect.Y + 180, W: settledDoneRect.W, H: 60}
	t.Run("done-to-active-pixels", func(t *testing.T) {
		skipHeadlessPixelProbe(t)
		initSubtabDiff := rectMeanAbsDiff(t, settledDoneImg, settledActiveImg, lowerDoneBand)
		firstSubtabDiff := rectMeanAbsDiff(t, daFirstFrameImg, settledActiveImg, lowerDoneBand)
		if initSubtabDiff <= 1 || (firstSubtabDiff < 1.0 || firstSubtabDiff >= initSubtabDiff*0.98) {
			t.Fatalf("Done -> Active frame 1: departing Done diff=%.2f (init=%.2f), expected smooth blur+slide exit", firstSubtabDiff, initSubtabDiff)
		}
	})

	// 3. Active -> Done (Subtab <-> Subtab): reverse direction (dir = +1).
	if err := tt.Click(tabDoneLabel); err != nil {
		t.Fatalf("click Done from Active: %v", err)
	}
	if a.qf.stageGen != initialGen+2 {
		t.Fatalf("Active -> Done stageGen = %d, want %d", a.qf.stageGen, initialGen+2)
	}
	if a.qf.stageSlideDir != 1 {
		t.Fatalf("Active -> Done slideDir = %d, want +1", a.qf.stageSlideDir)
	}
	for range 30 {
		tt.Advance(16 * time.Millisecond)
	}
	genOnDone := a.qf.stageGen

	// 4. Done -> All: shared completed rows glide smoothly DOWN while Up next
	// and Earlier re-enter cleanly above them without remounting stageGen.
	if err := tt.Click(locales.QueueTabAll()); err != nil {
		t.Fatalf("click All from Done: %v", err)
	}
	if a.qf.stageGen != genOnDone {
		t.Fatalf("Done -> All remounted stageGen (%d -> %d)", genOnDone, a.qf.stageGen)
	}
	if a.qf.stageSlideDir != 0 {
		t.Fatalf("Done -> All set horizontal slideDir = %d, want 0", a.qf.stageSlideDir)
	}
	var midDownY float32
	for frame := range 35 {
		tt.Advance(16 * time.Millisecond)
		if frame == 2 {
			midDownY = queueRowBounds(t, a, doneKey).Y
		}
	}
	returnedDoneRect := queueRowBounds(t, a, doneKey)
	if math.Abs(float64(returnedDoneRect.Y-allDoneRect.Y)) > 1.5 {
		t.Fatalf("Done -> All settled Y=%.1f, want %.1f", returnedDoneRect.Y, allDoneRect.Y)
	}
	if midDownY <= settledDoneRect.Y+1 || midDownY >= allDoneRect.Y-10 {
		t.Fatalf("Done -> All did not glide smoothly down: frame2=%.1f done=%.1f all=%.1f", midDownY, settledDoneRect.Y, allDoneRect.Y)
	}
	if r := queueRowBounds(t, a, upNextKey); math.Abs(float64(r.Y-allActiveRect.Y)) > 1.5 {
		t.Fatalf("Done -> All Up next settled Y=%.1f, want %.1f", r.Y, allActiveRect.Y)
	}

	// 5. All -> Active: Up next stays anchored at the exact same Y (0px jump)
	// while Earlier + completed rows blur-fade out below.
	if err := tt.Click(tabActiveLabel); err != nil {
		t.Fatalf("click Active from All: %v", err)
	}
	if a.qf.stageGen != genOnDone {
		t.Fatalf("All -> Active remounted stageGen (%d -> %d)", genOnDone, a.qf.stageGen)
	}
	for frame := range 25 {
		tt.Advance(16 * time.Millisecond)
		r := queueRowBounds(t, a, upNextKey)
		if math.Abs(float64(r.Y-activeInActiveTab.Y)) > 1.0 {
			t.Fatalf("All -> Active frame %d: Up next jumped to Y=%.1f (want %.1f)", frame, r.Y, activeInActiveTab.Y)
		}
	}

	// 6. Active -> All: Up next stays anchored while Earlier + rows fade back in.
	if err := tt.Click(locales.QueueTabAll()); err != nil {
		t.Fatalf("click All from Active: %v", err)
	}
	if a.qf.stageGen != genOnDone {
		t.Fatalf("Active -> All remounted stageGen (%d -> %d)", genOnDone, a.qf.stageGen)
	}
	for range 25 {
		tt.Advance(16 * time.Millisecond)
	}
	_ = queueRowBounds(t, a, doneKey)

	// 7. All -> Failed (empty): in-place cross-dissolve with NO horizontal slide.
	if err := tt.Click(tabFailedLabel); err != nil {
		t.Fatalf("click Failed (empty) from All: %v", err)
	}
	if a.qf.stageSlideDir != 0 {
		t.Fatalf("All -> Failed (empty) slideDir = %d, want 0", a.qf.stageSlideDir)
	}
	if !a.qf.stageFadeIn {
		t.Fatalf("All -> Failed (empty) expected stageFadeIn=true")
	}
	for range 25 {
		tt.Advance(16 * time.Millisecond)
	}
	if len(a.qf.rowEls) != 0 {
		t.Fatalf("All -> Failed (empty): stale rows still mounted after settle: %v", mapKeys(a.qf.rowEls))
	}

	// 8. Failed (empty) -> Done (Subtab <-> Subtab): directional slide (dir = -1).
	if err := tt.Click(tabDoneLabel); err != nil {
		t.Fatalf("click Done from Failed: %v", err)
	}
	if a.qf.stageSlideDir != -1 {
		t.Fatalf("Failed -> Done slideDir = %d, want -1", a.qf.stageSlideDir)
	}
	for range 30 {
		tt.Advance(16 * time.Millisecond)
	}
	_ = queueRowBounds(t, a, doneKey)
}

func TestQueueFilterCapsuleSlowMotionAndReduceMotion(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, tt, _, doneTitle := queueMotionFixture(t)
	tabDoneLabel := locales.QueueTabDone("8")

	// Under 0.25x motion debugger speed, departing blur-out (140ms -> 560ms)
	// stays alive past 250ms and clears cleanly after 700ms.
	a.tune.Slow = 0.25
	a.bumpTune()
	tt.Frame()

	if err := tt.Click(tabDoneLabel); err != nil {
		t.Fatalf("click Done under 0.25x: %v", err)
	}
	tt.Advance(250 * time.Millisecond)
	if a.qf.ghost == nil {
		t.Fatalf("0.25x All -> Done departing ghost cleared too early at 250ms (expected ~560ms)")
	}
	tt.Advance(550 * time.Millisecond)
	if a.qf.ghost != nil {
		t.Fatalf("0.25x All -> Done departing ghost did not clear by 800ms")
	}

	// Verify 2x HiDPI scale keeps departing ghost band geometry in DIPs and
	// renders cleanly back to All -> Done without panic or misalignment.
	a.tune.Slow = 1
	a.bumpTune()
	tt.SetScale(2)
	tt.Frame()
	if err := tt.Click(locales.QueueTabAll()); err != nil {
		t.Fatalf("click All at 2x scale: %v", err)
	}
	for range 30 {
		tt.Advance(16 * time.Millisecond)
	}
	if err := tt.Click(tabDoneLabel); err != nil {
		t.Fatalf("click Done at 2x scale: %v", err)
	}
	if a.qf.ghost == nil || len(a.qf.ghost.bands) == 0 {
		t.Fatalf("2x scale All -> Done did not capture departing ghost bands")
	}
	if a.qf.ghost.winW != 1280 || a.qf.ghost.winH != 900 {
		t.Fatalf("2x scale ghost window size = %.0fx%.0f, want 1280x900 DIPs", a.qf.ghost.winW, a.qf.ghost.winH)
	}
	for range 30 {
		tt.Advance(16 * time.Millisecond)
	}
	if a.qf.ghost != nil {
		t.Fatalf("2x scale departing ghost did not clear after settle")
	}

	// Under ReduceMotion, switching back to All settles immediately with no ghost or glide.
	if _, visible := a.qf.rowEls["up-next"]; visible || a.Tab != int(store.TabDone) {
		t.Fatal("expected Done without the queued row before switching back")
	}
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.Frame()

	if err := tt.Click(locales.QueueTabAll()); err != nil {
		t.Fatalf("click All under ReduceMotion: %v", err)
	}
	if a.Tab != int(store.TabAll) {
		t.Fatalf("reduced motion did not switch to All, tab=%d", a.Tab)
	}
	queueRowBounds(t, a, "up-next")
	if a.qf.glide.active {
		t.Fatalf("ReduceMotion All switch activated glide")
	}
	if a.qf.ghost != nil {
		t.Fatalf("ReduceMotion All switch created departing ghost")
	}
	if _, ok := tt.Find(doneTitle); !ok {
		t.Fatalf("ReduceMotion All switch missing %q", doneTitle)
	}
}

// Regression test for Devin Review on PR #453: switching from a scrolled Done
// tab to an empty Failed tab (or across a retained All <-> Done glide) must
// keep Done's scroll position instead of handing it to Failed or resetting it.
func TestQueueFilterCapsulePreservesScrollAcrossEmptyAndAllSwitches(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.PageMotion = true
	a.FlatBackdrop = true
	a.Screen = ScreenQueue
	a.Tab = int(store.TabDone)

	now := time.Now()
	downloads := make([]domain.Job, 0, 30)
	recs := make([]store.Record, 0, 30)
	for i := range 30 {
		at := now.Add(-time.Duration(i+1) * time.Minute)
		id := fmt.Sprintf("alb-scroll-%02d", i)
		title := fmt.Sprintf("Scroll Album %02d", i)
		downloads = append(downloads, domain.Job{
			ID: fmt.Sprintf("j-scroll-%02d", i), Type: "album", Status: domain.JobCompleted,
			ResourceKind: domain.ResourceAlbum, ResourceID: id,
			Title: title, ArtistName: "Artist", Storefront: "jp",
			TotalItems: 5, CompletedItems: 5,
			CreatedAt: at, UpdatedAt: at, FinishedAt: &at,
		})
		r := store.Record{
			Ref:        domain.ResourceRef{Kind: domain.ResourceAlbum, ID: id},
			Name:       title,
			By:         "Artist",
			ResolvedAt: true,
			Catalog:    domain.CatalogOK,
			ActivityAt: at,
		}
		r.State, r.TracksDone, r.TracksWanted, r.WantedAll = domain.RecordComplete, 5, 5, true
		recs = append(recs, r)
	}
	a.Store.ApplySnapshot(client.DownloadList{
		StatusCounts: domain.JobStatusCounts{Completed: len(recs), Total: len(downloads)},
		Downloads:    downloads,
	})
	a.Store.SeedQueue(recs)
	a.Sync()

	tt := ui.NewTester(a.View, 1280, 760)
	tt.SetScale(1)
	tt.SetDark(true)
	t.Cleanup(tt.Close)
	for range 12 {
		tt.Advance(20 * time.Millisecond)
	}

	// Scroll partway down Done.
	tt.Scroll(ui.Point{X: 700, Y: 620}, 0, 360)
	tt.Frame()
	// During All <-> Done glides the mounted list is reused. Observe
	// what is on screen, not the stored offset of a particular tab.
	scrollY := func() float32 {
		t.Helper()
		if a.qf.listScroll == nil {
			t.Fatal("no mounted queue list")
		}
		return a.qf.listScroll.Y()
	}
	doneY := scrollY()
	if doneY < 100 {
		t.Fatalf("expected Done list to scroll, got Y=%.1f", doneY)
	}

	clickTab := func(label string, want store.Tab) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		for range 25 {
			tt.Advance(20 * time.Millisecond)
		}
		if a.Tab != int(want) {
			t.Fatalf("click %q left tab %d active, want %d", label, a.Tab, want)
		}
	}
	checkScroll := func(want float32) {
		t.Helper()
		if got := scrollY(); math.Abs(float64(got-want)) > 2 {
			t.Fatalf("tab %d scroll Y=%.1f, want %.1f", a.Tab, got, want)
		}
	}

	done := locales.QueueTabDone(fmt.Sprint(len(recs)))
	clickTab(locales.QueueTabFailed("0"), store.TabFailed)
	clickTab(done, store.TabDone)
	checkScroll(doneY)

	clickTab(locales.QueueTabAll(), store.TabAll)
	checkScroll(0)
	tt.Scroll(ui.Point{X: 700, Y: 620}, 0, 120)
	tt.Frame()
	allY := scrollY()
	if allY <= 2 || math.Abs(float64(allY-doneY)) <= 4 {
		t.Fatalf("expected distinct All and Done offsets, got %.1f and %.1f", allY, doneY)
	}
	clickTab(done, store.TabDone)
	checkScroll(doneY)
	clickTab(locales.QueueTabAll(), store.TabAll)
	checkScroll(allY)
}

// ClickAt moves and presses in the same frame, as touch or a quick pointer
// can. The page guard takes the pointer next frame. A row that was dark at
// rest must not be highlighted for just the intervening paint.
func TestQueueRowDoesNotFlashOnOpen(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, _, _ := queueMotionFixture(t)
	r := queueRowBounds(t, a, "rec:album:alb-done-1")
	before := captureFrameForPixelCheck(t, tt)
	tt.ClickAt(ui.Point{X: r.X + 41, Y: r.Y + r.H/2})
	if a.Screen != ScreenAlbum || !a.fly.grow {
		t.Fatal("did not open the queue row")
	}
	x, y := int(r.X+r.W*.47), int(r.Y)
	t.Run("row-pixels", func(t *testing.T) {
		if mad, _ := regionMAD(t, before, testImage(t, tt), x, x+60, y+5, y+35); mad > 1 {
			t.Fatalf("the click lit a previously dark row: mean channel change %.2f", mad)
		}
	})
}

// The activity log and the queue occupy the same space. Check the amount
// of text actually visible after the lower panel has covered the queue.
func TestQueueAndActivityDoNotReadThroughEachOther(t *testing.T) {
	t.Parallel()
	for _, out := range []bool{false, true} {
		f := flight{under: ScreenQueue, out: out}
		for n := range 101 {
			f.q = float32(n) / 100
			queue := f.underShown() * (1 - f.groundShown(false))
			detail := f.rowsShown(false)
			if min(queue, detail) > .19 || queue+detail < .19 {
				t.Fatalf("closing=%v q=%.2f queue=%.2f activity=%.2f", out, f.q, queue, detail)
			}
		}
	}
}

// Regression test for c8c17cef: narrowing rowsShown(false) to a tiny slice of
// f.cross() made the detail tracklist/activity log vanish in 1-2 frames.
// Both opening and closing solid-theme Queue hero flights must span multiple
// intermediate 60Hz frames strictly inside (0.05, 0.95).
func TestQueueHeroFlightRowsFadeGradually(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen, a.PageMotion, a.Theme = ScreenQueue, true, "dark"
	seedLongArtistJob(a, domain.JobCompleted, true)
	a.Store.SeedQueue(nil)
	a.Sync()
	tt := ui.NewTester(a.View, 1256, 752)
	defer tt.Close()
	tt.SetDark(true)
	tt.Advance(time.Second)

	checkFade := func(label string, from, to float32, trigger func()) {
		t.Helper()
		trigger()
		a.Sync()
		prev, distinct := from, 0
		for frame := range 45 {
			tt.Frame()
			if !a.fly.moving {
				break
			}
			op := a.fly.rowsShown(false)
			if op < 0 || op > 1 || (op-prev)*(to-from) < 0 {
				t.Fatalf("%s frame %d: opacity %.3f -> %.3f reversed or went out of bounds", label, frame, prev, op)
			}
			if op > .02 && op < .98 && abs32(op-prev) > .001 {
				distinct++
			}
			prev = op
		}
		if a.fly.moving {
			tt.Advance(time.Second)
		}
		if a.fly.moving || distinct < 4 || abs32(prev-to) > .02 {
			t.Errorf("%s: %d different intermediate opacities, last %.3f, want gradual fade to %.0f", label, distinct, prev, to)
		}
	}

	checkFade("open", 0, 1, func() {
		a.openingFrom(heroFrom(a.Store.Job("j-oshi")))
		a.OpenJob("j-oshi")
	})
	checkFade("close", 1, 0, func() {
		a.Back()
	})
}

// Regression test for parallel-download queue completion motion: with 3 running
// jobs and 12 queued jobs, finishing a running job and promoting the first
// queued job 32ms later must slide rows monotonically upward with zero crossing,
// zero direction reversal, zero overshoot, and zero tail-pause jumps.
func TestQueueParallelCompletionSlidesMonotonicallyWithoutCrossing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		finishIdx int
		anchored  string // running job that stays at slot 0 (empty when slot 0 finishes)
	}{
		{name: "firstRunningFinishes", finishIdx: 0},
		{name: "middleRunningFinishes", finishIdx: 1, anchored: "j-01"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ui.TakeTurn(t)
			a, _ := newTestApp(remoteSettings())
			a.Theme = "dark"
			a.PageMotion = true
			a.FlatBackdrop = true
			a.EdgeFades = false
			a.Screen = ScreenQueue
			a.Tab = int(store.TabAll)

			base := time.Date(2026, 12, 22, 2, 0, 0, 0, time.UTC)
			priorFin := base.Add(-time.Minute)
			downloads := make([]domain.Job, 0, 16)
			downloads = append(downloads, domain.Job{
				ID: "j-prior-done", Type: "album", Status: domain.JobCompleted,
				ResourceKind: domain.ResourceAlbum, ResourceID: "alb-prior",
				Title: "Prior Album", ArtistName: "Artist", Storefront: "jp",
				ArtworkBgColor: "283048", TotalItems: 8, CompletedItems: 8,
				CreatedAt: priorFin, UpdatedAt: priorFin, FinishedAt: &priorFin,
			})
			for i := range 15 {
				createdAt := base.Add(time.Duration(i+1) * time.Second)
				j := domain.Job{
					ID: fmt.Sprintf("j-%02d", i+1), Type: "album",
					ResourceKind: domain.ResourceAlbum, ResourceID: fmt.Sprintf("alb-%02d", i+1),
					Title: fmt.Sprintf("Album %02d", i+1), ArtistName: "Artist", Storefront: "jp",
					ArtworkBgColor: "283048", TotalItems: 10,
					CreatedAt: createdAt, UpdatedAt: createdAt,
				}
				if i < 3 {
					st := createdAt
					j.Status = domain.JobRunning
					j.StartedAt = &st
					j.CompletedItems = 5
				} else {
					qo := int64((i - 2) * 1000)
					j.Status = domain.JobQueued
					j.QueueOrder = &qo
				}
				downloads = append(downloads, j)
			}
			a.Store.ApplySnapshot(client.DownloadList{
				StatusCounts: domain.JobStatusCounts{Running: 3, Queued: 12, Completed: 1, Total: 16},
				Downloads:    downloads,
			})
			a.Store.SeedQueue(nil)
			a.Sync()

			tt := ui.NewTester(a.View, 1280, 900)
			tt.SetScale(1)
			tt.SetDark(true)
			defer tt.Close()
			for range 12 {
				tt.Advance(20 * time.Millisecond)
			}

			findY := func(jobID string) float32 {
				t.Helper()
				from := "row:" + jobID
				for _, reg := range a.fly.sources {
					if reg.part == partCover && reg.from == from && reg.el.Valid() {
						return reg.el.Bounds().Y
					}
				}
				t.Fatalf("missing mounted queue row cover for %q", jobID)
				return 0
			}

			initial := map[string]float32{}
			tracked := []string{"j-01", "j-02", "j-03", "j-04", "j-05"}
			for _, id := range tracked {
				initial[id] = findY(id)
			}
			if !(initial["j-01"] < initial["j-02"] && initial["j-02"] < initial["j-03"] && initial["j-03"] < initial["j-04"]) {
				t.Fatalf("initial order not oldest-started-first: %v", initial)
			}

			// Step 1: Finish the selected running job (downloads[0] is j-prior-done).
			fin := base.Add(30 * time.Second)
			doneJob := downloads[1+tc.finishIdx]
			doneJob.Status = domain.JobCompleted
			doneJob.CompletedItems = doneJob.TotalItems
			doneJob.UpdatedAt = fin
			doneJob.FinishedAt = &fin
			downloads[1+tc.finishIdx] = doneJob
			a.Store.ApplySnapshot(client.DownloadList{
				StatusCounts: domain.JobStatusCounts{Running: 2, Queued: 12, Completed: 2, Total: 16},
				Downloads:    downloads,
			})
			a.Sync()

			survivors := make([]string, 0, len(tracked)-1)
			for i, title := range tracked {
				if i != tc.finishIdx {
					survivors = append(survivors, title)
				}
			}
			prevY := make(map[string]float32, len(survivors))
			for _, title := range survivors {
				prevY[title] = initial[title]
			}
			intermediate := map[string]int{}
			settledAt := map[string]int{}

			for frame := 1; frame <= 36; frame++ {
				if frame == 3 {
					// Step 2: 32ms later, Album 04 promotes from Queued -> Running.
					st := fin.Add(32 * time.Millisecond)
					prom := downloads[4]
					prom.Status = domain.JobRunning
					prom.StartedAt = &st
					prom.UpdatedAt = st
					prom.QueueOrder = nil
					downloads[4] = prom
					a.Store.ApplySnapshot(client.DownloadList{
						StatusCounts: domain.JobStatusCounts{Running: 3, Queued: 11, Completed: 2, Total: 16},
						Downloads:    downloads,
					})
					a.Sync()
				}
				tt.Frame()
				for _, title := range survivors {
					y := findY(title)
					if title == tc.anchored {
						if math.Abs(float64(y-initial[title])) > 0.5 {
							t.Fatalf("frame %d: anchored row %q moved from %.1f to %.1f", frame, title, initial[title], y)
						}
					} else {
						// Must move strictly upward (never reverse downward or overshoot).
						if y > prevY[title]+0.5 {
							t.Fatalf("frame %d: row %q reversed downward (%.1f -> %.1f)", frame, title, prevY[title], y)
						}
						// Count distinct positions strictly between the endpoints.
						if y < prevY[title]-0.5 && y > initial[title]-queueRow+0.5 {
							intermediate[title]++
						}
						if math.Abs(float64(y-(initial[title]-queueRow))) <= 0.5 {
							if _, ok := settledAt[title]; !ok {
								settledAt[title] = frame
							}
						} else if first, ok := settledAt[title]; ok {
							t.Fatalf("frame %d: row %q moved again after settling at frame %d (Y=%.1f, want %.1f)",
								frame, title, first, y, initial[title]-queueRow)
						}
					}
					prevY[title] = y
				}
				// Verify strict vertical ordering on every single frame (no crossing!).
				for i := 1; i < len(survivors); i++ {
					if prevY[survivors[i]] <= prevY[survivors[i-1]]+10 {
						t.Fatalf("frame %d: rows crossed/overlapped: %s=%.1f, %s=%.1f",
							frame, survivors[i-1], prevY[survivors[i-1]], survivors[i], prevY[survivors[i]])
					}
				}
			}

			// Final settled positions: every row below finished shifted up exactly 1 slot,
			// and Album 04 remained at slot 2 (bottom of the 3-row running block).
			for _, title := range survivors {
				want := initial[title] - queueRow
				if title == tc.anchored {
					want = initial[title]
				}
				if math.Abs(float64(prevY[title]-want)) > 1.0 {
					t.Fatalf("settled %q Y=%.1f, want %.1f", title, prevY[title], want)
				}
				if title != tc.anchored && intermediate[title] < 2 {
					t.Fatalf("row %q jumped to its destination with %d intermediate positions", title, intermediate[title])
				}
			}
		})
	}
}
