package ui

import (
	"image"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestDeckWasmGlassSamplesAlbumLightAndFallsBack(t *testing.T) {
	ui.TakeTurn(t)
	prevMode := deckPopoverGlassModeForTest
	deckPopoverGlassModeForTest = deckPopoverGlassWasm
	t.Cleanup(func() { deckPopoverGlassModeForTest = prevMode })

	p := NewPlayback()
	prevCv, curCv := ui.NewCanvas(4, 4), ui.NewCanvas(4, 4)
	seeded := false
	ready := ui.NewSignal(true)

	const w, h = 320, 180
	tt := ui.NewTester(func() {
		box := ui.Box().Style(s.Width(w), s.Height(h)).Draw(func(paint *ui.Painter, r ui.Rect) {
			if !seeded {
				seeded = true
				prevCv.Draw(paint, func(q *ui.Painter) {
					q.Fill(ui.Rect{W: 4, H: 4}, s.Hex("#d93870"), 0)
				})
				curCv.Draw(paint, func(q *ui.Painter) {
					q.Fill(ui.Rect{W: 2, H: 4}, s.Hex("#e04080"), 0)
					q.Fill(ui.Rect{X: 2, W: 2, H: 4}, s.Hex("#2870e8"), 0)
				})
			}
			p.light = playerLightSnap{
				prev:     prevCv,
				cur:      curCv,
				oldColor: s.Hex("#d93870"),
				newColor: s.Hex("#4a2890"),
				phase:    1.2,
				blend:    1,
				view:     r,
				ready:    ready.Peek(),
			}
			paint.Fill(r, s.Hex("#08080c"), 0)
			mat := &deckWasmGlass{p: p}
			mat.PaintMaterial(paint, ui.Rect{X: 30, Y: 30, W: 260, H: 120}, [4]float32{18, 18, 18, 18})
		})
		ui.Effect(func() { _ = ready.Get(); box.Repaint() })
	}, w, h)
	defer tt.Close()
	tt.SetScale(1)
	tt.Frame()
	img := testImage(t, tt)

	// Verify the glass panel inherits lively cover colors (non-flat) and has a
	// brighter specular rim along the top edge than the interior.
	interior := img.RGBAAt(160, 90)
	rim := img.RGBAAt(160, 31)
	if interior.A == 0 {
		t.Fatal("expected opaque interior glass pixels")
	}
	if int(rim.R)+int(rim.G)+int(rim.B) <= int(interior.R)+int(interior.G)+int(interior.B)+10 {
		t.Fatalf("expected brighter specular top rim than interior: rim=%v interior=%v", rim, interior)
	}
	left := img.RGBAAt(70, 90)
	right := img.RGBAAt(250, 90)
	diff := absInt(int(left.R)-int(right.R)) + absInt(int(left.G)-int(right.G)) + absInt(int(left.B)-int(right.B))
	if diff < 4 {
		t.Fatalf("expected live albumLight spatial color gradient across glass panel, got left=%v right=%v", left, right)
	}
	ready.Set(false)
	tt.Frame()
	flat := testImage(t, tt)
	fallback := flat.RGBAAt(70, 90)
	if fallback == flat.RGBAAt(10, 90) || fallback != flat.RGBAAt(250, 90) {
		t.Fatalf("missing flat fallback when album light is unavailable: %v", fallback)
	}

	// Software / unaccelerated Wasm fallback must stay >= 0.96 opaque over
	// bright artwork/title text so nothing bleeds through the menu (w16-web-wasm-deep-09).
	deckPopoverGlassModeForTest = deckPopoverGlassAuto
	whiteTT := ui.NewTester(func() {
		ui.Box().Style(s.Width(w), s.Height(h)).Draw(func(paint *ui.Painter, r ui.Rect) {
			paint.Fill(r, s.RGB(255, 255, 255), 0)
			mat := &deckWasmGlass{p: p}
			mat.PaintMaterial(paint, ui.Rect{X: 30, Y: 30, W: 260, H: 120}, [4]float32{18, 18, 18, 18})
		})
	}, w, h)
	defer whiteTT.Close()
	whiteTT.SetScale(1)
	whiteTT.Frame()
	overWhite := testImage(t, whiteTT).RGBAAt(160, 90)
	// Over #ffffff with base (16, 19, 28) at alpha >= 0.96, R <= 16*0.96 + 255*0.04 = 26.
	if overWhite.R > 28 || overWhite.G > 31 || overWhite.B > 40 {
		t.Fatalf("software Wasm popover fallback bled white background through: %v (want >= 0.96 opacity)", overWhite)
	}
}

func TestCoverIconShadowPrebakesOncePerKeyAndFallsBackOnCPU(t *testing.T) {
	ui.TakeTurn(t)
	prevForce := coverShadowForceForTest
	coverShadowForceForTest = true
	t.Cleanup(func() { coverShadowForceForTest = prevForce })

	p := NewPlayback()
	playing := ui.NewSignal(false)
	const w, h = 96, 96
	tt := ui.NewTester(func() {
		box := ui.Box().Style(s.Width(w), s.Height(h)).Draw(func(paint *ui.Painter, r ui.Rect) {
			paint.Fill(r, s.RGB(255, 255, 255), 0)
			ic := icPlayerPlay
			if playing.Peek() {
				ic = icPlayerPause
			}
			p.paintCoverIconShadow(paint, r, ic, 24)
		})
		ui.Effect(func() {
			_ = playing.Get()
			box.Repaint()
		})
	}, w, h)
	defer tt.Close()
	tt.SetScale(1)

	darkPixels := func(img *image.RGBA) int {
		n := 0
		for i := 0; i < len(img.Pix); i += 4 {
			if img.Pix[i] < 245 {
				n++
			}
		}
		return n
	}

	tt.Frame()
	if p.iconShadowBakes != 1 {
		t.Fatalf("expected 1 shadow bake, got %d", p.iconShadowBakes)
	}
	t.Run("shadow-pixels", func(t *testing.T) {
		if got := darkPixels(testImage(t, tt)); got < 120 {
			t.Fatalf("expected diffused soft shadow pixels over white ground, got %d", got)
		}
	})
	// Steady frame reuses cached shadow canvas.
	tt.Frame()
	if p.iconShadowBakes != 1 {
		t.Fatalf("shadow rebaked on steady frame: %d", p.iconShadowBakes)
	}
	// Toggling play -> pause bakes the second icon once.
	playing.Set(true)
	tt.Frame()
	if p.iconShadowBakes != 2 {
		t.Fatalf("expected 2 shadow bakes after icon switch, got %d", p.iconShadowBakes)
	}
	// Switching 1x -> 2x scale bakes 2x Retina shadow once.
	tt.SetScale(2)
	tt.Frame()
	if p.iconShadowBakes != 3 {
		t.Fatalf("expected 3 shadow bakes after scale 1x->2x, got %d", p.iconShadowBakes)
	}

	// Unaccelerated CPU production path does 0 shader bakes.
	coverShadowForceForTest = false
	cpuP := NewPlayback()
	cpuTT := ui.NewTester(func() {
		ui.Box().Style(s.Width(w), s.Height(h)).Draw(func(paint *ui.Painter, r ui.Rect) {
			paint.Fill(r, s.RGB(255, 255, 255), 0)
			cpuP.paintCoverIconShadow(paint, r, icPlayerPlay, 24)
		})
	}, w, h)
	defer cpuTT.Close()
	cpuTT.SetScale(1)
	cpuTT.Frame()
	if cpuP.iconShadowBakes != 0 {
		t.Fatalf("expected 0 shadow bakes on unaccelerated CPU painter, got %d", cpuP.iconShadowBakes)
	}
	t.Run("fallback-pixels", func(t *testing.T) {
		if got := darkPixels(testImage(t, cpuTT)); got < 100 {
			t.Fatalf("missing CPU fallback shadow on white ground: %d dark pixels", got)
		}
	})
}

func TestSpatialPromptBlurBakesOnceAcrossMixAndReuses(t *testing.T) {
	ui.TakeTurn(t)
	prevForce := spatialBlurForceForTest
	spatialBlurForceForTest = true
	t.Cleanup(func() { spatialBlurForceForTest = prevForce })

	st := newSpatialStageState(nil)
	mixSig := ui.NewSignal(float32(0))
	const w, h = 420, 280
	tt := ui.NewTester(func() {
		box := ui.Box().Style(s.Width(w), s.Height(h)).Draw(func(paint *ui.Painter, r ui.Rect) {
			paint.Fill(r, s.Hex("#0e101c"), 0)
			st.paintWithPromptBlur(paint, r, mixSig.Peek())
		})
		ui.Effect(func() {
			_ = mixSig.Get()
			box.Repaint()
		})
	}, w, h)
	defer tt.Close()
	tt.SetScale(1)

	// Sharp idle frame triggers zero prompt blur bakes.
	tt.Frame()
	if st.promptBlur.bakes != 0 {
		t.Fatalf("expected 0 prompt blur bakes at mix=0, got %d", st.promptBlur.bakes)
	}

	// Crossfade + steady blurred prompt bakes the 0.5x canvas exactly once.
	for _, mix := range []float32{0.35, 0.75, 1.0, 1.0} {
		mixSig.Set(mix)
		tt.Frame()
		if st.promptBlur.bakes != 1 {
			t.Fatalf("at mix=%.2f expected exactly 1 prompt blur bake, got %d", mix, st.promptBlur.bakes)
		}
	}

	// Pure CPU production path skips shader baking cleanly.
	spatialBlurForceForTest = false
	cpuSt := newSpatialStageState(nil)
	cpuTT := ui.NewTester(func() {
		ui.Box().Style(s.Width(w), s.Height(h)).Draw(func(paint *ui.Painter, r ui.Rect) {
			paint.Fill(r, s.Hex("#0e101c"), 0)
			cpuSt.paintWithPromptBlur(paint, r, 1.0)
		})
	}, w, h)
	defer cpuTT.Close()
	cpuTT.SetScale(1)
	cpuTT.Frame()
	if cpuSt.promptBlur.bakes != 0 {
		t.Fatalf("expected 0 prompt blur bakes on unaccelerated CPU painter, got %d", cpuSt.promptBlur.bakes)
	}
}
