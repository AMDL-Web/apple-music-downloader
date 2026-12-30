package testkit

import (
	"fmt"
	"image"
	"math"
	"sort"
	"testing"
)

const bandingBlockSize = 8

// BandingFinding reports a detected 8-bit spatial or chromatic Mach-banding
// defect inside a rendered UI frame.
type BandingFinding struct {
	Code    string
	Channel string
	Axis    string
	Bounds  image.Rectangle
	Message string
	score   float64
}

type bandingBlock struct {
	gx, gy     int
	smooth     bool
	waveSmooth bool
	clipped    bool
	chFlat     [3]bool
	chVal      [3]uint8
	mean       [3]float64
}

var (
	primaryChannelNames = [3]string{"R", "G", "B"}
	waveChannelNames    = [6]string{"R", "G", "B", "R-G", "G-B", "B-R"}
)

// AssertNoSpatialBanding fails t when img exhibits 8-bit quantization Mach
// banding (zero-variance contour plateaus, dither-masked ramp-and-shelf waves,
// or opponent-chroma hue rings) in any slow-gradient region.
func AssertNoSpatialBanding(t testing.TB, img *image.RGBA, label string) {
	t.Helper()
	findings := DetectSpatialBanding(img)
	if len(findings) == 0 {
		return
	}
	t.Fatalf("%s: spatial/chromatic color banding detected (%d region(s)): %s", label, len(findings), findings[0].Message)
}

