package applemusic

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
)

// LibrarySong is one song in the signed-in user's library, carrying the
// library album it belongs to.
type LibrarySong = library.Song

// LibrarySongsNewestFirst reads one page of the user's library ordered by add
// time descending, with each song's library album included.
func (c *CatalogClient) LibrarySongsNewestFirst(ctx context.Context, mediaUserToken string, offset, limit int) (songs []LibrarySong, hasMore bool, err error) {
	items, more, err := c.lib.SongsNewestFirst(ctx, mediaUserToken, offset, limit)
	return items, more, cleanAMPAPIError(err)
}

// LibraryAlbumCatalogURL maps a library album id (l.xxxxxxx) to its catalog
// album page URL. Albums with no catalog counterpart answer 404 and return
// ("", false, nil).
func (c *CatalogClient) LibraryAlbumCatalogURL(ctx context.Context, mediaUserToken, libraryAlbumID string) (catalogURL string, ok bool, err error) {
	u, ok, err := c.lib.AlbumCatalogURL(ctx, mediaUserToken, libraryAlbumID)
	return u, ok, cleanAMPAPIError(err)
}

// LibraryAlbumsCatalogURLs resolves multiple library album IDs in chunks via
// GET /v1/me/library/albums?ids=...&include=catalog.
func (c *CatalogClient) LibraryAlbumsCatalogURLs(ctx context.Context, mediaUserToken string, libraryAlbumIDs []string) (map[string]string, error) {
	out, err := c.lib.AlbumsCatalogURLs(ctx, mediaUserToken, libraryAlbumIDs)
	if err != nil {
		return nil, cleanAMPAPIError(err)
	}
	return out, nil
}
