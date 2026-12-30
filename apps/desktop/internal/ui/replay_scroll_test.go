package ui

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// While transitioning, blur must decay into the page gutter. A scissor
// exactly at the first column leaves a vertical wall through every row.
func TestReplayPeriodBlurClearsGutterAtDoubleScale(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, until := replayNavRichFixture(t, nil)
	tt.SetScale(2)
	a.selectReplayPeriod("year-2025", true)
	until(func() bool { return a.Store.Replay.Periods["year-2025"].Loaded })
	a.selectReplayPeriod("year-2026", true)
	tt.Advance(time.Second)
	number, ok := tt.Find("10,093")
	if !ok || number.Empty() {
		t.Fatal("missing total minutes")
	}
	a.selectReplayPeriod("year-2025", true)
	tt.Frame()
	a.replay.dashSlide.progress.Jump(.34)
	tt.Frame()
	img := testImage(t, tt)
	scale := float32(img.Bounds().Dx()) / 1280
	x := int(math.Round(float64(number.X * scale)))
	peak := func(x int) int {
		v := 0
		for y := int(number.Y * scale); y < int((number.Y+number.H)*scale); y++ {
			d := int(img.RGBAAt(x, y).G) - int(img.RGBAAt(x-1, y).G)
			v = max(v, d, -d)
		}
		return v
	}
	edge, before, after := peak(x), peak(x-1), peak(x+1)
	if before == 0 || edge > 2*max(before, after)+2 {
		t.Fatalf("blur clipped at column %d: adjacent green steps %d / %d / %d", x, before, edge, after)
	}
}

func replayArtistStripItems() []client.ReplayEntry {
	var items []client.ReplayEntry
	for i := range 12 {
		items = append(items, client.ReplayEntry{Rank: i + 1, Item: client.ReplayMediaRef{ID: fmt.Sprint(i), Type: "artists", Name: fmt.Sprintf("Singer %02d", i)}})
	}
	return items
}

func replayScrollableArtists(t *testing.T) (*ui.Tester, *ui.ScrollState) {
	t.Helper()
	a, _ := newTestApp(mode.Settings{})
	a.Art = nil
	a.PageMotion = true
	p, _ := makeFull2026ReplayFixture()
	p.TopArtists.Items = replayArtistStripItems()
	page := ui.NewScrollState()
	tt := ui.NewTester(func() {
		a.attachCtx(ui.Current())
		ui.ScrollView().TrackScroll(page).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill)).Children(func() {
				a.replayTopArtistsShelf(p, p.TopArtists)
				ui.Box().Style(style.Height(900), style.NoShrink(true))
			})
		})
	}, 660, 460)
	t.Cleanup(tt.Close)
	tt.Advance(time.Second)
	return tt, page
}

func TestReplayShelfMousePagingAndTrackpadHandoff(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	tt, page := replayScrollableArtists(t)
	back := locales.ReplaySectionTopArtists() + " · " + locales.ReplayScrollLeft()
	forward := locales.ReplaySectionTopArtists() + " · " + locales.ReplayScrollRight()
	arrow := func(name string, wantDisabled bool) ui.Point {
		t.Helper()
		node, ok := tt.AccessNamed(name)
		if !ok || node.Disabled != wantDisabled || node.Bounds.Empty() {
			t.Fatalf("shelf control %q missing or wrong state (present %t, disabled %t)", name, ok, node.Disabled)
		}
		return node.Bounds.Center()
	}
	left, right := arrow(back, true), arrow(forward, false)
	tile := func(i int) ui.Rect {
		t.Helper()
		b, ok := tt.AccessNamed(fmt.Sprintf("Singer %02d", i))
		if !ok || b.Bounds.Empty() {
			t.Fatalf("artist %d is outside the strip", i)
		}
		return b.UnclippedBounds
	}
	initial := tile(0)
	tt.ClickAt(right)
	tt.Advance(time.Second)
	if math.Abs(float64(tile(4).X-initial.X)) > 1 || page.Y() != 0 {
		t.Fatal("mouse paging did not align the next group")
	}
	tt.ClickAt(right)
	tt.Advance(time.Second)
	if b := tile(11); b.X+b.W > 660.5 {
		t.Fatalf("last tile not fully visible: %v", b)
	}
	if right != arrow(forward, true) || left != arrow(back, false) {
		t.Fatal("paging controls moved")
	}
	tt.ClickAt(left)
	tt.ClickAt(left)
	tt.Advance(time.Second)
	arrow(back, true)
	tt.SendScroll(initial.Center(), ui.ScrollEvent{DY: 65, Mods: ui.Shift})
	tt.Advance(time.Second)
	x := tile(0).X
	if x >= initial.X-10 || page.Y() != 0 {
		t.Fatalf("shift+wheel missed the shelf: x=%v y=%v", x, page.Y())
	}
	tt.SendScroll(initial.Center(), ui.ScrollEvent{DY: 38})
	tt.Advance(time.Second)
	if page.Y() < 30 || tile(0).X != x {
		t.Fatal("plain wheel must scroll the page without moving the shelf")
	}
	tt.Resize(2100, 460)
	tt.Advance(time.Second)
	tt.Frame()
	if _, ok := tt.AccessNamed(forward); ok {
		t.Fatal("unnecessary pager when all artists fit")
	}
}

