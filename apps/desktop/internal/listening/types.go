package listening

import (
	"time"

	"github.com/SyngUp/amcore-hiro-go/lyrics"

	"amdl/apps/desktop/internal/playeripc"
	"amdl/internal/client"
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
	Duration                        time.Duration
	Origin                          Origin
	IsVideo                         bool
	PreviewURL                      string
}

// Line retains the SDK's timing provenance (Sung) and syllables.
type Line = lyrics.ResolvedLine

type (
	Origin  = playeripc.Origin
	Start   = playeripc.Start
	Status  = playeripc.Status
	Command = playeripc.Command
)

// RemoteContainer converts a playback origin into the wire container sent to
// POST /api/v1/player/activity, returning nil for containerless plays.
func RemoteContainer(o Origin) *client.PlayerActivityContainer {
	switch o.Kind {
	case OriginAlbum, OriginStation:
		if o.ID == "" {
			return nil
		}
		return &client.PlayerActivityContainer{Kind: o.Kind, ID: o.ID}
	case OriginPlaylist:
		if o.ID == "" && o.CatalogID == "" {
			return nil
		}
		return &client.PlayerActivityContainer{Kind: o.Kind, ID: o.ID, CatalogID: o.CatalogID, Version: o.Version}
	case OriginArtist:
		return &client.PlayerActivityContainer{Kind: o.Kind, ID: o.ID}
	default:
		return nil
	}
}
