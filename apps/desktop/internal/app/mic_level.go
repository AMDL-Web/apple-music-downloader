package app

import "math"

// pcmLevel computes a visually responsive normalized loudness level in [0, 1]
// from a 16-bit PCM chunk using compressed RMS.
func pcmLevel(samples []int16) float32 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, s := range samples {
		v := float64(s) / 32768.0
		sum += v * v
	}
	rms := math.Sqrt(sum / float64(len(samples)))
	// Gently boost quiet room pickup while keeping peaks below 1.0.
	lvl := math.Pow(rms*3.2, 0.65)
	if lvl < 0 {
		return 0
	}
	if lvl > 1 {
		return 1
	}
	return float32(lvl)
}
