//go:build !js

package playeripc

import (
	"net/url"

	"github.com/SyngUp/amcore-hiro-go/playback"
)

func (s Stream) Rendition() (string, playback.QualityPolicy) {
	s = s.Normalized()
	return playback.Ask(s.Level, s.Atmos), playback.QualityPolicy{Mode: playback.QualityMode(s.Policy)}
}

// StreamQuery carries the same request the SDK used to look up cached
// audio. A quality change may leave the old rendition streaming concurrently.
func StreamQuery(req playback.Request) url.Values {
	level, atmos := playback.SplitAsk(req.Quality)
	return url.Values{"level": {level}, "atmos": {atmos}, "policy": {string(req.Policy.Mode)}}
}

func ReadStream(q url.Values) Stream {
	return Stream{Level: q.Get("level"), Atmos: q.Get("atmos"), Policy: q.Get("policy")}.Normalized()
}
