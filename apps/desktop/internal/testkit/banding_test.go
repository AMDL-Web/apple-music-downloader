package testkit

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"testing"
)

func testIGN(x, y int) float64 {
	dot := float64(x)*0.06711056 + float64(y)*0.00583715
	f1 := dot - math.Floor(dot)
	v := 52.982919 * f1
	return (v - math.Floor(v)) - 0.5
}

func clampByte(v float64) uint8 {
	iv := int(math.Round(v))
	if iv < 0 {
		return 0
	}
	if iv > 255 {
		return 255
	}
	return uint8(iv)
}

func TestDetectSpatialBandingCatchesRealWorldBandingModes(t *testing.T) {
	t.Parallel()

	// 1. Clean IGN-dithered dark ramp passes; undithered ramp & 8-bit translucent overlays fail.
	const w, h = 720, 360
	cleanWall := image.NewRGBA(image.Rect(0, 0, w, h))
	undithered := image.NewRGBA(image.Rect(0, 0, w, h))
	scrim8Bit := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			u := float64(x) / float64(w-1)
			rf, gf, bf := 16.0+14.0*u, 22.0+16.0*u, 34.0+22.0*u
			n := testIGN(x, y)
			cleanPx := color.RGBA{R: clampByte(rf + n), G: clampByte(gf + n), B: clampByte(bf + n), A: 255}
			cleanWall.SetRGBA(x, y, cleanPx)
			undithered.SetRGBA(x, y, color.RGBA{R: clampByte(rf), G: clampByte(gf), B: clampByte(bf), A: 255})
			scrim8Bit.SetRGBA(x, y, color.RGBA{
				R: clampByte(float64(cleanPx.R) * 0.55),
				G: clampByte(float64(cleanPx.G) * 0.55),
				B: clampByte(float64(cleanPx.B) * 0.55),
				A: 255,
			})
		}
	}
	AssertNoSpatialBanding(t, cleanWall, "clean-dithered-wallpaper")
	if got := DetectSpatialBanding(undithered); len(got) == 0 {
		t.Fatal("expected undithered slow dark gradient to fail spatial banding check")
	}
	if got := DetectSpatialBanding(scrim8Bit); len(got) == 0 {
		t.Fatal("expected 8-bit 45% scrim over dithered wallpaper to fail spatial banding check")
	}

	// 2. Wide 24px-ramp + 36px-shelf Mach bands masked by ±1 dither (adjacent 1px step < 0.05,
	// so naive 1px jump checks miss 100% of it, while multi-scale wave detection catches it).
	wideRamp := image.NewRGBA(image.Rect(0, 0, 960, 400))
	for y := range 400 {
		for x := range 960 {
			p := float64(x) / 60.0
			k := math.Floor(p)
			f := p - k
			shelf := k
			if f > 0.6 {
				u := (f - 0.6) / 0.4
				shelf += u * u * (3 - 2*u)
			}
			n := testIGN(x, y)
			wideRamp.SetRGBA(x, y, color.RGBA{
				R: clampByte(26.0 + shelf*1.0 + n),
				G: clampByte(14.0 + shelf*0.35 + n),
				B: clampByte(30.0 + shelf*0.8 + n),
				A: 255,
			})
		}
	}
	if got := DetectSpatialBanding(wideRamp); len(got) == 0 {
		t.Fatal("expected wide 24px-ramp Mach bands masked by dither to fail")
	}

	// 3. Wide-gamut 8-bit re-quantization (sRGB 8-bit -> BT.2020 & Display-P3 8-bit without dithering)
	// produces concentric chromatic hue rings that must be caught.
	srgbRadial := image.NewRGBA(image.Rect(0, 0, 1280, 520))
	srgbCrimson := image.NewRGBA(image.Rect(0, 0, 1280, 520))
	for y := range 520 {
		for x := range 1280 {
			dx := (float64(x) - 320.0) / 820.0
			dy := (float64(y) - 200.0) / 500.0
			g := math.Exp(-1.65 * (dx*dx + dy*dy))
			n := testIGN(x, y) * (254.0 / 255.0)
			srgbRadial.SetRGBA(x, y, color.RGBA{
				R: clampByte(16.0 + 30.0*g + n),
				G: clampByte(19.0 + 40.0*g + n),
				B: clampByte(34.0 + 50.0*g + n),
				A: 255,
			})
			srgbCrimson.SetRGBA(x, y, color.RGBA{
				R: clampByte(22.0 + 68.0*g + n),
				G: clampByte(12.0 + 10.0*g + n),
				B: clampByte(28.0 + 30.0*g + n),
				A: 255,
			})
		}
	}
	AssertNoSpatialBanding(t, srgbRadial, "clean-srgb-radial")
	AssertNoSpatialBanding(t, srgbCrimson, "clean-srgb-crimson")
	if got := DetectSpatialBanding(SimulateWideGamut8BitRequantization(srgbRadial, true)); len(got) == 0 {
		t.Fatal("expected BT.2020 8-bit re-quantized chromatic Mach rings to fail")
	}
	if got := DetectSpatialBanding(SimulateWideGamut8BitRequantization(srgbCrimson, false)); len(got) == 0 {
		t.Fatal("expected Display-P3 8-bit re-quantized crimson Mach rings to fail")
	}

	// 4. Localized 8-bit shadow swath inside a large clean canvas must not be diluted away.
	largeLocal := image.NewRGBA(image.Rect(0, 0, 1440, 900))
	for y := range 900 {
		for x := range 1440 {
			rf, gf, bf := 18.0+float64(x)*0.012, 21.0+float64(x)*0.015, 32.0+float64(x)*0.020
			n := testIGN(x, y)
			c := color.RGBA{R: clampByte(rf + n), G: clampByte(gf + n), B: clampByte(bf + n), A: 255}
			if y >= 340 && y < 560 && x >= 460 && x < 1060 {
				dx := float64(x-460) / 85.0
				a := 0.42 * 0.5 * math.Erfc((dx-1.5)/math.Sqrt2)
				c = color.RGBA{
					R: clampByte(float64(c.R) * (1 - a)),
					G: clampByte(float64(c.G) * (1 - a)),
					B: clampByte(float64(c.B) * (1 - a)),
					A: 255,
				}
			}
			largeLocal.SetRGBA(x, y, c)
		}
	}
	if got := DetectSpatialBanding(largeLocal); len(got) == 0 {
		t.Fatal("expected localized 8-bit shadow swath on large canvas to fail")
	}

	// 5. Solid theme with embedded 8x8 DCT photo macroblock checkerboard must pass cleanly.
	solidWithPhoto := image.NewRGBA(image.Rect(0, 0, 1280, 800))
	draw.Draw(solidWithPhoto, solidWithPhoto.Bounds(), &image.Uniform{C: color.RGBA{16, 18, 25, 255}}, image.Point{}, draw.Src)
	draw.Draw(solidWithPhoto, image.Rect(956, 396, 1140, 660), &image.Uniform{C: color.RGBA{180, 70, 110, 255}}, image.Point{}, draw.Src)
	for gy := range 32 {
		for gx := range 22 {
			v := uint8(210 + ((gx*3 + gy*5) % 4))
			r := image.Rect(960+gx*8, 400+gy*8, 960+(gx+1)*8, 400+(gy+1)*8)
			draw.Draw(solidWithPhoto, r, &image.Uniform{C: color.RGBA{v, v + 8, v + 12, 255}}, image.Point{}, draw.Src)
		}
	}
	AssertNoSpatialBanding(t, solidWithPhoto, "solid-ui-with-embedded-dct-photo")
}
