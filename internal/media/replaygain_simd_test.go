package media

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"unsafe"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

// scalarDFIITBiquad is the pre-SIMD Direct Form II Transposed reference filter
// kept in tests to verify numerical equivalence of the SIMD Direct Form I
// kernels against the original scalar implementation.
type scalarDFIITBiquad struct {
	b0, b1, b2 float64
	a1, a2     float64
	z1, z2     float64
}

func (f *scalarDFIITBiquad) process(x float64) float64 {
	y := f.b0*x + f.z1
	f.z1 = f.b1*x - f.a1*y + f.z2
	f.z2 = f.b2*x - f.a2*y
	return y
}

// measureLoudnessScalarRef mirrors the pre-optimization scalar loudnessMeter
// implementation bit-for-bit as an independent golden reference.
func measureLoudnessScalarRef(sampleRate, channels, bitDepth int, chans [][]int32, n int) (trackLoudness, bool) {
	if n <= 0 {
		return trackLoudness{}, false
	}
	step := max(sampleRate/10, 1)
	inv := 1.0 / float64(uint64(1)<<(bitDepth-1))
	c1, c2 := kWeightingFilters(sampleRate)
	mk := func(c biquadCoeffs) scalarDFIITBiquad {
		return scalarDFIITBiquad{b0: c.b0, b1: c.b1, b2: c.b2, a1: c.a1, a2: c.a2}
	}
	s1 := [2]scalarDFIITBiquad{mk(c1), mk(c1)}
	s2 := [2]scalarDFIITBiquad{mk(c2), mk(c2)}

	var (
		subEnergy [4]float64
		subPos    int
		subCount  int
		curE      float64
		curN      int
		totalE    float64
		peakAbs   float64
		hist      loudnessHistogram
	)
	commit := func() {
		subEnergy[subPos] = curE
		subPos = (subPos + 1) & 3
		subCount++
		if subCount >= 4 {
			blockE := subEnergy[0] + subEnergy[1] + subEnergy[2] + subEnergy[3]
			hist.addBlock(blockE / float64(step*4))
		}
		curE = 0
		curN = 0
	}

	if channels == 2 {
		left, right := chans[0][:n], chans[1][:n]
		for i := range n {
			fl, fr := float64(left[i]), float64(right[i])
			if a := math.Abs(fl); a > peakAbs {
				peakAbs = a
			}
			if a := math.Abs(fr); a > peakAbs {
				peakAbs = a
			}
			yl := s2[0].process(s1[0].process(fl * inv))
			yr := s2[1].process(s1[1].process(fr * inv))
			e := yl*yl + yr*yr
			curE += e
			totalE += e
			curN++
			if curN == step {
				commit()
			}
		}
	} else {
		ch0 := chans[0][:n]
		for i := range n {
			fv := float64(ch0[i])
			if a := math.Abs(fv); a > peakAbs {
				peakAbs = a
			}
			y := s2[0].process(s1[0].process(fv * inv))
			e := y * y
			curE += e
			totalE += e
			curN++
			if curN == step {
				commit()
			}
		}
	}

	hist.fallbackEnergy = totalE
	hist.fallbackSamples = uint64(n)
	lufs, ok := hist.integratedLUFS()
	if !ok {
		return trackLoudness{}, false
	}
	return trackLoudness{
		LUFS:        lufs,
		Peak:        peakAbs * inv,
		DurationSec: float64(n) / float64(sampleRate),
		Hist:        &hist,
	}, true
}

