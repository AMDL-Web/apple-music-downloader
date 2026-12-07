package media

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// ac3CRC16Ref is the original byte-at-a-time ETSI TS 102 366 CRC-16 implementation,
// kept as the golden reference for equivalence tests and Before benchmarks.
func ac3CRC16Ref(data []byte) uint16 {
	var crc uint16
	t := &ac3CRC16Table[0]
	for _, b := range data {
		crc = (crc << 8) ^ t[byte(crc>>8)^b]
	}
	return crc
}

func assertAC3CRC16MatchesRef(t *testing.T, name string, fn func([]byte) uint16, minLen int) {
	t.Helper()
	rng := rand.New(rand.NewPCG(0xac3c0de1, 0x0b77feed))
	buf := make([]byte, 8192+32)
	for i := range buf {
		buf[i] = byte(rng.UintN(256))
	}

	// Exhaustive lengths 0..600 covering every branch threshold (16, 64, 128, 256, 512)
	// and every remainder mod 16 / mod 64 / mod 256.
	for n := minLen; n <= 600; n++ {
		off := n % 31 // exercise unaligned starts including +2 (real AC-3 frame[2:])
		in := buf[off : off+n]
		want := ac3CRC16Ref(in)
		got := fn(in)
		if got != want {
			t.Fatalf("%s(len=%d, off=%d) = 0x%04x, want 0x%04x", name, n, off, got, want)
		}
	}

	// Real AC-3 / E-AC-3 frame sizes (minus 2-byte syncword) and larger buffers.
	sizes := []int{
		638, 639, 640, 641,
		958, 1022, 1024, 1025,
		1118, 1534, 1536, 1598,
		1790, 1792, 2046, 2048,
		2558, 3070, 3072, 3838,
		4095, 4096, 4097, 8190, 8192,
	}
	for _, n := range sizes {
		if n < minLen {
			continue
		}
		for _, off := range []int{0, 1, 2, 7, 15, 16, 31} {
			in := buf[off : off+n]
			want := ac3CRC16Ref(in)
			got := fn(in)
			if got != want {
				t.Fatalf("%s(len=%d, off=%d) = 0x%04x, want 0x%04x", name, n, off, got, want)
			}
		}
	}

	// Degenerate bit patterns: all zeros, all 0xFF, single-bit impulses across a 300-byte span.
	for _, fill := range []byte{0x00, 0xFF, 0xAA, 0x55} {
		pat := make([]byte, 300)
		for i := range pat {
			pat[i] = fill
		}
		for _, n := range []int{minLen, 16, 17, 63, 64, 65, 127, 128, 255, 256, 257, 300} {
			if n < minLen {
				continue
			}
			want := ac3CRC16Ref(pat[:n])
			if got := fn(pat[:n]); got != want {
				t.Fatalf("%s(fill=0x%02x, len=%d) = 0x%04x, want 0x%04x", name, fill, n, got, want)
			}
		}
	}

	// Single-bit impulse test on 270-byte buffer (hits 256B main loop + 14B tail).
	if 270 >= minLen {
		imp := make([]byte, 270)
		for byteIdx := 0; byteIdx < len(imp); byteIdx++ {
			for bit := range 8 {
				imp[byteIdx] = 1 << uint(bit)
				want := ac3CRC16Ref(imp)
				if got := fn(imp); got != want {
					t.Fatalf("%s(impulse byte=%d bit=%d) = 0x%04x, want 0x%04x", name, byteIdx, bit, got, want)
				}
				imp[byteIdx] = 0
			}
		}
	}
}

func TestAC3CRC16Equivalence(t *testing.T) {
	t.Parallel()
	t.Run("generic-slicing8", func(t *testing.T) {
		t.Parallel()
		assertAC3CRC16MatchesRef(t, "ac3CRC16Generic", ac3CRC16Generic, 0)
	})
	t.Run("dispatch", func(t *testing.T) {
		t.Parallel()
		assertAC3CRC16MatchesRef(t, "ac3CRC16", ac3CRC16, 0)
	})
}

