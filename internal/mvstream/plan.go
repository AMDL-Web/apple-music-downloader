// Package mvstream shares the stateless video playback contract and direct
// CDN segment reader between embedded, remote and browser players.
package mvstream

import (
	"time"

	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/hls/fmp4"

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

func NewTrack(url, codec string, pl hls.EncryptedMediaPlaylist, key []byte) (Track, error) {
	return NewTrackWithIV(url, codec, pl, key, nil)
}

func NewTrackWithIV(url, codec string, pl hls.EncryptedMediaPlaylist, key, iv []byte) (Track, error) {
	t, err := fmp4.NewTrack(url, codec, pl, key, iv)
	if err != nil {
		return Track{}, err
	}
	return fromFMP4Track(t), nil
}

// TrackDuration returns the total segment duration of t.
func TrackDuration(t Track) time.Duration {
	return fmp4.TrackDuration(toFMP4Track(t))
}

// ToFMP4Plan converts an RPC VideoPlan into an amcore-hiro-go/hls/fmp4.Plan.
func ToFMP4Plan(p *Plan) *fmp4.Plan {
	if p == nil {
		return nil
	}
	return &fmp4.Plan{
		Video:     toFMP4Track(p.Video),
		Audio:     toFMP4Track(p.Audio),
		Bandwidth: p.Bandwidth,
	}
}

func fromFMP4Piece(p fmp4.Piece) Piece {
	out := Piece{URL: p.URL, Duration: p.Duration}
	if p.Range != nil {
		out.Range = &ByteRange{Offset: p.Range.Offset, Length: p.Range.Length}
	}
	return out
}

func fromFMP4Track(t fmp4.Track) Track {
	out := Track{
		Codec:    t.Codec,
		Key:      t.Key,
		IV:       t.IV,
		Init:     fromFMP4Piece(t.Init),
		Segments: make([]Piece, len(t.Segments)),
	}
	for i, s := range t.Segments {
		out.Segments[i] = fromFMP4Piece(s)
	}
	return out
}

func toFMP4Piece(p Piece) fmp4.Piece {
	out := fmp4.Piece{URL: p.URL, Duration: p.Duration}
	if p.Range != nil {
		out.Range = &hls.ByteRange{Offset: p.Range.Offset, Length: p.Range.Length, HasOffset: true}
	}
	return out
}

func toFMP4Track(t Track) fmp4.Track {
	out := fmp4.Track{
		Codec:    t.Codec,
		Key:      t.Key,
		IV:       t.IV,
		Init:     toFMP4Piece(t.Init),
		Segments: make([]fmp4.Piece, len(t.Segments)),
	}
	for i, s := range t.Segments {
		out.Segments[i] = toFMP4Piece(s)
	}
	return out
}
