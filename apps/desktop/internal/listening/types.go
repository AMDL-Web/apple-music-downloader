package listening

import (
	"strings"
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

// AtmosHint records whether Apple Music catalog metadata positively indicated
// Dolby Atmos availability for a track. Zero means unknown (the source did not
// supply track-level audioTraits).
type AtmosHint uint8

const (
	AtmosUnknown AtmosHint = iota
	AtmosAbsent
	AtmosAvailable
)

// AtmosHintFromTraits derives a tri-state AtmosHint from track-level Apple
// Music catalog audioTraits. An empty slice yields AtmosUnknown so unexpanded
// catalog entries never suppress stream probing.
func AtmosHintFromTraits(traits []string) AtmosHint {
	if len(traits) == 0 {
		return AtmosUnknown
	}
	for _, raw := range traits {
		if strings.EqualFold(strings.TrimSpace(raw), "atmos") {
			return AtmosAvailable
		}
	}
	return AtmosAbsent
}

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
	Atmos                           AtmosHint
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
