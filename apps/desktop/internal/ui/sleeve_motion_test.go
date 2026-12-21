package ui

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/internal/client"
)

func TestSongSleeveHoverReturnsWithoutMovingActions(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Screen, a.PageMotion, a.Theme = ScreenHome, true, "dark"
	h := client.SearchHit{Type: "song", ID: "1", Name: "First", ArtworkBgColor: "d98f24"}
	tt := ui.NewTester(func() {
		a.ensureSignals()
		c := ui.Current()
		a.syncTheme(c)
		ui.OnCleanup(func() { a.forgetTheme(c) })
		a.songCard(h, func() client.SearchHit { return h }, h.ID, func() float32 { return 320 }, false, false)
	}, 340, 100)
	defer tt.Close()
	tt.SetScale(1)
	tt.SetDark(true)
	off := ui.Point{X: 330, Y: 90}
	tt.MoveTo(off)
	tt.Advance(time.Second)
	bounds := func() [3]ui.Rect {
		t.Helper()
		var boxes [3]ui.Rect
		for i, label := range []string{h.Name, a.tileActionLabel(tileLabelOpen, h.Name), a.tileActionLabel(tileLabelDownload, h.Name)} {
			r, ok := tt.Find(label)
			if !ok {
				t.Fatalf("missing %q", label)
			}
			boxes[i] = r
		}
		return boxes
	}
	rest := bounds()
	original := cloneRGBA(testImage(t, tt))
	sleeve := ui.Rect{X: rest[1].X, Y: rest[1].Y, W: rest[0].X - rest[1].X, H: rest[1].H}
	point := ui.Point{X: rest[0].X + 2, Y: rest[0].Y + 2}
	tt.MoveTo(point)
	tt.Advance(90 * time.Millisecond)
	mid := cloneRGBA(testImage(t, tt))
	tt.Advance(time.Second)
	if bounds() != rest || regionDiffPixels(t, mid, testImage(t, tt), sleeve) == 0 {
		t.Fatal("hover should animate the sleeve without moving the title or actions")
	}
	tt.MoveTo(off)
	tt.Advance(time.Second)
	if regionDiffPixels(t, original, testImage(t, tt), sleeve) != 0 {
		t.Fatal("leaving the row did not restore the original cover")
	}
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.MoveTo(point)
	tt.Frame()
	first := cloneRGBA(testImage(t, tt))
	tt.Advance(time.Second)
	if regionDiffPixels(t, first, testImage(t, tt), sleeve) != 0 {
		t.Fatal("sleeve moved with reduced motion enabled")
	}
}
