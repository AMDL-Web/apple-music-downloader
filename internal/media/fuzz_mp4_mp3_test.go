package media

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"

	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func fuzzMP4Box(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func fuzzMP4FullBox(typ string, ver byte, payload []byte) []byte {
	p := make([]byte, 4+len(payload))
	p[0] = ver
	copy(p[4:], payload)
	return fuzzMP4Box(typ, p)
}

func makeSeedSTBL(useCo64 bool, constSize uint32) []byte {
	var stszBody []byte
	if constSize > 0 {
		stszBody = make([]byte, 8)
		binary.BigEndian.PutUint32(stszBody[0:4], constSize)
		binary.BigEndian.PutUint32(stszBody[4:8], 3)
	} else {
		stszBody = make([]byte, 8+3*4)
		binary.BigEndian.PutUint32(stszBody[4:8], 3)
		binary.BigEndian.PutUint32(stszBody[8:12], 100)
		binary.BigEndian.PutUint32(stszBody[12:16], 120)
		binary.BigEndian.PutUint32(stszBody[16:20], 80)
	}
	stsz := fuzzMP4FullBox("stsz", 0, stszBody)

	var chunkBox []byte
	if useCo64 {
		b := make([]byte, 4+2*8)
		binary.BigEndian.PutUint32(b[0:4], 2)
		binary.BigEndian.PutUint64(b[4:12], 1000)
		binary.BigEndian.PutUint64(b[12:20], 2000)
		chunkBox = fuzzMP4FullBox("co64", 0, b)
	} else {
		b := make([]byte, 4+2*4)
		binary.BigEndian.PutUint32(b[0:4], 2)
		binary.BigEndian.PutUint32(b[4:8], 1000)
		binary.BigEndian.PutUint32(b[8:12], 2000)
		chunkBox = fuzzMP4FullBox("stco", 0, b)
	}

	stscBody := make([]byte, 4+2*12)
	binary.BigEndian.PutUint32(stscBody[0:4], 2)
	binary.BigEndian.PutUint32(stscBody[4:8], 1)
	binary.BigEndian.PutUint32(stscBody[8:12], 2)
	binary.BigEndian.PutUint32(stscBody[12:16], 1)
	binary.BigEndian.PutUint32(stscBody[16:20], 2)
	binary.BigEndian.PutUint32(stscBody[20:24], 1)
	binary.BigEndian.PutUint32(stscBody[24:28], 1)
	stsc := fuzzMP4FullBox("stsc", 0, stscBody)

	return append(append(stsz, chunkBox...), stsc...)
}

func makeSeedVideoMoovBody(stblBody []byte) []byte {
	hdlr := fuzzMP4FullBox("hdlr", 0, append([]byte{0, 0, 0, 0, 'v', 'i', 'd', 'e'}, make([]byte, 12)...))
	minf := fuzzMP4Box("minf", fuzzMP4Box("stbl", stblBody))
	mdia := fuzzMP4Box("mdia", append(hdlr, minf...))
	return fuzzMP4Box("trak", mdia)
}

func TestVerifyVideoSampleTableRejectsUnboundedConstSizeSampleCount(t *testing.T) {
	t.Parallel()

	// A tiny 68-byte stbl with constSize=1 and sampleCount=0x7FFFFFFF (2B samples)
	// with only 1 chunk of 1 sample in stsc/stco (or even samplesPerChunk=0x7FFFFFFF)
	// MUST fail fast in O(1) memory without attempting a 34 GiB allocation.
	mdats := []ammp4.BoxRange{{Start: 0, Body: 8, End: 4096}}
	for _, samplesPerChunk := range []uint32{1, 0x7FFFFFFF} {
		stszBody := make([]byte, 8)
		binary.BigEndian.PutUint32(stszBody[0:4], 1)
		binary.BigEndian.PutUint32(stszBody[4:8], 0x7FFFFFFF)
		stsz := fuzzMP4FullBox("stsz", 0, stszBody)
		stco := fuzzMP4FullBox("stco", 0, []byte{0, 0, 0, 1, 0, 0, 0, 100})
		stscBody := make([]byte, 16)
		binary.BigEndian.PutUint32(stscBody[0:4], 1)
		binary.BigEndian.PutUint32(stscBody[4:8], 1)
		binary.BigEndian.PutUint32(stscBody[8:12], samplesPerChunk)
		binary.BigEndian.PutUint32(stscBody[12:16], 1)
		stsc := fuzzMP4FullBox("stsc", 0, stscBody)
		stbl := append(append(stsz, stco...), stsc...)
		if err := verifyVideoSampleTable(stbl, mdats); err == nil {
			t.Fatalf("verifyVideoSampleTable(samplesPerChunk=%d) unexpectedly succeeded", samplesPerChunk)
		}
	}
}

func TestCountMP4TracksAtRejectsSignedOverflowExtendedSize(t *testing.T) {
	t.Parallel()

	// Inside moov, place a 16-byte extended-size box claiming size = math.MaxInt64.
	// pos (8) + math.MaxInt64 wraps signed int64 negative if checked as pos+boxSize > end.
	var child [16]byte
	binary.BigEndian.PutUint32(child[0:4], 1)
	copy(child[4:8], "trak")
	binary.BigEndian.PutUint64(child[8:16], math.MaxInt64)
	moovBytes := fuzzMP4Box("moov", child[:])

	moov := topLevelMP4Box{typ: "moov", start: 0, size: int64(len(moovBytes)), headerSize: 8}
	if _, err := countMP4TracksAt(bytes.NewReader(moovBytes), moov); err == nil {
		t.Fatal("countMP4TracksAt succeeded on MaxInt64 extended child box size")
	} else if err != errInvalidTopLevelMP4 {
		t.Fatalf("countMP4TracksAt err = %v, want errInvalidTopLevelMP4 (not ReaderAt negative-offset error)", err)
	}
}

func FuzzParseMP4SampleLocationsAndVideoTables(f *testing.F) {
	stbl32 := makeSeedSTBL(false, 0)
	stbl64 := makeSeedSTBL(true, 64)
	f.Add(stbl32, makeSeedVideoMoovBody(stbl32))
	f.Add(stbl64, makeSeedVideoMoovBody(stbl64))
	f.Add([]byte{}, []byte{})
	// Extended size == 1 and size == 0 edge boxes.
	extBox := make([]byte, 24)
	binary.BigEndian.PutUint32(extBox[0:4], 1)
	copy(extBox[4:8], "stsz")
	binary.BigEndian.PutUint64(extBox[8:16], 24)
	f.Add(extBox, fuzzMP4Box("trak", extBox))

	mdats := []ammp4.BoxRange{{Start: 0, Body: 8, End: 1 << 30}}
	f.Fuzz(func(t *testing.T, stbl, moovBody []byte) {
		if len(stbl) > 64<<10 || len(moovBody) > 64<<10 {
			return
		}
		_ = verifyVideoSampleTable(stbl, mdats)
		_ = verifyVideoTrackSampleTables(moovBody, mdats)
	})
}

func FuzzMP4TopLevelAndMigrateProbes(f *testing.F) {
	ftyp := fuzzMP4Box("ftyp", []byte("M4A \x00\x00\x00\x00M4A isom"))
	dataBox := fuzzMP4Box("data", make([]byte, 32))
	covr := fuzzMP4Box("covr", dataBox)
	ilst := fuzzMP4Box("ilst", covr)
	meta := fuzzMP4FullBox("meta", 0, ilst)
	udta := fuzzMP4Box("udta", meta)
	trak := fuzzMP4Box("trak", fuzzMP4Box("mdia", nil))
	moov := fuzzMP4Box("moov", append(trak, udta...))
	mdat := fuzzMP4Box("mdat", []byte{1, 2, 3, 4})
	f.Add(append(append(ftyp, moov...), mdat...))

	// Extended 64-bit box header at top level + EOF-sized box (size==0).
	ext := make([]byte, 20)
	binary.BigEndian.PutUint32(ext[0:4], 1)
	copy(ext[4:8], "free")
	binary.BigEndian.PutUint64(ext[8:16], 20)
	eofBox := []byte{0, 0, 0, 0, 'm', 'd', 'a', 't', 1, 2, 3}
	f.Add(append(ext, eofBox...))

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 128<<10 {
			return
		}
		r := bytes.NewReader(data)
		size := int64(len(data))
		boxes, err := readTopLevelMP4Boxes(r, size)
		if err == nil {
			var expectedOff int64
			for i, b := range boxes {
				if b.start != expectedOff {
					t.Fatalf("box %d start=%d, want %d", i, b.start, expectedOff)
				}
				if b.size < b.headerSize || b.start+b.size > size {
					t.Fatalf("box %d invalid bounds: %+v (size=%d)", i, b, size)
				}
				expectedOff += b.size
				if b.typ == "moov" {
					tracks, terr := countMP4TracksAt(r, b)
					if terr == nil && tracks < 0 {
						t.Fatalf("negative track count %d", tracks)
					}
					_ = mp4HasOversizedCover(r, b)
				}
			}
			if expectedOff != size {
				t.Fatalf("top-level boxes ended at %d, want %d", expectedOff, size)
			}
		}
		_, _, _, _, _ = findMP4ChildBoxAt(r, 0, size, "moov")
	})
}

