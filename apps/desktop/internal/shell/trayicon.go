package shell

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"

	"amdl/apps/desktop/internal/brand"
)

// AMDL's official G4 mark geometry in its 256×256 design grid (matching
// apps/desktop/icon.png, apps/desktop/AppIcon.icon, and apps/site/static/favicon.svg):
// five tapered slanted exclamation marks (!!!!!) rising along a melodic arc.
type markBarSpec struct {
	cx, dotCy float64
	h         float64
	angDeg    float64
	r1, r2    float64
	rDot      float64
	gap       float64
}

const markOffsetX = -2.0

var markBars = [5]markBarSpec{
	{cx: 48, dotCy: 205, h: 66, angDeg: 6, r1: 11.2, r2: 6.8, rDot: 9.6, gap: 13},
	{cx: 85, dotCy: 191, h: 94, angDeg: 10, r1: 11.6, r2: 7.0, rDot: 9.8, gap: 13},
	{cx: 124, dotCy: 183, h: 106, angDeg: 7, r1: 12.0, r2: 7.2, rDot: 10.0, gap: 13},
	{cx: 162, dotCy: 197, h: 84, angDeg: 12, r1: 11.0, r2: 6.8, rDot: 9.5, gap: 13},
	{cx: 197, dotCy: 181, h: 76, angDeg: 9, r1: 11.4, r2: 7.0, rDot: 9.7, gap: 13},
}

var (
	trayTemplateOnce sync.Once
	trayTemplateData []byte

	trayColorLightOnce sync.Once
	trayColorLightData []byte
	trayColorDarkOnce  sync.Once
	trayColorDarkData  []byte

	notifyLightOnce sync.Once
	notifyLightData []byte
	notifyDarkOnce  sync.Once
	notifyDarkData  []byte
)

// TemplateTrayIcon renders AMDL's five tapered slanted exclamation marks as a
// monochrome template PNG (black with alpha on transparent) for the macOS menu
// bar. size is in pixels; 36 suits an 18-point menu bar item on a 2× Retina
// display.
func TemplateTrayIcon(size int) []byte {
	// Tight optical crop around the five G4 marks inside the 256×256 design grid
	// with extra stem-to-dot separation so dots stay distinct at 18pt.
	const (
		cropX0 = 24.0
		cropY0 = 38.0
		cropW  = 208.0
		cropH  = 182.0
		fit    = 0.88
		ss     = 16
	)

	type preparedBar struct {
		cx, dotCy    float64
		cosA, sinA   float64
		rDot2        float64
		y1, y2       float64
		r1, r2       float64
		r1Sq, r2Sq   float64
		tanY1, tanY2 float64
		tanHW1       float64
		tanHW2       float64
	}

	bars := make([]preparedBar, len(markBars))
	for i, b := range markBars {
		rad := b.angDeg * math.Pi / 180
		gap := b.gap + 3.0
		h := b.h * 0.94
		rDot := b.rDot + 0.6
		stemBot := b.dotCy - rDot - gap
		yTop := stemBot - h
		y1 := yTop + b.r1
		y2 := stemBot - b.r2
		d := y2 - y1
		sinT := math.Min(0.95, (b.r1-b.r2)/math.Max(1, d))
		cosT := math.Sqrt(1 - sinT*sinT)
		bars[i] = preparedBar{
			cx:     b.cx + markOffsetX,
			dotCy:  b.dotCy,
			cosA:   math.Cos(rad),
			sinA:   math.Sin(rad),
			rDot2:  rDot * rDot,
			y1:     y1,
			y2:     y2,
			r1:     b.r1,
			r2:     b.r2,
			r1Sq:   b.r1 * b.r1,
			r2Sq:   b.r2 * b.r2,
			tanY1:  y1 + b.r1*sinT,
			tanY2:  y2 + b.r2*sinT,
			tanHW1: b.r1 * cosT,
			tanHW2: b.r2 * cosT,
		}
	}

	scale := float64(size) * fit / math.Max(cropW, cropH)
	padX := (float64(size) - cropW*scale) / 2
	padY := (float64(size) - cropH*scale) / 2

	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			hits := 0
			for sy := 0; sy < ss; sy++ {
				gy := cropY0 + (float64(y)+(float64(sy)+0.5)/ss-padY)/scale
				for sx := 0; sx < ss; sx++ {
					gx := cropX0 + (float64(x)+(float64(sx)+0.5)/ss-padX)/scale
					for _, b := range bars {
						// Rotate sample into bar's unrotated local frame around (cx, dotCy).
						rx := gx - b.cx
						ry := gy - b.dotCy
						lx := rx*b.cosA + ry*b.sinA
						ly := -rx*b.sinA + ry*b.cosA + b.dotCy

						// Circular dot check.
						ddy := ly - b.dotCy
						if lx*lx+ddy*ddy <= b.rDot2 {
							hits++
							break
						}
						// Top / bottom semicircle caps of tapered stem.
						d1 := ly - b.y1
						if lx*lx+d1*d1 <= b.r1Sq {
							hits++
							break
						}
						d2 := ly - b.y2
						if lx*lx+d2*d2 <= b.r2Sq {
							hits++
							break
						}
						// Tangent trapezoid body between the two end-caps.
						if ly >= b.tanY1 && ly <= b.tanY2 {
							t := (ly - b.tanY1) / (b.tanY2 - b.tanY1)
							hw := b.tanHW1 + t*(b.tanHW2-b.tanHW1)
							if math.Abs(lx) <= hw {
								hits++
								break
							}
						}
					}
				}
			}
			if hits == 0 {
				continue
			}
			a := uint8(math.Round(float64(hits) * 255 / (ss * ss)))
			img.SetNRGBA(x, y, color.NRGBA{A: a})
		}
	}
	return encodePNG(img)
}

