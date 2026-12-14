package applemusic

import (
	"context"
	"net/url"
	"strconv"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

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
				out = append(out, mapSearchSong(res))
			}
		}
	}
	return out, nil
}
