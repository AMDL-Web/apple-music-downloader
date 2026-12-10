package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"github.com/zhaarey/go-mp4tag"
)

// BenchmarkWriteMP4TagsIO isolates the metadata rewrite cost from fixture
// creation. The media payload is intentionally much larger than the moov so
// the benchmark catches regressions that accidentally send mdat back through
// go-mp4tag's whole-file temporary-copy path.
func BenchmarkWriteMP4TagsIO(b *testing.B) {
	const mediaBytes = 64 << 20
	payload := bytes.Repeat([]byte{0xa5}, mediaBytes)
	baseTail := metadataTestMP4(payload, false)
	baseHead := metadataHeadSlotTestMP4(payload, 2<<20)
	tags := &mp4tag.MP4Tags{
		Title:       "Benchmark Track",
		Artist:      "Benchmark Artist",
		Album:       "Benchmark Album",
		Lyrics:      "benchmark lyrics",
		TrackNumber: 1,
		TrackTotal:  10,
		Custom:      map[string]string{"ISRC": "BENCHMARK123", "LABEL": "Benchmark Label"},
		Pictures: []*mp4tag.MP4Picture{{
			Format: mp4tag.ImageTypeAuto,
			Data:   append([]byte("\xff\xd8\xff\xe0"), bytes.Repeat([]byte{0x5a}, 1<<20)...),
		}},
	}

	benchmarks := []struct {
		name  string
		base  []byte
		write func(string, *mp4tag.MP4Tags) error
	}{
		{name: "legacy-whole-file", base: baseTail, write: writeMP4TagsLegacy},
		{name: "head-moov-inplace-fast", base: baseHead, write: func(path string, tags *mp4tag.MP4Tags) error {
			mode, err := writeMP4TagsFastMode(context.Background(), path, tags, nil, nil, nil, "")
			if err == nil && mode != mp4TagModeInPlaceHead {
				return fmt.Errorf("eligible benchmark fixture used mode %d, want in-place head", mode)
			}
			return err
		}},
	}
	for _, benchmark := range benchmarks {
		benchmark := benchmark
		b.Run(benchmark.name, func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "benchmark.m4a")
			b.ReportMetric(float64(mediaBytes)/(1<<20), "media-MiB")
			b.SetBytes(mediaBytes)
			for i := 0; i < b.N; i++ {
				b.StopTimer()
				if err := os.WriteFile(path, benchmark.base, 0o644); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
				if err := benchmark.write(path, tags); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func metadataHeadSlotTestMP4(payload []byte, freeBytes int) []byte {
	ftyp := mp4Box("ftyp", append([]byte("M4A \x00\x00\x00\x00M4A "), []byte("mp42")...))
	moov := metadataTestMoov(len(payload), 0)
	var freeBox []byte
	if freeBytes > 0 {
		freeBox = mp4Box("free", make([]byte, freeBytes-8))
	}
	mediaOffset := uint32(len(ftyp) + len(moov) + len(freeBox) + 8)
	moov = metadataTestMoov(len(payload), mediaOffset)
	out := make([]byte, 0, len(ftyp)+len(moov)+len(freeBox)+8+len(payload))
	out = append(out, ftyp...)
	out = append(out, moov...)
	out = append(out, freeBox...)
	out = append(out, mp4Box("mdat", payload)...)
	return out
}

func TestWriteMP4TagsFastMatchesLegacyWithoutTouchingMedia(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("audio-payload-"), 256*1024)
	baseHead := metadataHeadSlotTestMP4(payload, 64<<10)
	baseLegacy := metadataTestMP4(payload, false)
	dir := t.TempDir()
	fastPath := filepath.Join(dir, "fast.m4a")
	legacyPath := filepath.Join(dir, "legacy.m4a")
	if err := os.WriteFile(fastPath, baseHead, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, baseLegacy, 0o644); err != nil {
		t.Fatal(err)
	}

	// Seed both files with tags that the update does not replace. This checks
	// that the shell path uses go-mp4tag's existing merge behavior rather than
	// merely serializing the incoming struct.
	seed := &mp4tag.MP4Tags{
		BPM:         123,
		Comment:     "preserved comment",
		Description: "preserved description",
		Custom:      map[string]string{"EXISTING": "preserved value"},
		Pictures: []*mp4tag.MP4Picture{{
			Format: mp4tag.ImageTypeAuto,
			Data:   append([]byte("\x89PNG"), []byte("old-cover")...),
		}},
	}
	if mode, err := writeMP4TagsFastMode(context.Background(), fastPath, seed, nil, nil, nil, ""); err != nil || mode != mp4TagModeInPlaceHead {
		t.Fatalf("seed fastPath: mode=%d err=%v, want in-place head", mode, err)
	}
	if err := writeMP4TagsLegacy(legacyPath, seed); err != nil {
		t.Fatalf("seed legacyPath: %v", err)
	}

	beforeInfo, err := os.Stat(fastPath)
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(fastPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeBoxes, err := readTopLevelMP4Boxes(bytes.NewReader(before), int64(len(before)))
	if err != nil {
		t.Fatal(err)
	}
	var beforeMdat topLevelMP4Box
	for _, b := range beforeBoxes {
		if b.typ == "mdat" {
			beforeMdat = b
		}
	}
	if beforeMdat.size == 0 {
		t.Fatal("test fixture has no mdat")
	}
	beforeSTCO := append([]byte(nil), findTestMP4Box(before, "moov", "trak", "mdia", "minf", "stbl", "stco")...)
	if len(beforeSTCO) == 0 {
		t.Fatal("test fixture has no stco")
	}

	update := &mp4tag.MP4Tags{
		Album:           "Album",
		AlbumSort:       "Album Sort",
		AlbumArtist:     "Album Artist",
		AlbumArtistSort: "Album Artist Sort",
		Artist:          "Artist",
		ArtistSort:      "Artist Sort",
		Composer:        "Composer",
		ComposerSort:    "Composer Sort",
		Conductor:       "Conductor",
		Copyright:       "Copyright",
		CustomGenre:     "Genre",
		Date:            "2026-07-18T00:00:00Z",
		DiscNumber:      1,
		DiscTotal:       2,
		ItunesAdvisory:  mp4tag.ItunesAdvisoryExplicit,
		ItunesAlbumID:   123456,
		ItunesArtistID:  654321,
		Lyrics:          "line one\nline two",
		Publisher:       "Label",
		Title:           "Title",
		TitleSort:       "Title Sort",
		TrackNumber:     3,
		TrackTotal:      12,
		Custom: map[string]string{
			"PERFORMER":   "Artist",
			"RELEASETIME": "2026-07-18",
			"ISRC":        "TEST12345678",
			"LABEL":       "Label",
			"UPC":         "123456789012",
		},
		Pictures: []*mp4tag.MP4Picture{{
			Format: mp4tag.ImageTypeAuto,
			Data:   append([]byte("\x89PNG"), []byte("new-cover")...),
		}},
	}

	mode, err := writeMP4TagsFastMode(context.Background(), fastPath, update, nil, nil, nil, "")
	if err != nil {
		t.Fatalf("fast write: %v", err)
	}
	if mode != mp4TagModeInPlaceHead {
		t.Fatalf("mode = %d, want in-place head fast path", mode)
	}
	if err := writeMP4TagsLegacy(legacyPath, update); err != nil {
		t.Fatalf("legacy write: %v", err)
	}

	afterInfo, err := os.Stat(fastPath)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterInfo) {
		t.Fatal("in-place head rewrite unexpectedly replaced file inode")
	}
	after, err := os.ReadFile(fastPath)
	if err != nil {
		t.Fatal(err)
	}
	// The entire mdat box (and its byte offset) must remain byte-for-byte
	// untouched. Only the leading [moov][free] region is updated in place.
	if !bytes.Equal(after[beforeMdat.start:], before[beforeMdat.start:]) {
		t.Fatal("in-place head metadata rewrite changed mdat bytes")
	}
	if afterSTCO := findTestMP4Box(after, "moov", "trak", "mdia", "minf", "stbl", "stco"); !bytes.Equal(afterSTCO, beforeSTCO) {
		t.Fatal("in-place head metadata rewrite changed chunk offsets")
	}
	afterBoxes, err := readTopLevelMP4Boxes(bytes.NewReader(after), int64(len(after)))
	if err != nil {
		t.Fatal(err)
	}
	if len(afterBoxes) != 4 || afterBoxes[0].typ != "ftyp" || afterBoxes[1].typ != "moov" || afterBoxes[2].typ != "free" || afterBoxes[3].typ != "mdat" {
		t.Fatalf("box layout = %+v, want [ftyp moov free mdat]", afterBoxes)
	}

	fastTags := readTestMP4Tags(t, fastPath)
	legacyTags := readTestMP4Tags(t, legacyPath)
	if !reflect.DeepEqual(fastTags, legacyTags) {
		t.Fatalf("fast tags differ from legacy tags:\nfast:   %#v\nlegacy: %#v", fastTags, legacyTags)
	}

	// go-mp4tag currently does not expose every atom it writes through Read
	// (notably the sort fields). Compare a canonicalized multiset of raw ilst
	// children as well. Custom map iteration can reorder sibling ---- atoms, but
	// their bytes and all fixed iTunes atoms must match exactly.
	fastAtoms := canonicalTestILSTAtoms(t, after)
	legacyBytes, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	legacyAtoms := canonicalTestILSTAtoms(t, legacyBytes)
	if !reflect.DeepEqual(fastAtoms, legacyAtoms) {
		t.Fatal("fast ilst atoms differ from go-mp4tag legacy output")
	}
}

func TestWriteMP4TagsStreamsFaststartOnMoovBeforeMediaOverflow(t *testing.T) {
	t.Parallel()
	payload := []byte("media sample")
	fixture := metadataHeadSlotTestMP4(payload, 0)

	path := filepath.Join(t.TempDir(), "faststart.m4a")
	if err := os.WriteFile(path, fixture, 0o644); err != nil {
		t.Fatal(err)
	}
	mode, err := writeMP4TagsFastMode(context.Background(), path, &mp4tag.MP4Tags{Title: "Streaming Faststart Title"}, nil, nil, nil, "")
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if mode != mp4TagModeStreamFaststart {
		t.Fatalf("mode = %d, want streaming faststart fallback when head has no free slack", mode)
	}
	if got := readTestMP4Tags(t, path).Title; got != "Streaming Faststart Title" {
		t.Fatalf("title = %q, want %q", got, "Streaming Faststart Title")
	}

	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	boxes, err := readTopLevelMP4Boxes(bytes.NewReader(written), int64(len(written)))
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 4 || boxes[0].typ != "ftyp" || boxes[1].typ != "moov" || boxes[2].typ != "free" || boxes[3].typ != "mdat" {
		t.Fatalf("boxes = %+v, want [ftyp moov free mdat]", boxes)
	}
	if boxes[2].size != faststartFreePaddingBytes {
		t.Fatalf("free padding = %d, want %d", boxes[2].size, faststartFreePaddingBytes)
	}
	mdat := boxes[3]
	stco := findTestMP4Box(written, "moov", "trak", "mdia", "minf", "stbl", "stco")
	if len(stco) < 20 {
		t.Fatalf("invalid stco after streaming faststart: %d bytes", len(stco))
	}
	if got, want := binary.BigEndian.Uint32(stco[16:20]), uint32(mdat.start+mdat.headerSize); got != want {
		t.Fatalf("stco offset = %d, want mdat payload offset %d", got, want)
	}
}

func TestWriteMP4TagsPreservesTrailingBoxDuringFaststartRemux(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "trailing-box.m4a")
	before := metadataTestMP4([]byte("media sample"), true)
	if err := os.WriteFile(path, before, 0o644); err != nil {
		t.Fatal(err)
	}

	mode, err := writeMP4TagsFastMode(context.Background(), path, &mp4tag.MP4Tags{Title: "Faststart Trailing"}, nil, nil, nil, "")
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if mode != mp4TagModeStreamFaststart {
		t.Fatalf("mode = %d, want streaming faststart for tail-moov input", mode)
	}
	if got := readTestMP4Tags(t, path).Title; got != "Faststart Trailing" {
		t.Fatalf("title = %q, want %q", got, "Faststart Trailing")
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	boxes, err := readTopLevelMP4Boxes(bytes.NewReader(written), int64(len(written)))
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 5 || boxes[0].typ != "ftyp" || boxes[1].typ != "moov" || boxes[2].typ != "free" || boxes[3].typ != "mdat" || boxes[4].typ != "free" {
		t.Fatalf("boxes = %+v, want [ftyp moov free mdat free]", boxes)
	}
}

func TestWriteMP4TagsRejectsUnsafeTopLevelSizesWithoutMutation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		mutate func([]byte) []byte
	}{
		{
			name: "size-zero-moov",
			mutate: func(in []byte) []byte {
				out := append([]byte(nil), in...)
				boxes, err := readTopLevelMP4Boxes(bytes.NewReader(out), int64(len(out)))
				if err != nil {
					t.Fatal(err)
				}
				for _, box := range boxes {
					if box.typ == "moov" {
						binary.BigEndian.PutUint32(out[box.start:box.start+4], 0)
						return out
					}
				}
				t.Fatal("fixture has no moov")
				return nil
			},
		},
		{
			name: "extended-size-moov",
			mutate: func(in []byte) []byte {
				boxes, err := readTopLevelMP4Boxes(bytes.NewReader(in), int64(len(in)))
				if err != nil {
					t.Fatal(err)
				}
				for _, box := range boxes {
					if box.typ != "moov" {
						continue
					}
					out := make([]byte, 0, len(in)+8)
					out = append(out, in[:box.start]...)
					var header [16]byte
					binary.BigEndian.PutUint32(header[:4], 1)
					copy(header[4:8], "moov")
					binary.BigEndian.PutUint64(header[8:], uint64(box.size+8))
					out = append(out, header[:]...)
					out = append(out, in[box.start+8:]...)
					return out
				}
				t.Fatal("fixture has no moov")
				return nil
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			before := tc.mutate(metadataTestMP4([]byte("media sample"), false))
			path := filepath.Join(t.TempDir(), "unsafe.m4a")
			if err := os.WriteFile(path, before, 0o644); err != nil {
				t.Fatal(err)
			}
			err := writeMP4Tags(path, &mp4tag.MP4Tags{Title: "must not be written"})
			if !errors.Is(err, errUnsupportedMP4TagLayout) {
				t.Fatalf("write error = %v, want %v", err, errUnsupportedMP4TagLayout)
			}
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(after, before) {
				t.Fatal("unsafe-layout rejection modified the source")
			}
		})
	}
}

