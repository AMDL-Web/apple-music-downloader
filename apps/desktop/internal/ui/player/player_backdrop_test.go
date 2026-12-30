package player

import (
	"image"
	"image/color"
	"testing"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/shader"

	"amdl/apps/desktop/internal/testkit"
)

// TestAlbumLightShaderShowsNoSpatialOrChromaticBanding exercises the full-resolution
// GPU albumLight shader (including its integrated float32 coverLight drop shadow)
// directly rather than the 96x64 CPU fallback canvas, verifying smooth dark
// jacket palettes remain free of 8-bit spatial and chromatic Mach rings.
func TestAlbumLightShaderShowsNoSpatialOrChromaticBanding(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)

	// Build a 4x4 dark jacket color grid matching PlayerBackdrop's 4x4 reduction.
	grid := image.NewRGBA(image.Rect(0, 0, 4, 4))
	palette := [4]color.RGBA{
		{58, 34, 82, 255},
		{32, 44, 78, 255},
		{76, 28, 56, 255},
		{24, 30, 54, 255},
	}
	for y := range 4 {
		for x := range 4 {
			grid.SetRGBA(x, y, palette[(x+y)%len(palette)])
		}
	}
	bmp := ui.NewBitmap(grid)

	vals := albumLight.NewValues()
	oldCol, newCol := albumLight.Uniform("Old"), albumLight.Uniform("New")
	clock, mixU := albumLight.Uniform("Time"), albumLight.Uniform("Blend")
	viewU, shadowU := albumLight.Uniform("View"), albumLight.Uniform("Shadow")

	const w, h = 560, 360
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill)).Draw(func(p *ui.Painter, r ui.Rect) {
			vals.Color(oldCol, s.Hex("#292038")).
				Color(newCol, s.Hex("#413b4c")).
				Float(clock, 1.8).
				Float(mixU, 1.0).
				Vec2(viewU, r.W, r.H).
				Vec4(shadowU, 170, 180, 110, 0.6)
			albumLight.Draw(p, r, shader.Options{
				Values: vals,
				Images: [4]*ui.Bitmap{bmp, bmp},
			})
		})
	}, w, h)
	t.Cleanup(tt.Close)
	tt.SetScale(1)
	tt.Frame()

	img := testkit.RenderImage(t, tt)
	testkit.AssertNoSpatialBanding(t, img, "player-album-light-fullres")
}
