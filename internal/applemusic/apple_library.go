package applemusic

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
)

// LibraryKind is one category of the signed-in user's Apple Music library, as
// amp-api names its /v1/me/library collection.
type LibraryKind = library.Kind

// The library categories LibraryItems reads.
const (
	LibraryAlbums      LibraryKind = library.KindAlbums
	LibrarySongs       LibraryKind = library.KindSongs
	LibraryPlaylists   LibraryKind = library.KindPlaylists
	LibraryArtists     LibraryKind = library.KindArtists
	LibraryMusicVideos LibraryKind = library.KindMusicVideos
)

// LibraryKinds lists every LibraryKind in the order a library page shows them.
var LibraryKinds = []LibraryKind{LibraryAlbums, LibrarySongs, LibraryPlaylists, LibraryArtists, LibraryMusicVideos}

// LibraryItem is one entry of the user's library or of a library playlist's
// track list.
type LibraryItem struct {
	ID           string
	CatalogID    string
	CatalogURL   string
	Name         string
	ArtistName   string
	AlbumName    string
	ArtworkURL   string
	Description  string
	Genre        string
	ReleaseDate  string
	TrackCount   int
	DurationMS   int
	TrackNumber  int
	DiscNumber   int
	DateAdded    string
	LastModified string
	VersionHash  string
	CanEdit      bool
	CanDelete    bool
	Uploaded     bool
}

// LibraryPage is one page of a library listing. Total is Apple's meta.total
// for the whole collection; HasMore reports whether Apple offered a next page.
type LibraryPage struct {
	Items   []LibraryItem
	Total   int
	HasMore bool
}

// LibraryItems reads one page of the user's library category kind, delegating
// to amcore-hiro-go/ampapi/library.
func (c *CatalogClient) LibraryItems(ctx context.Context, mediaUserToken string, kind LibraryKind, newestFirst bool, offset, limit int) (LibraryPage, error) {
	page, err := c.data(ctx, mediaUserToken).Library().Items(ctx, kind, library.ItemsOptions{
		NewestFirst: newestFirst,
		Offset:      offset,
		Limit:       limit,
	})
	if err != nil {
		return LibraryPage{}, cleanAMPAPIError(err)
	}
	return mapLibraryPage(page), nil
}

// LibraryPlaylistTracks reads one page of a library playlist's tracks in
// playlist order, delegating to amcore-hiro-go/ampapi/library.
func (c *CatalogClient) LibraryPlaylistTracks(ctx context.Context, mediaUserToken, playlistID string, offset, limit int) (LibraryPage, error) {
	page, err := c.data(ctx, mediaUserToken).Playlists().Tracks(ctx, playlistID, offset, limit)
	if err != nil {
		return LibraryPage{}, cleanAMPAPIError(err)
	}
	return mapLibraryPage(page), nil
}

func mapLibraryPage(p library.Page) LibraryPage {
	items := make([]LibraryItem, 0, len(p.Items))
	for _, it := range p.Items {
		items = append(items, LibraryItem{
			ID:           it.ID,
			CatalogID:    it.CatalogID,
			CatalogURL:   it.CatalogURL,
			Name:         it.Name,
			ArtistName:   it.ArtistName,
			AlbumName:    it.AlbumName,
			ArtworkURL:   it.ArtworkURL,
			Description:  it.Description,
			Genre:        it.Genre,
			ReleaseDate:  it.ReleaseDate,
			TrackCount:   it.TrackCount,
			DurationMS:   int(it.DurationMS),
			TrackNumber:  it.TrackNumber,
			DiscNumber:   it.DiscNumber,
			DateAdded:    it.DateAdded,
			LastModified: it.LastModified,
			VersionHash:  it.VersionHash,
			CanEdit:      it.CanEdit,
			CanDelete:    it.CanDelete,
			Uploaded:     it.Uploaded,
		})
	}
	return LibraryPage{
		Items:   items,
		Total:   p.Total,
		HasMore: p.HasMore,
	}
}
