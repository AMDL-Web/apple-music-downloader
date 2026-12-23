//go:build !js

package ui

import (
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player/spatial"
	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/locales"
)

func expandedPlayerTester(t *testing.T, w, h float32) (*App, *ui.Tester) {
	t.Helper()
	a, _ := newTestApp(remoteSettings())
	p, cleanup := mobilePlaybackWithSpatial()
	t.Cleanup(cleanup)
	a.Player = p
	p.expanded.Set(true)
	tt := stillTester(a.View, w, h)
	t.Cleanup(tt.Close)
	tt.SetScale(1)
	tt.Advance(500 * time.Millisecond)
	tt.MoveTo(ui.Point{X: 320, Y: 360})
	tt.Advance(250 * time.Millisecond)
	return a, tt
}

func TestPlayerDesktopAfterPortrait(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	_, ref := expandedPlayerTester(t, 1280, 800)
	bounds := func(tt *ui.Tester, role ui.AccessRole, label string) ui.Rect {
		t.Helper()
		el, ok := tt.AccessByRole(role, label)
		if !ok || el.Offscreen {
			t.Fatalf("missing %q", label)
		}
		return el.Bounds
	}
	volume := bounds(ref, ui.RoleSlider, locales.PlayerVolume())
	mute := bounds(ref, ui.RoleButton, locales.PlayerUnmute())
	cover, ok := ref.Find(locales.AlbumArtworkLabel())
	if !ok || cover.W < 300 {
		t.Fatalf("missing artwork: %v", cover)
	}
	x, y := int(cover.X+cover.W/2), int(cover.Y+cover.H+6)
	_, tt := expandedPlayerTester(t, 390, 844)
	for _, w := range []float32{1048, 1280, 1440} {
		h := float32(800)
		if w == 1440 {
			h = 900
		}
		tt.Resize(w, h)
		mobileSettleFrames(tt, 5)
		for _, label := range []string{locales.PlayerSeek(), locales.PlayerVolume()} {
			if b := bounds(tt, ui.RoleSlider, label); b.H != 20 {
				t.Errorf("%g: %s height %g", w, label, b.H)
			}
		}
		if b := bounds(tt, ui.RoleButton, locales.PlayerUnmute()); b.W != 28 || b.H != 28 || w == 1280 && b != mute {
			t.Errorf("%g: mute %v, want desktop 28 DIP", w, b)
		}
		if w == 1280 {
			if b := bounds(tt, ui.RoleSlider, locales.PlayerVolume()); b != volume {
				t.Errorf("volume %v, fresh desktop %v", b, volume)
			}
		}
		tt.Resize(390, 844)
		mobileSettleFrames(tt, 4)
	}
	tt.Resize(1280, 800)
	mobileSettleFrames(tt, 4)
	if want, got := testPixel(t, ref, x, y), testPixel(t, tt, x, y); want != got {
		t.Errorf("shadow below cover at %d,%d: %v, fresh desktop %v", x, y, got, want)
	}
}

func TestPlayerPanesRoundTrip(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := expandedPlayerTester(t, 390, 844)
	click := func(label string) {
		t.Helper()
		tt.MoveTo(ui.Point{X: 310, Y: 350})
		tt.Advance(200 * time.Millisecond)
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
		mobileSettleFrames(tt, 4)
	}
	resize := func(w, h float32) { tt.Resize(w, h); mobileSettleFrames(tt, 5) }
	click(locales.PlayerQueue())
	click(locales.PlayerQueue())
	resize(1280, 800)
	if a.Player.pane.Peek() != closedPane || tt.HasText("Second Movement") {
		t.Error("closed queue reopened on desktop")
	}
	resize(390, 844)
	click(locales.PlayerQueue())
	resize(1280, 800)
	click(locales.PlayerLyrics())
	resize(390, 844)
	const lyricSample = "Lyric line 07 across the full portrait mobile stage"
	mobileSettleText(tt, lyricSample, 120)
	l, ok := tt.AccessByRole(ui.RoleButton, locales.PlayerLyrics())
	if !ok || !l.Checked || !tt.HasText(lyricSample) {
		t.Errorf("lyrics selection and content disagree: %+v", l)
	}
}

