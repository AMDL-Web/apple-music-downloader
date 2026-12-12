package media

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
)

func TestReleaseTypeFromResolvedAlbum(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		single bool
		want   string
	}{
		{"Solo", true, "Single"},
		{"Patient Zero - Single", false, "Single"},
		{"Launch - EP", true, "EP"},
		{"Launch - EP (Deluxe)", false, "Album"},
		{"", false, ""},
	} {
		song := applemusic.Song{ID: "1", Name: "Track", AlbumID: "2"}
		album := applemusic.Collection{ID: "2", Name: tc.name, IsSingle: tc.single, Tracks: []applemusic.Song{song}}
		for _, kind := range []applemusic.URLType{applemusic.TypeSong, applemusic.TypePlaylist} {
			calls := &callLog{}
			d := newTestDownloader(&Downloader{cfg: config.Default(), catalog: fakeDownloaderCatalog{
				calls: calls, songs: map[string]applemusic.Song{"1": song}, albums: map[string]applemusic.Collection{"2": album},
			}})
			target := trackTarget{collectionType: kind}
			if kind == applemusic.TypeSong {
				target.placement = &libraryPlacement{Album: album}
			}
			run := d.newTrackRun(domain.Job{}, domain.JobItem{}, song, target, newTrackMetadataResolver(d, "us"), &recordingReporter{})
			if err := run.resolveMetadata(t.Context()); err != nil {
				t.Fatal(err)
			}
			run.enriched = true
			got, err := run.awaitExtras(t.Context())
			if err != nil || got.releaseType != tc.want {
				t.Fatalf("%s %q: release type %q, %v, want %q", kind, tc.name, got.releaseType, err, tc.want)
			}
			_, reads := idCounts(calls)
			if (kind == applemusic.TypePlaylist && reads["2"] != 1) || (kind == applemusic.TypeSong && len(reads) != 0) {
				t.Fatalf("%s: unexpected album reads %v", kind, reads)
			}
		}
	}
}

// Read the staged M4A through the migration adapter so both containers can
// be compared by tag name, including repeated artist credits and paired atoms.
func TestEmbeddedTagExclusions(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	song := applemusic.Song{
		ID: "12", ArtistID: "34", AlbumID: "56", Name: "Song", AlbumName: "Record - EP",
		ArtistName: "A & B", Artists: []string{"A", "B"}, AlbumArtist: "C & D", AlbumArtists: []string{"C", "D"},
		ComposerName: "Composer", GenreNames: []string{"Jazz"}, TrackNumber: 2, TrackCount: 5, DiscNumber: 1, DiscCount: 3,
		AlbumRelease: "2026-01-02", ReleaseDate: "2025-12-01", Copyright: "Rights", RecordLabel: "Label",
		ISRC: "AA1234567890", UPC: "123456", ContentRating: "clean",
	}
	extra := embeddedTags{lyrics: "words", releaseType: "EP"}
	path := filepath.Join(t.TempDir(), "sample.m4a")
	if err := os.WriteFile(path, metadataTestMP4(bytes.Repeat([]byte("audio"), 128), false), 0600); err != nil {
		t.Fatal(err)
	}
	group := func(tags []flacTag) map[string][]string {
		values := map[string][]string{}
		for _, tag := range tags {
			values[tag.Key] = append(values[tag.Key], tag.Value)
		}
		return values
	}
	want := group(buildFLACTags(cfg.Download, song, extra))
	if !slices.Equal(want["RELEASETYPE"], []string{"EP"}) {
		t.Fatalf("missing release type: %v", want)
	}
	check := func(disabled []string) {
		t.Helper()
		cfg.Download.DisabledTags = disabled
		if err := newMP4Processor(cfg).writeMetadata(t.Context(), path, song, extra, nil); err != nil {
			t.Fatal(err)
		}
		migrated, _, _, err := readMP4MetadataAsFLAC(path)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := encodeVorbisCommentPayload(flacVendorString, buildFLACTags(cfg.Download, song, extra))
		if err != nil {
			t.Fatal(err)
		}
		_, flac, err := parseVorbisCommentPayload(raw)
		if err != nil {
			t.Fatal(err)
		}
		expected := maps.Clone(want)
		for _, key := range disabled {
			if len(expected[key]) == 0 {
				t.Fatalf("fixture missing %s", key)
			}
			delete(expected, key)
		}
		for format, tags := range map[string][]flacTag{"M4A": migrated, "FLAC": flac} {
			if got := group(tags); !maps.EqualFunc(got, expected, slices.Equal[[]string]) {
				t.Fatalf("%s with %v disabled: got %v, want %v", format, disabled, got, expected)
			}
		}
	}
	check(nil)
	assertSingleFreeformAtom(t, readRawFreeformAtoms(t, path), "MusicBrainz Album Type", []string{"EP"})
	for _, key := range config.EmbeddedTagNames() {
		check([]string{key})
	}
	check(config.EmbeddedTagNames())
}
