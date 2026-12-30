//go:build !js

package convert

import (
	"math"
	"slices"
)

// mixer returns a function that turns blocks of from channels, in WAV order,
// into to channels. The gains keep a full-scale song from clipping, and the
// LFE is left out, as in ITU-R BS.775 downmixes.
func mixer(from, to int) func([][]float32) [][]float32 {
	if from == to {
		return func(in [][]float32) [][]float32 { return in }
	}
	gains := make([][]float32, to) // [out][in]
	for i := range gains {
		gains[i] = make([]float32, from)
	}
	if from == 1 {
		for i := range gains {
			gains[i][0] = 1
		}
	} else {
		const side = math.Sqrt2 / 2
		// What each channel adds to the left and to the right.
		layouts := map[int][][2]float32{
			2: {{1, 0}, {0, 1}},
			3: {{1, 0}, {0, 1}, {side, side}},
			4: {{1, 0}, {0, 1}, {side, 0}, {0, side}},
			5: {{1, 0}, {0, 1}, {side, side}, {side, 0}, {0, side}},
			6: {{1, 0}, {0, 1}, {side, side}, {0, 0}, {side, 0}, {0, side}},
			7: {{1, 0}, {0, 1}, {side, side}, {0, 0}, {side, side}, {side, 0}, {0, side}},
			8: {{1, 0}, {0, 1}, {side, side}, {0, 0}, {side, 0}, {0, side}, {side, 0}, {0, side}},
		}
		var sum float32
		for _, g := range layouts[from] {
			sum += g[0]
		}
		for ch, g := range layouts[from] {
			if to == 1 {
				gains[0][ch] = (g[0] + g[1]) / (2 * sum)
			} else {
				gains[0][ch], gains[1][ch] = g[0]/sum, g[1]/sum
			}
		}
	}
	out := make([][]float32, to)
	return func(in [][]float32) [][]float32 {
		for o := range out {
			out[o] = slices.Grow(out[o][:0], len(in[0]))[:len(in[0])]
			clear(out[o])
			for ch, g := range gains[o] {
				if g == 0 {
					continue
				}
				for i, v := range in[ch] {
					out[o][i] += g * v
				}
			}
		}
		return out
	}
}

// resampler converts between two sample rates with a polyphase windowed-sinc
// filter: flat to about 0.44 of the lower rate, and 90 dB down from half of it.
type resampler struct {
	up, down int         // the ratio, in lowest terms
	half     int         // input frames the filter reaches to each side
	phases   [][]float32 // up filters of 2*half taps
	hist     [][]float32 // per channel: input not yet passed, from frame base on
	base     int
	in, out  int // frames taken and given
	buf      [][]float32
}

func newResampler(from, to, channels int) *resampler {
	g := gcd(from, to)
	r := &resampler{up: to / g, down: from / g, hist: make([][]float32, channels), buf: make([][]float32, channels)}
	const crossings, beta = 48, 9.0
	ratio := min(1, float64(to)/float64(from))
	cutoff := 0.94 * ratio // of the input's Nyquist frequency
	r.half = int(math.Ceil(crossings / ratio))
	r.phases = make([][]float32, r.up)
	taps := make([]float64, 2*r.half)
	for p := range r.phases {
		var sum float64
		for k := range taps {
			t := float64(k-r.half+1) - float64(p)/float64(r.up)
			x := t / float64(r.half)
			taps[k] = 0
			if math.Abs(x) < 1 {
				taps[k] = sinc(cutoff*t) * bessel0(beta*math.Sqrt(1-x*x))
			}
			sum += taps[k]
		}
		r.phases[p] = make([]float32, len(taps))
		for k, v := range taps {
			r.phases[p][k] = float32(v / sum)
		}
	}
	r.base = -(r.half - 1)
	for ch := range r.hist {
		r.hist[ch] = make([]float32, r.half-1) // silence before the song
	}
	return r
}

// push takes the next input and returns the output it completes, valid until
// the next call. A nil input ends the song.
func (r *resampler) push(in [][]float32) [][]float32 {
	limit := math.MaxInt
	if in == nil {
		limit = (r.in*r.up + r.down - 1) / r.down // the song's length at the new rate
		for ch := range r.hist {
			r.hist[ch] = append(r.hist[ch], make([]float32, r.half+1)...)
		}
	} else {
		r.in += len(in[0])
		for ch := range r.hist {
			r.hist[ch] = append(r.hist[ch], in[ch]...)
		}
	}
	end := r.base + len(r.hist[0]) // the first frame not here yet
	n := 0
	for r.out+n < limit && (r.out+n)*r.down/r.up+r.half < end {
		n++
	}
	for ch, hist := range r.hist {
		out := slices.Grow(r.buf[ch][:0], n)[:n]
		for i := range out {
			pos := (r.out + i) * r.down
			at := pos/r.up - r.half + 1 - r.base
			taps := r.phases[pos%r.up]
			x := hist[at : at+len(taps)]
			var a, b, c, d float32
			for k := 0; k+3 < len(taps); k += 4 {
				a += x[k] * taps[k]
				b += x[k+1] * taps[k+1]
				c += x[k+2] * taps[k+2]
				d += x[k+3] * taps[k+3]
			}
			for k := len(taps) &^ 3; k < len(taps); k++ {
				a += x[k] * taps[k]
			}
			out[i] = a + b + c + d
		}
		r.buf[ch] = out
	}
	r.out += n
	if drop := min(r.out*r.down/r.up-r.half+1-r.base, len(r.hist[0])); drop > 0 {
		for ch, hist := range r.hist {
			r.hist[ch] = hist[:copy(hist, hist[drop:])]
		}
		r.base += drop
	}
	return r.buf
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

func sinc(x float64) float64 {
	if x == 0 {
		return 1
	}
	return math.Sin(math.Pi*x) / (math.Pi * x)
}

// bessel0 is the zeroth-order modified Bessel function of the Kaiser window.
func bessel0(x float64) float64 {
	sum, term := 1.0, 1.0
	for k := 1.0; term > sum*1e-12; k++ {
		term *= (x / (2 * k)) * (x / (2 * k))
		sum += term
	}
	return sum
}

// quantizer rounds samples to integers of its bit depth. Samples that already
// are such integers pass unchanged, so an unprocessed 16-bit song stays
// bit-exact; others get triangular dither.
type quantizer struct {
	scale float64
	seed  uint64
}

func newQuantizer(bits int) *quantizer {
	return &quantizer{scale: float64(int64(1) << (bits - 1)), seed: 0x9E3779B97F4A7C15}
}

func (q *quantizer) random() float64 {
	q.seed ^= q.seed << 13
	q.seed ^= q.seed >> 7
	q.seed ^= q.seed << 17
	return float64(q.seed>>11) / (1 << 53)
}

func (q *quantizer) round(v float32) int32 {
	x := float64(v) * q.scale
	if y := math.RoundToEven(x); y != x {
		x = math.RoundToEven(x + q.random() - q.random())
	}
	return int32(max(-q.scale, min(q.scale-1, x)))
}
