package ui

import (
	"testing"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/apps/desktop/internal/mode"
	"amdl/internal/client"
	"amdl/internal/themes"
)

// A view opened before the GPU is ready can switch from the CPU mask
// to the normal compositing shader at any scroll position. Check the
// whole falloff, including a partially revealed edge, on both scales.
func TestScrollFadeDuringGPUPreparation(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	const height = 120
	for _, edges := range [][2]float32{{0, scrollFade}, {scrollFade, 0}, {7.25, scrollFade}, {scrollFade, scrollFade}} {
		top, bottom := edges[0], edges[1]
		tt := stillTester(func() {
			ui.Current().Root().Style(s.Background(s.RGB(0, 0, 0)))
			ui.Row().Children(func() {
				stripe := func() ui.Element {
					return ui.Box().Style(s.Width(12), s.Height(height), s.Background(s.RGB(255, 255, 255)))
				}
				stripe().Mask(scrollEdgeMask(height, top, bottom))
				v := edgeFade.NewValues()
				v.Float(edgeFadeTop, top).Float(edgeFadeBottom, bottom)
				stripe().Effect(edgeFade.Effect(shader.Options{Values: v}))
			})
		}, 24, height)
		t.Cleanup(tt.Close)
		for _, scale := range []float32{1, 2} {
			tt.SetScale(scale)
			tt.Frame()
			img := testImage(t, tt)
			for y := 0; y < img.Bounds().Dy(); y++ {
				a, b := int(img.RGBAAt(int(6*scale), y).R), int(img.RGBAAt(int(18*scale), y).R)
				if d := a - b; d < -4 || d > 4 || (y == int(56*scale) && a != 255) {
					t.Fatalf("edges %v at %gx, row %d: mask %d, shader %d", edges, scale, y, a, b)
				}
			}
		}
	}
}

// The hold can sleep. Once the thumb is fading, every display frame
// must be requested, including on displays faster than a 16 ms timer.
func TestScrollbarFadeFollowsFrames(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.ScrollbarsAlways = false
	var c *ui.Context
	tt := ui.NewTester(func() {
		c = ui.Current()
		a.scrollbars()
	}, 240, 100)
	defer tt.Close()
	for range 2 {
		a.noteScrolled(c)
		tt.Frame()
		tt.Advance(scrollHold / 2)
		if tt.FrameRequested() || a.sig.scrollAlpha.Peek() == 0 {
			t.Fatal("a scroll should cancel any fade and hold a visible thumb without polling")
		}
		tt.Advance(scrollHold/2 + time.Millisecond)
		if !tt.FrameRequested() || a.sig.scrolling.Peek() {
			t.Fatal("the hold ended without handing the fade to the display clock")
		}
		before := a.sig.scrollAlpha.Peek()
		tt.Frame()
		if v := a.sig.scrollAlpha.Peek(); v <= 0 || v >= before {
			t.Fatalf("thumb did not fade on the next display frame, %g to %g", before, v)
		}
	}
	tt.Advance(scrollFadeOut)
	if tt.FrameRequested() || a.sig.scrollAlpha.Peek() != 0 {
		t.Fatal("thumb did not settle at the end of the fade")
	}
}

// Regression test: on solid themes, album/activity scroll lists must keep using
// lightweight solid scrims during album flights instead of falling back to the
// full-viewport WebGL2 edgeFade ColorEffect FBO when a.fly.moving is true.
func TestSolidDetailScrollEdgeFadeAvoidsEffectDuringFlight(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.Theme = "dark"
	a.EdgeFades = true

	// At rest and during grow flights, solid scrims stay at full opacity.
	if got := a.detailEdgeFadeOpacity(); got != 1 {
		t.Fatalf("rest detailEdgeFadeOpacity = %v, want 1", got)
	}
	a.fly = flight{moving: true, grow: true, under: ScreenQueue, q: 0.4}
	if got := a.detailEdgeFadeOpacity(); got != 1 {
		t.Fatalf("growing detailEdgeFadeOpacity = %v, want 1", got)
	}

	// During Queue hero flight, scrim opacity fades smoothly with the lower
	// panel's ground and light rather than snapping off/on at flight edges.
	a.fly = flight{moving: true, under: ScreenQueue, q: 0.2}
	if got := a.detailEdgeFadeOpacity(); got != 0 {
		t.Fatalf("early open detailEdgeFadeOpacity = %v, want 0", got)
	}
	a.fly = flight{moving: true, under: ScreenQueue, q: 0.8}
	if got := a.detailEdgeFadeOpacity(); got <= 0.5 || got >= 1 {
		t.Fatalf("late open detailEdgeFadeOpacity = %v, want in (0.5, 1)", got)
	}

	// Verify scrollEffect with solid=true keeps sc.Effect(nil) while a.fly.moving
	// is true on a solid theme, instead of toggling edgeFade FBO on.
	st := ui.NewScrollState()
	st.ScrollTo(0, 0)
	var listEl ui.Element
	tt := ui.NewTester(func() {
		a.fly = flight{moving: true, under: ScreenQueue, q: 0.5}
		ui.Box().Style(s.Width(200), s.Height(100)).Children(func() {
			listEl = ui.Column().Style(s.Width(200), s.Height(100), s.Overflow(s.Scroll)).TrackScroll(st)
			listEl.Children(func() {
				ui.Box().Style(s.Width(200), s.Height(400), s.Background(s.RGB(200, 200, 200)))
			})
			a.fadeEdgesSolid("album", listEl, st, detailGround, a.detailEdgeFadeOpacity)
		})
	}, 200, 100)
	defer tt.Close()
	tt.SetDark(true)
	tt.Frame()
	if st.MaxY() <= 1 {
		t.Fatalf("expected scrollable content, got MaxY=%v", st.MaxY())
	}
	// Because detailEdgeFadeOpacity is 0 at q=0.5 (light=0.5 -> smoothstep(0.5,1,0.5)=0)
	// and edgeFade ColorEffect is NOT attached, the bottom edge pixel remains
	// bright (200) instead of being faded to black by the offscreen edgeFade shader.
	px := testImage(t, tt).RGBAAt(100, 98)
	if px.G < 180 {
		t.Fatalf("solid list fell back to offscreen edgeFade ColorEffect during flight: bottom pixel=%v, want bright >=180", px)
	}
}

