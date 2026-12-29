package applemusic

import (
	"cmp"
	"context"

	"amdl/internal/usertoken"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
	"github.com/SyngUp/amcore-hiro-go/amsdk"
)

// UploadAssetInfo describes an unencrypted blobstore asset and its Apple
// metadata returned by webPlayback for an uploaded library song (i.*).
type UploadAssetInfo = ampapi.UploadAssetInfo

// SDK operations install their own renewal hook. Capture the credential per
// operation so a late rejection of an earlier page cannot evict a newer one.
func (c *CatalogClient) data(ctx context.Context, token string) *amsdk.Data {
	cfg := amsdk.DataConfig{API: c.api, MediaUserToken: amsdk.FixedToken(token)}
	if pass := usertoken.BoundPass(ctx, token); pass != nil {
		sent := pass.Value()
		cfg.Current = pass.Current
		cfg.MediaUserToken = func(ctx context.Context, force bool) (string, error) {
			if force {
				return pass.Refresh(ctx, sent)
			}
			return sent, nil
		}
	}
	return amsdk.NewData(cfg)
}

// LibrarySong is one song in the signed-in user's library, carrying the
// library album it belongs to.
type LibrarySong = library.Song

// LibrarySongsNewestFirst reads one page of the user's library ordered by add
// time descending, with each song's library album included.
func (c *CatalogClient) LibrarySongsNewestFirst(ctx context.Context, mediaUserToken string, offset, limit int) (songs []LibrarySong, hasMore bool, err error) {
	items, more, err := c.data(ctx, mediaUserToken).Library().Newest(ctx, offset, limit)
	return items, more, cleanAMPAPIError(err)
}

// LibraryAlbumCatalogURL maps a library album id (l.xxxxxxx) to its catalog
// album page URL. Albums with no catalog counterpart answer 404 and return
// ("", false, nil).
func (c *CatalogClient) LibraryAlbumCatalogURL(ctx context.Context, mediaUserToken, libraryAlbumID string) (catalogURL string, ok bool, err error) {
	u, err := c.data(ctx, mediaUserToken).Library().AlbumURL(ctx, libraryAlbumID)
	return u, u != "", cleanAMPAPIError(err)
}

// LibraryAlbumsCatalogURLs resolves multiple library album IDs in chunks via
// GET /v1/me/library/albums?ids=...&include=catalog.
func (c *CatalogClient) LibraryAlbumsCatalogURLs(ctx context.Context, mediaUserToken string, libraryAlbumIDs []string) (map[string]string, error) {
	out, err := c.data(ctx, mediaUserToken).Library().AlbumURLs(ctx, libraryAlbumIDs)
	if err != nil {
		return nil, cleanAMPAPIError(err)
	}
	return out, nil
}

// LibrarySongMetadata fetches a single library song (i.*) and maps it to a Song.
func (c *CatalogClient) LibrarySongMetadata(ctx context.Context, mediaUserToken, librarySongID string) (Song, error) {
	ls, err := c.data(ctx, mediaUserToken).Library().Song(ctx, librarySongID)
	if err != nil {
		return Song{}, cleanAMPAPIError(err)
	}
	var genres []string
	if ls.Genre != "" {
		genres = []string{ls.Genre}
	}
	song := Song{
		ID:                        cmp.Or(ls.CatalogID, ls.ID),
		Name:                      ls.Name,
		ArtistName:                ls.ArtistName,
		AlbumName:                 ls.AlbumName,
		AlbumID:                   ls.LibraryAlbumID,
		AlbumArtist:               cmp.Or(ls.AlbumArtist, ls.ArtistName),
		ArtworkURL:                ls.ArtworkURL,
		Uploaded:                  ls.Uploaded,
		Unavailable:               !ls.Uploaded && ls.CatalogID == "",
		GenreNames:                genres,
		PrimaryGenre:              ls.Genre,
		ReleaseDate:               ls.ReleaseDate,
		TrackNumber:               ls.TrackNumber,
		DiscNumber:                ls.DiscNumber,
		DurationInMillis:          int(ls.DurationMS),
		ExtendedAssetURLsResolved: true,
	}
	c.noteSongAlbumPreview("", song)
	return song, nil
}

