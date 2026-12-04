package applemusic

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
)

// ErrNoEnhancedHLS reports that the catalog lists no Enhanced HLS master
// playlist for a song, so its lossless and spatial variants cannot be read.
// It is deterministic: errors wrapping it report NonRetryable, and callers
// match it with errors.Is.
var ErrNoEnhancedHLS error = nonRetryableError("no enhanced hls manifest")

// MotionArtworkViaWebToken fetches an album's animated cover loops.
//
// editorialVideo is not available to third-party developer tokens at all. Apple
// states this outright — the only extended attribute a third party may load on
// Albums is artistUrl. Verified empirically: a self-signed token returns no
// editorialVideo on any storefront, and even the web-player token returns none
// from the public api.music.apple.com host. Both the amp-api host and a scraped
// web-player JWT are required, which is what every request makes.
//
// amp-api is Apple's internal web-player endpoint, not a documented API. Treat a
// failure here as "this album has no motion artwork", never as a job error.
func (c *CatalogClient) MotionArtworkViaWebToken(ctx context.Context, storefront, id string) (MotionArtwork, error) {
	key := catalogCacheKey{kind: "motion", storefront: storefront, language: c.cfg.Language, id: id}
	val, err := c.cache.do(ctx, key, motionArtworkCacheTTL, motionCacheBytes, func(fetchCtx context.Context) (any, error) {
		params := url.Values{
			"extend": []string{"editorialVideo"},
			"l":      []string{c.cfg.Language},
		}
		endpoint := fmt.Sprintf("https://amp-api.music.apple.com/v1/catalog/%s/albums/%s?%s", storefront, id, params.Encode())
		resp, err := c.doWithWebAuth(fetchCtx, appleRequest{method: http.MethodGet, url: endpoint})
		if err != nil {
			return MotionArtwork{}, fmt.Errorf("fetch motion artwork with web token: %w", err)
		}
		var out catalogMotionArtworkResponse
		if err := decodeCatalogResponse(resp, &out); err != nil {
			return MotionArtwork{}, fmt.Errorf("fetch motion artwork with web token: %w", err)
		}
		if len(out.Data) == 0 {
			return MotionArtwork{}, fmt.Errorf("album %s not found", id)
		}
		video := out.Data[0].Attributes.EditorialVideo
		// Most albums expose the motionDetail* pair; a few only carry the
		// motion*Video* aliases, which hold the same asset.
		square := pickMotionClip(video.MotionDetailSquare, video.MotionSquareVideo1x1)
		tall := pickMotionClip(video.MotionDetailTall, video.MotionTallVideo3x4)
		return MotionArtwork{
			Square:       square.Video,
			Tall:         tall.Video,
			SquareColors: square.PreviewFrame.colors(),
			TallColors:   tall.PreviewFrame.colors(),
		}, nil
	})
	if err != nil {
		return MotionArtwork{}, err
	}
	return val.(MotionArtwork), nil
}

// pickMotionClip returns the first clip that actually has a video, so the
// palette stays attached to the asset it describes.
func pickMotionClip(clips ...motionArtworkClip) motionArtworkClip {
	for _, clip := range clips {
		if clip.Video != "" {
			return clip
		}
	}
	return motionArtworkClip{}
}
