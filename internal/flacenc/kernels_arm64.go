//go:build arm64 && !purego

package flacenc

//go:noescape
func stereoDecorrelateAndScanNEONAsm(mid, side, l, r *int32, n int) (orL, orR, orM, orS, dL, dR, dM, dS int32)

//go:noescape
func fixedAbsSumsNEONAsm(s *int32, n int, sums *[5]uint64)

//go:noescape
func applyWindowI32ToF64NEONAsm(dst *float64, src *int32, win *float64, n int)

//go:noescape
func autocorrF64NEON8Asm(autoc *float64, x *float64, n int)

//go:noescape
func autocorrF64NEON12Asm(autoc *float64, x *float64, n int)

//go:noescape
func autocorrF64NEON4StepAsm(autoc *float64, x *float64, n int, lag int)

//go:noescape
func lpcResidualEncodeNEONAsm(dst, src, coeffs *int32, outLen, order int, shift uint64)

//go:noescape
func riceFinestStatsNEONAsm(res *int32, n int) (zzSum, maxU uint64)

//go:noescape
func riceExactShifts4NEONAsm(res *int32, n int, kLo uint64) (s0, s1, s2, s3 uint64)

//go:noescape
func writeRicePartitionArm64Asm(dst *byte, res *int32, n int, k, acc, nbit uint64) (written int, outAcc, outNbit uint64)

//go:noescape
func packStereo16LENEONAsm(dst *byte, l, r *int32, n int)

//go:noescape
func packStereo24LENEONAsm(dst *byte, l, r *int32, n int)

func scanChannel(s []int32) (bool, int32) {
	return scanChannelPureGo(s)
}

func stereoDecorrelateAndScan(mid, side, l, r []int32) (orL, orR, orM, orS int32, eqL, eqR, eqM, eqS bool) {
	n := len(l)
	if n < 8 {
		return stereoDecorrelateAndScanPureGo(mid, side, l, r)
	}
	vec := n &^ 3
	var dL, dR, dM, dS int32
	orL, orR, orM, orS, dL, dR, dM, dS = stereoDecorrelateAndScanNEONAsm(&mid[0], &side[0], &l[0], &r[0], vec)
	if vec < n {
		l0, r0 := l[0], r[0]
		m0, s0 := (l0+r0)>>1, l0-r0
		for i := vec; i < n; i++ {
			lv, rv := l[i], r[i]
			mv, sv := (lv+rv)>>1, lv-rv
			mid[i], side[i] = mv, sv
			orL |= lv
			orR |= rv
			orM |= mv
			orS |= sv
			dL |= lv ^ l0
			dR |= rv ^ r0
			dM |= mv ^ m0
			dS |= sv ^ s0
		}
	}
	return orL, orR, orM, orS, dL == 0, dR == 0, dM == 0, dS == 0
}

func fixedAbsSums(s []int32, sums *[5]uint64) {
	n := len(s)
	if n < 12 {
		fixedAbsSumsPureGo(s, sums)
		return
	}
	*sums = [5]uint64{}
	var p1, p2 int32
	for i := range 4 {
		v := s[i]
		sums[0] += abs64(v)
		if i >= 1 {
			d1 := v - s[i-1]
			sums[1] += abs64(d1)
			if i >= 2 {
				d2 := d1 - p1
				sums[2] += abs64(d2)
				if i >= 3 {
					d3 := d2 - p2
					sums[3] += abs64(d3)
				}
				p2 = d2
			}
			p1 = d1
		}
	}
	vecCount := (n - 4) &^ 3
	if vecCount > 0 {
		fixedAbsSumsNEONAsm(&s[4], vecCount, sums)
	}
	for i := 4 + vecCount; i < n; i++ {
		v0, v1, v2, v3, v4 := s[i], s[i-1], s[i-2], s[i-3], s[i-4]
		d1 := v0 - v1
		d2 := d1 - (v1 - v2)
		d3 := d2 - ((v1 - v2) - (v2 - v3))
		d4 := d3 - (((v1 - v2) - (v2 - v3)) - ((v2 - v3) - (v3 - v4)))
		sums[0] += abs64(v0)
		sums[1] += abs64(d1)
		sums[2] += abs64(d2)
		sums[3] += abs64(d3)
		sums[4] += abs64(d4)
	}
}

func applyWindowI32ToF64(dst []float64, src []int32, win []float64) {
	n := len(src)
	if n < 8 {
		applyWindowI32ToF64PureGo(dst, src, win)
		return
	}
	vec := n &^ 3
	applyWindowI32ToF64NEONAsm(&dst[0], &src[0], &win[0], vec)
	for i := vec; i < n; i++ {
		dst[i] = float64(src[i]) * win[i]
	}
}