func synthComplexTestPlanar(sampleRate, channels, bitDepth, frames int) [][]int32 {
	maxPos := float64((int64(1) << (bitDepth - 1)) - 1)
	out := make([][]int32, channels)
	for c := range channels {
		out[c] = make([]int32, frames)
	}
	var rng uint64 = 0x9e3779b97f4a7c15
	fs := float64(sampleRate)
	for i := range frames {
		t := float64(i) / fs
		rng ^= rng << 13
		rng ^= rng >> 7
		rng ^= rng << 17
		noise := (float64(int64(rng>>40)-(1<<23)) / float64(1<<23)) * 0.08
		// Include 35 Hz (near RLB corner), 1 kHz, 4.5 kHz (shelf), and dynamic modulation.
		env := 0.35 + 0.45*math.Abs(math.Sin(2*math.Pi*0.7*t))
		l := env*(0.45*math.Sin(2*math.Pi*1000*t)+0.25*math.Sin(2*math.Pi*35*t)+0.15*math.Cos(2*math.Pi*4500*t)) + noise
		out[0][i] = int32(math.Round(math.Max(-1, math.Min(1, l)) * maxPos))
		if channels == 2 {
			r := env*(0.38*math.Cos(2*math.Pi*733*t)+0.30*math.Sin(2*math.Pi*48*t)-0.18*math.Sin(2*math.Pi*6200*t)) - 0.7*noise
			out[1][i] = int32(math.Round(math.Max(-1, math.Min(1, r)) * maxPos))
		}
	}
	return out
}

// TestKWeightingStereoStateLayout guards the struct offsets hardcoded in
// replaygain_simd_amd64.s and replaygain_simd_arm64.s.
func TestKWeightingStereoStateLayout(t *testing.T) {
	t.Parallel()
	var st kWeightingStereoState
	checks := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"b0s", unsafe.Offsetof(st.b0s), 0},
		{"b1s", unsafe.Offsetof(st.b1s), 16},
		{"b2s", unsafe.Offsetof(st.b2s), 32},
		{"na1_1", unsafe.Offsetof(st.na1_1), 48},
		{"na2_1", unsafe.Offsetof(st.na2_1), 64},
		{"na1_2", unsafe.Offsetof(st.na1_2), 80},
		{"na2_2", unsafe.Offsetof(st.na2_2), 96},
		{"neg2", unsafe.Offsetof(st.neg2), 112},
		{"absM", unsafe.Offsetof(st.absM), 128},
		{"x1", unsafe.Offsetof(st.x1), 144},
		{"x2", unsafe.Offsetof(st.x2), 160},
		{"y1_1", unsafe.Offsetof(st.y1_1), 176},
		{"y1_2", unsafe.Offsetof(st.y1_2), 192},
		{"y2_1", unsafe.Offsetof(st.y2_1), 208},
		{"y2_2", unsafe.Offsetof(st.y2_2), 224},
		{"size", unsafe.Sizeof(st), 240},
	}
	for _, c := range checks {
		if c.got != c.want {
			t.Errorf("kWeightingStereoState.%s offset/size = %d, want %d", c.name, c.got, c.want)
		}
	}
}

