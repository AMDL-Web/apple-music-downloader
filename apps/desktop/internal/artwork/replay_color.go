package artwork

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"slices"
)

const (
	replayAlphaThreshold   = 125
	replayWhiteThreshold   = 250
	replayMaxClusters      = 5
	replayLowSatThreshold  = 16.0
	replayMinWhiteContrast = 4.5
)

// replayHueMaxV defines Apple Replay 2026's 18-bucket (20-degree) HSV value
// ceilings (hFe). Each entry holds [minVMax, maxVMax] linearly interpolated
// across saturation in [20, 100]. Yellows, greens, and cyans (60°–200°) are
// hard-capped at V <= 80 so white editorial typography remains legible.
var replayHueMaxV = [18][2]float64{
	{90, 100}, //   0°– 20° red
	{80, 100}, //  20°– 40° red-orange
	{80, 100}, //  40°– 60° orange
	{80, 80},  //  60°– 80° yellow
	{80, 80},  //  80°–100° yellow-green
	{80, 80},  // 100°–120° green
	{80, 80},  // 120°–140° green
	{80, 80},  // 140°–160° spring green
	{80, 80},  // 160°–180° cyan-green
	{80, 80},  // 180°–200° cyan
	{80, 100}, // 200°–220° sky blue
	{80, 100}, // 220°–240° blue
	{80, 100}, // 240°–260° indigo
	{90, 100}, // 260°–280° violet
	{90, 100}, // 280°–300° purple
	{80, 90},  // 300°–320° magenta
	{90, 100}, // 320°–340° rose
	{90, 100}, // 340°–360° crimson
}

// ExtractReplayColor samples the outer 10% border frame of img using Apple
// Replay 2026's edge-only quantization and 18-bucket HSV clamping algorithm
// (AFe/hFe), then ensures >= 4.5:1 WCAG contrast against #FFFFFF.
// Returns ok=false for nil/empty images or covers whose border is entirely
// transparent or near-white.
func ExtractReplayColor(img image.Image) (r, g, b uint8, ok bool) {
	if img == nil {
		return 0, 0, 0, false
	}
	bounds := img.Bounds()
	w, h := bounds.Dx(), bounds.Dy()
	if w <= 0 || h <= 0 {
		return 0, 0, 0, false
	}

	var histo [32768]uint32
	total := sampleReplayEdgeHistogram(img, bounds, &histo)
	if total == 0 {
		return 0, 0, 0, false
	}

	clusters := quantizeReplayHistogram(&histo, replayMaxClusters)
	if len(clusters) == 0 {
		return 0, 0, 0, false
	}

	chosen := clusters[0]
	if _, hslS, _ := rgbToHSL(chosen.r, chosen.g, chosen.b); hslS <= replayLowSatThreshold {
		for _, cand := range clusters[1:] {
			if _, candS, _ := rgbToHSL(cand.r, cand.g, cand.b); candS > replayLowSatThreshold {
				chosen = cand
				break
			}
		}
	}

	r, g, b = clampReplayColor(chosen.r, chosen.g, chosen.b)
	return r, g, b, true
}

// ExtractReplayColorHex returns ExtractReplayColor formatted as a 6-digit
// lowercase hex string without a leading "#", ready for theme.ParsePalette or
// style.Hex.
func ExtractReplayColorHex(img image.Image) (string, bool) {
	r, g, b, ok := ExtractReplayColor(img)
	if !ok {
		return "", false
	}
	return fmt.Sprintf("%02x%02x%02x", r, g, b), true
}

