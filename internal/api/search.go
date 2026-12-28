package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// searchTimeout bounds GET /search and GET /artists/{id}/albums: the console
// searches as the person types, and an answer later than this is no use.
const searchTimeout = 10 * time.Second

// Page sizes per result group. amp-api refuses a search limit above 50; the
// albums relationship takes up to 100.
const (
	searchDefaultLimit       = 10
	searchMaxLimit           = 50
	artistAlbumsDefaultLimit = 25
	artistAlbumsMaxLimit     = 100
	searchMaxTermRunes       = 200
)

// catalogIDPattern is a catalog artist or album id: Apple's are all digits,
// and the id goes into the upstream request path.
var catalogIDPattern = regexp.MustCompile(`^[0-9]{1,20}$`)

// searchHit is the SearchSong, SearchAlbum, SearchPlaylist and SearchArtist
// schemas: the fields every hit has, then the ones its type has. The
// metadata fields carry the names and meaning of the LookupResponse fields
// of the same name.
type searchHit struct {
	ID                 string                    `json:"id"`
	Type               applemusic.URLType        `json:"type"`
	Name               string                    `json:"name"`
	URL                string                    `json:"url"`
	ArtworkURL         string                    `json:"artwork_url,omitempty"`
	ArtworkBgColor     string                    `json:"artwork_bg_color,omitempty"`
	ArtworkTextColor1  string                    `json:"artwork_text_color1,omitempty"`
	ArtworkTextColor2  string                    `json:"artwork_text_color2,omitempty"`
	ArtworkTextColor3  string                    `json:"artwork_text_color3,omitempty"`
	ArtworkTextColor4  string                    `json:"artwork_text_color4,omitempty"`
	ArtistName         string                    `json:"artist_name,omitempty"`
	ArtistID           string                    `json:"artist_id,omitempty"`
	ArtistCredits      []applemusic.ArtistCredit `json:"artist_credits,omitempty"`
	AlbumName          string                    `json:"album_name,omitempty"`
	AlbumID            string                    `json:"album_id,omitempty"`
	LyricSnippet       string                    `json:"lyric_snippet,omitempty"`
	ReleaseDate        string                    `json:"release_date,omitempty"`
	Genre              string                    `json:"genre,omitempty"`
	TrackCount         int                       `json:"track_count,omitempty"`
	DurationMS         int                       `json:"duration_ms,omitempty"`
	ContentRating      string                    `json:"content_rating,omitempty"`
	AppleDigitalMaster bool                      `json:"apple_digital_master,omitempty"`
	AudioTraits        []string                  `json:"audio_traits,omitempty"`
	// ReleaseKind is the Apple Music artist shelf this release came from
	// ("albums", "singles", "live", "compilations", "appears_on"), when read
	// from an artist's native views.
	ReleaseKind string `json:"release_kind,omitempty"`
	// InAppleLibrary is whether the hit is in the user's Apple Music account
	// library; absent when that is not known (markAppleLibrary).
	InAppleLibrary *bool `json:"in_apple_library,omitempty"`
	// Resource is the record holding the hit (markResources); absent when
	// none does.
	Resource *domain.ResourceMark `json:"resource,omitempty"`
}

// hitGroup is the SearchGroup schema.
type hitGroup struct {
	Items      []*searchHit `json:"items"`
	NextOffset int          `json:"next_offset,omitempty"`
}

type searchResponse struct {
	Term        string    `json:"term"`
	Storefront  string    `json:"storefront"`
	Songs       *hitGroup `json:"songs,omitempty"`
	Albums      *hitGroup `json:"albums,omitempty"`
	Playlists   *hitGroup `json:"playlists,omitempty"`
	Artists     *hitGroup `json:"artists,omitempty"`
	MusicVideos *hitGroup `json:"music_videos,omitempty"`
}

type artistSection struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Count      int    `json:"count"`
	TrackCount int    `json:"track_count,omitempty"`
}