func TestWriteMP4TagsFastAcceptsExtendedMediaData(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("audio-payload-"), 1024)
	base := metadataTestMP4(payload, false)
	stco := findTestMP4Box(base, "moov", "trak", "mdia", "minf", "stbl", "stco")
	if len(stco) < 20 {
		t.Fatal("fixture has no usable stco")
	}
	// The larger mdat header moves its payload eight bytes later. Model a
	// valid source file by updating the existing chunk offset before replacing
	// the header; the fast metadata rewrite must leave that value alone.
	binary.BigEndian.PutUint32(stco[16:20], binary.BigEndian.Uint32(stco[16:20])+8)
	boxes, err := readTopLevelMP4Boxes(bytes.NewReader(base), int64(len(base)))
	if err != nil {
		t.Fatal(err)
	}
	var mdat topLevelMP4Box
	for _, box := range boxes {
		if box.typ == "mdat" {
			mdat = box
		}
	}
	if mdat.size == 0 {
		t.Fatal("fixture has no mdat")
	}

	fixture := make([]byte, 0, len(base)+8)
	fixture = append(fixture, base[:mdat.start]...)
	var header [16]byte
	binary.BigEndian.PutUint32(header[:4], 1)
	copy(header[4:8], "mdat")
	binary.BigEndian.PutUint64(header[8:], uint64(mdat.size+8))
	fixture = append(fixture, header[:]...)
	fixture = append(fixture, base[mdat.start+8:]...)

	path := filepath.Join(t.TempDir(), "extended-mdat.m4a")
	if err := os.WriteFile(path, fixture, 0o644); err != nil {
		t.Fatal(err)
	}
	mode, err := writeMP4TagsFastMode(context.Background(), path, &mp4tag.MP4Tags{Title: "Extended mdat"}, nil, nil, nil, "")
	if err != nil {
		t.Fatal(err)
	}
	if mode != mp4TagModeStreamFaststart {
		t.Fatalf("tail-moov extended mdat used mode %d, want streaming faststart", mode)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writtenBoxes, err := readTopLevelMP4Boxes(bytes.NewReader(written), int64(len(written)))
	if err != nil {
		t.Fatal(err)
	}
	if len(writtenBoxes) != 4 || writtenBoxes[0].typ != "ftyp" || writtenBoxes[1].typ != "moov" || writtenBoxes[2].typ != "free" || writtenBoxes[3].typ != "mdat" {
		t.Fatalf("boxes = %+v, want [ftyp moov free mdat]", writtenBoxes)
	}
	ftyp, moov, outMdat := writtenBoxes[0], writtenBoxes[1], writtenBoxes[3]
	if outMdat.headerSize != 16 {
		t.Fatalf("extended mdat headerSize = %d, want 16", outMdat.headerSize)
	}
	if !bytes.Equal(written[outMdat.start+outMdat.headerSize:outMdat.start+outMdat.size], payload) {
		t.Fatal("faststart remux altered extended mdat payload bytes")
	}
	outSTCO := findTestMP4Box(written, "moov", "trak", "mdia", "minf", "stbl", "stco")
	if len(outSTCO) < 20 {
		t.Fatalf("missing stco after remux")
	}
	if got, want := binary.BigEndian.Uint32(outSTCO[16:20]), uint32(outMdat.start+outMdat.headerSize); got != want {
		t.Fatalf("stco offset = %d, want %d", got, want)
	}
	// go-mp4tag itself cannot read an extended top-level mdat. Verify the tag
	// through the same normalized metadata shell the fast path uses.
	shell := make([]byte, 0, ftyp.size+8+moov.size)
	shell = append(shell, written[ftyp.start:ftyp.start+ftyp.size]...)
	shell = append(shell, []byte{0, 0, 0, 8, 'm', 'd', 'a', 't'}...)
	shell = append(shell, written[moov.start:moov.start+moov.size]...)
	shellPath := filepath.Join(t.TempDir(), "extended-mdat-shell.m4a")
	if err := os.WriteFile(shellPath, shell, 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readTestMP4Tags(t, shellPath).Title; got != "Extended mdat" {
		t.Fatalf("title = %q, want %q", got, "Extended mdat")
	}
}

func metadataTestMP4(payload []byte, trailingBox bool) []byte {
	ftyp := mp4Box("ftyp", append([]byte("M4A \x00\x00\x00\x00M4A "), []byte("mp42")...))
	mediaOffset := uint32(len(ftyp) + 8)
	mdat := mp4Box("mdat", payload)
	moov := metadataTestMoov(len(payload), mediaOffset)
	out := append(append(ftyp, mdat...), moov...)
	if trailingBox {
		out = append(out, mp4Box("free", []byte("tail"))...)
	}
	return out
}

func metadataTestMoov(sampleSize int, mediaOffset uint32) []byte {
	base := minimalMoov("mp4a", sampleSize, mediaOffset)
	ilst := mp4Box("ilst", nil)
	meta := mp4Box("meta", append(fullBoxHeader(), ilst...))
	udta := mp4Box("udta", meta)
	return mp4Box("moov", append(append([]byte(nil), base[8:]...), udta...))
}

func readTestMP4Tags(t *testing.T, path string) *mp4tag.MP4Tags {
	t.Helper()
	track, err := mp4tag.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer track.Close()
	tags, err := track.Read()
	if err != nil {
		t.Fatal(err)
	}
	return tags
}

func canonicalTestILSTAtoms(t *testing.T, file []byte) [][]byte {
	t.Helper()
	ilst := findTestMP4Box(file, "moov", "udta", "meta", "ilst")
	if len(ilst) < 8 {
		t.Fatal("missing ilst")
	}
	atoms := splitTestMP4Boxes(t, ilst[8:])
	sort.Slice(atoms, func(i, j int) bool { return bytes.Compare(atoms[i], atoms[j]) < 0 })
	return atoms
}

func findTestMP4Box(data []byte, path ...string) []byte {
	if len(path) == 0 {
		return data
	}
	for offset := 0; offset+8 <= len(data); {
		size := int(binary.BigEndian.Uint32(data[offset : offset+4]))
		if size < 8 || offset+size > len(data) {
			return nil
		}
		box := data[offset : offset+size]
		if string(box[4:8]) == path[0] {
			if len(path) == 1 {
				return box
			}
			children := box[8:]
			if path[0] == "meta" {
				if len(children) < 4 {
					return nil
				}
				children = children[4:]
			}
			return findTestMP4Box(children, path[1:]...)
		}
		offset += size
	}
	return nil
}

func splitTestMP4Boxes(t *testing.T, data []byte) [][]byte {
	t.Helper()
	var boxes [][]byte
	for offset := 0; offset < len(data); {
		if offset+8 > len(data) {
			t.Fatalf("truncated box header at ilst offset %d", offset)
		}
		size := int(binary.BigEndian.Uint32(data[offset : offset+4]))
		if size < 8 || offset+size > len(data) {
			t.Fatalf("invalid ilst child size %d at offset %d", size, offset)
		}
		boxes = append(boxes, append([]byte(nil), data[offset:offset+size]...))
		offset += size
	}
	return boxes
}

// A lyrics refresh replaces the embedded lyrics on a copy and commits it over
// the track, keeping every other tag and the media bytes.
func TestRewriteLyricsKeepsOtherTags(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("audio-payload-"), 1024)
	path := filepath.Join(t.TempDir(), "01. Song.m4a")
	if err := os.WriteFile(path, metadataTestMP4(payload, false), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeMP4TagsLegacy(path, &mp4tag.MP4Tags{Title: "Song", Lyrics: "[00:01.00]old", Comment: "kept"}); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	d := newTestDownloader(&Downloader{cfg: cfg})
	if err := (realMedia{d: d}).rewriteLyrics(context.Background(), path, "[00:01.00]new"); err != nil {
		t.Fatal(err)
	}
	tags := readTestMP4Tags(t, path)
	if tags.Lyrics != "[00:01.00]new" || tags.Title != "Song" || tags.Comment != "kept" {
		t.Fatalf("tags = lyrics %q, title %q, comment %q; want the new lyrics and the rest kept", tags.Lyrics, tags.Title, tags.Comment)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(after, payload) {
		t.Fatal("the media payload changed")
	}
	if entries, _ := os.ReadDir(cfg.Download.TempDir); len(entries) != 0 {
		t.Fatalf("temp dir keeps %d files, want the copy gone", len(entries))
	}
}

func TestWriteMP4TagsCatalogIDFastAndLegacyPaths(t *testing.T) {
	t.Parallel()
	const wantCatalogID int32 = 149257852
	payload := bytes.Repeat([]byte("audio-payload-"), 256)

	t.Run("tail-moov-fast-path", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "tail.m4a")
		base := metadataTestMP4(payload, false)
		if err := os.WriteFile(path, base, 0o644); err != nil {
			t.Fatal(err)
		}
		tags := &mp4tag.MP4Tags{
			Title:          "Track",
			ItunesAlbumID:  149257850,
			ItunesArtistID: 654321,
			Pictures: []*mp4tag.MP4Picture{{
				Format: mp4tag.ImageTypeAuto,
				Data:   append([]byte("\x89PNG"), []byte("cover")...),
			}},
		}
		if err := writeMP4TagsWithCatalogID(path, tags, wantCatalogID); err != nil {
			t.Fatalf("writeMP4TagsWithCatalogID: %v", err)
		}
		if got := readMP4CatalogID(path); got != wantCatalogID {
			t.Fatalf("readMP4CatalogID = %d, want %d", got, wantCatalogID)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		cnAtom := findTestMP4Box(raw, "moov", "udta", "meta", "ilst", "cnID")
		if want := encodeCatalogIDAtom(wantCatalogID); !bytes.Equal(cnAtom, want) {
			t.Fatalf("cnID atom = %x, want %x", cnAtom, want)
		}
		gotTags := readTestMP4Tags(t, path)
		if gotTags.Title != "Track" || gotTags.ItunesAlbumID != 149257850 || gotTags.ItunesArtistID != 654321 || len(gotTags.Pictures) != 1 {
			t.Fatalf("tags = %+v", gotTags)
		}
	})

	t.Run("moov-before-mdat-legacy-path", func(t *testing.T) {
		ftyp := mp4Box("ftyp", append([]byte("M4A \x00\x00\x00\x00M4A "), []byte("mp42")...))
		moov := metadataTestMoov(len(payload), 0)
		mediaOffset := uint32(len(ftyp) + len(moov) + 8)
		moov = metadataTestMoov(len(payload), mediaOffset)
		fixture := append(append(ftyp, moov...), mp4Box("mdat", payload)...)

		path := filepath.Join(t.TempDir(), "faststart.m4a")
		if err := os.WriteFile(path, fixture, 0o644); err != nil {
			t.Fatal(err)
		}
		tags := &mp4tag.MP4Tags{Title: "Faststart Track", ItunesAlbumID: 149257850}
		if err := writeMP4TagsWithCatalogID(path, tags, wantCatalogID); err != nil {
			t.Fatalf("writeMP4TagsWithCatalogID: %v", err)
		}
		if got := readMP4CatalogID(path); got != wantCatalogID {
			t.Fatalf("readMP4CatalogID = %d, want %d", got, wantCatalogID)
		}
		written, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		boxes, err := readTopLevelMP4Boxes(bytes.NewReader(written), int64(len(written)))
		if err != nil {
			t.Fatal(err)
		}
		var mdat topLevelMP4Box
		for _, box := range boxes {
			if box.typ == "mdat" {
				mdat = box
			}
		}
		stco := findTestMP4Box(written, "moov", "trak", "mdia", "minf", "stbl", "stco")
		if len(stco) < 20 {
			t.Fatalf("invalid stco: %d bytes", len(stco))
		}
		if got, want := binary.BigEndian.Uint32(stco[16:20]), uint32(mdat.start+mdat.headerSize); got != want {
			t.Fatalf("stco offset = %d, want mdat payload offset %d", got, want)
		}
		if got := readTestMP4Tags(t, path); got.Title != "Faststart Track" || got.ItunesAlbumID != 149257850 {
			t.Fatalf("tags = %+v", got)
		}
	})
}

func TestRewriteLyricsPreservesCatalogID(t *testing.T) {
	t.Parallel()
	const wantCatalogID int32 = 987654321
	payload := bytes.Repeat([]byte("audio-payload-"), 256)

	for _, layout := range []string{"tail-moov", "moov-before-mdat"} {
		t.Run(layout, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "01. Song.m4a")
			var base []byte
			if layout == "tail-moov" {
				base = metadataTestMP4(payload, false)
			} else {
				ftyp := mp4Box("ftyp", append([]byte("M4A \x00\x00\x00\x00M4A "), []byte("mp42")...))
				moov := metadataTestMoov(len(payload), 0)
				moov = metadataTestMoov(len(payload), uint32(len(ftyp)+len(moov)+8))
				base = append(append(ftyp, moov...), mp4Box("mdat", payload)...)
			}
			if err := os.WriteFile(path, base, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := writeMP4TagsWithCatalogID(path, &mp4tag.MP4Tags{
				Title:         "Song",
				ItunesAlbumID: 111222,
				Lyrics:        "[00:01.00]old",
			}, wantCatalogID); err != nil {
				t.Fatal(err)
			}
			if err := writeMP4Tags(path, &mp4tag.MP4Tags{Lyrics: "[00:01.00]updated"}); err != nil {
				t.Fatalf("rewrite tags: %v", err)
			}
			if got := readMP4CatalogID(path); got != wantCatalogID {
				t.Fatalf("readMP4CatalogID after lyrics rewrite = %d, want %d", got, wantCatalogID)
			}
			gotTags := readTestMP4Tags(t, path)
			if gotTags.Lyrics != "[00:01.00]updated" || gotTags.Title != "Song" || gotTags.ItunesAlbumID != 111222 {
				t.Fatalf("tags after rewrite = %+v", gotTags)
			}
		})
	}
}

