package media

import (
	"context"
	"slices"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
)

// anArtistWithReleases is an artist whose album list holds a full-length
// album, an EP and the two shapes a single arrives in: isSingle set, and a
// title ending in " - Single" with isSingle missing.
func anArtistWithReleases() fakeDownloaderCatalog {
	return fakeDownloaderCatalog{artistAlbums: applemusic.ArtistAlbums{
		Artist: applemusic.Artist{ID: "1", Name: "An Artist"},
		Albums: []applemusic.Collection{
			{ID: "10", Name: "A Full Album", TrackCount: 12},
			{ID: "11", Name: "A Single - Single", IsSingle: true, TrackCount: 1},
			{ID: "12", Name: "An EP - EP", TrackCount: 5},
			{ID: "13", Name: "Another Single - Single", TrackCount: 2},
		},
	}}
}

func TestArtistAlbumIDsPicksTheRequestedReleases(t *testing.T) {
	d := &Downloader{catalog: anArtistWithReleases()}
	tests := []struct {
		include string
		want    []string
	}{
		// All releases, in the catalog's order.
		{domain.ArtistIncludeAll, []string{"10", "11", "12", "13"}},
		// Full-length albums only.
		{domain.ArtistIncludeAlbums, []string{"10"}},
		// Singles and EPs only, whether Apple marks them isSingle or only
		// titles them.
		{domain.ArtistIncludeSingles, []string{"11", "12", "13"}},
		// An include this build does not know downloads everything, as it
		// did before include had a singles value.
		{"", []string{"10", "11", "12", "13"}},
		{"everything", []string{"10", "11", "12", "13"}},
	}
	for _, tt := range tests {
		got, err := d.ArtistAlbumIDs(context.Background(), "us", "1", tt.include)
		if err != nil {
			t.Fatalf("ArtistAlbumIDs(%q) error = %v", tt.include, err)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("ArtistAlbumIDs(%q) = %v, want %v", tt.include, got, tt.want)
		}
	}
}

func TestSingleOrEPReadsTheTitleSuffix(t *testing.T) {
	tests := []struct {
		name string
		alb  applemusic.Collection
		want bool
	}{
		{"a full album", applemusic.Collection{Name: "Midnights"}, false},
		{"an isSingle album", applemusic.Collection{Name: "Midnights", IsSingle: true}, true},
		{"an EP", applemusic.Collection{Name: "dont smile at me - EP"}, true},
		{"a lowercase EP", applemusic.Collection{Name: "dont smile at me - ep"}, true},
		{"an untitled single", applemusic.Collection{Name: "Some Song - Single"}, true},
		{"a title that only mentions an EP", applemusic.Collection{Name: "An EP in the Title, But an Album"}, false},
		{"an empty name", applemusic.Collection{}, false},
	}
	for _, tt := range tests {
		if got := singleOrEP(tt.alb); got != tt.want {
			t.Errorf("singleOrEP(%v) = %v, want %v", tt.name, got, tt.want)
		}
	}
}
