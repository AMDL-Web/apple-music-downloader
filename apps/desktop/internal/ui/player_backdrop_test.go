package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestPlayerBackdropFollowsPlayback(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	p := NewPlayback()
	a.Player = p
	p.playing.Set(true)
	tt := ui.NewTester(func() {
		a.playerBackdrop(ui.Box(), ui.NewAnimated(1, ui.Animation{}), func() float32 { return 1 }, func() float32 { return 1 }, func() ui.Rect { return ui.Rect{X: 20, Y: 10, W: 80, H: 80} })
	}, 280, 160)
	defer tt.Close()
	check := func(moving bool) {
		t.Helper()
		tt.Frame()
		before := tt.Stats().Painted
		tt.Frame()
		if got := tt.Stats().Painted > before; got != moving {
			t.Errorf("backdrop painted on the next refresh = %t, want %t", got, moving)
		}
	}
	check(true)
	p.playing.Set(false)
	check(false)
	p.playing.Set(true)
	check(true)
	tt.SetWindowHidden(true)
	check(false)
	tt.SetWindowHidden(false)
	check(true)
	tt.SetReduceMotion(true)
	check(false)
}
