package cloudprobe

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
)

func makeTestPNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 200, G: 100, B: 50, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

func makeTestJPEG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 50, G: 120, B: 220, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 80}); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

type flacBlock struct {
	typ     byte
	payload []byte
}

func makeFLACStreamInfo(sampleRate, channels, bps int, totalSamples uint64) []byte {
	var body [34]byte
	binary.BigEndian.PutUint16(body[0:2], 4096)
	binary.BigEndian.PutUint16(body[2:4], 4096)
	packed := (uint64(sampleRate&0xFFFFF) << 44) |
		(uint64((channels-1)&0x7) << 41) |
		(uint64((bps-1)&0x1F) << 36) |
		(totalSamples & 0xFFFFFFFFF)
	binary.BigEndian.PutUint64(body[10:18], packed)
	return body[:]
}

func makeFLACPictureBlock(kind uint32, mime, desc string, img []byte) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.BigEndian, kind)
	_ = binary.Write(&b, binary.BigEndian, uint32(len(mime)))
	b.WriteString(mime)
	_ = binary.Write(&b, binary.BigEndian, uint32(len(desc)))
	b.WriteString(desc)
	b.Write(make([]byte, 16))
	_ = binary.Write(&b, binary.BigEndian, uint32(len(img)))
	b.Write(img)
	return b.Bytes()
}

func makeFLACVorbisBlock(vendor string, entries []string) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(vendor)))
	b.WriteString(vendor)
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(entries)))
	for _, e := range entries {
		_ = binary.Write(&b, binary.LittleEndian, uint32(len(e)))
		b.WriteString(e)
	}
	return b.Bytes()
}

func buildFLAC(blocks []flacBlock, audio []byte) []byte {
	var b bytes.Buffer
	b.WriteString("fLaC")
	for i, blk := range blocks {
		var hdr [4]byte
		hdr[0] = blk.typ & 0x7f
		if i == len(blocks)-1 {
			hdr[0] |= 0x80
		}
		n := len(blk.payload)
		hdr[1] = byte(n >> 16)
		hdr[2] = byte(n >> 8)
		hdr[3] = byte(n)
		b.Write(hdr[:])
		b.Write(blk.payload)
	}
	b.Write(audio)
	return b.Bytes()
}

func buildMinimalM4A(codec string, sampleRate uint32, mvhdDur, mdhdDur uint32, v1 bool) []byte {
	box := func(typ string, payload []byte) []byte {
		out := make([]byte, 8+len(payload))
		binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
		copy(out[4:8], typ)
		copy(out[8:], payload)
		return out
	}
	fullBox := func(typ string, ver byte, payload []byte) []byte {
		p := make([]byte, 4+len(payload))
		p[0] = ver
		copy(p[4:], payload)
		return box(typ, p)
	}

	ftyp := box("ftyp", []byte("M4A \x00\x00\x00\x00M4A mp42isom"))

	entry := make([]byte, 28)
	binary.BigEndian.PutUint16(entry[6:8], 1)
	binary.BigEndian.PutUint16(entry[16:18], 2)
	binary.BigEndian.PutUint16(entry[18:20], 16)
	binary.BigEndian.PutUint32(entry[24:28], sampleRate<<16)
	if codec == "alac" {
		cookie := make([]byte, 24)
		binary.BigEndian.PutUint32(cookie[0:4], 4096)
		cookie[5] = 16
		cookie[9] = 2
		binary.BigEndian.PutUint32(cookie[20:24], sampleRate)
		entry = append(entry, fullBox("alac", 0, cookie)...)
	}
	stsdBody := make([]byte, 4)
	binary.BigEndian.PutUint32(stsdBody, 1)
	stsd := fullBox("stsd", 0, append(stsdBody, box(codec, entry)...))

	stts := fullBox("stts", 0, []byte{0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0x04, 0x00})
	stsc := fullBox("stsc", 0, []byte{0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0, 1})
	stsz := fullBox("stsz", 0, []byte{0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 16})
	mdatBody := bytes.Repeat([]byte{0xAA}, 16)

	var mvhd []byte
	if v1 {
		body := make([]byte, 108)
		binary.BigEndian.PutUint32(body[16:20], sampleRate)
		binary.BigEndian.PutUint64(body[20:28], uint64(mvhdDur))
		mvhd = fullBox("mvhd", 1, body)
	} else {
		body := make([]byte, 96)
		binary.BigEndian.PutUint32(body[8:12], sampleRate)
		binary.BigEndian.PutUint32(body[12:16], mvhdDur)
		mvhd = fullBox("mvhd", 0, body)
	}

	mdhdBody := make([]byte, 20)
	binary.BigEndian.PutUint32(mdhdBody[8:12], sampleRate)
	binary.BigEndian.PutUint32(mdhdBody[12:16], mdhdDur)
	mdhd := fullBox("mdhd", 0, mdhdBody)
	hdlr := fullBox("hdlr", 0, append([]byte{0, 0, 0, 0, 's', 'o', 'u', 'n'}, make([]byte, 13)...))

	buildMoov := func(mdatOff uint32) []byte {
		stcoBody := make([]byte, 8)
		binary.BigEndian.PutUint32(stcoBody[0:4], 1)
		binary.BigEndian.PutUint32(stcoBody[4:8], mdatOff)
		stco := fullBox("stco", 0, stcoBody)
		stbl := box("stbl", append(append(append(append(stsd, stts...), stsc...), stsz...), stco...))
		smhd := fullBox("smhd", 0, make([]byte, 4))
		minf := box("minf", append(smhd, stbl...))
		mdia := box("mdia", append(append(mdhd, hdlr...), minf...))
		trak := box("trak", mdia)
		return box("moov", append(mvhd, trak...))
	}

	probeMoov := buildMoov(0)
	mdatOff := uint32(len(ftyp) + len(probeMoov) + 8)
	moov := buildMoov(mdatOff)
	return append(append(ftyp, moov...), box("mdat", mdatBody)...)
}

