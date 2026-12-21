package domain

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