// ColorTrayIcon renders AMDL's default (light ceramic) full-color squircle app
// icon as a PNG for Windows and Linux notification areas and Windows toasts.
func ColorTrayIcon(size int) []byte {
	return ColorTrayIconForTheme(size, false)
}

// ColorTrayIconForTheme renders AMDL's light (Apple Ceramic) or dark (Anodized
// Matte) full-color squircle app icon at size×size pixels.
func ColorTrayIconForTheme(size int, dark bool) []byte {
	srcImg, err := png.Decode(bytes.NewReader(brand.MarkPNG(dark)))
	if err != nil {
		return nil
	}
	return encodePNG(downsampleArea(srcImg, size, size))
}

// downsampleArea resamples src into a dstW×dstH NRGBA image using premultiplied
// area-averaging so integer reductions (e.g. 256→64, 256→128) are exact and
// arbitrary sizes remain crisp without haloing on transparent edges.
func downsampleArea(src image.Image, dstW, dstH int) *image.NRGBA {
	sb := src.Bounds()
	srcW, srcH := sb.Dx(), sb.Dy()
	dst := image.NewNRGBA(image.Rect(0, 0, dstW, dstH))
	if srcW == 0 || srcH == 0 || dstW == 0 || dstH == 0 {
		return dst
	}

	scaleX := float64(srcW) / float64(dstW)
	scaleY := float64(srcH) / float64(dstH)

	for y := 0; y < dstH; y++ {
		sy0 := float64(y) * scaleY
		sy1 := float64(y+1) * scaleY
		iy0 := int(math.Floor(sy0))
		iy1 := int(math.Ceil(sy1))
		if iy1 > srcH {
			iy1 = srcH
		}
		for x := 0; x < dstW; x++ {
			sx0 := float64(x) * scaleX
			sx1 := float64(x+1) * scaleX
			ix0 := int(math.Floor(sx0))
			ix1 := int(math.Ceil(sx1))
			if ix1 > srcW {
				ix1 = srcW
			}

			var rSum, gSum, bSum, aSum, wSum float64
			for iy := iy0; iy < iy1; iy++ {
				wy := math.Min(sy1, float64(iy+1)) - math.Max(sy0, float64(iy))
				if wy <= 0 {
					continue
				}
				for ix := ix0; ix < ix1; ix++ {
					wx := math.Min(sx1, float64(ix+1)) - math.Max(sx0, float64(ix))
					if wx <= 0 {
						continue
					}
					w := wx * wy
					c := color.NRGBAModel.Convert(src.At(sb.Min.X+ix, sb.Min.Y+iy)).(color.NRGBA)
					af := float64(c.A) / 255.0
					rSum += float64(c.R) * af * w
					gSum += float64(c.G) * af * w
					bSum += float64(c.B) * af * w
					aSum += af * w
					wSum += w
				}
			}
			if wSum == 0 || aSum <= 0 {
				continue
			}
			outA := aSum / wSum
			dst.SetNRGBA(x, y, color.NRGBA{
				R: uint8(math.Round(clamp255(rSum / aSum))),
				G: uint8(math.Round(clamp255(gSum / aSum))),
				B: uint8(math.Round(clamp255(bSum / aSum))),
				A: uint8(math.Round(clamp255(outA * 255.0))),
			})
		}
	}
	return dst
}

func clamp255(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return v
}

func encodePNG(img image.Image) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, img) // encoding an in-memory NRGBA image cannot fail
	return buf.Bytes()
}

func trayIconForOS(goos string, dark bool) (pngBytes []byte, template bool) {
	if goos == "darwin" {
		trayTemplateOnce.Do(func() {
			trayTemplateData = TemplateTrayIcon(36)
		})
		return trayTemplateData, true
	}
	if dark {
		trayColorDarkOnce.Do(func() {
			trayColorDarkData = ColorTrayIconForTheme(64, true)
		})
		return trayColorDarkData, false
	}
	trayColorLightOnce.Do(func() {
		trayColorLightData = ColorTrayIconForTheme(64, false)
	})
	return trayColorLightData, false
}

func notificationIconForOS(goos string, dark bool) []byte {
	if goos != "windows" {
		return nil
	}
	if dark {
		notifyDarkOnce.Do(func() {
			notifyDarkData = ColorTrayIconForTheme(128, true)
		})
		return notifyDarkData
	}
	notifyLightOnce.Do(func() {
		notifyLightData = ColorTrayIconForTheme(128, false)
	})
	return notifyLightData
}
