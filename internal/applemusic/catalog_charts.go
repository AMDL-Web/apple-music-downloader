package applemusic

import (
	"context"
	"net/url"
	"strconv"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// ChartMusicVideoIDs shortlists non-explicit samples from a single chart page.
// The first dozen chart entries may all be HD. Screen a larger page cheaply
// before spending the much smaller per-account playback budget.
func (c *CatalogClient) ChartMusicVideoIDs(ctx context.Context, storefront string, want4K bool) ([]string, error) {
	var body struct {
		Results struct {
			Videos []struct {
				Data []struct {
					ID         string `json:"id"`
					Attributes struct {
						Has4K         *bool  `json:"has4K"`
						ContentRating string `json:"contentRating"`
					} `json:"attributes"`
				} `json:"data"`
			} `json:"music-videos"`
		} `json:"results"`
	}
	err := c.api.DoJSON(ctx, ampapi.RequestOptions{
		PathOrURL: "/v1/catalog/" + url.PathEscape(storefront) + "/charts",
		Query: url.Values{
			"types":                {"music-videos"},
			"chart":                {"most-played"},
			"limit":                {"100"},
			"fields[music-videos]": {"has4K,contentRating"},
		},
	}, &body)
	if err != nil {
		return nil, cleanAMPAPIError(err)
	}
	var ids, unknown []string
	for _, chart := range body.Results.Videos {
		for _, video := range chart.Data {
			id, attr := strings.TrimSpace(video.ID), video.Attributes
			if id == "" || attr.ContentRating == "explicit" {
				continue
			}
			if want4K {
				// Missing metadata is not proof of HD. Check those manifests
				// only after all positively identified 4K candidates.
				if attr.Has4K == nil {
					unknown = append(unknown, id)
					continue
				}
				if !*attr.Has4K {
					continue
				}
			}
			ids = append(ids, id)
		}
	}
	return append(ids, unknown...), nil
}

// ChartSongs reads the storefront's top songs chart (including extendedAssetUrls)
// so callers such as the media CDN optimizer can pick a live hot track without
// hardcoding catalog IDs.
func (c *CatalogClient) ChartSongs(ctx context.Context, storefront string, limit int) ([]Song, error) {
	if limit <= 0 {
		limit = 10
	}
	var body struct {
		Results struct {
			Songs []struct {
				Data []*ampapi.Resource `json:"data"`
			} `json:"songs"`
		} `json:"results"`
	}
	err := c.api.DoJSON(ctx, ampapi.RequestOptions{
		PathOrURL: "/v1/catalog/" + url.PathEscape(storefront) + "/charts",
		Query: url.Values{
			"types":  {"songs"},
			"limit":  {strconv.Itoa(limit)},
			"extend": {"extendedAssetUrls"},
		},
	}, &body)
	if err != nil {
		return nil, cleanAMPAPIError(err)
	}
	var out []Song
	for _, chart := range body.Results.Songs {
		for _, res := range chart.Data {
			if res != nil {
				out = append(out, mapSearchSong(nil, res))
			}
		}
	}
	return out, nil
}
