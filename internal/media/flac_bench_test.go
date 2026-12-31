package media

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"amdl/internal/flacenc"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func BenchmarkTranscodeALACToFLAC24Bit48k(b *testing.B) {
	benchmarkTranscodeALACToFLAC24Bit48k(b, false)
}

func BenchmarkTranscodeALACToFLAC24Bit48kWithReplayGain(b *testing.B) {
	benchmarkTranscodeALACToFLAC24Bit48k(b, true)
}

func benchmarkTranscodeALACToFLAC24Bit48k(b *testing.B, measureRG bool) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		b.Skip("ffmpeg not found on PATH")
	}
	dir := b.TempDir()
	wavPath := filepath.Join(dir, "src.wav")
	alacPath := filepath.Join(dir, "src.m4a")
	// 30s stereo 24-bit / 48 kHz realistic complex waveform (harmonics + noise)
	const frames = 48000 * 30
	pcm := [][]int32{make([]int32, frames), make([]int32, frames)}
	var rng uint32 = 0x12345678
	for i := range frames {
		rng = rng*1664525 + 1013904223
		noise := int32(int16(rng>>16)) << 4
		base := int32((i*7919)&0x7FFF) << 7
		pcm[0][i] = base + noise
		pcm[1][i] = -base/2 + (noise >> 1)
	}
	if err := writeFLACTestWAV(wavPath, 48000, 2, 24, pcm); err != nil {
		b.Fatal(err)
	}
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", alacPath).CombinedOutput(); err != nil {
		b.Fatalf("ffmpeg alac: %v (%s)", err, string(out))
	}
	st, err := os.Stat(alacPath)
	if err != nil {
		b.Fatal(err)
	}
	dstPath := filepath.Join(dir, "out.flac")
	tags := []flacTag{{Key: "TITLE", Value: "Bench Track"}, {Key: "ARTIST", Value: "Bench Artist"}}
	b.SetBytes(st.Size())
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res, err := transcodeALACToFLACWithOptions(context.Background(), alacPath, nil, dstPath, 5, tags, nil, measureRG)
		if err != nil || (measureRG && res.Loudness == nil) {
			b.Fatalf("transcode failed or missing loudness: %v", err)
		}
	}
}

// Include construction and close on every iteration to measure reuse across
// tracks. A full wave and a short tail exercise both incremental and one-shot
// encoding, with a fixed input independent of FFmpeg and disk read buffering.
func BenchmarkFLACStreamReplayGain(b *testing.B) {
	const full = 32
	packets := make([][]byte, full+1)
	for i := range full {
		packets[i] = buildTestALACEscapePacket(flacEncoderBlockSize, 24, i*flacEncoderBlockSize, false)
	}
	packets[full] = buildTestALACEscapePacket(1234, 24, 123, false)
	cfg := flacStreamConfig{
		dstPath:    filepath.Join(b.TempDir(), "track.flac"),
		alacParams: ammp4.ALACParams{MaxSamplesPerFrame: flacEncoderBlockSize, Channels: 2, SampleSize: 24, SampleRate: 48000},
		sampleRate: 48000, compressionLevel: 5, measureReplayGain: true, estSeconds: 3,
	}
	for _, workers := range []int{1, 4} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				w, err := newFLACStreamWriter(cfg)
				if err != nil {
					b.Fatal(err)
				}
				if err := w.WriteALACPackets(b.Context(), packets, 0, workers); err != nil {
					w.Abort()
					b.Fatal(err)
				}
				if res, err := w.Finalize(); err != nil || res.Loudness == nil {
					w.Abort()
					b.Fatalf("missing loudness or failed encode: %v", err)
				}
			}
		})
	}
}

// Four tracks share immutable input, but own their output files and encoders.
// Repeat full waves so the scheduler sees both overlap and the last track.
func BenchmarkConcurrentFLACStreams(b *testing.B) {
	benchmarkConcurrentFLACStreams(b, true)
}

func BenchmarkConcurrentFLACStreamsNoReplayGain(b *testing.B) {
	benchmarkConcurrentFLACStreams(b, false)
}

func benchmarkConcurrentFLACStreams(b *testing.B, measureRG bool) {
	packets := make([][]byte, flacBatchChunkPackets)
	for i := range packets {
		packets[i] = buildTestALACEscapePacket(flacEncoderBlockSize, 24, i*flacEncoderBlockSize, false)
	}
	dir := b.TempDir()
	var tracks [4]flacStreamConfig
	for i := range tracks {
		tracks[i] = flacStreamConfig{
			dstPath:           filepath.Join(dir, fmt.Sprintf("track-%d.flac", i)),
			alacParams:        ammp4.ALACParams{MaxSamplesPerFrame: flacEncoderBlockSize, Channels: 2, SampleSize: 24, SampleRate: 48000},
			sampleRate:        48000,
			compressionLevel:  5,
			measureReplayGain: measureRG,
			estSeconds:        33,
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		var wg sync.WaitGroup
		for _, cfg := range tracks {
			wg.Go(func() {
				w, err := newFLACStreamWriter(cfg)
				if err != nil {
					b.Error(err)
					return
				}
				defer w.Abort()
				for i := range 3 {
					if err := w.WriteALACPackets(b.Context(), packets, i*len(packets), 0); err != nil {
						b.Error(err)
						return
					}
				}
				if res, err := w.Finalize(); err != nil || (measureRG && res.Loudness == nil) {
					b.Errorf("missing loudness or failed encode: %v", err)
				}
			})
		}
		wg.Wait()
	}
}

func BenchmarkFLACLoudnessInput(b *testing.B) {
	samples := synthFLACTestPCM(flacEncoderBlockSize, 2, 24)
	pcm := make([]byte, flacEncoderBlockSize*6)
	flacenc.PackInterleavedLE(pcm, samples, flacEncoderBlockSize, 3)
	for _, mode := range []string{"interleaved", "planar"} {
		b.Run(mode, func(b *testing.B) {
			m, err := newLoudnessMeter(48000, 2, 24)
			if err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			for b.Loop() {
				if mode == "planar" {
					m.WritePlanar(samples, flacEncoderBlockSize)
				} else {
					m.WriteInterleavedLE(pcm)
				}
			}
		})
	}
}

func BenchmarkLoudnessMeterWritePlanar(b *testing.B) {
	var pair [2][]int32
	chans := pair[:]
	for _, sr := range []int{48000, 192000} {
		// 1 second of 24-bit stereo audio fed in 4096-sample ALAC packets.
		samples := synthFLACTestPCM(sr, 2, 24)
		b.Run(fmt.Sprintf("%dkHz-24b-stereo/simd", sr/1000), func(b *testing.B) {
			m, err := newLoudnessMeter(sr, 2, 24)
			if err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(sr) * 2 * 4)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				for off := 0; off < sr; off += flacEncoderBlockSize {
					n := min(flacEncoderBlockSize, sr-off)
					pair[0] = samples[0][off : off+n]
					pair[1] = samples[1][off : off+n]
					m.WritePlanar(chans, n)
				}
			}
		})
		b.Run(fmt.Sprintf("%dkHz-24b-stereo/scalar_ref", sr/1000), func(b *testing.B) {
			b.SetBytes(int64(sr) * 2 * 4)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_, _ = measureLoudnessScalarRef(sr, 2, 24, samples, sr)
			}
		})
	}
}
