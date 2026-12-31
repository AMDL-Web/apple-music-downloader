package flacenc

import (
	"bytes"
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	flacpcm "github.com/tphakala/go-flac/pcm"
)

func buildStreamInfo(sr, ch, bps int, total uint64, minBlock, maxBlock, minFrame, maxFrame int, md5Sum []byte) [34]byte {
	var body [34]byte
	minB := max(minBlock, 16)
	maxB := max(maxBlock, 16)
	binary.BigEndian.PutUint16(body[0:2], uint16(minB))
	binary.BigEndian.PutUint16(body[2:4], uint16(maxB))
	body[4] = byte(minFrame >> 16)
	body[5] = byte(minFrame >> 8)
	body[6] = byte(minFrame)
	body[7] = byte(maxFrame >> 16)
	body[8] = byte(maxFrame >> 8)
	body[9] = byte(maxFrame)
	packed := (uint64(sr&0xFFFFF) << 44) |
		(uint64((ch-1)&0x7) << 41) |
		(uint64((bps-1)&0x1F) << 36) |
		(total & 0xFFFFFFFFF)
	binary.BigEndian.PutUint64(body[10:18], packed)
	copy(body[18:34], md5Sum)
	return body
}

func buildFLACStream(t *testing.T, cfg Config, chans [][]int32, blockSize int) []byte {
	t.Helper()
	enc, err := NewFrameEncoder(cfg)
	if err != nil {
		t.Fatalf("NewFrameEncoder: %v", err)
	}
	total := len(chans[0])
	bpsBytes := (cfg.BitDepth + 7) / 8

	var md5Calc PlanarMD5
	md5Calc.Reset()

	var framesBuf []byte
	var frameNum uint64
	minB, maxB := 0, 0
	minF, maxF := 0, 0
	sub := make([][]int32, cfg.Channels)

	for off := 0; off < total; off += blockSize {
		n := min(blockSize, total-off)
		for c := range cfg.Channels {
			sub[c] = chans[c][off : off+n]
		}
		md5Calc.WritePlanar(sub, n, bpsBytes)
		start := len(framesBuf)
		framesBuf, err = enc.EncodePlanar(sub, n, frameNum, framesBuf)
		if err != nil {
			t.Fatalf("EncodePlanar(off=%d, n=%d): %v", off, n, err)
		}
		sz := len(framesBuf) - start
		final := off+n >= total
		if frameNum == 0 {
			minB, maxB, minF, maxF = n, n, sz, sz
		} else {
			minF = min(minF, sz)
			maxF = max(maxF, sz)
			if !final {
				minB = min(minB, n)
				maxB = max(maxB, n)
			}
		}
		frameNum++
	}

	si := buildStreamInfo(cfg.SampleRate, cfg.Channels, cfg.BitDepth, uint64(total), minB, maxB, minF, maxF, md5Calc.Sum(nil))
	out := make([]byte, 0, 4+4+34+len(framesBuf))
	out = append(out, "fLaC"...)
	out = append(out, 0x80, 0, 0, 34) // STREAMINFO (type 0), isLast=true, len=34
	out = append(out, si[:]...)
	out = append(out, framesBuf...)
	return out
}

func synthMusic(n, ch, bps int, seed uint64) [][]int32 {
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	scale := float64(int64(1)<<uint(bps-1) - 1)
	out := make([][]int32, ch)
	for c := range ch {
		out[c] = make([]int32, n)
	}
	for i := range n {
		t := float64(i) / 48000.0
		base := 0.45*math.Sin(2*math.Pi*440*t) +
			0.25*math.Sin(2*math.Pi*1100*t+0.3) +
			0.12*math.Sin(2*math.Pi*3320*t+1.1) +
			0.05*math.Sin(2*math.Pi*7800*t+2.4)
		for c := range ch {
			diff := 0.08 * math.Sin(2*math.Pi*float64(310+c*97)*t+float64(c))
			noise := (rng.Float64()*2 - 1) * 0.004
			v := int64(math.Round((base + diff + noise) * scale))
			lo := -(int64(1) << uint(bps-1))
			hi := (int64(1) << uint(bps-1)) - 1
			if v < lo {
				v = lo
			} else if v > hi {
				v = hi
			}
			out[c][i] = int32(v)
		}
	}
	return out
}

