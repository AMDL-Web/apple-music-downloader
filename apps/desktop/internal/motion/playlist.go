// Package motion plays Apple Music's animated covers: it reads the HLS
// master playlist a job carries via amcore-go/hls, fetches one rendition sized
// for the view into the cache once, and opens the local file with MyGo's
// system video player (ui/video), looping muted from disk.
package motion

import (
	"net/url"

	amhls "github.com/SyngUp/amcore-hiro-go/hls"
)

// Variant is one video rendition of a master playlist.
type Variant struct {
	URL           string
	Width, Height int
	Codecs        string
	// Bandwidth is the average bit rate, or the peak one when the playlist
	// gives no average.
	Bandwidth int
	// FrameRate is 0 when the playlist does not say.
	FrameRate float64
}

// ParseMaster reads the video renditions of a master playlist, resolving
// their URIs against base. I-frame (trick play) renditions are left out.
func ParseMaster(text string, base *url.URL) []Variant {
	baseURL := ""
	if base != nil {
		baseURL = base.String()
	}
	parsed, _ := amhls.ParseVideoMaster(text, baseURL)
	if len(parsed) == 0 {
		return nil
	}
	out := make([]Variant, len(parsed))
	for i, v := range parsed {
		out[i] = Variant{
			URL:       v.URI,
			Width:     v.Width,
			Height:    v.Height,
			Codecs:    v.Codecs,
			Bandwidth: v.Bandwidth,
			FrameRate: v.FrameRate,
		}
	}
	return out
}

// Pick chooses the rendition to show at least px pixels on its shorter
// side: among H.264 renditions when there are any (every desktop media
// framework decodes them out of the box), the smallest that is big enough,
// the best encoded of those; the largest when none is big enough.
func Pick(vs []Variant, px int) (Variant, bool) {
	if len(vs) == 0 {
		return Variant{}, false
	}
	in := make([]amhls.VideoVariant, len(vs))
	for i, v := range vs {
		in[i] = amhls.VideoVariant{
			URI:       v.URL,
			Width:     v.Width,
			Height:    v.Height,
			Codecs:    v.Codecs,
			Bandwidth: v.Bandwidth,
			FrameRate: v.FrameRate,
		}
	}
	best, ok := amhls.PickVideoByShortSide(in, px)
	if !ok {
		return Variant{}, false
	}
	return Variant{
		URL:       best.URI,
		Width:     best.Width,
		Height:    best.Height,
		Codecs:    best.Codecs,
		Bandwidth: best.Bandwidth,
		FrameRate: best.FrameRate,
	}, true
}

// piece is a byte range of a media file: n < 0 is the whole file.
type piece struct {
	url    string
	off, n int64
}

// parseMedia reads the initialization section and the segments of a media
// playlist, in order, merging ranges that continue one another in the
// same file via amcore-go/hls.
func parseMedia(text string, base *url.URL) ([]piece, error) {
	baseURL := ""
	if base != nil {
		baseURL = base.String()
	}
	media, err := amhls.ParseVideoMedia(text, baseURL)
	if err != nil {
		return nil, err
	}
	out := make([]piece, len(media.Pieces))
	for i, p := range media.Pieces {
		out[i] = piece{url: p.URI, off: p.Offset, n: p.Length}
	}
	return out, nil
}

func parseAttrs(s string) map[string]string {
	return amhls.ParseAttrs(s)
}
