package media

import (
	"math"
	"unsafe"
)

const (
	// kWeightSubnormalFlushThreshold clears deep-silence IIR decay tails at
	// 100 ms sub-block boundaries (-4000 dBFS, ~100 orders of magnitude above
	// float64 subnormals) so sustained digital silence never hits subnormal traps.
	kWeightSubnormalFlushThreshold = 1e-200

	// interleavedUnpackChunk bounds stack scratch size (4 KiB) when feeding
	// interleaved LE PCM bytes through the SIMD planar K-weighting kernels.
	interleavedUnpackChunk = 512
)

// kWeightingStereoState holds ITU-R BS.1770-4 two-stage K-weighting Direct
// Form I coefficients (broadcast to 2 lanes for stereo L/R SIMD) and filter
// delay lines.
//
// Direct Form I computes the exact same transfer function as Direct Form II
// Transposed while halving the loop-carried FMA dependency chain from 2 FMAs
// to 1 FMA per sample. Stage 1 feedforward coefficients (b0s, b1s, b2s) are
// pre-multiplied by invFullScale (an exact power of two for 16/24-bit PCM),
// eliminating a per-sample scale multiply with zero rounding loss.
//
// Field offsets are fixed and referenced by amd64 and arm64 assembly kernels;
// keep layout in sync with replaygain_simd_amd64.s and replaygain_simd_arm64.s.
type kWeightingStereoState struct {
	b0s   [2]float64 // offset 0:   stage1.b0 * invFullScale
	b1s   [2]float64 // offset 16:  stage1.b1 * invFullScale
	b2s   [2]float64 // offset 32:  stage1.b2 * invFullScale
	na1_1 [2]float64 // offset 48:  -stage1.a1
	na2_1 [2]float64 // offset 64:  -stage1.a2
	na1_2 [2]float64 // offset 80:  -stage2.a1
	na2_2 [2]float64 // offset 96:  -stage2.a2
	neg2  [2]float64 // offset 112: [-2.0, -2.0] (Stage 2 RLB HPF b1)
	absM  [2]uint64  // offset 128: [0x7fffffffffffffff, 0x7fffffffffffffff]

	x1   [2]float64 // offset 144: raw int32 input [n-1] as float64
	x2   [2]float64 // offset 160: raw int32 input [n-2] as float64
	y1_1 [2]float64 // offset 176: stage 1 output [n-1]
	y1_2 [2]float64 // offset 192: stage 1 output [n-2]
	y2_1 [2]float64 // offset 208: stage 2 output [n-1]
	y2_2 [2]float64 // offset 224: stage 2 output [n-2]
}

func newKWeightingStereoState(sampleRate int, invFullScale float64) kWeightingStereoState {
	f1, f2 := kWeightingFilters(sampleRate)
	b0s := f1.b0 * invFullScale
	b1s := f1.b1 * invFullScale
	b2s := f1.b2 * invFullScale
	const absMask uint64 = 0x7fffffffffffffff
	return kWeightingStereoState{
		b0s:   [2]float64{b0s, b0s},
		b1s:   [2]float64{b1s, b1s},
		b2s:   [2]float64{b2s, b2s},
		na1_1: [2]float64{-f1.a1, -f1.a1},
		na2_1: [2]float64{-f1.a2, -f1.a2},
		na1_2: [2]float64{-f2.a1, -f2.a1},
		na2_2: [2]float64{-f2.a2, -f2.a2},
		neg2:  [2]float64{-2.0, -2.0},
		absM:  [2]uint64{absMask, absMask},
	}
}

func (st *kWeightingStereoState) resetDelay() {
	st.x1 = [2]float64{}
	st.x2 = [2]float64{}
	st.y1_1 = [2]float64{}
	st.y1_2 = [2]float64{}
	st.y2_1 = [2]float64{}
	st.y2_2 = [2]float64{}
}