// DetectSpatialBanding scans img for 8-bit quantization Mach banding across
// primary channels (R, G, B) and opponent chromatic channels (R-G, G-B, B-R).
// Flat solid themes, sharp UI text/icons/borders, clipped pure black/white,
// and small embedded 8x8 DCT photo blocks are excluded.
func DetectSpatialBanding(img *image.RGBA) []BandingFinding {
	if img == nil {
		return nil
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 32 || h < 32 {
		return nil
	}

	var candidates []BandingFinding
	candidates = append(candidates, detectFlatPlateauBanding(img)...)
	candidates = append(candidates, detectWaveBanding(img)...)
	if len(candidates) == 0 {
		return nil
	}

	sort.SliceStable(candidates, func(i, j int) bool {
		return candidates[i].score > candidates[j].score
	})
	var out []BandingFinding
	for _, cand := range candidates {
		dup := false
		for _, ex := range out {
			if overlapMinRatio(ex.Bounds, cand.Bounds) >= 0.45 {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, cand)
			if len(out) >= 3 {
				break
			}
		}
	}
	return out
}

func buildBandingGrid(img *image.RGBA) (blocks []bandingBlock, gridW, gridH int) {
	b := img.Bounds()
	bs := bandingBlockSize
	gridW = b.Dx() / bs
	gridH = b.Dy() / bs
	if gridW < 4 || gridH < 4 {
		return nil, 0, 0
	}

	blocks = make([]bandingBlock, gridW*gridH)
	for gy := range gridH {
		y0 := b.Min.Y + gy*bs
		for gx := range gridW {
			x0 := b.Min.X + gx*bs
			minC := [3]uint8{255, 255, 255}
			maxC := [3]uint8{0, 0, 0}
			var sum [3]int
			hasEdge2 := false
			hasEdge3 := false

			for dy := range bs {
				off := img.PixOffset(x0, y0+dy)
				for dx := range bs {
					r, g, bl := img.Pix[off], img.Pix[off+1], img.Pix[off+2]
					rgb := [3]uint8{r, g, bl}
					for ch := range 3 {
						v := rgb[ch]
						if v < minC[ch] {
							minC[ch] = v
						}
						if v > maxC[ch] {
							maxC[ch] = v
						}
						sum[ch] += int(v)
					}
					if dx+1 < bs {
						d := max(
							absDiffByte(r, img.Pix[off+4]),
							max(absDiffByte(g, img.Pix[off+5]), absDiffByte(bl, img.Pix[off+6])),
						)
						if d > 2 {
							hasEdge2 = true
							if d > 3 {
								hasEdge3 = true
							}
						}
					}
					if dy+1 < bs {
						boff := off + img.Stride
						d := max(
							absDiffByte(r, img.Pix[boff]),
							max(absDiffByte(g, img.Pix[boff+1]), absDiffByte(bl, img.Pix[boff+2])),
						)
						if d > 2 {
							hasEdge2 = true
							if d > 3 {
								hasEdge3 = true
							}
						}
					}
					off += 4
				}
			}

			span := max(int(maxC[0]-minC[0]), max(int(maxC[1]-minC[1]), int(maxC[2]-minC[2])))
			clipped := (maxC[0] == 0 && maxC[1] == 0 && maxC[2] == 0) ||
				(minC[0] == 255 && minC[1] == 255 && minC[2] == 255)
			blk := bandingBlock{
				gx:         gx,
				gy:         gy,
				smooth:     span <= 3 && !hasEdge2,
				waveSmooth: span <= 4 && !hasEdge3 && !clipped,
				clipped:    clipped,
			}
			for ch := range 3 {
				blk.mean[ch] = float64(sum[ch]) / float64(bs*bs)
				if maxC[ch] == minC[ch] {
					blk.chFlat[ch] = true
					blk.chVal[ch] = minC[ch]
				}
			}
			blocks[gy*gridW+gx] = blk
		}
	}
	return blocks, gridW, gridH
}

func isConstant8x8At(img *image.RGBA, x0, y0, ch int) bool {
	b := img.Bounds()
	if x0 < b.Min.X || y0 < b.Min.Y || x0+8 > b.Max.X || y0+8 > b.Max.Y {
		return false
	}
	first := img.Pix[img.PixOffset(x0, y0)+ch]
	for dy := range 8 {
		off := img.PixOffset(x0, y0+dy) + ch
		for range 8 {
			if img.Pix[off] != first {
				return false
			}
			off += 4
		}
	}
	return true
}

func detectFlatPlateauBanding(img *image.RGBA) []BandingFinding {
	b := img.Bounds()
	bs := bandingBlockSize
	blocks, gridW, gridH := buildBandingGrid(img)
	if len(blocks) == 0 {
		return nil
	}

	visited := make([]bool, gridW*gridH)
	dirs := [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}
	minCompBlocks := 48
	shiftPx := 4
	if b.Dx()*b.Dy() >= 2_000_000 {
		minCompBlocks = 120
		shiftPx = 8
	}

	var out []BandingFinding
	for idx := range blocks {
		if visited[idx] || !blocks[idx].smooth {
			continue
		}
		queue := []int{idx}
		visited[idx] = true
		comp := make([]int, 0, 64)
		cMinGX, cMinGY := gridW, gridH
		cMaxGX, cMaxGY := -1, -1
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			comp = append(comp, cur)
			cb := blocks[cur]
			cMinGX = min(cMinGX, cb.gx)
			cMinGY = min(cMinGY, cb.gy)
			cMaxGX = max(cMaxGX, cb.gx)
			cMaxGY = max(cMaxGY, cb.gy)
			for _, d := range dirs {
				nx, ny := cb.gx+d[0], cb.gy+d[1]
				if nx < 0 || ny < 0 || nx >= gridW || ny >= gridH {
					continue
				}
				ni := ny*gridW + nx
				if visited[ni] || !blocks[ni].smooth {
					continue
				}
				nb := blocks[ni]
				if math.Abs(cb.mean[0]-nb.mean[0]) <= 3.0 &&
					math.Abs(cb.mean[1]-nb.mean[1]) <= 3.0 &&
					math.Abs(cb.mean[2]-nb.mean[2]) <= 3.0 {
					visited[ni] = true
					queue = append(queue, ni)
				}
			}
		}
		if len(comp) < minCompBlocks {
			continue
		}

		bboxBlocks := (cMaxGX - cMinGX + 1) * (cMaxGY - cMinGY + 1)
		fillRatio := float64(len(comp)) / float64(max(1, bboxBlocks))
		isSmall := len(comp) < (gridW*gridH)/20
		if isSmall && fillRatio < 0.65 {
			continue
		}

		compMask := make([]bool, gridW*gridH)
		for _, bi := range comp {
			compMask[bi] = true
		}

		var best *BandingFinding
		for ch := range 3 {
			minM, maxM := math.MaxFloat64, -1.0
			unclipped := 0
			flatCount := 0
			shiftedFlat := 0
			var levelCounts [256]int
			minGX, minGY := gridW, gridH
			maxGX, maxGY := -1, -1

			for _, bi := range comp {
				blk := blocks[bi]
				if blk.clipped || (blk.chFlat[ch] && (blk.chVal[ch] == 0 || blk.chVal[ch] == 255)) {
					continue
				}
				unclipped++
				if blk.mean[ch] < minM {
					minM = blk.mean[ch]
				}
				if blk.mean[ch] > maxM {
					maxM = blk.mean[ch]
				}
				if blk.chFlat[ch] {
					flatCount++
					levelCounts[blk.chVal[ch]]++
					minGX = min(minGX, blk.gx)
					minGY = min(minGY, blk.gy)
					maxGX = max(maxGX, blk.gx)
					maxGY = max(maxGY, blk.gy)
					if isConstant8x8At(img, b.Min.X+blk.gx*bs+shiftPx, b.Min.Y+blk.gy*bs+shiftPx, ch) {
						shiftedFlat++
					}
				}
			}
			if unclipped < minCompBlocks || maxM-minM < 3.0 {
				continue
			}

			distinctFlat, sigFlat, maxLevelCount := 0, 0, 0
			curConsec, maxConsec := 0, 0
			for _, cnt := range levelCounts {
				if cnt > 0 {
					distinctFlat++
				}
				if cnt >= 4 {
					sigFlat++
					curConsec++
					if curConsec > maxConsec {
						maxConsec = curConsec
					}
				} else {
					curConsec = 0
				}
				if cnt > maxLevelCount {
					maxLevelCount = cnt
				}
			}
			minConsec := 3
			if isSmall {
				minConsec = 4
			}
			if sigFlat < 2 || maxConsec < minConsec {
				continue
			}
			if isSmall && flatCount >= 8 && shiftedFlat < max(3, flatCount*35/100) {
				continue
			}

			flatRatio := float64(flatCount) / float64(unclipped)
			domFlatRatio := float64(maxLevelCount) / float64(unclipped)
			nonDomFlatRatio := float64(flatCount-maxLevelCount) / float64(unclipped)
			if domFlatRatio >= 0.92 || nonDomFlatRatio < 0.05 {
				continue
			}

			longRunFrac, maxRunPx := measureChannelFlatRuns(img, compMask, blocks, gridW, gridH, bs, ch)
			isFail := (flatRatio >= 0.14 && flatCount >= 16 && longRunFrac >= 0.12 && maxRunPx >= 20) ||
				(longRunFrac >= 0.40 && maxRunPx >= 24 && flatCount >= 10)
			if !isFail {
				continue
			}

			rect := image.Rect(
				b.Min.X+minGX*bs,
				b.Min.Y+minGY*bs,
				b.Min.X+(maxGX+1)*bs,
				b.Min.Y+(maxGY+1)*bs,
			)
			sc := flatRatio*2.0 + longRunFrac
			f := &BandingFinding{
				Code:    "spatial_banding",
				Channel: primaryChannelNames[ch],
				Bounds:  rect,
				Message: fmt.Sprintf(
					"8-bit plateau banding on %s channel in %v: %.1f%% flat 8x8 blocks (%d/%d, %d levels, span=%.1f, longRun=%.1f%%, maxRun=%dpx)",
					primaryChannelNames[ch], rect, flatRatio*100, flatCount, unclipped, distinctFlat, maxM-minM, longRunFrac*100, maxRunPx,
				),
				score: sc,
			}
			if best == nil || f.score > best.score {
				best = f
			}
		}
		if best != nil {
			out = append(out, *best)
		}
	}
	return out
}

