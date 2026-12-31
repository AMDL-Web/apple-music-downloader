//go:build arm64 && !purego

package media

//go:noescape
func kWeightStereoPlanarNEON(st *kWeightingStereoState, left, right *int32, n int) (energy float64, peak float64)

func kWeightStereoPlanar(st *kWeightingStereoState, left, right *int32, n int) (float64, float64) {
	return kWeightStereoPlanarNEON(st, left, right, n)
}