func makeSyncSafe(n int) [4]byte {
	return [4]byte{
		byte((n >> 21) & 0x7f),
		byte((n >> 14) & 0x7f),
		byte((n >> 7) & 0x7f),
		byte(n & 0x7f),
	}
}

func TestAudioFLACMetadataPictureAndErrors(t *testing.T) {
	t.Parallel()

	frontCover := makeTestPNG(8, 8)
	otherPic := makeTestJPEG(4, 4)
	b64Pic := base64.StdEncoding.EncodeToString(makeFLACPictureBlock(0, "image/jpeg", "", otherPic))

	raw := buildFLAC([]flacBlock{
		{typ: 0, payload: makeFLACStreamInfo(48000, 2, 24, 48000*10)},
		{typ: 4, payload: makeFLACVorbisBlock("amdl", []string{
			"TITLE=Test Song\x00",
			"ARTIST=Main Artist",
			"ALBUM=Test Album",
			"ALBUMARTIST=Album Artist",
			"COMPOSER=Composer",
			"GENRE=Jazz",
			"COMMENT=Remaster",
			"DATE=2025-07-12",
			"TRACKNUMBER=3/12",
			"DISCNUMBER=2/2",
			"COMPILATION=true",
			"METADATA_BLOCK_PICTURE=" + b64Pic,
		})},
		{typ: 6, payload: makeFLACPictureBlock(3, "-->", "url-only", []byte("https://example.com/a.jpg"))},
		{typ: 6, payload: makeFLACPictureBlock(3, "image/png", "front", frontCover)},
	}, append([]byte{0xFF, 0xF8}, make([]byte, 2000)...))

	req, err := Audio("/music/03. Track.flac", raw, nil)
	if err != nil {
		t.Fatalf("Audio(flac) failed: %v", err)
	}
	m := req.Metadata
	if m.Format != cloudlibrary.FormatFLAC || m.AudioCodec != cloudlibrary.CodecFLAC {
		t.Fatalf("unexpected format/codec: %+v", m)
	}
	if m.Filename != "03. Track.flac" || m.Title != "Test Song" || m.Artist != "Main Artist" ||
		m.Album != "Test Album" || m.AlbumArtist != "Album Artist" || m.Composer != "Composer" ||
		m.Genre != "Jazz" || m.Comment != "Remaster" || m.Year != 2025 ||
		m.TrackNumber != 3 || m.TrackCount != 12 || m.DiscNumber != 2 || m.DiscCount != 2 ||
		!m.Compilation || m.SampleRate != 48000 || m.DurationMS != 10000 || m.BitRateKbps < 1 {
		t.Fatalf("unexpected metadata: %+v", m)
	}
	if !bytes.Equal(req.Artwork, frontCover) {
		t.Fatalf("expected front cover (kind=3) to replace kind=0 artwork and skip --> URL")
	}

	// Forbidden metadata block type 127 must be rejected per RFC 9639 §8.1.
	bad127 := buildFLAC([]flacBlock{
		{typ: 0, payload: makeFLACStreamInfo(44100, 2, 16, 44100)},
		{typ: 127, payload: []byte{1, 2, 3}},
	}, []byte{0xFF, 0xF8, 0x00, 0x00})
	if _, err := Audio("bad127.flac", bad127, nil); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("Audio(type 127 flac) err = %v, want ErrUnsupportedFormat", err)
	}

	// Duplicate STREAMINFO must be rejected.
	dupSI := buildFLAC([]flacBlock{
		{typ: 0, payload: makeFLACStreamInfo(44100, 2, 16, 44100)},
		{typ: 0, payload: makeFLACStreamInfo(44100, 2, 16, 44100)},
	}, []byte{0xFF, 0xF8, 0x00, 0x00})
	if _, err := Audio("dup.flac", dupSI, nil); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("Audio(dup STREAMINFO) err = %v, want ErrUnsupportedFormat", err)
	}
}

