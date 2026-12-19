package applemusic

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

func TestWebTokenColdForceRefreshDoesNotProbeProvider(t *testing.T) {
	t.Parallel()
	var calls int
	ctx := t.Context()
	client := newTestCatalogClient(enUS, nil, withDeveloperTokenProvider(func(got context.Context, force bool) (string, time.Time, error) {
		calls++
		if got != ctx || !force {
			t.Errorf("unexpected provider call: force=%v canceled=%v", force, got.Err())
		}
		return "replacement", time.Time{}, nil
	}))
	tok, _, err := client.WebToken(ctx, true)
	if err != nil || tok != "replacement" || calls != 1 {
		t.Fatalf("cold force refresh: calls=%d, err=%v", calls, err)
	}
}

func TestWebTokenScrapesAndForceRefreshes(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var paths []string
	var scrapes atomic.Int32
	client := newTestCatalogClient(config.CatalogConfig{TokenCacheTTLHours: 6}, slog.Default())
	client.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		paths = append(paths, req.URL.Host+req.URL.Path)
		mu.Unlock()
		if req.URL.Host == "music.apple.com" {
			if req.URL.Path == "" || req.URL.Path == "/" {
				return jsonResponse(http.StatusOK, `<script src="/assets/index~abc123.js"></script>`), nil
			}
			if scrapes.Add(1) == 1 {
				return jsonResponse(http.StatusOK, `token:"eyJhbGciOiJFUzI1NiJ9.eyJmb28iOiJiYXIifQ.sig-1"`), nil
			}
			return jsonResponse(http.StatusOK, `token:"eyJhbGciOiJFUzI1NiJ9.eyJmb28iOiJiYXIifQ.sig-2"`), nil
		}
		return jsonResponse(http.StatusNotFound, "unexpected"), nil
	})

	tok1, exp1, err := client.WebToken(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if tok1 != "eyJhbGciOiJFUzI1NiJ9.eyJmb28iOiJiYXIifQ.sig-1" || exp1.IsZero() {
		t.Fatalf("WebToken(false) = (%q, %v)", tok1, exp1)
	}
	// Cached read does not re-scrape.
	tokCached, _, err := client.WebToken(context.Background(), false)
	if err != nil || tokCached != tok1 {
		t.Fatalf("cached WebToken = (%q, %v), want %q", tokCached, err, tok1)
	}
	if scrapes.Load() != 1 {
		t.Fatalf("scrapes after cached read = %d, want 1", scrapes.Load())
	}
	// Forced refresh invalidates and re-scrapes.
	tok2, _, err := client.WebToken(context.Background(), true)
	if err != nil || tok2 != "eyJhbGciOiJFUzI1NiJ9.eyJmb28iOiJiYXIifQ.sig-2" {
		t.Fatalf("WebToken(true) = (%q, %v)", tok2, err)
	}
	if scrapes.Load() != 2 {
		t.Fatalf("scrapes after forceRefresh = %d, want 2", scrapes.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if len(paths) < 2 || (paths[0] != "music.apple.com" && paths[0] != "music.apple.com/") || paths[1] != "music.apple.com/assets/index~abc123.js" {
		t.Fatalf("requests = %q", paths)
	}
}

func TestGetWithUserTokenRetriesOnce401ThenSucceeds(t *testing.T) {
	t.Parallel()
	var catalogCalls int
	var authHeaders []string
	client := newTestClient(t, config.CatalogConfig{Language: "en-US"}, func(req *http.Request) *http.Response {
		if resp, ok := scrapeResponse(req); ok {
			return resp
		}
		if req.URL.Path != "/v1/catalog/cn/songs/song-1" {
			return jsonResponse(http.StatusNotFound, "unexpected: "+req.URL.String())
		}
		catalogCalls++
		auth := req.Header.Get("Authorization")
		authHeaders = append(authHeaders, auth)
		if auth == "Bearer "+testWebToken {
			return jsonResponse(http.StatusUnauthorized, `{"errors":[{"status":"401"}]}`)
		}
		return jsonResponse(http.StatusOK, `{"data":[{"id":"song-1","type":"songs","attributes":{"name":"Song","artistName":"Artist","albumName":"Album"},"relationships":{}}]}`)
	})

	song, err := client.SongMetadata(context.Background(), "cn", "song-1")
	if err != nil {
		t.Fatalf("expected success after 401 retry, got %v", err)
	}
	if song.ID != "song-1" {
		t.Fatalf("song = %+v", song)
	}
	if catalogCalls != 3 {
		t.Fatalf("catalog calls = %d, want 3 (edge 401, primary 401, then refresh retry)", catalogCalls)
	}
	if len(authHeaders) != 3 || authHeaders[0] != "Bearer "+testWebToken || authHeaders[1] != "Bearer "+testWebToken || authHeaders[2] == authHeaders[0] {
		t.Fatalf("auth headers = %#v, want stale token on edge+primary then a different re-minted token", authHeaders)
	}
}

func TestGetWithUserTokenReturnsErrorAfterSingleRetryOn401Twice(t *testing.T) {
	t.Parallel()
	var catalogCalls int
	client := newTestClient(t, config.CatalogConfig{Language: "en-US"}, func(req *http.Request) *http.Response {
		if resp, ok := scrapeResponse(req); ok {
			return resp
		}
		if req.URL.Path != "/v1/catalog/cn/songs/song-1" {
			return jsonResponse(http.StatusNotFound, "unexpected: "+req.URL.String())
		}
		catalogCalls++
		return jsonResponse(http.StatusUnauthorized, `{"errors":[{"status":"401"}]}`)
	})

	if _, err := client.SongMetadata(context.Background(), "cn", "song-1"); err == nil {
		t.Fatal("expected error after repeated 401")
	}
	if catalogCalls != 3 {
		t.Fatalf("catalog calls = %d, want 3 (edge 401, primary 401, one refresh retry)", catalogCalls)
	}
}

func TestWarmWebTokenSwallowsErrorAndAllowsRetry(t *testing.T) {
	t.Parallel()
	var attempts atomic.Int32
	client := newTestCatalogClient(config.CatalogConfig{TokenCacheTTLHours: 12}, slog.Default())
	client.http.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "music.apple.com" && (req.URL.Path == "" || req.URL.Path == "/") {
			if attempts.Add(1) == 1 {
				return jsonResponse(http.StatusServiceUnavailable, "offline"), nil
			}
		}
		if resp, ok := scrapeResponse(req); ok {
			return resp, nil
		}
		return jsonResponse(http.StatusNotFound, "unexpected"), nil
	})

	client.WarmWebToken(context.Background())
	tok, _, err := client.WebToken(context.Background(), false)
	if err != nil || tok != "eyJhbGciOiJFUzI1NiJ9.eyJmb28iOiJiYXIifQ.refreshed-sig" {
		t.Fatalf("retry WebToken = (%q, %v), want recovered scraped JWT", tok, err)
	}
}

func TestRunTokenRefresherStopsOnCancel(t *testing.T) {
	t.Parallel()
	client := newTestCatalogClient(config.CatalogConfig{TokenCacheTTLHours: 12}, slog.Default())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		client.RunTokenRefresher(ctx)
		close(done)
	}()
	cancel()
	<-done
}

func TestNestedWebTokenLateRejectionKeepsNewerCredential(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	c := newTestCatalogClient(enUS, nil, withDeveloperTokenProvider(func(context.Context, bool) (string, time.Time, error) {
		n := calls.Add(1)
		return []string{"", "one", "two", "unneeded"}[min(n, 3)], time.Now().Add(time.Hour), nil
	}))
	outer := ampapi.NewClient(ampapi.Config{DeveloperTokenProvider: c.WebTokenProvider()})
	old, err := outer.DeveloperToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	latest, _, err := c.WebToken(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	got, err := outer.RefreshDeveloperToken(t.Context(), old)
	if err != nil || got != latest || calls.Load() != 2 {
		t.Fatalf("late 401 caused %d total fetches, err=%v", calls.Load(), err)
	}
}
