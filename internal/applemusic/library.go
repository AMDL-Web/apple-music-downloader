package applemusic

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
)

// The watcher already owns token renewal. Bind each pass's credential without
// changing the shared client or starting a player or media host.
func (c *CatalogClient) data(token string) *amsdk.Data {
	return amsdk.NewData(amsdk.DataConfig{API: c.api, MediaUserToken: amsdk.FixedToken(token)})
}

// LibrarySong is one song in the signed-in user's library, carrying the
// library album it belongs to.
type LibrarySong = library.Song

// LibrarySongsNewestFirst reads one page of the user's library ordered by add
// time descending, with each song's library album included.
func (c *CatalogClient) LibrarySongsNewestFirst(ctx context.Context, mediaUserToken string, offset, limit int) (songs []LibrarySong, hasMore bool, err error) {
	items, more, err := c.data(mediaUserToken).Library().Newest(ctx, offset, limit)
	return items, more, cleanAMPAPIError(err)
}

// LibraryAlbumCatalogURL maps a library album id (l.xxxxxxx) to its catalog
// album page URL. Albums with no catalog counterpart answer 404 and return
// ("", false, nil).
func (c *CatalogClient) LibraryAlbumCatalogURL(ctx context.Context, mediaUserToken, libraryAlbumID string) (catalogURL string, ok bool, err error) {
	u, err := c.data(mediaUserToken).Library().AlbumURL(ctx, libraryAlbumID)
	return u, u != "", cleanAMPAPIError(err)
}

// LibraryAlbumsCatalogURLs resolves multiple library album IDs in chunks via
// GET /v1/me/library/albums?ids=...&include=catalog.
func (c *CatalogClient) LibraryAlbumsCatalogURLs(ctx context.Context, mediaUserToken string, libraryAlbumIDs []string) (map[string]string, error) {
	out, err := c.data(mediaUserToken).Library().AlbumURLs(ctx, libraryAlbumIDs)
	if err != nil {
		return nil, cleanAMPAPIError(err)
	}
	return out, nil
}
