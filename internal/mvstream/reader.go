package mvstream

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/SyngUp/amcore-hiro-go/classic"
	"github.com/SyngUp/amcore-hiro-go/hls/fmp4"
)

// Startup caches unmodified CDN initialization segments (or small Classic
// prefixes) across decoder opens via amcore-hiro-go/hls/fmp4.InitCache.
type Startup = fmp4.InitCache

// TrackReader reads and decrypts fMP4 media fragments for one HLS track.
type TrackReader = fmp4.TrackReader

// Reader adapts amcore-hiro-go/hls/fmp4.Reader to the dual-track MSE / loopback
// segment interface shared with Classic playback.
type Reader struct {
	*fmp4.Reader
	videoSegDurs []time.Duration
}

func Open(ctx context.Context, hc *http.Client, p *Plan) (*Reader, error) {
	return OpenWithStartup(ctx, hc, p, nil)
}

func OpenWithStartup(ctx context.Context, hc *http.Client, p *Plan, cache *Startup) (*Reader, error) {
	if p == nil {
		return nil, errors.New("mv: missing HLS plan")
	}
	fp := &fmp4.Plan{
		Video:     toFMP4Track(p.Video),
		Audio:     toFMP4Track(p.Audio),
		Bandwidth: p.Bandwidth,
	}
	r, err := fmp4.OpenWithOptions(ctx, fp, fmp4.OpenOptions{
		HTTPClient: hc,
		InitCache:  cache,
	})
	if err != nil {
		return nil, err
	}
	durs := make([]time.Duration, len(p.Video.Segments))
	for i, seg := range p.Video.Segments {
		if seg.Duration > 0 {
			durs[i] = time.Duration(seg.Duration * float64(time.Second))
		}
	}
	return &Reader{Reader: r, videoSegDurs: durs}, nil
}

// VideoSegmentDuration returns the nominal HLS EXTINF duration of video segment vi.
func (r *Reader) VideoSegmentDuration(vi int) time.Duration {
	if r == nil || vi < 0 || vi >= len(r.videoSegDurs) {
		return 0
	}
	return r.videoSegDurs[vi]
}

// SegmentInfo adapts fmp4.SegmentInfo to classic.FMP4SegmentInfo for the shared
// MSE segment reader interface.
func (r *Reader) SegmentInfo(i int) (classic.FMP4SegmentInfo, bool) {
	if r == nil || r.Reader == nil {
		return classic.FMP4SegmentInfo{}, false
	}
	info, ok := r.Reader.SegmentInfo(i)
	if !ok {
		return classic.FMP4SegmentInfo{}, false
	}
	return classic.FMP4SegmentInfo{Index: info.Index, Start: info.Start}, true
}

// ReadSegmentPair adapts fmp4.Reader.ReadSegmentPair to the shared MSE
// videoSegments signature (ignoring Classic's fragment sequence number).
func (r *Reader) ReadSegmentPair(ctx context.Context, i int, _ uint32) ([]byte, []byte, error) {
	if r == nil || r.Reader == nil {
		return nil, nil, errors.New("mv: nil reader")
	}
	return r.Reader.ReadSegmentPair(ctx, i)
}
