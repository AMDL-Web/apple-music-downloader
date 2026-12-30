package media

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"reflect"
	"testing"

	flacpcm "github.com/tphakala/go-flac/pcm"
)

func FuzzVorbisCommentRoundTrip(f *testing.F) {
	valid, err := encodeVorbisCommentPayload("amdl", []flacTag{
		{Key: "TITLE", Value: "Hello 世界"},
		{Key: "ARTISTS", Value: "Alice"},
		{Key: "ARTISTS", Value: "Bob"},
		{Key: "LYRICS", Value: "[00:01.00]Line 1\n[00:02.50]Line 2"},
	})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(valid, "amdl", "TITLE", "Song", "ARTIST", "Band")
	// Malformed payload claiming 1<<20 entries in 12 bytes (allocation bomb test).
	var bomb [12]byte
	binary.LittleEndian.PutUint32(bomb[4:8], 1<<20)
	f.Add(bomb[:], "", "INVALID=KEY", "v", "GENRE", "Jazz")
	f.Add([]byte{0xff, 0xff, 0xff, 0x7f, 0, 0, 0, 0}, "vendor", "K", "V", "", "")

	f.Fuzz(func(t *testing.T, raw []byte, vendor, k1, v1, k2, v2 string) {
		if len(raw) > 128<<10 {
			raw = raw[:128<<10]
		}
		// 1. Parse arbitrary raw bytes; must never panic or explode allocations.
		parsedVendor, parsedTags, err := parseVorbisCommentPayload(raw)
		if err == nil {
			allValidKeys := true
			for _, tag := range parsedTags {
				if !isValidVorbisCommentFieldName(tag.Key) {
					allValidKeys = false
					break
				}
			}
			if allValidKeys {
				reencoded, encErr := encodeVorbisCommentPayload(parsedVendor, parsedTags)
				if encErr == nil {
					v2Out, tags2, err2 := parseVorbisCommentPayload(reencoded)
					if err2 != nil {
						t.Fatalf("re-parse encoded Vorbis Comment failed: %v", err2)
					}
					wantVendor := parsedVendor
					if wantVendor == "" {
						wantVendor = flacVendorString
					}
					if v2Out != wantVendor {
						t.Fatalf("vendor roundtrip: got %q, want %q", v2Out, wantVendor)
					}
					if len(parsedTags) == 0 && len(tags2) == 0 {
						// both empty
					} else if !reflect.DeepEqual(tags2, parsedTags) {
						t.Fatalf("tags roundtrip mismatch: got %+v, want %+v", tags2, parsedTags)
					}
				}
			}
		}

		// 2. Structured encode -> parse roundtrip invariant.
		if len(vendor) > 4096 || len(k1) > 1024 || len(v1) > 4096 || len(k2) > 1024 || len(v2) > 4096 {
			return
		}
		inputTags := []flacTag{{Key: k1, Value: v1}, {Key: k2, Value: v2}}
		enc, encErr := encodeVorbisCommentPayload(vendor, inputTags)
		validKeys := isValidVorbisCommentFieldName(k1) && isValidVorbisCommentFieldName(k2)
		if !validKeys {
			if encErr == nil {
				t.Fatalf("encodeVorbisCommentPayload accepted invalid key(s): %q, %q", k1, k2)
			}
			return
		}
		if encErr != nil {
			t.Fatalf("encodeVorbisCommentPayload rejected valid keys: %v", encErr)
		}
		gotVendor, gotTags, parseErr := parseVorbisCommentPayload(enc)
		if parseErr != nil {
			t.Fatalf("parseVorbisCommentPayload failed on freshly encoded payload: %v", parseErr)
		}
		wantVendor := vendor
		if wantVendor == "" {
			wantVendor = flacVendorString
		}
		if gotVendor != wantVendor || !reflect.DeepEqual(gotTags, inputTags) {
			t.Fatalf("structured roundtrip mismatch: (%q, %+v) vs (%q, %+v)", gotVendor, gotTags, wantVendor, inputTags)
		}
	})
}

