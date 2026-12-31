//go:build amd64 && !purego

package media

import (
	"math"
	"testing"
)

// TestKWeightStereoAMD64SSE2AndAVX2FMAMatchGeneric explicitly exercises both
// the SSE2 baseline kernel and (when supported) the AVX2/FMA kernel against
// the pure-Go generic kernel, including unaligned (8-byte) struct addresses.
func TestKWeightStereoAMD64SSE2AndAVX2FMAMatchGeneric(t *testing.T) {
	t.Parallel()
	type paddedState struct {
		pad uint64 // force 8-byte (non-16-byte) alignment for st
		st  kWeightingStereoState
	}
	lengths := []int{0, 1, 2, 3, 7, 13, 4095, 4096, 4097}
	for _, sr := range []int{44100, 48000, 96000, 192000} {
		inv := 1.0 / float64(uint64(1)<<23)
		chans := synthComplexTestPlanar(sr, 2, 24, 5000)
		for _, n := range lengths {
			var lPtr, rPtr *int32
			if n > 0 {
				lPtr, rPtr = &chans[0][0], &chans[1][0]
			}
			stGen := newKWeightingStereoState(sr, inv)
			eGen, pGen := kWeightStereoPlanarGeneric(&stGen, lPtr, rPtr, n)

			// Exercise SSE2 with explicit 8-byte-aligned pointer.
			var sse2Holder paddedState
			sse2Holder.st = newKWeightingStereoState(sr, inv)
			eSSE2, pSSE2 := kWeightStereoPlanarSSE2(&sse2Holder.st, lPtr, rPtr, n)
			if pSSE2 != pGen {
				t.Fatalf("SSE2 sr=%d n=%d peak=%v want %v", sr, n, pSSE2, pGen)
			}
			scale := math.Max(1.0, math.Abs(eGen))
			if diff := math.Abs(eSSE2 - eGen); diff > 1e-12*scale {
				t.Fatalf("SSE2 sr=%d n=%d energy=%.15e want %.15e (diff=%.3e)", sr, n, eSSE2, eGen, diff)
			}

			if hasReplayGainAVX2FMA {
				var avxHolder paddedState
				avxHolder.st = newKWeightingStereoState(sr, inv)
				eAVX, pAVX := kWeightStereoPlanarAVX2FMA(&avxHolder.st, lPtr, rPtr, n)
				if pAVX != pGen {
					t.Fatalf("AVX2FMA sr=%d n=%d peak=%v want %v", sr, n, pAVX, pGen)
				}
				if diff := math.Abs(eAVX - eGen); diff > 1e-11*scale {
					t.Fatalf("AVX2FMA sr=%d n=%d energy=%.15e want %.15e (diff=%.3e)", sr, n, eAVX, eGen, diff)
				}
			}
		}
	}
}
