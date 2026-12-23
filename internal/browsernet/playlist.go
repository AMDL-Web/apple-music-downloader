package browsernet

import (
	"net/http"
	"slices"
	"strings"

	"github.com/SyngUp/amcore-hiro-go/cdnhttp"
)

// canDirectCORSFetch reports whether req is an unauthenticated GET or HEAD
// eligible for browser CORS fetch() without credentials.
func canDirectCORSFetch(req *http.Request) bool {
	if req == nil || req.URL == nil {
		return false
	}
	if req.Method != http.MethodGet && req.Method != http.MethodHead {
		return false
	}
	if req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" || req.Header.Get("Media-User-Token") != "" {
		return false
	}
	return true
}

func isDirectPlaylistHost(host string) bool {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if h == "" {
		return false
	}
	return slices.Contains(cdnhttp.DefaultMediaCDNHosts(), h)
}

// directFirstRoundTripper sends unauthenticated Apple media CDN playlist
// requests directly over browser CORS fetch(), falling back to Wisp only if
// direct fetch fails while the request context is still active.
type directFirstRoundTripper struct {
	direct   http.RoundTripper
	fallback http.RoundTripper
}

func (rt *directFirstRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if rt.direct != nil && canDirectCORSFetch(req) && isDirectPlaylistHost(req.URL.Hostname()) {
		resp, err := rt.direct.RoundTrip(req)
		if err == nil {
			return resp, nil
		}
		if req.Context().Err() != nil || rt.fallback == nil {
			return nil, err
		}
	}
	if rt.fallback != nil {
		return rt.fallback.RoundTrip(req)
	}
	return http.DefaultTransport.RoundTrip(req)
}

func (rt *directFirstRoundTripper) CloseIdleConnections() {
	if c, ok := rt.fallback.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}
