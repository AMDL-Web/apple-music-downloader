package applemusic

import "context"

// LibrarySong is one song in the signed-in user's library, carrying the
// library album it belongs to.
type LibrarySong struct {
	ID             string
	Name           string
	LibraryAlbumID string
	AlbumName      string
	AlbumArtist    string
}

// LibrarySongsNewestFirst reads one page of the user's library ordered by add
// time descending, with each song's library album included.
func (c *CatalogClient) LibrarySongsNewestFirst(ctx context.Context, mediaUserToken string, offset, limit int) (songs []LibrarySong, hasMore bool, err error) {
	items, more, err := c.lib.SongsNewestFirst(ctx, mediaUserToken, offset, limit)
	if err != nil {
		return nil, false, cleanAMPAPIError(err)
	}
	out := make([]LibrarySong, 0, len(items))
	for _, s := range items {
		out = append(out, LibrarySong{
			ID:             s.ID,
			Name:           s.Name,
			LibraryAlbumID: s.LibraryAlbumID,
			AlbumName:      s.AlbumName,
			AlbumArtist:    s.AlbumArtist,
		})
	}
	return out, more, nil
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
