package domain

import "strings"

// The values of DownloadRequest.Include: which of an artist link's releases
// the request adds, matching Apple Music's native artist shelves.
const (
	// ArtistIncludeAll adds the artist's four primary shelves (albums,
	// singles, live and compilations), deduplicated and excluding appears_on.
	ArtistIncludeAll = "all"
	// ArtistIncludeAlbums adds only full-length albums (Apple full-albums).
	ArtistIncludeAlbums = "albums"
	// ArtistIncludeSingles adds only singles and EPs (Apple singles).
	ArtistIncludeSingles = "singles"
	// ArtistIncludeLive adds only live albums (Apple live-albums).
	ArtistIncludeLive = "live"
	// ArtistIncludeCompilations adds only compilations (Apple compilation-albums).
	ArtistIncludeCompilations = "compilations"
	// ArtistIncludeAppearsOn adds releases the artist appears on (Apple appears-on-albums).
	ArtistIncludeAppearsOn = "appears_on"
	// ArtistIncludeMusicVideos selects the artist's catalog music videos.
	ArtistIncludeMusicVideos = "music_videos"
	// ArtistIncludeRaw reads Apple's unfiltered /artists/{id}/albums relationship
	// directly (includes other-versions and appears_on). API/CLI/MCP only.
	ArtistIncludeRaw = "raw"
)

// ArtistSectionIncludes lists the five native Apple Music artist shelves in
// canonical display order.
var ArtistSectionIncludes = []string{
	ArtistIncludeAlbums,
	ArtistIncludeSingles,
	ArtistIncludeLive,
	ArtistIncludeCompilations,
	ArtistIncludeAppearsOn,
}

// ArtistPrimaryIncludes lists the four shelves that make up ArtistIncludeAll.
var ArtistPrimaryIncludes = []string{
	ArtistIncludeAlbums,
	ArtistIncludeSingles,
	ArtistIncludeLive,
	ArtistIncludeCompilations,
}

// ArtistSectionLabel returns the human-readable shelf label for an include key.
func ArtistSectionLabel(include string) string {
	switch include {
	case ArtistIncludeAll, "":
		return "All"
	case ArtistIncludeAlbums:
		return "Albums"
	case ArtistIncludeSingles:
		return "Singles & EPs"
	case ArtistIncludeLive:
		return "Live"
	case ArtistIncludeCompilations:
		return "Compilations"
	case ArtistIncludeAppearsOn:
		return "Appears On"
	case ArtistIncludeMusicVideos:
		return "Music Videos"
	default:
		return include
	}
}

// ParseArtistInclude normalizes include into a canonical artist shelf selector
// (mapping "" to ArtistIncludeAll) and reports false for unsupported values.
func ParseArtistInclude(include string) (string, bool) {
	if include == "" {
		return ArtistIncludeAll, true
	}
	switch include {
	case ArtistIncludeAll, ArtistIncludeAlbums, ArtistIncludeSingles,
		ArtistIncludeLive, ArtistIncludeCompilations, ArtistIncludeAppearsOn,
		ArtistIncludeMusicVideos, ArtistIncludeRaw:
		return include, true
	}
	return "", false
}

// ValidArtistInclude reports whether include picks an artist's releases: one
// of the ArtistInclude values, or "" for the default.
func ValidArtistInclude(include string) bool {
	_, ok := ParseArtistInclude(include)
	return ok
}

// The values of catalog.content_rating_preference and per-request
// content_rating filters.
const (
	ContentRatingBoth     = "both"
	ContentRatingExplicit = "explicit"
	ContentRatingClean    = "clean"
)

// ParseContentRatingPreference normalizes pref into a canonical content rating
// preference (mapping "" to ContentRatingBoth) and reports false for
// unsupported values.
func ParseContentRatingPreference(pref string) (string, bool) {
	p := strings.ToLower(strings.TrimSpace(pref))
	if p == "" {
		return ContentRatingBoth, true
	}
	switch p {
	case ContentRatingBoth, ContentRatingExplicit, ContentRatingClean:
		return p, true
	}
	return "", false
}

// ValidContentRatingPreference reports whether pref is a supported content
// rating preference or "" for the default.
func ValidContentRatingPreference(pref string) bool {
	_, ok := ParseContentRatingPreference(pref)
	return ok
}

type contentRatingGroupKey struct {
	title  string
	artist string
}

func normalizeContentRatingPart(s string) string {
	return strings.ToLower(strings.Join(strings.Fields(s), " "))
}

// FilterByContentRating filters items according to pref ("both", "explicit", or
// "clean"). Items are grouped by normalized title and artist; when a group
// contains both "explicit" and "clean" editions, only the preferred edition is
// kept (unrated items in the group are also kept). Single-edition releases and
// unrated releases are always kept, and item order is preserved.
func FilterByContentRating[T any](items []T, pref string, meta func(T) (title, artist, rating string)) []T {
	normPref, ok := ParseContentRatingPreference(pref)
	if !ok || normPref == ContentRatingBoth || len(items) <= 1 {
		return items
	}
	type flags struct {
		hasExplicit bool
		hasClean    bool
	}
	groups := make(map[contentRatingGroupKey]flags, len(items))
	keys := make([]contentRatingGroupKey, len(items))
	ratings := make([]string, len(items))
	for i, item := range items {
		title, artist, rating := meta(item)
		key := contentRatingGroupKey{
			title:  normalizeContentRatingPart(title),
			artist: normalizeContentRatingPart(artist),
		}
		r := strings.ToLower(strings.TrimSpace(rating))
		keys[i] = key
		ratings[i] = r
		if key.title == "" {
			continue
		}
		f := groups[key]
		switch r {
		case ContentRatingExplicit:
			f.hasExplicit = true
		case ContentRatingClean:
			f.hasClean = true
		}
		groups[key] = f
	}
	out := make([]T, 0, len(items))
	for i, item := range items {
		key := keys[i]
		if key.title != "" {
			f := groups[key]
			if f.hasExplicit && f.hasClean {
				if normPref == ContentRatingExplicit && ratings[i] == ContentRatingClean {
					continue
				}
				if normPref == ContentRatingClean && ratings[i] == ContentRatingExplicit {
					continue
				}
			}
		}
		out = append(out, item)
	}
	return out
}