func FuzzEncodeFLACPicturePayload(f *testing.F) {
	encodePNG := func(img image.Image) []byte {
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			f.Fatal(err)
		}
		return b.Bytes()
	}
	var jpgBuf bytes.Buffer
	if err := jpeg.Encode(&jpgBuf, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		f.Fatal(err)
	}
	f.Add(jpgBuf.Bytes())
	f.Add(encodePNG(image.NewRGBA(image.Rect(0, 0, 4, 4))))
	f.Add(encodePNG(image.NewGray(image.Rect(0, 0, 4, 4))))
	f.Add(encodePNG(image.NewGray16(image.Rect(0, 0, 4, 4))))
	f.Add(encodePNG(image.NewPaletted(image.Rect(0, 0, 4, 4), color.Palette{color.Black, color.White})))
	f.Add([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13, 'I', 'H', 'D', 'R'})
	f.Add([]byte("GIF89a\x01\x00\x01\x00"))
	f.Add([]byte("BM\x00\x00"))
	f.Add([]byte{})

	f.Fuzz(func(t *testing.T, cover []byte) {
		if len(cover) > 256<<10 {
			cover = cover[:256<<10]
		}
		payload, oversized, err := encodeFLACPicturePayload(cover)
		if err != nil {
			t.Fatalf("encodeFLACPicturePayload unexpected err: %v", err)
		}
		if oversized {
			if len(payload) != 0 {
				t.Fatal("oversized picture returned non-empty payload")
			}
			return
		}
		if len(payload) == 0 {
			return
		}
		if len(payload) > flacMaxMetadataBlockBytes {
			t.Fatalf("payload len %d exceeds 24-bit limit", len(payload))
		}
		// Decode RFC 9639 §8.8 METADATA_BLOCK_PICTURE header and verify exact cover roundtrip.
		if len(payload) < 32 {
			t.Fatalf("picture payload too short: %d", len(payload))
		}
		picType := binary.BigEndian.Uint32(payload[0:4])
		if picType != flacPictureTypeFrontCover {
			t.Fatalf("picture type = %d, want %d", picType, flacPictureTypeFrontCover)
		}
		mimeLen := int(binary.BigEndian.Uint32(payload[4:8]))
		off := 8 + mimeLen
		if off+4 > len(payload) {
			t.Fatalf("truncated MIME length %d", mimeLen)
		}
		descLen := int(binary.BigEndian.Uint32(payload[off : off+4]))
		off += 4 + descLen + 16
		if off+4 > len(payload) {
			t.Fatalf("truncated picture header at offset %d", off)
		}
		dataLen := int(binary.BigEndian.Uint32(payload[off : off+4]))
		off += 4
		if off+dataLen != len(payload) {
			t.Fatalf("picture data length mismatch: off=%d dataLen=%d total=%d", off, dataLen, len(payload))
		}
		if !bytes.Equal(payload[off:], cover) {
			t.Fatal("embedded picture bytes do not match input cover")
		}
	})
}