func TestCRC16Parity(t *testing.T) {
	t.Parallel()
	// Bit-by-bit reference oracle.
	refCRC16 := func(p []byte) uint16 {
		var c uint16
		for _, b := range p {
			c ^= uint16(b) << 8
			for range 8 {
				if c&0x8000 != 0 {
					c = (c << 1) ^ 0x8005
				} else {
					c <<= 1
				}
			}
		}
		return c
	}

	rng := rand.New(rand.NewPCG(1, 2))
	lengths := []int{0, 1, 2, 7, 8, 15, 16, 17, 31, 32, 48, 63, 64, 65, 79, 80, 95, 96, 127, 128, 129, 255, 256, 511, 512, 1024, 4096, 16385}
	for _, n := range lengths {
		buf := make([]byte, n)
		for i := range buf {
			buf[i] = byte(rng.Uint32())
		}
		want := refCRC16(buf)
		if got := checksum16PureGo(buf); got != want {
			t.Fatalf("len=%d: checksum16PureGo=%#04x want %#04x", n, got, want)
		}
		if got := Checksum16(buf); got != want {
			t.Fatalf("len=%d: Checksum16=%#04x want %#04x", n, got, want)
		}
	}
}

func TestKernelParityWithPureGo(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(42, 99))

	for _, n := range []int{1, 4, 7, 8, 15, 16, 17, 31, 32, 64, 127, 128, 257, 4096} {
		l := make([]int32, n)
		r := make([]int32, n)
		for i := range n {
			l[i] = int32(rng.IntN(1<<24) - (1 << 23))
			r[i] = int32(rng.IntN(1<<24) - (1 << 23))
		}

		// 1. stereoDecorrelateAndScan
		m1, s1 := make([]int32, n), make([]int32, n)
		m2, s2 := make([]int32, n), make([]int32, n)
		oL1, oR1, oM1, oS1, eL1, eR1, eM1, eS1 := stereoDecorrelateAndScan(m1, s1, l, r)
		oL2, oR2, oM2, oS2, eL2, eR2, eM2, eS2 := stereoDecorrelateAndScanPureGo(m2, s2, l, r)
		if oL1 != oL2 || oR1 != oR2 || oM1 != oM2 || oS1 != oS2 || eL1 != eL2 || eR1 != eR2 || eM1 != eM2 || eS1 != eS2 {
			t.Fatalf("n=%d stereoDecorrelateAndScan metadata mismatch", n)
		}
		for i := range n {
			if m1[i] != m2[i] || s1[i] != s2[i] {
				t.Fatalf("n=%d idx=%d stereo mid/side mismatch", n, i)
			}
		}

		// 2. fixedAbsSums
		var sum1, sum2 [5]uint64
		fixedAbsSums(l, &sum1)
		fixedAbsSumsPureGo(l, &sum2)
		if sum1 != sum2 {
			t.Fatalf("n=%d fixedAbsSums=%v want %v", n, sum1, sum2)
		}

		// 3. applyWindowI32ToF64 + autocorrF64
		win := make([]float64, n)
		tukeyWindowInto(win, 0.5)
		w1, w2 := make([]float64, n), make([]float64, n)
		applyWindowI32ToF64(w1, l, win)
		applyWindowI32ToF64PureGo(w2, l, win)
		for i := range n {
			if w1[i] != w2[i] {
				t.Fatalf("n=%d idx=%d applyWindow mismatch: %v vs %v", n, i, w1[i], w2[i])
			}
		}
		for _, maxLag := range []int{6, 8, 12} {
			if n <= maxLag {
				continue
			}
			a1, a2 := make([]float64, maxLag+1), make([]float64, maxLag+1)
			autocorrF64(a1, w1, maxLag)
			autocorrF64PureGo(a2, w2, maxLag)
			for lag := 0; lag <= maxLag; lag++ {
				diff := math.Abs(a1[lag] - a2[lag])
				tol := math.Max(1e-6, math.Abs(a2[lag])*1e-11)
				if diff > tol {
					t.Fatalf("n=%d maxLag=%d lag=%d autocorr mismatch: got=%g want=%g diff=%g", n, maxLag, lag, a1[lag], a2[lag], diff)
				}
			}
		}

		// 4. lpcResidualEncode
		for _, order := range []int{1, 4, 8, 12} {
			if n <= order {
				continue
			}
			coeffs := make([]int32, order)
			for j := range coeffs {
				coeffs[j] = int32(rng.IntN(32767) - 16384)
			}
			for _, shift := range []int{0, 5, 10, 15} {
				d1 := make([]int32, n-order)
				d2 := make([]int32, n-order)
				lpcResidualEncode(d1, l, coeffs, shift)
				lpcResidualEncodePureGo(d2, l, coeffs, shift)
				for i := range d1 {
					if d1[i] != d2[i] {
						t.Fatalf("n=%d order=%d shift=%d idx=%d lpcResidual=%d want %d", n, order, shift, i, d1[i], d2[i])
					}
				}
			}
		}

		// 5. riceFinestStats & riceExactShifts4
		z1, mU1 := riceFinestStats(l)
		z2, mU2 := riceFinestStatsPureGo(l)
		if z1 != z2 || mU1 != mU2 {
			t.Fatalf("n=%d riceFinestStats=(%d,%d) want (%d,%d)", n, z1, mU1, z2, mU2)
		}
		for _, kLo := range []int{0, 1, 7, 14, 27} {
			s0a, s1a, s2a, s3a := riceExactShifts4(l, kLo)
			s0b, s1b, s2b, s3b := riceExactShifts4PureGo(l, kLo)
			if s0a != s0b || s1a != s1b || s2a != s2b || s3a != s3b {
				t.Fatalf("n=%d kLo=%d riceExactShifts4 mismatch", n, kLo)
			}
		}

		// 6. packStereo16LE & packStereo24LE
		b16a, b16b := make([]byte, n*4), make([]byte, n*4)
		packStereo16LE(b16a, l, r)
		packStereo16LEPureGo(b16b, l, r)
		if !bytes.Equal(b16a, b16b) {
			t.Fatalf("n=%d packStereo16LE mismatch", n)
		}
		b24a, b24b := make([]byte, n*6), make([]byte, n*6)
		packStereo24LE(b24a, l, r)
		packStereo24LEPureGo(b24b, l, r)
		if !bytes.Equal(b24a, b24b) {
			t.Fatalf("n=%d packStereo24LE mismatch", n)
		}
	}

	// 7. writeRicePartition including extreme outliers (q > 56), exact word boundaries, and all k=0..30!
	res := make([]int32, 256)
	for i := range res {
		switch i % 16 {
		case 0:
			res[i] = 0
		case 1:
			res[i] = -1
		case 2:
			res[i] = 1
		case 3:
			res[i] = 10000 // triggers slow_outlier for small k!
		case 4:
			res[i] = -10000
		default:
			res[i] = int32(rng.IntN(4096) - 2048)
		}
	}
	for _, k := range []uint{0, 1, 2, 5, 10, 14, 15, 24, 30} {
		for _, nbit := range []uint{0, 1, 7, 31, 56, 63} {
			acc := uint64(0xdeadbeefcafebabe) & ^((uint64(1) << (64 - nbit)) - 1)
			if nbit == 0 {
				acc = 0
			}
			dst1 := make([]byte, 1<<20)
			dst2 := make([]byte, 1<<20)
			w1, a1, nb1 := writeRicePartition(dst1, res, k, acc, nbit)
			w2, a2, nb2 := writeRicePartitionPureGo(dst2, res, k, acc, nbit)
			if w1 != w2 || a1 != a2 || nb1 != nb2 || !bytes.Equal(dst1[:w1], dst2[:w2]) {
				t.Fatalf("writeRicePartition(k=%d, nbit=%d): got (w=%d, acc=%#x, nb=%d) want (w=%d, acc=%#x, nb=%d)",
					k, nbit, w1, a1, nb1, w2, a2, nb2)
			}
		}
	}
}