func TestAudioMP3ID3VersionsEncodingsAndMPEGVersions(t *testing.T) {
	t.Parallel()

	cover := makeTestJPEG(8, 8)
	// Build an ID3v2.4 tag with extended header, unsynced UTF-16 TIT2, COMM, APIC, and CBR MPEG-1 audio + ID3v1 tail.
	var frames bytes.Buffer
	// TIT2 with UTF-16BE BOM: "Hi"
	tit2Payload := []byte{0x01, 0xFE, 0xFF, 0x00, 'H', 0x00, 'i', 0x00, 0x00}
	frames.WriteString("TIT2")
	sz := makeSyncSafe(len(tit2Payload))
	frames.Write(sz[:])
	frames.Write([]byte{0x00, 0x00})
	frames.Write(tit2Payload)

	// COMM with ISO-8859-1 language + desc + text
	commPayload := []byte{0x00, 'e', 'n', 'g', 0x00, 'n', 'o', 't', 'e'}
	frames.WriteString("COMM")
	sz = makeSyncSafe(len(commPayload))
	frames.Write(sz[:])
	frames.Write([]byte{0x00, 0x00})
	frames.Write(commPayload)

	// APIC with unsynchronization flag (0x02) on v2.4 frame
	apicRaw := append([]byte{0x00, 'i', 'm', 'a', 'g', 'e', '/', 'j', 'p', 'e', 'g', 0x00, 0x03, 0x00}, cover...)
	apicUnsync := bytes.ReplaceAll(apicRaw, []byte{0xFF}, []byte{0xFF, 0x00})
	frames.WriteString("APIC")
	sz = makeSyncSafe(len(apicUnsync))
	frames.Write(sz[:])
	frames.Write([]byte{0x00, 0x02})
	frames.Write(apicUnsync)

	// ID3v2.4 extended header (6 bytes total, syncsafe length = 6)
	extHdr := []byte{0x00, 0x00, 0x00, 0x06, 0x01, 0x00}
	tagBody := append(extHdr, frames.Bytes()...)

	var mp3 bytes.Buffer
	mp3.Write([]byte{'I', 'D', '3', 4, 0, 0x40}) // v2.4 + extended header flag
	tagSz := makeSyncSafe(len(tagBody))
	mp3.Write(tagSz[:])
	mp3.Write(tagBody)
	// Leading zero padding before MPEG-1 Layer III 128 kbps 44.1 kHz stereo frame (417 bytes)
	mp3.Write([]byte{0x00, 0x00, 0x00})
	audio := make([]byte, 417*4)
	copy(audio, []byte{0xFF, 0xFB, 0x90, 0x00})
	mp3.Write(audio)
	// Trailing ID3v1 TAG (128 bytes) must be stripped before CBR duration calculation.
	id3v1 := make([]byte, 128)
	copy(id3v1[:3], "TAG")
	mp3.Write(id3v1)

	req, err := Audio("song.mp3", mp3.Bytes(), nil)
	if err != nil {
		t.Fatalf("Audio(mp3 v2.4) failed: %v", err)
	}
	if req.Metadata.Title != "Hi" || req.Metadata.Comment != "note" {
		t.Fatalf("unexpected ID3v2.4 metadata: %+v", req.Metadata)
	}
	if !bytes.Equal(req.Artwork, cover) {
		t.Fatalf("unsynced APIC cover mismatch: got %d bytes, want %d", len(req.Artwork), len(cover))
	}
	if req.Metadata.SampleRate != 44100 || req.Metadata.BitRateKbps != 128 || req.Metadata.DurationMS != len(audio)*8/128 {
		t.Fatalf("unexpected MPEG1 stats: %+v", req.Metadata)
	}

	// MPEG-2.5 Layer III mono (version=0, 8kHz, 32kbps): frameSize = 576*32*125/8000 = 288
	mpeg25 := make([]byte, 288*2)
	// 0xFF, 0xE3 (sync=111, ver=00 MPEG2.5, layer=01 III, no CRC=1), br=4 (32kbps)->0x40, sr=2 (8kHz)->0x08, mode=mono(11)->0xC0
	copy(mpeg25, []byte{0xFF, 0xE3, 0x48, 0xC0})
	req25, err := Audio("voice.mp3", mpeg25, nil)
	if err != nil {
		t.Fatalf("Audio(MPEG-2.5) failed: %v", err)
	}
	if req25.Metadata.SampleRate != 8000 || req25.Metadata.BitRateKbps != 32 {
		t.Fatalf("unexpected MPEG-2.5 stats: %+v", req25.Metadata)
	}

	// ID3v2.4 with 10-byte footer flag (0x10) and Data Length Indicator frame flag (0x01).
	var v24Footer bytes.Buffer
	dliPayload := []byte{0x00, 0x00, 0x00, 0x04, 0x03, 'F', 'o', 'o'} // 4-byte syncsafe DLI + UTF-8 "Foo"
	var fBody bytes.Buffer
	fBody.WriteString("TIT2")
	dliSz := makeSyncSafe(len(dliPayload))
	fBody.Write(dliSz[:])
	fBody.Write([]byte{0x00, 0x01}) // Data Length Indicator bit set
	fBody.Write(dliPayload)
	v24Footer.Write([]byte{'I', 'D', '3', 4, 0, 0x10}) // footer flag set
	fTagSz := makeSyncSafe(fBody.Len())
	v24Footer.Write(fTagSz[:])
	v24Footer.Write(fBody.Bytes())
	v24Footer.Write([]byte{'3', 'D', 'I', 4, 0, 0x10})
	v24Footer.Write(fTagSz[:])
	v24Footer.Write(audio)
	reqFooter, err := Audio("footer.mp3", v24Footer.Bytes(), nil)
	if err != nil {
		t.Fatalf("Audio(ID3v2.4 footer+DLI) failed: %v", err)
	}
	if reqFooter.Metadata.Title != "Foo" {
		t.Fatalf("ID3v2.4 footer+DLI Title = %q, want %q", reqFooter.Metadata.Title, "Foo")
	}

	// ID3v2.4 §4.1.2: TIT2 with flags 0x41 (1-byte grouping identity 0x40 BEFORE
	// 4-byte Data Length Indicator 0x01), plus truncated/compressed/encrypted safety.
	var v24GroupDLI bytes.Buffer
	var gdFrames bytes.Buffer
	// Valid TIT2 with flags 0x41: groupID(1B) + DLI(4B) + enc(1B=UTF-8) + "Grouped"
	gdPayload := []byte{0x2A, 0x00, 0x00, 0x00, 0x08, 0x03, 'G', 'r', 'o', 'u', 'p', 'e', 'd'}
	gdFrames.WriteString("TIT2")
	gdSz := makeSyncSafe(len(gdPayload))
	gdFrames.Write(gdSz[:])
	gdFrames.Write([]byte{0x00, 0x41}) // grouping (0x40) + DLI (0x01)
	gdFrames.Write(gdPayload)
	// Valid TPE1 with flags 0x40 (grouping only): groupID(1B) + enc(1B=UTF-8) + "Band"
	grpPayload := []byte{0x07, 0x03, 'B', 'a', 'n', 'd'}
	gdFrames.WriteString("TPE1")
	grpSz := makeSyncSafe(len(grpPayload))
	gdFrames.Write(grpSz[:])
	gdFrames.Write([]byte{0x00, 0x40})
	gdFrames.Write(grpPayload)
	// Truncated TALB with flags 0x41 (only 5 bytes: groupID + DLI, no encoding byte) must be skipped safely.
	gdFrames.WriteString("TALB")
	truncSz := makeSyncSafe(5)
	gdFrames.Write(truncSz[:])
	gdFrames.Write([]byte{0x00, 0x41})
	gdFrames.Write([]byte{0x01, 0x00, 0x00, 0x00, 0x00})
	// Compressed+grouped TCON (flags 0x49) must be skipped safely without corrupting genre.
	gdFrames.WriteString("TCON")
	compSz := makeSyncSafe(6)
	gdFrames.Write(compSz[:])
	gdFrames.Write([]byte{0x00, 0x49})
	gdFrames.Write([]byte{0x01, 0x00, 0x00, 0x00, 0x01, 0x78})

	v24GroupDLI.Write([]byte{'I', 'D', '3', 4, 0, 0x00})
	gdTagSz := makeSyncSafe(gdFrames.Len())
	v24GroupDLI.Write(gdTagSz[:])
	v24GroupDLI.Write(gdFrames.Bytes())
	v24GroupDLI.Write(audio)
	reqGD, err := Audio("group_dli.mp3", v24GroupDLI.Bytes(), nil)
	if err != nil {
		t.Fatalf("Audio(ID3v2.4 grouping+DLI) failed: %v", err)
	}
	if reqGD.Metadata.Title != "Grouped" {
		t.Fatalf("ID3v2.4 flags=0x41 Title = %q, want %q", reqGD.Metadata.Title, "Grouped")
	}
	if reqGD.Metadata.Artist != "Band" {
		t.Fatalf("ID3v2.4 flags=0x40 Artist = %q, want %q", reqGD.Metadata.Artist, "Band")
	}
	if reqGD.Metadata.Album != "" || reqGD.Metadata.Genre != "" {
		t.Fatalf("truncated/compressed ID3v2.4 frames leaked metadata: album=%q genre=%q", reqGD.Metadata.Album, reqGD.Metadata.Genre)
	}
}