func FuzzRewriteFLACFrameNumber(f *testing.F) {
	// Generate real FLAC frames at 44.1 kHz (coded sr=9) and 96 kHz (coded sr=11)
	// plus an uncommon rate 32 kHz (coded sr=7) and 11025 Hz (extended sr code).
	buildRealFrame := func(sr, ch, bd int) []byte {
		enc, err := flacpcm.NewFrameEncoder(flacpcm.Config{
			SampleRate: sr, BitDepth: bd, Channels: ch, CompressionLevel: 0, SkipMD5: true,
		})
		if err != nil {
			f.Fatal(err)
		}
		pcm := make([]byte, 4096*ch*(bd/8))
		var out []byte
		if err := enc.EncodeInterleaved(pcm, func(frame []byte, _ int) error {
			out = append([]byte(nil), frame...)
			return nil
		}); err != nil {
			f.Fatal(err)
		}
		return out
	}
	f.Add(buildRealFrame(44100, 2, 16), uint64(0), uint64(127))
	f.Add(buildRealFrame(44100, 2, 16), uint64(0), uint64(128))
	f.Add(buildRealFrame(96000, 2, 24), uint64(0), uint64(0x1FFFFF))
	f.Add(buildRealFrame(48000, 1, 16), uint64(0), uint64(0x7FFFFFFF))
	f.Add([]byte{0xFF, 0xF8, 0x6C, 0x18, 0x00, 0x10, 0x20, 0x00, 0x00, 0x00}, uint64(0), uint64(500))
	f.Add([]byte{0xFF, 0xF9, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00}, uint64(0), uint64(1))

	f.Fuzz(func(t *testing.T, frame []byte, oldNum, newNum uint64) {
		// RFC 9639 §9.1.5 fixed-blocksize frame numbers are 31-bit unsigned integers.
		oldNum &= 0x7FFFFFFF
		newNum &= 0x7FFFFFFF

		rewritten, err := rewriteFLACFrameNumber(frame, oldNum, newNum, nil)
		if err != nil {
			return
		}
		if oldNum == newNum {
			if !bytes.Equal(rewritten, frame) {
				t.Fatal("rewriteFLACFrameNumber(old==new) mutated frame")
			}
			return
		}
		// Production input comes directly from go-flac. For arbitrary fuzz
		// input, an invalid footer must keep the same checksum error instead
		// of silently blessing damaged payload bytes.
		if len(rewritten) < 8 {
			t.Fatalf("rewritten frame too short: %d", len(rewritten))
		}
		footerError := binary.BigEndian.Uint16(frame[len(frame)-2:]) ^ flacCRC16(frame[:len(frame)-2])
		wantCRC16 := flacCRC16(rewritten[:len(rewritten)-2]) ^ footerError
		gotCRC16 := binary.BigEndian.Uint16(rewritten[len(rewritten)-2:])
		if gotCRC16 != wantCRC16 {
			t.Fatalf("rewritten CRC-16 = %04x, want %04x", gotCRC16, wantCRC16)
		}

		// Verify header CRC-8 at the new header boundary.
		bsCode := rewritten[2] >> 4
		srCode := rewritten[2] & 0x0F
		var extLen int
		switch bsCode {
		case 6:
			extLen++
		case 7:
			extLen += 2
		}
		switch srCode {
		case 12:
			extLen++
		case 13, 14:
			extLen += 2
		}
		crc8Pos := 4 + flacUTF8Len(newNum) + extLen
		if crc8Pos >= len(rewritten)-2 {
			t.Fatalf("invalid crc8Pos %d for frame len %d", crc8Pos, len(rewritten))
		}
		if got, want := rewritten[crc8Pos], flacCRC8(rewritten[:crc8Pos]); got != want {
			t.Fatalf("rewritten CRC-8 = %02x, want %02x", got, want)
		}

		// Rewriting back newNum -> oldNum must restore an identical frame
		// (when the original frame's header CRC-8 and frame CRC-16 were valid).
		origExtEnd := 4 + flacUTF8Len(oldNum) + extLen
		if origExtEnd+3 <= len(frame) &&
			frame[origExtEnd] == flacCRC8(frame[:origExtEnd]) &&
			footerError == 0 {
			var encodedOld [7]byte
			oldLen := encodeFLACUTF8(encodedOld[:], oldNum)
			if bytes.Equal(frame[4:4+oldLen], encodedOld[:oldLen]) {
				restored, err := rewriteFLACFrameNumber(rewritten, newNum, oldNum, nil)
				if err != nil {
					t.Fatalf("reverse rewrite failed: %v", err)
				}
				if !bytes.Equal(restored, frame) {
					t.Fatal("rewriteFLACFrameNumber roundtrip did not restore exact original frame")
				}
			}
		}
	})
}

