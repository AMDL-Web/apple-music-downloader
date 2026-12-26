package cloudprobe

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image/png"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
)

func FuzzAudioFLAC(f *testing.F) {
	pic := makeFLACPictureBlock(3, "image/png", "", makeTestPNG(4, 4))
	vc := makeFLACVorbisBlock("amdl", []string{
		"TITLE=Song",
		"ARTIST=Artist",
		"TRACKNUMBER=1/10",
		"METADATA_BLOCK_PICTURE=" + base64.StdEncoding.EncodeToString(pic),
	})
	f.Add(buildFLAC([]flacBlock{
		{typ: 0, payload: makeFLACStreamInfo(44100, 2, 16, 44100*3)},
		{typ: 4, payload: vc},
		{typ: 6, payload: pic},
	}, append([]byte{0xFF, 0xF8}, make([]byte, 256)...)))
	f.Add([]byte("fLaC\x80\xff\xff\xff"))
	f.Add([]byte("fLaC\x00\x00\x00\x22" + string(make([]byte, 34)) + "\xff\x00\x00\x00\xff\xf8"))

	f.Fuzz(func(t *testing.T, data []byte) {
		req, err := Audio("fuzz.flac", data, nil)
		if err != nil {
			return
		}
		m := req.Metadata
		if m.Format != cloudlibrary.FormatFLAC || m.AudioCodec != cloudlibrary.CodecFLAC {
			t.Fatalf("unexpected format/codec: %+v", m)
		}
		if m.SampleRate <= 0 || m.DurationMS <= 0 || m.BitRateKbps < 1 {
			t.Fatalf("invalid FLAC stats: %+v", m)
		}
		if req.StrictAppleMP4Padding {
			t.Fatal("FLAC must not enable StrictAppleMP4Padding")
		}
	})
}

func FuzzAudioMP3(f *testing.F) {
	// ID3v2.3 + Xing
	v23 := append([]byte("ID3\x03\x00\x00\x00\x00\x00\x10TIT2\x00\x00\x00\x06\x00\x00\x03Title"), make([]byte, 834)...)
	copy(v23[26:], "\xff\xfb\x90\x00")
	copy(v23[26+36:], "Xing")
	binary.BigEndian.PutUint32(v23[26+40:], 1)
	binary.BigEndian.PutUint32(v23[26+44:], 100)
	f.Add(v23)

	// ID3v2.4 + extended header + unsync + VBRI
	v24 := append([]byte("ID3\x04\x00\xc0\x00\x00\x00\x12\x00\x00\x00\x06\x01\x00APIC\x00\x00\x00\x02\x00\x02\xff\x00"), make([]byte, 500)...)
	copy(v24[28:], "\xff\xfb\x90\x00")
	copy(v24[28+36:], "VBRI")
	binary.BigEndian.PutUint32(v24[28+50:], 50)
	f.Add(v24)

	// Raw MPEG-2.5 mono + ID3v1 tail
	raw := make([]byte, 288+128)
	copy(raw, []byte{0xFF, 0xE3, 0x48, 0xC0})
	copy(raw[288:], "TAG")
	f.Add(raw)

	f.Add([]byte("ID3\x03\x00\x40\x00\x00\x00\x04\xff\xff\xff\xff"))
	f.Add([]byte("ID3\x04\x00\x00\x7f\x7f\x7f\x7f"))

	f.Fuzz(func(t *testing.T, data []byte) {
		req, err := Audio("fuzz.mp3", data, nil)
		if err != nil {
			return
		}
		m := req.Metadata
		if m.Format != cloudlibrary.FormatMP3 || m.AudioCodec != cloudlibrary.CodecMP3 {
			t.Fatalf("unexpected format/codec: %+v", m)
		}
		if m.SampleRate <= 0 || m.DurationMS <= 0 || m.BitRateKbps < 1 {
			t.Fatalf("invalid MP3 stats: %+v", m)
		}
		if req.StrictAppleMP4Padding {
			t.Fatal("MP3 must not enable StrictAppleMP4Padding")
		}
	})
}

func FuzzAudioM4A(f *testing.F) {
	f.Add(buildMinimalM4A("alac", 44100, 44100*5, 44100*5, false))
	f.Add(buildMinimalM4A("mp4a", 48000, 0, 48000*12, true))
	f.Add(buildMinimalM4A("ec-3", 48000, 48000, 48000, false))
	f.Add([]byte("\x00\x00\x00\x00moov\x00\x00\x00\x01mvhd\xff\xff\xff\xff\xff\xff\xff\xff"))

	f.Fuzz(func(t *testing.T, data []byte) {
		// Cap per-input size to avoid quadratic fuzz allocations in upstream parsers.
		if len(data) > 256<<10 {
			return
		}
		_, _ = SupportedMP4(bytes.NewReader(data), int64(len(data)))

		req, err := Audio("fuzz.m4a", data, nil)
		if err != nil {
			return
		}
		m := req.Metadata
		if m.Format != cloudlibrary.FormatM4A {
			t.Fatalf("unexpected format: %+v", m)
		}
		if m.AudioCodec != cloudlibrary.CodecAAC && m.AudioCodec != cloudlibrary.CodecALAC {
			t.Fatalf("unexpected M4A codec: %d", m.AudioCodec)
		}
		if m.SampleRate <= 0 || m.DurationMS <= 0 || m.BitRateKbps < 1 {
			t.Fatalf("invalid M4A stats: %+v", m)
		}
	})
}

func FuzzNormalizeArtwork(f *testing.F) {
	f.Add(makeTestPNG(16, 8))
	f.Add(makeTestJPEG(24, 24))
	f.Add(makeTestPNG(1, 1))
	bomb := makeTestPNG(1, 1)
	binary.BigEndian.PutUint32(bomb[16:20], 65535)
	binary.BigEndian.PutUint32(bomb[20:24], 65535)
	f.Add(bomb)
	f.Add([]byte{})
	f.Add([]byte("GIF89a\x01\x00\x01\x00"))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 256<<10 {
			return
		}
		out, err := NormalizeArtwork(data)
		if err != nil {
			return
		}
		if len(data) == 0 {
			if out != nil {
				t.Fatalf("NormalizeArtwork(empty) = %d bytes, want nil", len(out))
			}
			return
		}
		cfg, err := png.DecodeConfig(bytes.NewReader(out))
		if err != nil {
			t.Fatalf("NormalizeArtwork output is not valid PNG: %v", err)
		}
		if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxArtworkDimension || cfg.Height > MaxArtworkDimension {
			t.Fatalf("normalized dimensions out of bounds: %dx%d", cfg.Width, cfg.Height)
		}
		// Idempotency: normalizing already-normalized PNG preserves exact dimensions.
		out2, err := NormalizeArtwork(out)
		if err != nil {
			t.Fatalf("second NormalizeArtwork failed: %v", err)
		}
		cfg2, err := png.DecodeConfig(bytes.NewReader(out2))
		if err != nil || cfg2.Width != cfg.Width || cfg2.Height != cfg.Height {
			t.Fatalf("NormalizeArtwork not idempotent: %dx%d -> %dx%d (err=%v)", cfg.Width, cfg.Height, cfg2.Width, cfg2.Height, err)
		}
	})
}
