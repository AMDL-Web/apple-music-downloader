package applemusic

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/ampapi/library"
)

func (c *CatalogClient) AddToLibrary(ctx context.Context, token, kind, id string) (string, error) {
	return library.New(c.api).AddToLibrary(ctx, token, kind, id)
}

func (c *CatalogClient) CreatePlaylist(ctx context.Context, token, name, description string) (library.Item, error) {
	return library.New(c.api).CreatePlaylist(ctx, token, name, description)
}

func (c *CatalogClient) AddPlaylistTracks(ctx context.Context, token, id string, tracks []string) error {
	return library.New(c.api).AddPlaylistTracks(ctx, token, id, tracks)
}

// AMP can return library IDs for songs added by catalog ID. Include both
// aliases in the membership set used to recover a lost append response.
func (c *CatalogClient) AllPlaylistTracks(ctx context.Context, token, id string) ([]string, error) {
	tracks, err := library.New(c.api).AllPlaylistTracks(ctx, token, id)
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(tracks))
	for _, r := range tracks {
		if r == nil {
			continue
		}
		if r.ID != "" {
			ids = append(ids, r.ID)
		}
		if a := r.Attributes; a != nil && a.PlayParams != nil && a.PlayParams.CatalogID != "" {
			ids = append(ids, string(a.PlayParams.CatalogID))
		}
	}
	return ids, nil
}