func TestLoudnessMeterSIMDMatchesScalarReference(t *testing.T) {
	t.Parallel()

	rates := []int{44100, 48000, 96000, 192000}
	depths := []int{16, 24}
	channelsList := []int{1, 2}
	// Fragment sizes explicitly cover odd/prime/block-edge and multi-100ms crossings.
	fragPattern := []int{1, 3, 7, 13, 4095, 4096, 4097, 511, 17, 2, 5, 9601}

	for _, sr := range rates {
		for _, bd := range depths {
			for _, ch := range channelsList {
				name := fmt.Sprintf("%dHz-%db-%dch", sr, bd, ch)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					// 1.2s of complex asymmetric audio crosses >= 12 100 ms sub-blocks.
					frames := sr + sr/5 + 137
					chans := synthComplexTestPlanar(sr, ch, bd, frames)
					ref, refOK := measureLoudnessScalarRef(sr, ch, bd, chans, frames)
					if !refOK {
						t.Fatalf("scalar ref returned ok=false")
					}

					// 1. Single-shot WritePlanar
					mWhole, err := newLoudnessMeter(sr, ch, bd)
					if err != nil {
						t.Fatal(err)
					}
					mWhole.WritePlanar(chans, frames)
					gotWhole, ok := mWhole.Result()
					if !ok {
						t.Fatal("whole WritePlanar returned ok=false")
					}

					// 2. Fragmented WritePlanar with odd/prime/4095/4096/4097 chunks
					mFrag, err := newLoudnessMeter(sr, ch, bd)
					if err != nil {
						t.Fatal(err)
					}
					off := 0
					for stepIdx := 0; off < frames; stepIdx++ {
						sz := min(fragPattern[stepIdx%len(fragPattern)], frames-off)
						sub := make([][]int32, ch)
						for c := range ch {
							sub[c] = chans[c][off : off+sz]
						}
						mFrag.WritePlanar(sub, sz)
						off += sz
					}
					gotFrag, ok := mFrag.Result()
					if !ok {
						t.Fatal("fragmented WritePlanar returned ok=false")
					}

					// 3. WriteInterleavedLE with fragmented byte chunks
					bps := bd / 8
					raw := make([]byte, frames*ch*bps)
					order := []int{0}
					if ch == 2 {
						order = []int{0, 1}
					}
					packInterleavedLE(raw, chans, order, frames, bps)
					mInter, err := newLoudnessMeter(sr, ch, bd)
					if err != nil {
						t.Fatal(err)
					}
					frameBytes := ch * bps
					off = 0
					for stepIdx := 0; off < frames; stepIdx++ {
						sz := min(fragPattern[stepIdx%len(fragPattern)], frames-off)
						mInter.WriteInterleavedLE(raw[off*frameBytes : (off+sz)*frameBytes])
						off += sz
					}
					gotInter, ok := mInter.Result()
					if !ok {
						t.Fatal("fragmented WriteInterleavedLE returned ok=false")
					}

					for label, got := range map[string]trackLoudness{
						"whole_planar":       gotWhole,
						"fragmented_planar":  gotFrag,
						"fragmented_interle": gotInter,
					} {
						if got.Peak != ref.Peak {
							t.Fatalf("%s Peak = %.12f, want exact %.12f", label, got.Peak, ref.Peak)
						}
						if got.DurationSec != ref.DurationSec {
							t.Fatalf("%s DurationSec = %v, want %v", label, got.DurationSec, ref.DurationSec)
						}
						delta := math.Abs(got.LUFS - ref.LUFS)
						if delta > 1e-6 {
							t.Fatalf("%s LUFS = %.12f, ref = %.12f, delta = %.3e (> 1e-6 LU)", label, got.LUFS, ref.LUFS, delta)
						}
					}
				})
			}
		}
	}
}

func TestLoudnessMeterExtremesSilenceAndFullScale(t *testing.T) {
	t.Parallel()

	for _, bd := range []int{16, 24} {
		minSample := -int32(1 << (bd - 1))
		maxSample := int32((1 << (bd - 1)) - 1)

		// 1. Digital silence (including >3s to trigger subnormal flush path cleanly).
		t.Run(fmt.Sprintf("silence-%db", bd), func(t *testing.T) {
			t.Parallel()
			const frames = 48000 * 4
			chans := [][]int32{make([]int32, frames), make([]int32, frames)}
			m, err := newLoudnessMeter(48000, 2, bd)
			if err != nil {
				t.Fatal(err)
			}
			m.WritePlanar(chans, frames)
			if res, ok := m.Result(); ok {
				t.Fatalf("digital silence returned ok=true: %+v", res)
			}
		})

		// 2. Full-scale alternating +max / -min (exercises asymmetric negative full-scale peak = 1.0).
		t.Run(fmt.Sprintf("fullscale-%db", bd), func(t *testing.T) {
			t.Parallel()
			const frames = 48000
			left := make([]int32, frames)
			right := make([]int32, frames)
			for i := range frames {
				if (i/24)%2 == 0 {
					left[i] = maxSample
					right[i] = minSample
				} else {
					left[i] = minSample
					right[i] = maxSample
				}
			}
			chans := [][]int32{left, right}
			ref, ok := measureLoudnessScalarRef(48000, 2, bd, chans, frames)
			if !ok {
				t.Fatal("ref fullscale ok=false")
			}
			m, err := newLoudnessMeter(48000, 2, bd)
			if err != nil {
				t.Fatal(err)
			}
			m.WritePlanar(chans, frames)
			got, ok := m.Result()
			if !ok {
				t.Fatal("simd fullscale ok=false")
			}
			if got.Peak != 1.0 || got.Peak != ref.Peak {
				t.Fatalf("fullscale Peak = %.12f (ref %.12f), want 1.0", got.Peak, ref.Peak)
			}
			if delta := math.Abs(got.LUFS - ref.LUFS); delta > 1e-6 {
				t.Fatalf("fullscale LUFS = %.12f, ref = %.12f (delta %.3e)", got.LUFS, ref.LUFS, delta)
			}
		})

		// 3. Loud burst followed by 4 seconds of digital silence (tests subnormal flush stability).
		t.Run(fmt.Sprintf("burst_then_silence-%db", bd), func(t *testing.T) {
			t.Parallel()
			burst := synthComplexTestPlanar(48000, 2, bd, 48000)
			const silenceN = 48000 * 4
			left := append(append([]int32(nil), burst[0]...), make([]int32, silenceN)...)
			right := append(append([]int32(nil), burst[1]...), make([]int32, silenceN)...)
			chans := [][]int32{left, right}
			ref, ok := measureLoudnessScalarRef(48000, 2, bd, chans, len(left))
			if !ok {
				t.Fatal("ref burst_then_silence ok=false")
			}
			m, err := newLoudnessMeter(48000, 2, bd)
			if err != nil {
				t.Fatal(err)
			}
			m.WritePlanar(chans, len(left))
			got, ok := m.Result()
			if !ok {
				t.Fatal("simd burst_then_silence ok=false")
			}
			if got.Peak != ref.Peak {
				t.Fatalf("Peak = %.12f, want %.12f", got.Peak, ref.Peak)
			}
			if delta := math.Abs(got.LUFS - ref.LUFS); delta > 1e-6 {
				t.Fatalf("LUFS = %.12f, ref = %.12f (delta %.3e)", got.LUFS, ref.LUFS, delta)
			}
		})
	}
}