func TestAudioM4AAndSupportedMP4(t *testing.T) {
	t.Parallel()

	// ALAC with mvhd v0
	alacRaw := buildMinimalM4A("alac", 44100, 44100*5, 44100*5, false)
	req, err := Audio("track.m4a", alacRaw, nil)
	if err != nil {
		t.Fatalf("Audio(alac m4a) failed: %v", err)
	}
	if req.Metadata.Format != cloudlibrary.FormatM4A || req.Metadata.AudioCodec != cloudlibrary.CodecALAC ||
		req.Metadata.SampleRate != 44100 || req.Metadata.DurationMS != 5000 || req.StrictAppleMP4Padding {
		t.Fatalf("unexpected ALAC probe: %+v strict=%v", req.Metadata, req.StrictAppleMP4Padding)
	}

	// AAC with mvhd v1 duration=0 falling back to mdhd duration
	aacRaw := buildMinimalM4A("mp4a", 48000, 0, 48000*12, true)
	reqAAC, err := Audio("track.mp4", aacRaw, nil)
	if err != nil {
		t.Fatalf("Audio(aac mp4) failed: %v", err)
	}
	if reqAAC.Metadata.AudioCodec != cloudlibrary.CodecAAC || reqAAC.Metadata.DurationMS != 12000 || !reqAAC.StrictAppleMP4Padding {
		t.Fatalf("unexpected AAC probe: %+v strict=%v", reqAAC.Metadata, reqAAC.StrictAppleMP4Padding)
	}

	// AAC with mdhd duration=0 falling back to mvhd duration
	aacMvhdOnly := buildMinimalM4A("mp4a", 48000, 48000*7, 0, true)
	reqMvhdOnly, err := Audio("mvhd_only.m4a", aacMvhdOnly, nil)
	if err != nil {
		t.Fatalf("Audio(aac mvhd-only) failed: %v", err)
	}
	if reqMvhdOnly.Metadata.DurationMS != 7000 {
		t.Fatalf("mvhd-only DurationMS = %d, want 7000", reqMvhdOnly.Metadata.DurationMS)
	}

	// Duration exceeding 24h cap rejected as ErrUnsupportedFormat
	tooLongRaw := buildMinimalM4A("mp4a", 48000, 0, 48000*86401, false)
	if _, err := Audio("toolong.m4a", tooLongRaw, nil); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("Audio(>24h m4a) err = %v, want ErrUnsupportedFormat", err)
	}

	// Explicit strict=false overrides AAC default.
	strictFalse := false
	reqNoStrict, err := Audio("track.m4a", aacRaw, &strictFalse)
	if err != nil || reqNoStrict.StrictAppleMP4Padding {
		t.Fatalf("strict=false override failed: strict=%v err=%v", reqNoStrict.StrictAppleMP4Padding, err)
	}

	// Unsupported extension
	if _, err := Audio("track.ogg", alacRaw, nil); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("Audio(.ogg) err = %v, want ErrUnsupportedFormat", err)
	}

	// Unsupported MP4 audio codec (ec-3) rejected by SupportedMP4.
	ec3Raw := buildMinimalM4A("ec-3", 48000, 48000, 48000, false)
	if _, err := SupportedMP4(bytes.NewReader(ec3Raw), int64(len(ec3Raw))); !errors.Is(err, ErrUnsupportedFormat) {
		t.Fatalf("SupportedMP4(ec-3) err = %v, want ErrUnsupportedFormat", err)
	}
}

