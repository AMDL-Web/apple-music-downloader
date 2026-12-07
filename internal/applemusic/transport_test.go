package applemusic

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestReadLimitedRejectsOversizedUpstreamResponse(t *testing.T) {
	t.Parallel()
	if _, err := readLimited(strings.NewReader("12345"), 4); err == nil {
		t.Fatal("readLimited accepted an upstream response larger than its limit")
	}
}

func TestCatalogRequestErrorClassificationAndRetryAfter(t *testing.T) {
	t.Parallel()
	if !(catalogRequestError{statusCode: http.StatusNotFound}).NonRetryable() {
		t.Fatal("404 should be non-retryable")
	}
	if (catalogRequestError{statusCode: http.StatusTooManyRequests}).NonRetryable() {
		t.Fatal("429 should remain retryable")
	}
	now := time.Date(2026, 7, 16, 0, 0, 0, 0, time.UTC)
	if got := parseRetryAfter("3", now); got != 3*time.Second {
		t.Fatalf("delta Retry-After=%s, want 3s", got)
	}
	if got := parseRetryAfter(now.Add(5*time.Second).Format(http.TimeFormat), now); got != 5*time.Second {
		t.Fatalf("date Retry-After=%s, want 5s", got)
	}
}

// A catalogRequestError is what job rows and API responses show, so Error()
// must read like a sentence and never quote Apple's raw JSON; the body is
// reachable for logs through UpstreamBody (logging.UpstreamBody unwraps to it).
func TestCatalogRequestErrorMessage(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name string
		err  catalogRequestError
		want string
	}{
		{"404 names the resource", catalogRequestError{statusCode: 404, status: "404 Not Found", path: "/v1/catalog/us/albums/123"},
			"Apple Music has no album 123 in storefront us (404)"},
		{"429 keeps the status", catalogRequestError{statusCode: 429, status: "429 Too Many Requests", path: "/v1/catalog/us/albums/123"},
			"Apple Music request for album 123 in storefront us failed: 429 Too Many Requests"},
		{"empty path falls back to status", catalogRequestError{statusCode: 503, status: "503 Service Unavailable"},
			"Apple Music request failed: 503 Service Unavailable"},
	} {
		if got := tt.err.Error(); got != tt.want {
			t.Errorf("%s: Error() = %q, want %q", tt.name, got, tt.want)
		}
	}
	raw := `{"errors":[{"id":"E1","status":"404","title":"Resource Not Found"}]}`
	err := catalogRequestError{statusCode: 404, status: "404 Not Found", path: "/v1/catalog/us/albums/123", body: raw}
	if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), "Resource Not Found") {
		t.Fatalf("Error() leaks the upstream body: %q", err.Error())
	}
	wrapped := fmt.Errorf("resolve tracks: %w", err)
	var carrier interface{ UpstreamBody() string }
	if !errors.As(wrapped, &carrier) || carrier.UpstreamBody() != raw {
		t.Fatal("UpstreamBody() did not reach the body through wrapping")
	}
}

// decodeCatalogResponse records the request path so the message can name the
// resource; a synthetic response without a Request still yields a clean error.
func TestDecodeCatalogResponseKeepsRequestPath(t *testing.T) {
	t.Parallel()
	req, _ := http.NewRequest(http.MethodGet, "https://api.music.apple.com/v1/catalog/zz/albums/abc", nil)
	resp := &http.Response{StatusCode: 404, Status: "404 Not Found", Request: req, Body: io.NopCloser(strings.NewReader(`{"errors":[]}`)), Header: make(http.Header)}
	var out struct{}
	err := decodeCatalogResponse(resp, &out)
	if err == nil || err.Error() != "Apple Music has no album abc in storefront zz (404)" {
		t.Fatalf("decodeCatalogResponse() error = %v", err)
	}
	var requestErr catalogRequestError
	if !errors.As(err, &requestErr) || requestErr.UpstreamBody() != `{"errors":[]}` {
		t.Fatalf("decodeCatalogResponse() error = %#v, want the body kept for logs", err)
	}
	resp = &http.Response{StatusCode: 500, Body: io.NopCloser(strings.NewReader("oops")), Header: make(http.Header)}
	err = decodeCatalogResponse(resp, &out)
	if err == nil || err.Error() != "Apple Music request failed: 500 Internal Server Error" {
		t.Fatalf("decodeCatalogResponse() without Request error = %v", err)
	}
}

func TestIsNotFound(t *testing.T) {
	t.Parallel()
	missing := fmt.Errorf("get album: %w", catalogRequestError{statusCode: http.StatusNotFound, path: "/v1/catalog/us/albums/1"})
	if !IsNotFound(missing) {
		t.Fatalf("IsNotFound(%v) = false, want true for a wrapped 404", missing)
	}
	for _, err := range []error{
		catalogRequestError{statusCode: http.StatusBadRequest},
		catalogRequestError{statusCode: http.StatusInternalServerError},
		errors.New("Apple Music has no album 1 in storefront us (404)"),
		nil,
	} {
		if IsNotFound(err) {
			t.Fatalf("IsNotFound(%v) = true, want false", err)
		}
	}
}