func TestWriteMetadataCatalogIDEdgeCases(t *testing.T) {
	t.Parallel()
	p := newMP4Processor(config.Default())
	payload := bytes.Repeat([]byte("audio-payload-"), 128)
	base := metadataTestMP4(payload, false)

	cases := []struct {
		name   string
		songID string
		wantID int32
	}{
		{name: "valid", songID: "149257852", wantID: 149257852},
		{name: "empty", songID: "", wantID: 0},
		{name: "non-numeric", songID: "l.song-1", wantID: 0},
		{name: "int32-overflow", songID: "3000000000", wantID: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "track.m4a")
			if err := os.WriteFile(path, base, 0o644); err != nil {
				t.Fatal(err)
			}
			song := applemusic.Song{
				ID:          tc.songID,
				Name:        "Test Song",
				ArtistName:  "Test Artist",
				AlbumName:   "Test Album",
				AlbumID:     "100000",
				ArtistID:    "200000",
				TrackNumber: 1,
			}
			if err := p.writeMetadata(context.Background(), path, song, "", nil); err != nil {
				t.Fatalf("writeMetadata: %v", err)
			}
			if got := readMP4CatalogID(path); got != tc.wantID {
				t.Fatalf("readMP4CatalogID = %d, want %d", got, tc.wantID)
			}
			if tc.wantID == 0 {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if cnAtom := findTestMP4Box(raw, "moov", "udta", "meta", "ilst", "cnID"); len(cnAtom) != 0 {
					t.Fatalf("expected cnID atom to be omitted, got %x", cnAtom)
				}
			}
		})
	}
}

