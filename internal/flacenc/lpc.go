package flacenc

import "math"

// tukeyWindowInto fills dst with a Tukey window of length len(dst) and taper
// fraction alpha (0.5 by default).
func tukeyWindowInto(dst []float64, alpha float64) {
	n := len(dst)
	if n <= 1 || alpha <= 0 {
		for i := range dst {
			dst[i] = 1
		}
		return
	}
	nm1 := float64(n - 1)
	if alpha >= 1 {
		for i := range dst {
			dst[i] = 0.5 * (1 - math.Cos(2*math.Pi*float64(i)/nm1))
		}
		return
	}
	edge := alpha * nm1 / 2
	upper := nm1 * (1 - alpha/2)
	for i := range dst {
		x := float64(i)
		switch {
		case x < edge:
			dst[i] = 0.5 * (1 + math.Cos(math.Pi*(2*x/(alpha*nm1)-1)))
		case x <= upper:
			dst[i] = 1
		default:
			dst[i] = 0.5 * (1 + math.Cos(math.Pi*(2*x/(alpha*nm1)-2/alpha+1)))
		}
	}
}

type lpcScratch struct {
	maxOrder   int
	windowed   []float64
	autoc      []float64
	lpcFlat    []float64
	errByOrder []float64
	lpcWork    []float64
}

func newLPCScratch(maxBlock, maxOrder int) lpcScratch {
	if maxOrder < 1 {
		return lpcScratch{}
	}
	return lpcScratch{
		maxOrder:   maxOrder,
		windowed:   make([]float64, maxBlock),
		autoc:      make([]float64, maxOrder+1),
		lpcFlat:    make([]float64, (maxOrder+1)*maxOrder),
		errByOrder: make([]float64, maxOrder+1),
		lpcWork:    make([]float64, maxOrder),
	}
}

func (sc *lpcScratch) ensureBlock(n int) {
	if cap(sc.windowed) < n {
		sc.windowed = make([]float64, n)
	}
	sc.windowed = sc.windowed[:n]
}

// levinsonInto runs Levinson-Durbin recursion, storing predictor rows at fixed
// stride in lpcFlat[order*stride : order*stride+order] (decoder sign convention).
func levinsonInto(lpcFlat, errByOrder, lpcWork, autoc []float64, maxOrder, stride int) int {
	errByOrder[0] = autoc[0]
	lpc := lpcWork[:maxOrder]
	err := autoc[0]
	for i := range maxOrder {
		if err <= 0 {
			return i
		}
		r := -autoc[i+1]
		for j := range i {
			r -= lpc[j] * autoc[i-j]
		}
		r /= err

		lpc[i] = r
		for j := range i / 2 {
			tmp := lpc[j]
			lpc[j] += r * lpc[i-1-j]
			lpc[i-1-j] += r * tmp
		}
		if i%2 == 1 {
			lpc[i/2] += lpc[i/2] * r
		}
		err *= 1 - r*r

		order := i + 1
		row := lpcFlat[order*stride : order*stride+order]
		for j := range order {
			row[j] = -lpc[j]
		}
		errByOrder[order] = err
	}
	return maxOrder
}

func estimateBestLPCOrder(errByOrder []float64, maxComputed, blockLen, perOrderHeaderBits int) int {
	bestOrder := 1
	bestBits := math.Inf(1)
	for o := 1; o <= maxComputed; o++ {
		e := errByOrder[o]
		if e <= 0 {
			return o
		}
		bps := 0.5 * math.Log2(e)
		if bps < 0 {
			bps = 0
		}
		total := bps*float64(blockLen-o) + float64(o*perOrderHeaderBits)
		if total < bestBits {
			bestBits, bestOrder = total, o
		}
	}
	return bestOrder
}

func quantizeLPCCoeffs(qOut []int32, lpc []float64, precision int) (shift int, ok bool) {
	cmax := 0.0
	for _, c := range lpc {
		if math.IsNaN(c) || math.IsInf(c, 0) {
			return 0, false
		}
		if a := math.Abs(c); a > cmax {
			cmax = a
		}
	}
	if cmax <= 0 {
		return 0, false
	}

	_, exp := math.Frexp(cmax)
	shift = min(precision-1-exp, maxQLPShift)
	shift = max(shift, 0)

	qmax := int32(1)<<uint(precision-1) - 1
	qmin := -(int32(1) << uint(precision-1))
	scale := math.Ldexp(1, shift)

	var errAcc float64
	for i, c := range lpc {
		errAcc += c * scale
		rounded := math.Round(errAcc)
		v := rounded
		if v > float64(qmax) {
			v = float64(qmax)
		} else if v < float64(qmin) {
			v = float64(qmin)
		}
		errAcc -= rounded
		qOut[i] = int32(v)
	}
	return shift, true
}

// analyzeLPC performs windowing, autocorrelation, Levinson-Durbin, order
// selection, quantization, and RFC 9639 §9.2.7.3 residual-range safety checking.
func analyzeLPC(samples []int32, window []float64, maxOrder, precision, eff int, sc *lpcScratch, qOut []int32) (order, shift int, ok bool) {
	if precision < 1 || precision > 15 {
		return 0, 0, false
	}
	n := len(samples)
	mo := min(maxOrder, n-1, maxLPCOrder)
	if mo < 1 || len(window) != n {
		return 0, 0, false
	}
	sc.ensureBlock(n)
	windowed := sc.windowed[:n]
	applyWindowI32ToF64(windowed, samples, window)

	autoc := sc.autoc[:mo+1]
	autocorrF64(autoc, windowed, mo)
	if autoc[0] == 0 {
		return 0, 0, false
	}

	maxComputed := levinsonInto(sc.lpcFlat, sc.errByOrder, sc.lpcWork, autoc, mo, sc.maxOrder)
	if maxComputed < 1 {
		return 0, 0, false
	}

	best := estimateBestLPCOrder(sc.errByOrder, maxComputed, n, eff+precision)
	row := sc.lpcFlat[best*sc.maxOrder : best*sc.maxOrder+best]
	sh, qok := quantizeLPCCoeffs(qOut[:best], row, precision)
	if !qok {
		return 0, 0, false
	}

	// Prove every residual stays within RFC 9639 §9.2.7.3 [-(2^31-1), 2^31-1]
	// and never overflows int32 during SIMD FIR evaluation.
	var coeffAbsSum int64
	for i := range best {
		c := int64(qOut[i])
		if c < 0 {
			c = -c
		}
		coeffAbsSum += c
	}
	maxSample := int64(1) << uint(eff-1)
	maxPred := (coeffAbsSum * maxSample) >> uint(sh)
	if maxSample+maxPred > math.MaxInt32 {
		return 0, 0, false
	}
	return best, sh, true
}

// computeFixedResiduals computes the n-order fixed-predictor residuals of s
// into dst (len >= len(s)-order).
func computeFixedResiduals(dst, s []int32, order int) {
	n := len(s)
	switch order {
	case 0:
		copy(dst[:n], s)
	case 1:
		for i := 1; i < n; i++ {
			dst[i-1] = s[i] - s[i-1]
		}
	case 2:
		for i := 2; i < n; i++ {
			dst[i-2] = s[i] - 2*s[i-1] + s[i-2]
		}
	case 3:
		for i := 3; i < n; i++ {
			dst[i-3] = s[i] - 3*s[i-1] + 3*s[i-2] - s[i-3]
		}
	case 4:
		for i := 4; i < n; i++ {
			dst[i-4] = s[i] - 4*s[i-1] + 6*s[i-2] - 4*s[i-3] + s[i-4]
		}
	}
}
