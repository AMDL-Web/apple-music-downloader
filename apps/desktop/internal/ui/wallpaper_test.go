package ui

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/png"
	"testing"

	"amdl/internal/themes"
)

func syntheticWallpaperPNGHeader(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.WriteString("\x89PNG\r\n\x1a\n")
	writeChunk := func(typ string, data []byte) {
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))
		buf.Write(lenBuf[:])
		buf.WriteString(typ)
		buf.Write(data)
		crc := crc32.NewIEEE()
		_, _ = crc.Write([]byte(typ))
		_, _ = crc.Write(data)
		var crcBuf [4]byte
		binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
		buf.Write(crcBuf[:])
	}
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8
	ihdr[9] = 2
	writeChunk("IHDR", ihdr[:])
	writeChunk("IEND", nil)
	return buf.Bytes()
}

func TestDecodeWallpaperRejectsExcessiveDimensionsBeforeDecode(t *testing.T) {
	t.Parallel()

	var wideBuf bytes.Buffer
	if err := png.Encode(&wideBuf, image.NewRGBA(image.Rect(0, 0, 8500, 16))); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		raw  []byte
	}{
		{name: "real 8500x16 PNG", raw: wideBuf.Bytes()},
		{name: "synthetic 20000x20000 bomb", raw: syntheticWallpaperPNGHeader(20000, 20000)},
		{name: "synthetic 7000x7000 exceeds total pixels", raw: syntheticWallpaperPNGHeader(7000, 7000)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if ent, err := decodeWallpaperEntryGo(tc.raw, true); !errors.Is(err, themes.ErrTooLarge) {
				t.Fatalf("decodeWallpaperEntryGo(%s) = (%+v, %v), want themes.ErrTooLarge", tc.name, ent, err)
			}
			if bmp, err := decodeWallpaperFullGo(tc.raw); !errors.Is(err, themes.ErrTooLarge) {
				t.Fatalf("decodeWallpaperFullGo(%s) = (%+v, %v), want themes.ErrTooLarge", tc.name, bmp, err)
			}
		})
	}
}