func autocorrF64(autoc []float64, x []float64, maxLag int) {
	n := len(x)
	if n < maxLag+8 {
		autocorrF64PureGo(autoc, x, maxLag)
		return
	}
	switch maxLag {
	case 8:
		clear(autoc[:9])
		for i := range 8 {
			xi := x[i]
			for lag := 0; lag <= i; lag++ {
				autoc[lag] += xi * x[i-lag]
			}
		}
		vecCount := (n - 8) &^ 1
		autocorrF64NEON8Asm(&autoc[0], &x[8], vecCount)
		for i := 8 + vecCount; i < n; i++ {
			xi := x[i]
			for lag := 0; lag <= 8; lag++ {
				autoc[lag] += xi * x[i-lag]
			}
		}
		return
	case 12:
		clear(autoc[:13])
		for i := range 12 {
			xi := x[i]
			for lag := 0; lag <= i; lag++ {
				autoc[lag] += xi * x[i-lag]
			}
		}
		vecCount := (n - 12) &^ 1
		autocorrF64NEON12Asm(&autoc[0], &x[12], vecCount)
		for i := 12 + vecCount; i < n; i++ {
			xi := x[i]
			for lag := 0; lag <= 12; lag++ {
				autoc[lag] += xi * x[i-lag]
			}
		}
		return
	}

	lag := 0
	for lag+3 <= maxLag {
		start := lag + 3
		autoc[lag], autoc[lag+1], autoc[lag+2], autoc[lag+3] = 0, 0, 0, 0
		for i := lag; i < start; i++ {
			xi := x[i]
			for l := lag; l <= i; l++ {
				autoc[l] += xi * x[i-l]
			}
		}
		vecCount := (n - start) &^ 1
		if vecCount > 0 {
			autocorrF64NEON4StepAsm(&autoc[lag], &x[start], vecCount, lag)
		}
		for i := start + vecCount; i < n; i++ {
			xi := x[i]
			autoc[lag] += xi * x[i-lag]
			autoc[lag+1] += xi * x[i-lag-1]
			autoc[lag+2] += xi * x[i-lag-2]
			autoc[lag+3] += xi * x[i-lag-3]
		}
		lag += 4
	}
	for ; lag <= maxLag; lag++ {
		var sum float64
		for i := lag; i < n; i++ {
			sum += x[i] * x[i-lag]
		}
		autoc[lag] = sum
	}
}

func lpcResidualEncode(dst, src, coeffs []int32, shift int) {
	order := len(coeffs)
	outLen := len(src) - order
	if outLen <= 0 || order == 0 {
		return
	}
	if outLen < 8 {
		lpcResidualEncodePureGo(dst, src, coeffs, shift)
		return
	}
	vec := outLen &^ 7
	lpcResidualEncodeNEONAsm(&dst[0], &src[0], &coeffs[0], vec, order, uint64(shift))
	if vec < outLen {
		sh := uint(shift) & 63
		for i := vec; i < outLen; i++ {
			var sum int64
			base := i + order - 1
			for j := range order {
				sum += int64(coeffs[j]) * int64(src[base-j])
			}
			dst[i] = src[i+order] - int32(sum>>sh)
		}
	}
}

func riceFinestStats(res []int32) (zzSum, maxU uint64) {
	n := len(res)
	if n < 8 {
		return riceFinestStatsPureGo(res)
	}
	vec := n &^ 3
	zzSum, maxU = riceFinestStatsNEONAsm(&res[0], vec)
	for i := vec; i < n; i++ {
		u := zigzag32(res[i])
		zzSum += u
		if u > maxU {
			maxU = u
		}
	}
	return zzSum, maxU
}

func riceExactShifts4(res []int32, kLo int) (s0, s1, s2, s3 uint64) {
	n := len(res)
	if n < 8 {
		return riceExactShifts4PureGo(res, kLo)
	}
	vec := n &^ 3
	s0, s1, s2, s3 = riceExactShifts4NEONAsm(&res[0], vec, uint64(kLo))
	sh := uint(kLo) & 63
	for i := vec; i < n; i++ {
		u := zigzag32(res[i]) >> sh
		s0 += u
		s1 += u >> 1
		s2 += u >> 2
		s3 += u >> 3
	}
	return s0, s1, s2, s3
}

func writeRicePartition(dst []byte, res []int32, k uint, acc uint64, nbit uint) (int, uint64, uint) {
	if len(res) == 0 {
		return 0, acc, nbit
	}
	w, outAcc, outNbit := writeRicePartitionArm64Asm(&dst[0], &res[0], len(res), uint64(k), acc, uint64(nbit))
	return w, outAcc, uint(outNbit)
}

func packStereo16LE(dst []byte, l, r []int32) {
	n := len(l)
	if n < 8 {
		packStereo16LEPureGo(dst, l, r)
		return
	}
	vec := n &^ 3
	packStereo16LENEONAsm(&dst[0], &l[0], &r[0], vec)
	if vec < n {
		packStereo16LEPureGo(dst[vec*4:], l[vec:], r[vec:])
	}
}

func packStereo24LE(dst []byte, l, r []int32) {
	n := len(l)
	if n < 8 {
		packStereo24LEPureGo(dst, l, r)
		return
	}
	// Stop with at least 1 trailing sample (6 bytes) so the final 16-byte
	// overlapping store at +12 stays strictly within dst[:n*6].
	vec := (n - 1) &^ 3
	if vec > 0 {
		packStereo24LENEONAsm(&dst[0], &l[0], &r[0], vec)
	}
	if vec < n {
		packStereo24LEPureGo(dst[vec*6:], l[vec:], r[vec:])
	}
}