type artistReleaseGroup struct {
	Shelves    []string `json:"shelves"`
	Count      int      `json:"count"`
	TrackCount int      `json:"track_count,omitempty"`
}

func buildArtistSections(disc applemusic.ArtistDiscography) ([]artistSection, int, []artistReleaseGroup) {
	shelfBit := make(map[string]uint8, len(domain.ArtistSectionIncludes))
	for i, id := range domain.ArtistSectionIncludes {
		shelfBit[id] = 1 << i
	}
	type albumMembership struct {
		mask   uint8
		tracks int
	}
	byAlbum := make(map[string]*albumMembership)
	anonSeq := 0

	sections := make([]artistSection, 0, len(disc.Sections)+1)
	for _, sec := range disc.Sections {
		if len(sec.Albums) == 0 {
			continue
		}
		bit := shelfBit[sec.ID]
		count := 0
		tracks := 0
		seen := make(map[string]bool, len(sec.Albums))
		for _, alb := range sec.Albums {
			key := alb.ID
			if key != "" {
				if seen[key] {
					continue
				}
				seen[key] = true
			} else {
				anonSeq++
				key = fmt.Sprintf("__anon:%s:%d", sec.ID, anonSeq)
			}
			count++
			if alb.TrackCount > 0 {
				tracks += alb.TrackCount
			}
			if bit != 0 {
				m := byAlbum[key]
				if m == nil {
					m = &albumMembership{}
					byAlbum[key] = m
				}
				m.mask |= bit
				if alb.TrackCount > m.tracks {
					m.tracks = alb.TrackCount
				}
			}
		}
		sections = append(sections, artistSection{
			ID:         sec.ID,
			Label:      domain.ArtistSectionLabel(sec.ID),
			Count:      count,
			TrackCount: tracks,
		})
	}
	if len(disc.MusicVideos) > 0 {
		sections = append(sections, artistSection{
			ID:    domain.ArtistIncludeMusicVideos,
			Label: domain.ArtistSectionLabel(domain.ArtistIncludeMusicVideos),
			Count: len(disc.MusicVideos),
		})
	}

	var buckets [1 << 5]artistReleaseGroup
	var primaryMask uint8
	for _, id := range domain.ArtistPrimaryIncludes {
		primaryMask |= shelfBit[id]
	}
	primaryTracks := 0
	for _, m := range byAlbum {
		if m.mask == 0 || int(m.mask) >= len(buckets) {
			continue
		}
		b := &buckets[m.mask]
		b.Count++
		b.TrackCount += m.tracks
		if m.mask&primaryMask != 0 {
			primaryTracks += m.tracks
		}
	}
	var groups []artistReleaseGroup
	for mask := 1; mask < len(buckets); mask++ {
		if buckets[mask].Count == 0 {
			continue
		}
		var shelves []string
		for i, id := range domain.ArtistSectionIncludes {
			if mask&(1<<i) != 0 {
				shelves = append(shelves, id)
			}
		}
		g := buckets[mask]
		g.Shelves = shelves
		groups = append(groups, g)
	}
	return sections, primaryTracks, groups
}

type artistAlbumsResponse struct {
	Storefront        string               `json:"storefront"`
	Artist            *searchHit           `json:"artist"`
	Include           string               `json:"include,omitempty"`
	PrimaryTotal      int                  `json:"primary_total,omitempty"`
	PrimaryTrackCount int                  `json:"primary_track_count,omitempty"`
	Sections          []artistSection      `json:"sections,omitempty"`
	ReleaseGroups     []artistReleaseGroup `json:"release_groups,omitempty"`
	Albums            hitGroup             `json:"albums"`
}

type discographyKey struct{ storefront, language, id string }
type discographyCache = ampapi.Cache[discographyKey, applemusic.ArtistDiscography]

func newDiscographyCache() *discographyCache {
	// Each complete, immutable discography costs one slot. All include and
	// offset variants page over that same snapshot until expiry.
	return ampapi.NewCache[discographyKey, applemusic.ArtistDiscography](artistCacheMax)
}