func (st *kWeightingStereoState) flushSubnormals() {
	for c := range 2 {
		if math.Abs(st.y1_1[c]) < kWeightSubnormalFlushThreshold {
			st.y1_1[c] = 0
		}
		if math.Abs(st.y1_2[c]) < kWeightSubnormalFlushThreshold {
			st.y1_2[c] = 0
		}
		if math.Abs(st.y2_1[c]) < kWeightSubnormalFlushThreshold {
			st.y2_1[c] = 0
		}
		if math.Abs(st.y2_2[c]) < kWeightSubnormalFlushThreshold {
			st.y2_2[c] = 0
		}
	}
}

// kWeightStereoPlanarGeneric is the pure-Go branchless 2x-unrolled Direct
// Form I stereo K-weighting kernel used under -tags purego and non-amd64/arm64
// architectures, as well as the parity reference in tests.
func kWeightStereoPlanarGeneric(st *kWeightingStereoState, leftPtr, rightPtr *int32, n int) (energy float64, peak float64) {
	if n <= 0 {
		return 0, 0
	}
	left := unsafe.Slice(leftPtr, n)
	right := unsafe.Slice(rightPtr, n)

	b0s := st.b0s[0]
	b1s := st.b1s[0]
	b2s := st.b2s[0]
	na11 := st.na1_1[0]
	na21 := st.na2_1[0]
	na12 := st.na1_2[0]
	na22 := st.na2_2[0]

	x2L, x2R := st.x2[0], st.x2[1]
	x1L, x1R := st.x1[0], st.x1[1]
	y12L, y12R := st.y1_2[0], st.y1_2[1]
	y11L, y11R := st.y1_1[0], st.y1_1[1]
	y22L, y22R := st.y2_2[0], st.y2_2[1]
	y21L, y21R := st.y2_1[0], st.y2_1[1]

	var sumL, sumR float64
	var peakL, peakR float64

	i := 0
	for ; i+1 < n; i += 2 {
		// Sample 0
		fL0 := float64(left[i])
		fR0 := float64(right[i])
		if a := math.Abs(fL0); a > peakL {
			peakL = a
		}
		if a := math.Abs(fR0); a > peakR {
			peakR = a
		}
		t1L0 := b2s*x2L + b1s*x1L + b0s*fL0 + na21*y12L + na11*y11L
		t1R0 := b2s*x2R + b1s*x1R + b0s*fR0 + na21*y12R + na11*y11R
		t2L0 := (t1L0 + y12L) - 2.0*y11L + na22*y22L + na12*y21L
		t2R0 := (t1R0 + y12R) - 2.0*y11R + na22*y22R + na12*y21R
		sumL += t2L0 * t2L0
		sumR += t2R0 * t2R0

		// Sample 1
		fL1 := float64(left[i+1])
		fR1 := float64(right[i+1])
		if a := math.Abs(fL1); a > peakL {
			peakL = a
		}
		if a := math.Abs(fR1); a > peakR {
			peakR = a
		}
		t1L1 := b2s*x1L + b1s*fL0 + b0s*fL1 + na21*y11L + na11*t1L0
		t1R1 := b2s*x1R + b1s*fR0 + b0s*fR1 + na21*y11R + na11*t1R0
		t2L1 := (t1L1 + y11L) - 2.0*t1L0 + na22*y21L + na12*t2L0
		t2R1 := (t1R1 + y11R) - 2.0*t1R0 + na22*y21R + na12*t2R0
		sumL += t2L1 * t2L1
		sumR += t2R1 * t2R1

		x2L, x2R = fL0, fR0
		x1L, x1R = fL1, fR1
		y12L, y12R = t1L0, t1R0
		y11L, y11R = t1L1, t1R1
		y22L, y22R = t2L0, t2R0
		y21L, y21R = t2L1, t2R1
	}

	if i < n {
		fL0 := float64(left[i])
		fR0 := float64(right[i])
		if a := math.Abs(fL0); a > peakL {
			peakL = a
		}
		if a := math.Abs(fR0); a > peakR {
			peakR = a
		}
		t1L0 := b2s*x2L + b1s*x1L + b0s*fL0 + na21*y12L + na11*y11L
		t1R0 := b2s*x2R + b1s*x1R + b0s*fR0 + na21*y12R + na11*y11R
		t2L0 := (t1L0 + y12L) - 2.0*y11L + na22*y22L + na12*y21L
		t2R0 := (t1R0 + y12R) - 2.0*y11R + na22*y22R + na12*y21R
		sumL += t2L0 * t2L0
		sumR += t2R0 * t2R0

		x2L, x2R = x1L, x1R
		x1L, x1R = fL0, fR0
		y12L, y12R = y11L, y11R
		y11L, y11R = t1L0, t1R0
		y22L, y22R = y21L, y21R
		y21L, y21R = t2L0, t2R0
	}

	st.x2[0], st.x2[1] = x2L, x2R
	st.x1[0], st.x1[1] = x1L, x1R
	st.y1_2[0], st.y1_2[1] = y12L, y12R
	st.y1_1[0], st.y1_1[1] = y11L, y11R
	st.y2_2[0], st.y2_2[1] = y22L, y22R
	st.y2_1[0], st.y2_1[1] = y21L, y21R

	peak = peakL
	if peakR > peak {
		peak = peakR
	}
	return sumL + sumR, peak
}

