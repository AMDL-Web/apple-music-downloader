package mvstream

import (
	"context"
	"io"
	"net/http"

	"github.com/SyngUp/amcore-hiro-go/hls"
)

// ResourceURL preserves same-origin signed query parameters from playlistURL
// onto resourceURL via amcore-hiro-go/hls.
func ResourceURL(playlistURL, resourceURL string) string {
	return hls.ResourceURL(playlistURL, resourceURL)
}

// Fetch downloads rawURL (optionally a validated byte range) via amcore-hiro-go/hls.
func Fetch(ctx context.Context, hc *http.Client, rawURL string, br *hls.ByteRange) ([]byte, error) {
	return hls.FetchResource(ctx, hc, rawURL, br)
}

// Stream copies rawURL (optionally a validated byte range) into dst via amcore-hiro-go/hls.
func Stream(ctx context.Context, hc *http.Client, rawURL string, br *hls.ByteRange, dst io.Writer) error {
	return hls.StreamResource(ctx, hc, rawURL, br, dst)
}