func FuzzFLACCommentWindow(f *testing.F) {
	// Encode a compact description of metadata blocks after STREAMINFO:
	// each pair of bytes is (blockType % 7, payloadLen).
	f.Add([]byte{4, 20, 1, 64}, uint16(30))
	f.Add([]byte{4, 20, 6, 50, 1, 64}, uint16(40))
	f.Add([]byte{1, 32, 4, 20, 1, 10}, uint16(40))
	f.Add([]byte{4, 20, 4, 30, 1, 64}, uint16(40)) // duplicate VORBIS_COMMENT block!
	f.Add([]byte{4, 20, 6, 10, 4, 15, 1, 64}, uint16(50))

	f.Fuzz(func(t *testing.T, spec []byte, newPayloadLen uint16) {
		if len(spec) < 2 {
			return
		}
		blocks := []flacMetadataBlock{{
			typ:         flacBlockStreamInfo,
			headerStart: 4,
			payloadOff:  8,
			payloadLen:  34,
		}}
		off := int64(42)
		vcIdx := -1
		for i := 0; i+1 < len(spec) && len(blocks) < 16; i += 2 {
			typ := spec[i] % 7
			if typ == flacBlockStreamInfo {
				typ = flacBlockPadding
			}
			plen := int64(spec[i+1])
			if typ == flacBlockVorbisComment && vcIdx < 0 {
				vcIdx = len(blocks)
			}
			blocks = append(blocks, flacMetadataBlock{
				typ:         typ,
				headerStart: off,
				payloadOff:  off + 4,
				payloadLen:  plen,
			})
			off += 4 + plen
		}
		blocks[len(blocks)-1].isLast = true

		window, padding := flacCommentWindow(blocks, vcIdx, int(newPayloadLen))
		if len(window) == 0 {
			return
		}
		if padding != 0 && padding < 4 {
			t.Fatalf("flacCommentWindow returned invalid padding %d", padding)
		}
		// Compute exact rewritten length as rewriteFLACCommentWindow does:
		// opaque blocks (neither PADDING nor VORBIS_COMMENT) + 4 + newPayloadLen + padding.
		first := window[0].headerStart
		last := window[len(window)-1]
		origSpan := last.payloadOff + last.payloadLen - first
		var outLen int64
		for _, b := range window {
			if b.typ != flacBlockPadding && b.typ != flacBlockVorbisComment {
				outLen += 4 + b.payloadLen
			}
		}
		outLen += 4 + int64(newPayloadLen) + padding
		if outLen != origSpan {
			t.Fatalf("flacCommentWindow size invariant violated: origSpan=%d outLen=%d (window=%+v newPayload=%d padding=%d)",
				origSpan, outLen, window, newPayloadLen, padding)
		}
	})
}

func TestParseVorbisCommentPayloadRejectsUnboundedCountAndDuplicateVCWindow(t *testing.T) {
	t.Parallel()

	// 1. A 12-byte payload declaring count=1<<20 must fail cleanly without
	// pre-allocating a 32 MiB slice.
	var bomb [12]byte
	binary.LittleEndian.PutUint32(bomb[4:8], 1<<20)
	if _, _, err := parseVorbisCommentPayload(bomb[:]); err == nil {
		t.Fatal("parseVorbisCommentPayload accepted truncated 1<<20-entry payload")
	}

	// 2. Duplicate VORBIS_COMMENT blocks followed by PADDING must never yield a
	// window whose rewritten byte count mismatches origSpan.
	blocks := []flacMetadataBlock{
		{typ: flacBlockStreamInfo, headerStart: 4, payloadOff: 8, payloadLen: 34},
		{typ: flacBlockVorbisComment, headerStart: 42, payloadOff: 46, payloadLen: 20},
		{typ: flacBlockVorbisComment, headerStart: 66, payloadOff: 70, payloadLen: 30},
		{typ: flacBlockPadding, isLast: true, headerStart: 100, payloadOff: 104, payloadLen: 64},
	}
	if win, pad := flacCommentWindow(blocks, 1, 40); len(win) > 0 {
		first := win[0].headerStart
		last := win[len(win)-1]
		origSpan := last.payloadOff + last.payloadLen - first
		var outLen int64
		for _, b := range win {
			if b.typ != flacBlockPadding && b.typ != flacBlockVorbisComment {
				outLen += 4 + b.payloadLen
			}
		}
		outLen += 4 + 40 + pad
		if outLen != origSpan {
			t.Fatalf("duplicate VORBIS_COMMENT window invariant broken: origSpan=%d outLen=%d", origSpan, outLen)
		}
	}
}