// kWeightMonoPlanar processes n mono int32 samples through lane 0 of st using
// branchless 2x-unrolled Direct Form I K-weighting.
func kWeightMonoPlanar(st *kWeightingStereoState, ch0Ptr *int32, n int) (energy float64, peak float64) {
	if n <= 0 {
		return 0, 0
	}
	ch0 := unsafe.Slice(ch0Ptr, n)

	b0s := st.b0s[0]
	b1s := st.b1s[0]
	b2s := st.b2s[0]
	na11 := st.na1_1[0]
	na21 := st.na2_1[0]
	na12 := st.na1_2[0]
	na22 := st.na2_2[0]

	x2 := st.x2[0]
	x1 := st.x1[0]
	y12 := st.y1_2[0]
	y11 := st.y1_1[0]
	y22 := st.y2_2[0]
	y21 := st.y2_1[0]

	var sum float64

	i := 0
	for ; i+1 < n; i += 2 {
		f0 := float64(ch0[i])
		if a := math.Abs(f0); a > peak {
			peak = a
		}
		t10 := b2s*x2 + b1s*x1 + b0s*f0 + na21*y12 + na11*y11
		t20 := (t10 + y12) - 2.0*y11 + na22*y22 + na12*y21
		sum += t20 * t20

		f1 := float64(ch0[i+1])
		if a := math.Abs(f1); a > peak {
			peak = a
		}
		t11 := b2s*x1 + b1s*f0 + b0s*f1 + na21*y11 + na11*t10
		t21 := (t11 + y11) - 2.0*t10 + na22*y21 + na12*t20
		sum += t21 * t21

		x2 = f0
		x1 = f1
		y12 = t10
		y11 = t11
		y22 = t20
		y21 = t21
	}

	if i < n {
		f0 := float64(ch0[i])
		if a := math.Abs(f0); a > peak {
			peak = a
		}
		t10 := b2s*x2 + b1s*x1 + b0s*f0 + na21*y12 + na11*y11
		t20 := (t10 + y12) - 2.0*y11 + na22*y22 + na12*y21
		sum += t20 * t20

		x2 = x1
		x1 = f0
		y12 = y11
		y11 = t10
		y22 = y21
		y21 = t20
	}

	st.x2[0] = x2
	st.x1[0] = x1
	st.y1_2[0] = y12
	st.y1_1[0] = y11
	st.y2_2[0] = y22
	st.y2_1[0] = y21
	return sum, peak
}

// loudnessWarmupSamples returns the minimum K-weighting filter warmup length
// (80 ms) needed for the 38.14 Hz RLB high-pass transient to decay below -165 dB
// (at 4096-sample ALAC packet boundaries, actual warmup is 85.3-92.9 ms, < -177 dB).
func loudnessWarmupSamples(sampleRate int) int {
	return max((sampleRate*80)/1000, 1)
}