func measureChannelFlatRuns(img *image.RGBA, compMask []bool, blocks []bandingBlock, gridW, gridH, bs, ch int) (float64, int) {
	b := img.Bounds()
	const longRunThresh = 14
	totalSamples := 0
	longSamples := 0
	maxRunPx := 0

	for gy := range gridH {
		for dy := 0; dy < bs; dy += 2 {
			y := b.Min.Y + gy*bs + dy
			runLen := 0
			var prev uint8
			flush := func() {
				if runLen >= longRunThresh {
					longSamples += runLen
				}
				if runLen > maxRunPx {
					maxRunPx = runLen
				}
				runLen = 0
			}
			for gx := range gridW {
				bi := gy*gridW + gx
				blk := blocks[bi]
				if !compMask[bi] || blk.clipped || (blk.chFlat[ch] && (blk.chVal[ch] == 0 || blk.chVal[ch] == 255)) {
					flush()
					continue
				}
				off := img.PixOffset(b.Min.X+gx*bs, y) + ch
				for range bs {
					v := img.Pix[off]
					totalSamples++
					if runLen > 0 && v == prev {
						runLen++
					} else {
						flush()
						prev = v
						runLen = 1
					}
					off += 4
				}
			}
			flush()
		}
	}

	for gx := range gridW {
		for dx := 0; dx < bs; dx += 2 {
			x := b.Min.X + gx*bs + dx
			runLen := 0
			var prev uint8
			flush := func() {
				if runLen >= longRunThresh {
					longSamples += runLen
				}
				if runLen > maxRunPx {
					maxRunPx = runLen
				}
				runLen = 0
			}
			for gy := range gridH {
				bi := gy*gridW + gx
				blk := blocks[bi]
				if !compMask[bi] || blk.clipped || (blk.chFlat[ch] && (blk.chVal[ch] == 0 || blk.chVal[ch] == 255)) {
					flush()
					continue
				}
				off := img.PixOffset(x, b.Min.Y+gy*bs) + ch
				for range bs {
					v := img.Pix[off]
					totalSamples++
					if runLen > 0 && v == prev {
						runLen++
					} else {
						flush()
						prev = v
						runLen = 1
					}
					off += img.Stride
				}
			}
			flush()
		}
	}
	if totalSamples == 0 {
		return 0, 0
	}
	return float64(longSamples) / float64(totalSamples), maxRunPx
}

type waveExt struct {
	idx  int
	sign int
	val  float64
}

type waveScratch struct {
	ps     []float64
	tmp    []float64
	rawRGB [3][]float64
	fine   [3][]float64
	c1     [3][]float64
	c2     [3][]float64
	macRGB [3][]float64
	curv   []float64
	exts   []waveExt
}

func (ws *waveScratch) ensure(n int) {
	if cap(ws.ps) < n+1 {
		ws.ps = make([]float64, n+1)
		ws.tmp = make([]float64, n)
		ws.curv = make([]float64, n)
		for c := range 3 {
			ws.rawRGB[c] = make([]float64, n)
			ws.fine[c] = make([]float64, n)
			ws.c1[c] = make([]float64, n)
			ws.c2[c] = make([]float64, n)
			ws.macRGB[c] = make([]float64, n)
		}
	}
	ws.ps = ws.ps[:n+1]
	ws.tmp = ws.tmp[:n]
	ws.curv = ws.curv[:n]
	for c := range 3 {
		ws.rawRGB[c] = ws.rawRGB[c][:n]
		ws.fine[c] = ws.fine[c][:n]
		ws.c1[c] = ws.c1[c][:n]
		ws.c2[c] = ws.c2[c][:n]
		ws.macRGB[c] = ws.macRGB[c][:n]
	}
}

