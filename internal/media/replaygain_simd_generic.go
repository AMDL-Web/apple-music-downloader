//go:build purego || (!amd64 && !arm64)

package media

func kWeightStereoPlanar(st *kWeightingStereoState, left, right *int32, n int) (float64, float64) {
	return kWeightStereoPlanarGeneric(st, left, right, n)
}
