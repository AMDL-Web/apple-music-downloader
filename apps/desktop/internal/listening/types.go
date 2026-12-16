package listening

import (
	"time"

	"github.com/SyngUp/amcore-hiro-go/lyrics"

	"amdl/apps/desktop/internal/playeripc"
)

const DefaultVolume = 0.65

type Track struct {
	Entry                           string // local row identity, never sent to the player
	ID, Title, Artist, Album, Cover string
	Background, Motion              string
	ArtistID, AlbumID, Storefront   string
	Duration                        time.Duration
}

// Line retains the SDK's timing provenance (Sung) and syllables.
type Line = lyrics.ResolvedLine

type (
	Start   = playeripc.Start
	Status  = playeripc.Status
	Command = playeripc.Command
)
