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

func TestRenderDirectDisplayP38BitEliminatesRequantizationBanding(t *testing.T) {
	t.Parallel()

	const w, h = 1280, 520
	// Dark purple/plum radial backdrop: quantizing into 8-bit sRGB first and
	// letting a wide-gamut browser/compositor re-quantize into Display-P3
	// introduces visible chromatic Mach rings, whereas converting float32
	// sRGB -> Display-P3 directly and applying chroma-decorrelated IGN dither
	// once in Display-P3 stays completely banding-free.
	evalPurple := func(x, y int) [3]float64 {
		dx := (float64(x) - 320.0) / 820.0
		dy := (float64(y) - 200.0) / 500.0
		g := math.Exp(-1.65 * (dx*dx + dy*dy))
		return [3]float64{
			(22.0 + 68.0*g) / 255.0,
			(12.0 + 10.0*g) / 255.0,
			(30.0 + 42.0*g) / 255.0,
		}
	}

	srgb8 := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			c := evalPurple(x, y)
			n := testIGN(x, y) * (254.0 / 255.0)
			srgb8.SetRGBA(x, y, color.RGBA{
				R: clampByte(c[0]*255.0 + n),
				G: clampByte(c[1]*255.0 + n),
				B: clampByte(c[2]*255.0 + n),
				A: 255,
			})
		}
	}
	AssertNoSpatialBanding(t, srgb8, "srgb-8bit-purple-radial")

	requantizedP3 := SimulateWideGamut8BitRequantization(srgb8, false)
	if got := DetectSpatialBanding(requantizedP3); len(got) == 0 {
		t.Fatal("expected 8-bit sRGB -> Display-P3 requantized dark purple radial backdrop to fail DetectSpatialBanding")
	}

	directP3 := RenderDirectDisplayP38Bit(w, h, evalPurple)
	if got := DetectSpatialBanding(directP3); len(got) != 0 {
		t.Fatalf("expected direct float32 -> Display-P3 8-bit output to pass DetectSpatialBanding, got %d finding(s): %s", len(got), got[0].Message)
	}

	// Neutral gray ramp must preserve exact R == G == B (no chromatic grain)
	// and pass banding detection.
	grayP3 := RenderDirectDisplayP38Bit(640, 240, func(x, y int) [3]float64 {
		u := float64(x) / 639.0
		v := (16.0 + 36.0*u) / 255.0
		return [3]float64{v, v, v}
	})
	for y := range 240 {
		for x := range 640 {
			p := grayP3.RGBAAt(x, y)
			if p.R != p.G || p.G != p.B {
				t.Fatalf("neutral gray pixel (%d,%d) = %v broke monochrome R==G==B in Display-P3 direct output", x, y, p)
			}
		}
	}
	AssertNoSpatialBanding(t, grayP3, "direct-p3-neutral-gray")

	// Exact 8-bit solid neutral ground must stay strictly noise-free.
	const wantSolid uint8 = 18
	solidP3 := RenderDirectDisplayP38Bit(128, 128, func(x, y int) [3]float64 {
		v := float64(wantSolid) / 255.0
		return [3]float64{v, v, v}
	})
	for y := range 128 {
		for x := range 128 {
			p := solidP3.RGBAAt(x, y)
			if p.R != wantSolid || p.G != wantSolid || p.B != wantSolid {
				t.Fatalf("exact solid ground (%d,%d) = %v, want (%d,%d,%d)", x, y, p, wantSolid, wantSolid, wantSolid)
			}
		}
	}
}

func resampleBilinearRGBA(src *image.RGBA, dstW, dstH int) *image.RGBA {
	srcW, srcH := src.Bounds().Dx(), src.Bounds().Dy()
	dst := image.NewRGBA(image.Rect(0, 0, dstW, dstH))
	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)
	for y := range dstH {
		sy := (float64(y)+0.5)*scaleY - 0.5
		y0 := int(math.Floor(sy))
		wy := sy - float64(y0)
		y1 := min(srcH-1, max(0, y0+1))
		y0 = min(srcH-1, max(0, y0))
		for x := range dstW {
			sx := (float64(x)+0.5)*scaleX - 0.5
			x0 := int(math.Floor(sx))
			wx := sx - float64(x0)
			x1 := min(srcW-1, max(0, x0+1))
			x0 = min(srcW-1, max(0, x0))

			o00 := src.PixOffset(x0, y0)
			o10 := src.PixOffset(x1, y0)
			o01 := src.PixOffset(x0, y1)
			o11 := src.PixOffset(x1, y1)
			off := dst.PixOffset(x, y)
			for ch := range 3 {
				top := float64(src.Pix[o00+ch])*(1-wx) + float64(src.Pix[o10+ch])*wx
				bot := float64(src.Pix[o01+ch])*(1-wx) + float64(src.Pix[o11+ch])*wx
				dst.Pix[off+ch] = clampByte(top*(1-wy) + bot*wy)
			}
			dst.Pix[off+3] = 255
		}
	}
	return dst
}