type largeMoovReaderAt struct {
	prefix     []byte
	freeOffset int64
	freeSize   int64
	suffix     []byte
	totalSize  int64
}

func (r largeMoovReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= r.totalSize {
		return 0, io.EOF
	}
	n := 0
	for len(p) > 0 && off < r.totalSize {
		switch {
		case off < r.freeOffset:
			k := copy(p, r.prefix[off:])
			p, off, n = p[k:], off+int64(k), n+k
		case off < r.freeOffset+8:
			var hdr [8]byte
			binary.BigEndian.PutUint32(hdr[:4], uint32(r.freeSize))
			copy(hdr[4:8], "free")
			k := copy(p, hdr[off-r.freeOffset:])
			p, off, n = p[k:], off+int64(k), n+k
		case off < r.freeOffset+r.freeSize:
			rem := r.freeOffset + r.freeSize - off
			k := len(p)
			if int64(k) > rem {
				k = int(rem)
			}
			clear(p[:k])
			p, off, n = p[k:], off+int64(k), n+k
		default:
			sufOff := off - (r.freeOffset + r.freeSize)
			k := copy(p, r.suffix[sufOff:])
			p, off, n = p[k:], off+int64(k), n+k
		}
	}
	return n, nil
}

func TestReadMP4CatalogIDAtomSkipsHugeMoovPayload(t *testing.T) {
	t.Parallel()
	const wantID int32 = 149257852
	ftyp := mp4Box("ftyp", append([]byte("M4A \x00\x00\x00\x00M4A "), []byte("mp42")...))
	mdat := mp4Box("mdat", []byte("audio"))
	wantAtom := encodeCatalogIDAtom(wantID)
	ilst := mp4Box("ilst", wantAtom)
	meta := mp4Box("meta", append(fullBoxHeader(), ilst...))
	udta := mp4Box("udta", meta)

	const virtualFreeSize = 65 << 20
	moovSize := int64(8) + virtualFreeSize + int64(len(udta))
	var moovHdr [8]byte
	binary.BigEndian.PutUint32(moovHdr[:4], uint32(moovSize))
	copy(moovHdr[4:8], "moov")

	prefix := append(append(ftyp, mdat...), moovHdr[:]...)
	reader := largeMoovReaderAt{
		prefix:     prefix,
		freeOffset: int64(len(prefix)),
		freeSize:   virtualFreeSize,
		suffix:     udta,
		totalSize:  int64(len(prefix)) + virtualFreeSize + int64(len(udta)),
	}
	got := readMP4CatalogIDAtomFromReader(reader, reader.totalSize)
	if !bytes.Equal(got, wantAtom) {
		t.Fatalf("readMP4CatalogIDAtomFromReader = %x, want %x", got, wantAtom)
	}
}

func TestRewriteLyricsPreservesRaw64BitCatalogIDAtom(t *testing.T) {
	t.Parallel()
	const want64ID uint64 = 6814997425
	var atom64 [32]byte
	binary.BigEndian.PutUint32(atom64[0:4], 32)
	copy(atom64[4:8], "cnID")
	binary.BigEndian.PutUint32(atom64[8:12], 24)
	copy(atom64[12:16], "data")
	binary.BigEndian.PutUint32(atom64[16:20], 0x15)
	binary.BigEndian.PutUint64(atom64[24:32], want64ID)

	payload := bytes.Repeat([]byte("audio-payload-"), 256)
	path := filepath.Join(t.TempDir(), "01. 64bit.m4a")
	if err := os.WriteFile(path, metadataTestMP4(payload, false), 0o644); err != nil {
		t.Fatal(err)
	}
	ok, err := writeMP4TagsFastWithCatalogIDAtom(path, &mp4tag.MP4Tags{
		Title:  "64-bit ID Song",
		Lyrics: "[00:01.00]old",
	}, atom64[:])
	if err != nil || !ok {
		t.Fatalf("seed 64-bit cnID: ok=%v err=%v", ok, err)
	}

	if err := writeMP4Tags(path, &mp4tag.MP4Tags{Lyrics: "[00:01.00]updated"}); err != nil {
		t.Fatalf("rewrite lyrics: %v", err)
	}
	if got := readMP4CatalogIDAtom(path); !bytes.Equal(got, atom64[:]) {
		t.Fatalf("cnID atom after rewrite = %x, want %x", got, atom64[:])
	}
	if got := readTestMP4Tags(t, path); got.Lyrics != "[00:01.00]updated" || got.Title != "64-bit ID Song" {
		t.Fatalf("tags after rewrite = %+v", got)
	}
}

type rawFreeformAtom struct {
	mean   string
	name   string
	values []string
	types  []uint32
}

// readRawFreeformAtoms parses moov.udta.meta.ilst directly from raw MP4 bytes
// so tests verify exact atom count, namespace, UTF-8 data types, and value
// order independently of go-mp4tag's own reader.
func readRawFreeformAtoms(t *testing.T, path string) []rawFreeformAtom {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	ilst := findTestMP4Box(raw, "moov", "udta", "meta", "ilst")
	if len(ilst) < 8 {
		t.Fatalf("missing ilst box in %s", path)
	}
	var atoms []rawFreeformAtom
	for off := 8; off < len(ilst); {
		typ, boxEnd, hdr, err := nextMP4Box(ilst, off, len(ilst))
		if err != nil {
			t.Fatalf("parse ilst child at %d: %v", off, err)
		}
		if typ == "----" {
			var atom rawFreeformAtom
			for c := off + hdr; c < boxEnd; {
				ctyp, cend, chdr, err := nextMP4Box(ilst, c, boxEnd)
				if err != nil {
					t.Fatalf("parse ---- child at %d: %v", c, err)
				}
				payload := ilst[c+chdr : cend]
				switch ctyp {
				case "mean":
					if len(payload) < 4 {
						t.Fatalf("short mean box: %x", payload)
					}
					atom.mean = string(payload[4:])
				case "name":
					if len(payload) < 4 {
						t.Fatalf("short name box: %x", payload)
					}
					atom.name = string(payload[4:])
				case "data":
					if len(payload) < 8 {
						t.Fatalf("short data box: %x", payload)
					}
					atom.types = append(atom.types, binary.BigEndian.Uint32(payload[:4]))
					atom.values = append(atom.values, string(payload[8:]))
				}
				c = cend
			}
			atoms = append(atoms, atom)
		}
		off = boxEnd
	}
	return atoms
}

func readRawAtomUTF8(t *testing.T, raw []byte, atomType string) string {
	t.Helper()
	box := findTestMP4Box(raw, "moov", "udta", "meta", "ilst", atomType)
	if len(box) < 24 {
		t.Fatalf("missing or short %q atom: %x", atomType, box)
	}
	dataBox := findTestMP4Box(box[8:], "data")
	if len(dataBox) < 16 {
		t.Fatalf("missing or short data box inside %q: %x", atomType, box)
	}
	return string(dataBox[16:])
}