const artistCacheTTL = 60 * time.Second
const artistCacheMax = 32

func (h *searchHit) setArtwork(url string, colors applemusic.ArtworkColors) {
	h.ArtworkURL = url
	h.ArtworkBgColor = colors.BgColor
	h.ArtworkTextColor1 = colors.TextColor1
	h.ArtworkTextColor2 = colors.TextColor2
	h.ArtworkTextColor3 = colors.TextColor3
	h.ArtworkTextColor4 = colors.TextColor4
}

func songHit(storefront string, song applemusic.Song) *searchHit {
	h := &searchHit{
		ID: song.ID, Type: applemusic.TypeSong, Name: song.Name, URL: hitURL(applemusic.TypeSong, storefront, song.ID, song.URL),
		ArtistName: song.ArtistName, ArtistID: song.ArtistID, ArtistCredits: song.ArtistCredits, AlbumName: song.AlbumName, AlbumID: song.AlbumID, ReleaseDate: song.ReleaseDate,
		Genre: applemusic.PrimaryGenre(song.GenreNames), DurationMS: song.DurationInMillis,
		ContentRating: song.ContentRating, AppleDigitalMaster: song.AppleDigitalMaster, AudioTraits: song.AudioTraits,
	}
	h.setArtwork(song.DisplayArtwork())
	return h
}

func albumHit(storefront string, album applemusic.Collection) *searchHit {
	h := &searchHit{
		ID: album.ID, Type: applemusic.TypeAlbum, Name: album.Name, URL: hitURL(applemusic.TypeAlbum, storefront, album.ID, album.URL),
		ArtistName: album.Artist, ArtistID: album.ArtistID, ArtistCredits: album.ArtistCredits, ReleaseDate: album.ReleaseDate, Genre: applemusic.PrimaryGenre(album.GenreNames),
		TrackCount: album.TrackCount, ContentRating: album.ContentRating, AppleDigitalMaster: album.AppleDigitalMaster,
		AudioTraits: album.AudioTraits, ReleaseKind: album.ReleaseKind,
	}
	h.setArtwork(album.ArtworkURL, album.ArtworkColors)
	return h
}

func playlistHit(storefront string, playlist applemusic.Collection) *searchHit {
	h := &searchHit{
		ID: playlist.ID, Type: applemusic.TypePlaylist, Name: playlist.Name, URL: hitURL(applemusic.TypePlaylist, storefront, playlist.ID, playlist.URL),
		ArtistName: playlist.Artist, AudioTraits: playlist.AudioTraits,
	}
	h.setArtwork(playlist.ArtworkURL, playlist.ArtworkColors)
	return h
}

func artistHit(storefront string, artist applemusic.Artist) *searchHit {
	h := &searchHit{
		ID: artist.ID, Type: applemusic.TypeArtist, Name: artist.Name, URL: hitURL(applemusic.TypeArtist, storefront, artist.ID, artist.URL),
		Genre: applemusic.PrimaryGenre(artist.GenreNames),
	}
	h.setArtwork(artist.ArtworkURL, artist.ArtworkColors)
	return h
}

func musicVideoHit(storefront string, mv applemusic.Song) *searchHit {
	h := &searchHit{
		ID: mv.ID, Type: applemusic.TypeVideo, Name: mv.Name, URL: hitURL(applemusic.TypeVideo, storefront, mv.ID, mv.URL),
		ArtistName: mv.ArtistName, ArtistID: mv.ArtistID, ArtistCredits: mv.ArtistCredits, AlbumName: mv.AlbumName, AlbumID: mv.AlbumID, ReleaseDate: mv.ReleaseDate,
		Genre: applemusic.PrimaryGenre(mv.GenreNames), DurationMS: mv.DurationInMillis,
		ContentRating: mv.ContentRating,
	}
	h.setArtwork(mv.DisplayArtwork())
	return h
}

