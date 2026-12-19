package applemusic

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// TestAppleEndpointsClassifyRetries pins that the station and motion-artwork
// reads report the same retry classification as every other catalog read: a 4xx
// stops retries at once, a 5xx stays retryable and carries Apple's Retry-After.
func TestAppleEndpointsClassifyRetries(t *testing.T) {
	t.Parallel()
	endpoints := []struct {
		name string
		path string // the request that answers with the status under test
		call func(*CatalogClient) error
	}{
		{
			name: "station next-tracks",
			path: "/v1/me/stations/next-tracks/ra.1",
			call: func(c *CatalogClient) error {
				_, err := c.StationTracks(context.Background(), "us", "ra.1", "media-token")
				return err
			},
		},
		{
			name: "motion artwork",
			path: "/v1/catalog/us/albums/album-1",
			call: func(c *CatalogClient) error {
				_, err := c.MotionArtworkViaWebToken(context.Background(), "us", "album-1")
				return err
			},
		},
		{
			name: "playlist motion artwork",
			path: "/v1/catalog/us/playlists/pl.1",
			call: func(c *CatalogClient) error {
				_, err := c.PlaylistMotionArtworkViaWebToken(context.Background(), "us", "pl.1")
				return err
			},
		},
	}
	statuses := []struct {
		code             int
		retryAfter       string
		wantNonRetryable bool
		wantDelay        time.Duration
	}{
		{code: http.StatusNotFound, wantNonRetryable: true},
		{code: http.StatusForbidden, wantNonRetryable: true},
		{code: http.StatusServiceUnavailable, retryAfter: "7", wantNonRetryable: false, wantDelay: 7 * time.Second},
	}
	for _, endpoint := range endpoints {
		for _, status := range statuses {
			t.Run(fmt.Sprintf("%s %d", endpoint.name, status.code), func(t *testing.T) {
				var hosts []string
				client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
					switch req.URL.Path {
					case endpoint.path:
						hosts = append(hosts, req.URL.Host)
						resp := jsonResponse(status.code, `{"errors":[]}`)
						if status.retryAfter != "" {
							resp.Header.Set("Retry-After", status.retryAfter)
						}
						return resp
					case "/v1/catalog/us/stations/ra.1":
						return jsonResponse(http.StatusOK, `{"data":[{"id":"ra.1","type":"stations","attributes":{"name":"Station","playParams":{"format":"tracks"}}}]}`)
					}
					return jsonResponse(http.StatusTeapot, "unexpected "+req.URL.Path)
				})

				err := endpoint.call(client)
				if err == nil {
					t.Fatal("expected an error")
				}
				wantHits := 1
				if strings.HasPrefix(endpoint.path, "/v1/catalog/") && status.code != http.StatusNotFound {
					// Public catalog GET tries amp-api-edge first and falls back once to amp-api on 403/503.
					wantHits = 2
				}
				if len(hosts) != wantHits {
					t.Fatalf("requests to %s = %v (%d), want %d", endpoint.path, hosts, len(hosts), wantHits)
				}
				if wantHits == 2 && (hosts[0] != "amp-api-edge.music.apple.com" || hosts[1] != "amp-api.music.apple.com") {
					t.Fatalf("fallback host order for %s = %v, want [amp-api-edge.music.apple.com amp-api.music.apple.com]", endpoint.path, hosts)
				}
				var marker interface{ NonRetryable() bool }
				if !errors.As(err, &marker) {
					t.Fatalf("error %v carries no retry classification", err)
				}
				if got := marker.NonRetryable(); got != status.wantNonRetryable {
					t.Fatalf("NonRetryable() = %v, want %v (error %v)", got, status.wantNonRetryable, err)
				}
				var hint interface{ RetryDelay() time.Duration }
				if !errors.As(err, &hint) || hint.RetryDelay() != status.wantDelay {
					t.Fatalf("RetryDelay = %v, want %v", hint, status.wantDelay)
				}
			})
		}
	}
}

func TestPlaylistMotionArtworkViaWebToken(t *testing.T) {
	t.Parallel()
	var hits int
	client := newTestClient(t, enUS, func(req *http.Request) *http.Response {
		hits++
		if req.URL.Path != "/v1/catalog/us/playlists/pl.curated" || req.URL.Query().Get("extend") != "editorialVideo" {
			return jsonResponse(http.StatusTeapot, "unexpected "+req.URL.String())
		}
		return jsonResponse(http.StatusOK, `{"data":[{"id":"pl.curated","attributes":{"editorialVideo":{
			"motionDetailSquare":{"video":"https://mvod.example/sq.m3u8","previewFrame":{"bgColor":"112233"}},
			"motionTallVideo3x4":{"video":"https://mvod.example/tall.m3u8","previewFrame":{"bgColor":"445566"}}
		}}}]}`)
	})

	// Personal library playlists (p.*) skip amp-api outright.
	art, err := client.PlaylistMotionArtworkViaWebToken(context.Background(), "us", "p.personal123")
	if err != nil || !art.IsZero() || hits != 0 {
		t.Fatalf("personal playlist got (%+v, %v, hits=%d), want zero and 0 hits", art, err, hits)
	}

	art, err = client.PlaylistMotionArtworkViaWebToken(context.Background(), "us", "pl.curated")
	if err != nil {
		t.Fatalf("curated playlist error: %v", err)
	}
	if art.Square != "https://mvod.example/sq.m3u8" || art.Tall != "https://mvod.example/tall.m3u8" || art.SquareColors.BgColor != "112233" || art.TallColors.BgColor != "445566" {
		t.Fatalf("curated playlist art = %+v", art)
	}
	if hits != 1 {
		t.Fatalf("hits = %d, want 1", hits)
	}
}