// loudnessWarmupPackets returns the number of standard blockSize-sample packets
// required to cover loudnessWarmupSamples(sampleRate).
func loudnessWarmupPackets(sampleRate, blockSize int) int {
	if blockSize <= 0 {
		blockSize = flacEncoderBlockSize
	}
	need := loudnessWarmupSamples(sampleRate)
	return max((need+blockSize-1)/blockSize, 1)
}

// loudnessSliceMeter accumulates K-weighted energy, sample peak, and aligned
// 100 ms sub-block energies for one parallel worker slice of a stream.
//
// Each slice begins at expectedStartFrames frames into a 100 ms sub-block
// (0 <= expectedStartFrames < stepSamples). Samples before the first 100 ms
// boundary accumulate in prefixEnergy/prefixFrames; complete 100 ms spans
// append to fullSubEnergies; trailing frames (< stepSamples) remain in
// suffixEnergy/suffixFrames.
type loudnessSliceMeter struct {
	channels            int
	stepSamples         int
	expectedStartFrames int
	kw                  kWeightingStereoState

	prefixNeed      int
	prefixEnergy    float64
	prefixFrames    int
	prefixDone      bool
	fullSubEnergies []float64
	suffixEnergy    float64
	suffixFrames    int

	peakAbs      float64
	totalEnergy  float64
	totalSamples uint64
	warmed       int
	valid        bool
}

func (s *loudnessSliceMeter) resetWave() {
	s.fullSubEnergies = s.fullSubEnergies[:0]
	s.valid = false
}

// prepare configures s for a new parallel worker slice while reusing
// fullSubEnergies capacity. Worker 0 passes copyState=true to inherit the
// meter's live filter state verbatim; workers 1..N pass copyState=false and
// run WarmupPlanar on preceding overlap packets before feeding slice packets.
func (s *loudnessSliceMeter) prepare(m *loudnessMeter, expectedStartFrames int, copyState bool) {
	s.channels = m.channels
	s.stepSamples = m.stepSamples
	s.expectedStartFrames = expectedStartFrames
	s.kw = m.kw
	if !copyState {
		s.kw.resetDelay()
	}
	s.prefixNeed = m.stepSamples - expectedStartFrames
	s.prefixEnergy = 0
	s.prefixFrames = 0
	s.prefixDone = false
	s.fullSubEnergies = s.fullSubEnergies[:0]
	s.suffixEnergy = 0
	s.suffixFrames = 0
	s.peakAbs = 0
	s.totalEnergy = 0
	s.totalSamples = 0
	s.warmed = 0
	s.valid = true
}

// WarmupPlanar advances the slice's K-weighting filter delay lines without
// contributing to energy, peak, or sample counts.
func (s *loudnessSliceMeter) WarmupPlanar(chans [][]int32, n int) {
	if n <= 0 || len(chans) < s.channels {
		return
	}
	if s.channels == 2 {
		left, right := chans[0][:n], chans[1][:n]
		_, _ = kWeightStereoPlanar(&s.kw, &left[0], &right[0], n)
	} else {
		ch0 := chans[0][:n]
		_, _ = kWeightMonoPlanar(&s.kw, &ch0[0], n)
	}
	s.kw.flushSubnormals()
	s.warmed += n
}