func sampleReplayEdgeHistogram(img image.Image, bounds image.Rectangle, histo *[32768]uint32) uint32 {
	w, h := bounds.Dx(), bounds.Dy()
	// Outer 10% border frame: x < 0.1w || x >= 0.9w || y < 0.1h || y >= 0.9h.
	xLeftEnd := bounds.Min.X + int(math.Ceil(0.1*float64(w)))
	xRightStart := bounds.Min.X + int(math.Ceil(0.9*float64(w)))
	yTopEnd := bounds.Min.Y + int(math.Ceil(0.1*float64(h)))
	yBottomStart := bounds.Min.Y + int(math.Ceil(0.9*float64(h)))

	if xLeftEnd > bounds.Max.X {
		xLeftEnd = bounds.Max.X
	}
	if xRightStart < xLeftEnd {
		xRightStart = xLeftEnd
	}
	if yTopEnd > bounds.Max.Y {
		yTopEnd = bounds.Max.Y
	}
	if yBottomStart < yTopEnd {
		yBottomStart = yTopEnd
	}

	// Stride only very large images so small/medium covers remain exact while
	// 1200x1200 artwork stays sub-millisecond.
	step := 1
	if m := min(w, h); m > 256 {
		step = max(1, m/200)
	}

	var total uint32
	record := func(x, y int) {
		r, g, b, a := nrgbaAt(img, x, y)
		if a < replayAlphaThreshold {
			return
		}
		if r > replayWhiteThreshold && g > replayWhiteThreshold && b > replayWhiteThreshold {
			return
		}
		idx := (int(r>>3) << 10) | (int(g>>3) << 5) | int(b>>3)
		histo[idx]++
		total++
	}

	// Top border strip.
	for y := bounds.Min.Y; y < yTopEnd; y += step {
		for x := bounds.Min.X; x < bounds.Max.X; x += step {
			record(x, y)
		}
	}
	// Middle left and right border strips.
	for y := yTopEnd; y < yBottomStart; y += step {
		for x := bounds.Min.X; x < xLeftEnd; x += step {
			record(x, y)
		}
		for x := xRightStart; x < bounds.Max.X; x += step {
			record(x, y)
		}
	}
	// Bottom border strip.
	for y := yBottomStart; y < bounds.Max.Y; y += step {
		for x := bounds.Min.X; x < bounds.Max.X; x += step {
			record(x, y)
		}
	}
	return total
}

func nrgbaAt(img image.Image, x, y int) (r, g, b, a uint8) {
	switch src := img.(type) {
	case *image.NRGBA:
		off := src.PixOffset(x, y)
		return src.Pix[off], src.Pix[off+1], src.Pix[off+2], src.Pix[off+3]
	case *image.RGBA:
		off := src.PixOffset(x, y)
		a = src.Pix[off+3]
		if a == 0 {
			return 0, 0, 0, 0
		}
		if a == 255 {
			return src.Pix[off], src.Pix[off+1], src.Pix[off+2], 255
		}
		r = uint8(min(255, int(src.Pix[off])*255/int(a)))
		g = uint8(min(255, int(src.Pix[off+1])*255/int(a)))
		b = uint8(min(255, int(src.Pix[off+2])*255/int(a)))
		return r, g, b, a
	default:
		c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
		return c.R, c.G, c.B, c.A
	}
}

type replayCluster struct {
	r, g, b uint8
	count   uint32
}

type replayVBox struct {
	r1, r2 int
	g1, g2 int
	b1, b2 int
	count  uint32
}

func (vb replayVBox) volume() uint64 {
	return uint64(vb.r2-vb.r1+1) * uint64(vb.g2-vb.g1+1) * uint64(vb.b2-vb.b1+1)
}

func (vb *replayVBox) tighten(histo *[32768]uint32) {
	rMin, rMax := 31, 0
	gMin, gMax := 31, 0
	bMin, bMax := 31, 0
	var count uint32
	for r := vb.r1; r <= vb.r2; r++ {
		rBase := r << 10
		for g := vb.g1; g <= vb.g2; g++ {
			rgBase := rBase | (g << 5)
			for b := vb.b1; b <= vb.b2; b++ {
				n := histo[rgBase|b]
				if n == 0 {
					continue
				}
				count += n
				if r < rMin {
					rMin = r
				}
				if r > rMax {
					rMax = r
				}
				if g < gMin {
					gMin = g
				}
				if g > gMax {
					gMax = g
				}
				if b < bMin {
					bMin = b
				}
				if b > bMax {
					bMax = b
				}
			}
		}
	}
	vb.count = count
	if count > 0 {
		vb.r1, vb.r2 = rMin, rMax
		vb.g1, vb.g2 = gMin, gMax
		vb.b1, vb.b2 = bMin, bMax
	}
}

