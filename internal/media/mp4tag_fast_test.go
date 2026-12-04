package media

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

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
	base := metadataTestMP4(payload, false)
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
		write func(string, *mp4tag.MP4Tags) error
	}{
		{name: "legacy-whole-file", write: writeMP4TagsLegacy},
		{name: "tail-moov-fast-path", write: func(path string, tags *mp4tag.MP4Tags) error {
			used, err := writeMP4TagsFast(path, tags)
			if err == nil && !used {
				return fmt.Errorf("eligible benchmark fixture did not use fast path")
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
				if err := os.WriteFile(path, base, 0o644); err != nil {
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

func TestWriteMP4TagsFastMatchesLegacyWithoutTouchingMedia(t *testing.T) {
	payload := bytes.Repeat([]byte("audio-payload-"), 256*1024)
	base := metadataTestMP4(payload, false)
	dir := t.TempDir()
	fastPath := filepath.Join(dir, "fast.m4a")
	legacyPath := filepath.Join(dir, "legacy.m4a")
	if err := os.WriteFile(fastPath, base, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, base, 0o644); err != nil {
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
	for _, path := range []string{fastPath, legacyPath} {
		if err := writeMP4TagsLegacy(path, seed); err != nil {
			t.Fatalf("seed %s: %v", filepath.Base(path), err)
		}
	}

	before, err := os.ReadFile(fastPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeBoxes, err := readTopLevelMP4Boxes(bytes.NewReader(before), int64(len(before)))
	if err != nil {
		t.Fatal(err)
	}
	_, beforeMoov, ok := metadataTailLayout(beforeBoxes, int64(len(before)))
	if !ok {
		t.Fatal("test fixture is not eligible for the metadata tail fast path")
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

	used, err := writeMP4TagsFast(fastPath, update)
	if err != nil {
		t.Fatalf("fast write: %v", err)
	}
	if !used {
		t.Fatal("eligible tail-moov file unexpectedly used legacy fallback")
	}
	if err := writeMP4TagsLegacy(legacyPath, update); err != nil {
		t.Fatalf("legacy write: %v", err)
	}

	after, err := os.ReadFile(fastPath)
	if err != nil {
		t.Fatal(err)
	}
	// The whole prefix, including the multi-megabyte mdat, must remain byte-for-
	// byte untouched. Only the final moov is eligible to change.
	if !bytes.Equal(after[:beforeMoov.start], before[:beforeMoov.start]) {
		t.Fatal("fast metadata rewrite changed bytes before the final moov")
	}
	if afterSTCO := findTestMP4Box(after, "moov", "trak", "mdia", "minf", "stbl", "stco"); !bytes.Equal(afterSTCO, beforeSTCO) {
		t.Fatal("fast metadata rewrite changed chunk offsets for mdat-before-moov layout")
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

func TestWriteMP4TagsFallsBackForMoovBeforeMedia(t *testing.T) {
	payload := []byte("media sample")
	ftyp := mp4Box("ftyp", append([]byte("M4A \x00\x00\x00\x00M4A "), []byte("mp42")...))
	// Build once to learn the stable moov size, then rebuild stco with the actual
	// media offset. The legacy writer must shift this value when ilst grows.
	moov := metadataTestMoov(len(payload), 0)
	mediaOffset := uint32(len(ftyp) + len(moov) + 8)
	moov = metadataTestMoov(len(payload), mediaOffset)
	fixture := append(append(ftyp, moov...), mp4Box("mdat", payload)...)

	path := filepath.Join(t.TempDir(), "faststart.m4a")
	if err := os.WriteFile(path, fixture, 0o644); err != nil {
		t.Fatal(err)
	}
	used, err := writeMP4TagsFast(path, &mp4tag.MP4Tags{Title: "must not be written"})
	if err != nil {
		t.Fatalf("probe fast path: %v", err)
	}
	if used {
		t.Fatal("moov-before-mdat layout must not use the tail fast path")
	}
	if err := writeMP4Tags(path, &mp4tag.MP4Tags{Title: "Fallback Title"}); err != nil {
		t.Fatalf("fallback write: %v", err)
	}
	if got := readTestMP4Tags(t, path).Title; got != "Fallback Title" {
		t.Fatalf("fallback title = %q, want %q", got, "Fallback Title")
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
		t.Fatalf("invalid stco after fallback: %d bytes", len(stco))
	}
	if got, want := binary.BigEndian.Uint32(stco[16:20]), uint32(mdat.start+mdat.headerSize); got != want {
		t.Fatalf("fallback stco offset = %d, want mdat payload offset %d", got, want)
	}
}

func TestWriteMP4TagsFastRejectsTrailingBoxWithoutMutation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trailing-box.m4a")
	before := metadataTestMP4([]byte("media sample"), true)
	if err := os.WriteFile(path, before, 0o644); err != nil {
		t.Fatal(err)
	}

	used, err := writeMP4TagsFast(path, &mp4tag.MP4Tags{Title: "probe"})
	if err != nil {
		t.Fatalf("probe fast path: %v", err)
	}
	if used {
		t.Fatal("moov with a trailing top-level box must not use the fast path")
	}
	afterProbe, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(afterProbe, before) {
		t.Fatal("ineligible fast-path probe modified the source")
	}

	if err := writeMP4Tags(path, &mp4tag.MP4Tags{Title: "Fallback Title"}); err != nil {
		t.Fatalf("fallback write: %v", err)
	}
	if got := readTestMP4Tags(t, path).Title; got != "Fallback Title" {
		t.Fatalf("fallback title = %q, want %q", got, "Fallback Title")
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	boxes, err := readTopLevelMP4Boxes(bytes.NewReader(written), int64(len(written)))
	if err != nil {
		t.Fatal(err)
	}
	if len(boxes) == 0 || boxes[len(boxes)-1].typ != "free" {
		t.Fatal("legacy fallback did not preserve the trailing top-level box")
	}
}

func TestWriteMP4TagsRejectsUnsafeTopLevelSizesWithoutMutation(t *testing.T) {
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
	used, err := writeMP4TagsFast(path, &mp4tag.MP4Tags{Title: "Extended mdat"})
	if err != nil {
		t.Fatal(err)
	}
	if !used {
		t.Fatal("tail-moov file with extended mdat did not use fast path")
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(written[:mdat.start+16+int64(len(payload))], fixture[:mdat.start+16+int64(len(payload))]) {
		t.Fatal("fast metadata rewrite changed extended mdat bytes")
	}
	writtenBoxes, err := readTopLevelMP4Boxes(bytes.NewReader(written), int64(len(written)))
	if err != nil {
		t.Fatal(err)
	}
	ftyp, moov, ok := metadataTailLayout(writtenBoxes, int64(len(written)))
	if !ok {
		t.Fatal("tagged extended-mdat fixture lost its tail-moov layout")
	}
	// go-mp4tag itself cannot read an extended top-level mdat. Verify the tag
	// through the same normalized metadata shell the fast path intentionally
	// uses, while the prefix assertion above covers the real media bytes.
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

// go-mp4tag stores the iTunes album and artist IDs as int32. Catalog IDs that
// outgrow it are left out of the tags rather than wrapped.
func TestITunesTagIDFitsInt32(t *testing.T) {
	ctx := context.Background()
	if got := itunesTagID(ctx, "album_id", "1858184006"); got != 1858184006 {
		t.Fatalf("itunesTagID(1858184006) = %d", got)
	}
	if got := itunesTagID(ctx, "album_id", "2147483647"); got != 2147483647 {
		t.Fatalf("itunesTagID(max int32) = %d", got)
	}
	if got := itunesTagID(ctx, "album_id", "2147483648"); got != 0 {
		t.Fatalf("itunesTagID(2^31) = %d, want 0 (omitted)", got)
	}
	if got := itunesTagID(ctx, "artist_id", ""); got != 0 {
		t.Fatalf("itunesTagID(empty) = %d, want 0", got)
	}
}

func TestWriteMP4TagsCatalogIDFastAndLegacyPaths(t *testing.T) {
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
	if !os.SameFile(beforeInfo, afterNoop) {
		t.Fatal("rewriteLyrics rewrote the file even though embedded lyrics matched")
	}

	const updatedLyrics = "[00:01.00]Updated\n[00:02.00]Lyrics"
	if err := m.rewriteLyrics(context.Background(), path, updatedLyrics); err != nil {
		t.Fatalf("rewriteLyrics update: %v", err)
	}
	afterUpdate, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if os.SameFile(beforeInfo, afterUpdate) {
		t.Fatal("rewriteLyrics did not replace the file when lyrics changed")
	}
	if got, ok := readMP4Lyrics(path); !ok || got != updatedLyrics {
		t.Fatalf("readMP4Lyrics after update = (%q, %v), want (%q, true)", got, ok, updatedLyrics)
	}
	if gotTitle := readTestMP4Tags(t, path).Title; gotTitle != "Song" {
		t.Fatalf("title after rewriteLyrics = %q, want Song", gotTitle)
	}
}