// hitURL is the link a submission of the hit downloads exactly that item from:
// Apple's page without its query (the l= language Apple appends), or one built
// from the kind and id when Apple sent none. A song gets a /song/ link, since
// Apple's own is an album link whose i parameter catalog.album_track_url_mode
// may read as the whole album.
func hitURL(kind applemusic.URLType, storefront, id, appleURL string) string {
	u, err := url.Parse(appleURL)
	if err != nil || u.Host != "music.apple.com" || appleURL == "" {
		return fmt.Sprintf("https://music.apple.com/%s/%s/%s", storefront, kind, id)
	}
	if kind == applemusic.TypeSong {
		// Apple's path is /<storefront>/album/<song slug>/<album id>.
		parts := strings.Split(strings.Trim(u.EscapedPath(), "/"), "/")
		if len(parts) == 4 && parts[1] == "album" && parts[2] != "" {
			return fmt.Sprintf("https://music.apple.com/%s/song/%s/%s", storefront, parts[2], id)
		}
		return fmt.Sprintf("https://music.apple.com/%s/song/%s", storefront, id)
	}
	u.RawQuery, u.Fragment = "", ""
	return u.String()
}

func parseSearchTerm(q url.Values) (string, error) {
	term := strings.Join(strings.Fields(q.Get("term")), " ")
	if term == "" {
		return "", fmt.Errorf("term is required")
	}
	if utf8.RuneCountInString(term) > searchMaxTermRunes {
		return "", fmt.Errorf("term must be at most %d characters", searchMaxTermRunes)
	}
	return term, nil
}

type suggestionsResponse struct {
	Term        string   `json:"term"`
	Storefront  string   `json:"storefront"`
	Suggestions []string `json:"suggestions"`
}

