package applemusic

import (
	"maps"
	"slices"
	"time"

	"amdl/internal/limits"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

const (
	defaultCatalogCacheBytes     int64 = 16 << 20
	constrainedCatalogCacheBytes int64 = 8 << 20

	searchCacheTTL        = 60 * time.Second
	suggestionsCacheTTL   = 20 * time.Second
	songCacheTTL          = 2 * time.Minute
	stationCacheTTL       = 30 * time.Second
	albumCacheTTL         = 2 * time.Minute
	artistCacheTTL        = 5 * time.Minute
	motionArtworkCacheTTL = 30 * time.Minute
)

func catalogCacheLimitBytes() int64 {
	if limits.ConstrainedMemory() {
		return constrainedCatalogCacheBytes
	}
	return defaultCatalogCacheBytes
}

type catalogCacheKey struct {
	kind       string
	storefront string
	language   string
	id         string
}

// catalogCache is a process-wide byte-bounded LRU + TTL cache with
// waiter-isolated singleflight coalescing for immutable/short-lived catalog
// reads (songs, albums, artists, stations, motion artwork), backed by ampapi.Cache.
type catalogCache = ampapi.Cache[catalogCacheKey, any]

func newCatalogCache() *catalogCache {
	return ampapi.NewCache[catalogCacheKey, any](catalogCacheLimitBytes())
}

func songCacheBytes(v any) int64 {
	s, ok := v.(Song)
	if !ok {
		return 512
	}
	n := 512 + len(s.ID) + len(s.Name) + len(s.ArtistName) + len(s.AlbumName) + len(s.ComposerName) +
		len(s.ReleaseDate) + len(s.ISRC) + len(s.ContentRating) + len(s.ArtworkURL) + len(s.AlbumArtworkURL) +
		len(s.ArtistArtworkURL) + len(s.EnhancedHLS) + len(s.AlbumID) + len(s.AlbumArtist) +
		len(s.AlbumArtistID) + len(s.AlbumArtistArtworkURL) + len(s.AlbumRelease) + len(s.Copyright) +
		len(s.RecordLabel) + len(s.UPC) + len(s.ArtistID) + len(s.ArtistURL) + len(s.URL)
	for _, a := range s.Artists {
		n += 16 + len(a)
	}
	for _, a := range s.ArtistCredits {
		n += 32 + len(a.ID) + len(a.Name)
	}
	for _, a := range s.AlbumArtists {
		n += 16 + len(a)
	}
	for _, g := range s.GenreNames {
		n += 16 + len(g)
	}
	for _, t := range s.AudioTraits {
		n += 16 + len(t)
	}
	return int64(n)
}

func collectionCacheBytes(v any) int64 {
	col, ok := v.(Collection)
	if !ok {
		return 1024
	}
	n := int64(512 + len(col.ID) + len(col.Name) + len(col.Artist) + len(col.ArtworkURL) +
		len(col.ArtistID) + len(col.ArtistArtworkURL) + len(col.ArtistURL) + len(col.ReleaseDate) +
		len(col.ContentRating) + len(col.URL) + len(col.ReleaseKind))
	for _, a := range col.Artists {
		n += int64(16 + len(a))
	}
	for _, a := range col.ArtistCredits {
		n += int64(32 + len(a.ID) + len(a.Name))
	}
	for _, g := range col.GenreNames {
		n += int64(16 + len(g))
	}
	for _, t := range col.AudioTraits {
		n += int64(16 + len(t))
	}
	for _, tr := range col.Tracks {
		n += songCacheBytes(tr)
	}
	return n
}

func artistCacheBytes(v any) int64 {
	a, ok := v.(Artist)
	if !ok {
		return 256
	}
	n := 256 + len(a.ID) + len(a.Name) + len(a.URL) + len(a.ArtworkURL)
	for _, g := range a.GenreNames {
		n += 16 + len(g)
	}
	return int64(n)
}

func stationCacheBytes(v any) int64 {
	s := v.(StationInfo)
	return int64(256 + len(s.ID) + len(s.Name) + len(s.Format) + len(s.ArtworkURL))
}

func motionCacheBytes(v any) int64 {
	m, ok := v.(MotionArtwork)
	if !ok {
		return 256
	}
	return int64(256 + len(m.Square) + len(m.Tall))
}

func suggestionsCacheBytes(v any) int64 {
	n := 128
	for _, term := range v.([]string) {
		n += 16 + len(term)
	}
	return int64(n)
}

func searchResultsCacheBytes(v any) int64 {
	r, ok := v.(SearchResults)
	if !ok {
		return 1024
	}
	n := int64(256)
	for _, s := range r.Songs {
		n += songCacheBytes(s)
	}
	for _, mv := range r.MusicVideos {
		n += songCacheBytes(mv)
	}
	for id, snippet := range r.LyricSnippets {
		n += int64(32 + len(id) + len(snippet))
	}
	for _, a := range r.Albums {
		n += collectionCacheBytes(a)
	}
	for _, p := range r.Playlists {
		n += collectionCacheBytes(p)
	}
	for _, a := range r.Artists {
		n += artistCacheBytes(a)
	}
	n += int64(len(r.NextOffset) * 32)
	for _, m := range r.InLibrary {
		n += int64(32 + len(m)*32)
	}
	return n
}

func songSliceCacheBytes(v any) int64 {
	songs, ok := v.([]Song)
	if !ok {
		return 256
	}
	n := int64(128)
	for _, s := range songs {
		n += songCacheBytes(s)
	}
	return n
}

func cloneStrings(in []string) []string {
	if len(in) == 0 {
		return in
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}

func cloneSong(s Song) Song {
	s.Artists = cloneStrings(s.Artists)
	s.ArtistCredits = slices.Clone(s.ArtistCredits)
	s.GenreNames = cloneStrings(s.GenreNames)
	s.AlbumArtists = cloneStrings(s.AlbumArtists)
	s.AudioTraits = cloneStrings(s.AudioTraits)
	return s
}

func cloneCollection(c Collection) Collection {
	c.Artists = cloneStrings(c.Artists)
	c.ArtistCredits = slices.Clone(c.ArtistCredits)
	c.GenreNames = cloneStrings(c.GenreNames)
	c.AudioTraits = cloneStrings(c.AudioTraits)
	if len(c.Tracks) > 0 {
		tracks := make([]Song, len(c.Tracks))
		for i, tr := range c.Tracks {
			tracks[i] = cloneSong(tr)
		}
		c.Tracks = tracks
	}
	return c
}

func cloneArtist(a Artist) Artist {
	a.GenreNames = cloneStrings(a.GenreNames)
	return a
}

func cloneSearchResults(r SearchResults) SearchResults {
	if len(r.Songs) > 0 {
		songs := make([]Song, len(r.Songs))
		for i, s := range r.Songs {
			songs[i] = cloneSong(s)
		}
		r.Songs = songs
	}
	if len(r.Albums) > 0 {
		albums := make([]Collection, len(r.Albums))
		for i, a := range r.Albums {
			albums[i] = cloneCollection(a)
		}
		r.Albums = albums
	}
	if len(r.Playlists) > 0 {
		playlists := make([]Collection, len(r.Playlists))
		for i, p := range r.Playlists {
			playlists[i] = cloneCollection(p)
		}
		r.Playlists = playlists
	}
	if len(r.Artists) > 0 {
		artists := make([]Artist, len(r.Artists))
		for i, a := range r.Artists {
			artists[i] = cloneArtist(a)
		}
		r.Artists = artists
	}
	if len(r.MusicVideos) > 0 {
		mvs := make([]Song, len(r.MusicVideos))
		for i, mv := range r.MusicVideos {
			mvs[i] = cloneSong(mv)
		}
		r.MusicVideos = mvs
	}
	r.LyricSnippets = maps.Clone(r.LyricSnippets)
	if r.NextOffset != nil {
		next := make(map[SearchType]int, len(r.NextOffset))
		for k, v := range r.NextOffset {
			next[k] = v
		}
		r.NextOffset = next
	}
	if r.InLibrary != nil {
		inLib := make(map[SearchType]map[string]bool, len(r.InLibrary))
		for group, ids := range r.InLibrary {
			if ids == nil {
				continue
			}
			cp := make(map[string]bool, len(ids))
			for id, in := range ids {
				cp[id] = in
			}
			inLib[group] = cp
		}
		r.InLibrary = inLib
	}
	return r
}

func cloneSongSlice(in []Song) []Song {
	if len(in) == 0 {
		return nil
	}
	out := make([]Song, len(in))
	for i, s := range in {
		out[i] = cloneSong(s)
	}
	return out
}