// TestFractionalDPR1PxStretchCancelsDitherAndNearestPixelAlignmentPasses is a
// failing-before-fix regression test for browser fractional DPR viewports
// (e.g. 1437x897 CSS px at DPR 1.6 -> 2299.2x1435.2). Over-allocating the
// WebGL2 canvas with ceil (2300x1436) causes the browser compositor to
// bilinearly resample to round (2299x1435), periodically canceling pixel-locked
// IGN dithering across the screen and failing DetectSpatialBanding. Aligning
// the canvas to round (2299x1435) eliminates resampling and passes cleanly.
func TestFractionalDPR1PxStretchCancelsDitherAndNearestPixelAlignmentPasses(t *testing.T) {
	t.Parallel()

	// Use the exact 1.6x fractional-DPR aspect ratio on a compact 719x449 DIP
	// viewport (719*1.6 = 1150.4 -> round 1150 vs ceil 1151; 449*1.6 = 718.4 ->
	// round 718 vs ceil 719) so -race CI runs quickly while exercising the
	// identical 1px compositor bilinear phase sweep.
	const (
		ceilW, ceilH   = 1151, 719
		roundW, roundH = 1150, 718
	)
	evalAurora := func(w, h int) func(x, y int) [3]float64 {
		return func(x, y int) [3]float64 {
			u := float64(x) / float64(w-1)
			v := float64(y) / float64(h-1)
			g1 := math.Exp(-2.1 * ((u-0.28)*(u-0.28) + (v-0.32)*(v-0.32)))
			g2 := math.Exp(-2.4 * ((u-0.76)*(u-0.76) + (v-0.66)*(v-0.66)))
			return [3]float64{
				(15.0 + 34.0*g1 + 12.0*g2) / 255.0,
				(17.0 + 18.0*g1 + 28.0*g2) / 255.0,
				(28.0 + 52.0*g1 + 36.0*g2) / 255.0,
			}
		}
	}

	unalignedBacking := RenderDirectDisplayP38Bit(ceilW, ceilH, evalAurora(ceilW, ceilH))
	compositedStretched := resampleBilinearRGBA(unalignedBacking, roundW, roundH)
	if got := DetectSpatialBanding(compositedStretched); len(got) == 0 {
		t.Fatal("expected 1px ceil->round bilinear compositor stretch on fractional DPR to cancel IGN dither and fail DetectSpatialBanding")
	}

	aligned := RenderDirectDisplayP38Bit(roundW, roundH, evalAurora(roundW, roundH))
	AssertNoSpatialBanding(t, aligned, "fractional-dpr-nearest-pixel-aligned-p3")
}