func TestPlanarMD5MatchesInterleaved(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(7, 13))
	for _, ch := range []int{1, 2, 3, 5, 6, 7, 8} {
		for _, bpsBytes := range []int{2, 3} {
			for _, n := range []int{1, 17, 128, 1000, 4096, 4097} {
				chans := make([][]int32, ch)
				for c := range ch {
					chans[c] = make([]int32, n)
					for i := range n {
						chans[c][i] = int32(rng.IntN(1<<24) - (1 << 23))
					}
				}
				var pm PlanarMD5
				pm.Reset()
				// Feed in two irregular chunks to test streaming continuity.
				split := n / 3
				if split > 0 {
					sub1 := make([][]int32, ch)
					for c := range ch {
						sub1[c] = chans[c][:split]
					}
					pm.WritePlanar(sub1, split, bpsBytes)
				}
				sub2 := make([][]int32, ch)
				for c := range ch {
					sub2[c] = chans[c][split:]
				}
				pm.WritePlanar(sub2, n-split, bpsBytes)

				refBuf := make([]byte, n*ch*bpsBytes)
				PackInterleavedLE(refBuf, chans, n, bpsBytes)
				want := md5.Sum(refBuf)
				got := pm.Sum(nil)
				if !bytes.Equal(got, want[:]) {
					t.Fatalf("ch=%d bpsBytes=%d n=%d: PlanarMD5=%x want %x", ch, bpsBytes, n, got, want)
				}
			}
		}
	}
}

