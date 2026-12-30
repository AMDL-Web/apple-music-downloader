package media

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"testing"
)

// Build a checksummed frame with an opaque payload. Encoding real subframes
// would restrict the payload lengths and header combinations we can exercise.
func checksumTestFrame(number uint64, block, rate byte, body []byte) []byte {
	frame := make([]byte, 4+flacUTF8Len(number))
	frame[0], frame[1], frame[2], frame[3] = 0xff, 0xf8, block<<4|rate, 0x18
	encodeFLACUTF8(frame[4:], number)
	switch block {
	case 6:
		frame = append(frame, 199)
	case 7:
		frame = binary.BigEndian.AppendUint16(frame, 4095)
	}
	switch rate {
	case 12:
		frame = append(frame, 48)
	case 13:
		frame = binary.BigEndian.AppendUint16(frame, 44101)
	case 14:
		frame = binary.BigEndian.AppendUint16(frame, 19200)
	}
	frame = append(frame, flacCRC8(frame))
	frame = append(frame, body...)
	return binary.BigEndian.AppendUint16(frame, flacCRC16(frame))
}

func TestRewriteFLACFrameChecksumMatchesFullScan(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(52, 87))
	payload := make([]byte, 1<<17+1)
	for i := range payload {
		payload[i] = byte(rng.Uint32())
	}
	numbers := []uint64{0, 127, 128, 2047, 2048, 65535, 65536, 1<<21 - 1, 1 << 21, 1<<26 - 1, 1 << 26, 1<<31 - 1}
	lengths := []int{0, 1, 2, 15, 16, 17, 255, 256, 257, 4095, 4096, 4097, 16383, 16384, 16385, 65535, 65536, 65537, len(payload)}
	for range 36 {
		lengths = append(lengths, rng.IntN(len(payload)))
	}
	var scratch []byte
	for _, block := range []byte{12, 6, 7} {
		for _, rate := range []byte{9, 12, 13, 14} {
			for i, n := range lengths {
				oldNum, newNum := numbers[i%len(numbers)], numbers[(i+1)%len(numbers)]
				if (i/len(numbers))%2 != 0 {
					oldNum, newNum = newNum, oldNum
				}
				frame := checksumTestFrame(oldNum, block, rate, payload[:n])
				want := checksumTestFrame(newNum, block, rate, payload[:n])
				got, err := rewriteFLACFrameNumber(frame, oldNum, newNum, scratch)
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("block=%d rate=%d len=%d number=%d->%d: full scan mismatch (%v)", block, rate, n, oldNum, newNum, err)
				}
				scratch = got[:0]
			}
		}
	}
}

func BenchmarkRewriteFLACFrameNumber(b *testing.B) {
	for _, size := range []int{15 << 10, 30 << 10} {
		b.Run(fmt.Sprintf("%dKiB", size>>10), func(b *testing.B) {
			frame := checksumTestFrame(127, 7, 13, make([]byte, size))
			scratch := make([]byte, 0, len(frame)+6)
			b.ReportAllocs()
			b.SetBytes(int64(size))
			for b.Loop() {
				if _, err := rewriteFLACFrameNumber(frame, 127, 2048, scratch); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