func boxBlurInto(dst, src, ps []float64, rad int) {
	n := len(src)
	ps[0] = 0
	for i := range n {
		ps[i+1] = ps[i] + src[i]
	}
	for i := range n {
		lo := max(0, i-rad)
		hi := min(n-1, i+rad)
		dst[i] = (ps[hi+1] - ps[lo]) / float64(hi-lo+1)
	}
}

func tentBlurInto(dst, src, tmp, ps []float64, rad int) {
	boxBlurInto(tmp, src, ps, rad)
	boxBlurInto(dst, tmp, ps, rad)
}

type waveLineObs struct {
	tested bool
	hit    bool
	cyc    int
	amp    float64
}

type waveAccum struct {
	lines []waveLineObs
	minGX int
	minGY int
	maxGX int
	maxGY int
	hasBB bool
	gridW int
	gridH int
}

func (wa *waveAccum) markSpan(originX, originY, bs int, vert bool, fixedCoord, loCoord, hiCoord int) {
	if !wa.hasBB {
		wa.minGX, wa.minGY = wa.gridW, wa.gridH
		wa.maxGX, wa.maxGY = -1, -1
		wa.hasBB = true
	}
	if !vert {
		gy := clampInt((fixedCoord-originY)/bs, 0, wa.gridH-1)
		gx0 := clampInt((loCoord-originX)/bs, 0, wa.gridW-1)
		gx1 := clampInt((hiCoord-originX)/bs, 0, wa.gridW-1)
		wa.minGX = min(wa.minGX, gx0)
		wa.maxGX = max(wa.maxGX, gx1)
		wa.minGY = min(wa.minGY, gy)
		wa.maxGY = max(wa.maxGY, gy)
	} else {
		gx := clampInt((fixedCoord-originX)/bs, 0, wa.gridW-1)
		gy0 := clampInt((loCoord-originY)/bs, 0, wa.gridH-1)
		gy1 := clampInt((hiCoord-originY)/bs, 0, wa.gridH-1)
		wa.minGX = min(wa.minGX, gx)
		wa.maxGX = max(wa.maxGX, gx)
		wa.minGY = min(wa.minGY, gy0)
		wa.maxGY = max(wa.maxGY, gy1)
	}
}

