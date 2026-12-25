//go:build linux || darwin

package ui

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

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

// No animation is running during the software preview. Switching views
// and closing a window while the fallback fonts resolve must need no
// more frames. Exercise the shared font system from the foreground too.
func TestQueueFacesDuringWindowClose(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	for _, navigate := range []bool{false, true} {
		var done *atomic.Bool
		synctest.Test(t, func(t *testing.T) {
			a, _ := newTestApp(remoteSettings())
			a.Screen = ScreenHome
			tt := ui.NewTester(func() {
				a.ensureSignals()
				// Hold the warmer in its scrolling pause until the window closes.
				a.sig.scrolling.Set(true)
				done = a.warmQueueFaces(ui.Current())
			}, 320, 180)
			tt.Frame()
			if navigate {
				a.Screen = ScreenQueue
				a.sig.screen.Set(a.Screen)
				tt.Frame()
			}
			if tt.FrameRequested() {
				t.Error("font lookup kept an idle window repainting")
			}
			synctest.Wait()
			if done.Load() {
				t.Error("font warmup finished while scrolling")
			}
			tt.Close()
			// Advance only the bubble clock so the paused worker can observe cleanup.
			time.Sleep(time.Second)
			synctest.Wait()
		})
		// synctest joins the worker after cleanup, without another UI frame.
		if !done.Load() {
			t.Fatal("window closed without running the background font worker")
		}
		if len(ui.Shape("Queue", ui.Font{Size: 13})) == 0 {
			t.Fatal("foreground shaping failed after closing the window")
		}
	}
}

// Testers and Recorders shape with a private font map. Warming the process
// font map would race a second, unrelated Pango engine against the capture.
func TestIsolatedWindowSkipsSharedFontWarmup(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	var done *atomic.Bool
	tt := ui.NewTester(func() {
		a.ensureSignals()
		a.sig.scrolling.Set(true)
		done = a.primeQueueOnShow(ui.Current())
	}, 320, 180)
	defer tt.Close()
	tt.Frame()
	if done != nil {
		t.Fatal("isolated window started a worker for the shared text system")
	}
}
