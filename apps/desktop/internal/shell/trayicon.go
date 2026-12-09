package shell

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"
)

// AMDL's official mark geometry in its 32×32 design grid (matching
// apps/desktop/icon.png and apps/site/static/favicon.svg): four bottom-aligned
// capsule equalizer bars over a dark rounded square.
type barSpec struct {
	x, y, w, h float64
	col        color.NRGBA
}

var (
	markBG   = color.NRGBA{R: 0x0a, G: 0x0a, B: 0x0a, A: 0xff}
	markBars = [4]barSpec{
		{x: 6.5, y: 13, w: 4, h: 12, col: color.NRGBA{R: 0xfb, G: 0x71, B: 0x85, A: 0xff}},
		{x: 11.8, y: 7, w: 4, h: 18, col: color.NRGBA{R: 0xfb, G: 0xbf, B: 0x24, A: 0xff}},
		{x: 17.1, y: 16, w: 4, h: 9, col: color.NRGBA{R: 0x34, G: 0xd3, B: 0x99, A: 0xff}},
		{x: 22.4, y: 10, w: 4, h: 15, col: color.NRGBA{R: 0x81, G: 0x8c, B: 0xf8, A: 0xff}},
	}
)

var (
	trayTemplateOnce sync.Once
	trayTemplateData []byte

	trayColorOnce sync.Once
	trayColorData []byte

	notifyIconOnce sync.Once
	notifyIconData []byte
)

// TemplateTrayIcon renders AMDL's four equalizer bars as a monochrome template
// PNG (black with alpha on transparent) for the macOS menu bar. size is in
// pixels; 36 suits an 18-point menu bar item on a 2× Retina display.
func TemplateTrayIcon(size int) []byte {
	// Align the 4 bars and 3 gaps onto the 36px (18pt @2x) pixel grid while
	// keeping AMDL's exact 4:6:3:5 height ratios and ~3:1 bar-to-gap ratio:
	// margin 3px, bar width 6px, gap 2px => 3 + 4*6 + 3*2 + 3 = 36px.
	// Vertical span is [5, 31] (26px ≈ 13pt tall inside 18pt, centered).
	const (
		base   = 36.0
		margin = 3.0
		barW   = 6.0
		pitch  = 8.0
		yBot   = 31.0
		maxH   = 26.0
		gridH  = 18.0 // tallest bar height in the 32×32 design grid
	)
	s := float64(size) / base

	type rect struct{ x0, y0, x1, y1, r float64 }
	bars := make([]rect, len(markBars))
	for i, b := range markBars {
		x0 := (margin + float64(i)*pitch) * s
		x1 := x0 + barW*s
		h := (b.h / gridH) * maxH * s
		y1 := yBot * s
		y0 := y1 - h
		bars[i] = rect{x0: x0, y0: y0, x1: x1, y1: y1, r: (x1 - x0) / 2}
	}

	const ss = 16
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			hits := 0
			for sy := 0; sy < ss; sy++ {
				py := float64(y) + (float64(sy)+0.5)/ss
				for sx := 0; sx < ss; sx++ {
					px := float64(x) + (float64(sx)+0.5)/ss
					for _, b := range bars {
						if inRoundedRect(px, py, b.x0, b.y0, b.x1, b.y1, b.r) {
							hits++
							break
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

// ColorTrayIcon renders AMDL's full-color rounded-square app icon as a PNG for
// Windows and Linux notification areas and Windows toast notifications.
func ColorTrayIcon(size int) []byte {
	const (
		grid = 32.0
		fit  = 0.94
		ss   = 8
	)
	scale := float64(size) * fit / grid
	pad := (float64(size) - grid*scale) / 2

	bgX0, bgY0 := pad, pad
	bgX1, bgY1 := pad+grid*scale, pad+grid*scale
	bgR := 8.0 * scale

	type barRect struct {
		x0, y0, x1, y1, r float64
		col               color.NRGBA
	}
	bars := make([]barRect, len(markBars))
	for i, b := range markBars {
		x0 := pad + b.x*scale
		y0 := pad + b.y*scale
		x1 := pad + (b.x+b.w)*scale
		y1 := pad + (b.y+b.h)*scale
		bars[i] = barRect{x0: x0, y0: y0, x1: x1, y1: y1, r: (x1 - x0) / 2, col: b.col}
	}

	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			var rSum, gSum, bSum float64
			hits := 0
			for sy := 0; sy < ss; sy++ {
				py := float64(y) + (float64(sy)+0.5)/ss
				for sx := 0; sx < ss; sx++ {
					px := float64(x) + (float64(sx)+0.5)/ss
					if !inRoundedRect(px, py, bgX0, bgY0, bgX1, bgY1, bgR) {
						continue
					}
					c := markBG
					for _, b := range bars {
						if inRoundedRect(px, py, b.x0, b.y0, b.x1, b.y1, b.r) {
							c = b.col
							break
						}
					}
					rSum += float64(c.R)
					gSum += float64(c.G)
					bSum += float64(c.B)
					hits++
				}
			}
			if hits == 0 {
				continue
			}
			h := float64(hits)
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(math.Round(rSum / h)),
				G: uint8(math.Round(gSum / h)),
				B: uint8(math.Round(bSum / h)),
				A: uint8(math.Round(h * 255 / (ss * ss))),
			})
		}
	}
	return encodePNG(img)
}

func inRoundedRect(px, py, x0, y0, x1, y1, r float64) bool {
	if px < x0 || px > x1 || py < y0 || py > y1 {
		return false
	}
	cx := (x0 + x1) / 2
	cy := (y0 + y1) / 2
	hx := (x1 - x0) / 2
	hy := (y1 - y0) / 2
	dx := math.Abs(px-cx) - (hx - r)
	dy := math.Abs(py-cy) - (hy - r)
	if dx <= 0 || dy <= 0 {
		return true
	}
	return dx*dx+dy*dy <= r*r
}

func encodePNG(img image.Image) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, img) // encoding an in-memory NRGBA image cannot fail
	return buf.Bytes()
}

func trayIconForOS(goos string) (pngBytes []byte, template bool) {
	if goos == "darwin" {
		trayTemplateOnce.Do(func() {
			trayTemplateData = TemplateTrayIcon(36)
		})
		return trayTemplateData, true
	}
	trayColorOnce.Do(func() {
		trayColorData = ColorTrayIcon(64)
	})
	return trayColorData, false
}

func notificationIconForOS(goos string) []byte {
	if goos != "windows" {
		return nil
	}
	notifyIconOnce.Do(func() {
		notifyIconData = ColorTrayIcon(128)
	})
	return notifyIconData
}
