package applemusic

import "github.com/SyngUp/amcore-hiro-go/ampapi"

// ArtworkColors is the color palette Apple attaches to attributes.artwork
// next to url/width/height: a background color plus four text colors, all
// hex strings without a leading "#". Fields are empty when the catalog
// omits the palette.
type ArtworkColors = ampapi.ArtworkColors

// Song holds normalized catalog song metadata.
type Song = ampapi.Song

// Collection represents a catalog album, playlist, or station track listing.
type Collection = ampapi.Collection

// Artist holds catalog artist metadata.
type Artist = ampapi.Artist

type ArtistCredit = ampapi.ArtistCredit

// ArtistAlbums holds a catalog artist and all pages of their albums.
type ArtistAlbums = ampapi.ArtistAlbums

// ArtistView is one of Apple Music's native artist catalog views.
type ArtistView = ampapi.ArtistView

const (
	ArtistViewFullAlbums        ArtistView = ampapi.ArtistViewFullAlbums
	ArtistViewSingles           ArtistView = ampapi.ArtistViewSingles
	ArtistViewLiveAlbums        ArtistView = ampapi.ArtistViewLiveAlbums
	ArtistViewCompilationAlbums ArtistView = ampapi.ArtistViewCompilationAlbums
	ArtistViewAppearsOnAlbums   ArtistView = ampapi.ArtistViewAppearsOnAlbums
)

// ArtistSection is one non-empty native Apple Music shelf on an artist page.
type ArtistSection = ampapi.ArtistSection

// ArtistDiscography holds an artist and its releases grouped by Apple Music's
// five native artist views (full-albums, singles, live-albums,
// compilation-albums and appears-on-albums).
type ArtistDiscography = ampapi.ArtistDiscography

// MotionArtwork carries the HLS loops Apple Music shows in place of the still
// cover on albums and playlists that have them, together with each variant's
// preview-frame palette.
type MotionArtwork = ampapi.MotionArtwork

// AlbumPage is one page of an artist's albums. NextOffset is the offset of the
// next page, or 0 when this page is the last.
type AlbumPage = ampapi.AlbumPage

// StationInfo is the catalog metadata for an Apple Music radio station. Format
// mirrors attributes.playParams.format: "tracks" for a personalized/curated
// station that resolves to a finite next-tracks list, or "stream" for a live
// broadcast stream.
type StationInfo struct {
	ID            string
	Name          string
	ArtworkURL    string
	ArtworkColors ArtworkColors
	Format        string
	IsLive        bool
}

// StationCuratorName is the display curator of a station: the catalog has no
// curator attribute for stations, so jobs and link previews show this label.
const StationCuratorName = "Apple Music Station"

// IsLiveStream reports whether the station is a continuous live broadcast
// stream (e.g. Apple Music 1) rather than a finite track-based station.
func (s StationInfo) IsLiveStream() bool { return s.IsLive || s.Format == "stream" }

// Downloadable reports whether the station can be downloaded (either as a
// track-based next-tracks list or as a bounded live radio stream capture).
func (s StationInfo) Downloadable() bool { return s.Format == "tracks" || s.IsLiveStream() }