func (vb replayVBox) average(histo *[32768]uint32) replayCluster {
	var rSum, gSum, bSum, total uint64
	for r := vb.r1; r <= vb.r2; r++ {
		rBase := r << 10
		for g := vb.g1; g <= vb.g2; g++ {
			rgBase := rBase | (g << 5)
			for b := vb.b1; b <= vb.b2; b++ {
				n := uint64(histo[rgBase|b])
				if n == 0 {
					continue
				}
				total += n
				rSum += n * uint64(r)
				gSum += n * uint64(g)
				bSum += n * uint64(b)
			}
		}
	}
	if total == 0 {
		return replayCluster{}
	}
	// Scale 5-bit bucket averages [0..31] across [0..255] so endpoints and
	// neutral grays preserve exact chroma balance.
	scale := func(sum uint64) uint8 {
		v := math.Round((float64(sum) / float64(total)) * (255.0 / 31.0))
		return uint8(max(0, min(255, int(v))))
	}
	return replayCluster{
		r:     scale(rSum),
		g:     scale(gSum),
		b:     scale(bSum),
		count: uint32(total),
	}
}

func splitReplayVBox(vb replayVBox, histo *[32768]uint32) (replayVBox, replayVBox, bool) {
	if vb.count == 0 || vb.volume() <= 1 {
		return vb, replayVBox{}, false
	}
	rw := vb.r2 - vb.r1 + 1
	gw := vb.g2 - vb.g1 + 1
	bw := vb.b2 - vb.b1 + 1

	var partial [32]uint32
	var total uint32
	axis := 0 // 0=R, 1=G, 2=B
	lo, hi := vb.r1, vb.r2
	if gw >= rw && gw >= bw {
		axis = 1
		lo, hi = vb.g1, vb.g2
	} else if bw >= rw && bw >= gw {
		axis = 2
		lo, hi = vb.b1, vb.b2
	}

	switch axis {
	case 0:
		for r := vb.r1; r <= vb.r2; r++ {
			var sum uint32
			rBase := r << 10
			for g := vb.g1; g <= vb.g2; g++ {
				rgBase := rBase | (g << 5)
				for b := vb.b1; b <= vb.b2; b++ {
					sum += histo[rgBase|b]
				}
			}
			total += sum
			partial[r] = total
		}
	case 1:
		for g := vb.g1; g <= vb.g2; g++ {
			var sum uint32
			gShift := g << 5
			for r := vb.r1; r <= vb.r2; r++ {
				rgBase := (r << 10) | gShift
				for b := vb.b1; b <= vb.b2; b++ {
					sum += histo[rgBase|b]
				}
			}
			total += sum
			partial[g] = total
		}
	default:
		for b := vb.b1; b <= vb.b2; b++ {
			var sum uint32
			for r := vb.r1; r <= vb.r2; r++ {
				rBase := r << 10
				for g := vb.g1; g <= vb.g2; g++ {
					sum += histo[rBase|(g<<5)|b]
				}
			}
			total += sum
			partial[b] = total
		}
	}

	half := total / 2
	cut := lo
	for i := lo; i < hi; i++ {
		if partial[i] >= half {
			left := i - lo
			right := hi - i
			if left <= right {
				cut = min(hi-1, i+right/2)
			} else {
				cut = max(lo, i-1-left/2)
			}
			// Keep both partitions non-empty.
			for cut > lo && partial[cut] == total {
				cut--
			}
			for cut < hi-1 && partial[cut] == 0 {
				cut++
			}
			break
		}
	}

	leftBox, rightBox := vb, vb
	switch axis {
	case 0:
		leftBox.r2 = cut
		rightBox.r1 = cut + 1
	case 1:
		leftBox.g2 = cut
		rightBox.g1 = cut + 1
	default:
		leftBox.b2 = cut
		rightBox.b1 = cut + 1
	}
	leftBox.tighten(histo)
	rightBox.tighten(histo)
	if leftBox.count == 0 || rightBox.count == 0 {
		return vb, replayVBox{}, false
	}
	return leftBox, rightBox, true
}

