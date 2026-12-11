package applemusic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// SearchType is one result group of a catalog search, named as Apple names the
// group in the request's types parameter and in the response.
type SearchType string

// The result groups Search reads.
const (
	SearchSongs     SearchType = "songs"
	SearchAlbums    SearchType = "albums"
	SearchPlaylists SearchType = "playlists"
	SearchArtists   SearchType = "artists"
)

// SearchTypes lists every SearchType in the order results are shown.
var SearchTypes = []SearchType{SearchSongs, SearchAlbums, SearchPlaylists, SearchArtists}

// SearchResults holds one catalog search's hits per group, each in Apple's
// relevance order. NextOffset maps a group to the offset of its next page and
// holds only the groups Apple reports more hits for. InLibrary maps a group to
// the hits Apple marked as in or not in the user's library, by catalog id; it
// holds only the hits Apple answered for (songs, albums and playlists, and
// only when the search carried a usable media-user-token).
type SearchResults struct {
	Songs      []Song
	Albums     []Collection
	Playlists  []Collection
	Artists    []Artist
	NextOffset map[SearchType]int
	InLibrary  map[SearchType]map[string]bool
}

type searchAttributes struct {
	ampapi.Attributes
	// InLibrary shadows ampapi.Attributes.InLibrary (bool) with *bool so Search
	// distinguishes an explicit false from an absent attribute.
	InLibrary *bool `json:"inLibrary"`
}

type searchResource struct {
	ID            string                          `json:"id"`
	Type          string                          `json:"type"`
	Attributes    searchAttributes                `json:"attributes"`
	Relationships map[string]*ampapi.Relationship `json:"relationships"`
}

type catalogSearchResponse struct {
	Results struct {
		Songs     searchGroup `json:"songs"`
		Albums    searchGroup `json:"albums"`
		Playlists searchGroup `json:"playlists"`
		Artists   searchGroup `json:"artists"`
	} `json:"results"`
}

type searchGroup struct {
	Data []searchResource `json:"data"`
	Next string           `json:"next"`
}

func searchCacheID(term string, types []SearchType, limit, offset int, mediaUserToken string) string {
	sorted := make([]string, 0, len(types))
	for _, t := range types {
		sorted = append(sorted, string(t))
	}
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	tokenHash := ""
	if mediaUserToken != "" {
		sum := sha256.Sum256([]byte(mediaUserToken))
		tokenHash = hex.EncodeToString(sum[:16])
	}
	return fmt.Sprintf("q=%s\x00t=%s\x00l=%d\x00o=%d\x00u=%s", term, strings.Join(sorted, ","), limit, offset, tokenHash)
}

// Search reads one page of catalog hits for term in storefront: limit hits per
// group in types, starting at offset in each. A non-empty mediaUserToken asks
// Apple to mark each song, album and playlist hit as in the user's library
// (extend=inLibrary); if Apple rejects the token, Search retries anonymously
// without extend=inLibrary so a stale token never breaks search.
func (c *CatalogClient) Search(ctx context.Context, storefront, term string, types []SearchType, limit, offset int, mediaUserToken string) (SearchResults, error) {
	key := catalogCacheKey{
		kind:       "search",
		storefront: storefront,
		language:   c.cfg.Language,
		id:         searchCacheID(term, types, limit, offset, mediaUserToken),
	}
	val, err := c.cache.Do(ctx, key, searchCacheTTL, searchResultsCacheBytes, func(fetchCtx context.Context) (any, error) {
		return c.fetchSearch(fetchCtx, storefront, term, types, limit, offset, mediaUserToken)
	})
	if err != nil {
		return SearchResults{}, err
	}
	return cloneSearchResults(val.(SearchResults)), nil
}

