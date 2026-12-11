package applemusic

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

// cleanAMPAPIError strips upstream Title/Detail suffixes so job rows and UI
// regexes keep the concise sentence format without quoting raw JSON, while the
// bounded body excerpt remains reachable through UpstreamBody().
func TestCleanAMPAPIErrorFormatAndUpstreamBody(t *testing.T) {
	t.Parallel()
	raw := `{"errors":[{"id":"E1","status":"404","title":"Resource Not Found","detail":"Album missing"}]}`
	client := newTestClient(t, enUS, func(*http.Request) *http.Response {
		return jsonResponse(http.StatusNotFound, raw)
	})

	_, err := client.Album(context.Background(), "us", "123")
	if err == nil {
		t.Fatal("expected 404 error")
	}
	want := "Apple Music has no album 123 in storefront us (404)"
	if err.Error() != want {
		t.Fatalf("Error() = %q, want %q", err.Error(), want)
	}
	if strings.Contains(err.Error(), raw) || strings.Contains(err.Error(), "Resource Not Found") {
		t.Fatalf("Error() leaks upstream body/title: %q", err.Error())
	}
	if !IsNotFound(err) {
		t.Fatalf("IsNotFound(%v) = false, want true", err)
	}
	wrapped := fmt.Errorf("resolve tracks: %w", err)
	var carrier interface{ UpstreamBody() string }
	if !errors.As(wrapped, &carrier) || carrier.UpstreamBody() != raw {
		t.Fatalf("UpstreamBody() = %q, want %q", carrier, raw)
	}
}

func TestIsNotFoundAndIsRateLimited(t *testing.T) {
	t.Parallel()
	missing := fmt.Errorf("get album: %w", ampapi.RequestError{StatusCode: http.StatusNotFound, Path: "/v1/catalog/us/albums/1"})
	if !IsNotFound(missing) {
		t.Fatalf("IsNotFound(%v) = false, want true", missing)
	}
	for _, err := range []error{
		ampapi.RequestError{StatusCode: http.StatusBadRequest},
		ampapi.RequestError{StatusCode: http.StatusInternalServerError},
		errors.New("Apple Music has no album 1 in storefront us (404)"),
		nil,
	} {
		if IsNotFound(err) {
			t.Fatalf("IsNotFound(%v) = true, want false", err)
		}
	}

	err429 := ampapi.RequestError{StatusCode: http.StatusTooManyRequests, RetryAfter: 12 * time.Second}
	if delay, ok := IsRateLimited(fmt.Errorf("wrapped: %w", err429)); !ok || delay != 12*time.Second {
		t.Fatalf("IsRateLimited(429) = (%v, %v), want (12s, true)", delay, ok)
	}
	if _, ok := IsRateLimited(ampapi.RequestError{StatusCode: http.StatusNotFound}); ok {
		t.Fatal("IsRateLimited(404) = true, want false")
	}
}