func TestEncodePlanarBitExactAndInterop(t *testing.T) {
	t.Parallel()
	ffmpegPath, _ := exec.LookPath("ffmpeg")
	flacPath, _ := exec.LookPath("flac")

	verifyStream := func(t *testing.T, cfg Config, chans [][]int32, blockSize int) {
		t.Helper()
		raw := buildFLACStream(t, cfg, chans, blockSize)

		// 1. go-flac/pcm decode + MD5 verification + bit-exact sample comparison.
		gotPCM, si, err := flacpcm.DecodeInterleaved(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("go-flac DecodeInterleaved failed (%+v): %v", cfg, err)
		}
		if si.SampleRate != cfg.SampleRate || si.Channels != cfg.Channels || si.BitDepth != cfg.BitDepth || int(si.TotalSamples) != len(chans[0]) {
			t.Fatalf("STREAMINFO mismatch: got %+v, want %+v len=%d", si, cfg, len(chans[0]))
		}
		bpsBytes := (cfg.BitDepth + 7) / 8
		wantPCM := make([]byte, len(chans[0])*cfg.Channels*bpsBytes)
		PackInterleavedLE(wantPCM, chans, len(chans[0]), bpsBytes)
		if !bytes.Equal(gotPCM, wantPCM) {
			t.Fatalf("decoded PCM mismatch for %+v", cfg)
		}

		// 2. Third-party decoders (ffmpeg + flac -t).
		if ffmpegPath != "" || flacPath != "" {
			tmpFile := filepath.Join(t.TempDir(), "test.flac")
			if err := os.WriteFile(tmpFile, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if ffmpegPath != "" {
				if out, err := exec.Command(ffmpegPath, "-v", "error", "-i", tmpFile, "-f", "null", "-").CombinedOutput(); err != nil || len(out) > 0 {
					t.Fatalf("ffmpeg failed for %+v: err=%v out=%q", cfg, err, string(out))
				}
			}
			if flacPath != "" {
				if out, err := exec.Command(flacPath, "-t", "-s", tmpFile).CombinedOutput(); err != nil {
					t.Fatalf("flac -t failed for %+v: err=%v out=%q", cfg, err, string(out))
				}
			}
		}
	}

	// Matrix: levels 0/5/8, 16-bit & 24-bit, 44.1/48/96/192 kHz, 1..8 channels, short tails!
	matrix := []struct {
		name  string
		cfg   Config
		total int
	}{
		{"16b_44k1_1ch_L0", Config{44100, 16, 1, 0}, 4096 + 1357},
		{"16b_44k1_2ch_L5", Config{44100, 16, 2, 5}, 4096*2 + 777},
		{"16b_48k_2ch_L8", Config{48000, 16, 2, 8}, 4096*2 + 1},
		{"24b_48k_2ch_L0", Config{48000, 24, 2, 0}, 4096 + 15},
		{"24b_48k_2ch_L5", Config{48000, 24, 2, 5}, 4096*2 + 1234},
		{"24b_96k_2ch_L5", Config{96000, 24, 2, 5}, 4096 + 4095},
		{"24b_192k_2ch_L8", Config{192000, 24, 2, 8}, 4096 + 17},
		{"24b_48k_3ch_L5", Config{48000, 24, 3, 5}, 4096 + 333},
		{"24b_48k_5ch_L5", Config{48000, 24, 5, 5}, 4096 + 256},
		{"24b_48k_6ch_L5", Config{48000, 24, 6, 5}, 4096 + 99},
		{"16b_48k_7ch_L5", Config{48000, 16, 7, 5}, 4096 + 64},
		{"24b_48k_8ch_L8", Config{48000, 24, 8, 8}, 4096 + 3},
		{"16b_oddSR_2ch_L5", Config{44101, 16, 2, 5}, 4096 + 500},
		{"24b_singleSample_L5", Config{48000, 24, 2, 5}, 1},
		{"16b_shortTail_16_L5", Config{44100, 16, 2, 5}, 16},
	}

	for _, tc := range matrix {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chans := synthMusic(tc.total, tc.cfg.Channels, tc.cfg.BitDepth, uint64(tc.total+tc.cfg.SampleRate))
			verifyStream(t, tc.cfg, chans, DefaultBlockSize)
		})
	}

	// Pathological waveforms at 16-bit and 24-bit across levels 0, 5, 8.
	for _, bps := range []int{16, 24} {
		maxV := int32((1 << uint(bps-1)) - 1)
		minV := -int32(1 << uint(bps-1))
		const n = 4096 + 137

		patterns := map[string][][]int32{
			"silence": {make([]int32, n), make([]int32, n)},
			"constant": func() [][]int32 {
				a, b := make([]int32, n), make([]int32, n)
				for i := range n {
					a[i] = 12345
					b[i] = -23456
				}
				return [][]int32{a, b}
			}(),
			"square_fullscale": func() [][]int32 {
				a, b := make([]int32, n), make([]int32, n)
				for i := range n {
					if i&1 == 0 {
						a[i], b[i] = maxV, minV
					} else {
						a[i], b[i] = minV, maxV
					}
				}
				return [][]int32{a, b}
			}(),
			"mono_in_stereo": func() [][]int32 {
				m := synthMusic(n, 1, bps, 999)[0]
				cp := append([]int32(nil), m...)
				return [][]int32{m, cp}
			}(),
			"wasted_bits": func() [][]int32 {
				m := synthMusic(n, 2, bps, 777)
				for c := range 2 {
					for i := range n {
						m[c][i] &^= 0xFF
					}
				}
				return m
			}(),
			"white_noise": func() [][]int32 {
				rng := rand.New(rand.NewPCG(314, 159))
				a, b := make([]int32, n), make([]int32, n)
				span := 1 << uint(bps)
				half := 1 << uint(bps-1)
				for i := range n {
					a[i] = int32(rng.IntN(span) - half)
					b[i] = int32(rng.IntN(span) - half)
				}
				return [][]int32{a, b}
			}(),
		}

		for pname, chans := range patterns {
			for _, lvl := range []int{0, 5, 8} {
				t.Run(fmt.Sprintf("%s_%db_L%d", pname, bps, lvl), func(t *testing.T) {
					t.Parallel()
					verifyStream(t, Config{48000, bps, 2, lvl}, chans, DefaultBlockSize)
				})
			}
		}
	}
}

