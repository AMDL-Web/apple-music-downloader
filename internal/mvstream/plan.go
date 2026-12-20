// Package mvstream shares the stateless video playback contract and direct
// CDN segment reader between embedded, remote and browser players.
package mvstream

import (
	"errors"
	"math"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/hls"

	"amdl/internal/playerrpc"
)

type Request = playerrpc.VideoResolveRequest
type ClassicKey = playerrpc.VideoClassicKey
type StreamOption = playerrpc.VideoStreamOption
type AudioOption = playerrpc.VideoAudioOption
type SubtitleOption = playerrpc.VideoSubtitleOption
type Result = playerrpc.VideoResolveResult
type Plan = playerrpc.VideoPlan
type Track = playerrpc.VideoTrack
type Piece = playerrpc.VideoPiece
type ByteRange = playerrpc.ByteRange

func piece(playlist, uri string, br *hls.ByteRange, duration float64) Piece {
	p := Piece{URL: ResourceURL(playlist, uri), Duration: duration}
	if br != nil {
		p.Range = &ByteRange{Offset: br.Offset, Length: br.Length}
	}
	return p
}

func NewTrack(url, codec string, pl hls.EncryptedMediaPlaylist, key []byte) (Track, error) {
	return NewTrackWithIV(url, codec, pl, key, nil)
}

func NewTrackWithIV(url, codec string, pl hls.EncryptedMediaPlaylist, key, iv []byte) (Track, error) {
	t := Track{Codec: codec, Key: key, IV: iv, Init: piece(url, pl.InitURI, pl.InitRange, 0)}
	for _, s := range pl.Segments {
		if s.Discontinuity || (s.MapURI != "" && s.MapURI != pl.InitURI) ||
			(s.MapRange != nil && (pl.InitRange == nil || *s.MapRange != *pl.InitRange)) {
			return Track{}, errors.New("mv: discontinuous rendition")
		}
		t.Segments = append(t.Segments, piece(url, s.URI, s.ByteRange, s.Duration))
	}
	return t, validateTrack(t)
}

func validateTrack(t Track) error {
	if t.Codec == "" || strings.ContainsAny(t.Codec, "\"\r\n,") || t.Init.URL == "" || len(t.Segments) == 0 {
		return errors.New("mv: missing codec, initialization or media segments")
	}
	for _, s := range t.Segments {
		if s.URL == "" || s.Duration <= 0 || math.IsNaN(s.Duration) || math.IsInf(s.Duration, 0) {
			return errors.New("mv: invalid media segment")
		}
	}
	return nil
}

// TrackDuration returns the total segment duration of t.
func TrackDuration(t Track) time.Duration {
	var d float64
	for _, s := range t.Segments {
		d += s.Duration
	}
	return time.Duration(math.Round(d * float64(time.Second)))
}