func TestReplayShelfPreservesGestureDirectionAcrossMomentum(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	tt, page := replayScrollableArtists(t)
	tile := func() ui.Rect {
		t.Helper()
		b, ok := tt.AccessNamed("Singer 01")
		if !ok {
			t.Fatal("missing second artist")
		}
		return b.UnclippedBounds
	}
	at := tile().Center()
	x := tile().X
	send := func(ev ui.ScrollEvent) { ev.Precise = true; tt.SendScroll(at, ev) }
	send(ui.ScrollEvent{Phase: ui.ScrollBegan, DX: 29, DY: 4})
	send(ui.ScrollEvent{Phase: ui.ScrollMoved, DX: 22, DY: 11})
	send(ui.ScrollEvent{Phase: ui.ScrollEnded})
	send(ui.ScrollEvent{Momentum: true, DX: 3, DY: 11})
	if page.Y() != 0 || tile().X >= x-48 {
		t.Fatalf("horizontal swipe leaked vertically: %v (page %f)", tile(), page.Y())
	}
	x = tile().X
	send(ui.ScrollEvent{Phase: ui.ScrollBegan, DY: 22, DX: 3})
	send(ui.ScrollEvent{Phase: ui.ScrollMoved, DY: 12, DX: 4})
	send(ui.ScrollEvent{Momentum: true, DX: 8, DY: 1})
	if page.Y() < 33 || tile().X != x {
		t.Fatalf("vertical gesture leaked into artist strip: x=%v -> %v page=%f", x, tile().X, page.Y())
	}
}