func detectWaveBanding(img *image.RGBA) []BandingFinding {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 64 || h < 64 {
		return nil
	}
	bs := bandingBlockSize
	blocks, gridW, gridH := buildBandingGrid(img)
	if len(blocks) == 0 {
		return nil
	}

	interior := make([]bool, gridW*gridH)
	for gy := 1; gy < gridH-1; gy++ {
		for gx := 1; gx < gridW-1; gx++ {
			idx := gy*gridW + gx
			if !blocks[idx].waveSmooth {
				continue
			}
			ok := true
			for dy := -1; dy <= 1 && ok; dy++ {
				for dx := -1; dx <= 1; dx++ {
					nb := blocks[(gy+dy)*gridW+(gx+dx)]
					if !nb.waveSmooth ||
						math.Abs(nb.mean[0]-blocks[idx].mean[0]) > 2.5 ||
						math.Abs(nb.mean[1]-blocks[idx].mean[1]) > 2.5 ||
						math.Abs(nb.mean[2]-blocks[idx].mean[2]) > 2.5 {
						ok = false
						break
					}
				}
			}
			interior[idx] = ok
		}
	}

	n := w * h
	const fRad = 4
	chMean := [3][]float32{make([]float32, n), make([]float32, n), make([]float32, n)}
	tmp := make([]float64, n)
	psRow := make([]float64, w+1)
	psCol := make([]float64, h+1)
	for ch := range 3 {
		for y := range h {
			psRow[0] = 0
			off := img.PixOffset(b.Min.X, b.Min.Y+y) + ch
			for x := range w {
				psRow[x+1] = psRow[x] + float64(img.Pix[off])
				off += 4
			}
			row := y * w
			for x := range w {
				lo, hi := max(0, x-fRad), min(w-1, x+fRad)
				tmp[row+x] = (psRow[hi+1] - psRow[lo]) / float64(hi-lo+1)
			}
		}
		for x := range w {
			psCol[0] = 0
			for y := range h {
				psCol[y+1] = psCol[y] + tmp[y*w+x]
			}
			for y := range h {
				lo, hi := max(0, y-fRad), min(h-1, y+fRad)
				chMean[ch][y*w+x] = float32((psCol[hi+1] - psCol[lo]) / float64(hi-lo+1))
			}
		}
	}

	visited := make([]bool, gridW*gridH)
	compID := make([]int, gridW*gridH)
	dirs := [4][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}}
	minBlocks := 48
	if w*h >= 2_000_000 {
		minBlocks = 140
	}

	scales := [2]int{22, 38}
	var ws waveScratch
	ws.ensure(max(w, h))

	evalSegmentAll := func(segLen, segOrigin, fixedCoord int, vert bool, acc *[2][6]waveAccum) {
		for si, coarseRad := range scales {
			if segLen < coarseRad*2+24 {
				continue
			}
			for c := range 3 {
				if si == 0 {
					tentBlurInto(ws.fine[c][:segLen], ws.rawRGB[c][:segLen], ws.tmp[:segLen], ws.ps[:segLen+1], 4)
				}
				tentBlurInto(ws.c1[c][:segLen], ws.fine[c][:segLen], ws.tmp[:segLen], ws.ps[:segLen+1], coarseRad)
				tentBlurInto(ws.c2[c][:segLen], ws.c1[c][:segLen], ws.tmp[:segLen], ws.ps[:segLen+1], coarseRad)
			}
			for i := range segLen {
				mc := 0.0
				for c := range 3 {
					ws.macRGB[c][i] = 2*ws.c1[c][i] - ws.c2[c][i]
					if d := math.Abs(ws.c1[c][i] - ws.c2[c][i]); d > mc {
						mc = d
					}
				}
				ws.curv[i] = mc
			}

			trim := min(coarseRad, segLen/4)
			maxHalfPeriod := coarseRad * 5

			for ci := range 6 {
				thresh := 0.095
				if ci >= 3 {
					thresh = 0.085
				}
				exts := ws.exts[:0]
				for i := trim; i < segLen-trim; i++ {
					var fv, mv float64
					switch ci {
					case 0, 1, 2:
						fv = ws.fine[ci][i]
						mv = ws.macRGB[ci][i]
					case 3:
						fv = ws.fine[0][i] - ws.fine[1][i]
						mv = ws.macRGB[0][i] - ws.macRGB[1][i]
					case 4:
						fv = ws.fine[1][i] - ws.fine[2][i]
						mv = ws.macRGB[1][i] - ws.macRGB[2][i]
					default:
						fv = ws.fine[2][i] - ws.fine[0][i]
						mv = ws.macRGB[2][i] - ws.macRGB[0][i]
					}
					v := fv - mv
					av := math.Abs(v)
					if av < thresh {
						continue
					}
					sgn := 1
					if v < 0 {
						sgn = -1
					}
					if len(exts) == 0 || exts[len(exts)-1].sign != sgn {
						exts = append(exts, waveExt{idx: i, sign: sgn, val: av})
					} else if av > exts[len(exts)-1].val {
						exts[len(exts)-1] = waveExt{idx: i, sign: sgn, val: av}
					}
				}
				ws.exts = exts

				bestCyc := 0
				ampAvg := 0.0
				bestLo, bestHi := 0, 0
				chain := 0
				chainStart := 0
				curAmpSum := 0.0

				for k := 0; k+1 < len(exts); k++ {
					i0, i1 := exts[k].idx, exts[k+1].idx
					dist := i1 - i0
					amp := exts[k].val + exts[k+1].val

					maxCurv := 0.0
					for p := i0; p <= i1; p += 2 {
						if ws.curv[p] > maxCurv {
							maxCurv = ws.curv[p]
						}
					}

					bestDelta := 0.0
					domCh := 0
					for c := range 3 {
						if d := math.Abs(ws.macRGB[c][i1] - ws.macRGB[c][i0]); d > bestDelta {
							bestDelta = d
							domCh = c
						}
					}
					slopePerPx := bestDelta / float64(max(1, dist))

					monotonic := true
					dir := 1.0
					if ws.macRGB[domCh][i1] < ws.macRGB[domCh][i0] {
						dir = -1.0
					}
					step := max(2, dist/6)
					for p := i0; p+step <= i1; p += step {
						if (ws.macRGB[domCh][p+step]-ws.macRGB[domCh][p])*dir < -0.04 {
							monotonic = false
							break
						}
					}

					if monotonic && maxCurv <= 0.42 && dist >= 6 && dist <= maxHalfPeriod &&
						amp >= 0.21 && amp <= 1.45 && bestDelta >= 0.20 && slopePerPx <= 0.22 {
						if chain == 0 {
							chainStart = k
							curAmpSum = 0
						}
						chain++
						curAmpSum += amp
						if chain >= 4 {
							cs, ce := exts[chainStart].idx, i1
							chainMono := false
							for c := range 3 {
								span := ws.macRGB[c][ce] - ws.macRGB[c][cs]
								if math.Abs(span) < 1.5 {
									continue
								}
								cdir := 1.0
								if span < 0 {
									cdir = -1.0
								}
								ok := true
								cstep := max(4, (ce-cs)/10)
								for p := cs; p+cstep <= ce; p += cstep {
									if (ws.macRGB[c][p+cstep]-ws.macRGB[c][p])*cdir < -0.08 {
										ok = false
										break
									}
								}
								if ok {
									chainMono = true
									break
								}
							}
							if chainMono && chain > bestCyc {
								bestCyc = chain
								ampAvg = curAmpSum / float64(chain)
								bestLo, bestHi = cs, ce
							}
						}
					} else {
						chain = 0
					}
				}

				wa := &acc[si][ci]
				obs := &wa.lines[len(wa.lines)-1]
				obs.tested = true
				if bestCyc >= 4 {
					obs.hit = true
					obs.cyc += bestCyc
					if ampAvg > obs.amp {
						obs.amp = ampAvg
					}
					wa.markSpan(b.Min.X, b.Min.Y, bs, vert, fixedCoord, segOrigin+bestLo, segOrigin+bestHi)
				}
			}
		}
	}

	summarize := func(wa *waveAccum, compRect image.Rectangle, ch, axis string) *BandingFinding {
		const winSize = 24
		var testedObs []waveLineObs
		hits, totCyc, maxCyc := 0, 0, 0
		ampSum := 0.0
		for _, o := range wa.lines {
			if !o.tested {
				continue
			}
			testedObs = append(testedObs, o)
			if o.hit {
				hits++
				totCyc += o.cyc
				ampSum += o.amp
				if o.cyc > maxCyc {
					maxCyc = o.cyc
				}
			}
		}
		tested := len(testedObs)
		if hits == 0 || tested == 0 || maxCyc < 4 {
			return nil
		}

		maxWinHits, bestWinCyc := 0, 0
		bestWinAmpSum := 0.0
		curHits, curCyc := 0, 0
		curAmp := 0.0
		for i, o := range testedObs {
			if o.hit {
				curHits++
				curCyc += o.cyc
				curAmp += o.amp
			}
			if i >= winSize && testedObs[i-winSize].hit {
				curHits--
				curCyc -= testedObs[i-winSize].cyc
				curAmp -= testedObs[i-winSize].amp
			}
			if curHits > maxWinHits || (curHits == maxWinHits && curCyc > bestWinCyc) {
				maxWinHits = curHits
				bestWinCyc = curCyc
				bestWinAmpSum = curAmp
			}
		}

		lineRatio := float64(hits) / float64(tested)
		meanAmp := ampSum / float64(hits)
		if maxWinHits > 0 && lineRatio < 0.18 {
			meanAmp = bestWinAmpSum / float64(maxWinHits)
		}

		globalFail := hits >= 14 && totCyc >= 80 && lineRatio >= 0.18
		localSwathFail := maxWinHits >= 16 && bestWinCyc >= 90 && meanAmp >= 0.36
		if !globalFail && !localSwathFail {
			return nil
		}

		rect := compRect
		if wa.hasBB && wa.maxGX >= wa.minGX && wa.maxGY >= wa.minGY {
			rect = image.Rect(
				b.Min.X+wa.minGX*bs,
				b.Min.Y+wa.minGY*bs,
				b.Min.X+(wa.maxGX+1)*bs,
				b.Min.Y+(wa.maxGY+1)*bs,
			)
		}
		return &BandingFinding{
			Code:    "spatial_banding_wave",
			Channel: ch,
			Axis:    axis,
			Bounds:  rect,
			Message: fmt.Sprintf(
				"8-bit quantization Mach banding on %s (%s, %v): %d/%d scanlines (%.0f%%, %d half-cycles, maxChain=%d, amp=%.2f levels)",
				ch, axis, rect, hits, tested, lineRatio*100, totCyc, maxCyc, meanAmp,
			),
			score: float64(hits)/50.0 + float64(totCyc)/300.0,
		}
	}

	var out []BandingFinding
	curID := 0
	for idx := range blocks {
		if visited[idx] || !interior[idx] {
			continue
		}
		curID++
		cid := curID
		q := []int{idx}
		visited[idx] = true
		compID[idx] = cid
		var comp []int
		minGX, minGY := gridW, gridH
		maxGX, maxGY := -1, -1
		for len(q) > 0 {
			c := q[0]
			q = q[1:]
			comp = append(comp, c)
			gx, gy := c%gridW, c/gridW
			minGX = min(minGX, gx)
			minGY = min(minGY, gy)
			maxGX = max(maxGX, gx)
			maxGY = max(maxGY, gy)
			for _, d := range dirs {
				nx, ny := gx+d[0], gy+d[1]
				if nx < 0 || ny < 0 || nx >= gridW || ny >= gridH {
					continue
				}
				ni := ny*gridW + nx
				if visited[ni] || !interior[ni] {
					continue
				}
				if math.Abs(blocks[c].mean[0]-blocks[ni].mean[0]) <= 2.5 &&
					math.Abs(blocks[c].mean[1]-blocks[ni].mean[1]) <= 2.5 &&
					math.Abs(blocks[c].mean[2]-blocks[ni].mean[2]) <= 2.5 {
					visited[ni] = true
					compID[ni] = cid
					q = append(q, ni)
				}
			}
		}
		if len(comp) < minBlocks {
			continue
		}
		bboxBlocks := (maxGX - minGX + 1) * (maxGY - minGY + 1)
		if len(comp) < (gridW*gridH)/25 && float64(len(comp))/float64(max(1, bboxBlocks)) < 0.42 {
			continue
		}

		x0, y0 := minGX*bs, minGY*bs
		x1, y1 := (maxGX+1)*bs, (maxGY+1)*bs
		compRect := image.Rect(b.Min.X+x0, b.Min.Y+y0, b.Min.X+x1, b.Min.Y+y1)
		var best *BandingFinding

		// Horizontal scanlines
		{
			var acc [2][6]waveAccum
			nLines := max(0, (y1-2-(y0+2)+3)/4)
			for si := range 2 {
				for ci := range 6 {
					acc[si][ci] = waveAccum{lines: make([]waveLineObs, 0, nLines), gridW: gridW, gridH: gridH}
				}
			}
			ws.ensure(x1 - x0)
			for y := y0 + 2; y < y1-2; y += 4 {
				for si := range 2 {
					for ci := range 6 {
						acc[si][ci].lines = append(acc[si][ci].lines, waveLineObs{})
					}
				}
				gy := y / bs
				row := y * w
				segLen, segStart := 0, 0
				for x := x0; x < x1; x++ {
					if compID[gy*gridW+(x/bs)] == cid {
						if segLen == 0 {
							segStart = x
						}
						p := row + x
						ws.rawRGB[0][segLen] = float64(chMean[0][p])
						ws.rawRGB[1][segLen] = float64(chMean[1][p])
						ws.rawRGB[2][segLen] = float64(chMean[2][p])
						segLen++
					} else if segLen > 0 {
						evalSegmentAll(segLen, b.Min.X+segStart, b.Min.Y+y, false, &acc)
						segLen = 0
					}
				}
				if segLen > 0 {
					evalSegmentAll(segLen, b.Min.X+segStart, b.Min.Y+y, false, &acc)
				}
			}
			for si := range 2 {
				for ci := range 6 {
					if f := summarize(&acc[si][ci], compRect, waveChannelNames[ci], "horizontal"); f != nil && (best == nil || f.score > best.score) {
						best = f
					}
				}
			}
		}

		// Vertical scanlines
		{
			var acc [2][6]waveAccum
			nLines := max(0, (x1-2-(x0+2)+3)/4)
			for si := range 2 {
				for ci := range 6 {
					acc[si][ci] = waveAccum{lines: make([]waveLineObs, 0, nLines), gridW: gridW, gridH: gridH}
				}
			}
			ws.ensure(y1 - y0)
			for x := x0 + 2; x < x1-2; x += 4 {
				for si := range 2 {
					for ci := range 6 {
						acc[si][ci].lines = append(acc[si][ci].lines, waveLineObs{})
					}
				}
				gx := x / bs
				segLen, segStart := 0, 0
				for y := y0; y < y1; y++ {
					if compID[(y/bs)*gridW+gx] == cid {
						if segLen == 0 {
							segStart = y
						}
						p := y*w + x
						ws.rawRGB[0][segLen] = float64(chMean[0][p])
						ws.rawRGB[1][segLen] = float64(chMean[1][p])
						ws.rawRGB[2][segLen] = float64(chMean[2][p])
						segLen++
					} else if segLen > 0 {
						evalSegmentAll(segLen, b.Min.Y+segStart, b.Min.X+x, true, &acc)
						segLen = 0
					}
				}
				if segLen > 0 {
					evalSegmentAll(segLen, b.Min.Y+segStart, b.Min.X+x, true, &acc)
				}
			}
			for si := range 2 {
				for ci := range 6 {
					if f := summarize(&acc[si][ci], compRect, waveChannelNames[ci], "vertical"); f != nil && (best == nil || f.score > best.score) {
						best = f
					}
				}
			}
		}

		if best != nil {
			out = append(out, *best)
		}
	}
	return out
}

