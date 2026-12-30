package media

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func BenchmarkTranscodeALACToFLAC24Bit48k(b *testing.B) {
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
	b.ResetTimer()
	for b.Loop() {
		if _, err := transcodeALACToFLAC(context.Background(), alacPath, dstPath, 5, tags, nil); err != nil {
			b.Fatal(err)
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
	packets := make([][]byte, flacBatchChunkPackets)
	for i := range packets {
		packets[i] = buildTestALACEscapePacket(flacEncoderBlockSize, 24, i*flacEncoderBlockSize, false)
	}
	dir := b.TempDir()
	var tracks [4]flacStreamConfig
	for i := range tracks {
		tracks[i] = flacStreamConfig{
			dstPath:    filepath.Join(dir, fmt.Sprintf("track-%d.flac", i)),
			alacParams: ammp4.ALACParams{MaxSamplesPerFrame: flacEncoderBlockSize, Channels: 2, SampleSize: 24, SampleRate: 48000},
			sampleRate: 48000, compressionLevel: 5, measureReplayGain: true, estSeconds: 33,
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
				if res, err := w.Finalize(); err != nil || res.Loudness == nil {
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
	packInterleavedLE(pcm, samples, []int{0, 1}, flacEncoderBlockSize, 3)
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