func (c *CatalogClient) fetchSearch(ctx context.Context, storefront, term string, types []SearchType, limit, offset int, mediaUserToken string) (SearchResults, error) {
	names := make([]string, 0, len(types))
	for _, t := range types {
		names = append(names, string(t))
	}
	params := url.Values{
		"term":  []string{term},
		"types": []string{strings.Join(names, ",")},
		"limit": []string{strconv.Itoa(limit)},
	}
	c.setLanguage(params)
	if slices.Contains(types, SearchSongs) {
		params.Set("include[songs]", "albums,artists")
	}
	if slices.Contains(types, SearchAlbums) {
		params.Set("include[albums]", "artists")
	}
	if offset > 0 {
		params.Set("offset", strconv.Itoa(offset))
	}
	path := fmt.Sprintf("/v1/catalog/%s/search", storefront)
	var resp catalogSearchResponse
	var err error
	if mediaUserToken != "" {
		marked := url.Values{"extend": []string{"inLibrary"}}
		for k, v := range params {
			marked[k] = v
		}
		err = c.api.DoJSON(ctx, ampapi.RequestOptions{
			Method:         http.MethodGet,
			PathOrURL:      path,
			Query:          marked,
			MediaUserToken: mediaUserToken,
		}, &resp)
		if err != nil && IsUserTokenRejected(err) {
			resp = catalogSearchResponse{}
			err = c.api.DoJSON(ctx, ampapi.RequestOptions{
				Method:    http.MethodGet,
				PathOrURL: path,
				Query:     params,
			}, &resp)
		}
	} else {
		err = c.api.DoJSON(ctx, ampapi.RequestOptions{
			Method:    http.MethodGet,
			PathOrURL: path,
			Query:     params,
		}, &resp)
	}
	if err != nil {
		return SearchResults{}, cleanAMPAPIError(err)
	}
	out := SearchResults{NextOffset: map[SearchType]int{}, InLibrary: map[SearchType]map[string]bool{}}
	mark := func(group SearchType, id string, in *bool) {
		if in == nil {
			return
		}
		if out.InLibrary[group] == nil {
			out.InLibrary[group] = map[string]bool{}
		}
		out.InLibrary[group][id] = *in
	}
	for _, raw := range resp.Results.Songs.Data {
		if raw.Type == "songs" {
			out.Songs = append(out.Songs, mapSearchSong(raw))
			mark(SearchSongs, raw.ID, raw.Attributes.InLibrary)
		}
	}
	for _, raw := range resp.Results.Albums.Data {
		if raw.Type == "albums" {
			out.Albums = append(out.Albums, mapSearchAlbum(raw))
			mark(SearchAlbums, raw.ID, raw.Attributes.InLibrary)
		}
	}
	for _, raw := range resp.Results.Playlists.Data {
		if raw.Type == "playlists" {
			out.Playlists = append(out.Playlists, mapSearchPlaylist(raw))
			mark(SearchPlaylists, raw.ID, raw.Attributes.InLibrary)
		}
	}
	for _, raw := range resp.Results.Artists.Data {
		out.Artists = append(out.Artists, mapSearchArtist(raw))
	}
	for group, next := range map[SearchType]string{
		SearchSongs:     resp.Results.Songs.Next,
		SearchAlbums:    resp.Results.Albums.Next,
		SearchPlaylists: resp.Results.Playlists.Next,
		SearchArtists:   resp.Results.Artists.Next,
	} {
		if n := nextOffset(next, offset+limit); n > 0 {
			out.NextOffset[group] = n
		}
	}
	return out, nil
}

// ArtistAlbumsPage reads limit of an artist's albums from offset, in the order
// of Apple's albums relationship. Past the first page, a 404 is normalized to
// an empty page.
func (c *CatalogClient) ArtistAlbumsPage(ctx context.Context, storefront, id string, limit, offset int) (AlbumPage, error) {
	page, err := c.api.ArtistAlbumsPage(ctx, storefront, id, offset, limit)
	if err != nil {
		return AlbumPage{}, cleanAMPAPIError(err)
	}
	return page, nil
}

func resourceArtistNames(data []*ampapi.Resource) []string {
	if len(data) == 0 {
		return nil
	}
	names := make([]string, 0, len(data))
	for _, r := range data {
		if name := strings.TrimSpace(r.Attrs().Name); name != "" {
			names = append(names, name)
		}
	}
	return names
}