func (s *Server) searchSuggestions(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	term, err := parseSearchTerm(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	storefront, err := s.browseStorefront(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	limit := 6
	if q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
		if err != nil || limit < 1 || limit > 10 {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, "limit must be an integer between 1 and 10")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
	defer cancel()
	terms, err := s.catalog.SearchSuggestions(ctx, storefront, term, limit)
	if err != nil {
		s.writeCatalogError(ctx, w, r, err, searchTimeout, nil, "search suggestions failed", "storefront", storefront)
		return
	}
	if terms == nil {
		terms = []string{}
	}
	writeJSON(w, http.StatusOK, suggestionsResponse{Term: term, Storefront: storefront, Suggestions: terms})
}

// search answers GET /search: one page of catalog hits per requested group.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	term, err := parseSearchTerm(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	types, err := parseSearchTypes(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	storefront, err := s.browseStorefront(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	limit, offset, err := parseBrowsePage(q, searchDefaultLimit, searchMaxLimit)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	if parsedISRC, isISRC, err := applemusic.ParseISRC(term); isISRC {
		if err != nil {
			writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
			return
		}
		if parsedISRC.Storefront != "" {
			if rawSF := strings.TrimSpace(q.Get("storefront")); rawSF != "" && !strings.EqualFold(rawSF, parsedISRC.Storefront) {
				writeError(w, http.StatusBadRequest, CodeInvalidRequest, fmt.Sprintf("conflicting storefronts: query storefront %q does not match %s", storefront, parsedISRC.Canonical()))
				return
			}
			storefront = parsedISRC.Storefront
		}
		ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
		defer cancel()
		var songs []applemusic.Song
		for _, t := range types {
			if t == applemusic.SearchSongs {
				songs, err = s.catalog.SongsByISRC(ctx, storefront, parsedISRC.ISRC)
				if err != nil {
					s.writeCatalogError(ctx, w, r, err, searchTimeout, nil, "search failed", "term", term, "storefront", storefront)
					return
				}
				break
			}
		}
		resp := searchResponse{Term: term, Storefront: storefront}
		for _, t := range types {
			group := &hitGroup{Items: []*searchHit{}}
			switch t {
			case applemusic.SearchSongs:
				if offset < len(songs) {
					end := min(offset+limit, len(songs))
					for _, song := range songs[offset:end] {
						s.rememberSongAlbumPreview(storefront, song)
						group.Items = append(group.Items, songHit(storefront, song))
					}
					if end < len(songs) {
						group.NextOffset = end
					}
				}
				resp.Songs = group
			case applemusic.SearchAlbums:
				resp.Albums = group
			case applemusic.SearchPlaylists:
				resp.Playlists = group
			case applemusic.SearchArtists:
				resp.Artists = group
			case applemusic.SearchMusicVideos:
				resp.MusicVideos = group
			}
			if t == applemusic.SearchSongs {
				s.markAppleLibrary(r.Context(), storefront, t, group.Items, nil)
			}
			s.markResources(r.Context(), group.Items)
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), searchTimeout)
	defer cancel()
	account := s.tokens.AccountFor(storefront)
	pass := s.tokens.OptionalPass(ctx, account)
	var credential string
	if pass != nil {
		credential = pass.Initial()
	}
	res, err := s.catalog.Search(ctx, storefront, term, types, limit, offset, credential)
	if pass != nil {
		if res.TokenRejected {
			pass.Reject()
		}
		if !pass.Current() || s.tokens.AccountFor(storefront) != account {
			res.InLibrary = nil
		}
	}
	if err != nil {
		s.writeCatalogError(ctx, w, r, err, searchTimeout, nil, "search failed", "term", term, "storefront", storefront)
		return
	}
	resp := searchResponse{Term: term, Storefront: storefront}
	for _, t := range types {
		group := &hitGroup{Items: []*searchHit{}, NextOffset: res.NextOffset[t]}
		switch t {
		case applemusic.SearchSongs:
			for _, song := range res.Songs {
				s.rememberSongAlbumPreview(storefront, song)
				hit := songHit(storefront, song)
				hit.LyricSnippet = res.LyricSnippets[song.ID]
				group.Items = append(group.Items, hit)
			}
			resp.Songs = group
		case applemusic.SearchAlbums:
			for _, album := range res.Albums {
				s.rememberAlbumPreview(storefront, album.ID, album)
				group.Items = append(group.Items, albumHit(storefront, album))
			}
			resp.Albums = group
		case applemusic.SearchPlaylists:
			for _, playlist := range res.Playlists {
				s.rememberPlaylistPreview(storefront, playlist.ID, playlist)
				group.Items = append(group.Items, playlistHit(storefront, playlist))
			}
			resp.Playlists = group
		case applemusic.SearchArtists:
			for _, artist := range res.Artists {
				group.Items = append(group.Items, artistHit(storefront, artist))
			}
			resp.Artists = group
		case applemusic.SearchMusicVideos:
			for _, mv := range res.MusicVideos {
				s.rememberMusicVideoPreview(storefront, mv)
				group.Items = append(group.Items, musicVideoHit(storefront, mv))
			}
			resp.MusicVideos = group
		}
		s.markAppleLibrary(r.Context(), storefront, t, group.Items, res.InLibrary[t])
		s.markResources(r.Context(), group.Items)
	}
	writeJSON(w, http.StatusOK, resp)
}

