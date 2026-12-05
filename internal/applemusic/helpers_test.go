package applemusic

import (
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/limits"
)

// testWebToken is the scraped web-player JWT newTestClient starts with.
const testWebToken = "cached-token"

// Most catalog tests construct only the fields relevant to the behavior under
// test. Give those fixtures a fast gate explicitly (64 in parallel, 64 per
// second) instead of the production rate; production still treats a
// max_parallel_requests <= 0 as 1.
func newTestCatalogClient(cfg config.CatalogConfig, logger *slog.Logger) *CatalogClient {
	if cfg.MaxParallelRequests <= 0 {
		cfg.MaxParallelRequests = 64
	}
	c := NewCatalogClient(cfg, logger)
	c.gate = limits.NewRequestGate(cfg.MaxParallelRequests, 64, 64)
	return c
}

// newTestClient returns a client whose requests reach respond in memory through
// a RoundTripper while keeping the client's CheckRedirect and headers intact.
// The web token cache starts holding testWebToken for an hour.
func newTestClient(t *testing.T, cfg config.CatalogConfig, respond func(*http.Request) *http.Response) *CatalogClient {
	t.Helper()
	client := newTestCatalogClient(cfg, slog.Default())
	client.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if err := req.Context().Err(); err != nil {
			return nil, err
		}
		out := req.Clone(req.Context())
		if out.URL.Path == "" {
			out.URL.Path = "/"
		}
		resp := respond(out)
		if resp == nil {
			resp = jsonResponse(http.StatusInternalServerError, "test responder returned no response")
		}
		if resp.Request == nil {
			resp.Request = req
		}
		if resp.Header == nil {
			resp.Header = make(http.Header)
		}
		if resp.Body == nil {
			resp.Body = http.NoBody
		}
		return resp, nil
	})
	client.webToken.value, client.webToken.until = testWebToken, time.Now().Add(time.Hour)
	return client
}

// routes answers each request path with the body routes maps it to; any other
// path is a 404, so a test fails loudly when the client asks for something
// else.
func routes(bodies map[string]string) func(*http.Request) *http.Response {
	return func(req *http.Request) *http.Response {
		if body, ok := bodies[req.URL.Path]; ok {
			return jsonResponse(http.StatusOK, body)
		}
		return jsonResponse(http.StatusNotFound, "unexpected path: "+req.URL.RequestURI())
	}
}

// fixture returns testdata/name.
func fixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func jsonResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Status: http.StatusText(status), Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}
}

// scrapeResponse serves the two music.apple.com requests a web token scrape
// makes, or reports false for any other request.
func scrapeResponse(req *http.Request) (*http.Response, bool) {
	if req.URL.Host != "music.apple.com" {
		return nil, false
	}
	if req.URL.Path == "" || req.URL.Path == "/" {
		return jsonResponse(http.StatusOK, `<script src="/assets/index~abc123.js"></script>`), true
	}
	return jsonResponse(http.StatusOK, `token:"eyJhbGciOiJFUzI1NiJ9.eyJmb28iOiJiYXIifQ.refreshed-sig"`), true
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func trackIDs(tracks []Song) []string {
	out := make([]string, 0, len(tracks))
	for _, track := range tracks {
		out = append(out, track.ID)
	}
	return out
}

func albumIDs(albums []Collection) []string {
	out := make([]string, 0, len(albums))
	for _, album := range albums {
		out = append(out, album.ID)
	}
	return out
}
