package store

import (
	"encoding/json"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
)

func TestOmniFailedLookupEvictedFromCacheOnRepaste(t *testing.T) {
	t.Parallel()
	const url = "https://music.apple.com/us/album/example/123456"

	var calls atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/lookup" {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				w.WriteHeader(http.StatusGatewayTimeout)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{
						"code":    "upstream_timeout",
						"message": "the Apple Music catalog did not answer within 15s",
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(client.Lookup{
				Type:       "album",
				ID:         "123456",
				Title:      "Recovered Album",
				ArtistName: "Example Artist",
				TrackCount: 10,
				Storefront: "us",
			})
			return
		}
		http.NotFound(w, r)
	})

	s, settle := live(t, h)
	s.SetOmniText(url)
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].State == LinkFailed
	})
	if got := s.Omni.Links[0].ErrCode; got != "upstream_timeout" {
		t.Fatalf("first failure ErrCode = %q, want %q", got, "upstream_timeout")
	}
	if _, cached := s.Omni.cache[url]; cached {
		t.Fatalf("failed lookup was kept in o.cache")
	}

	// Clearing and re-pasting the same URL must trigger a second Lookup call.
	s.SetOmniText("")
	s.SetOmniText(url)
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].State == LinkReady
	})
	if got := calls.Load(); got != 2 {
		t.Fatalf("Lookup calls = %d, want 2", got)
	}
	if got := s.Omni.Links[0].Lookup.Title; got != "Recovered Album" {
		t.Fatalf("resolved title = %q, want %q", got, "Recovered Album")
	}
	if s.Omni.cache[url] != s.Omni.Links[0] {
		t.Fatalf("resolved link was not cached in o.cache")
	}
}

func TestOmniOfflinePasteNotCachedAndResolvesOnConnect(t *testing.T) {
	t.Parallel()
	const url = "https://music.apple.com/jp/album/offline/789012"

	var calls atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/lookup" {
			calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.Lookup{
				Type:       "album",
				ID:         "789012",
				Title:      "Online Again",
				ArtistName: "Example Artist",
				TrackCount: 8,
				Storefront: "jp",
			})
			return
		}
		http.NotFound(w, r)
	})

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	t.Cleanup(s.Close)

	// Paste while s.client == nil.
	s.SetOmniText(url)
	if len(s.Omni.Links) != 1 || s.Omni.Links[0].State != LinkPending {
		t.Fatalf("offline paste links = %+v, want 1 LinkPending", s.Omni.Links)
	}
	if _, cached := s.Omni.cache[url]; cached {
		t.Fatalf("offline LinkPending entry was cached in o.cache")
	}

	// Connecting must preserve and resolve the pending link automatically.
	s.Connect(testkit.Serve(t, h))
	th.Until(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].State == LinkReady
	})
	if got := calls.Load(); got != 1 {
		t.Fatalf("Lookup calls after connect = %d, want 1", got)
	}
	if got := s.Omni.Links[0].Lookup.Title; got != "Online Again" {
		t.Fatalf("resolved title = %q, want %q", got, "Online Again")
	}
}

func TestOmniRetryLinkResetsAndResolvesImmediately(t *testing.T) {
	t.Parallel()
	const url = "https://music.apple.com/us/song/retry-me/555111"

	var calls atomic.Int32
	gate := make(chan struct{})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/lookup" {
			n := calls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				w.WriteHeader(http.StatusBadGateway)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{
						"code":    "upstream_error",
						"message": "read Apple Music catalog: upstream 502",
					},
				})
				return
			}
			<-gate
			_ = json.NewEncoder(w).Encode(client.Lookup{
				Type:       "song",
				ID:         "555111",
				Title:      "Retried Song",
				ArtistName: "Example Artist",
				TrackCount: 1,
				Storefront: "us",
			})
			return
		}
		http.NotFound(w, r)
	})

	s, settle := live(t, h)
	s.SetOmniText(url)
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].State == LinkFailed
	})
	if s.Omni.Links[0].Err == "" || s.Omni.Links[0].ErrCode != "upstream_error" {
		t.Fatalf("initial failure = (%q, %q), want non-empty Err and upstream_error", s.Omni.Links[0].Err, s.Omni.Links[0].ErrCode)
	}

	// Ensure RetryLink does not wait on s.after / lookupDelay.
	s.SetAfter(func(time.Duration, func()) {
		t.Error("RetryLink unexpectedly scheduled lookupDelay via s.after")
	})

	s.RetryLink(url)
	l := s.Omni.Links[0]
	if l.State != LinkPending {
		t.Fatalf("after RetryLink: State = %v, want LinkPending", l.State)
	}
	if l.Err != "" || l.ErrCode != "" {
		t.Fatalf("after RetryLink: Err=%q ErrCode=%q, want both empty", l.Err, l.ErrCode)
	}

	// Editing unrelated text must not detach an in-flight retry.
	s.SetOmniText("  " + url)
	close(gate)
	if s.Omni.Links[0] != l {
		t.Fatal("editing the field replaced the in-flight retry")
	}
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].State == LinkReady
	})
	if got := calls.Load(); got != 2 {
		t.Fatalf("Lookup calls = %d, want 2", got)
	}
	if got := s.Omni.Links[0].Lookup.Title; got != "Retried Song" {
		t.Fatalf("resolved title = %q, want %q", got, "Retried Song")
	}
}

func TestOmniLookupRecordsCatalogNotFoundVsTransientErrorCodes(t *testing.T) {
	t.Parallel()
	const (
		notFoundURL = "https://music.apple.com/us/album/missing/404"
		rateURL     = "https://music.apple.com/us/album/throttled/429"
	)

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/lookup" {
			var req struct {
				URL string `json:"url"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			w.Header().Set("Content-Type", "application/json")
			if req.URL == notFoundURL {
				w.WriteHeader(http.StatusNotFound)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"error": map[string]any{
						"code":    "catalog_not_found",
						"message": "read Apple Music catalog: not found",
					},
				})
				return
			}
			w.WriteHeader(http.StatusTooManyRequests)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"code":    "upstream_rate_limited",
					"message": "read Apple Music catalog: rate limited",
				},
			})
			return
		}
		http.NotFound(w, r)
	})

	s, settle := live(t, h)
	s.SetOmniText(notFoundURL + "\n" + rateURL)
	settle(func() bool {
		return len(s.Omni.Links) == 2 &&
			s.Omni.Links[0].State == LinkFailed &&
			s.Omni.Links[1].State == LinkFailed
	})
	if got := s.Omni.Links[0].ErrCode; got != "catalog_not_found" {
		t.Errorf("404 link ErrCode = %q, want catalog_not_found", got)
	}
	if got := s.Omni.Links[1].ErrCode; got != "upstream_rate_limited" {
		t.Errorf("429 link ErrCode = %q, want upstream_rate_limited", got)
	}

	// Removing the other card must not implicitly retry a URL still in the field.
	s.SetOmniText(rateURL)
	if len(s.Omni.Links) != 1 || s.Omni.Links[0].State != LinkFailed || s.Omni.Links[0].ErrCode != "upstream_rate_limited" {
		t.Fatal("removing a sibling discarded the remaining card's rate limit error")
	}
}
