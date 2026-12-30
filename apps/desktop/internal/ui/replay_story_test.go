package ui

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/mode"
	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
)

func TestReplayMonthlyArtistsExplicitMonths(t *testing.T) {
	t.Parallel()
	annual := &client.ReplayView{Items: []client.ReplayEntry{
		{Months: []int{1, 2, 4, 5, 0, 13}, ListenTimeInMinutes: 10406, Item: client.ReplayMediaRef{ID: "1", Name: "A"}},
		{Months: []int{3}, Item: client.ReplayMediaRef{ID: "2", Name: "B"}},
		{PeakMonth: 6, Item: client.ReplayMediaRef{ID: "3", Name: "Peak is not a monthly win"}},
		{Months: []int{9}, Item: client.ReplayMediaRef{ID: "4", Name: "D"}},
	}}
	partial := &client.ReplayMonthsAbridged{Year: 2026, Months: []client.ReplayMonthAbridged{
		{Month: 1, ListenTimeInMinutes: 18476, TopArtists: []client.ReplayMediaRef{{ID: "1", Name: "A"}}},
		{Month: 3, ListenTimeInMinutes: 5000, TopArtists: []client.ReplayMediaRef{{ID: "5", Name: "C"}}},
	}}
	for _, tc := range []struct {
		data *client.ReplayMonthsAbridged
		want []string
	}{
		{nil, []string{"A", "A", "B", "A", "A", "D"}},
		{partial, []string{"A", "A", "C", "A", "A", "D"}},
	} {
		var months []int
		var names []string
		for _, m := range buildMonthlyArtistItems(tc.data, annual) {
			months = append(months, m.Month)
			names = append(names, m.ArtistName)
		}
		if !slices.Equal(months, []int{1, 2, 3, 4, 5, 9}) || !slices.Equal(names, tc.want) {
			t.Errorf("calendar %v %v, want only explicit month winners %v", months, names, tc.want)
		}
	}
}

func replayStoryFixture(t *testing.T) (*App, *ui.Tester) {
	t.Helper()
	a, _ := newTestApp(mode.Settings{})
	a.PageMotion = true
	a.Art = nil
	p, ab := makeFull2026ReplayFixture()
	a.Store.Replay.Periods = map[string]store.ReplayPeriodState{p.ID: {PeriodID: p.ID, Loaded: true, Data: p}}
	a.Store.Replay.Abridged = map[int]store.ReplayAbridgedState{2026: {Year: 2026, Loaded: true, Data: ab}}
	a.replay.highlightsOpen = true
	a.replay.highlightsMuted = true
	a.replay.periodID = p.ID
	a.replay.section = "highlights"
	tt := ui.NewTester(func() {
		a.attachCtx(ui.Current())
		ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(style.RGB(20, 22, 26)))
		a.replayHighlightsOverlay()
	}, 1280, 800)
	t.Cleanup(tt.Close)
	tt.Advance(time.Second)
	return a, tt
}

func TestReplayStoryTrackpadGesture(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := replayStoryFixture(t)
	cursor := ui.Point{X: 540, Y: 500}
	send := func(phase ui.ScrollPhase, x, y float32, momentum bool) {
		tt.SendScroll(cursor, ui.ScrollEvent{Phase: phase, DX: x, DY: y, Precise: true, Momentum: momentum})
	}
	tt.Key(0, ui.KeyDown)
	tt.Advance(time.Second)
	if a.replay.highlightsSlide != 1 || !tt.HasText("126,483") {
		t.Fatal("listening chapter unavailable")
	}
	send(ui.ScrollBegan, 0, 0, false)
	for range 22 {
		send(ui.ScrollMoved, 0, 5, false)
	}
	send(ui.ScrollEnded, 0, 0, false)
	if a.replay.highlightsSlide != 2 {
		t.Fatalf("single 110 DIP swipe landed on index %d, want 2", a.replay.highlightsSlide)
	}
	// A new physical gesture can reverse direction immediately.
	send(ui.ScrollBegan, 0, -25, false)
	send(ui.ScrollEnded, 0, 0, false)
	if a.replay.highlightsSlide != 1 {
		t.Fatalf("reverse gesture landed on %d", a.replay.highlightsSlide)
	}
	for range 35 {
		send(ui.ScrollNoPhase, 0, -7, true)
	}
	send(ui.ScrollBegan, 30, 1, false)
	for range 20 {
		send(ui.ScrollMoved, 1, 4, false)
	}
	send(ui.ScrollEnded, 0, 0, false)
	if a.replay.highlightsSlide != 1 {
		t.Fatalf("coasting or horizontal gesture drift moved the page to %d", a.replay.highlightsSlide)
	}
	for range 3 {
		send(ui.ScrollNoPhase, 0, 1, false)
	}
	if a.replay.highlightsSlide != 1 {
		t.Fatal("touchpad jitter flipped a chapter")
	}
	tt.Advance(time.Second)
	for range 30 {
		send(ui.ScrollNoPhase, 0, 2, false)
	}
	if a.replay.highlightsSlide != 2 {
		t.Fatalf("phase-less touchpad burst landed on %d, want 2", a.replay.highlightsSlide)
	}
	tt.Advance(time.Second)
	send(ui.ScrollNoPhase, 0, 24, false)
	if a.replay.highlightsSlide != 3 {
		t.Fatal("new phase-less gesture after idle was ignored")
	}
}
