package applemusic

import (
	"context"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// ErrNoEnhancedHLS reports that the catalog lists no Enhanced HLS master
// playlist for a song, so its lossless and spatial variants cannot be read.
var ErrNoEnhancedHLS = ampapi.ErrNoEnhancedHLS

// MotionArtworkViaWebToken fetches an album's animated cover loops through
// amp-api (extend=editorialVideo) and caches the result process-wide.
func (c *CatalogClient) MotionArtworkViaWebToken(ctx context.Context, storefront, id string) (MotionArtwork, error) {
	key := catalogCacheKey{kind: "motion", storefront: storefront, language: c.cfg.Language, id: id}
	val, err := c.cache.Do(ctx, key, motionArtworkCacheTTL, motionCacheBytes, func(fetchCtx context.Context) (any, error) {
		art, err := c.api.MotionArtwork(fetchCtx, storefront, id)
		if err != nil {
			return MotionArtwork{}, cleanAMPAPIError(err)
		}
		return art, nil
	})
	if err != nil {
		return MotionArtwork{}, err
	}
	return val.(MotionArtwork), nil
}

// PlaylistMotionArtworkViaWebToken fetches an Apple Music catalog playlist's
// animated cover loops (attributes.editorialVideo). Personal library playlists
// (p.* IDs) do not exist in the public catalog and return an empty MotionArtwork
// without issuing an amp-api request.
func (c *CatalogClient) PlaylistMotionArtworkViaWebToken(ctx context.Context, storefront, id string) (MotionArtwork, error) {
	pid := ParsePlaylistID(id)
	if !pid.IsCatalog() {
		return MotionArtwork{}, nil
	}
	key := catalogCacheKey{kind: "playlist_motion", storefront: storefront, language: c.cfg.Language, id: pid.String()}
	val, err := c.cache.Do(ctx, key, motionArtworkCacheTTL, motionCacheBytes, func(fetchCtx context.Context) (any, error) {
		art, err := c.api.PlaylistMotionArtwork(fetchCtx, storefront, pid.String())
		if err != nil {
			return MotionArtwork{}, cleanAMPAPIError(err)
		}
		return art, nil
	})
	if err != nil {
		return MotionArtwork{}, err
	}
	return val.(MotionArtwork), nil
}
