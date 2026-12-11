package upgrade

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func writeBenchWAV24(path string, sampleRate, channels, frames int) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	dataSize := frames * channels * 3
	var hdr [44]byte
	copy(hdr[0:4], "RIFF")
	binary.LittleEndian.PutUint32(hdr[4:8], uint32(36+dataSize))
	copy(hdr[8:12], "WAVE")
	copy(hdr[12:16], "fmt ")
	binary.LittleEndian.PutUint32(hdr[16:20], 16)
	binary.LittleEndian.PutUint16(hdr[20:22], 1)
	binary.LittleEndian.PutUint16(hdr[22:24], uint16(channels))
	binary.LittleEndian.PutUint32(hdr[24:28], uint32(sampleRate))
	binary.LittleEndian.PutUint32(hdr[28:32], uint32(sampleRate*channels*3))
	binary.LittleEndian.PutUint16(hdr[32:34], uint16(channels*3))
	binary.LittleEndian.PutUint16(hdr[34:36], 24)
	copy(hdr[36:40], "data")
	binary.LittleEndian.PutUint32(hdr[40:44], uint32(dataSize))
	if _, err := f.Write(hdr[:]); err != nil {
		return err
	}
	buf := make([]byte, dataSize)
	var rng uint32 = 0x12345678
	off := 0
	for i := range frames {
		rng = rng*1664525 + 1013904223
		noise := int32(int16(rng>>16)) << 4
		base := int32((i*7919)&0x7FFF) << 7
		l := base + noise
		r := -base/2 + (noise >> 1)
		buf[off] = byte(l)
		buf[off+1] = byte(l >> 8)
		buf[off+2] = byte(l >> 16)
		buf[off+3] = byte(r)
		buf[off+4] = byte(r >> 8)
		buf[off+5] = byte(r >> 16)
		off += 6
	}
	_, err = f.Write(buf)
	return err
}

func BenchmarkALACToFLACToolBatch8Tracks(b *testing.B) {
	ffmpegPath, err := exec.LookPath("ffmpeg")
	if err != nil {
		b.Skip("ffmpeg not found on PATH")
	}
	tmplDir := b.TempDir()
	wavPath := filepath.Join(tmplDir, "src.wav")
	alacTmpl := filepath.Join(tmplDir, "tmpl.m4a")
	if err := writeBenchWAV24(wavPath, 48000, 2, 48000*20); err != nil {
		b.Fatal(err)
	}
	if out, err := exec.Command(ffmpegPath, "-v", "error", "-y", "-i", wavPath, "-c:a", "alac", alacTmpl).CombinedOutput(); err != nil {
		b.Fatalf("ffmpeg alac: %v (%s)", err, string(out))
	}
	alacData, err := os.ReadFile(alacTmpl)
	if err != nil {
		b.Fatal(err)
	}

	const nTracks = 8
	b.SetBytes(int64(len(alacData) * nTracks))
	b.ResetTimer()
	for b.Loop() {
		b.StopTimer()
		runDir := b.TempDir()
		for i := range nTracks {
			p := filepath.Join(runDir, fmt.Sprintf("%02d. Track.m4a", i+1))
			if err := os.WriteFile(p, alacData, 0o600); err != nil {
				b.Fatal(err)
			}
		}
		tool := &ALACToFLACTool{
			DownloadsDir: func() string { return runDir },
		}
		b.StartTimer()
		sum, err := tool.Run(context.Background(), Options{Scope: ScopeDir, PreserveModTime: BoolPtr(true), CompressionLevel: IntPtr(5)}, nil)
		if err != nil {
			b.Fatal(err)
		}
		if sum.Migrated != nTracks {
			b.Fatalf("migrated = %d, want %d", sum.Migrated, nTracks)
		}
	}
}
