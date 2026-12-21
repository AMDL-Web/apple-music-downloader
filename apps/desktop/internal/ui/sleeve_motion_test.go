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
	// The title and action boxes stay put even when the cover itself moves.
	var cover ui.Element
	for _, src := range a.fly.sources {
		if src.part == partCover && src.from == "song:"+a.hitKey(h) && src.el.Valid() {
			cover = src.el
			break
		}
	}
	if !cover.Valid() || cover.Bounds().W <= 0 || cover.Bounds().H <= 0 {
		t.Fatal("missing song cover")
	}
	rest, still := bounds(), cover.Bounds()
	original := captureFrameForPixelCheck(t, tt)
	sleeve := ui.Rect{X: rest[1].X, Y: rest[1].Y, W: rest[0].X - rest[1].X, H: rest[1].H}
	point := ui.Point{X: rest[0].X + 2, Y: rest[0].Y + 2}
	tt.MoveTo(point)
	tt.Advance(90 * time.Millisecond)
	mid := captureFrameForPixelCheck(t, tt)
	if bounds() != rest {
		t.Fatal("hover moved the title or actions")
	}
	tt.Advance(time.Second)
	if bounds() != rest || cover.Bounds().Center().X >= still.Center().X {
		t.Fatal("hover should move only the sleeve to the left")
	}
	hover := captureFrameForPixelCheck(t, tt)
	tt.MoveTo(off)
	tt.Advance(time.Second)
	if cover.Bounds() != still || bounds() != rest {
		t.Fatal("leaving the row did not restore the original cover and targets")
	}
	away := captureFrameForPixelCheck(t, tt)
	tt.SetPreferences(ui.Preferences{ReduceMotion: true})
	tt.MoveTo(point)
	tt.Frame()
	if cover.Bounds() != still {
		t.Fatalf("reduced-motion hover immediately moved the cover: %v -> %v", still, cover.Bounds())
	}
	first := captureFrameForPixelCheck(t, tt)
	tt.Advance(time.Second)
	if cover.Bounds() != still || bounds() != rest {
		t.Fatal("reduced-motion hover moved the cover or targets")
	}
	t.Run("sleeve-pixels", func(t *testing.T) {
		skipHeadlessPixelProbe(t)
		if regionDiffPixels(t, mid, hover, sleeve) == 0 {
			t.Fatal("hover should animate the sleeve")
		}
		if regionDiffPixels(t, original, away, sleeve) != 0 {
			t.Fatal("leaving the row did not restore the original cover")
		}
		if regionDiffPixels(t, first, testImage(t, tt), sleeve) != 0 {
			t.Fatal("sleeve moved with reduced motion enabled")
		}
	})
}