func TestAC3CRC16SelfCheckResidue(t *testing.T) {
	t.Parallel()
	// Appending big-endian CRC-16 to any message must produce residue 0, and
	// flipping any single bit must produce a non-zero residue.
	rng := rand.New(rand.NewPCG(1234, 5678))
	for _, payloadLen := range []int{4, 14, 15, 62, 124, 636, 1020, 3068} {
		msg := make([]byte, payloadLen+2)
		for i := range payloadLen {
			msg[i] = byte(rng.UintN(256))
		}
		crc := ac3CRC16(msg[:payloadLen])
		msg[payloadLen] = byte(crc >> 8)
		msg[payloadLen+1] = byte(crc)
		if rem := ac3CRC16(msg); rem != 0 {
			t.Fatalf("len=%d self-check residue = 0x%04x, want 0", len(msg), rem)
		}
		// Flip a bit near start, middle, and end.
		for _, pos := range []int{0, len(msg) / 2, len(msg) - 1} {
			msg[pos] ^= 0x01
			if rem := ac3CRC16(msg); rem == 0 {
				t.Fatalf("len=%d bit flip at %d produced zero residue", len(msg), pos)
			}
			msg[pos] ^= 0x01
		}
	}
}

func TestAC3CRC16ContinuationZeroResidue(t *testing.T) {
	t.Parallel()
	// Verify the AC-3 crc1 -> crc2 continuation property: whenever the prefix
	// has zero CRC-16 residue, ac3CRC16(prefix || suffix) == ac3CRC16(suffix).
	rng := rand.New(rand.NewPCG(9001, 4242))
	for _, words := range []int{64, 128, 512, 768, 896, 1280, 1920} {
		frameBytes := words * 2
		crc1End := ((5 * words) >> 3) * 2
		frame := make([]byte, frameBytes)
		for i := 2; i < frameBytes; i++ {
			frame[i] = byte(rng.UintN(256))
		}
		// Plant a valid crc1 at the end of frame[2:crc1End].
		c1 := ac3CRC16(frame[2 : crc1End-2])
		frame[crc1End-2] = byte(c1 >> 8)
		frame[crc1End-1] = byte(c1)
		if rem := ac3CRC16(frame[2:crc1End]); rem != 0 {
			t.Fatalf("words=%d crc1 residue = 0x%04x, want 0", words, rem)
		}

		// Both unpatched suffix (non-zero residue) and valid crc2 suffix (zero
		// residue) must match full-frame evaluation identically.
		if got, want := ac3CRC16(frame[crc1End:frameBytes]), ac3CRC16(frame[2:frameBytes]); got != want {
			t.Fatalf("words=%d continuation(non-zero) = 0x%04x, want 0x%04x", words, got, want)
		}
		c2 := ac3CRC16(frame[crc1End : frameBytes-2])
		frame[frameBytes-2] = byte(c2 >> 8)
		frame[frameBytes-1] = byte(c2)
		if got, want := ac3CRC16(frame[crc1End:frameBytes]), ac3CRC16(frame[2:frameBytes]); got != 0 || want != 0 {
			t.Fatalf("words=%d valid crc2 continuation = 0x%04x, full = 0x%04x, want both 0", words, got, want)
		}
	}
}

var ac3CRC16BenchSizes = []struct {
	name string
	size int
}{
	{"15B_short", 15},
	{"126B_ac3_min", 126},
	{"638B_ac3_crc1", 638},
	{"1022B_ac3_256k", 1022},
	{"1534B_ac3_384k", 1534},
	{"3070B_atmos_768k", 3070},
	{"16384B_16K", 16384},
	{"65536B_64K", 65536},
}

func benchAC3CRC16Impl(b *testing.B, fn func([]byte) uint16, minLen int) {
	rng := rand.New(rand.NewPCG(77, 88))
	buf := make([]byte, 65536+2)
	for i := range buf {
		buf[i] = byte(rng.UintN(256))
	}
	for _, sz := range ac3CRC16BenchSizes {
		if sz.size < minLen {
			continue
		}
		// Use +2 offset to match real frame[2:frameBytes] alignment.
		data := buf[2 : 2+sz.size]
		b.Run(fmt.Sprintf("size=%s", sz.name), func(b *testing.B) {
			b.SetBytes(int64(sz.size))
			var sink uint16
			for b.Loop() {
				sink ^= fn(data)
			}
			if sink == 0xffff && sz.size == -1 {
				b.Fatal(sink)
			}
		})
	}
}

func BenchmarkAC3CRC16RefBefore(b *testing.B) {
	benchAC3CRC16Impl(b, ac3CRC16Ref, 0)
}

func BenchmarkAC3CRC16GenericSlicing8(b *testing.B) {
	benchAC3CRC16Impl(b, ac3CRC16Generic, 0)
}

func BenchmarkAC3CRC16Dispatch(b *testing.B) {
	benchAC3CRC16Impl(b, ac3CRC16, 0)
}