// artistAlbums answers GET /artists/{artist_id}/albums: the artist, its
// non-empty native Apple Music shelves, and one page of releases for include
// (default "all": the four primary shelves excluding appears_on).
func (s *Server) artistAlbums(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("artist_id")
	if !catalogIDPattern.MatchString(id) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, "artist_id must be an Apple Music catalog id (digits)")
		return
	}
	q := r.URL.Query()
	storefront, err := s.browseStorefront(q)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	include := strings.ToLower(strings.TrimSpace(q.Get("include")))
	if !domain.ValidArtistBrowseInclude(include) {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, artistIncludeError)
		return
	}
	if include == "" {
		include = domain.ArtistIncludeAll
	}
	limit, offset, err := parseBrowsePage(q, artistAlbumsDefaultLimit, artistAlbumsMaxLimit)
	if err != nil {
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), lookupTimeout)
	defer cancel()
	if include == domain.ArtistIncludeRaw {
		artist, err := s.catalog.Artist(ctx, storefront, id)
		if err != nil {
			s.writeCatalogError(ctx, w, r, err, lookupTimeout, nil, "artist albums failed", "artist_id", id, "storefront", storefront)
			return
		}
		page, err := s.catalog.ArtistAlbumsPage(ctx, storefront, id, limit, offset)
		if err != nil {
			s.writeCatalogError(ctx, w, r, err, lookupTimeout, nil, "artist albums failed", "artist_id", id, "storefront", storefront)
			return
		}
		resp := artistAlbumsResponse{
			Storefront: storefront,
			Artist:     artistHit(storefront, artist),
			Include:    include,
			Albums:     hitGroup{Items: make([]*searchHit, 0, len(page.Albums)), NextOffset: page.NextOffset},
		}
		for _, album := range page.Albums {
			s.rememberAlbumPreview(storefront, album.ID, album)
			resp.Albums.Items = append(resp.Albums.Items, albumHit(storefront, album))
		}
		s.markAppleLibrary(r.Context(), storefront, applemusic.SearchArtists, []*searchHit{resp.Artist}, nil)
		s.markAppleLibrary(r.Context(), storefront, applemusic.SearchAlbums, resp.Albums.Items, nil)
		s.markResources(r.Context(), resp.Albums.Items)
		writeJSON(w, http.StatusOK, resp)
		return
	}
	disc, err := s.artistDiscography(ctx, storefront, id)
	if err != nil {
		s.writeCatalogError(ctx, w, r, err, lookupTimeout, nil, "artist albums failed", "artist_id", id, "storefront", storefront)
		return
	}
	for _, sec := range disc.Sections {
		for _, album := range sec.Albums {
			s.rememberAlbumPreview(storefront, album.ID, album)
		}
	}
	for _, mv := range disc.MusicVideos {
		s.rememberMusicVideoPreview(storefront, mv)
	}
	sections, primaryTracks, releaseGroups := buildArtistSections(disc)
	if include == domain.ArtistIncludeMusicVideos {
		var slice []applemusic.Song
		nextOffset := 0
		if offset < len(disc.MusicVideos) {
			end := min(offset+limit, len(disc.MusicVideos))
			slice = disc.MusicVideos[offset:end]
			if end < len(disc.MusicVideos) {
				nextOffset = end
			}
		}
		resp := artistAlbumsResponse{
			Storefront:        storefront,
			Artist:            artistHit(storefront, disc.Artist),
			Include:           include,
			PrimaryTotal:      disc.PrimaryCount(),
			PrimaryTrackCount: primaryTracks,
			Sections:          sections,
			ReleaseGroups:     releaseGroups,
			Albums:            hitGroup{Items: make([]*searchHit, 0, len(slice)), NextOffset: nextOffset},
		}
		for _, mv := range slice {
			resp.Albums.Items = append(resp.Albums.Items, musicVideoHit(storefront, mv))
		}
		s.markAppleLibrary(r.Context(), storefront, applemusic.SearchArtists, []*searchHit{resp.Artist}, nil)
		s.markAppleLibrary(r.Context(), storefront, applemusic.SearchMusicVideos, resp.Albums.Items, nil)
		s.markResources(r.Context(), resp.Albums.Items)
		writeJSON(w, http.StatusOK, resp)
		return
	}
	allForInclude := disc.AlbumsFor(include)
	var slice []applemusic.Collection
	nextOffset := 0
	if offset < len(allForInclude) {
		end := min(offset+limit, len(allForInclude))
		slice = allForInclude[offset:end]
		if end < len(allForInclude) {
			nextOffset = end
		}
	}
	resp := artistAlbumsResponse{
		Storefront:        storefront,
		Artist:            artistHit(storefront, disc.Artist),
		Include:           include,
		PrimaryTotal:      disc.PrimaryCount(),
		PrimaryTrackCount: primaryTracks,
		Sections:          sections,
		ReleaseGroups:     releaseGroups,
		Albums:            hitGroup{Items: make([]*searchHit, 0, len(slice)), NextOffset: nextOffset},
	}
	for _, album := range slice {
		resp.Albums.Items = append(resp.Albums.Items, albumHit(storefront, album))
	}
	s.markAppleLibrary(r.Context(), storefront, applemusic.SearchArtists, []*searchHit{resp.Artist}, nil)
	s.markAppleLibrary(r.Context(), storefront, applemusic.SearchAlbums, resp.Albums.Items, nil)
	s.markResources(r.Context(), resp.Albums.Items)
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) artistDiscography(ctx context.Context, storefront, id string) (applemusic.ArtistDiscography, error) {
	key := discographyKey{storefront: storefront, language: s.currentConfig().Catalog.Language, id: id}
	return s.artistCache.Do(ctx, key, artistCacheTTL, func(applemusic.ArtistDiscography) int64 { return 1 }, func(fetch context.Context) (applemusic.ArtistDiscography, error) {
		return s.catalog.ArtistDiscography(fetch, storefront, id)
	})
}