// quantizeReplayHistogram runs modified median cut quantization (MMCQ) over
// the 5-bit RGB histogram and returns up to maxColors clusters ordered by
// pixel population descending.
func quantizeReplayHistogram(histo *[32768]uint32, maxColors int) []replayCluster {
	root := replayVBox{r1: 0, r2: 31, g1: 0, g2: 31, b1: 0, b2: 31}
	root.tighten(histo)
	if root.count == 0 {
		return nil
	}

	boxes := []replayVBox{root}
	splitPass := func(target int, byProduct bool) {
		for iter := 0; iter < 1000 && len(boxes) < target; iter++ {
			bestIdx := -1
			var bestScore uint64
			for i, vb := range boxes {
				if vb.volume() <= 1 || vb.count == 0 {
					continue
				}
				score := uint64(vb.count)
				if byProduct {
					score *= vb.volume()
				}
				if score > bestScore {
					bestScore = score
					bestIdx = i
				}
			}
			if bestIdx < 0 {
				break
			}
			a, b, ok := splitReplayVBox(boxes[bestIdx], histo)
			if !ok {
				break
			}
			boxes[bestIdx] = a
			boxes = append(boxes, b)
		}
	}

	// Match ColorThief MMCQ: 75% by population, remaining 25% by count * volume.
	popTarget := max(1, int(math.Ceil(0.75*float64(maxColors))))
	splitPass(popTarget, false)
	splitPass(maxColors, true)

	clusters := make([]replayCluster, 0, len(boxes))
	for _, vb := range boxes {
		if vb.count == 0 {
			continue
		}
		clusters = append(clusters, vb.average(histo))
	}
	slices.SortFunc(clusters, func(a, b replayCluster) int {
		if a.count > b.count {
			return -1
		}
		if a.count < b.count {
			return 1
		}
		return 0
	})
	if len(clusters) > maxColors {
		clusters = clusters[:maxColors]
	}
	return clusters
}

func clampReplayColor(r, g, b uint8) (uint8, uint8, uint8) {
	h, s, v := rgbToHSV(r, g, b)
	// First clamp pass (HC).
	h, s, v = replayHSVClamp(h, s, v)
	// Boost pass: chromatic S+15, V+5, then re-clamp through HC so yellow/green
	// ceilings (V <= 80) and neutral bounds (V in [10, 80]) stay strictly held.
	if s > 0 {
		s += 15
	}
	v += 5
	h, s, v = replayHSVClamp(h, s, v)
	cr, cg, cb := hsvToRGB(h, s, v)
	return ensureReplayWhiteContrast(cr, cg, cb)
}

func replayHSVClamp(h, s, v float64) (float64, float64, float64) {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	if s < 10 {
		return h, 0, clampFloat(v, 10, 80)
	}
	s = clampFloat(s, 20, 100)
	bucket := int(math.Floor(h/20.0)) % len(replayHueMaxV)
	loMax, hiMax := replayHueMaxV[bucket][0], replayHueMaxV[bucket][1]
	t := (s - 20.0) / 80.0
	vMax := loMax + t*(hiMax-loMax)
	v = clampFloat(v, 20, vMax)
	return h, s, v
}

func ensureReplayWhiteContrast(r, g, b uint8) (uint8, uint8, uint8) {
	if contrastWithWhite(r, g, b) >= replayMinWhiteContrast {
		return r, g, b
	}
	h, s, l := rgbToHSL(r, g, b)
	// Step lightness down gently until contrast against #FFFFFF reaches 4.5:1.
	for step := 0; step < 100 && l > 0; step++ {
		l = max(0, l-1.0)
		nr, ng, nb := hslToRGB(h, s, l)
		if contrastWithWhite(nr, ng, nb) >= replayMinWhiteContrast {
			return nr, ng, nb
		}
	}
	return hslToRGB(h, s, 0)
}

func contrastWithWhite(r, g, b uint8) float64 {
	return (1.0 + 0.05) / (relativeLuminance(r, g, b) + 0.05)
}

