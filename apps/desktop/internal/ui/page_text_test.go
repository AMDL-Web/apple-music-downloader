//go:build linux || darwin

package ui

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// Mount just the preparation loop. No other component may request a frame.
func TestPageTextSurvivesEarlyNavigation(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	tt := ui.NewTester(func() {
		a.ensureSignals()
		a.primePageText(ui.Current())
	}, 1280, 800)
	defer tt.Close()
	// Interrupt before the first batch. The destination can begin scrolling
	// while the pointer is still moving.
	a.Screen = ScreenQueue
	a.sig.screen.Set(a.Screen)
	a.sig.scrolling.Set(true)
	tt.Frame()
	tt.Frame()
	if tt.FrameRequested() {
		t.Fatal("text preparation is polling during a scroll")
	}
	a.sig.scrolling.Set(false)
	tt.Frame()
	tt.Frame()
	if !tt.FrameRequested() {
		t.Fatal("interrupted setup never resumed on the settled page")
	}
	for i := 0; i < 256 && tt.FrameRequested(); i++ {
		tt.Frame()
	}
	if tt.FrameRequested() {
		t.Fatal("text preparation failed to drain")
	}
	a.Screen = ScreenHome
	a.sig.screen.Set(a.Screen)
	tt.Frame()
	tt.Frame()
	if tt.FrameRequested() {
		t.Fatal("completed pass restarted on a later visit")
	}
}
