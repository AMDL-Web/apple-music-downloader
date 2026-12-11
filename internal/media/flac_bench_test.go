package media

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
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
