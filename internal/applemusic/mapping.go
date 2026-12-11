package applemusic

import (
	"strings"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// EnrichWithAlbum fills song's album-level fields from album, the full album
// resource it belongs to: album artwork and palette, album artist (name, id
// and artwork), track and disc totals, and the artist page when the song's own
// artist relationship carried none.
func EnrichWithAlbum(song Song, album Collection) Song {
	return ampapi.EnrichWithAlbum(song, album)
}

// PrimaryGenre picks the display genre from Apple's genreNames list: the
// first entry that is not the generic "Music" umbrella genre.
func PrimaryGenre(names []string) string {
	return ampapi.PrimaryGenre(names)
}

// DiscTrackCount reports the track total of the disc holding discNumber, for
// callers with an album track list but no per-track total.
func DiscTrackCount(tracks []Song, discNumber int) int {
	return ampapi.DiscTrackCount(tracks, discNumber)
}

func firstNonEmpty(vals ...string) string {
	for _, val := range vals {
		if strings.TrimSpace(val) != "" {
			return val
		}
	}
	return ""
}
