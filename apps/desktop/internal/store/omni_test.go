package store

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
	"amdl/internal/domain"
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

func TestSubmitDirectBuffersUntilConnectAndPreservesOmniText(t *testing.T) {
	t.Parallel()
	const shareURL = "https://music.apple.com/cn/album/test/1490256978"

	var received []string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			var req domain.DownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			received = append(received, req.URLs...)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusAccepted)
			_ = json.NewEncoder(w).Encode(domain.BatchSubmitResponse{
				Accepted: 1,
				Results: []domain.SubmitResult{{
					URL:    shareURL,
					Status: domain.SubmitAccepted,
					Job: &domain.Job{
						ID:         "job-share-1",
						Title:      "Test Album",
						ArtistName: "Test Artist",
						Status:     domain.JobQueued,
					},
				}},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"jobs":[],"counts":{}}`))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	})

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	s.SetOmniText("draft search query")

	var gotRes domain.BatchSubmitResponse
	var gotErr error
	done := false
	s.SubmitDirect([]string{shareURL}, func(res domain.BatchSubmitResponse, err error) {
		gotRes, gotErr, done = res, err, true
	})

	if len(s.pendingDirectSubmits) != 1 {
		t.Fatalf("pendingDirectSubmits = %d, want 1 before Connect", len(s.pendingDirectSubmits))
	}

	s.Connect(testkit.Serve(t, h))
	t.Cleanup(s.Close)

	th.Until(func() bool { return done })
	if gotErr != nil || gotRes.Accepted != 1 {
		t.Fatalf("got (%+v, %v), want Accepted=1 without err", gotRes, gotErr)
	}
	if !slices.Equal(received, []string{shareURL}) {
		t.Fatalf("backend received %v, want [%s]", received, shareURL)
	}
	if s.Omni.Text != "draft search query" {
		t.Fatalf("Omni.Text = %q, want preserved %q", s.Omni.Text, "draft search query")
	}
	if s.Job("job-share-1") == nil {
		t.Fatal("submitted job was not upserted into store")
	}
}

func TestFailPendingDirectSubmitsNotifiesOnBootFailure(t *testing.T) {
	t.Parallel()
	s := New(func(fn func()) { fn() }, nil)
	var gotErr error
	s.SubmitDirect([]string{"https://music.apple.com/us/album/x/1"}, func(_ domain.BatchSubmitResponse, err error) {
		gotErr = err
	})
	want := errors.New("backend failed to start")
	s.FailPendingDirectSubmits(want)
	if !errors.Is(gotErr, want) {
		t.Fatalf("callback err = %v, want %v", gotErr, want)
	}
	if len(s.pendingDirectSubmits) != 0 {
		t.Fatalf("pendingDirectSubmits = %d, want 0 after FailPendingDirectSubmits", len(s.pendingDirectSubmits))
	}
}

func TestOmniSubmitPreservesEditsPrunesTakenAndRetries(t *testing.T) {
	t.Parallel()
	const (
		linkA, linkB      = "https://music.apple.com/us/album/a/1001", "https://music.apple.com/us/album/b/1002"
		goodURL, refURL   = "https://music.apple.com/us/album/g/1", "https://music.apple.com/us/album/r/2"
		failURL, pendURL  = "https://music.apple.com/us/album/f/3", "https://music.apple.com/us/album/p/4"
		unsupURL, heldURL = "https://music.apple.com/us/curator/c/5", "https://music.apple.com/us/album/h/6"
	)
	urlsOf := func(ls []*Link) []string {
		out := make([]string, len(ls))
		for i, l := range ls {
			out[i] = l.URL
		}
		return out
	}
	readyLink := func(u, id string) *Link {
		return &Link{URL: u, State: LinkReady, Lookup: client.Lookup{Type: "album", ID: id, Title: id, TrackCount: 5, Storefront: "us"}}
	}

	// in-flight edits survive completion and duplicate Submit() is ignored.
	for _, tc := range []struct {
		name, edit, wantText string
		wantLinks            []string
	}{
		{"replace-search", "yorushika", "yorushika", nil},
		{"replace-link", linkB, linkB, []string{linkB}},
		{"append-link", linkA + "\n" + linkB, linkB, []string{linkB}},
		{"append-search", linkA + "\nyorushika", "yorushika", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			started, gate := make(chan struct{}, 1), make(chan struct{})
			var posts atomic.Int32
			s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /api/v1/lookup":
					testkit.Reply(w, http.StatusOK, client.Lookup{Type: "album", ID: "1002", Title: "B", TrackCount: 6, Storefront: "us"})
				case "POST /api/v1/downloads":
					posts.Add(1)
					var req domain.DownloadRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					select {
					case started <- struct{}{}:
					default:
					}
					<-gate
					testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: 1, Results: []domain.SubmitResult{{URL: req.URLs[0], Status: domain.SubmitAccepted}}})
				default:
					http.NotFound(w, r)
				}
			}))
			s.Omni.Text, s.Omni.Links = linkA, []*Link{readyLink(linkA, "1001")}
			s.Submit()
			s.Submit()
			select {
			case <-started:
			case <-time.After(testkit.Stall):
				close(gate)
				t.Fatal("download request never arrived")
			}
			s.SetOmniText(tc.edit)
			close(gate)
			settle(func() bool { return !s.Omni.Submitting })
			if posts.Load() != 1 || s.Omni.Text != tc.wantText || s.Omni.Result != nil || !slices.Equal(urlsOf(s.Omni.Links), tc.wantLinks) {
				t.Fatalf("posts=%d text=%q links=%v result=%+v", posts.Load(), s.Omni.Text, urlsOf(s.Omni.Links), s.Omni.Result)
			}
		})
	}

	// partial submit prunes only taken links, keeps others intact, retries cleanly.
	t.Run("partial-taken-and-retry", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var batches [][]string
		var step atomic.Int32
		s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "POST /api/v1/lookup":
				testkit.Reply(w, http.StatusOK, client.Lookup{Type: "album", ID: "3", Title: "Recovered", TrackCount: 7, Storefront: "us"})
			case "POST /api/v1/downloads":
				var req domain.DownloadRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				batches = append(batches, slices.Clone(req.URLs))
				mu.Unlock()
				switch step.Add(1) {
				case 1:
					testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
						Accepted: 1, Rejected: 1,
						Results: []domain.SubmitResult{
							{URL: goodURL, Status: domain.SubmitAccepted},
							{URL: refURL, Status: domain.SubmitQueueFull, Error: &domain.SubmitError{Code: domain.SubmitCodeQueueFull, Message: "full"}},
						},
					})
				case 2:
					testkit.Fail(w, http.StatusBadGateway, "upstream_error", "temporary failure")
				default:
					res := domain.BatchSubmitResponse{Accepted: len(req.URLs)}
					for _, u := range req.URLs {
						res.Results = append(res.Results, domain.SubmitResult{URL: u, Status: domain.SubmitAccepted})
					}
					testkit.Reply(w, http.StatusAccepted, res)
				}
			default:
				http.NotFound(w, r)
			}
		}))
		failL, pendL, heldL := &Link{URL: failURL, State: LinkFailed, ErrCode: "upstream_timeout"}, &Link{URL: pendURL, State: LinkPending}, readyLink(heldURL, "6")
		heldL.Lookup.Resource = &domain.ResourceMark{Kind: domain.ResourceAlbum, ID: "6", State: domain.RecordComplete, TracksDone: 5, TracksWanted: 5, WantedAll: true}
		s.Omni.Text = strings.Join([]string{goodURL, refURL, failURL, pendURL, unsupURL, heldURL}, "\n")
		s.Omni.Links = []*Link{readyLink(goodURL, "1"), readyLink(refURL, "2"), failL, pendL, {URL: unsupURL, State: LinkUnsupported}, heldL}
		s.Submit()
		settle(func() bool { return !s.Omni.Submitting })
		if !slices.Equal(urlsOf(s.Omni.Links), []string{refURL, failURL, pendURL, unsupURL, heldURL}) || s.Omni.Links[1] != failL || s.Omni.Links[2] != pendL || s.Omni.Result == nil {
			t.Fatalf("after partial: links=%v result=%+v", urlsOf(s.Omni.Links), s.Omni.Result)
		}
		s.RetryLink(failURL)
		settle(func() bool { return failL.State == LinkReady })
		s.SetOmniText(refURL + "\n" + failURL)
		s.Submit()
		settle(func() bool { return !s.Omni.Submitting })
		if len(s.Omni.Links) != 2 {
			t.Fatalf("after 502: links=%d", len(s.Omni.Links))
		}
		s.Submit()
		settle(func() bool { return !s.Omni.Submitting })
		mu.Lock()
		defer mu.Unlock()
		if s.Omni.Text != "" || len(s.Omni.Links) != 0 || s.Omni.Result != nil || len(batches) != 3 || !slices.Equal(batches[2], []string{refURL, failURL}) {
			t.Fatalf("final: text=%q links=%d batches=%v", s.Omni.Text, len(s.Omni.Links), batches)
		}
	})
}
