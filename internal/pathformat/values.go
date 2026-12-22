package pathformat

import (
	"strconv"
	"strings"

	"amdl/internal/config"
)

// Values is a fully resolved path projection. Both preview and download use
// this lookup so token semantics and number formatting stay identical.
type Values struct {
	ID, Name, ArtistName, ArtistID                             string
	AlbumName, AlbumID, AlbumArtist                            string
	AlbumArtists                                               []string
	ReleaseDate, UPC, Copyright, RecordLabel                   string
	SongNumber, DiscNumber, DiscCount, TrackNumber, TrackCount int
	PlaylistName, PlaylistID, Quality, Codec                   string
	AppleDigitalMaster                                         bool
	ContentRating                                              string
}

// FormatTag formats Apple Music's Apple Digital Master and content rating
// markers for the {Tag} path variable ("[M]", "[E]", "[C]", space-joined).
func FormatTag(appleDigitalMaster bool, contentRating string) string {
	var parts []string
	if appleDigitalMaster {
		parts = append(parts, "[M]")
	}
	switch strings.ToLower(strings.TrimSpace(contentRating)) {
	case "explicit":
		parts = append(parts, "[E]")
	case "clean":
		parts = append(parts, "[C]")
	}
	return strings.Join(parts, " ")
}

func (v *Values) Lookup(key string) (string, bool) {
	switch key {
	case "SongId":
		return v.ID, true
	case "SongNumber":
		return strconv.Itoa(max(1, v.SongNumber)), true
	case "SongName":
		return v.Name, true
	case "ArtistName":
		return v.ArtistName, true
	case "ArtistId":
		return v.ArtistID, true
	case "AlbumName":
		return v.AlbumName, true
	case "AlbumId":
		return v.AlbumID, true
	case "AlbumArtist":
		return v.AlbumArtist, true
	case "PrimaryAlbumArtist":
		if len(v.AlbumArtists) > 0 && v.AlbumArtists[0] != "" {
			return v.AlbumArtists[0], true
		}
		return v.AlbumArtist, true
	case "ReleaseDate":
		return v.ReleaseDate, true
	case "ReleaseYear":
		release := v.ReleaseDate
		if len(release) >= 4 {
			return release[:4], true
		}
		return "", true
	case "UPC":
		return v.UPC, true
	case "Copyright":
		return v.Copyright, true
	case "RecordLabel":
		return v.RecordLabel, true
	case "DiscNumber":
		return strconv.Itoa(max(1, v.DiscNumber)), true
	case "DiscCount":
		return strconv.Itoa(max(1, v.DiscCount)), true
	case "TrackNumber":
		return strconv.Itoa(max(1, v.TrackNumber)), true
	case "TrackCount":
		return strconv.Itoa(max(1, v.TrackCount)), true
	case "PlaylistName":
		return v.PlaylistName, true
	case "PlaylistId":
		return v.PlaylistID, true
	case "StationName":
		return v.PlaylistName, true
	case "StationId":
		return v.PlaylistID, true
	case "Quality":
		return v.Quality, true
	case "Codec":
		return strings.ToUpper(v.Codec), true
	case "Tag":
		return FormatTag(v.AppleDigitalMaster, v.ContentRating), true
	default:
		return "", false
	}
}

// ValidateLibrary applies the downloader's rules for a standalone library path.
func ValidateLibrary(pattern string) error {
	return config.ValidateLibraryPathFormat(pattern)
}
