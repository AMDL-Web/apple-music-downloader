package applemusic

import (
	"fmt"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// URLType identifies the Apple Music resource type parsed from a URL.
type URLType = ampapi.URLType

const (
	TypeSong     URLType = ampapi.TypeSong
	TypeAlbum    URLType = ampapi.TypeAlbum
	TypePlaylist URLType = ampapi.TypePlaylist
	TypeArtist   URLType = ampapi.TypeArtist
	TypeVideo    URLType = ampapi.TypeVideo
	TypeStation  URLType = ampapi.TypeStation
)

// ParsedURL holds the storefront, resource type, and identifier extracted from
// an Apple Music web URL.
type ParsedURL = ampapi.ParsedURL

// ArtistIDFromURL returns the numeric Apple Music catalog artist id carried by
// an artist page URL (https://music.apple.com/{sf}/artist/{slug}/{id}), or "".
func ArtistIDFromURL(raw string) string {
	return ampapi.ArtistIDFromURL(raw)
}

// ValidStorefront reports whether s has the shape of a storefront code in an
// Apple Music link: two lowercase letters.
func ValidStorefront(s string) bool {
	return ampapi.ValidStorefront(s)
}

// ParseWithAlbumTrackMode parses an Apple Music web link using an explicit
// albumTrackURLMode ("song" or "album").
func ParseWithAlbumTrackMode(raw, albumTrackURLMode string) (ParsedURL, error) {
	if albumTrackURLMode != "song" && albumTrackURLMode != "album" {
		return ParsedURL{}, fmt.Errorf("invalid album_track_url_mode %q (expected song or album)", albumTrackURLMode)
	}
	return ampapi.ParseURL(raw, albumTrackURLMode)
}