func TestEncodePlanarArbitraryFrameNumbers(t *testing.T) {
	t.Parallel()
	cfg := Config{SampleRate: 48000, BitDepth: 24, Channels: 2, CompressionLevel: 5}
	enc, err := NewFrameEncoder(cfg)
	if err != nil {
		t.Fatal(err)
	}
	refEnc, err := flacpcm.NewFrameEncoder(flacpcm.Config{SampleRate: 48000, BitDepth: 24, Channels: 2, CompressionLevel: 5, SkipMD5: true})
	if err != nil {
		t.Fatal(err)
	}
	dec, err := flacpcm.NewFrameDecoder(refEnc.StreamInfoBytes())
	if err != nil {
		t.Fatal(err)
	}

	chans := synthMusic(4096, 2, 24, 2026)
	wantPCM := make([]byte, 4096*6)
	PackInterleavedLE(wantPCM, chans, 4096, 3)

	var buf []byte
	for _, fn := range []uint64{0, 1, 127, 128, 2047, 2048, 65535, 65536, 0x1FFFFF, 0x200000, 0x7FFFFFFF} {
		out, err := enc.EncodePlanar(chans, 4096, fn, buf[:0])
		if err != nil {
			t.Fatalf("frameNum=%d: %v", fn, err)
		}
		buf = out
		gotPCM, gotBS, err := dec.DecodeInterleaved(out)
		if err != nil {
			t.Fatalf("DecodeInterleaved(frameNum=%d): %v", fn, err)
		}
		if gotBS != 4096 || !bytes.Equal(gotPCM, wantPCM) {
			t.Fatalf("frameNum=%d: decoded mismatch", fn)
		}
	}
}