func TestKWeightStereoKernelMatchesGenericAcrossFragmentLengths(t *testing.T) {
	t.Parallel()
	lengths := []int{0, 1, 2, 3, 4, 7, 13, 255, 256, 257, 4095, 4096, 4097}
	for _, sr := range []int{44100, 48000, 96000, 192000} {
		inv := 1.0 / float64(uint64(1)<<23)
		chans := synthComplexTestPlanar(sr, 2, 24, 5000)
		for _, n := range lengths {
			stSIMD := newKWeightingStereoState(sr, inv)
			stGen := newKWeightingStereoState(sr, inv)
			var lPtr, rPtr *int32
			if n > 0 {
				lPtr, rPtr = &chans[0][0], &chans[1][0]
			}
			eSIMD, pSIMD := kWeightStereoPlanar(&stSIMD, lPtr, rPtr, n)
			eGen, pGen := kWeightStereoPlanarGeneric(&stGen, lPtr, rPtr, n)
			if pSIMD != pGen {
				t.Fatalf("sr=%d n=%d peak SIMD=%v != generic=%v", sr, n, pSIMD, pGen)
			}
			scale := math.Max(1.0, math.Abs(eGen))
			if diff := math.Abs(eSIMD - eGen); diff > 1e-11*scale {
				t.Fatalf("sr=%d n=%d energy SIMD=%.15e != generic=%.15e (diff=%.3e)", sr, n, eSIMD, eGen, diff)
			}
		}
	}
}

func assertTrackLoudnessClose(t *testing.T, label string, got, want trackLoudness, maxLUFSDelta float64) {
	t.Helper()
	if got.Peak != want.Peak {
		t.Fatalf("%s Peak = %.12f, want exact %.12f", label, got.Peak, want.Peak)
	}
	if got.DurationSec != want.DurationSec {
		t.Fatalf("%s DurationSec = %v, want %v", label, got.DurationSec, want.DurationSec)
	}
	if delta := math.Abs(got.LUFS - want.LUFS); delta > maxLUFSDelta {
		t.Fatalf("%s LUFS = %.9f, want %.9f (delta %.3e > %.3e)", label, got.LUFS, want.LUFS, delta, maxLUFSDelta)
	}
	if got.toTrackTags() != want.toTrackTags() {
		t.Fatalf("%s formatted tags = %+v, want %+v", label, got.toTrackTags(), want.toTrackTags())
	}
	if (got.Hist == nil) != (want.Hist == nil) {
		t.Fatalf("%s Hist presence mismatch: got=%v want=%v", label, got.Hist != nil, want.Hist != nil)
	}
	if got.Hist != nil {
		gotLUFS, gotOK := got.Hist.integratedLUFS()
		wantLUFS, wantOK := want.Hist.integratedLUFS()
		if gotOK != wantOK || math.Abs(gotLUFS-wantLUFS) > maxLUFSDelta {
			t.Fatalf("%s Hist integrated LUFS = (%.9f,%v), want (%.9f,%v)", label, gotLUFS, gotOK, wantLUFS, wantOK)
		}
	}
}

