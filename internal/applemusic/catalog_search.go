package applemusic

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// SearchType is one result group of a catalog search, named as Apple names the
// group in the request's types parameter and in the response.
type SearchType string

// The result groups Search reads.
const (
	SearchSongs       SearchType = "songs"
	SearchAlbums      SearchType = "albums"
	SearchPlaylists   SearchType = "playlists"
	SearchArtists     SearchType = "artists"
	SearchMusicVideos SearchType = "music-videos"
)

// SearchTypes lists every SearchType in the order results are shown.
var SearchTypes = []SearchType{SearchSongs, SearchAlbums, SearchPlaylists, SearchArtists, SearchMusicVideos}

// SearchResults holds one catalog search's hits per group, each in Apple's
// relevance order. NextOffset maps a group to the offset of its next page and
// holds only the groups Apple reports more hits for. InLibrary maps a group to
// the hits Apple marked as in or not in the user's library, by catalog id; it
// holds only the hits Apple answered for (songs, albums and playlists, and
// only when the search carried a usable media-user-token).
type SearchResults struct {
	Songs []Song
	// LyricSnippets holds query-specific matches by song ID, separate from
	// the shared ampapi.Song used for catalog metadata and playback.
	LyricSnippets map[string]string
	Albums        []Collection
	Playlists     []Collection
	Artists       []Artist
	MusicVideos   []Song
	NextOffset    map[SearchType]int
	InLibrary     map[SearchType]map[string]bool
	TokenRejected bool // the search endpoint refused the supplied user token
}

// An anonymous response is usable by the caller, but not a cacheable answer
// for the authenticated key. Cache.Do shares the result and skips insertion.
var errAnonymousSearch = errors.New("catalog search fell back to anonymous access")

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
		result, err := c.fetchSearch(fetchCtx, storefront, term, types, limit, offset, mediaUserToken)
		if result.TokenRejected && err == nil {
			return result, errAnonymousSearch
		}
		return result, err
	})
	if errors.Is(err, errAnonymousSearch) {
		err = nil
	}
	if val == nil {
		return SearchResults{}, err
	}
	return cloneSearchResults(val.(SearchResults)), err
}

func (c *CatalogClient) fetchSearch(ctx context.Context, storefront, term string, types []SearchType, limit, offset int, mediaUserToken string) (SearchResults, error) {
	names := make([]string, 0, len(types))
	for _, t := range types {
		names = append(names, string(t))
	}
	var rejected bool
	if mediaUserToken != "" {
		ctx = ampapi.WithUserTokenRefresh(ctx, mediaUserToken, func(context.Context) (string, error) {
			rejected = true
			return "", nil // let AMP remove extend=inLibrary and retry anonymously
		})
	}
	resp, err := c.api.Search(ctx, storefront, term, ampapi.SearchOptions{
		Types:           names,
		Mapped:          true,
		LyricHighlights: true,
		Limit:           limit,
		Offset:          offset,
		MediaUserToken:  mediaUserToken,
	})
	if err != nil {
		return SearchResults{TokenRejected: rejected}, cleanAMPAPIError(err)
	}
	out := SearchResults{TokenRejected: rejected, NextOffset: map[SearchType]int{}, InLibrary: map[SearchType]map[string]bool{}}
	for _, typ := range SearchTypes {
		group := resp.Results[string(typ)]
		if group == nil {
			continue
		}
		if group.NextOffset > 0 {
			out.NextOffset[typ] = group.NextOffset
		}
		for _, ref := range group.Data {
			raw := resp.Resolve(ref)
			if raw == nil || raw.Type != string(typ) {
				continue
			}
			switch typ {
			case SearchSongs:
				out.Songs = append(out.Songs, mapSearchSong(&resp.Document, raw))
				if snippet := ref.Meta.LyricSnippet(); snippet != "" {
					if out.LyricSnippets == nil {
						out.LyricSnippets = make(map[string]string)
					}
					out.LyricSnippets[raw.ID] = snippet
				}
			case SearchAlbums:
				out.Albums = append(out.Albums, mapSearchAlbum(&resp.Document, raw))
			case SearchPlaylists:
				out.Playlists = append(out.Playlists, mapSearchPlaylist(raw))
			case SearchArtists:
				out.Artists = append(out.Artists, mapSearchArtist(raw))
				continue
			case SearchMusicVideos:
				out.MusicVideos = append(out.MusicVideos, mapSearchSong(&resp.Document, raw))
			}
			if a := raw.Attrs(); mediaUserToken != "" && !rejected && a.InLibraryKnown {
				if out.InLibrary[typ] == nil {
					out.InLibrary[typ] = map[string]bool{}
				}
				out.InLibrary[typ][raw.ID] = a.InLibrary
			}
		}
	}
	c.notePlayback(storefront, out.Songs...)
	return out, nil
}

