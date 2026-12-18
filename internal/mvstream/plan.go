// Package mvstream shares the stateless video playback contract and direct
// CDN segment reader between embedded, remote and browser players.
package mvstream

import (
	"errors"
	"math"
	"strings"
	"time"

	"github.com/SyngUp/amcore-hiro-go/hls"
)

type Request struct {
	Catalog *Catalog `json:"-"`
	// Embedded menus only: return tiers, never prepare media or track keys.
	DiscoverOnly bool   `json:"-"`
	VideoID      string `json:"video_id"`
	Storefront   string `json:"storefront,omitempty"`
	Quality      string `json:"quality,omitempty"`
	Preview      bool   `json:"preview,omitempty"`
	// Only clients with a split-track reader opt in. Old clients expect
	// media_url to be a single MP4, not a pair of HLS renditions.
	Enhanced bool `json:"enhanced,omitempty"`
	AVCOnly  bool `json:"avc_only,omitempty"`
	AACOnly  bool `json:"aac_only,omitempty"`
}

type ClassicKey struct {
	Track string `json:"track"`
	Key   string `json:"key"`
	IV    string `json:"iv"`
}

type Result struct {
	Protocol   string       `json:"protocol"`
	Flavor     string       `json:"flavor,omitempty"`
	Quality    string       `json:"quality,omitempty"`
	Codec      string       `json:"codec,omitempty"`
	DurationMS int64        `json:"duration_ms,omitempty"`
	MediaURL   string       `json:"media_url,omitempty"`
	FileSize   int64        `json:"file_size,omitempty"`
	Keys       []ClassicKey `json:"keys,omitempty"`
	PreviewURL string       `json:"preview_url,omitempty"`
	Available  []string     `json:"available,omitempty"`
	HLS        *Plan        `json:"hls,omitempty"`
	// During server-side selection, cap fallback Classic tiers by the
	// same policy as HLS. Clients only need the resulting available list.
	QualityLimit string `json:"-"`
}

type Plan struct {
	Video     Track `json:"video"`
	Audio     Track `json:"audio"`
	Bandwidth int   `json:"bandwidth"`
}

// Track is a snapshot of one selected rendition. Keep license requests,
// device data and the original multi-DRM declarations out of the response.
type Track struct {
	Codec    string  `json:"codec"`
	Key      []byte  `json:"key,omitempty"`
	Init     Piece   `json:"init"`
	Segments []Piece `json:"segments"`
}

type Piece struct {
	URL      string     `json:"url"`
	Range    *ByteRange `json:"range,omitempty"`
	Duration float64    `json:"duration,omitempty"`
}

type ByteRange struct {
	Offset int64 `json:"offset"`
	Length int64 `json:"length"`
}

func piece(playlist, uri string, br *hls.ByteRange, duration float64) Piece {
	p := Piece{URL: ResourceURL(playlist, uri), Duration: duration}
	if br != nil {
		p.Range = &ByteRange{Offset: br.Offset, Length: br.Length}
	}
	return p
}

func NewTrack(url, codec string, pl hls.EncryptedMediaPlaylist, key []byte) (Track, error) {
	t := Track{Codec: codec, Key: key, Init: piece(url, pl.InitURI, pl.InitRange, 0)}
	for _, s := range pl.Segments {
		if s.Discontinuity || (s.MapURI != "" && s.MapURI != pl.InitURI) ||
			(s.MapRange != nil && (pl.InitRange == nil || *s.MapRange != *pl.InitRange)) {
			return Track{}, errors.New("mv: discontinuous rendition")
		}
		t.Segments = append(t.Segments, piece(url, s.URI, s.ByteRange, s.Duration))
	}
	return t, t.validate()
}

func (t Track) validate() error {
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

func (t Track) Duration() time.Duration {
	var d float64
	for _, s := range t.Segments {
		d += s.Duration
	}
	return time.Duration(math.Round(d * float64(time.Second)))
}
