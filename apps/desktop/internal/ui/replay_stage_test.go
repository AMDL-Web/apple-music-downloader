package ui

import (
	"math"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/listening"
	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/locales"
)

func TestReplayStoryInterruptAndDismiss(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := replayStoryFixture(t)
	tt.Key(0, ui.KeyDown)
	tt.Advance(time.Second)
	tt.Key(0, ui.KeyDown)
	tt.Advance(128 * time.Millisecond)
	phase := a.replay.slideAnim.Peek()
	if phase <= .15 || phase >= .8 {
		t.Fatalf("expected a partial handoff, got %f", phase)
	}
	// Inspect both endpoints at the exact time of the reversal, before
	// the next frame of the clock has had time to advance.
	before, after := a.replayVisibleChapters(), a.replay.highlightsSlide
	if len(before) != 2 || !a.stepReplayHighlightSlide(-1) {
		t.Fatal("could not reverse a live handoff")
	}
	back := a.replayVisibleChapters()
	if len(back) != 2 || back[0] != before[1] || back[1] != before[0] || a.replay.slideFrom != after {
		t.Fatal("reversing did not keep both mounted chapter models")
	}
	if v := a.replay.slideAnim.Peek() + phase; math.Abs(float64(1-v)) > .001 {
		t.Fatalf("reversal restarted instead of retracing the turn, phase sum %f", v)
	}
	tt.Advance(225 * time.Millisecond)
	if a.replaySlideTransitionActive() || len(a.replayVisibleChapters()) != 1 || !tt.HasText("126,483") {
		t.Fatal("reversed turn failed to settle over the remaining distance")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(94 * time.Millisecond)
	if a.replay.highlightsOpen || a.replay.section != "" || a.replay.stage.Peek() <= 0 || a.replay.stage.Peek() >= 1 || !tt.HasText("126,483") {
		t.Fatal("route and retiring visual should have independent lifetimes")
	}
	tt.Advance(time.Second)
	if a.replay.stage.Peek() != 0 || a.replay.slideAnim != nil || tt.HasText("126,483") {
		t.Fatal("overlay did not release the retired chapter")
	}
}

func TestReplayStoryLateCalendarAndSelection(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := replayStoryFixture(t)
	ab := a.Store.Replay.Abridged[2026]
	delete(a.Store.Replay.Abridged, 2026)
	bumpSignal(a.sig.revReplay)
	tt.Frame()
	if err := tt.Click("4 / 9"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if a.replay.chapter != slideTopListener {
		t.Fatal("expected listener before the monthly report was available")
	}
	partial := *ab.Data
	partial.Months = partial.Months[1:3]
	a.Store.Replay.Abridged[2026] = store.ReplayAbridgedState{Year: 2026, Loaded: true, Data: &partial}
	bumpSignal(a.sig.revReplay)
	tt.Frame()
	_, deck, i := a.activeHighlightSlide()
	if i != 4 || deck[i].Kind != slideTopListener || a.replaySlideTransitionActive() {
		t.Fatalf("inserting a calendar displaced the current chapter to %s", deck[i].Kind)
	}
	tt.Key(0, ui.KeyUp)
	tt.Advance(time.Second)
	if err := tt.Click(replayShortMonth(3) + " · LiSA"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if !tt.HasText("LiSA") {
		t.Fatal("selected month did not replace the artist")
	}
	// An earlier missing month can arrive while the user is still here.
	// March must remain March even as its array index changes.
	a.Store.Replay.Abridged[2026] = ab
	bumpSignal(a.sig.revReplay)
	tt.Advance(time.Second)
	_, deck, i = a.activeHighlightSlide()
	if !tt.HasText("LiSA") || !slices.Equal(replayChapterArt(&deck[i], a.replay.monthFocus.Peek()), []string{ab.Data.Months[2].TopArtists[0].ArtworkURL}) {
		t.Fatal("receiving January changed the selected March portrait")
	}
}

func TestReplayStoryUsesOnlyConfirmedComparisons(t *testing.T) {
	t.Parallel()
	p, ab := makeFull2026ReplayFixture()
	runner := &p.TopArtists.Items[1]
	runner.ListenTimeInMinutes = 10094
	artist := func() replayHighlightSlide {
		for _, sl := range buildReplayHighlightSlides(p, ab) {
			if sl.Kind == slideTopArtist {
				return sl
			}
		}
		t.Fatal("missing artist chapter")
		return replayHighlightSlide{}
	}
	if got := artist(); got.MinuteLead != 312 || got.RunnerUp != runner.Item.Name {
		t.Fatalf("missing artist-to-artist differential, got %d %q", got.MinuteLead, got.RunnerUp)
	}
	for _, change := range []func(){
		func() { runner.Rank = 0 },
		func() { runner.Rank = 2; runner.ListenTimeInMinutes = 0 },
		func() { runner.ListenTimeInMinutes = 10406 },
		func() { runner.ListenTimeInMinutes = 10094; runner.Item.ID = p.TopArtists.Items[0].Item.ID },
	} {
		change()
		if got := artist(); got.MinuteLead != 0 || got.RunnerUp != "" {
			t.Errorf("unsupported runner-up comparison: %q / %v", got.RunnerUp, got.MinuteLead)
		}
	}
}

func TestReplayStoryDesktopLabelsAndRail(t *testing.T) {
	// setTestLocale changes the process-wide locale.
	ui.TakeTurn(t)
	for _, loc := range []string{"zh-Hans", "zh-Hant", "ja", "en"} {
		t.Run(loc, func(t *testing.T) {
			setTestLocale(t, loc)
			a, tt := replayStoryFixture(t)
			tt.SetLocale(loc)
			tt.SetReduceMotion(true)
			p, ab := makeFull2026ReplayFixture()
			p.TopArtists.Items[1].Item.Name = "Hoshimachi Suisei"
			p.TopArtists.Items[1].ListenTimeInMinutes = 10094
			a.Store.Replay.Periods[p.ID] = store.ReplayPeriodState{PeriodID: p.ID, Loaded: true, Data: p}
			a.Store.Replay.Abridged[2026] = store.ReplayAbridgedState{Year: 2026, Loaded: true, Data: ab}
			bumpSignal(a.sig.revReplay)
			tt.Frame()
			next, ok := tt.Find(locales.ReplayReelNextSlide())
			if !ok {
				t.Fatal("missing navigation")
			}
			checkLine := func(text string, size float32) {
				t.Helper()
				b, found := tt.Find(text)
				w := a.sig.ctx.ShapeText(text, style.Of(style.FontSize(size), style.FontWeight(550)), 0).Width
				if !found || b.H > size*1.68 || b.W+2 < w || b.X < 0 || b.X+b.W > next.X {
					t.Errorf("%q clips, wraps or overlaps the rail: bounds=%v, intrinsic %.1f", text, b, w)
				}
			}
			for i := 1; i < 10; i++ {
				tt.Key(0, ui.KeyDown)
				if a.replaySlideTransitionActive() || a.replay.highlightsSlide != i {
					t.Fatalf("reduced motion should land on chapter %d in one frame", i)
				}
				if r, ok := tt.Find(locales.ReplayReelNextSlide()); !ok || r != next {
					t.Fatalf("rail shifted at %d from %v to %v", i, next, r)
				}
				switch i {
				case 1:
					checkLine(locales.ReplayReelDaily(replayFormatMinutes(p.DailyAverageListenTimeInMinutes)), 24)
				case 2:
					checkLine(locales.ReplayReelArtistLead("Hoshimachi Suisei", replayFormatMinutes(312)), 19)
				case 3:
					checkLine(locales.ReplayReelMonthWins(replayShortMonth(1)), 20)
				case 8:
					checkLine(locales.ReplayReelStreakLabel(), 23)
				case 9:
					// Exporting replaces the label but must not move either action.
					idle, found := tt.AccessByRole(ui.RoleButton, locales.ReplayExportCard())
					if !found {
						t.Fatal("missing export action")
					}
					a.replay.shareLoading = true
					a.bumpReplayUI()
					tt.Frame()
					busy, found := tt.AccessByRole(ui.RoleButton, locales.ReplayExporting())
					if !found || busy.Bounds != idle.Bounds {
						t.Errorf("export changed bounds from %v to %v", idle.Bounds, busy.Bounds)
					}
					a.replay.shareLoading = false
					a.bumpReplayUI()
				}
			}
			tt.Key(0, ui.KeyEscape)
			if a.replay.stage.Peek() != 0 || a.replay.slideAnim != nil {
				t.Fatal("reduced motion retained a closing surface")
			}
		})
	}
}

// Inspect the actual composited output just before the overlay is removed.
// An empty month marker or its rule must never survive over the dashboard.
func TestReplayCalendarRetiresWithItsPortraits(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := replayStoryFixture(t)
	state := a.Store.Replay.Abridged[2026]
	ab := *state.Data
	ab.Months = ab.Months[:3]
	state.Data = &ab
	a.Store.Replay.Abridged[2026] = state
	bumpSignal(a.sig.revReplay)
	if err := tt.Click("4 / 10"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if a.replay.chapter != slideMonthlyArtists || !tt.HasText(replayShortMonth(12)) {
		t.Fatal("missing empty December slot")
	}
	tt.Key(0, ui.KeyEscape)
	tt.Advance(62 * time.Millisecond)
	a.replay.stage.Jump(.04)
	tt.Frame()
	if a.replay.stage.Peek() == 0 || !tt.HasText(replayShortMonth(12)) {
		t.Fatal("calendar unmounted before sampling")
	}
	last := testImage(t, tt)
	a.replay.stage.Jump(0)
	tt.Frame()
	settled := testImage(t, tt)
	if last.Bounds().Empty() || last.Bounds() != settled.Bounds() {
		t.Fatal("missing overlay frames")
	}
	for i, v := range last.Pix {
		if d := int(v) - int(settled.Pix[i]); d < -12 || d > 12 {
			t.Fatalf("closing calendar left a visible mark at (%d,%d), channel delta %d", (i%last.Stride)/4, i/last.Stride, d)
		}
	}
}

func TestReplayResumeFollowsChapterAndAccount(t *testing.T) {
	// The preview factory is a process-wide hook.
	ui.TakeTurn(t)
	was := replayPreviewDeckFactory
	t.Cleanup(func() { replayPreviewDeckFactory = was })
	replayPreviewDeckFactory = func(opts listening.PreviewDeckOptions) *listening.PreviewDeck {
		opts.Transport = replayNoopHTTPTransport()
		return listening.NewPreviewDeck(opts)
	}
	a, tt := replayStoryFixture(t)
	ab := a.Store.Replay.Abridged[2026]
	delete(a.Store.Replay.Abridged, 2026)
	bumpSignal(a.sig.revReplay)
	tt.Frame()
	if err := tt.Click("4 / 9"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	if a.replay.chapter != slideTopListener {
		t.Fatal("expected the listener chapter")
	}
	a.closeReplayHighlights(false)
	tt.Advance(time.Second)
	a.Store.Replay.Abridged[2026] = ab
	bumpSignal(a.sig.revReplay)
	a.openReplayHighlights("year-2026", false)
	tt.Advance(time.Second)
	if a.replay.chapter != slideTopListener {
		t.Errorf("a newly inserted chapter shifted resume to %q", a.replay.chapter)
	}
	tt.Key(0, ui.KeyUp)
	tt.Advance(time.Second)
	if err := tt.Click(replayShortMonth(2) + " · Aimer"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(time.Second)
	a.closeReplayHighlights(false)
	tt.Advance(time.Second)
	a.openReplayHighlights("year-2026", false)
	tt.Advance(time.Second)
	if a.replay.chapter != slideMonthlyArtists || a.replay.monthFocus.Peek() != 2 || !tt.HasText("Aimer") {
		t.Error("resume forgot the selected monthly artist")
	}
	a.closeReplayHighlights(false)
	tt.Advance(time.Second)
	a.replay.account = "another"
	a.openReplayHighlights("year-2026", false)
	defer a.closeReplayHighlights(false)
	if a.replay.chapter != slideCover {
		t.Errorf("account inherited someone else's resume chapter %q", a.replay.chapter)
	}
}

// A period switch blurs the whole visible shelf including its title.
// A sharp second copy at either position produces a strong one-pixel
// edge even while the hero is blurred.
func TestReplayPeriodTransitionIncludesSongHeading(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt, until := replayNavRichFixture(t, nil)
	a.selectReplayPeriod("year-2025", true)
	until(func() bool { return a.Store.Replay.Periods["year-2025"].Loaded })
	tt.Advance(time.Second)
	title, ok := tt.Find(locales.ReplaySectionTopSongs())
	if !ok || title.Empty() {
		t.Fatal("missing song heading")
	}
	edges := func() int {
		img := testImage(t, tt)
		peak := 0
		for y := int(title.Y); y < int(title.Y+title.H); y++ {
			for x := int(title.X); x < int(title.X+title.W); x++ {
				d := int(img.RGBAAt(x, y).G) - int(img.RGBAAt(x+1, y).G)
				peak = max(peak, d, -d)
			}
		}
		return peak
	}
	sharp := edges()
	a.selectReplayPeriod("year-2026", true)
	tt.Frame()
	a.replay.dashSlide.progress.Jump(.50)
	tt.Frame()
	if mid := edges(); sharp < 40 || mid > sharp/14 {
		t.Fatalf("song title edges remained sharp during handoff: peak %d, resting %d", mid, sharp)
	}
}

func TestReplayArtistMinutesAlignAcrossWritingSystems(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(mode.Settings{})
	a.Art = nil
	p, _ := makeFull2026ReplayFixture()
	first, second := &p.TopArtists.Items[0], &p.TopArtists.Items[1]
	first.Item.Name, second.Item.Name = "LiSA", "羊文学"
	first.ListenTimeInMinutes, second.ListenTimeInMinutes = 10406, 10094
	tt := ui.NewTester(func() {
		a.attachCtx(ui.Current())
		ui.Column().Style(style.Width(style.Fill)).Children(func() {
			a.replayTopArtistsShelf(p, p.TopArtists)
		})
	}, 1280, 560)
	defer tt.Close()
	tt.SetScale(2)
	tt.Advance(time.Second)
	nameRow := func(minutes int) ui.Rect {
		t.Helper()
		b, ok := tt.Find(locales.ReplayCountMinutes(minutes))
		if !ok || b.Empty() {
			t.Fatalf("missing listening time for artist with %d minutes", minutes)
		}
		return b
	}
	x, y := nameRow(10406), nameRow(10094)
	if x.X >= y.X || x.Y != y.Y || x.H != y.H {
		t.Fatalf("Latin and CJK names displaced the same artist metric: %v vs %v", x, y)
	}
}
