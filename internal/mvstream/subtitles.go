package mvstream

import (
	"context"
	"net/http"
	"time"

	"github.com/SyngUp/amcore-hiro-go/subtitles"
)

// CC1Collector accumulates CEA-608 CC1 packets across out-of-order HLS
// segments via amcore-hiro-go/subtitles.CC1Collector.
type CC1Collector = subtitles.CC1Collector

// FetchWebVTTSegments downloads raw WebVTT segment texts via amcore-hiro-go/subtitles.
func FetchWebVTTSegments(ctx context.Context, hc *http.Client, playlistURL string) ([]string, error) {
	return subtitles.FetchHLSWebVTTSegments(ctx, hc, playlistURL)
}

// FetchWebVTTSubtitles downloads and merges an HLS WebVTT subtitle rendition
// via amcore-hiro-go/subtitles.
func FetchWebVTTSubtitles(ctx context.Context, hc *http.Client, playlistURL string) ([]subtitles.Cue, error) {
	return subtitles.FetchHLSWebVTT(ctx, hc, playlistURL)
}

// FetchWebVTTSubtitlesWithOrigin downloads and merges an HLS WebVTT subtitle
// rendition with optional X-TIMESTAMP-MAP MediaOrigin rebasing.
func FetchWebVTTSubtitlesWithOrigin(ctx context.Context, hc *http.Client, playlistURL string, mediaOrigin *time.Duration) ([]subtitles.Cue, error) {
	return subtitles.FetchHLSWebVTTWithOrigin(ctx, hc, playlistURL, mediaOrigin)
}