func findRawFreeformAtoms(atoms []rawFreeformAtom, name string) []rawFreeformAtom {
	var matched []rawFreeformAtom
	for _, a := range atoms {
		if a.name == name {
			matched = append(matched, a)
		}
	}
	return matched
}

func assertSingleFreeformAtom(t *testing.T, atoms []rawFreeformAtom, name string, want []string) {
	t.Helper()
	matched := findRawFreeformAtoms(atoms, name)
	if len(want) == 0 {
		if len(matched) != 0 {
			t.Fatalf("found %d %q freeform atom(s) %+v, want none", len(matched), name, matched)
		}
		return
	}
	if len(matched) != 1 {
		t.Fatalf("found %d %q freeform atoms, want exactly 1: %+v", len(matched), name, matched)
	}
	got := matched[0]
	if got.mean != "com.apple.iTunes" {
		t.Fatalf("%q mean = %q, want com.apple.iTunes", name, got.mean)
	}
	if len(got.values) != len(want) {
		t.Fatalf("%q data values = %q, want %q", name, got.values, want)
	}
	for i := range want {
		if got.types[i] != 1 {
			t.Fatalf("%q data[%d] type = %d, want 1 (UTF-8)", name, i, got.types[i])
		}
		if got.values[i] != want[i] {
			t.Fatalf("%q data[%d] = %q, want %q", name, i, got.values[i], want[i])
		}
	}
}

func TestWriteMetadataMultiArtistTagsAndSeparator(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("audio-payload-"), 256)
	for _, layout := range []struct {
		name      string
		moovFirst bool
	}{
		{name: "tail-moov-fast", moovFirst: false},
		{name: "front-moov-legacy", moovFirst: true},
	} {
		t.Run(layout.name, func(t *testing.T) {
			base := metadataTestMP4(payload, layout.moovFirst)

			t.Run("default separator keeps Apple credit and writes multi-data ARTISTS and ALBUMARTISTS", func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "track.m4a")
				if err := os.WriteFile(path, base, 0o644); err != nil {
					t.Fatal(err)
				}
				p := newMP4Processor(config.Default())
				song := applemusic.Song{
					ID:           "149257852",
					Name:         "360",
					ArtistName:   "Charli xcx, Robyn & Yung Lean",
					Artists:      []string{"Charli xcx", "Robyn", "Yung Lean"},
					AlbumName:    "Brat",
					AlbumArtist:  "Charli xcx & Robyn",
					AlbumArtists: []string{"Charli xcx", "Robyn"},
					TrackNumber:  1,
				}
				if err := p.writeMetadata(context.Background(), path, song, "[00:01.00]old", nil); err != nil {
					t.Fatalf("writeMetadata: %v", err)
				}
				got := readTestMP4Tags(t, path)
				if got.Artist != "Charli xcx, Robyn & Yung Lean" || got.AlbumArtist != "Charli xcx & Robyn" {
					t.Fatalf("default tags = Artist:%q AlbumArtist:%q", got.Artist, got.AlbumArtist)
				}
				atoms := readRawFreeformAtoms(t, path)
				assertSingleFreeformAtom(t, atoms, "ARTISTS", []string{"Charli xcx", "Robyn", "Yung Lean"})
				assertSingleFreeformAtom(t, atoms, "ALBUMARTISTS", []string{"Charli xcx", "Robyn"})

				// Two consecutive lyrics-only rewrites must preserve multi-data atoms and cnID without duplicating values.
				for _, lrc := range []string{"[00:01.00]rev1", "[00:01.00]rev2"} {
					if err := writeMP4Tags(path, &mp4tag.MP4Tags{Lyrics: lrc}); err != nil {
						t.Fatalf("rewrite lyrics %q: %v", lrc, err)
					}
				}
				atomsAfter := readRawFreeformAtoms(t, path)
				assertSingleFreeformAtom(t, atomsAfter, "ARTISTS", []string{"Charli xcx", "Robyn", "Yung Lean"})
				assertSingleFreeformAtom(t, atomsAfter, "ALBUMARTISTS", []string{"Charli xcx", "Robyn"})
				if gotID := readMP4CatalogID(path); gotID != 149257852 {
					t.Fatalf("cnID after lyrics rewrites = %d, want 149257852", gotID)
				}
			})

			t.Run("configured separator formats ©ART and aART while preserving sort and performer", func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "track.m4a")
				if err := os.WriteFile(path, base, 0o644); err != nil {
					t.Fatal(err)
				}
				cfg := config.Default()
				cfg.Download.ArtistSeparator = "; "
				p := newMP4Processor(cfg)
				song := applemusic.Song{
					ID:           "149257853",
					Name:         "360",
					ArtistName:   "Charli xcx, Robyn & Yung Lean",
					Artists:      []string{"Charli xcx", "Robyn", "Yung Lean"},
					AlbumName:    "Brat",
					AlbumArtist:  "Charli xcx & Robyn",
					AlbumArtists: []string{"Charli xcx", "Robyn"},
					TrackNumber:  1,
				}
				if err := p.writeMetadata(context.Background(), path, song, "", nil); err != nil {
					t.Fatalf("writeMetadata: %v", err)
				}
				got := readTestMP4Tags(t, path)
				if got.Artist != "Charli xcx; Robyn; Yung Lean" {
					t.Fatalf("Artist = %q, want Charli xcx; Robyn; Yung Lean", got.Artist)
				}
				if got.AlbumArtist != "Charli xcx; Robyn" {
					t.Fatalf("AlbumArtist = %q, want Charli xcx; Robyn", got.AlbumArtist)
				}
				if got.Custom["PERFORMER"] != "Charli xcx, Robyn & Yung Lean" {
					t.Fatalf("PERFORMER mutated: %q", got.Custom["PERFORMER"])
				}
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if gotSoar := readRawAtomUTF8(t, raw, "soar"); gotSoar != "Charli xcx, Robyn & Yung Lean" {
					t.Fatalf("soar = %q, want original Apple credit", gotSoar)
				}
				if gotSoaa := readRawAtomUTF8(t, raw, "soaa"); gotSoaa != "Charli xcx & Robyn" {
					t.Fatalf("soaa = %q, want original Apple album credit", gotSoaa)
				}
				atoms := readRawFreeformAtoms(t, path)
				assertSingleFreeformAtom(t, atoms, "ARTISTS", []string{"Charli xcx", "Robyn", "Yung Lean"})
				assertSingleFreeformAtom(t, atoms, "ALBUMARTISTS", []string{"Charli xcx", "Robyn"})
			})

			t.Run("single band with ampersand and compilation album stay intact", func(t *testing.T) {
				cfg := config.Default()
				cfg.Download.ArtistSeparator = "; "
				p := newMP4Processor(cfg)

				bandPath := filepath.Join(t.TempDir(), "band.m4a")
				if err := os.WriteFile(bandPath, base, 0o644); err != nil {
					t.Fatal(err)
				}
				bandSong := applemusic.Song{
					ID:           "100",
					Name:         "The Boxer",
					ArtistName:   "Simon & Garfunkel",
					Artists:      []string{"Simon & Garfunkel"},
					AlbumName:    "Bridge Over Troubled Water",
					AlbumArtist:  "Simon & Garfunkel",
					AlbumArtists: []string{"Simon & Garfunkel"},
				}
				if err := p.writeMetadata(context.Background(), bandPath, bandSong, "", nil); err != nil {
					t.Fatalf("writeMetadata band: %v", err)
				}
				gotBand := readTestMP4Tags(t, bandPath)
				if gotBand.Artist != "Simon & Garfunkel" || gotBand.AlbumArtist != "Simon & Garfunkel" {
					t.Fatalf("band tags = Artist:%q AlbumArtist:%q", gotBand.Artist, gotBand.AlbumArtist)
				}
				bandAtoms := readRawFreeformAtoms(t, bandPath)
				assertSingleFreeformAtom(t, bandAtoms, "ARTISTS", nil)
				assertSingleFreeformAtom(t, bandAtoms, "ALBUMARTISTS", nil)

				compPath := filepath.Join(t.TempDir(), "comp.m4a")
				if err := os.WriteFile(compPath, base, 0o644); err != nil {
					t.Fatal(err)
				}
				compSong := applemusic.Song{
					ID:           "101",
					Name:         "Take On Me",
					ArtistName:   "a-ha & Morten Harket",
					Artists:      []string{"a-ha", "Morten Harket"},
					AlbumName:    "80's Pop Classics",
					AlbumArtist:  "Various Artists",
					AlbumArtists: nil,
				}
				if err := p.writeMetadata(context.Background(), compPath, compSong, "", nil); err != nil {
					t.Fatalf("writeMetadata compilation: %v", err)
				}
				gotComp := readTestMP4Tags(t, compPath)
				if gotComp.Artist != "a-ha; Morten Harket" || gotComp.AlbumArtist != "Various Artists" {
					t.Fatalf("compilation tags = Artist:%q AlbumArtist:%q", gotComp.Artist, gotComp.AlbumArtist)
				}
				compAtoms := readRawFreeformAtoms(t, compPath)
				assertSingleFreeformAtom(t, compAtoms, "ARTISTS", []string{"a-ha", "Morten Harket"})
				assertSingleFreeformAtom(t, compAtoms, "ALBUMARTISTS", nil)
			})

			t.Run("full re-tag replaces ARTISTS cleanly without duplicating values or dropping unrelated custom atoms", func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "retag.m4a")
				if err := os.WriteFile(path, base, 0o644); err != nil {
					t.Fatal(err)
				}
				// Seed an unrelated multi-value custom atom and initial ARTISTS.
				if err := writeMP4TagsWithCatalogID(path, &mp4tag.MP4Tags{
					Title:       "Seed",
					Custom:      map[string]string{"KEEPME": "v1", "ARTISTS": "Old1"},
					OtherCustom: map[string][]string{"KEEPME": {"v2"}, "ARTISTS": {"Old2", "Old3"}},
				}, 999); err != nil {
					t.Fatalf("seed tags: %v", err)
				}

				p := newMP4Processor(config.Default())
				// Re-tag from 3 old artists to 2 new artists.
				if err := p.writeMetadata(context.Background(), path, applemusic.Song{
					ID:           "999",
					Name:         "Retagged",
					ArtistName:   "Alpha & Beta",
					Artists:      []string{"Alpha", "Beta"},
					AlbumName:    "Album",
					AlbumArtist:  "Alpha & Beta",
					AlbumArtists: []string{"Alpha", "Beta"},
				}, "", nil); err != nil {
					t.Fatalf("retag 3->2: %v", err)
				}
				atoms := readRawFreeformAtoms(t, path)
				assertSingleFreeformAtom(t, atoms, "ARTISTS", []string{"Alpha", "Beta"})
				assertSingleFreeformAtom(t, atoms, "ALBUMARTISTS", []string{"Alpha", "Beta"})
				assertSingleFreeformAtom(t, atoms, "KEEPME", []string{"v1", "v2"})

				// Re-tag from 2 artists down to 1 artist: ARTISTS and ALBUMARTISTS must be removed.
				if err := p.writeMetadata(context.Background(), path, applemusic.Song{
					ID:           "999",
					Name:         "Solo",
					ArtistName:   "Alpha",
					Artists:      []string{"Alpha"},
					AlbumName:    "Album",
					AlbumArtist:  "Alpha",
					AlbumArtists: []string{"Alpha"},
				}, "", nil); err != nil {
					t.Fatalf("retag 2->1: %v", err)
				}
				atomsSolo := readRawFreeformAtoms(t, path)
				assertSingleFreeformAtom(t, atomsSolo, "ARTISTS", nil)
				assertSingleFreeformAtom(t, atomsSolo, "ALBUMARTISTS", nil)
				assertSingleFreeformAtom(t, atomsSolo, "KEEPME", []string{"v1", "v2"})
				if gotID := readMP4CatalogID(path); gotID != 999 {
					t.Fatalf("cnID after retags = %d, want 999", gotID)
				}
			})
		})
	}
}

