package domain

// The values of DownloadRequest.Include: which of an artist link's releases
// the request adds.
const (
	// ArtistIncludeAll adds every album the artist read returns.
	ArtistIncludeAll = "all"
	// ArtistIncludeAlbums adds the full-length albums, leaving singles and
	// EPs out.
	ArtistIncludeAlbums = "albums"
	// ArtistIncludeSingles adds only singles and EPs.
	ArtistIncludeSingles = "singles"
)

// ValidArtistInclude reports whether include picks an artist's releases: one
// of the ArtistInclude values, or "" for the default.
func ValidArtistInclude(include string) bool {
	switch include {
	case "", ArtistIncludeAll, ArtistIncludeAlbums, ArtistIncludeSingles:
		return true
	}
	return false
}
