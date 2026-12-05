package media

import (
	"context"
	"slices"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
)

func anArtistWithShelves() fakeDownloaderCatalog {
	return fakeDownloaderCatalog{
		artistAlbums: applemusic.ArtistAlbums{
			Artist: applemusic.Artist{ID: "1", Name: "Ado"},
			Albums: []applemusic.Collection{
				{ID: "10", Name: "Zanmu"},
				{ID: "10-clean", Name: "Zanmu (Clean)"},
				{ID: "15", Name: "Guest Track - Single"},
			},
		},
		artistDiscography: applemusic.ArtistDiscography{
			Artist: applemusic.Artist{ID: "1", Name: "Ado"},
			Sections: []applemusic.ArtistSection{
				{ID: domain.ArtistIncludeAlbums, Albums: []applemusic.Collection{
					{ID: "10", Name: "Zanmu", ReleaseDate: "2024-07-10", ReleaseKind: domain.ArtistIncludeAlbums},
				}},
				{ID: domain.ArtistIncludeSingles, Albums: []applemusic.Collection{
					{ID: "11", Name: "ninelie EP", ReleaseDate: "2025-02-01", ReleaseKind: domain.ArtistIncludeSingles},
					{ID: "12", Name: "Show - Single", IsSingle: true, ReleaseDate: "2023-09-06", ReleaseKind: domain.ArtistIncludeSingles},
				}},
				{ID: domain.ArtistIncludeLive, Albums: []applemusic.Collection{
					{ID: "13", Name: "Mars Live", ReleaseDate: "2024-04-10", ReleaseKind: domain.ArtistIncludeLive},
				}},
				{ID: domain.ArtistIncludeCompilations, Albums: []applemusic.Collection{
					{ID: "14", Name: "Ado's Best Adobum", ReleaseDate: "2025-04-09", ReleaseKind: domain.ArtistIncludeCompilations},
				}},
				{ID: domain.ArtistIncludeAppearsOn, Albums: []applemusic.Collection{
					{ID: "15", Name: "Guest Track - Single", ReleaseDate: "2025-05-01", ReleaseKind: domain.ArtistIncludeAppearsOn},
				}},
			},
		},
	}
}

func TestArtistAlbumIDsPicksTheRequestedAppleShelf(t *testing.T) {
	t.Parallel()
	d := &Downloader{catalog: anArtistWithShelves()}
	tests := []struct {
		include string
		want    []string
	}{
		// Primary shelves (albums + singles + live + compilations), newest first, excluding appears_on.
		{domain.ArtistIncludeAll, []string{"14", "11", "10", "13", "12"}},
		{"", []string{"14", "11", "10", "13", "12"}},
		{domain.ArtistIncludeAlbums, []string{"10"}},
		{domain.ArtistIncludeSingles, []string{"11", "12"}},
		{domain.ArtistIncludeLive, []string{"13"}},
		{domain.ArtistIncludeCompilations, []string{"14"}},
		{domain.ArtistIncludeAppearsOn, []string{"15"}},
		// Raw reads the unfiltered /artists/{id}/albums list directly.
		{domain.ArtistIncludeRaw, []string{"10", "10-clean", "15"}},
		// Unknown include returns empty (no shelf matches).
		{"everything", []string{}},
	}
	for _, tt := range tests {
		got, err := d.ArtistAlbumIDs(context.Background(), "cn", "1", tt.include)
		if err != nil {
			t.Fatalf("ArtistAlbumIDs(%q) error = %v", tt.include, err)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("ArtistAlbumIDs(%q) = %v, want %v", tt.include, got, tt.want)
		}
	}
}
