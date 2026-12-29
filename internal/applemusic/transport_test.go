package applemusic

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/SyngUp/amcore-hiro-go/ampapi"
)

func TestCatalogAndArtworkRespectWrappedDefaultTransport(t *testing.T) {
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.Host {
		case libraryHost, "artwork.example":
			resp := jsonResponse(http.StatusFound, "")
			resp.Header.Set("Location", "http://cdn.example/cover")
			return resp, nil
		case "cdn.example":
			if req.Header.Get("Authorization") != "" || req.Header.Get("Media-User-Token") != "" {
				t.Error("Apple credentials reached the public CDN")
			}
			return jsonResponse(http.StatusOK, "cover"), nil
		default:
			return nil, fmt.Errorf("unexpected host: %s", req.URL.Host)
		}
	})
	client := newTestCatalogClient(enUS, nil, withDeveloperTokenProvider(func(context.Context, bool) (string, time.Time, error) {
		return testWebToken, time.Time{}, nil
	}))
	if _, err := client.AccountStorefront(t.Context(), testUserToken); !errors.Is(err, ampapi.ErrRedirectDisallowed) {
		t.Fatalf("authenticated catalog redirect: %v", err)
	}
	got, err := client.FetchCover(t.Context(), []string{"https://artwork.example/cover"}, "jpg", "300x300")
	if err != nil || string(got) != "cover" {
		t.Fatalf("public artwork redirect: %q, %v", got, err)
	}
}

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
	if delay, ok := IsRateLimited(&err429); !ok || delay != 12*time.Second {
		t.Fatalf("IsRateLimited(*429) = (%v, %v), want (12s, true)", delay, ok)
	}
	if delay, ok := IsRateLimited(rateLimitedOnlyError{}); !ok || delay != 0 {
		t.Fatalf("IsRateLimited(marker) = (%v, %v), want (0, true)", delay, ok)
	}
	if _, ok := IsRateLimited(ampapi.RequestError{StatusCode: http.StatusNotFound}); ok {
		t.Fatal("IsRateLimited(404) = true, want false")
	}
}

type rateLimitedOnlyError struct{}

func (rateLimitedOnlyError) Error() string     { return "rate limited" }
func (rateLimitedOnlyError) RateLimited() bool { return true }

func TestCleanAMPAPIErrorIsImmutableAndRaceFree(t *testing.T) {
	t.Parallel()
	const rawBody = `{"errors":[{"id":"E1","status":"404","title":"Resource Not Found","detail":"Album missing"}]}`
	orig := &ampapi.RequestError{
		StatusCode: http.StatusNotFound,
		Status:     "404 Not Found",
		Path:       "/v1/catalog/us/albums/123",
		Body:       rawBody,
		Title:      "Resource Not Found",
		Detail:     "Album missing",
	}
	wantOrig := "Apple Music has no album 123 in storefront us (404): Album missing"
	wantConcise := "Apple Music has no album 123 in storefront us (404)"

	var origErr error = orig
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			for range 50 {
				in := origErr
				want := wantConcise
				if idx%2 == 1 {
					in = fmt.Errorf("resolve tracks: %w", origErr)
					want = "resolve tracks: " + wantConcise
				}
				cleaned := cleanAMPAPIError(in)
				if got := cleaned.Error(); got != want {
					t.Errorf("cleaned.Error() = %q, want %q", got, want)
					return
				}
				// Re-cleaning must be idempotent.
				if again := cleanAMPAPIError(cleaned); again.Error() != want {
					t.Errorf("re-cleaned Error() = %q, want %q", again.Error(), want)
					return
				}
				if !IsNotFound(cleaned) || !errors.Is(cleaned, origErr) {
					t.Errorf("cleaned lost sentinel identity: %v", cleaned)
					return
				}
				var carrier interface{ UpstreamBody() string }
				if !errors.As(cleaned, &carrier) || carrier.UpstreamBody() != rawBody {
					t.Errorf("UpstreamBody() mismatch on cleaned error")
					return
				}
			}
		}(i)
	}
	// Concurrent reader inspecting the original shared *ampapi.RequestError.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for range 200 {
			if orig.Detail != "Album missing" || orig.Title != "Resource Not Found" || orig.Error() != wantOrig {
				t.Errorf("original *ampapi.RequestError was mutated: detail=%q title=%q err=%q", orig.Detail, orig.Title, orig.Error())
				return
			}
		}
	}()
	close(start)
	wg.Wait()
}
