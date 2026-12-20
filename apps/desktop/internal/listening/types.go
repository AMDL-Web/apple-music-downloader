package listening

import (
	"time"

	"github.com/SyngUp/amcore-hiro-go/lyrics"

	"amdl/apps/desktop/internal/playerstate"
)

const DefaultVolume = 0.65

// Origin kinds aligned with Apple Music / Ringo play-activity containers.
const (
	OriginAlbum    = "album"
	OriginPlaylist = "playlist"
	OriginStation  = "station"
	OriginArtist   = "artist"
)

type Track struct {
	Entry                           string // local row identity, never sent to the player
	ID, Title, Artist, Album, Cover string
	Background, Motion              string
	ArtistID, AlbumID, Storefront   string
	Account                         string
	Duration                        time.Duration
	Origin                          Origin
	IsVideo                         bool
	PreviewURL                      string
	// StreamOverride is a user-selected rendition for this queue occurrence.
	// The zero value deliberately means "use the global playback default".
	StreamOverride playerstate.StreamSwitch
}

// Line retains the SDK's timing provenance (Sung) and syllables.
type Line = lyrics.ResolvedLine

type (
	Origin  = playerstate.Origin
	Start   = playerstate.Start
	Status  = playerstate.Status
	Command = playerstate.Command
)