// parseSearchTypes reads types, a subset of songs, albums, playlists and
// artists (all four when absent), in the order results are shown whatever
// the order given.
func parseSearchTypes(q url.Values) ([]applemusic.SearchType, error) {
	given := parseCSVQuery(q, "types")
	if len(given) == 0 {
		return applemusic.SearchTypes, nil
	}
	want := map[applemusic.SearchType]bool{}
	for _, t := range given {
		st := applemusic.SearchType(t)
		switch st {
		case applemusic.SearchSongs, applemusic.SearchAlbums, applemusic.SearchPlaylists, applemusic.SearchArtists, applemusic.SearchMusicVideos:
			want[st] = true
		default:
			return nil, fmt.Errorf("types: %q is not supported; allowed: songs, albums, playlists, artists, music-videos", t)
		}
	}
	var types []applemusic.SearchType
	for _, t := range applemusic.SearchTypes {
		if want[t] {
			types = append(types, t)
		}
	}
	return types, nil
}

// browseStorefront reads the storefront parameter, defaulting to
// defaultStorefront.
func (s *Server) browseStorefront(q url.Values) (string, error) {
	return s.resolveStorefront(q.Get("storefront"))
}

func (s *Server) resolveStorefront(raw string) (string, error) {
	storefront := strings.ToLower(strings.TrimSpace(raw))
	if storefront == "" {
		storefront = s.defaultStorefront(s.currentConfig())
	}
	if !applemusic.ValidStorefront(storefront) {
		return "", fmt.Errorf("storefront must be a two-letter Apple Music storefront code such as us or jp, got %q", storefront)
	}
	return storefront, nil
}

// defaultStorefront is the storefront a request that names none uses: the
// default account's region, else catalog.default_storefront while no account
// is known.
func (s *Server) defaultStorefront(cfg config.Config) string {
	if region := s.tokens.DefaultRegion(); region != "" {
		return region
	}
	return strings.ToLower(strings.TrimSpace(cfg.Catalog.DefaultStorefront))
}

// parseBrowsePage reads limit (1 to max, def when absent) and offset (0 or more).
func parseBrowsePage(q url.Values, def, max int) (limit, offset int, err error) {
	limit = def
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		if limit, err = strconv.Atoi(raw); err != nil || limit < 1 || limit > max {
			return 0, 0, fmt.Errorf("limit must be an integer between 1 and %d", max)
		}
	}
	if raw := strings.TrimSpace(q.Get("offset")); raw != "" {
		if offset, err = strconv.Atoi(raw); err != nil || offset < 0 {
			return 0, 0, fmt.Errorf("offset must be a non-negative integer")
		}
	}
	return limit, offset, nil
}
