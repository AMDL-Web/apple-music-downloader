//go:build arm64 && !purego

package flacenc

//go:noescape
func autocorrF64NEON8Asm(autoc *float64, x *float64, n int)

//go:noescape
func autocorrF64NEON12Asm(autoc *float64, x *float64, n int)

//go:noescape
func lpcResidualEncodeArm64Asm(dst, src, coeffs *int32, outLen, order int, shift uint64)

//go:noescape
func fixedAbsSumsArm64Asm(s *int32, n int, sums *[5]uint64)

//go:noescape
func riceFinestStatsArm64Asm(res *int32, n int) (zzSum, maxU uint64)

//go:noescape
func riceExactShifts4Arm64Asm(res *int32, n int, kLo uint64) (s0, s1, s2, s3 uint64)

//go:noescape
func writeRicePartitionArm64Asm(dst *byte, res *int32, n int, k, acc, nbit uint64) (written int, outAcc, outNbit uint64)

//go:noescape
func packStereo16LEArm64Asm(dst *byte, l, r *int32, n int)

func scanChannel(s []int32) (bool, int32) {
	return scanChannelPureGo(s)
}

func stereoDecorrelateAndScan(mid, side, l, r []int32) (int32, int32, int32, int32, bool, bool, bool, bool) {
	return stereoDecorrelateAndScanPureGo(mid, side, l, r)
}

func fixedAbsSums(s []int32, sums *[5]uint64) {
	n := len(s)
	if n < 8 {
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
	fixedAbsSumsArm64Asm(&s[4], n-4, sums)
}

func applyWindowI32ToF64(dst []float64, src []int32, win []float64) {
	applyWindowI32ToF64PureGo(dst, src, win)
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
	autocorrF64PureGo(autoc, x, maxLag)
}

func lpcResidualEncode(dst, src, coeffs []int32, shift int) {
	order := len(coeffs)
	outLen := len(src) - order
	if outLen <= 0 || order == 0 {
		return
	}
	lpcResidualEncodeArm64Asm(&dst[0], &src[0], &coeffs[0], outLen, order, uint64(shift))
}

func riceFinestStats(res []int32) (uint64, uint64) {
	if len(res) == 0 {
		return 0, 0
	}
	return riceFinestStatsArm64Asm(&res[0], len(res))
}

func riceExactShifts4(res []int32, kLo int) (uint64, uint64, uint64, uint64) {
	if len(res) == 0 {
		return 0, 0, 0, 0
	}
	return riceExactShifts4Arm64Asm(&res[0], len(res), uint64(kLo))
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
	if n < 4 {
		packStereo16LEPureGo(dst, l, r)
		return
	}
	vec := n &^ 1
	packStereo16LEArm64Asm(&dst[0], &l[0], &r[0], vec)
	if vec < n {
		packStereo16LEPureGo(dst[vec*4:], l[vec:], r[vec:])
	}
}

func packStereo24LE(dst []byte, l, r []int32) {
	packStereo24LEPureGo(dst, l, r)
}