func TestRewriteLyricsSkipsUnchangedTrackAndUpdatesOnChange(t *testing.T) {
	t.Parallel()
	base := metadataTestMP4(bytes.Repeat([]byte("audio-data-"), 4096), false)
	dir := t.TempDir()
	path := filepath.Join(dir, "track.m4a")
	if err := os.WriteFile(path, base, 0o644); err != nil {
		t.Fatal(err)
	}
	const initialLyrics = "[00:01.00]Hello\n[00:02.00]World"
	if err := writeMP4Tags(path, &mp4tag.MP4Tags{Title: "Song", Lyrics: initialLyrics}); err != nil {
		t.Fatal(err)
	}
	if got, ok := readMP4Lyrics(path); !ok || got != initialLyrics {
		t.Fatalf("readMP4Lyrics = (%q, %v), want (%q, true)", got, ok, initialLyrics)
	}

	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	d := newTestDownloader(&Downloader{cfg: cfg})
	m := realMedia{d: d}

	oldTime := time.Now().Add(-10 * time.Second).Truncate(time.Second)
	if err := os.Chtimes(path, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.rewriteLyrics(context.Background(), path, initialLyrics); err != nil {
		t.Fatalf("rewriteLyrics no-op: %v", err)
	}
	afterNoop, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterNoop) || !afterNoop.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatal("rewriteLyrics rewrote the file even though embedded lyrics matched")
	}

	// Small lyrics update fits inside the 16 KiB head free padding: must
	// update in place with zero mdat copy (same inode).
	const updatedLyrics = "[00:01.00]Updated\n[00:02.00]Lyrics"
	if err := m.rewriteLyrics(context.Background(), path, updatedLyrics); err != nil {
		t.Fatalf("rewriteLyrics update: %v", err)
	}
	afterUpdate, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(beforeInfo, afterUpdate) {
		t.Fatal("rewriteLyrics unexpectedly replaced file inode instead of using in-place head free padding")
	}
	if got, ok := readMP4Lyrics(path); !ok || got != updatedLyrics {
		t.Fatalf("readMP4Lyrics after update = (%q, %v), want (%q, true)", got, ok, updatedLyrics)
	}
	if gotTitle := readTestMP4Tags(t, path).Title; gotTitle != "Song" {
		t.Fatalf("title after rewriteLyrics = %q, want Song", gotTitle)
	}

	// Oversized lyrics (> 16 KiB padding) must cleanly stream-remux into a new
	// faststart file with refreshed 16 KiB free padding and intact payload/tags.
	hugeLyrics := string(bytes.Repeat([]byte("[00:01.00]Long synced lyric line\n"), 800))
	if err := m.rewriteLyrics(context.Background(), path, hugeLyrics); err != nil {
		t.Fatalf("rewriteLyrics overflow: %v", err)
	}
	afterOverflow, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(beforeInfo, afterOverflow) {
		t.Fatal("rewriteLyrics overflow unexpectedly kept old inode instead of atomic faststart remux")
	}
	if got, ok := readMP4Lyrics(path); !ok || got != hugeLyrics {
		t.Fatalf("readMP4Lyrics after overflow mismatch (ok=%v len=%d want=%d)", ok, len(got), len(hugeLyrics))
	}
	if gotTitle := readTestMP4Tags(t, path).Title; gotTitle != "Song" {
		t.Fatalf("title after overflow rewriteLyrics = %q, want Song", gotTitle)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	boxes, err := readTopLevelMP4Boxes(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) != 4 || boxes[0].typ != "ftyp" || boxes[1].typ != "moov" || boxes[2].typ != "free" || boxes[3].typ != "mdat" {
		t.Fatalf("boxes after overflow rewriteLyrics = %+v, want [ftyp moov free mdat]", boxes)
	}
	if boxes[2].size != faststartFreePaddingBytes {
		t.Fatalf("refreshed free padding = %d, want %d", boxes[2].size, faststartFreePaddingBytes)
	}
}

func TestWriteMP4TagsHeadFreeGapBoundaries(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("boundary-audio-"), 256)
	tags := &mp4tag.MP4Tags{Title: "Boundary Track", Artist: "Artist"}

	// First determine exact tagged moov byte size by tagging a scratch copy.
	probePath := filepath.Join(t.TempDir(), "probe.m4a")
	if err := os.WriteFile(probePath, metadataHeadSlotTestMP4(payload, 4096), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeMP4Tags(probePath, tags); err != nil {
		t.Fatal(err)
	}
	probeRaw, err := os.ReadFile(probePath)
	if err != nil {
		t.Fatal(err)
	}
	probeBoxes, err := readTopLevelMP4Boxes(bytes.NewReader(probeRaw), int64(len(probeRaw)))
	if err != nil {
		t.Fatal(err)
	}
	taggedMoovSize := int(probeBoxes[1].size)
	baseMoovSize := len(metadataTestMoov(len(payload), 0))
	delta := taggedMoovSize - baseMoovSize
	if delta <= 0 {
		t.Fatalf("expected tagged moov (%d) > base moov (%d)", taggedMoovSize, baseMoovSize)
	}

	cases := []struct {
		name     string
		gap      int
		wantMode mp4TagWriteMode
	}{
		{name: "exact-fit-0B", gap: 0, wantMode: mp4TagModeInPlaceHead},
		{name: "illegal-1B-gap", gap: 1, wantMode: mp4TagModeStreamFaststart},
		{name: "illegal-4B-gap", gap: 4, wantMode: mp4TagModeStreamFaststart},
		{name: "illegal-7B-gap", gap: 7, wantMode: mp4TagModeStreamFaststart},
		{name: "min-free-8B", gap: 8, wantMode: mp4TagModeInPlaceHead},
		{name: "comfort-free-64B", gap: 64, wantMode: mp4TagModeInPlaceHead},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			freeSize := delta + tc.gap
			if freeSize < 8 {
				t.Fatalf("fixture freeSize=%d < 8", freeSize)
			}
			path := filepath.Join(t.TempDir(), tc.name+".m4a")
			if err := os.WriteFile(path, metadataHeadSlotTestMP4(payload, freeSize), 0o644); err != nil {
				t.Fatal(err)
			}
			mode, err := writeMP4TagsFastMode(context.Background(), path, tags, nil, nil, nil, "")
			if err != nil {
				t.Fatalf("writeMP4TagsFastMode(%s): %v", tc.name, err)
			}
			if mode != tc.wantMode {
				t.Fatalf("mode = %d, want %d", mode, tc.wantMode)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			boxes, err := readTopLevelMP4Boxes(bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				t.Fatalf("invalid MP4 box layout after %s: %v", tc.name, err)
			}
			var mdat topLevelMP4Box
			for _, b := range boxes {
				if b.typ == "mdat" {
					mdat = b
				}
			}
			if boxes[0].typ != "ftyp" || boxes[1].typ != "moov" || mdat.start <= boxes[1].start {
				t.Fatalf("unexpected non-faststart boxes: %+v", boxes)
			}
			stco := findTestMP4Box(raw, "moov", "trak", "mdia", "minf", "stbl", "stco")
			if got, want := binary.BigEndian.Uint32(stco[16:20]), uint32(mdat.start+mdat.headerSize); got != want {
				t.Fatalf("stco offset = %d, want %d", got, want)
			}
			if got := readTestMP4Tags(t, path).Title; got != tags.Title {
				t.Fatalf("title = %q, want %q", got, tags.Title)
			}
		})
	}
}

