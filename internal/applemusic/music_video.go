package applemusic

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

type rawMusicVideoArtwork struct {
	URL        string `json:"url"`
	BgColor    string `json:"bgColor"`
	TextColor1 string `json:"textColor1"`
	TextColor2 string `json:"textColor2"`
	TextColor3 string `json:"textColor3"`
	TextColor4 string `json:"textColor4"`
}

func (a rawMusicVideoArtwork) colors() ArtworkColors {
	return ArtworkColors{
		BgColor:    a.BgColor,
		TextColor1: a.TextColor1,
		TextColor2: a.TextColor2,
		TextColor3: a.TextColor3,
		TextColor4: a.TextColor4,
	}
}

type rawMusicVideoResponse struct {
	Data []struct {
		ID         string `json:"id"`
		Attributes struct {
			Name             string               `json:"name"`
			ArtistName       string               `json:"artistName"`
			AlbumName        string               `json:"albumName"`
			GenreNames       []string             `json:"genreNames"`
			ReleaseDate      string               `json:"releaseDate"`
			TrackNumber      int                  `json:"trackNumber"`
			DurationInMillis int                  `json:"durationInMillis"`
			ISRC             string               `json:"isrc"`
			ContentRating    string               `json:"contentRating"`
			URL              string               `json:"url"`
			Artwork          rawMusicVideoArtwork `json:"artwork"`
		} `json:"attributes"`
		Relationships struct {
			Artists struct {
				Data []struct {
					ID         string `json:"id"`
					Attributes struct {
						Name    string               `json:"name"`
						URL     string               `json:"url"`
						Artwork rawMusicVideoArtwork `json:"artwork"`
					} `json:"attributes"`
				} `json:"data"`
			} `json:"artists"`
			Albums struct {
				Data []struct {
					ID         string `json:"id"`
					Attributes struct {
						Name       string               `json:"name"`
						ArtistName string               `json:"artistName"`
						Artwork    rawMusicVideoArtwork `json:"artwork"`
					} `json:"attributes"`
				} `json:"data"`
			} `json:"albums"`
		} `json:"relationships"`
	} `json:"data"`
}

// MusicVideo reads catalog metadata for a single Apple Music music video via
// GET /v1/catalog/{storefront}/music-videos/{id}, served through the
// process-wide catalog metadata cache.
func (c *CatalogClient) MusicVideo(ctx context.Context, storefront, id string) (Song, error) {
	key := c.catalogKey("music-video", storefront, id)
	val, err := c.cache.Do(ctx, key, songCacheTTL, songCacheBytes, func(fetchCtx context.Context) (any, error) {
		params := url.Values{
			"include": {"artists,albums"},
		}
		if lang := c.api.Language(); lang != "" {
			params.Set("l", lang)
		}
		var raw rawMusicVideoResponse
		endpoint := fmt.Sprintf("/v1/catalog/%s/music-videos/%s", url.PathEscape(storefront), url.PathEscape(id))
		if err := c.api.DoJSON(fetchCtx, ampapi.RequestOptions{
			PathOrURL: endpoint,
			Query:     params,
		}, &raw); err != nil {
			return Song{}, cleanAMPAPIError(err)
		}
		if len(raw.Data) == 0 {
			return Song{}, fmt.Errorf("music video %s not found in storefront %s", id, storefront)
		}
		item := raw.Data[0]
		attr := item.Attributes
		song := Song{
			ID:               item.ID,
			Name:             attr.Name,
			ArtistName:       attr.ArtistName,
			AlbumName:        attr.AlbumName,
			GenreNames:       attr.GenreNames,
			PrimaryGenre:     PrimaryGenre(attr.GenreNames),
			ReleaseDate:      attr.ReleaseDate,
			TrackNumber:      attr.TrackNumber,
			DurationInMillis: attr.DurationInMillis,
			ISRC:             attr.ISRC,
			ContentRating:    attr.ContentRating,
			ArtworkURL:       attr.Artwork.URL,
			ArtworkColors:    attr.Artwork.colors(),
			URL:              attr.URL,
		}
		if len(item.Relationships.Artists.Data) > 0 {
			ar := item.Relationships.Artists.Data[0]
			song.ArtistID = ar.ID
			song.ArtistURL = ar.Attributes.URL
			song.ArtistArtworkURL = ar.Attributes.Artwork.URL
			names := make([]string, 0, len(item.Relationships.Artists.Data))
			for _, a := range item.Relationships.Artists.Data {
				if name := strings.TrimSpace(a.Attributes.Name); name != "" {
					names = append(names, name)
				}
			}
			if len(names) > 0 {
				song.Artists = names
			}
		}
		if len(item.Relationships.Albums.Data) > 0 {
			al := item.Relationships.Albums.Data[0]
			song.AlbumID = al.ID
			if song.AlbumName == "" {
				song.AlbumName = al.Attributes.Name
			}
			if al.Attributes.ArtistName != "" {
				song.AlbumArtist = al.Attributes.ArtistName
			}
			song.AlbumArtworkURL = al.Attributes.Artwork.URL
			song.AlbumArtworkColors = al.Attributes.Artwork.colors()
		}
		return song, nil
	})
	if err != nil {
		return Song{}, err
	}
	return cloneSong(val.(Song)), nil
}
