//go:build amd64 && !purego

package media

import "golang.org/x/sys/cpu"

var hasReplayGainAVX2FMA = cpu.X86.HasAVX2 && cpu.X86.HasFMA

//go:noescape
func kWeightStereoPlanarAVX2FMA(st *kWeightingStereoState, left, right *int32, n int) (energy float64, peak float64)

//go:noescape
func kWeightStereoPlanarSSE2(st *kWeightingStereoState, left, right *int32, n int) (energy float64, peak float64)

func kWeightStereoPlanar(st *kWeightingStereoState, left, right *int32, n int) (float64, float64) {
	if hasReplayGainAVX2FMA {
		return kWeightStereoPlanarAVX2FMA(st, left, right, n)
	}
	return kWeightStereoPlanarSSE2(st, left, right, n)
}
