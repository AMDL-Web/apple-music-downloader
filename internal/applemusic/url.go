package applemusic

import (
	"errors"
	"fmt"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// AlbumTrackURLMode controls how an album-track link (/album/...?i=<songID>) is
// interpreted at parse time.
type AlbumTrackURLMode string

const (
	AlbumTrackModeSong  AlbumTrackURLMode = "song"
	AlbumTrackModeAlbum AlbumTrackURLMode = "album"
)

// ErrInvalidAlbumTrackURLMode reports a misconfigured album_track_url_mode
// (a server config error, not a malformed user URL). Callers should match it
// with errors.Is instead of inspecting error text.
var ErrInvalidAlbumTrackURLMode = errors.New("invalid album_track_url_mode")

// ParseAlbumTrackURLMode validates raw into a typed AlbumTrackURLMode.
func ParseAlbumTrackURLMode(raw string) (AlbumTrackURLMode, error) {
	switch AlbumTrackURLMode(raw) {
	case AlbumTrackModeSong:
		return AlbumTrackModeSong, nil
	case AlbumTrackModeAlbum:
		return AlbumTrackModeAlbum, nil
	default:
		return "", fmt.Errorf("%w %q (expected song or album)", ErrInvalidAlbumTrackURLMode, raw)
	}
}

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

// IsCatalogID reports whether id is a numeric Apple Music catalog identifier.
func IsCatalogID(id string) bool {
	return ampapi.IsCatalogID(id)
}

// IsLibrarySongID reports whether id is a personal Apple Music library song
// identifier ("i.<...>").
func IsLibrarySongID(id string) bool {
	return ampapi.IsLibrarySongID(id)
}

// IsLibraryAlbumID reports whether id is a personal Apple Music library album
// identifier ("l.<...>").
func IsLibraryAlbumID(id string) bool {
	return ampapi.IsLibraryAlbumID(id)
}

// IsLibraryPlaylistID reports whether id is a personal Apple Music library
// playlist identifier ("p.<...>").
func IsLibraryPlaylistID(id string) bool {
	return ampapi.IsLibraryPlaylistID(id)
}

// IsPlayableSongID reports whether id is a catalog song ID or a library song ID.
func IsPlayableSongID(id string) bool {
	return ampapi.IsCatalogID(id) || ampapi.IsLibrarySongID(id)
}

// ParseURL parses an Apple Music web link using a typed AlbumTrackURLMode.
func ParseURL(raw string, mode AlbumTrackURLMode) (ParsedURL, error) {
	validMode, err := ParseAlbumTrackURLMode(string(mode))
	if err != nil {
		return ParsedURL{}, err
	}
	return ampapi.ParseURL(raw, string(validMode))
}

// ParseWithAlbumTrackMode parses an Apple Music web link using an explicit
// albumTrackURLMode ("song" or "album").
func ParseWithAlbumTrackMode(raw, albumTrackURLMode string) (ParsedURL, error) {
	return ParseURL(raw, AlbumTrackURLMode(albumTrackURLMode))
}