func TestNormalizeArtworkAndYear(t *testing.T) {
	t.Parallel()

	if out, err := NormalizeArtwork(nil); err != nil || out != nil {
		t.Fatalf("NormalizeArtwork(nil) = (%v, %v), want (nil, nil)", out, err)
	}

	// JPEG within bounds -> valid PNG with same dimensions.
	jpg := makeTestJPEG(32, 16)
	norm, err := NormalizeArtwork(jpg)
	if err != nil {
		t.Fatalf("NormalizeArtwork(jpeg) failed: %v", err)
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(norm))
	if err != nil || cfg.Width != 32 || cfg.Height != 16 {
		t.Fatalf("normalized jpeg config = (%+v, %v)", cfg, err)
	}

	// PNG header claiming 10000x10000 pixels (100MP > 40MP limit) rejected before full decode.
	bomb := makeTestPNG(1, 1)
	binary.BigEndian.PutUint32(bomb[16:20], 10000)
	binary.BigEndian.PutUint32(bomb[20:24], 10000)
	if _, err := NormalizeArtwork(bomb); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("NormalizeArtwork(100MP bomb) err = %v, want ErrInvalidRequest", err)
	}

	// Non-image bytes rejected.
	if _, err := NormalizeArtwork([]byte("not an image")); !errors.Is(err, ErrInvalidRequest) {
		t.Fatalf("NormalizeArtwork(garbage) err = %v, want ErrInvalidRequest", err)
	}

	if got := Year("2024-05-01"); got != 2024 {
		t.Fatalf("Year(2024-05-01) = %d, want 2024", got)
	}
	if got := Year("99"); got != 0 {
		t.Fatalf("Year(99) = %d, want 0", got)
	}
	if got := Year("abcd"); got != 0 {
		t.Fatalf("Year(abcd) = %d, want 0", got)
	}
}
