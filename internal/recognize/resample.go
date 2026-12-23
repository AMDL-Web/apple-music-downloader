package recognize

import "math"

// DownmixAndResampleTo16k converts interleaved float32 samples (in [-1, 1]) at
// sampleRate with channels into 16 kHz mono signed 16-bit PCM using a windowed
// sinc low-pass resampler to prevent aliasing in the 250–5500 Hz fingerprint band.
func DownmixAndResampleTo16k(interleaved []float32, channels, sampleRate int) []int16 {
	if channels <= 0 || sampleRate <= 0 || len(interleaved) == 0 {
		return nil
	}
	frames := len(interleaved) / channels
	if frames == 0 {
		return nil
	}

	mono := make([]float32, frames)
	if channels == 1 {
		copy(mono, interleaved[:frames])
	} else {
		invCh := float32(1.0 / float64(channels))
		for i := range frames {
			var sum float32
			base := i * channels
			for c := range channels {
				sum += interleaved[base+c]
			}
			mono[i] = sum * invCh
		}
	}

	return ResampleMonoTo16k(mono, sampleRate)
}

// ResampleMonoTo16k resamples mono float32 PCM (in [-1, 1]) from sampleRate to
// 16 kHz signed 16-bit PCM.
func ResampleMonoTo16k(mono []float32, sampleRate int) []int16 {
	if sampleRate <= 0 || len(mono) == 0 {
		return nil
	}
	if sampleRate == TargetSampleRate {
		out := make([]int16, len(mono))
		for i, s := range mono {
			out[i] = floatToInt16(float64(s))
		}
		return out
	}

	ratio := float64(sampleRate) / float64(TargetSampleRate)
	outLen := int(float64(len(mono)) / ratio)
	if outLen <= 0 {
		return nil
	}
	out := make([]int16, outLen)

	// Windowed-sinc anti-aliasing filter (8 lobes on the lower-rate side).
	const halfLobes = 8
	cutoff := 0.95
	if ratio > 1.0 {
		cutoff = 0.95 / ratio
	}
	halfWidth := int(math.Ceil(float64(halfLobes) / cutoff))
	if halfWidth > 64 {
		halfWidth = 64
	}
	invHalfWidth := 1.0 / float64(halfWidth)

	for i := range outLen {
		center := float64(i) * ratio
		cIdx := int(math.Floor(center))
		start := cIdx - halfWidth
		if start < 0 {
			start = 0
		}
		end := cIdx + halfWidth
		if end >= len(mono) {
			end = len(mono) - 1
		}

		var acc, norm float64
		for j := start; j <= end; j++ {
			d := float64(j) - center
			// Hann window over [-halfWidth, +halfWidth].
			u := d * invHalfWidth
			if u <= -1.0 || u >= 1.0 {
				continue
			}
			win := 0.5 * (1.0 + math.Cos(math.Pi*u))
			x := math.Pi * cutoff * d
			var sinc float64
			if math.Abs(x) < 1e-8 {
				sinc = 1.0
			} else {
				sinc = math.Sin(x) / x
			}
			w := sinc * win
			acc += float64(mono[j]) * w
			norm += w
		}
		if norm > 0 {
			acc /= norm
		}
		out[i] = floatToInt16(acc)
	}
	return out
}

func floatToInt16(v float64) int16 {
	if v > 1.0 {
		v = 1.0
	} else if v < -1.0 {
		v = -1.0
	}
	return int16(math.Round(v * 32767.0))
}