func relativeLuminance(r, g, b uint8) float64 {
	lin := func(v uint8) float64 {
		f := float64(v) / 255.0
		if f <= 0.03928 {
			return f / 12.92
		}
		return math.Pow((f+0.055)/1.055, 2.4)
	}
	return 0.2126*lin(r) + 0.7152*lin(g) + 0.0722*lin(b)
}

func rgbToHSV(r, g, b uint8) (h, s, v float64) {
	rf, gf, bf := float64(r)/255.0, float64(g)/255.0, float64(b)/255.0
	maxC := max(rf, max(gf, bf))
	minC := min(rf, min(gf, bf))
	d := maxC - minC

	v = maxC * 100.0
	if maxC > 0 {
		s = (d / maxC) * 100.0
	}
	if d == 0 {
		return 0, s, v
	}
	switch maxC {
	case rf:
		h = 60.0 * math.Mod((gf-bf)/d, 6)
	case gf:
		h = 60.0 * (((bf - rf) / d) + 2)
	default:
		h = 60.0 * (((rf - gf) / d) + 4)
	}
	if h < 0 {
		h += 360.0
	}
	return h, s, v
}

func hsvToRGB(h, s, v float64) (uint8, uint8, uint8) {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	sf := clampFloat(s, 0, 100) / 100.0
	vf := clampFloat(v, 0, 100) / 100.0
	c := vf * sf
	x := c * (1 - math.Abs(math.Mod(h/60.0, 2)-1))
	m := vf - c

	var rf, gf, bf float64
	switch {
	case h < 60:
		rf, gf, bf = c, x, 0
	case h < 120:
		rf, gf, bf = x, c, 0
	case h < 180:
		rf, gf, bf = 0, c, x
	case h < 240:
		rf, gf, bf = 0, x, c
	case h < 300:
		rf, gf, bf = x, 0, c
	default:
		rf, gf, bf = c, 0, x
	}
	toByte := func(f float64) uint8 {
		return uint8(max(0, min(255, int(math.Round((f+m)*255.0)))))
	}
	return toByte(rf), toByte(gf), toByte(bf)
}

func rgbToHSL(r, g, b uint8) (h, s, l float64) {
	rf, gf, bf := float64(r)/255.0, float64(g)/255.0, float64(b)/255.0
	maxC := max(rf, max(gf, bf))
	minC := min(rf, min(gf, bf))
	d := maxC - minC

	lf := (maxC + minC) / 2.0
	l = lf * 100.0
	if d == 0 {
		return 0, 0, l
	}
	s = (d / (1 - math.Abs(2*lf-1))) * 100.0
	switch maxC {
	case rf:
		h = 60.0 * math.Mod((gf-bf)/d, 6)
	case gf:
		h = 60.0 * (((bf - rf) / d) + 2)
	default:
		h = 60.0 * (((rf - gf) / d) + 4)
	}
	if h < 0 {
		h += 360.0
	}
	return h, s, l
}

func hslToRGB(h, s, l float64) (uint8, uint8, uint8) {
	h = math.Mod(h, 360)
	if h < 0 {
		h += 360
	}
	sf := clampFloat(s, 0, 100) / 100.0
	lf := clampFloat(l, 0, 100) / 100.0
	c := (1 - math.Abs(2*lf-1)) * sf
	x := c * (1 - math.Abs(math.Mod(h/60.0, 2)-1))
	m := lf - c/2.0

	var rf, gf, bf float64
	switch {
	case h < 60:
		rf, gf, bf = c, x, 0
	case h < 120:
		rf, gf, bf = x, c, 0
	case h < 180:
		rf, gf, bf = 0, c, x
	case h < 240:
		rf, gf, bf = 0, x, c
	case h < 300:
		rf, gf, bf = x, 0, c
	default:
		rf, gf, bf = c, 0, x
	}
	toByte := func(f float64) uint8 {
		return uint8(max(0, min(255, int(math.Round((f+m)*255.0)))))
	}
	return toByte(rf), toByte(gf), toByte(bf)
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