// buildDynamicALACEscapePackets constructs uncompressed stereo ALAC packets
// with arbitrary per-packet sample counts containing loud bass/mid/high
// content, an interior digital silence segment, and abrupt dynamic jumps
// across worker and wave boundaries.
func buildDynamicALACEscapePackets(sampleRate, bitDepth int, pktLens []int) [][]byte {
	total := 0
	for _, n := range pktLens {
		total += n
	}
	maxPos := float64((int64(1) << (bitDepth - 1)) - 1)
	mask := uint32((uint64(1) << uint(bitDepth)) - 1)
	fs := float64(sampleRate)
	pkts := make([][]byte, len(pktLens))

	globalIdx := 0
	for p, sampleCount := range pktLens {
		hasSize := sampleCount != flacEncoderBlockSize
		headerBits := 23
		if hasSize {
			headerBits += 32
		}
		totalBits := headerBits + sampleCount*2*bitDepth + 3
		pkt := make([]byte, (totalBits+7)/8)
		writeBits := func(bitPos int, val uint32, n int) {
			for i := range n {
				if (val>>uint(n-1-i))&1 != 0 {
					pos := bitPos + i
					pkt[pos>>3] |= 1 << uint(7-(pos&7))
				}
			}
		}
		hdr := uint32(1<<20) | 1
		if hasSize {
			hdr |= 1 << 3
		}
		writeBits(0, hdr, 23)
		pos := 23
		if hasSize {
			writeBits(pos, uint32(sampleCount), 32)
			pos += 32
		}

		for i := range sampleCount {
			idx := globalIdx + i
			frac := float64(idx) / float64(max(total, 1))
			t := float64(idx) / fs
			var amp float64
			switch {
			case frac < 0.28:
				amp = 0.85 // loud opening with strong 38 Hz component
			case frac < 0.44:
				amp = 0.0 // interior digital silence across worker/wave boundary
			case frac < 0.68:
				amp = 0.06 // abrupt jump to quiet passage (-24 dB)
			default:
				amp = 0.92 // abrupt jump to loud finale
			}
			var lv, rv int32
			if amp > 0 {
				l := amp * (0.45*math.Sin(2*math.Pi*1000*t) + 0.35*math.Sin(2*math.Pi*38*t) + 0.20*math.Cos(2*math.Pi*4200*t))
				r := amp * (0.40*math.Cos(2*math.Pi*640*t) + 0.35*math.Sin(2*math.Pi*44*t) - 0.25*math.Sin(2*math.Pi*5500*t))
				lv = int32(math.Round(math.Max(-1, math.Min(1, l)) * maxPos))
				rv = int32(math.Round(math.Max(-1, math.Min(1, r)) * maxPos))
			}
			writeBits(pos, uint32(lv)&mask, bitDepth)
			pos += bitDepth
			writeBits(pos, uint32(rv)&mask, bitDepth)
			pos += bitDepth
		}
		writeBits(pos, 0b111, 3)
		pkts[p] = pkt
		globalIdx += sampleCount
	}
	return pkts
}