// Switching dark <-> light theme must repaint solidScrollEdgeFade immediately
// even though adaptiveInk.Ground keeps the same style.Custom token identity.
func TestSolidScrollEdgeFadeUpdatesOnThemeSwitch(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	a, _ := newTestApp(remoteSettings())
	a.EdgeFades = true
	a.Theme = "dark"
	st := ui.NewScrollState()
	tt := ui.NewTester(func() {
		c := ui.Current()
		a.ensureSignals()
		ui.Effect(func() {
			_ = a.sig.theme.Get()
			_ = a.sig.revThemes.Get()
			_ = a.sig.revThemeDraft.Get()
			a.syncTheme(c)
		})
		ui.OnCleanup(func() { a.forgetTheme(c) })
		ui.Box().Style(s.Width(100), s.Height(100)).Children(func() {
			listEl := ui.Column().Style(s.Width(100), s.Height(100), s.Overflow(s.Scroll)).TrackScroll(st)
			listEl.Children(func() {
				ui.Box().Style(s.Width(100), s.Height(400), s.Background(s.RGB(255, 0, 0)))
			})
			a.fadeEdgesSolid("test", listEl, st, func() s.Color { return adaptiveInk.Ground }, nil)
		})
	}, 100, 100)
	defer tt.Close()
	tt.SetScale(1)
	tt.Frame()
	st.ScrollTo(0, scrollFade)
	tt.Frame()
	tt.Frame()
	darkTop := testImage(t, tt).RGBAAt(50, 0)
	if darkTop.R > 40 || darkTop.G > 40 || darkTop.B > 50 {
		t.Fatalf("expected dark ground at top edge, got %v", darkTop)
	}

	a.Theme = "light"
	a.syncAppFields()
	tt.Frame()
	lightTop := testImage(t, tt).RGBAAt(50, 0)
	if lightTop.R < 220 || lightTop.G < 220 || lightTop.B < 220 {
		t.Fatalf("expected light ground after theme switch, got %v (stale dark gradient?)", lightTop)
	}

	a.Theme = "dark"
	a.syncAppFields()
	tt.Frame()
	darkAgain := testImage(t, tt).RGBAAt(50, 0)
	if darkAgain.R > 40 || darkAgain.G > 40 || darkAgain.B > 50 {
		t.Fatalf("expected dark ground after switching back, got %v", darkAgain)
	}
}

// Regression test: on Album Glass / wallpaper themes, scrollPane must use
// zero-FBO 28-DIP wallpaper edge strips instead of wrapping the entire
// ScrollView in wallpaperGlass.Effect, preserving MyGo copyMoved reuse and
// keeping per-scroll offscreen FBO layers at zero.
func TestAlbumGlassScrollRestoresCopyMovedAndZeroFBO(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	prefs := mode.DefaultSettings()
	prefs.Mode = mode.Standalone
	a, act := newTestApp(prefs)
	a.Act = applyingActions{fakeActions: act, app: a}
	a.Theme = "dark"
	a.EdgeFades = true
	a.Store.Conn.Phase = client.Live
	a.Store.SetActiveTheme(themes.Selection{ThemeID: "album-glass"})
	a.Store.Loaded = true
	a.SyncStore()

	tt := ui.NewTester(a.View, 1280, 800)
	defer tt.Close()
	tt.SetScale(1)
	tt.SetDark(true)
	a.Go(ScreenSettings)
	for range 20 {
		tt.Advance(20 * time.Millisecond)
	}
	// Prime scrolling so top and bottom edge fade bands are active.
	tt.Scroll(ui.Point{X: 800, Y: 450}, 0, 120)
	tt.Frame()
	tt.Frame()

	before := tt.Stats()
	for range 6 {
		tt.Scroll(ui.Point{X: 800, Y: 450}, 0, 20)
		tt.Frame()
	}
	after := tt.Stats()
	if moved := after.Moved - before.Moved; moved <= 0 {
		t.Fatalf("expected Album Glass Settings scroll to hit copyMoved (Moved > 0), got Moved=%d Painted=%d Layers=%d",
			moved, after.Painted-before.Painted, after.Layers-before.Layers)
	}
	if layers := after.Layers - before.Layers; layers != 0 {
		t.Fatalf("expected 0 offscreen scroll FBO layers on Album Glass Settings scroll, got Layers=%d", layers)
	}
}