// SearchSuggestions returns anonymous completion terms in Apple's order.
func (c *CatalogClient) SearchSuggestions(ctx context.Context, storefront, term string, limit int) ([]string, error) {
	key := catalogCacheKey{kind: "suggestions", storefront: storefront, language: c.cfg.Language, id: fmt.Sprintf("%d:%s", limit, term)}
	val, err := c.cache.Do(ctx, key, suggestionsCacheTTL, suggestionsCacheBytes, func(ctx context.Context) (any, error) {
		terms, err := c.api.SearchSuggestions(ctx, storefront, term, ampapi.SearchSuggestionsOptions{Limit: limit})
		if err != nil {
			return nil, cleanAMPAPIError(err)
		}
		if limit > 0 && len(terms) > limit {
			terms = slices.Clone(terms[:limit])
		}
		return terms, nil
	})
	if err != nil {
		return nil, err
	}
	return slices.Clone(val.([]string)), nil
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

func resourceArtistCredits(data []*ampapi.Resource) []ArtistCredit {
	var credits []ArtistCredit
	for _, r := range data {
		if r == nil {
			continue
		}
		if name := strings.TrimSpace(r.Attrs().Name); name != "" {
			credits = append(credits, ArtistCredit{ID: r.ID, Name: name})
		}
	}
	return credits
}

// A relationship may still identify a catalog item when Apple omitted
// its attributes from the map. Preserve that ID and the original order.
func searchRelated(doc *ampapi.Document, raw *ampapi.Resource, name string) []*ampapi.Resource {
	refs := raw.Related(name).Data
	if doc == nil || len(doc.Resources) == 0 {
		return refs
	}
	data := slices.Clone(refs)
	for i, ref := range refs {
		if resolved := doc.Resolve(ref); resolved != nil {
			data[i] = resolved
		}
	}
	return data
}

func mapSearchSong(doc *ampapi.Document, raw *ampapi.Resource) Song {
	a := raw.Attrs()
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
	var kind URLType
	if raw.Type == "music-videos" || raw.Type == "library-music-videos" {
		kind = TypeVideo
	}
	artistsData := searchRelated(doc, raw, "artists")
	s := Song{
		ID:                 raw.ID,
		Kind:               kind,
		Name:               a.Name,
		ArtistName:         a.ArtistName,
		Artists:            resourceArtistNames(artistsData),
		ArtistCredits:      resourceArtistCredits(artistsData),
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
	s.ExtendedAssetURLsKnown = a.ExtendedAssetURLs != nil
	if albums := searchRelated(doc, raw, "albums"); len(albums) > 0 && albums[0] != nil {
		al := albums[0]
		aa := al.Attrs()
		s.AlbumID = al.ID
		s.AlbumArtist = aa.ArtistName
		if !aa.IsCompilation {
			s.AlbumArtists = resourceArtistNames(searchRelated(doc, al, "artists"))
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
			s.ArtistArtworkWidth = ar.Attrs().Artwork.Width
			s.ArtistArtworkHeight = ar.Attrs().Artwork.Height
		}
		s.ArtistURL = ar.Attrs().URL
	}
	return s
}

func mapSearchAlbum(doc *ampapi.Document, raw *ampapi.Resource) Collection {
	a := raw.Attrs()
	var artistID, artistArt, artistURL string
	var artistArtW, artistArtH int
	var artists []string
	var credits []ArtistCredit
	if related := searchRelated(doc, raw, "artists"); len(related) > 0 && related[0] != nil {
		ar := related[0]
		artistID = ar.ID
		if ar.Attrs().Artwork != nil {
			artistArt = ar.Attrs().Artwork.URL
			artistArtW = ar.Attrs().Artwork.Width
			artistArtH = ar.Attrs().Artwork.Height
		}
		artistURL = ar.Attrs().URL
		credits = resourceArtistCredits(related)
		if !a.IsCompilation {
			artists = resourceArtistNames(related)
		}
	}
	artistURL = firstNonEmpty(artistURL, a.ArtistURL)
	artistID = firstNonEmpty(artistID, ArtistIDFromURL(artistURL))
	artURL := ""
	if a.Artwork != nil {
		artURL = a.Artwork.URL
	}
	return Collection{
		ID:                  raw.ID,
		Type:                TypeAlbum,
		Name:                a.Name,
		Artist:              a.ArtistName,
		Artists:             artists,
		ArtistCredits:       credits,
		ArtworkURL:          artURL,
		ArtworkColors:       a.Artwork.Colors(),
		ArtistID:            artistID,
		ArtistArtworkURL:    artistArt,
		ArtistArtworkWidth:  artistArtW,
		ArtistArtworkHeight: artistArtH,
		ArtistURL:           artistURL,
		ReleaseDate:         a.ReleaseDate,
		GenreNames:          a.GenreNames,
		PrimaryGenre:        PrimaryGenre(a.GenreNames),
		ContentRating:       a.ContentRating,
		AppleDigitalMaster:  a.IsMasteredForItunes,
		URL:                 a.URL,
		TrackCount:          a.TrackCount,
		AudioTraits:         a.AudioTraits,
		IsSingle:            a.IsSingle,
	}
}

func mapSearchPlaylist(raw *ampapi.Resource) Collection {
	a := raw.Attrs()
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

func mapSearchArtist(raw *ampapi.Resource) Artist {
	a := raw.Attrs()
	artURL := ""
	var artW, artH int
	if a.Artwork != nil {
		artURL = a.Artwork.URL
		artW = a.Artwork.Width
		artH = a.Artwork.Height
	}
	return Artist{
		ID:            raw.ID,
		Name:          a.Name,
		URL:           a.URL,
		GenreNames:    a.GenreNames,
		ArtworkURL:    artURL,
		ArtworkWidth:  artW,
		ArtworkHeight: artH,
		ArtworkColors: a.Artwork.Colors(),
	}
}