func TestOverlapWarmupParallelFLACMatchesSequential(t *testing.T) {
	t.Parallel()

	cases := []struct {
		sr       int
		bitDepth int
		pkts     int
	}{
		{44100, 16, 49},
		{48000, 24, 53},
		{96000, 24, 61},
		{192000, 24, 73},
	}

	for _, tc := range cases {
		t.Run(fmt.Sprintf("%dHz-%db", tc.sr, tc.bitDepth), func(t *testing.T) {
			t.Parallel()
			lens := make([]int, tc.pkts)
			for i := range lens {
				lens[i] = flacEncoderBlockSize
			}
			lens[len(lens)-1] = 1357 // trailing short packet
			pkts := buildDynamicALACEscapePackets(tc.sr, tc.bitDepth, lens)

			params := ammp4.ALACParams{
				MaxSamplesPerFrame: flacEncoderBlockSize,
				SampleSize:         uint8(tc.bitDepth),
				RiceHistoryMult:    40,
				RiceInitialHistory: 10,
				RiceLimit:          14,
				Channels:           2,
				SampleRate:         uint32(tc.sr),
			}

			// Split into 2 waves whose boundary is NOT a multiple of 100 ms.
			waveSplit := tc.pkts/2 + 3
			runFLAC := func(workers int) ([]byte, trackLoudness) {
				t.Helper()
				dst := filepath.Join(t.TempDir(), fmt.Sprintf("w%d.flac", workers))
				w, err := newFLACStreamWriter(flacStreamConfig{
					dstPath:           dst,
					alacParams:        params,
					sampleRate:        tc.sr,
					compressionLevel:  5,
					estSeconds:        10,
					measureReplayGain: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer w.Abort()
				w.constrained = false
				// Force active=1 so concurrent tests cannot throttle workers down to 1.
				if err := w.writeWave(context.Background(), pkts[:waveSplit], 0, func() int32 { return 1 }, workers); err != nil {
					t.Fatalf("wave 1 (workers=%d): %v", workers, err)
				}
				if err := w.writeWave(context.Background(), pkts[waveSplit:], waveSplit, func() int32 { return 1 }, workers); err != nil {
					t.Fatalf("wave 2 (workers=%d): %v", workers, err)
				}
				res, err := w.Finalize()
				if err != nil || res.Loudness == nil {
					t.Fatalf("Finalize (workers=%d): res=%+v err=%v", workers, res, err)
				}
				raw, err := os.ReadFile(dst)
				if err != nil {
					t.Fatal(err)
				}
				return raw, *res.Loudness
			}

			seqBytes, seqLoud := runFLAC(1)
			for _, workers := range []int{2, 4, 8} {
				parBytes, parLoud := runFLAC(workers)
				if !bytes.Equal(parBytes, seqBytes) {
					t.Fatalf("workers=%d FLAC output bytes differ from sequential", workers)
				}
				assertTrackLoudnessClose(t, fmt.Sprintf("flac workers=%d", workers), parLoud, seqLoud, 0.002)

				// Album gain consistency when merged with a second quiet reference track.
				seqAlbG, seqAlbP, seqOK := computeAlbumReplayGain([]trackLoudness{seqLoud, {LUFS: -24.0, Peak: 0.25, DurationSec: 2.0, Hist: seqLoud.Hist}})
				parAlbG, parAlbP, parOK := computeAlbumReplayGain([]trackLoudness{parLoud, {LUFS: -24.0, Peak: 0.25, DurationSec: 2.0, Hist: parLoud.Hist}})
				if !seqOK || !parOK || formatReplayGainDB(parAlbG) != formatReplayGainDB(seqAlbG) || formatReplayGainPeak(parAlbP) != formatReplayGainPeak(seqAlbP) {
					t.Fatalf("workers=%d album ReplayGain diverged: got=(%.6f,%.6f) want=(%.6f,%.6f)", workers, parAlbG, parAlbP, seqAlbG, seqAlbP)
				}
			}
		})
	}
}

func TestOverlapWarmupParallelALACLoudnessAnalyzerMatchesSequential(t *testing.T) {
	t.Parallel()

	for _, sr := range []int{44100, 48000, 96000, 192000} {
		t.Run(fmt.Sprintf("%dHz-24b", sr), func(t *testing.T) {
			t.Parallel()
			lens := make([]int, 67)
			for i := range lens {
				lens[i] = flacEncoderBlockSize
			}
			lens[len(lens)-1] = 1777
			pkts := buildDynamicALACEscapePackets(sr, 24, lens)
			params := ammp4.ALACParams{
				MaxSamplesPerFrame: flacEncoderBlockSize,
				SampleSize:         24,
				RiceHistoryMult:    40,
				RiceInitialHistory: 10,
				RiceLimit:          14,
				Channels:           2,
				SampleRate:         uint32(sr),
			}

			run := func(workers int) trackLoudness {
				t.Helper()
				a, err := newALACLoudnessAnalyzer(params, sr, workers)
				if err != nil {
					t.Fatal(err)
				}
				// Feed in two non-100ms-aligned batches.
				if err := a.WritePackets(context.Background(), pkts[:37]); err != nil {
					t.Fatal(err)
				}
				if err := a.WritePackets(context.Background(), pkts[37:]); err != nil {
					t.Fatal(err)
				}
				res, ok := a.Result()
				if !ok {
					t.Fatalf("workers=%d Result ok=false", workers)
				}
				return res
			}

			seqRes := run(1)
			for _, workers := range []int{2, 4, 8} {
				got := run(workers)
				assertTrackLoudnessClose(t, fmt.Sprintf("alacAnalyzer workers=%d", workers), got, seqRes, 0.002)
			}
		})
	}
}

func TestOverlapWarmupParallelIrregularMidStreamPackets(t *testing.T) {
	t.Parallel()

	// Exercise both (a) early+mid irregular packets (md5Fed == 0) and
	// (b) late-worker-only irregular packets (md5Fed > 0 regular prefix emit
	// followed by sequential re-encode of the irregular suffix).
	patterns := []struct {
		name      string
		overrides map[int]int
	}{
		{"early_and_mid", map[int]int{3: 2048, 15: 1111, 27: 777, 39: 999}},
		{"late_only_prefix_md5", map[int]int{25: 1111, 39: 999}},
	}

	const sr = 48000
	params := ammp4.ALACParams{
		MaxSamplesPerFrame: flacEncoderBlockSize,
		SampleSize:         24,
		RiceHistoryMult:    40,
		RiceInitialHistory: 10,
		RiceLimit:          14,
		Channels:           2,
		SampleRate:         sr,
	}

	for _, pat := range patterns {
		t.Run(pat.name, func(t *testing.T) {
			t.Parallel()
			lens := make([]int, 40)
			for i := range lens {
				lens[i] = flacEncoderBlockSize
			}
			for idx, n := range pat.overrides {
				lens[idx] = n
			}
			pkts := buildDynamicALACEscapePackets(sr, 24, lens)

			runFLAC := func(workers int) ([]byte, trackLoudness) {
				t.Helper()
				dst := filepath.Join(t.TempDir(), fmt.Sprintf("irr-%d.flac", workers))
				w, err := newFLACStreamWriter(flacStreamConfig{
					dstPath:           dst,
					alacParams:        params,
					sampleRate:        sr,
					compressionLevel:  5,
					estSeconds:        6,
					measureReplayGain: true,
				})
				if err != nil {
					t.Fatal(err)
				}
				defer w.Abort()
				w.constrained = false
				if err := w.writeWave(context.Background(), pkts, 0, func() int32 { return 1 }, workers); err != nil {
					t.Fatalf("irregular writeWave(workers=%d): %v", workers, err)
				}
				res, err := w.Finalize()
				if err != nil || res.Loudness == nil {
					t.Fatalf("Finalize(workers=%d): %+v %v", workers, res, err)
				}
				raw, err := os.ReadFile(dst)
				if err != nil {
					t.Fatal(err)
				}
				return raw, *res.Loudness
			}

			seqFLAC, seqFLACLoud := runFLAC(1)
			for _, workers := range []int{2, 4, 8} {
				parFLAC, parFLACLoud := runFLAC(workers)
				if !bytes.Equal(parFLAC, seqFLAC) {
					t.Fatalf("irregular FLAC output (workers=%d) differs from sequential", workers)
				}
				assertTrackLoudnessClose(t, fmt.Sprintf("irregular flac workers=%d", workers), parFLACLoud, seqFLACLoud, 1e-6)
			}

			runALAC := func(workers int) trackLoudness {
				t.Helper()
				a, err := newALACLoudnessAnalyzer(params, sr, workers)
				if err != nil {
					t.Fatal(err)
				}
				if err := a.WritePackets(context.Background(), pkts); err != nil {
					t.Fatal(err)
				}
				res, ok := a.Result()
				if !ok {
					t.Fatalf("irregular alacAnalyzer(workers=%d) ok=false", workers)
				}
				return res
			}
			seqALAC := runALAC(1)
			for _, workers := range []int{2, 4, 8} {
				assertTrackLoudnessClose(t, fmt.Sprintf("irregular alacAnalyzer workers=%d", workers), runALAC(workers), seqALAC, 1e-6)
			}
		})
	}
}