// TestSinglePassTargetGamutDitherAvoidsDoubleDitherGrainAndMasking verifies
// that dithering once in Display-P3 (skipping finishBackdrop's sRGB pre-dither
// when outputDithered() is true) keeps smooth gradients genuinely inspectable
// by buildBandingGrid (waveSmooth blocks preserved rather than noise-masked as
// high-frequency solid/texture) while reducing opponent-chroma grain RMS by
// >=18% compared to stacked sRGB + Display-P3 double dithering.
func TestSinglePassTargetGamutDitherAvoidsDoubleDitherGrainAndMasking(t *testing.T) {
	t.Parallel()

	const w, h = 640, 320
	evalSlowChromatic := func(x, y int) [3]float64 {
		// 2D diagonal aurora ramp (~3.1 levels across an 8x8 block):
		// single-pass ±0.5 dither stays within waveSmooth (span <= 4, no >3px
		// jump), whereas stacked ±1.0 double-dither pushes 8x8 block spans to 5
		// and drops blocks into solid/high-frequency classification.
		u := 0.55*(float64(x)/float64(w-1)) + 0.45*(float64(y)/float64(h-1))
		return [3]float64{
			(18.0 + 172.0*u) / 255.0,
			(16.0 + 92.0*u) / 255.0,
			(30.0 + 206.0*u) / 255.0,
		}
	}

	singleP3 := RenderDirectDisplayP38Bit(w, h, evalSlowChromatic)
	AssertNoSpatialBanding(t, singleP3, "single-pass-p3-dither")

	// Simulate legacy double-dither: finishBackdrop pre-dithers in float32 sRGB
	// at pixel (x+0.5, y+0.5) before effect.glsl converts to Display-P3 and
	// dithers a second time at pixel + (19, 47).
	ignUnit := func(px, py float64) float64 {
		dot := px*0.06711056 + py*0.00583715
		f1 := dot - math.Floor(dot)
		v := 52.982919 * f1
		return (v - math.Floor(v)) - 0.5
	}
	doubleP3 := RenderDirectDisplayP38Bit(w, h, func(x, y int) [3]float64 {
		c := evalSlowChromatic(x, y)
		px, py := float64(x)+0.5, float64(y)+0.5
		hi := max(c[0], max(c[1], c[2]))
		lo := min(c[0], min(c[1], c[2]))
		chroma := max(0.0, min(1.0, (hi-lo)*(255.0/4.0)))
		n := [3]float64{
			ignUnit(px, py),
			ignUnit(px+17.0*chroma, py+29.0*chroma),
			ignUnit(px+41.0*chroma, py+13.0*chroma),
		}
		for ch := range 3 {
			scaled := c[ch] * 255.0
			frac := math.Abs(scaled - math.Floor(scaled+0.5))
			mask := max(0.0, min(1.0, frac*250.0))
			d := n[ch] * mask * ((254.0 / 255.0) / 255.0)
			room := min(c[ch], 1.0-c[ch])
			c[ch] += max(-room, min(room, d))
		}
		return c
	})

	waveSmoothRatio := func(img *image.RGBA) float64 {
		blocks, _, _ := buildBandingGrid(img)
		var ok int
		for _, blk := range blocks {
			if blk.waveSmooth {
				ok++
			}
		}
		return float64(ok) / float64(len(blocks))
	}
	// Second-order Laplacian opponent-chroma RMS removes the smooth linear ramp
	// slope and isolates pure high-frequency dither color grain.
	chromaGrainRMS := func(img *image.RGBA) float64 {
		var sumSq float64
		var n int
		for y := 1; y < h-1; y++ {
			for x := 1; x < w-1; x++ {
				oc := img.PixOffset(x, y)
				ol := img.PixOffset(x-1, y)
				or := img.PixOffset(x+1, y)
				ou := img.PixOffset(x, y-1)
				od := img.PixOffset(x, y+1)
				var lap [3]float64
				for ch := range 3 {
					lap[ch] = float64(img.Pix[oc+ch]) - 0.25*float64(int(img.Pix[ol+ch])+int(img.Pix[or+ch])+int(img.Pix[ou+ch])+int(img.Pix[od+ch]))
				}
				drg := lap[0] - lap[1]
				dgb := lap[1] - lap[2]
				dbr := lap[2] - lap[0]
				sumSq += (drg*drg + dgb*dgb + dbr*dbr) / 3.0
				n++
			}
		}
		return math.Sqrt(sumSq / float64(n))
	}

	singleSmooth := waveSmoothRatio(singleP3)
	doubleSmooth := waveSmoothRatio(doubleP3)
	if singleSmooth < 0.85 {
		t.Fatalf("single-pass P3 dither should keep smooth gradient inspectable (waveSmooth=%.3f, want >=0.85)", singleSmooth)
	}
	if singleSmooth <= doubleSmooth+0.10 {
		t.Fatalf("expected double-dither to erode waveSmooth block coverage: single=%.3f double=%.3f", singleSmooth, doubleSmooth)
	}

	rmsSingle := chromaGrainRMS(singleP3)
	rmsDouble := chromaGrainRMS(doubleP3)
	if rmsSingle >= rmsDouble*0.82 {
		t.Fatalf("expected single-pass P3 dither to cut high-freq chroma grain RMS by >=18%%: single=%.3f double=%.3f", rmsSingle, rmsDouble)
	}
}

// TestLowChromaGradientAvoidsStationaryPhaseDitherMoire reproduces the dark
// atmospheric prism mist (RGB ~30..42/255 where hi-lo sweeps smoothly across
// 0.7..4.0 levels over ~480px): multiplying IGN phase offsets by a continuous
// chroma factor creates stationary-phase resonance (4.000 cycles/px) and an
// 8-cycle B-R Mach wave, whereas fixed integer channel offsets keep zero
// spatial frequency modulation and pass DetectSpatialBanding cleanly.
func TestLowChromaGradientAvoidsStationaryPhaseDitherMoire(t *testing.T) {
	t.Parallel()

	const w, h = 560, 220
	evalLowChromaMist := func(x, y int) [3]float64 {
		u := float64(x) / float64(w-1)
		v := float64(y) / float64(h-1)
		return [3]float64{
			(29.6 + 9.6*u + 0.8*v) / 255.0,
			(29.9 + 12.5*u + 0.9*v) / 255.0,
			(29.2 + 8.4*u + 0.7*v) / 255.0,
		}
	}

	clean := RenderDirectDisplayP38Bit(w, h, evalLowChromaMist)
	AssertNoSpatialBanding(t, clean, "low-chroma-fixed-offset-p3")
}
