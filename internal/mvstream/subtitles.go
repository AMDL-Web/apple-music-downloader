package mvstream

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"

	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/subtitles"
)

// CC1Collector incrementally accumulates CEA-608 CC1 packets across out-of-order
// HLS segments (e.g. seeks or concurrent prefetches) and decodes sorted cues.
type CC1Collector struct {
	mu    sync.Mutex
	bySeg map[int][]subtitles.CEA608Packet
}

// Add stores packets extracted from segIdx and returns the freshly decoded cue
// timeline, or nil when no cues are available yet.
func (c *CC1Collector) Add(segIdx int, pkts []subtitles.CEA608Packet) []subtitles.Cue {
	if len(pkts) == 0 {
		return nil
	}
	c.mu.Lock()
	if c.bySeg == nil {
		c.bySeg = make(map[int][]subtitles.CEA608Packet)
	}
	c.bySeg[segIdx] = pkts
	keys := make([]int, 0, len(c.bySeg))
	total := 0
	for k, list := range c.bySeg {
		keys = append(keys, k)
		total += len(list)
	}
	slices.Sort(keys)
	all := make([]subtitles.CEA608Packet, 0, total)
	for _, k := range keys {
		all = append(all, c.bySeg[k]...)
	}
	c.mu.Unlock()
	return subtitles.DecodeCEA608(all)
}

// FetchWebVTTSubtitles downloads and merges an HLS WebVTT subtitle rendition
// (or direct .vtt URL) on demand for interactive playback across Desktop & Wasm.
func FetchWebVTTSubtitles(ctx context.Context, hc *http.Client, playlistURL string) ([]subtitles.Cue, error) {
	if strings.TrimSpace(playlistURL) == "" {
		return nil, nil
	}
	if hc == nil {
		hc = http.DefaultClient
	}
	raw, err := Fetch(ctx, hc, playlistURL, nil)
	if err != nil {
		return nil, err
	}
	body := string(raw)
	if strings.HasPrefix(strings.TrimSpace(strings.TrimPrefix(body, "\uFEFF")), "WEBVTT") {
		return subtitles.ParseWebVTT(body), nil
	}
	pl, err := hls.ParseEncryptedMediaPlaylist(body, playlistURL)
	if err != nil {
		return nil, err
	}
	segments := make([]string, 0, len(pl.Segments))
	for _, seg := range pl.Segments {
		segURL := ResourceURL(playlistURL, seg.URI)
		sb, serr := Fetch(ctx, hc, segURL, seg.ByteRange)
		if serr != nil {
			return nil, serr
		}
		segments = append(segments, string(sb))
	}
	return subtitles.MergeWebVTTSegments(segments), nil
}