func TestWriteMP4TagsCo64ShellDowngradeAndUpgrade(t *testing.T) {
	t.Parallel()
	payload := bytes.Repeat([]byte("co64-audio-"), 256)
	base := metadataTestMP4(payload, false)

	// Convert stco -> co64 in base fixture to exercise dummy-stco shell tagging
	// and automatic co64 -> stco downgrade for < 4 GiB files.
	stco := findTestMP4Box(base, "moov", "trak", "mdia", "minf", "stbl", "stco")
	if len(stco) != 20 {
		t.Fatalf("unexpected stco len %d", len(stco))
	}
	mediaOffset := uint64(binary.BigEndian.Uint32(stco[16:20]))
	baseBoxes, err := readTopLevelMP4Boxes(bytes.NewReader(base), int64(len(base)))
	if err != nil {
		t.Fatal(err)
	}
	moovBox := baseBoxes[2]
	origMoov := append([]byte(nil), base[moovBox.start:moovBox.start+moovBox.size]...)

	// Force a synthetic co64 moov with the same <4GiB offset.
	co64Moov, err := rebuildMoovWithRemappedOffsets(origMoov, []boxOffsetSpan{{
		oldStart: baseBoxes[1].start,
		oldEnd:   baseBoxes[1].start + baseBoxes[1].size,
		newStart: math.MaxUint32 + 1024,
	}})
	if err != nil {
		t.Fatalf("upgrade to co64: %v", err)
	}
	if len(findTestMP4Box(co64Moov, "moov", "trak", "mdia", "minf", "stbl", "co64")) == 0 {
		t.Fatal("expected stco -> co64 upgrade when offset > 0xFFFFFFFF")
	}
	if len(findTestMP4Box(co64Moov, "moov", "trak", "mdia", "minf", "stbl", "stco")) != 0 {
		t.Fatal("stco must be removed after co64 upgrade")
	}

	// Patch co64 entry back to real in-file mediaOffset so we can tag the file
	// on disk and verify co64 -> stco downgrade + dummy-stco shell tagging.
	co64Box := findTestMP4Box(co64Moov, "moov", "trak", "mdia", "minf", "stbl", "co64")
	binary.BigEndian.PutUint64(co64Box[16:24], mediaOffset)
	co64File := append(append([]byte(nil), base[:moovBox.start]...), co64Moov...)

	path := filepath.Join(t.TempDir(), "co64-tail.m4a")
	if err := os.WriteFile(path, co64File, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeMP4TagsWithCatalogID(path, &mp4tag.MP4Tags{Title: "From CO64"}, 778899); err != nil {
		t.Fatalf("writeMP4TagsWithCatalogID on co64 file: %v", err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	writtenBoxes, err := readTopLevelMP4Boxes(bytes.NewReader(written), int64(len(written)))
	if err != nil {
		t.Fatal(err)
	}
	if len(writtenBoxes) != 4 || writtenBoxes[0].typ != "ftyp" || writtenBoxes[1].typ != "moov" || writtenBoxes[2].typ != "free" || writtenBoxes[3].typ != "mdat" {
		t.Fatalf("boxes = %+v, want [ftyp moov free mdat]", writtenBoxes)
	}
	// < 4 GiB output must downgrade co64 back to 32-bit stco.
	if len(findTestMP4Box(written, "moov", "trak", "mdia", "minf", "stbl", "co64")) != 0 {
		t.Fatal("expected < 4 GiB faststart output to downgrade co64 to stco")
	}
	outSTCO := findTestMP4Box(written, "moov", "trak", "mdia", "minf", "stbl", "stco")
	if len(outSTCO) != 20 {
		t.Fatalf("missing downgraded stco")
	}
	outMdat := writtenBoxes[3]
	if got, want := binary.BigEndian.Uint32(outSTCO[16:20]), uint32(outMdat.start+outMdat.headerSize); got != want {
		t.Fatalf("stco offset = %d, want %d", got, want)
	}
	if got := readTestMP4Tags(t, path).Title; got != "From CO64" {
		t.Fatalf("title = %q, want From CO64", got)
	}
	if gotID := readMP4CatalogID(path); gotID != 778899 {
		t.Fatalf("cnID = %d, want 778899", gotID)
	}

	// Verify remapMoovChunkOffsetsForFaststart fixed-point convergence across
	// the 0xFFFFFFFF stco -> co64 boundary (where upgrading stco grows moov!).
	nearBoundaryMdat := topLevelMP4Box{
		typ:        "mdat",
		start:      0xFFFFF800,
		size:       4096,
		headerSize: 16,
	}
	boundaryMoov := metadataTestMoov(len(payload), uint32(nearBoundaryMdat.start+16))
	upgradedMoov, err := remapMoovChunkOffsetsForFaststart(boundaryMoov, 32, faststartFreePaddingBytes, []topLevelMP4Box{
		{typ: "mdat", start: 0, size: 0xFFFFF800, headerSize: 16},
		nearBoundaryMdat,
	})
	if err != nil {
		t.Fatalf("remap across 4GiB boundary: %v", err)
	}
	upCo64 := findTestMP4Box(upgradedMoov, "moov", "trak", "mdia", "minf", "stbl", "co64")
	if len(upCo64) != 24 {
		t.Fatalf("expected upgraded co64 box, got len %d", len(upCo64))
	}
	wantOff := uint64(32) + uint64(len(upgradedMoov)) + uint64(faststartFreePaddingBytes) + uint64(0xFFFFF800) + 16
	if gotOff := binary.BigEndian.Uint64(upCo64[16:24]); gotOff != wantOff {
		t.Fatalf("converged co64 offset = %d, want %d", gotOff, wantOff)
	}
}

func TestRemapMoovFourTrackCascading4GiBBoundary(t *testing.T) {
	t.Parallel()
	// Construct a 4-track moov whose 4 single-entry stco tables sit at
	// M+1, M, M-4, M-8 after the first pass so each iteration upgrades exactly
	// one table (+4 bytes), requiring 5 passes to confirm convergence.
	const maxU32 = uint64(0xFFFFFFFF)
	makeTrack := func(offset uint32) []byte {
		stco := make([]byte, 12)
		binary.BigEndian.PutUint32(stco[4:8], 1)
		binary.BigEndian.PutUint32(stco[8:12], offset)
		stbl := makeRawMP4Box("stbl", makeRawMP4Box("stco", stco))
		minf := makeRawMP4Box("minf", stbl)
		mdia := makeRawMP4Box("mdia", minf)
		return makeRawMP4Box("trak", mdia)
	}
	joinBoxes := func(parts ...[]byte) []byte {
		var buf bytes.Buffer
		for _, p := range parts {
			buf.Write(p)
		}
		return buf.Bytes()
	}
	baseMoovLen := int64(len(makeRawMP4Box("moov", joinBoxes(makeTrack(0), makeTrack(0), makeTrack(0), makeTrack(0)))))
	const ftypSize = int64(32)
	const freePad = int64(faststartFreePaddingBytes)
	baseNewMdatStart := ftypSize + baseMoovLen + freePad

	// Keep box1 and box2 non-overlapping in source coordinates: put box2's
	// uint32 source offsets in [4096, 1MiB) and box1's huge filler after 1MiB.
	fillerSize := int64(0xFFFF0000)
	box2OldStart := int64(4096)
	box2NewStartPass1 := baseNewMdatStart + fillerSize
	delta := int64(maxU32) - box2NewStartPass1
	if delta < 16 {
		t.Fatalf("unexpected delta %d", delta)
	}
	offs := []uint32{
		uint32(box2OldStart + delta + 1), // M + 1 (upgrades in pass 1)
		uint32(box2OldStart + delta),     // M     (upgrades in pass 2)
		uint32(box2OldStart + delta - 4), // M - 4 (upgrades in pass 3)
		uint32(box2OldStart + delta - 8), // M - 8 (upgrades in pass 4; pass 5 confirms)
	}
	moov := makeRawMP4Box("moov", joinBoxes(makeTrack(offs[0]), makeTrack(offs[1]), makeTrack(offs[2]), makeTrack(offs[3])))
	kept := []topLevelMP4Box{
		{typ: "mdat", start: 1 << 20, size: fillerSize, headerSize: 16},
		{typ: "mdat", start: box2OldStart, size: (1 << 20) - box2OldStart, headerSize: 8},
	}
	remapped, err := remapMoovChunkOffsetsForFaststart(moov, ftypSize, freePad, kept)
	if err != nil {
		t.Fatalf("4-track cascading 4GiB convergence failed: %v", err)
	}
	if got, want := len(remapped), len(moov)+16; got != want {
		t.Fatalf("remapped moov len = %d, want %d (4 stco->co64 upgrades)", got, want)
	}
}

func TestWriteMP4TagsFastSymlinkReplacesEntryWithoutMutatingTarget(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	targetPath := filepath.Join(dir, "target.m4a")
	linkPath := filepath.Join(dir, "link.m4a")
	payload := bytes.Repeat([]byte("symlink-audio-"), 128)
	origBytes := metadataHeadSlotTestMP4(payload, faststartFreePaddingBytes)
	if err := os.WriteFile(targetPath, origBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(targetPath, linkPath); err != nil {
		t.Skipf("symlink unsupported in test environment: %v", err)
	}
	mode, err := writeMP4TagsFastMode(context.Background(), linkPath, &mp4tag.MP4Tags{Title: "Link Replaced"}, nil, nil, nil, t.TempDir())
	if err != nil {
		t.Fatalf("writeMP4TagsFastMode(symlink): %v", err)
	}
	if mode != mp4TagModeStreamFaststart {
		t.Fatalf("mode = %d, want mp4TagModeStreamFaststart for symlink", mode)
	}
	lstat, err := os.Lstat(linkPath)
	if err != nil {
		t.Fatal(err)
	}
	if lstat.Mode()&os.ModeSymlink != 0 {
		t.Fatal("linkPath is still a symlink; expected atomic replacement of directory entry")
	}
	gotTarget, err := os.ReadFile(targetPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(gotTarget, origBytes) {
		t.Fatal("symlink target file was mutated instead of left untouched")
	}
	if got := readTestMP4Tags(t, linkPath).Title; got != "Link Replaced" {
		t.Fatalf("linkPath title = %q, want Link Replaced", got)
	}
}

func TestWriteMP4TagsFastStreamingRespectsContextCancelAndCleansParts(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "cancel.m4a")
	payload := bytes.Repeat([]byte("cancel-audio-"), 256)
	origBytes := metadataTestMP4(payload, false) // tail-moov forces streaming faststart
	if err := os.WriteFile(path, origBytes, 0o644); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := writeMP4TagsFastMode(ctx, path, &mp4tag.MP4Tags{Title: "Should Not Commit"}, nil, nil, nil, t.TempDir())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	afterBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterBytes, origBytes) {
		t.Fatal("cancelled streaming faststart modified original file")
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "cancel.m4a" {
		t.Fatalf("leftover temp files after cancel: %+v", entries)
	}
}

func TestRewriteLyricsSweepsStaleTrackPartWithoutRemovingSidecarPart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "01 Song.m4a")
	payload := bytes.Repeat([]byte("part-cleanup-"), 128)
	if err := os.WriteFile(path, metadataHeadSlotTestMP4(payload, faststartFreePaddingBytes), 0o644); err != nil {
		t.Fatal(err)
	}
	staleTrackPart := filepath.Join(dir, "01 Song.m4a.1234567890.part")
	activeSidecarPart := filepath.Join(dir, "01 Song.lrc.1234567890.part")
	if err := os.WriteFile(staleTrackPart, []byte("orphan"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(activeSidecarPart, []byte("staged-lrc"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	d := newTestDownloader(&Downloader{cfg: cfg})
	m := realMedia{d: d}
	if err := m.rewriteLyrics(context.Background(), path, "[00:01.00]Fresh"); err != nil {
		t.Fatalf("rewriteLyrics: %v", err)
	}
	if _, err := os.Stat(staleTrackPart); !os.IsNotExist(err) {
		t.Fatalf("stale track .part was not swept: err=%v", err)
	}
	if _, err := os.Stat(activeSidecarPart); err != nil {
		t.Fatalf("staged sidecar .part was unexpectedly deleted: %v", err)
	}
	// Shell temp files must live in TempDir, leaving no hidden dotfiles in dir.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".mp4tag-") {
			t.Fatalf("music library polluted with temp file %s", e.Name())
		}
	}
}

func TestWriteMP4TagsFormatErrOnNon32BitMdatRejectsLegacyFallback(t *testing.T) {
	t.Parallel()
	ftyp := makeRawMP4Box("ftyp", append([]byte("M4A \x00\x00\x00\x00"), []byte("M4A mp42isom")...))
	payload := bytes.Repeat([]byte("non32-audio-"), 64)

	buildMoovNoUdta := func(dataOff uint32) []byte {
		stco := make([]byte, 12)
		binary.BigEndian.PutUint32(stco[4:8], 1)
		binary.BigEndian.PutUint32(stco[8:12], dataOff)
		stbl := makeRawMP4Box("stbl", makeRawMP4Box("stco", stco))
		minf := makeRawMP4Box("minf", stbl)
		mdia := makeRawMP4Box("mdia", minf)
		return makeRawMP4Box("moov", makeRawMP4Box("trak", mdia))
	}

	t.Run("size0_extendsToEOF_mdat_missing_udta", func(t *testing.T) {
		t.Parallel()
		moov0 := buildMoovNoUdta(0)
		moov := buildMoovNoUdta(uint32(len(ftyp) + len(moov0) + 8))
		var mdatHdr [8]byte
		copy(mdatHdr[4:8], "mdat") // rawSize == 0 (extendsToEOF)
		fileBytes := append(append(append(append([]byte(nil), ftyp...), moov...), mdatHdr[:]...), payload...)
		path := filepath.Join(t.TempDir(), "size0.m4a")
		if err := os.WriteFile(path, fileBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := writeMP4TagsFastMode(context.Background(), path, &mp4tag.MP4Tags{Title: "No Crash"}, nil, nil, nil, t.TempDir())
		if !errors.Is(err, errUnsupportedMP4TagLayout) {
			t.Fatalf("err = %v, want errUnsupportedMP4TagLayout", err)
		}
		if err := writeMP4Tags(path, &mp4tag.MP4Tags{Title: "No Crash"}); !errors.Is(err, errUnsupportedMP4TagLayout) {
			t.Fatalf("writeMP4Tags err = %v, want errUnsupportedMP4TagLayout (must never fall into go-mp4tag infinite recursion)", err)
		}
	})

	t.Run("size1_extended64_mdat_missing_udta", func(t *testing.T) {
		t.Parallel()
		moov0 := buildMoovNoUdta(0)
		moov := buildMoovNoUdta(uint32(len(ftyp) + len(moov0) + 16))
		var mdatHdr [16]byte
		binary.BigEndian.PutUint32(mdatHdr[0:4], 1)
		copy(mdatHdr[4:8], "mdat")
		binary.BigEndian.PutUint64(mdatHdr[8:16], uint64(16+len(payload)))
		fileBytes := append(append(append(append([]byte(nil), ftyp...), moov...), mdatHdr[:]...), payload...)
		path := filepath.Join(t.TempDir(), "size1.m4a")
		if err := os.WriteFile(path, fileBytes, 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := writeMP4TagsFastMode(context.Background(), path, &mp4tag.MP4Tags{Title: "No Legacy"}, nil, nil, nil, t.TempDir())
		if !errors.Is(err, errUnsupportedMP4TagLayout) {
			t.Fatalf("err = %v, want errUnsupportedMP4TagLayout", err)
		}
	})
}

func TestWriteMetadataRespectsContextCancelOnStreamingFaststart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "cancel-meta.m4a")
	orig := metadataTestMP4(bytes.Repeat([]byte("meta-cancel-"), 128), false)
	if err := os.WriteFile(path, orig, 0o644); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := newMP4Processor(config.Default()).writeMetadata(ctx, path, applemusic.Song{ID: "123", Name: "Cancelled Track"}, "", nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("writeMetadata err = %v, want context.Canceled", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, orig) {
		t.Fatal("writeMetadata modified file despite canceled context")
	}
}

func TestEncodeTopLevelBoxHeaderPreserves64BitExtendedFree(t *testing.T) {
	t.Parallel()
	const extSize = int64(1)<<32 + 64
	extHdr := encodeTopLevelBoxHeader(topLevelMP4Box{typ: "free", size: extSize, headerSize: 16})
	if len(extHdr) != 16 {
		t.Fatalf("extended header len = %d, want 16", len(extHdr))
	}
	if got := binary.BigEndian.Uint32(extHdr[0:4]); got != 1 {
		t.Fatalf("extended size marker = %d, want 1", got)
	}
	if got := string(extHdr[4:8]); got != "free" {
		t.Fatalf("extended type = %q, want free", got)
	}
	if got := int64(binary.BigEndian.Uint64(extHdr[8:16])); got != extSize {
		t.Fatalf("extended size = %d, want %d", got, extSize)
	}

	stdHdr := encodeTopLevelBoxHeader(topLevelMP4Box{typ: "skip", size: 256, headerSize: 8})
	if len(stdHdr) != 8 || binary.BigEndian.Uint32(stdHdr[0:4]) != 256 || string(stdHdr[4:8]) != "skip" {
		t.Fatalf("unexpected 32-bit box header: %x", stdHdr)
	}
}
