package mvstream

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/SyngUp/amcore-hiro-go/hls"
	"github.com/SyngUp/amcore-hiro-go/subtitles"
)

// CC1Collector incrementally accumulates CEA-608 CC1 packets across out-of-order
// HLS segments (e.g. seeks or concurrent prefetches), rebases raw fMP4 tfdt
// timestamps to the stream's 0-based presentation timeline, and decodes each
// contiguous segment run independently so skipped seek gaps never bleed stale
// captions across the jump.
type CC1Collector struct {
	mu          sync.Mutex
	seenSeg     map[int]bool
	bySeg       map[int][]subtitles.CEA608Packet
	hasOrigin   bool
	originExact bool
	origin      time.Duration
}

// ObserveOrigin records the observed media-track tfdt origin for video segment
// segIdx (whose playlist start time is segStart). Segment 0 supplies an exact
// origin; later segments supply an immediate estimate (fragOrigin - segStart)
// for mid-stream quality switches or seeks where segment 0 is never fetched.
// Returns freshly re-decoded cues when the origin changes after packets were
// already collected.
func (c *CC1Collector) ObserveOrigin(segIdx int, segStart, fragOrigin time.Duration) []subtitles.Cue {
	candidate := max(time.Duration(0), fragOrigin-segStart)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seenSeg == nil {
		c.seenSeg = make(map[int]bool)
	}
	prevSeen := c.seenSeg[segIdx]
	c.seenSeg[segIdx] = true

	changed := !prevSeen
	if segIdx == 0 && !c.originExact {
		if !c.hasOrigin || c.origin != candidate {
			c.origin = candidate
			changed = true
		}
		c.hasOrigin = true
		c.originExact = true
	} else if !c.hasOrigin {
		c.origin = candidate
		c.hasOrigin = true
		changed = true
	}
	if !changed || len(c.bySeg) == 0 {
		return nil
	}
	return c.decodeLocked()
}

// Origin returns the resolved media presentation origin if one has been
// observed from any video fragment.
func (c *CC1Collector) Origin() (time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.origin, c.hasOrigin
}

// Add stores packets extracted from segIdx and returns the freshly decoded cue
// timeline, or nil when no cues are available yet.
func (c *CC1Collector) Add(segIdx int, pkts []subtitles.CEA608Packet) []subtitles.Cue {
	if len(pkts) == 0 {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seenSeg == nil {
		c.seenSeg = make(map[int]bool)
	}
	c.seenSeg[segIdx] = true
	if c.bySeg == nil {
		c.bySeg = make(map[int][]subtitles.CEA608Packet)
	}
	c.bySeg[segIdx] = pkts
	return c.decodeLocked()
}

func (c *CC1Collector) decodeLocked() []subtitles.Cue {
	if len(c.bySeg) == 0 {
		return nil
	}
	seen := make([]int, 0, len(c.seenSeg))
	for k := range c.seenSeg {
		seen = append(seen, k)
	}
	slices.Sort(seen)

	origin := c.origin
	var merged []subtitles.Cue
	decodeRun := func(run []subtitles.CEA608Packet) {
		if len(run) == 0 {
			return
		}
		merged = append(merged, subtitles.DecodeCEA608(run)...)
	}

	var run []subtitles.CEA608Packet
	for i, segIdx := range seen {
		if i > 0 && segIdx != seen[i-1]+1 {
			decodeRun(run)
			run = run[:0]
		}
		for _, pkt := range c.bySeg[segIdx] {
			if origin > 0 {
				if pkt.PTS > origin {
					pkt.PTS -= origin
				} else {
					pkt.PTS = 0
				}
			}
			run = append(run, pkt)
		}
	}
	decodeRun(run)
	return subtitles.NormalizeCues(merged)
}

// FetchWebVTTSegments downloads the raw WebVTT segment text(s) for an HLS
// WebVTT subtitle rendition (or direct .vtt URL) without rebasing timestamps,
// allowing callers to re-apply X-TIMESTAMP-MAP rebasing once the paired video
// fragment's tfdt presentation origin is observed.
func FetchWebVTTSegments(ctx context.Context, hc *http.Client, playlistURL string) ([]string, error) {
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
		return []string{body}, nil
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
	return segments, nil
}

// FetchWebVTTSubtitles downloads and merges an HLS WebVTT subtitle rendition
// (or direct .vtt URL) on demand for interactive playback across Desktop & Wasm.
func FetchWebVTTSubtitles(ctx context.Context, hc *http.Client, playlistURL string) ([]subtitles.Cue, error) {
	return FetchWebVTTSubtitlesWithOrigin(ctx, hc, playlistURL, nil)
}

// FetchWebVTTSubtitlesWithOrigin downloads and merges an HLS WebVTT subtitle
// rendition, rebasing X-TIMESTAMP-MAP timestamps against mediaOrigin when non-nil.
func FetchWebVTTSubtitlesWithOrigin(ctx context.Context, hc *http.Client, playlistURL string, mediaOrigin *time.Duration) ([]subtitles.Cue, error) {
	segments, err := FetchWebVTTSegments(ctx, hc, playlistURL)
	if err != nil || len(segments) == 0 {
		return nil, err
	}
	return subtitles.MergeWebVTTSegmentsWithOptions(segments, subtitles.WebVTTOptions{MediaOrigin: mediaOrigin}), nil
}