// LibraryAlbum fetches a library album (l.*) and all of its tracks, mapping
// uploaded tracks to their library song IDs (i.*) and paired tracks to their
// catalog IDs. Withdrawn tracks (neither uploaded nor catalog-paired) carry
// DurationInMillis == 0 so downstream marks them unavailable.
func (c *CatalogClient) LibraryAlbum(ctx context.Context, mediaUserToken, libraryAlbumID string) (Collection, error) {
	detail, err := c.data(ctx, mediaUserToken).Library().Album(ctx, libraryAlbumID)
	if err != nil {
		return Collection{}, cleanAMPAPIError(err)
	}
	var albumGenres []string
	if detail.Genre != "" {
		albumGenres = []string{detail.Genre}
	}
	col := Collection{
		ID:            detail.ID,
		Name:          detail.Name,
		Artist:        detail.ArtistName,
		ArtworkURL:    detail.ArtworkURL,
		ArtworkColors: detail.ArtworkColors,
		ReleaseDate:   detail.ReleaseDate,
		GenreNames:    albumGenres,
		TrackCount:    detail.TrackCount,
		Tracks:        make([]Song, 0, len(detail.Tracks)),
	}
	for _, it := range detail.Tracks {
		id := cmp.Or(it.CatalogID, it.ID)
		var genres []string
		if g := cmp.Or(it.Genre, detail.Genre); g != "" {
			genres = []string{g}
		}
		var kind URLType
		if it.IsVideo {
			kind = TypeVideo
		}
		col.Tracks = append(col.Tracks, Song{
			ID:                        id,
			Kind:                      kind,
			Name:                      it.Name,
			ArtistName:                cmp.Or(it.ArtistName, detail.ArtistName),
			AlbumName:                 cmp.Or(it.AlbumName, detail.Name),
			AlbumID:                   detail.ID,
			AlbumArtist:               detail.ArtistName,
			ArtworkURL:                cmp.Or(it.ArtworkURL, detail.ArtworkURL),
			ArtworkColors:             it.ArtworkColors,
			Uploaded:                  it.Uploaded,
			Unavailable:               !it.Uploaded && it.CatalogID == "",
			AlbumArtworkURL:           detail.ArtworkURL,
			AlbumArtworkColors:        detail.ArtworkColors,
			GenreNames:                genres,
			PrimaryGenre:              cmp.Or(it.Genre, detail.Genre),
			ReleaseDate:               cmp.Or(it.ReleaseDate, detail.ReleaseDate),
			AlbumRelease:              detail.ReleaseDate,
			TrackNumber:               it.TrackNumber,
			TrackCount:                detail.TrackCount,
			DiscNumber:                it.DiscNumber,
			DurationInMillis:          int(it.DurationMS),
			URL:                       it.CatalogURL,
			ExtendedAssetURLsResolved: it.Uploaded || it.CatalogID == "",
		})
	}
	c.noteCollectionPreview("album-preview", "", col)
	return col, nil
}

// LibraryPlaylist fetches a personal library playlist (p.*) and all of its
// tracks in playlist order, mapping catalog-paired tracks to their catalog IDs,
// user-uploaded tracks to their library song IDs (i.*), and withdrawn tracks
// (neither uploaded nor catalog-paired) with Unavailable == true.
func (c *CatalogClient) LibraryPlaylist(ctx context.Context, mediaUserToken, libraryPlaylistID string) (Collection, error) {
	detail, err := c.data(ctx, mediaUserToken).Library().Playlist(ctx, libraryPlaylistID)
	if err != nil {
		return Collection{}, cleanAMPAPIError(err)
	}
	col := Collection{
		ID:            detail.ID,
		Type:          TypePlaylist,
		Name:          detail.Name,
		Artist:        detail.ArtistName,
		ArtworkURL:    detail.ArtworkURL,
		ArtworkColors: detail.ArtworkColors,
		TrackCount:    detail.TrackCount,
		Tracks:        make([]Song, 0, len(detail.Tracks)),
	}
	for i, it := range detail.Tracks {
		id := cmp.Or(it.CatalogID, it.ID)
		var genres []string
		if it.Genre != "" {
			genres = []string{it.Genre}
		}
		var kind URLType
		if it.IsVideo {
			kind = TypeVideo
		}
		col.Tracks = append(col.Tracks, Song{
			ID:                        id,
			Kind:                      kind,
			Name:                      it.Name,
			ArtistName:                it.ArtistName,
			AlbumName:                 it.AlbumName,
			ArtworkURL:                it.ArtworkURL,
			ArtworkColors:             it.ArtworkColors,
			Uploaded:                  it.Uploaded,
			Unavailable:               !it.Uploaded && it.CatalogID == "",
			GenreNames:                genres,
			PrimaryGenre:              it.Genre,
			ReleaseDate:               it.ReleaseDate,
			TrackNumber:               i + 1,
			DiscNumber:                1,
			DurationInMillis:          int(it.DurationMS),
			URL:                       it.CatalogURL,
			ExtendedAssetURLsResolved: it.Uploaded || it.CatalogID == "",
		})
	}
	c.noteCollectionPreview("playlist-preview", "", col)
	return col, nil
}

// UploadAssetInfo fetches the unencrypted blobstore URL and Apple metadata for
// an uploaded library song (i.*).
func (c *CatalogClient) UploadAssetInfo(ctx context.Context, mediaUserToken, librarySongID string) (UploadAssetInfo, error) {
	info, err := c.api.UploadAssetInfo(ctx, mediaUserToken, librarySongID)
	if err != nil {
		return UploadAssetInfo{}, cleanAMPAPIError(err)
	}
	return info, nil
}
