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
)

// Read the staged M4A through the migration adapter so both containers can
// be compared by tag name, including repeated artist credits and paired atoms.
func TestEmbeddedTagExclusions(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	song := applemusic.Song{
		ID: "12", ArtistID: "34", AlbumID: "56", Name: "Song", AlbumName: "Record",
		ArtistName: "A & B", Artists: []string{"A", "B"}, AlbumArtist: "C & D", AlbumArtists: []string{"C", "D"},
		ComposerName: "Composer", GenreNames: []string{"Jazz"}, TrackNumber: 2, TrackCount: 5, DiscNumber: 1, DiscCount: 3,
		AlbumRelease: "2026-01-02", ReleaseDate: "2025-12-01", Copyright: "Rights", RecordLabel: "Label",
		ISRC: "AA1234567890", UPC: "123456", ContentRating: "clean",
	}
	const (
		lyrics     = "words"
		alacBroken = "result=damaged; noEnd=1; hidden=0; oversize=0; frames=10; escapes=2; format=16/44100; bad=#0@0.000:noEnd; endTagRepair=on; by=amdl"
	)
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
	want := group(buildFLACTagsWithExtras(cfg.Download, song, lyrics, alacBroken))
	check := func(disabled []string) {
		t.Helper()
		cfg.Download.DisabledTags = disabled
		if err := newMP4Processor(cfg).writeMetadataWithExtras(t.Context(), path, song, lyrics, nil, replayGainTags{}, alacBroken); err != nil {
			t.Fatal(err)
		}
		migrated, _, _, err := readMP4MetadataAsFLAC(path)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := encodeVorbisCommentPayload(flacVendorString, buildFLACTagsWithExtras(cfg.Download, song, lyrics, alacBroken))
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
	for _, key := range config.EmbeddedTagNames() {
		check([]string{key})
	}
	check(config.EmbeddedTagNames())
	check(nil)
}