// SimulateWideGamut8BitRequantization simulates compositing an 8-bit sRGB
// framebuffer onto an 8-bit Display-P3 (bt2020=false) or BT.2020 (bt2020=true)
// output buffer without secondary dithering.
func SimulateWideGamut8BitRequantization(src *image.RGBA, bt2020 bool) *image.RGBA {
	b := src.Bounds()
	dst := image.NewRGBA(b)
	m := [3][3]float64{
		{0.8224621, 0.1775380, 0.0000000},
		{0.0331941, 0.9668058, 0.0000000},
		{0.0170827, 0.0723974, 0.9105199},
	}
	if bt2020 {
		m = [3][3]float64{
			{0.6274039, 0.3292830, 0.0433131},
			{0.0690973, 0.9195404, 0.0113623},
			{0.0163914, 0.0880133, 0.8955953},
		}
	}
	var lut [256]float64
	for i := range 256 {
		u := float64(i) / 255.0
		if u <= 0.04045 {
			lut[i] = u / 12.92
		} else {
			lut[i] = math.Pow((u+0.055)/1.055, 2.4)
		}
	}
	encodeByte := func(u float64) uint8 {
		if u <= 0 {
			return 0
		}
		if u >= 1 {
			return 255
		}
		var s float64
		if u <= 0.0031308 {
			s = 12.92 * u
		} else {
			s = 1.055*math.Pow(u, 1.0/2.4) - 0.055
		}
		return uint8(math.Round(s * 255.0))
	}
	for y := b.Min.Y; y < b.Max.Y; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			off := src.PixOffset(x, y)
			lr, lg, lb := lut[src.Pix[off]], lut[src.Pix[off+1]], lut[src.Pix[off+2]]
			dst.Pix[off] = encodeByte(m[0][0]*lr + m[0][1]*lg + m[0][2]*lb)
			dst.Pix[off+1] = encodeByte(m[1][0]*lr + m[1][1]*lg + m[1][2]*lb)
			dst.Pix[off+2] = encodeByte(m[2][0]*lr + m[2][1]*lg + m[2][2]*lb)
			dst.Pix[off+3] = 255
		}
	}
	return dst
}