// Both date rows need a mouse route to their off-screen choices. The
// controls must release their own space once the original row fits.
func TestReplayDateStripsRevealCurrentPeriodAndReleasePagerRoom(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(mode.Settings{})
	a.PageMotion = true
	a.Store.SetReplayAccount("jp")
	idx := &client.ReplayIndex{DefaultPeriodID: "year-2026", HasAllTime: true, Years: []int{2026, 2025, 2024, 2023, 2022, 2021, 2020, 2019}}
	a.Store.Replay.Index = store.ReplayIndexState{Loaded: true, Data: idx}
	months := &client.ReplayMonthIndex{Year: 2026}
	for m := 1; m <= 12; m++ {
		months.Months = append(months.Months, client.ReplayMonthSummary{ID: fmt.Sprintf("month-2026-%d", m), Month: m, Year: 2026, ListenTimeInMinutes: 60})
	}
	a.Store.Replay.Months[2026] = store.ReplayMonthsState{Loaded: true, Year: 2026, Data: months}
	a.replay.periodID = "month-2026-12"
	var years, monthStrip ui.Element
	replayLayoutProbes.Store(a, func(key string, el ui.Element) {
		switch key {
		case "replay-period-scroll":
			years = el
		case "replay-month-scroll":
			monthStrip = el
		}
	})
	defer replayLayoutProbes.Delete(a)
	tt := ui.NewTester(func() {
		a.attachCtx(ui.Current())
		a.replayPeriodStrip()
	}, 421, 200)
	defer tt.Close()
	for range 5 {
		tt.Frame()
	}
	tt.Advance(time.Second)
	period, month := years.ScrollLayout(), monthStrip.ScrollLayout()
	tt.Frame()
	if v := month.Peek(); v.MaxX <= 0 || v.X < v.MaxX-1 {
		t.Fatalf("selected December was clipped: %+v", v)
	}
	yearBtn := locales.ReplaySectionYearInReview() + " · " + locales.ReplayScrollRight()
	monthBtn := locales.ReplaySectionMonthlyHighlights() + " · " + locales.ReplayScrollLeft()
	click := func(name string) {
		t.Helper()
		btn, ok := tt.AccessNamed(name)
		if !ok || btn.Disabled || btn.Bounds.Empty() {
			t.Fatalf("missing enabled %q", name)
		}
		tt.ClickAt(btn.Bounds.Center())
		tt.Advance(time.Second)
	}
	click(yearBtn)
	if period.Peek().X <= 1 || month.Peek().X <= 1 || a.activeReplayPeriodID() != "month-2026-12" {
		t.Fatal("paging the year strip altered the selected period or the months")
	}
	click(monthBtn)
	if month.Peek().X >= month.Peek().MaxX-1 {
		t.Fatal("mouse could not reach earlier months")
	}
	if err := tt.Click(locales.ReplayFullYear()); err != nil {
		t.Fatalf("%v, month strip %+v", err, month.Peek())
	}
	tt.Advance(time.Second)
	if month.Peek().X > .5 || a.activeReplayPeriodID() != "year-2026" {
		t.Fatal("return to full year failed")
	}
	tt.Resize(1120, 200)
	tt.Advance(time.Second)
	tt.Frame()
	if _, ok := tt.AccessNamed(yearBtn); ok {
		t.Fatal("year pager remained after resize")
	}
	if _, ok := tt.AccessNamed(monthBtn); ok {
		t.Fatal("month pager remained after resize")
	}
}

func TestReplayShelfReturnsToSameArtistsAfterDrillIn(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, until := replayNavRichFixture(t, nil)
	id := a.activeReplayPeriodID()
	loaded := a.Store.Replay.Periods[id]
	p := *loaded.Data
	p.TopArtists = &client.ReplayView{Name: "top-artists", Items: replayArtistStripItems()}
	loaded.Data = &p
	a.Store.Replay.Periods[id] = loaded
	bumpSignal(a.sig.revReplay)
	tt.Advance(time.Second)
	label := locales.ReplaySectionTopArtists() + " · " + locales.ReplayScrollRight()
	btn, ok := tt.AccessNamed(label)
	if !ok || btn.Disabled {
		t.Fatalf("missing %q", label)
	}
	tt.ClickAt(btn.Bounds.Center())
	tt.Advance(time.Second)
	position := func(i int) ui.Rect {
		t.Helper()
		item, found := tt.AccessNamed(fmt.Sprintf("Singer %02d", i))
		if !found || item.Bounds.Empty() {
			t.Fatalf("expected artist %d in view", i)
		}
		return item.UnclippedBounds
	}
	a.scrollState("replay").ScrollTo(0, 148)
	tt.Frame()
	before := position(9)
	a.openReplayMilestones(id)
	until(func() bool { return a.Store.Replay.Milestones[2026].Loaded })
	a.closeReplaySubView()
	tt.Advance(time.Second)
	if after := position(9); after != before {
		t.Fatalf("detail return lost the artist position: %+v -> %+v", before, after)
	}
	a.selectReplayPeriod("year-2025", true)
	until(func() bool { return a.Store.Replay.Periods["year-2025"].Loaded })
	tt.Advance(time.Second)
	a.selectReplayPeriod(id, true)
	tt.Advance(time.Second)
	if position(0).X < 0 || a.scrollState("replay").Y() != 0 {
		t.Fatal("a new period inherited old scroll offsets")
	}
}