func TestSpatialToastClearsRibbonAfterResize(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := expandedPlayerTester(t, 1280, 800)
	ctrl := a.spatialControl()
	scene := ctrl.Scene
	ctrl.Scene = func() (spatial.SceneSnapshot, bool) {
		snap, ok := scene()
		snap.Objects = spatial.MaxObjects
		snap.Dynamic = snap.Objects - snap.Beds
		return snap, ok
	}
	if err := tt.Click(locales.PlayerSpatial()); err != nil {
		t.Fatal(err)
	}
	tt.Advance(500 * time.Millisecond)
	tt.MoveTo(ui.Point{X: 320, Y: 360})
	tt.Advance(250 * time.Millisecond)
	a.Store.SetOmniText("https://music.apple.com/jp/album/example/123")
	a.Store.PlaybackError("Spatial toast")
	a.Sync()
	for _, wh := range [][2]float32{{1280, 800}, {390, 844}, {1048, 800}, {1440, 900}} {
		w, h := wh[0], wh[1]
		tt.Resize(w, h)
		mobileSettleFrames(tt, 4)
		first, ok := tt.AccessByRole(ui.RoleButton, locales.PlayerSpatialObjectLabel(1))
		toast, hasToast := tt.Find("Spatial toast")
		if !ok || first.Offscreen || !hasToast {
			t.Fatalf("%g: channel %v, toast %v", w, first.Bounds, toast)
		}
		if toast.Y+toast.H+9 > first.Bounds.Y {
			t.Errorf("%g: toast %v covers channel %v", w, toast, first.Bounds)
		}
		if gap := first.Bounds.Y - toast.Y - toast.H; gap > 36 {
			t.Errorf("%g: hidden link dock displaced toast by %g", w, gap)
		}
		if w > 390 {
			last, ok := tt.AccessByRole(ui.RoleButton, locales.PlayerSpatialObjectLabel(spatial.MaxObjects))
			if !ok || last.Offscreen {
				t.Errorf("%g: last channel missing", w)
			}
			if title, ok := tt.Find("Orbit of Glass"); !ok || title.W >= 260 {
				t.Errorf("%g: track title stretches beyond its content: %v", w, title)
			}
			bulk, ok := tt.AccessByRole(ui.RoleButton, locales.PlayerSpatialMuteAll())
			if !ok || bulk.Offscreen || abs32(first.Bounds.X+bulk.Bounds.X+bulk.Bounds.W-w) > 2 {
				t.Errorf("%g: ribbon extents %v, %v", w, first.Bounds, bulk.Bounds)
			}
		}
	}
}

func TestPlayerHitAreasFollowDeckLayout(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	_, tt := expandedPlayerTester(t, 1280, 800)
	for _, tc := range []struct {
		w, h, slider, mute float32
		touch              bool
	}{
		{1280, 800, 20, 28, true}, {390, 844, 40, 36, true}, {844, 390, 40, 36, false}, {1280, 800, 20, 28, false},
	} {
		tt.Resize(tc.w, tc.h)
		tt.SetPreferences(ui.Preferences{NoHover: tc.touch, ReduceMotion: true})
		mobileSettleFrames(tt, 6)
		for _, label := range []string{locales.PlayerSeek(), locales.PlayerVolume()} {
			el, ok := tt.AccessByRole(ui.RoleSlider, label)
			if !ok || el.Offscreen || el.Bounds.H != tc.slider {
				t.Errorf("%g by %g: %s hit area %v, want height %g", tc.w, tc.h, label, el.Bounds, tc.slider)
			}
		}
		if el, ok := tt.AccessByRole(ui.RoleButton, locales.PlayerUnmute()); !ok || el.Offscreen || el.Bounds.W != tc.mute {
			t.Errorf("%g by %g: mute %v, want %g", tc.w, tc.h, el.Bounds, tc.mute)
		}
	}
}

func TestPortraitPaneReleasesMiniCover(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, tt := expandedPlayerTester(t, 390, 844)
	p := a.Player
	if !p.present.Peek() {
		t.Fatal("cover did not take over mini artwork")
	}
	p.togglePortraitPane(spatialPane)
	mobileSettleFrames(tt, 4)
	if p.portraitActivePane() != spatialPane {
		t.Fatalf("spatial pane did not open: %v", p.portraitActivePane())
	}
	a.exitSpatialPane()
	mobileSettleFrames(tt, 4)
	if !p.present.Peek() || p.portraitActivePane() != closedPane {
		t.Errorf("auto-exit lost original cover, pane=%v", p.portraitActivePane())
	}
	p.togglePortraitPane(queuePane)
	mobileSettleFrames(tt, 4)
	if p.present.Peek() {
		t.Error("queue without artwork still hides the mini cover")
	}
	tt.Resize(1280, 800)
	mobileSettleFrames(tt, 4)
	if !p.present.Peek() {
		t.Error("desktop cover did not resume ownership")
	}
}

func TestPlayerFocusSurvivesPortraitUnmount(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	_, tt := expandedPlayerTester(t, 390, 844)
	tt.Resize(1280, 800)
	mobileSettleFrames(tt, 6)
	if !tt.Focused(locales.PlayerSeek()) {
		t.Error("widening from cover lost the default timeline focus")
	}
	tt.Resize(390, 844)
	mobileSettleFrames(tt, 5)
	for range 2 {
		if err := tt.Click(locales.PlayerQueue()); err != nil {
			t.Fatal(err)
		}
		mobileSettleFrames(tt, 5)
	}
	tt.Resize(1280, 800)
	mobileSettleFrames(tt, 6)
	if !tt.Focused(locales.PlayerQueue()) {
		t.Error("widening lost focus on the queue toggle")
	}
}