func TestCompressionRatioVsGoFLAC(t *testing.T) {
	t.Parallel()
	const frames = 48000 * 5 // 5 seconds
	for _, tc := range []struct {
		name     string
		sr, bps  int
		level    int
		maxDelta float64 // max allowed size increase ratio (e.g. 0.003 = 0.3%)
	}{
		{"16b_44k1_L0", 44100, 16, 0, 0.005},
		{"16b_44k1_L5", 44100, 16, 5, 0.003},
		{"16b_44k1_L8", 44100, 16, 8, 0.005},
		{"24b_48k_L0", 48000, 24, 0, 0.005},
		{"24b_48k_L5", 48000, 24, 5, 0.003},
		{"24b_48k_L8", 48000, 24, 8, 0.005},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chans := synthMusic(frames, 2, tc.bps, uint64(tc.sr+tc.bps*100+tc.level))
			bpsBytes := tc.bps / 8
			interleaved := make([]byte, frames*2*bpsBytes)
			PackInterleavedLE(interleaved, chans, frames, bpsBytes)

			var goFlacBuf bytes.Buffer
			if err := flacpcm.EncodeInterleaved(&goFlacBuf, flacpcm.Config{
				SampleRate: tc.sr, BitDepth: tc.bps, Channels: 2, CompressionLevel: tc.level, SkipMD5: true,
			}, interleaved); err != nil {
				t.Fatal(err)
			}

			ourBytes := buildFLACStream(t, Config{tc.sr, tc.bps, 2, tc.level}, chans, DefaultBlockSize)
			delta := float64(len(ourBytes)-goFlacBuf.Len()) / float64(goFlacBuf.Len())
			t.Logf("%s: flacenc=%d B, go-flac=%d B, delta=%+.4f%%", tc.name, len(ourBytes), goFlacBuf.Len(), delta*100)
			if delta > tc.maxDelta {
				t.Fatalf("%s: compression degraded by %+.4f%% (limit +%.2f%%)", tc.name, delta*100, tc.maxDelta*100)
			}
		})
	}
}

