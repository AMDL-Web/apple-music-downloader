package flacenc

import (
	"crypto/md5"
	"testing"

	flacpcm "github.com/tphakala/go-flac/pcm"
)

func BenchmarkEncodeFrameAndMD5(b *testing.B) {
	const blockSize = 4096
	for _, tc := range []struct {
		name  string
		sr    int
		bps   int
		level int
	}{
		{"24bit_48k_L5", 48000, 24, 5},
		{"16bit_44k1_L5", 44100, 16, 5},
		{"24bit_48k_L8", 48000, 24, 8},
		{"24bit_48k_L0", 48000, 24, 0},
	} {
		chans := synthMusic(blockSize, 2, tc.bps, 2026)
		bpsBytes := tc.bps / 8
		pcmBytes := blockSize * 2 * bpsBytes

		b.Run(tc.name+"/flacenc_planar", func(b *testing.B) {
			enc, err := NewFrameEncoder(Config{SampleRate: tc.sr, BitDepth: tc.bps, Channels: 2, CompressionLevel: tc.level})
			if err != nil {
				b.Fatal(err)
			}
			var pm PlanarMD5
			pm.Reset()
			dst := make([]byte, 0, pcmBytes+128)
			b.SetBytes(int64(pcmBytes))
			b.ReportAllocs()
			b.ResetTimer()
			var fn uint64
			for b.Loop() {
				pm.WritePlanar(chans, blockSize, bpsBytes)
				out, err := enc.EncodePlanar(chans, blockSize, fn, dst[:0])
				if err != nil {
					b.Fatal(err)
				}
				dst = out
				fn++
			}
		})

		b.Run(tc.name+"/goflac_interleaved", func(b *testing.B) {
			enc, err := flacpcm.NewFrameEncoder(flacpcm.Config{
				SampleRate: tc.sr, BitDepth: tc.bps, Channels: 2, CompressionLevel: tc.level, SkipMD5: true,
			})
			if err != nil {
				b.Fatal(err)
			}
			h := md5.New()
			pcm := make([]byte, pcmBytes)
			b.SetBytes(int64(pcmBytes))
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				PackInterleavedLE(pcm, chans, blockSize, bpsBytes)
				h.Write(pcm)
				if _, err := enc.Write(pcm, func([]byte, int) error { return nil }); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