func mapSearchSong(raw searchResource) Song {
	a := raw.Attributes
	hasTimeSynced := a.HasTimeSyncedLyrics != nil && *a.HasTimeSyncedLyrics
	plainLyricsOnly := a.HasLyrics && a.HasTimeSyncedLyrics != nil && !*a.HasTimeSyncedLyrics
	artURL := ""
	if a.Artwork != nil {
		artURL = a.Artwork.URL
	}
	enhHLS := ""
	if a.ExtendedAssetURLs != nil {
		enhHLS = a.ExtendedAssetURLs.EnhancedHLS
	}
	var artistsData []*ampapi.Resource
	if rel := raw.Relationships["artists"]; rel != nil {
		artistsData = rel.Data
	}
	s := Song{
		ID:                 raw.ID,
		Name:               a.Name,
		ArtistName:         a.ArtistName,
		Artists:            resourceArtistNames(artistsData),
		AlbumName:          a.AlbumName,
		ComposerName:       a.ComposerName,
		GenreNames:         a.GenreNames,
		PrimaryGenre:       PrimaryGenre(a.GenreNames),
		ReleaseDate:        a.ReleaseDate,
		TrackNumber:        a.TrackNumber,
		DiscNumber:         a.DiscNumber,
		DurationInMillis:   int(a.DurationInMillis),
		ISRC:               a.ISRC,
		ContentRating:      a.ContentRating,
		HasLyrics:          a.HasLyrics || hasTimeSynced,
		PlainLyricsOnly:    plainLyricsOnly,
		AppleDigitalMaster: a.IsAppleDigitalMaster,
		ArtworkURL:         artURL,
		ArtworkColors:      a.Artwork.Colors(),
		EnhancedHLS:        enhHLS,
		HiResLossless:      slices.Contains(a.AudioTraits, "hi-res-lossless"),
		AudioTraits:        a.AudioTraits,
		URL:                a.URL,
	}
	if rel := raw.Relationships["albums"]; rel != nil && len(rel.Data) > 0 && rel.Data[0] != nil {
		al := rel.Data[0]
		aa := al.Attrs()
		s.AlbumID = al.ID
		s.AlbumArtist = aa.ArtistName
		if !aa.IsCompilation {
			s.AlbumArtists = resourceArtistNames(al.Related("artists").Data)
		}
		s.AlbumRelease = aa.ReleaseDate
		if aa.Artwork != nil {
			s.AlbumArtworkURL = aa.Artwork.URL
			s.AlbumArtworkColors = aa.Artwork.Colors()
		}
		s.Copyright = aa.Copyright
		s.RecordLabel = aa.RecordLabel
		s.UPC = aa.UPC
		s.TrackCount = aa.TrackCount
	}
	if len(artistsData) > 0 && artistsData[0] != nil {
		ar := artistsData[0]
		s.ArtistID = ar.ID
		if ar.Attrs().Artwork != nil {
			s.ArtistArtworkURL = ar.Attrs().Artwork.URL
		}
		s.ArtistURL = ar.Attrs().URL
	}
	return s
}

func mapSearchAlbum(raw searchResource) Collection {
	a := raw.Attributes
	var artistID, artistArt, artistURL string
	var artists []string
	if rel := raw.Relationships["artists"]; rel != nil && len(rel.Data) > 0 && rel.Data[0] != nil {
		ar := rel.Data[0]
		artistID = ar.ID
		if ar.Attrs().Artwork != nil {
			artistArt = ar.Attrs().Artwork.URL
		}
		artistURL = ar.Attrs().URL
		if !a.IsCompilation {
			artists = resourceArtistNames(rel.Data)
		}
	}
	artistURL = firstNonEmpty(artistURL, a.ArtistURL)
	artistID = firstNonEmpty(artistID, ArtistIDFromURL(artistURL))
	artURL := ""
	if a.Artwork != nil {
		artURL = a.Artwork.URL
	}
	return Collection{
		ID:                 raw.ID,
		Type:               TypeAlbum,
		Name:               a.Name,
		Artist:             a.ArtistName,
		Artists:            artists,
		ArtworkURL:         artURL,
		ArtworkColors:      a.Artwork.Colors(),
		ArtistID:           artistID,
		ArtistArtworkURL:   artistArt,
		ArtistURL:          artistURL,
		ReleaseDate:        a.ReleaseDate,
		GenreNames:         a.GenreNames,
		PrimaryGenre:       PrimaryGenre(a.GenreNames),
		ContentRating:      a.ContentRating,
		AppleDigitalMaster: a.IsMasteredForItunes,
		URL:                a.URL,
		TrackCount:         a.TrackCount,
		AudioTraits:        a.AudioTraits,
		IsSingle:           a.IsSingle,
	}
}

func mapSearchPlaylist(raw searchResource) Collection {
	a := raw.Attributes
	artURL := ""
	if a.Artwork != nil {
		artURL = a.Artwork.URL
	}
	return Collection{
		ID:            raw.ID,
		Type:          TypePlaylist,
		Name:          a.Name,
		Artist:        firstNonEmpty(a.CuratorName, a.ArtistName),
		ArtworkURL:    artURL,
		ArtworkColors: a.Artwork.Colors(),
		URL:           a.URL,
		AudioTraits:   a.AudioTraits,
	}
}

func mapSearchArtist(raw searchResource) Artist {
	a := raw.Attributes
	artURL := ""
	if a.Artwork != nil {
		artURL = a.Artwork.URL
	}
	return Artist{
		ID:            raw.ID,
		Name:          a.Name,
		URL:           a.URL,
		GenreNames:    a.GenreNames,
		ArtworkURL:    artURL,
		ArtworkColors: a.Artwork.Colors(),
	}
}

// nextOffset reads the offset query parameter of Apple's next link, falling
// back to fallback when the link has none it can parse; no link means 0.
func nextOffset(next string, fallback int) int {
	next = strings.TrimSpace(next)
	if next == "" {
		return 0
	}
	if u, err := url.Parse(next); err == nil {
		if n, err := strconv.Atoi(u.Query().Get("offset")); err == nil && n > 0 {
			return n
		}
	}
	return fallback
}
