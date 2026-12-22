package media

import (
	"context"
	"errors"
	"slices"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"amdl/internal/usertoken"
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

type previewNotFoundError struct{}

func (previewNotFoundError) Error() string  { return "not found" }
func (previewNotFoundError) NotFound() bool { return true }

type fakePreviewCatalog struct {
	fakeDownloaderCatalog
	albumsBySF         map[string]applemusic.Collection
	batchBySF          map[string]map[string]applemusic.Collection
	playlistSummary    applemusic.Collection
	playlistFullCalled bool
	stationInfo        applemusic.StationInfo
}

func (c *fakePreviewCatalog) Album(_ context.Context, storefront, id string) (applemusic.Collection, error) {
	if col, ok := c.albumsBySF[storefront+":"+id]; ok {
		return col, nil
	}
	return applemusic.Collection{}, previewNotFoundError{}
}

func (c *fakePreviewCatalog) AlbumsBatch(_ context.Context, storefront string, ids []string) (map[string]applemusic.Collection, error) {
	out := map[string]applemusic.Collection{}
	for _, id := range ids {
		if col, ok := c.batchBySF[storefront][id]; ok {
			out[id] = col
		}
	}
	return out, nil
}

func (c *fakePreviewCatalog) Playlist(_ context.Context, _, _, _ string) (applemusic.Collection, error) {
	c.playlistFullCalled = true
	return applemusic.Collection{}, errors.New("should use PlaylistSummary")
}

func (c *fakePreviewCatalog) PlaylistSummary(_ context.Context, _, _ string, _ string) (applemusic.Collection, error) {
	return c.playlistSummary, nil
}

func (c *fakePreviewCatalog) Station(_ context.Context, _, _ string) (applemusic.StationInfo, error) {
	return c.stationInfo, nil
}

func TestDownloaderJobMetadataAndBatch(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tokens := usertoken.New()
	tokens.SetAccounts([]usertoken.Account{
		{ID: "cn-1", Region: "cn", Active: true, Position: 0},
		{ID: "jp-1", Region: "jp", Active: true, Position: 1},
	})
	cat := &fakePreviewCatalog{
		albumsBySF: map[string]applemusic.Collection{
			"jp:6839489816": {
				ID: "6839489816", Type: applemusic.TypeAlbum, Name: "Mahoutsukai no Yoru OST",
				Artist: "Hideyuki Fukasawa", ArtistURL: "https://music.apple.com/jp/artist/1",
				ArtworkURL: "https://art.example/al.jpg", ArtworkColors: applemusic.ArtworkColors{BgColor: "112233"},
				GenreNames: []string{"Soundtrack"}, TrackCount: 40,
			},
		},
		batchBySF: map[string]map[string]applemusic.Collection{
			"cn": {
				"101": {ID: "101", Name: "Batch Album", Artist: "ReoNa", ArtworkURL: "https://art.example/101.jpg"},
			},
		},
		playlistSummary: applemusic.Collection{
			ID: "pl.1", Type: applemusic.TypePlaylist, Name: "Focus Mix", Artist: "Apple Music",
			ArtworkURL: "https://art.example/pl.jpg",
		},
		stationInfo: applemusic.StationInfo{
			ID: "ra.9", Name: "Chill Radio", ArtworkURL: "https://art.example/ra.jpg",
		},
	}
	d := &Downloader{catalog: cat, tokens: tokens}

	// Album falls back from cn (404) to jp.
	alMeta, err := d.JobMetadata(ctx, jobs.JobMetadataTarget{Kind: "album", ID: "6839489816"})
	if err != nil {
		t.Fatalf("JobMetadata(album): %v", err)
	}
	if alMeta.Storefront != "jp" || alMeta.Title != "Mahoutsukai no Yoru OST" || alMeta.ArtistName != "Hideyuki Fukasawa" || alMeta.ArtworkColors.Bg != "112233" || alMeta.ReleaseTrackCount != 40 {
		t.Fatalf("album metadata = %+v", alMeta)
	}

	// Playlist uses PlaylistSummary instead of paging tracks.
	plMeta, err := d.JobMetadata(ctx, jobs.JobMetadataTarget{Kind: "playlist", ID: "pl.1", Storefront: "cn"})
	if err != nil {
		t.Fatalf("JobMetadata(playlist): %v", err)
	}
	if cat.playlistFullCalled || plMeta.Title != "Focus Mix" || plMeta.CuratorName != "Apple Music" {
		t.Fatalf("playlist metadata = %+v (fullCalled=%v)", plMeta, cat.playlistFullCalled)
	}

	// Station uses lightweight Station info.
	stMeta, err := d.JobMetadata(ctx, jobs.JobMetadataTarget{Kind: "station", ID: "ra.9", Storefront: "cn"})
	if err != nil {
		t.Fatalf("JobMetadata(station): %v", err)
	}
	if stMeta.Title != "Chill Radio" || stMeta.CuratorName != applemusic.StationCuratorName {
		t.Fatalf("station metadata = %+v", stMeta)
	}

	// Batch metadata maps returned albums.
	batch, err := d.AlbumMetadataBatch(ctx, "cn", []string{"101"})
	if err != nil {
		t.Fatalf("AlbumMetadataBatch: %v", err)
	}
	if batch["101"].Title != "Batch Album" || batch["101"].ArtistName != "ReoNa" {
		t.Fatalf("batch metadata = %+v", batch)
	}
}

func TestArtistAlbumIDsContentRatingPreference(t *testing.T) {
	t.Parallel()
	cat := fakeDownloaderCatalog{
		artistAlbums: applemusic.ArtistAlbums{
			Artist: applemusic.Artist{ID: "1", Name: "Ado"},
			Albums: []applemusic.Collection{
				{ID: "10-exp", Name: "Zanmu", ContentRating: "explicit"},
				{ID: "10-clean", Name: "Zanmu", ContentRating: "clean"},
				{ID: "11-unrated", Name: "Acoustic"},
			},
		},
		artistDiscography: applemusic.ArtistDiscography{
			Artist: applemusic.Artist{ID: "1", Name: "Ado"},
			Sections: []applemusic.ArtistSection{
				{ID: domain.ArtistIncludeAlbums, Albums: []applemusic.Collection{
					{ID: "10-exp", Name: "Zanmu", ContentRating: "explicit", ReleaseDate: "2024-07-10"},
					{ID: "10-clean", Name: "Zanmu", ContentRating: "clean", ReleaseDate: "2024-07-10"},
					{ID: "11-unrated", Name: "Acoustic", ReleaseDate: "2024-05-01"},
					{ID: "12-only-exp", Name: "Raw", ContentRating: "explicit", ReleaseDate: "2023-01-01"},
				}},
			},
		},
	}

	d := &Downloader{catalog: cat}
	d.cfg.Catalog.ContentRatingPreference = domain.ContentRatingExplicit

	// Default ArtistAlbumIDs uses cfg.Catalog.ContentRatingPreference ("explicit").
	got, err := d.ArtistAlbumIDs(context.Background(), "us", "1", domain.ArtistIncludeAlbums)
	if err != nil {
		t.Fatalf("ArtistAlbumIDs(explicit cfg): %v", err)
	}
	if want := []string{"10-exp", "11-unrated", "12-only-exp"}; !slices.Equal(got, want) {
		t.Errorf("ArtistAlbumIDs(explicit cfg) = %v, want %v", got, want)
	}

	// Per-request clean override keeps clean duplicate, unrated, and single-edition explicit.
	got, err = d.ArtistAlbumIDsWithContentRating(context.Background(), "us", "1", domain.ArtistIncludeAlbums, domain.ContentRatingClean)
	if err != nil {
		t.Fatalf("ArtistAlbumIDsWithContentRating(clean): %v", err)
	}
	if want := []string{"10-clean", "11-unrated", "12-only-exp"}; !slices.Equal(got, want) {
		t.Errorf("ArtistAlbumIDsWithContentRating(clean) = %v, want %v", got, want)
	}

	// Per-request both override overrides cfg "explicit".
	got, err = d.ArtistAlbumIDsWithContentRating(context.Background(), "us", "1", domain.ArtistIncludeAlbums, domain.ContentRatingBoth)
	if err != nil {
		t.Fatalf("ArtistAlbumIDsWithContentRating(both): %v", err)
	}
	if want := []string{"10-exp", "10-clean", "11-unrated", "12-only-exp"}; !slices.Equal(got, want) {
		t.Errorf("ArtistAlbumIDsWithContentRating(both) = %v, want %v", got, want)
	}

	// Raw include also respects content rating preference.
	got, err = d.ArtistAlbumIDsWithContentRating(context.Background(), "us", "1", domain.ArtistIncludeRaw, domain.ContentRatingClean)
	if err != nil {
		t.Fatalf("ArtistAlbumIDsWithContentRating(raw, clean): %v", err)
	}
	if want := []string{"10-clean", "11-unrated"}; !slices.Equal(got, want) {
		t.Errorf("ArtistAlbumIDsWithContentRating(raw, clean) = %v, want %v", got, want)
	}
}
