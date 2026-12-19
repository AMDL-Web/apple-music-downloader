package playerstate

import (
	"github.com/SyngUp/amcore-hiro-go/playback"
)

func (s Stream) Rendition() (string, playback.QualityPolicy) {
	s = s.Normalized()
	return playback.Ask(s.Level, s.Atmos), playback.QualityPolicy{Mode: playback.QualityMode(s.Policy)}
}
