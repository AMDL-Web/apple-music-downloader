package browsernet

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func okResponse(body string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     make(http.Header),
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestDirectFirstRoundTripperUsesDirectForMediaCDNPlaylists(t *testing.T) {
	t.Parallel()

	var directCalls, fallbackCalls atomic.Int32
	rt := &directFirstRoundTripper{
		direct: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			directCalls.Add(1)
			return okResponse("#EXTM3U"), nil
		}),
		fallback: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			fallbackCalls.Add(1)
			return okResponse("fallback"), nil
		}),
	}

	for _, rawURL := range []string{
		"https://aod.itunes.apple.com/itunes-assets/test/master.m3u8",
		"https://audio.itunes.apple.com/itunes-assets/test/media.m3u8",
		"https://mvod.itunes.apple.com/itunes-assets/test/video.m3u8",
	} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, rawURL, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip(%s): %v", rawURL, err)
		}
		_ = resp.Body.Close()
	}

	if got := directCalls.Load(); got != 3 {
		t.Fatalf("directCalls = %d, want 3", got)
	}
	if got := fallbackCalls.Load(); got != 0 {
		t.Fatalf("fallbackCalls = %d, want 0", got)
	}
}

func TestDirectFirstRoundTripperFallsBackOnDirectErrorUnlessCanceled(t *testing.T) {
	t.Parallel()

	var directCalls, fallbackCalls atomic.Int32
	rt := &directFirstRoundTripper{
		direct: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			directCalls.Add(1)
			if err := r.Context().Err(); err != nil {
				return nil, err
			}
			return nil, errors.New("browsernet: fetch: TypeError: Failed to fetch")
		}),
		fallback: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			fallbackCalls.Add(1)
			return okResponse("#EXTM3U-wisp"), nil
		}),
	}

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://aod.itunes.apple.com/test.m3u8", nil)
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("fallback RoundTrip: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if string(body) != "#EXTM3U-wisp" {
		t.Fatalf("body = %q, want #EXTM3U-wisp", body)
	}
	if directCalls.Load() != 1 || fallbackCalls.Load() != 1 {
		t.Fatalf("calls = (%d, %d), want (1, 1)", directCalls.Load(), fallbackCalls.Load())
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	canceledReq, _ := http.NewRequestWithContext(ctx, http.MethodGet, "https://aod.itunes.apple.com/test.m3u8", nil)
	if _, err := rt.RoundTrip(canceledReq); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v, want context.Canceled", err)
	}
	if fallbackCalls.Load() != 1 {
		t.Fatalf("canceled request must not fall back, fallbackCalls = %d", fallbackCalls.Load())
	}
}

func TestDirectFirstRoundTripperSkipsDirectForControlHostsAndAuth(t *testing.T) {
	t.Parallel()

	var directCalls, fallbackCalls atomic.Int32
	rt := &directFirstRoundTripper{
		direct: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			directCalls.Add(1)
			return okResponse("direct"), nil
		}),
		fallback: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			fallbackCalls.Add(1)
			return okResponse("wisp"), nil
		}),
	}

	cases := []struct {
		method string
		url    string
		header string
	}{
		{http.MethodGet, "https://amp-api.music.apple.com/v1/catalog/jp/songs/1", ""},
		{http.MethodGet, "https://play.itunes.apple.com/WebObjects/MZPlay.woa/wa/subPlaybackDispatch", ""},
		{http.MethodGet, "https://aod.itunes.apple.com/test.m3u8", "Authorization"},
		{http.MethodGet, "https://aod.itunes.apple.com/test.m3u8", "Media-User-Token"},
		{http.MethodPost, "https://aod.itunes.apple.com/test.m3u8", ""},
	}
	for _, tc := range cases {
		req, _ := http.NewRequestWithContext(t.Context(), tc.method, tc.url, nil)
		if tc.header != "" {
			req.Header.Set(tc.header, "secret")
		}
		resp, err := rt.RoundTrip(req)
		if err != nil {
			t.Fatalf("RoundTrip(%s %s): %v", tc.method, tc.url, err)
		}
		_ = resp.Body.Close()
	}

	if got := directCalls.Load(); got != 0 {
		t.Fatalf("directCalls = %d, want 0", got)
	}
	if got := fallbackCalls.Load(); got != int32(len(cases)) {
		t.Fatalf("fallbackCalls = %d, want %d", got, len(cases))
	}
}