func FuzzMP3ID3AndProbe(f *testing.F) {
	// Valid ID3v2.3 + MPEG-1 Layer III frame
	v23 := make([]byte, 10+417)
	copy(v23[:6], []byte{'I', 'D', '3', 3, 0, 0})
	putSynchsafe32(v23[6:10], 0)
	copy(v23[10:], []byte{0xFF, 0xFB, 0x90, 0x00})
	f.Add(v23, uint32(12345))

	// Valid ID3v2.4 with footer flag (0x10)
	v24 := make([]byte, 20+417)
	copy(v24[:6], []byte{'I', 'D', '3', 4, 0, 0x10})
	putSynchsafe32(v24[6:10], 0)
	copy(v24[20:], []byte{0xFF, 0xFB, 0x90, 0x00})
	f.Add(v24, uint32((1<<28)-1))

	// AAC ADTS must NOT be misclassified as MP3.
	f.Add([]byte{0xFF, 0xF1, 0x50, 0x80, 0x00, 0x1F, 0xFC}, uint32(0))
	f.Add([]byte{0xFF, 0xF9, 0x50, 0x80, 0x00, 0x1F, 0xFC}, uint32(127))

	f.Fuzz(func(t *testing.T, data []byte, synchVal uint32) {
		// 1. putSynchsafe32 -> parseID3v2TotalSize roundtrip for all 28-bit values.
		v28 := synchVal & 0x0FFFFFFF
		var hdr [10]byte
		copy(hdr[:3], "ID3")
		hdr[3] = 3
		putSynchsafe32(hdr[6:10], v28)
		total, ok := parseID3v2TotalSize(hdr[:])
		if !ok || total != int64(v28)+10 {
			t.Fatalf("synchsafe roundtrip(%d) = (%d, %v), want (%d, true)", v28, total, ok, int64(v28)+10)
		}

		// 2. Arbitrary header parsing invariant.
		if gotTotal, ok := parseID3v2TotalSize(data); ok {
			if gotTotal < 10 {
				t.Fatalf("parseID3v2TotalSize returned %d < 10", gotTotal)
			}
		}

		// 3. Probe MP3 frame header via file-backed or reader helper.
		if len(data) > 32<<10 {
			data = data[:32<<10]
		}
		sr, br, found := probeMP3Reader(bytes.NewReader(data), int64(len(data)))
		if found {
			if sr <= 0 || br <= 0 {
				t.Fatalf("probeMP3Reader returned ok=true with sr=%d br=%d", sr, br)
			}
		}
	})
}

func TestProbeMP3FileRejectsADTSAndAcceptsValidMP3(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	adtsPath := filepath.Join(dir, "adts.mp3")
	if err := os.WriteFile(adtsPath, []byte{0xFF, 0xF1, 0x50, 0x80, 0x00, 0x1F, 0xFC}, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := probeMP3File(adtsPath, 0); ok {
		t.Fatal("probeMP3File misidentified AAC ADTS as MP3")
	}

	mp3Path := filepath.Join(dir, "ok.mp3")
	raw := make([]byte, 10+417)
	copy(raw[:6], []byte{'I', 'D', '3', 3, 0, 0})
	copy(raw[10:], []byte{0xFF, 0xFB, 0x90, 0x00})
	if err := os.WriteFile(mp3Path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	sr, br, ok := probeMP3File(mp3Path, 0)
	if !ok || sr != 44100 || br != 128000 {
		t.Fatalf("probeMP3File = (%d, %d, %v), want (44100, 128000, true)", sr, br, ok)
	}
}
