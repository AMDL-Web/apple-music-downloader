package flacenc

import "encoding/binary"

func scanChannelPureGo(s []int32) (allEq bool, orAll int32) {
	if len(s) == 0 {
		return true, 0
	}
	first := s[0]
	var diff int32
	for _, v := range s {
		orAll |= v
		diff |= v ^ first
	}
	return diff == 0, orAll
}

func stereoDecorrelateAndScanPureGo(mid, side, l, r []int32) (orL, orR, orM, orS int32, eqL, eqR, eqM, eqS bool) {
	n := len(l)
	if n == 0 {
		return 0, 0, 0, 0, true, true, true, true
	}
	_ = r[n-1]
	_ = mid[n-1]
	_ = side[n-1]
	l0 := l[0]
	r0 := r[0]
	m0 := (l0 + r0) >> 1
	s0 := l0 - r0
	var dL, dR, dM, dS int32
	for i := range n {
		lv := l[i]
		rv := r[i]
		mv := (lv + rv) >> 1
		sv := lv - rv
		mid[i] = mv
		side[i] = sv
		orL |= lv
		orR |= rv
		orM |= mv
		orS |= sv
		dL |= lv ^ l0
		dR |= rv ^ r0
		dM |= mv ^ m0
		dS |= sv ^ s0
	}
	return orL, orR, orM, orS, dL == 0, dR == 0, dM == 0, dS == 0
}

func abs64(v int32) uint64 {
	m := v >> 31
	return uint64(uint32((v ^ m) - m))
}

func fixedAbsSumsPureGo(s []int32, sums *[5]uint64) {
	*sums = [5]uint64{}
	n := len(s)
	if n == 0 {
		return
	}
	var s0, s1, s2, s3, s4 uint64
	var p1, p2, p3 int32
	for i, v := range s {
		s0 += abs64(v)
		if i >= 1 {
			d1 := v - s[i-1]
			s1 += abs64(d1)
			if i >= 2 {
				d2 := d1 - p1
				s2 += abs64(d2)
				if i >= 3 {
					d3 := d2 - p2
					s3 += abs64(d3)
					if i >= 4 {
						d4 := d3 - p3
						s4 += abs64(d4)
					}
					p3 = d3
				}
				p2 = d2
			}
			p1 = d1
		}
	}
	sums[0], sums[1], sums[2], sums[3], sums[4] = s0, s1, s2, s3, s4
}

func applyWindowI32ToF64PureGo(dst []float64, src []int32, win []float64) {
	n := len(src)
	if n == 0 {
		return
	}
	_ = dst[n-1]
	_ = win[n-1]
	for i := range n {
		dst[i] = float64(src[i]) * win[i]
	}
}

func autocorrF64PureGo(autoc []float64, x []float64, maxLag int) {
	n := len(x)
	for lag := 0; lag <= maxLag; lag++ {
		var sum float64
		for i := lag; i < n; i++ {
			sum += x[i] * x[i-lag]
		}
		autoc[lag] = sum
	}
}

func lpcResidualEncodePureGo(dst, src, coeffs []int32, shift int) {
	order := len(coeffs)
	outLen := len(src) - order
	if outLen <= 0 {
		return
	}
	sh := uint(shift) & 63
	_ = dst[outLen-1]
	for i := range outLen {
		var sum int64
		base := i + order - 1
		for j := range order {
			sum += int64(coeffs[j]) * int64(src[base-j])
		}
		dst[i] = src[i+order] - int32(sum>>sh)
	}
}

func riceFinestStatsPureGo(res []int32) (zzSum, maxU uint64) {
	for _, r := range res {
		u := zigzag32(r)
		zzSum += u
		if u > maxU {
			maxU = u
		}
	}
	return zzSum, maxU
}

func riceExactShifts4PureGo(res []int32, kLo int) (s0, s1, s2, s3 uint64) {
	sh := uint(kLo) & 63
	for _, r := range res {
		u := zigzag32(r) >> sh
		s0 += u
		s1 += u >> 1
		s2 += u >> 2
		s3 += u >> 3
	}
	return s0, s1, s2, s3
}

func writeRicePartitionPureGo(dst []byte, res []int32, k uint, acc uint64, nbit uint) (written int, outAcc uint64, outNbit uint) {
	mask := (uint64(1) << k) - 1
	stop := uint64(1) << k
	maxQ := uint64(56 - k)
	free := 64 - nbit
	pos := 0

	for _, r := range res {
		u := zigzag32(r)
		q := u >> k
		val := stop | (u & mask)
		if q <= maxQ {
			nb := uint(q) + k + 1
			if nb < free {
				free -= nb
				acc |= val << free
			} else if nb == free {
				acc |= val
				binary.BigEndian.PutUint64(dst[pos:], acc)
				pos += 8
				acc = 0
				free = 64
			} else {
				rem := nb - free
				acc |= val >> rem
				binary.BigEndian.PutUint64(dst[pos:], acc)
				pos += 8
				free = 64 - rem
				acc = val << free
			}
			continue
		}

		// Rare large-quotient outlier: emit q zero bits, then stop + k-bit remainder.
		for q >= uint64(free) {
			binary.BigEndian.PutUint64(dst[pos:], acc)
			pos += 8
			q -= uint64(free)
			acc = 0
			free = 64
		}
		free -= uint(q)
		nb := k + 1
		if nb < free {
			free -= nb
			acc |= val << free
		} else if nb == free {
			acc |= val
			binary.BigEndian.PutUint64(dst[pos:], acc)
			pos += 8
			acc = 0
			free = 64
		} else {
			rem := nb - free
			acc |= val >> rem
			binary.BigEndian.PutUint64(dst[pos:], acc)
			pos += 8
			free = 64 - rem
			acc = val << free
		}
	}
	return pos, acc, 64 - free
}

func packStereo16LEPureGo(dst []byte, l, r []int32) {
	n := len(l)
	if n == 0 {
		return
	}
	_ = dst[n*4-1]
	_ = r[n-1]
	off := 0
	for i := range n {
		lv, rv := l[i], r[i]
		dst[off] = byte(lv)
		dst[off+1] = byte(lv >> 8)
		dst[off+2] = byte(rv)
		dst[off+3] = byte(rv >> 8)
		off += 4
	}
}

func packStereo24LEPureGo(dst []byte, l, r []int32) {
	n := len(l)
	if n == 0 {
		return
	}
	_ = dst[n*6-1]
	_ = r[n-1]
	off := 0
	for i := range n {
		lv, rv := l[i], r[i]
		dst[off] = byte(lv)
		dst[off+1] = byte(lv >> 8)
		dst[off+2] = byte(lv >> 16)
		dst[off+3] = byte(rv)
		dst[off+4] = byte(rv >> 8)
		dst[off+5] = byte(rv >> 16)
		off += 6
	}
}