// WritePlanar ingests planar int32 PCM frames for this worker's owned slice.
func (s *loudnessSliceMeter) WritePlanar(chans [][]int32, n int) {
	if n <= 0 || len(chans) < s.channels {
		return
	}
	step := s.stepSamples
	peak := s.peakAbs
	totalE := s.totalEnergy

	if s.channels == 2 {
		left, right := chans[0][:n], chans[1][:n]
		off := 0
		if !s.prefixDone {
			chunk := min(n, s.prefixNeed-s.prefixFrames)
			e, p := kWeightStereoPlanar(&s.kw, &left[off], &right[off], chunk)
			if p > peak {
				peak = p
			}
			s.prefixEnergy += e
			totalE += e
			s.prefixFrames += chunk
			off += chunk
			if s.prefixFrames == s.prefixNeed {
				s.prefixDone = true
				s.kw.flushSubnormals()
			}
		}
		for off < n {
			chunk := min(n-off, step-s.suffixFrames)
			e, p := kWeightStereoPlanar(&s.kw, &left[off], &right[off], chunk)
			if p > peak {
				peak = p
			}
			s.suffixEnergy += e
			totalE += e
			s.suffixFrames += chunk
			off += chunk
			if s.suffixFrames == step {
				s.fullSubEnergies = append(s.fullSubEnergies, s.suffixEnergy)
				s.suffixEnergy = 0
				s.suffixFrames = 0
				s.kw.flushSubnormals()
			}
		}
	} else {
		ch0 := chans[0][:n]
		off := 0
		if !s.prefixDone {
			chunk := min(n, s.prefixNeed-s.prefixFrames)
			e, p := kWeightMonoPlanar(&s.kw, &ch0[off], chunk)
			if p > peak {
				peak = p
			}
			s.prefixEnergy += e
			totalE += e
			s.prefixFrames += chunk
			off += chunk
			if s.prefixFrames == s.prefixNeed {
				s.prefixDone = true
				s.kw.flushSubnormals()
			}
		}
		for off < n {
			chunk := min(n-off, step-s.suffixFrames)
			e, p := kWeightMonoPlanar(&s.kw, &ch0[off], chunk)
			if p > peak {
				peak = p
			}
			s.suffixEnergy += e
			totalE += e
			s.suffixFrames += chunk
			off += chunk
			if s.suffixFrames == step {
				s.fullSubEnergies = append(s.fullSubEnergies, s.suffixEnergy)
				s.suffixEnergy = 0
				s.suffixFrames = 0
				s.kw.flushSubnormals()
			}
		}
	}

	s.peakAbs = peak
	s.totalEnergy = totalE
	s.totalSamples += uint64(n)
}

// canMergeSlice checks whether an ordered sequence of worker slices aligns
// exactly with m's current 100 ms sub-block phase and met the minimum filter
// warmup duration for all workers after index 0.
func (m *loudnessMeter) canMergeSlices(count int, sliceAt func(i int) *loudnessSliceMeter) bool {
	expectedFrames := m.curSubFrames
	minWarmup := loudnessWarmupSamples(m.sampleRate)
	step := uint64(m.stepSamples)
	for i := range count {
		s := sliceAt(i)
		if s == nil || !s.valid || s.expectedStartFrames != expectedFrames {
			return false
		}
		if i > 0 && s.warmed < minWarmup {
			return false
		}
		expectedFrames = int((uint64(expectedFrames) + s.totalSamples) % step)
	}
	return true
}

// mergeSlice folds a verified chronologically contiguous worker slice into m.
func (m *loudnessMeter) mergeSlice(s *loudnessSliceMeter, adoptFilterState bool) {
	if s.totalSamples == 0 {
		if adoptFilterState {
			m.kw = s.kw
		}
		return
	}
	step := m.stepSamples
	if s.prefixFrames > 0 {
		m.curSubEnergy += s.prefixEnergy
		m.curSubFrames += s.prefixFrames
		if m.curSubFrames == step {
			m.commitSubBlock()
		}
	}
	for _, subE := range s.fullSubEnergies {
		m.curSubEnergy = subE
		m.curSubFrames = step
		m.commitSubBlock()
	}
	if s.suffixFrames > 0 {
		m.curSubEnergy = s.suffixEnergy
		m.curSubFrames = s.suffixFrames
	}
	if s.peakAbs > m.peakAbs {
		m.peakAbs = s.peakAbs
	}
	m.totalEnergy += s.totalEnergy
	m.totalSamples += s.totalSamples
	if adoptFilterState {
		m.kw = s.kw
	}
}