func FuzzEncodePlanarRoundTrip(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}, uint8(5), uint8(24), uint8(2), uint16(64))
	f.Add([]byte{0xff, 0x80, 0x7f, 0x00, 0xff, 0x7f, 0x80, 0x00}, uint8(8), uint8(16), uint8(2), uint16(33))
	f.Add([]byte{0, 0, 0, 0}, uint8(0), uint8(16), uint8(1), uint16(1))

	f.Fuzz(func(t *testing.T, seed []byte, lvl, bpsRaw, chRaw uint8, nRaw uint16) {
		if len(seed) == 0 {
			return
		}
		level := int(lvl % 9)
		bps := 16
		if bpsRaw&1 != 0 {
			bps = 24
		}
		ch := int(chRaw%4) + 1
		n := int(nRaw%512) + 1

		mask := int32((1 << uint(bps)) - 1)
		signShift := uint(32 - bps)
		chans := make([][]int32, ch)
		for c := range ch {
			chans[c] = make([]int32, n)
			for i := range n {
				b0 := uint32(seed[(i*3+c*7)%len(seed)])
				b1 := uint32(seed[(i*5+c*11+1)%len(seed)])
				b2 := uint32(seed[(i*7+c*13+2)%len(seed)])
				v := int32((b0 | (b1 << 8) | (b2 << 16))) & mask
				chans[c][i] = (v << signShift) >> signShift
			}
		}

		cfg := Config{SampleRate: 48000, BitDepth: bps, Channels: ch, CompressionLevel: level}
		raw := buildFLACStream(t, cfg, chans, DefaultBlockSize)
		gotPCM, _, err := flacpcm.DecodeInterleaved(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("DecodeInterleaved failed: %v", err)
		}
		bpsBytes := bps / 8
		wantPCM := make([]byte, n*ch*bpsBytes)
		PackInterleavedLE(wantPCM, chans, n, bpsBytes)
		if !bytes.Equal(gotPCM, wantPCM) {
			t.Fatal("fuzz decoded PCM mismatch")
		}
	})
}

func TestEncodePlanarRFC9639BoundariesAndBufferRelease(t *testing.T) {
	t.Parallel()

	// 1. RFC 9639 §9.2.7: first Rice partition must have strictly more than
	// predOrder samples (partLen > predOrder). For blockSize=16, predOrder=2,
	// partition order 3 gives partLen=2 == predOrder and must be rejected.
	if po := feasiblePartitionOrder(16, 2, 8); po >= 3 {
		t.Fatalf("feasiblePartitionOrder(16, 2, 8) = %d, want < 3", po)
	}
	vec := [][]int32{{
		-10000, -9499, -8998, -8497, 2004, 2505, 3006, 3507,
		4008, 4509, 5010, 5511, 6012, 6513, 7014, 7515,
	}}
	enc, err := NewFrameEncoder(Config{SampleRate: 48000, BitDepth: 16, Channels: 1, CompressionLevel: 5})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := enc.EncodePlanar(vec, len(vec[0]), 0, make([]byte, 0, 256))
	if err != nil {
		t.Fatalf("EncodePlanar(16-sample vector): %v", err)
	}
	// Verify internal bitwriter no longer retains the caller's dst backing array.
	if enc.bw.buf != nil {
		t.Fatalf("EncodePlanar retained caller buffer in enc.bw.buf (cap=%d)", cap(enc.bw.buf))
	}
	// Decode header + subframe to verify RFC 9639 §9.2.7 partition order strictly satisfies blockSize>>po > predOrder.
	// Frame header for 16-sample 48kHz mono 16-bit frameNum=0 is 7 bytes (sync+meta=4, frameNum=1, blockSize-1=1, crc8=1).
	sfHdr := frame[7]
	sfType := (sfHdr >> 1) & 0x3F
	if sfType >= 8 && sfType <= 12 {
		predOrder := int(sfType - 8)
		// Subframe header (1B) + warm-up samples (predOrder * 2B) + coding method (2b) + partition order (4b).
		partOrderByte := frame[7+1+predOrder*2]
		partOrder := int((partOrderByte >> 2) & 0x0F)
		if (len(vec[0]) >> uint(partOrder)) <= predOrder {
			t.Fatalf("RFC 9639 §9.2.7 violation: blockSize=%d predOrder=%d partOrder=%d (partLen=%d)",
				len(vec[0]), predOrder, partOrder, len(vec[0])>>uint(partOrder))
		}
	}

	// 2. RFC 9639 §9.1.5: fixed-block frame number is 31 bits (0..0x7fffffff).
	if _, err := enc.EncodePlanar(vec, len(vec[0]), 0x7fffffff, nil); err != nil {
		t.Fatalf("EncodePlanar(frameNum=0x7fffffff) failed: %v", err)
	}
	for _, badNum := range []uint64{0x80000000, 1 << 36} {
		if _, err := enc.EncodePlanar(vec, len(vec[0]), badNum, nil); err == nil {
			t.Fatalf("EncodePlanar(frameNum=%#x) unexpectedly succeeded", badNum)
		}
	}
}