// RenderDirectDisplayP38Bit evaluates an sRGB [0, 1] float64 scene callback
// directly into an 8-bit Display-P3 framebuffer using the exact single-pass
// production WebGL2 display-p3 pipeline: finishBackdrop skips sRGB pre-dither
// when outputDithered() is true, and MyGo's effect.glsl converts float32 sRGB
// -> Display-P3 (with exact neutral-gray R == G == B identity) before applying
// chroma-aware 3-channel decorrelated IGN dither once in Display-P3 at
// pixel + (19, 47) with exact-integer taper mask.
func RenderDirectDisplayP38Bit(w, h int, eval func(x, y int) [3]float64) *image.RGBA {
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	srgbToLinear := func(u float64) float64 {
		if u <= 0 {
			return 0
		}
		if u >= 1 {
			return 1
		}
		if u <= 0.04045 {
			return u / 12.92
		}
		return math.Pow((u+0.055)/1.055, 2.4)
	}
	linearToSRGB := func(u float64) float64 {
		if u <= 0 {
			return 0
		}
		if u >= 1 {
			return 1
		}
		if u <= 0.0031308 {
			return 12.92 * u
		}
		return 1.055*math.Pow(u, 1.0/2.4) - 0.055
	}
	ignUnit := func(px, py float64) float64 {
		dot := px*0.06711056 + py*0.00583715
		f1 := dot - math.Floor(dot)
		v := 52.982919 * f1
		return (v - math.Floor(v)) - 0.5
	}
	// W3C CSS Color 4 linear sRGB -> Display-P3 (D65) matrix matching
	// MyGo internal/gpu/gl/shader.glsl srgbToP3RGB.
	const (
		m00, m01, m02 = 0.8224621, 0.1775379, 0.0
		m10, m11, m12 = 0.0331941, 0.9668059, 0.0
		m20, m21, m22 = 0.0170827, 0.0723974, 0.9105199
	)
	for y := range h {
		py := float64(y) + 0.5 + 47.0
		for x := range w {
			px := float64(x) + 0.5 + 19.0
			raw := eval(x, y)
			sr := max(0.0, min(1.0, raw[0]))
			sg := max(0.0, min(1.0, raw[1]))
			sb := max(0.0, min(1.0, raw[2]))
			var p3 [3]float64
			if sr == sg && sg == sb {
				p3 = [3]float64{sr, sg, sb}
			} else {
				lr, lg, lb := srgbToLinear(sr), srgbToLinear(sg), srgbToLinear(sb)
				p3 = [3]float64{
					linearToSRGB(m00*lr + m01*lg + m02*lb),
					linearToSRGB(m10*lr + m11*lg + m12*lb),
					linearToSRGB(m20*lr + m21*lg + m22*lb),
				}
			}
			n0 := ignUnit(px, py)
			nUnit := [3]float64{n0, n0, n0}
			if max(p3[0], max(p3[1], p3[2]))-min(p3[0], min(p3[1], p3[2])) > 1e-5 {
				nUnit[1] = ignUnit(px+17.0, py+29.0)
				nUnit[2] = ignUnit(px+41.0, py+13.0)
			}
			off := dst.PixOffset(x, y)
			for ch := range 3 {
				scaled := p3[ch] * 255.0
				frac := math.Abs(scaled - math.Floor(scaled+0.5))
				ditherMask := max(0.0, min(1.0, frac*250.0))
				n := nUnit[ch] * ditherMask * ((254.0 / 255.0) / 255.0)
				room := min(p3[ch], 1.0-p3[ch])
				delta := max(-room, min(room, n))
				iv := int(math.Round((p3[ch] + delta) * 255.0))
				if iv < 0 {
					iv = 0
				} else if iv > 255 {
					iv = 255
				}
				dst.Pix[off+ch] = uint8(iv)
			}
			dst.Pix[off+3] = 255
		}
	}
	return dst
}

func absDiffByte(a, b uint8) int {
	if a >= b {
		return int(a - b)
	}
	return int(b - a)
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func overlapMinRatio(a, b image.Rectangle) float64 {
	inter := a.Intersect(b)
	if inter.Empty() {
		return 0
	}
	ia := float64(inter.Dx() * inter.Dy())
	ma := float64(min(max(1, a.Dx()*a.Dy()), max(1, b.Dx()*b.Dy())))
	return ia / ma
}
