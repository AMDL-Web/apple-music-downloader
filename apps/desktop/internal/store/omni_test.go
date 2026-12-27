package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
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

	// Structured Results with Rejected==0 still prune only r.Taken() URLs, canonicalize
	// ISRC echoes, and keep unstructured minimal-stub fallback (e.g. fakeAmdl) working.
	t.Run("taken-url-matching-and-canonical-isrc", func(t *testing.T) {
		t.Parallel()
		const (
			isrcRaw = "isrc:us-ug1-19-01472"
			isrcCan = "isrc:USUG11901472"
		)
		if taken := takenSubmitURLs([]string{goodURL, refURL}, domain.BatchSubmitResponse{
			Accepted: 1, Rejected: 0,
			Results: []domain.SubmitResult{
				{URL: goodURL, Status: domain.SubmitAccepted},
				{URL: refURL, Status: domain.SubmitInvalid},
			},
		}, nil); !taken[goodURL] || taken[refURL] {
			t.Fatalf("structured Results removed untaken URL: %v", taken)
		}
		if taken := takenSubmitURLs([]string{isrcCan, refURL}, domain.BatchSubmitResponse{
			Accepted: 1, Rejected: 1,
			Results: []domain.SubmitResult{
				{URL: " " + isrcRaw + " ", Status: domain.SubmitAccepted},
				{URL: refURL, Status: domain.SubmitQueueFull, Error: &domain.SubmitError{Code: domain.SubmitCodeQueueFull}},
			},
		}, nil); !taken[isrcCan] || taken[refURL] {
			t.Fatalf("canonical ISRC taken=%v", taken)
		}
		if !hasRefusedLink([]*Link{{URL: isrcCan}}, domain.BatchSubmitResponse{
			Rejected: 1,
			Results:  []domain.SubmitResult{{URL: " " + isrcRaw + " ", Error: &domain.SubmitError{Code: domain.SubmitCodeQueueFull}}},
		}) {
			t.Fatal("hasRefusedLink missed canonicalized ISRC refusal")
		}
		if taken := takenSubmitURLs([]string{goodURL}, domain.BatchSubmitResponse{
			Accepted: 1,
			Results:  []domain.SubmitResult{{Job: &domain.Job{ID: "j1", Status: domain.JobQueued}}},
		}, nil); !taken[goodURL] {
			t.Fatalf("unstructured fallback failed: %v", taken)
		}
	})
}

func TestColdStartStaleSnapshotPreservesSubmittedJobWithoutCreatingGhosts(t *testing.T) {
	t.Parallel()
	const (
		shareURL = "https://music.apple.com/cn/album/share/1490256978"
		omniURL  = "https://music.apple.com/us/album/omni/1002"
		liveURL  = "https://music.apple.com/us/album/live/1003"
	)
	shareJob := domain.Job{ID: "job-share-1", Input: shareURL, Status: domain.JobQueued}
	omniJob := domain.Job{ID: "job-omni-1", Input: omniURL, Status: domain.JobQueued}
	liveJob := domain.Job{ID: "job-live-1", Input: liveURL, Status: domain.JobQueued}
	resetJob := domain.Job{ID: "reset", Status: domain.JobRunning}

	getStarted, getGate := make(chan struct{}, 1), make(chan struct{})
	sseStarted, sseGate := make(chan struct{}, 1), make(chan struct{})
	var closeGet, closeSSE sync.Once
	var getN atomic.Int32
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads":
			if getN.Add(1) == 1 {
				select {
				case getStarted <- struct{}{}:
				default:
				}
				<-getGate
			}
			testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/"+shareJob.ID:
			testkit.Reply(w, http.StatusOK, client.DownloadDetail{Job: shareJob})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/"+resetJob.ID:
			testkit.Reply(w, http.StatusOK, client.DownloadDetail{Job: resetJob})
		case r.Method == http.MethodGet && (r.URL.Path == "/api/v1/downloads/"+shareJob.ID+"/events" || r.URL.Path == "/api/v1/downloads/"+resetJob.ID+"/events"):
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			select {
			case sseStarted <- struct{}{}:
			default:
			}
			<-sseGate
			raw, _ := json.Marshal(domain.DownloadFeedMessage{
				Type: "download_upserted", EventID: 11, Job: &shareJob,
				StatusCounts: domain.JobStatusCounts{Queued: 3, Running: 1, Total: 4},
			})
			_, _ = fmt.Fprintf(w, "id: 11\nevent: download_upserted\ndata: %s\n\n", raw)
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			<-r.Context().Done()
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/library/albums/123/download":
			testkit.Reply(w, http.StatusAccepted, client.RunAnswer{Job: &domain.Job{ID: "record", Status: domain.JobQueued}})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/library/albums/456/reset":
			testkit.Reply(w, http.StatusOK, client.RunAnswer{Job: &resetJob})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads":
			var req domain.DownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			j := shareJob
			switch req.URLs[0] {
			case omniURL:
				j = omniJob
			case liveURL:
				j = liveJob
			}
			testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
				Accepted: 1, Results: []domain.SubmitResult{{URL: req.URLs[0], Status: domain.SubmitAccepted, Job: &j}},
			})
		default:
			http.NotFound(w, r)
		}
	})

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	directDone := false
	s.SubmitDirect([]string{shareURL}, func(res domain.BatchSubmitResponse, err error) {
		if err != nil || res.Accepted != 1 {
			t.Errorf("SubmitDirect = (%+v, %v)", res, err)
		}
		directDone = true
	})
	s.Connect(testkit.Serve(t, h))
	t.Cleanup(func() {
		s.Close()
		closeGet.Do(func() { close(getGate) })
		closeSSE.Do(func() { close(sseGate) })
	})

	testkit.Await(t, getStarted)
	th.Until(func() bool { return directDone })
	s.OpenDetail("job-share-1")

	// Also submit an early normal Omni link before initial GET completes.
	s.Omni.Text = omniURL
	s.Omni.Links = []*Link{{URL: omniURL, State: LinkReady, Lookup: client.Lookup{Type: "album", ID: "1002", TrackCount: 3}}}
	s.Submit()
	th.Until(func() bool { return !s.Omni.Submitting && s.Job("job-omni-1") != nil })

	// Release stale GET while SSE is gated: both jobs, DetailID, and counts survive.
	s.DownloadRecord(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "123"}, "resume")
	s.Reset(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "456"}, nil, nil, "again")
	th.Until(func() bool { return s.Job("record") != nil && s.Job("reset") != nil })
	closeGet.Do(func() { close(getGate) })
	testkit.Await(t, sseStarted)
	th.Until(func() bool { return s.snapshotIn })
	for _, id := range []string{shareJob.ID, omniJob.ID, "record", "reset"} {
		if s.Job(id) == nil {
			t.Errorf("stale snapshot discarded accepted job %q", id)
		}
	}
	if s.DetailID != shareJob.ID || s.Count(TabActive) != 4 || s.Counts.Total != 4 {
		t.Fatalf("stale snapshot: detail=%q counts=%+v", s.DetailID, s.Counts)
	}

	// Release SSE replay, reach Live, then verify authoritative deletions never leave ghosts.
	closeSSE.Do(func() { close(sseGate) })
	th.Until(func() bool { return s.Conn.Phase == client.Live })
	s.Omni.Text = liveURL
	s.Omni.Links = []*Link{{URL: liveURL, State: LinkReady, Lookup: client.Lookup{Type: "album", ID: "1003", TrackCount: 3}}}
	s.Submit()
	th.Until(func() bool { return !s.Omni.Submitting && s.Job("job-live-1") != nil })
	s.ApplySnapshot(client.DownloadList{EventCursor: 20})
	if len(s.Jobs) != 0 || s.Job("job-share-1") != nil || s.Job("job-omni-1") != nil || s.Job("job-live-1") != nil {
		t.Fatalf("authoritative snapshot left ghost jobs: %d", len(s.Jobs))
	}

	// Negative anti-ghost checks: explicit download_deleted and Offline transition before stale GET.
	s.setConn(client.ConnState{Phase: client.Connecting})
	delDone := false
	s.SubmitDirect([]string{shareURL}, func(_ domain.BatchSubmitResponse, _ error) { delDone = true })
	th.Until(func() bool { return delDone && s.Job(shareJob.ID) != nil })
	s.ApplyMessage(domain.DownloadFeedMessage{Type: "download_deleted", JobID: shareJob.ID})
	s.ApplySnapshot(client.DownloadList{EventCursor: 21})
	if s.Job(shareJob.ID) != nil {
		t.Fatal("deleted job resurrected by ApplySnapshot")
	}
	s.setConn(client.ConnState{Phase: client.Live})
	s.setConn(client.ConnState{Phase: client.Connecting})
	offDone := false
	s.SubmitDirect([]string{omniURL}, func(_ domain.BatchSubmitResponse, _ error) { offDone = true })
	th.Until(func() bool { return offDone && s.Job(omniJob.ID) != nil })
	s.setConn(client.ConnState{Phase: client.Offline})
	s.ApplySnapshot(client.DownloadList{EventCursor: 22})
	if s.Job(omniJob.ID) != nil {
		t.Fatal("job from prior offline cycle resurrected by later authoritative ApplySnapshot")
	}
}

func TestSubmitDirectOfflineConnectNilOverflowAndReconnectIsolation(t *testing.T) {
	t.Parallel()
	const shareURL = "https://music.apple.com/us/album/share/2001"

	t.Run("offline-fails-promptly", func(t *testing.T) {
		t.Parallel()
		h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		})
		th := testkit.NewThread(t)
		s := New(th.Post, nil)
		s.SetAfter(testkit.Soon)
		var gotErr error
		done := false
		s.SubmitDirect([]string{shareURL}, func(_ domain.BatchSubmitResponse, err error) { gotErr, done = err, true })
		s.Connect(testkit.Serve(t, h))
		t.Cleanup(s.Close)
		th.Until(func() bool { return done })
		if gotErr == nil {
			t.Fatal("expected error from 503 backend")
		}
	})

	t.Run("connect-nil-preserves-cold-buffer-and-overflow-notifies", func(t *testing.T) {
		t.Parallel()
		s := New(func(fn func()) { fn() }, nil)
		s.SetOmniText("draft query")
		var evictedErr error
		s.SubmitDirect([]string{"https://music.apple.com/us/album/a/0"}, func(_ domain.BatchSubmitResponse, err error) {
			evictedErr = err
		})
		for i := 1; i <= maxPendingDirectSubmits; i++ {
			s.SubmitDirect([]string{fmt.Sprintf("https://music.apple.com/us/album/a/%d", i)}, nil)
		}
		if evictedErr == nil {
			t.Fatal("overflow eviction dropped callback without error")
		}
		s.Connect(nil)
		if len(s.pendingDirectSubmits) != maxPendingDirectSubmits || s.Omni.Text != "draft query" {
			t.Fatalf("Connect(nil) while disconnected dropped state: pending=%d text=%q", len(s.pendingDirectSubmits), s.Omni.Text)
		}
		s.Close()
		if len(s.pendingDirectSubmits) != 0 || s.Omni.Text != "" {
			t.Fatal("Close retained pending submissions or text")
		}
	})

	t.Run("stale-post-across-reconnect-isolated", func(t *testing.T) {
		t.Parallel()
		c1Started, c1Gate := make(chan struct{}, 1), make(chan struct{})
		var closeC1 sync.Once
		h1 := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "POST /api/v1/downloads":
				select {
				case c1Started <- struct{}{}:
				default:
				}
				<-c1Gate
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
					Accepted: 1, Results: []domain.SubmitResult{{URL: shareURL, Status: domain.SubmitAccepted, Job: &domain.Job{ID: "job-c1", Status: domain.JobQueued}}},
				})
			case "GET /api/v1/downloads":
				testkit.Reply(w, http.StatusOK, client.DownloadList{})
			case "GET /api/v1/downloads/events":
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				<-r.Context().Done()
			default:
				http.NotFound(w, r)
			}
		})
		h2 := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/downloads":
				testkit.Reply(w, http.StatusOK, client.DownloadList{
					Downloads:    []domain.Job{{ID: "job-c2", Status: domain.JobQueued}},
					StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
				})
			case "GET /api/v1/downloads/events":
				w.Header().Set("Content-Type", "text/event-stream")
				w.WriteHeader(http.StatusOK)
				<-r.Context().Done()
			default:
				http.NotFound(w, r)
			}
		})
		th := testkit.NewThread(t)
		s := New(th.Post, nil)
		s.SetAfter(testkit.Soon)
		s.Connect(testkit.Serve(t, h1))
		t.Cleanup(func() {
			s.Close()
			closeC1.Do(func() { close(c1Gate) })
		})
		s.SubmitDirect([]string{shareURL}, nil)
		testkit.Await(t, c1Started)
		s.Connect(testkit.Serve(t, h2))
		closeC1.Do(func() { close(c1Gate) })
		th.Until(func() bool { return s.snapshotIn && s.Job("job-c2") != nil })
		th.Drain()
		if s.Job("job-c1") != nil {
			t.Fatal("stale job from c1 leaked into c2 store")
		}
	})
}

func TestFeedRetrySnapshotPreservesSubmitAndRespectsAuthority(t *testing.T) {
	t.Parallel()
	const (
		keepURL = "https://music.apple.com/us/album/retry-keep/3001"
		listURL = "https://music.apple.com/us/album/retry-list/3003"
		sameURL = "https://music.apple.com/us/album/retry-same/3002"
	)

	var getCalls, sseCalls atomic.Int32
	secondGetStarted := make(chan struct{}, 1)
	secondGetGate := make(chan struct{})
	var closeSecondGet sync.Once

	hA := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/downloads":
			switch getCalls.Add(1) {
			case 1:
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
			case 2:
				select {
				case secondGetStarted <- struct{}{}:
				default:
				}
				<-secondGetGate
				testkit.Reply(w, http.StatusOK, client.DownloadList{
					EventCursor: 2,
					Downloads: []domain.Job{{
						ID:     "job-same-id",
						Status: domain.JobRunning,
						Title:  "Authoritative Run",
					}},
					StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
				})
			default:
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 2})
			}
		case "GET /api/v1/downloads/events":
			if sseCalls.Add(1) == 1 {
				// Reject cursor before Live so FollowFeed stays in Connecting
				// and fetches a fresh snapshot.
				testkit.Fail(w, http.StatusGone, "cursor_expired", "cursor expired")
				return
			}
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		case "POST /api/v1/downloads":
			var req struct {
				URLs []string `json:"urls"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			var results []domain.SubmitResult
			for _, u := range req.URLs {
				switch u {
				case keepURL:
					j := domain.Job{ID: "job-retry-keep", Status: domain.JobQueued, Title: "Submitted During Retry"}
					results = append(results, domain.SubmitResult{URL: u, Status: domain.SubmitAccepted, Job: &j})
				case listURL:
					j := domain.Job{ID: "job-retry-list", Status: domain.JobQueued, Title: "Queued Without Detail"}
					results = append(results, domain.SubmitResult{URL: u, Status: domain.SubmitAccepted, Job: &j})
				case sameURL:
					j := domain.Job{ID: "job-same-id", Status: domain.JobQueued, Title: "Optimistic Copy"}
					results = append(results, domain.SubmitResult{URL: u, Status: domain.SubmitAccepted, Job: &j})
				}
			}
			testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: len(results), Results: results})
		case "GET /api/v1/downloads/job-retry-keep":
			testkit.Reply(w, http.StatusOK, client.DownloadDetail{
				Job: domain.Job{ID: "job-retry-keep", Status: domain.JobQueued, Title: "Submitted During Retry"},
			})
		case "GET /api/v1/downloads/job-same-id":
			testkit.Reply(w, http.StatusOK, client.DownloadDetail{
				Job: domain.Job{ID: "job-same-id", Status: domain.JobRunning, Title: "Authoritative Run"},
			})
		case "GET /api/v1/downloads/job-retry-keep/events", "GET /api/v1/downloads/job-same-id/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	})

	hB := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/downloads":
			testkit.Reply(w, http.StatusOK, client.DownloadList{
				EventCursor:  1,
				Downloads:    []domain.Job{{ID: "job-server-b", Status: domain.JobQueued}},
				StatusCounts: domain.JobStatusCounts{Queued: 1, Total: 1},
			})
		case "GET /api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	})

	th := testkit.NewThread(t)
	s := New(th.Post, nil)
	s.SetAfter(testkit.Soon)
	cA := testkit.Serve(t, hA)
	cB := testkit.Serve(t, hB)
	s.Connect(cA)
	t.Cleanup(func() {
		s.Close()
		closeSecondGet.Do(func() { close(secondGetGate) })
	})

	// Wait until initial snapshot applied (submittedBeforeSnap == nil), 410 retried
	// while still Connecting, and the replacement GET /downloads is in flight.
	testkit.Await(t, secondGetStarted)
	th.Drain()

	subDone := false
	s.SubmitDirect([]string{keepURL, listURL, sameURL}, func(_ domain.BatchSubmitResponse, err error) {
		if err != nil {
			t.Errorf("SubmitDirect during retry: %v", err)
		}
		subDone = true
	})
	th.Until(func() bool {
		return subDone && s.Job("job-retry-keep") != nil && s.Job("job-retry-list") != nil && s.Job("job-same-id") != nil
	})
	s.OpenDetail("job-retry-keep")

	// Release stale replacement snapshot and reach Live.
	closeSecondGet.Do(func() { close(secondGetGate) })
	th.Until(func() bool { return s.Conn.Phase == client.Live })

	if s.Job("job-retry-list") == nil || s.Job("job-retry-keep") == nil || s.DetailID != "job-retry-keep" {
		t.Fatalf("retry snapshot dropped concurrent submit: list=%v keep=%v detail=%q",
			s.Job("job-retry-list") != nil, s.Job("job-retry-keep") != nil, s.DetailID)
	}
	same := s.Job("job-same-id")
	if same == nil || same.Status != domain.JobRunning || same.Title != "Authoritative Run" {
		t.Fatalf("same-ID job did not take authoritative snapshot state: %+v", same)
	}

	// A later authoritative snapshot must not be overridden persistently.
	s.ApplySnapshot(client.DownloadList{EventCursor: 3})
	if len(s.Jobs) != 0 || s.Job("job-retry-list") != nil || s.Job("job-retry-keep") != nil || s.Job("job-same-id") != nil {
		t.Fatalf("later authoritative snapshot left stale jobs: %d", len(s.Jobs))
	}

	// Switching servers drops all jobs from server A.
	reSub := false
	s.SubmitDirect([]string{listURL}, func(_ domain.BatchSubmitResponse, _ error) { reSub = true })
	th.Until(func() bool { return reSub && s.Job("job-retry-list") != nil })
	s.Connect(cB)
	th.Until(func() bool { return s.snapshotIn && s.Job("job-server-b") != nil })
	if s.Job("job-retry-list") != nil {
		t.Fatal("server A job survived switch to server B")
	}
}

func TestArtistShelvesRecoverAfterCursorResetWhileInFlight(t *testing.T) {
	t.Parallel()
	const artistURL = "https://music.apple.com/us/artist/recovery-artist/888"

	firstStarted := make(chan struct{}, 1)
	releaseFirst := make(chan struct{})
	var closeFirst sync.Once
	t.Cleanup(func() { closeFirst.Do(func() { close(releaseFirst) }) })
	var shelfCalls atomic.Int32

	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/downloads":
			testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
		case "POST /api/v1/lookup":
			testkit.Reply(w, http.StatusOK, client.Lookup{
				Type: "artist", ID: "888", Title: "Recovery Artist", ArtistName: "Recovery Artist", Storefront: "us",
			})
		case "GET /api/v1/artists/888/albums":
			n := shelfCalls.Add(1)
			if n == 1 {
				select {
				case firstStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseFirst:
				case <-r.Context().Done():
					return
				}
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront: "us", Include: domain.ArtistIncludeAll, PrimaryTotal: 3, PrimaryTrackCount: 30,
				Artist: client.SearchHit{Type: "artist", ID: "888", Name: "Recovery Artist"},
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 2, TrackCount: 24},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1, TrackCount: 6},
				},
				ReleaseGroups: []client.ArtistReleaseGroup{
					{Shelves: []string{domain.ArtistIncludeAlbums}, Count: 2, TrackCount: 24},
					{Shelves: []string{domain.ArtistIncludeSingles}, Count: 1, TrackCount: 6},
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	settle(func() bool { return s.Loaded })

	s.SetOmniText(artistURL)
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].State == LinkReady && s.Omni.Links[0].shelvesLoading
	})
	testkit.Await(t, firstStarted)

	// Trigger confirmed DB replacement (CursorReset) while the first shelf GET is blocked.
	s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)
	closeFirst.Do(func() { close(releaseFirst) })
	// Also ensure manual requeue is safe and idempotent.
	s.requeuePendingLinks()

	settle(func() bool {
		return len(s.Omni.Links) == 1 &&
			!s.Omni.Links[0].shelvesLoading &&
			s.Omni.Links[0].shelvesLoaded &&
			len(s.Omni.Links[0].ArtistSections) == 2
	})
	if shelfCalls.Load() < 2 {
		t.Fatalf("artist shelf GET calls = %d, want >= 2 (retry after CursorReset)", shelfCalls.Load())
	}
	rel, trk, mv := s.Omni.Links[0].ArtistSelectedCounts()
	if rel != 3 || trk != 30 || mv != 0 {
		t.Fatalf("recovered counts = (%d, %d, %d), want (3, 30, 0)", rel, trk, mv)
	}
}

func TestSubmitMultiGroupAbortsRemainingPostsAfterCursorReset(t *testing.T) {
	t.Parallel()
	const (
		artistA = "https://music.apple.com/us/artist/alpha/101"
		artistB = "https://music.apple.com/us/artist/beta/102"
	)

	// Repeat 8 times to match Astra's 8/8 reproduction probe.
	for iter := range 8 {
		t.Run(fmt.Sprintf("iter-%d", iter), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				firstStarted := make(chan struct{}, 1)
				releaseFirst := make(chan struct{})
				var closeFirst sync.Once

				var singlesPosts atomic.Int32
				var totalPosts atomic.Int32
				s, th := liveInProc(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.Method + " " + r.URL.Path {
					case "GET /api/v1/downloads":
						testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 10})
					case "POST /api/v1/downloads":
						var req domain.DownloadRequest
						_ = json.NewDecoder(r.Body).Decode(&req)
						n := totalPosts.Add(1)
						if req.Include == domain.ArtistIncludeSingles {
							singlesPosts.Add(1)
						}
						if n == 1 {
							select {
							case firstStarted <- struct{}{}:
							default:
							}
							select {
							case <-releaseFirst:
							case <-r.Context().Done():
								return
							}
						}
						testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
							Accepted: len(req.URLs),
							Results:  []domain.SubmitResult{{URL: req.URLs[0], Status: domain.SubmitPending}},
						})
					default:
						http.NotFound(w, r)
					}
				}))
				t.Cleanup(func() { closeFirst.Do(func() { close(releaseFirst) }) })
				th.Until(func() bool { return s.Loaded })

				linkA := &Link{
					URL:   artistA,
					State: LinkReady,
					Lookup: client.Lookup{
						Type: "artist", ID: "101", Title: "Alpha", Storefront: "us",
					},
				}
				linkA.InitArtistShelves([]client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1, TrackCount: 2},
				}, 2, 12)
				linkA.ToggleArtistShelf(domain.ArtistIncludeSingles) // albums only

				linkB := &Link{
					URL:   artistB,
					State: LinkReady,
					Lookup: client.Lookup{
						Type: "artist", ID: "102", Title: "Beta", Storefront: "us",
					},
				}
				linkB.InitArtistShelves([]client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1, TrackCount: 2},
				}, 2, 12)
				linkB.ToggleArtistShelf(domain.ArtistIncludeAlbums) // singles only

				s.Omni.Text = artistA + "\n" + artistB
				s.Omni.Links = []*Link{linkA, linkB}

				s.Submit()
				testkit.Await(t, firstStarted)

				// Trigger confirmed DB replacement while group 1 POST is in flight.
				s.applySnapshot(client.DownloadList{EventCursor: 1}, true, true)
				if s.Omni.Submitting {
					t.Fatal("Omni.Submitting stayed true after CursorReset")
				}

				// Release group 1 POST and wait for any stray goroutine work to settle;
				// group 2 (include=singles) must NEVER be sent to the new DB.
				closeFirst.Do(func() { close(releaseFirst) })
				synctest.Wait()
				th.Drain()
				synctest.Wait()
				if got := singlesPosts.Load(); got != 0 {
					t.Fatalf("old submit loop leaked %d second-group POST(s) into new DB after CursorReset (totalPosts=%d)", got, totalPosts.Load())
				}
			})
		})
	}
}

func TestArtistShelvesWithoutReleaseGroupsDeduplicatesAll64Combinations(t *testing.T) {
	t.Parallel()
	const artistURL = "https://music.apple.com/us/artist/venn-artist/555"

	// Build 31 distinct albums covering EVERY non-empty subset of the 5 album
	// shelves, plus 2 music videos (6 selectable shelves = 64 combinations).
	shelves := domain.ArtistSectionIncludes
	type albumSpec struct {
		id     string
		mask   int
		tracks int
	}
	var allAlbums []albumSpec
	byShelf := make(map[string][]client.SearchHit, len(shelves))
	for mask := 1; mask < (1 << len(shelves)); mask++ {
		id := fmt.Sprintf("alb-%02d", mask)
		tracks := 10 + mask
		allAlbums = append(allAlbums, albumSpec{id: id, mask: mask, tracks: tracks})
		for i, sh := range shelves {
			if mask&(1<<i) != 0 {
				byShelf[sh] = append(byShelf[sh], client.SearchHit{
					Type: "album", ID: id, Name: "Album " + id, TrackCount: tracks, ReleaseKind: sh,
				})
			}
		}
	}
	// Primary shelves are bits 0..3 (albums, singles, live, compilations).
	const primaryMask = 0b01111
	primaryTotal := 0
	for _, a := range allAlbums {
		if a.mask&primaryMask != 0 {
			primaryTotal++
		}
	}
	// Legacy 7008f5fad sections omit track_count and release_groups completely.
	legacySections := make([]client.ArtistSection, 0, len(shelves)+1)
	for _, sh := range shelves {
		legacySections = append(legacySections, client.ArtistSection{
			ID: sh, Label: domain.ArtistSectionLabel(sh), Count: len(byShelf[sh]),
		})
	}
	legacySections = append(legacySections, client.ArtistSection{
		ID: domain.ArtistIncludeMusicVideos, Label: "Music Videos", Count: 2,
	})

	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/downloads":
			testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
		case "POST /api/v1/lookup":
			testkit.Reply(w, http.StatusOK, client.Lookup{
				Type: "artist", ID: "555", Title: "Venn Artist", ArtistName: "Venn Artist", Storefront: "us",
			})
		case "GET /api/v1/artists/555/albums":
			inc := r.URL.Query().Get("include")
			if inc == "" {
				inc = domain.ArtistIncludeAll
			}
			var items []client.SearchHit
			if inc == domain.ArtistIncludeAll {
				for _, a := range allAlbums {
					if a.mask&primaryMask != 0 {
						items = append(items, client.SearchHit{Type: "album", ID: a.id, TrackCount: a.tracks})
					}
				}
			} else {
				items = byShelf[inc]
			}
			// Simulate paging (limit=100 or limit=1).
			limit := 25
			if v := r.URL.Query().Get("limit"); v == "1" {
				limit = 1
			} else if v == "100" {
				limit = 100
			}
			nextOffset := 0
			if len(items) > limit {
				items = items[:limit]
				nextOffset = limit
			}
			// Deliberately omit release_groups and primary_track_count (legacy 7008f5fad format).
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront:   "us",
				Include:      inc,
				PrimaryTotal: primaryTotal,
				Sections:     legacySections,
				Albums:       client.HitGroup{Items: items, NextOffset: nextOffset},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	settle(func() bool { return s.Loaded })

	s.SetOmniText(artistURL)
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].shelvesLoaded && len(s.Omni.Links[0].ArtistSections) == 6
	})

	link := s.Omni.Links[0]
	// Verify EVERY SINGLE ONE of the 64 checkbox combinations (bits 0..4 album shelves, bit 5 MV).
	for combo := 0; combo < 64; combo++ {
		sel := make(map[string]bool, 6)
		for i, sh := range shelves {
			sel[sh] = (combo & (1 << i)) != 0
		}
		wantMV := 0
		if combo&(1<<5) != 0 {
			sel[domain.ArtistIncludeMusicVideos] = true
			wantMV = 2
		}
		link.SelectedShelves = sel

		wantRel, wantTrk := 0, 0
		albumMask := combo & 0b11111
		for _, a := range allAlbums {
			if a.mask&albumMask != 0 {
				wantRel++
				wantTrk += a.tracks
			}
		}
		gotRel, gotTrk, gotMV := link.ArtistSelectedCounts()
		if gotRel != wantRel || gotTrk != wantTrk || gotMV != wantMV {
			t.Fatalf("combo %06b: ArtistSelectedCounts() = (%d, %d, %d), want (%d, %d, %d)",
				combo, gotRel, gotTrk, gotMV, wantRel, wantTrk, wantMV)
		}
	}

	// Truncated fallback: without release_groups, partial primary subset is capped
	// conservatively at PrimaryTotal / PrimaryTrackCount instead of exceeding it.
	trunc := &Link{
		URL:    artistURL,
		State:  LinkReady,
		Lookup: client.Lookup{Type: "artist", ID: "555", Title: "Truncated"},
	}
	trunc.InitArtistShelves([]client.ArtistSection{
		{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 16, TrackCount: 300},
		{ID: domain.ArtistIncludeLive, Label: "Live", Count: 16, TrackCount: 300},
		{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 5, TrackCount: 10},
	}, 20, 350)
	trunc.ToggleArtistShelf(domain.ArtistIncludeSingles) // Albums + Live (sum=32/600 > 20/350)
	gotRel, gotTrk, _ := trunc.ArtistSelectedCounts()
	if gotRel > 20 || gotTrk > 350 {
		t.Fatalf("truncated fallback exceeded primary totals: got (%d, %d), want <= (20, 350)", gotRel, gotTrk)
	}
}

func TestSubmitPreservesMultiShelfArtistOnLegacyBackendWithoutSplittingOrBreakingMixedAlbum(t *testing.T) {
	t.Parallel()
	const (
		artistURL = "https://music.apple.com/us/artist/legacy-artist/707"
		albumURL  = "https://music.apple.com/us/album/mixed-album/808"
	)

	combos := []struct {
		name      string
		selection map[string]bool
	}{
		{
			name: "albums-and-music-videos",
			selection: map[string]bool{
				domain.ArtistIncludeAlbums:      true,
				domain.ArtistIncludeMusicVideos: true,
			},
		},
		{
			name: "albums-and-live",
			selection: map[string]bool{
				domain.ArtistIncludeAlbums: true,
				domain.ArtistIncludeLive:   true,
			},
		},
		{
			name: "all-primary-and-music-videos",
			selection: map[string]bool{
				domain.ArtistIncludeAlbums:       true,
				domain.ArtistIncludeSingles:      true,
				domain.ArtistIncludeLive:         true,
				domain.ArtistIncludeCompilations: true,
				domain.ArtistIncludeMusicVideos:  true,
			},
		},
	}

	for _, tc := range combos {
		t.Run("proactive/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var reqs []domain.DownloadRequest
			var artistPosts atomic.Int32
			var badRequests atomic.Int32

			s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/downloads":
					testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
				case "POST /api/v1/lookup":
					var body struct{ URL string }
					_ = json.NewDecoder(r.Body).Decode(&body)
					if body.URL == artistURL {
						testkit.Reply(w, http.StatusOK, client.Lookup{
							Type: "artist", ID: "707", Title: "Legacy Artist", Storefront: "us",
						})
						return
					}
					testkit.Reply(w, http.StatusOK, client.Lookup{
						Type: "album", ID: "808", Title: "Mixed Album", TrackCount: 10, Storefront: "us",
					})
				case "GET /api/v1/artists/707/albums":
					// Legacy 7008f5fad response: no release_groups, no track_count.
					testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
						Storefront: "us", Include: domain.ArtistIncludeAll, PrimaryTotal: 4,
						Sections: []client.ArtistSection{
							{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1},
							{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1},
							{ID: domain.ArtistIncludeLive, Label: "Live", Count: 1},
							{ID: domain.ArtistIncludeCompilations, Label: "Compilations", Count: 1},
							{ID: domain.ArtistIncludeMusicVideos, Label: "Music Videos", Count: 2},
						},
						Albums: client.HitGroup{Items: []client.SearchHit{{Type: "album", ID: "a1", TrackCount: 10}}},
					})
				case "POST /api/v1/downloads":
					var req domain.DownloadRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					for _, u := range req.URLs {
						if u == artistURL {
							artistPosts.Add(1)
						}
					}
					if strings.Contains(req.Include, ",") {
						badRequests.Add(1)
						testkit.Fail(w, http.StatusBadRequest, "invalid_request", "include must be single shelf")
						return
					}
					mu.Lock()
					reqs = append(reqs, req)
					mu.Unlock()
					results := make([]domain.SubmitResult, len(req.URLs))
					for i, u := range req.URLs {
						results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitAccepted}
					}
					testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
						Accepted: len(req.URLs), Results: results,
					})
				default:
					http.NotFound(w, r)
				}
			}))
			settle(func() bool { return s.Loaded })

			s.SetOmniText(artistURL + "\n" + albumURL)
			settle(func() bool {
				return len(s.Omni.Links) == 2 && s.Omni.Links[0].shelvesLoaded && s.Omni.Links[1].State == LinkReady
			})
			s.Omni.Links[0].SelectedShelves = tc.selection

			s.Submit()
			settle(func() bool { return !s.Omni.Submitting && len(s.Omni.Links) == 1 })

			// 1. ZERO artist POSTs (never splits into colliding single-shelf POSTs) and ZERO 400s.
			if artistPosts.Load() != 0 || badRequests.Load() != 0 {
				t.Fatalf("proactive legacy refusal leaked artist/bad POSTs: artistPosts=%d badRequests=%d",
					artistPosts.Load(), badRequests.Load())
			}
			// 2. Mixed album succeeded and was pruned; multi-shelf artist remains intact with explicit refusal.
			if s.Omni.Text != artistURL || len(s.Omni.Links) != 1 || s.Omni.Links[0].URL != artistURL {
				t.Fatalf("after legacy mixed submit: text=%q links=%+v, want only artistURL preserved", s.Omni.Text, s.Omni.Links)
			}
			if s.Omni.Result == nil || s.Omni.Result.Rejected != 1 || len(s.Omni.Result.Results) < 2 {
				t.Fatalf("missing structured refusal on Omni.Result: %+v", s.Omni.Result)
			}
			// 3. Switching artist to a legacy-native single shelf succeeds cleanly in 1 POST.
			s.Omni.Links[0].SelectedShelves = map[string]bool{domain.ArtistIncludeAlbums: true}
			s.Submit()
			settle(func() bool { return !s.Omni.Submitting && len(s.Omni.Links) == 0 })
			if artistPosts.Load() != 1 {
				t.Fatalf("single-shelf legacy artist submit posts = %d, want 1", artistPosts.Load())
			}
		})
	}

	t.Run("reactive-400-preserves-artist-without-splitting", func(t *testing.T) {
		t.Parallel()
		var artistPosts atomic.Int32
		var albumPosts atomic.Int32

		s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/downloads":
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
			case "POST /api/v1/downloads":
				var req domain.DownloadRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				for _, u := range req.URLs {
					if u == artistURL {
						artistPosts.Add(1)
					}
					if u == albumURL {
						albumPosts.Add(1)
					}
				}
				if strings.Contains(req.Include, ",") {
					testkit.Fail(w, http.StatusBadRequest, "invalid_request", "include must be single shelf")
					return
				}
				results := make([]domain.SubmitResult, len(req.URLs))
				for i, u := range req.URLs {
					results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitAccepted}
				}
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
					Accepted: len(req.URLs), Results: results,
				})
			default:
				http.NotFound(w, r)
			}
		}))
		settle(func() bool { return s.Loaded })

		ar := &Link{
			URL:    artistURL,
			State:  LinkReady,
			Lookup: client.Lookup{Type: "artist", ID: "707", Title: "Legacy Artist", Storefront: "us"},
		}
		ar.InitArtistShelves([]client.ArtistSection{
			{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
			{ID: domain.ArtistIncludeMusicVideos, Label: "Music Videos", Count: 2},
		}, 1, 10)
		ar.ToggleArtistShelf(domain.ArtistIncludeMusicVideos) // "albums,music_videos"
		al := &Link{
			URL:    albumURL,
			State:  LinkReady,
			Lookup: client.Lookup{Type: "album", ID: "808", Title: "Mixed Album", TrackCount: 10, Storefront: "us"},
		}
		s.Omni.Text = artistURL + "\n" + albumURL
		s.Omni.Links = []*Link{ar, al}

		s.Submit()
		settle(func() bool { return !s.Omni.Submitting })

		// Album succeeded (1 POST, pruned); artist hit 400 once and did NOT split into 2 colliding POSTs!
		if albumPosts.Load() != 1 || artistPosts.Load() != 1 {
			t.Fatalf("posts: album=%d artist=%d, want 1 and 1 (no split retries)", albumPosts.Load(), artistPosts.Load())
		}
		if s.artistMultiInclude != artistMultiIncludeLegacy {
			t.Fatalf("artistMultiInclude = %v, want artistMultiIncludeLegacy", s.artistMultiInclude)
		}
		if s.Omni.Text != artistURL || len(s.Omni.Links) != 1 || s.Omni.Links[0].URL != artistURL {
			t.Fatalf("multi-shelf artist not preserved after 400: text=%q links=%+v", s.Omni.Text, s.Omni.Links)
		}
		if s.Omni.Result == nil || !hasRefusedLink(s.Omni.Links, *s.Omni.Result) {
			t.Fatalf("missing upgrade refusal on Omni.Result: %+v", s.Omni.Result)
		}
	})
}

func TestSubmitPartialBodyless503KeepsFailedLinksAndPrunesSucceededLinks(t *testing.T) {
	t.Parallel()
	const (
		albumURL  = "https://music.apple.com/us/album/good-album/901"
		artistURL = "https://music.apple.com/us/artist/flaky-artist/902"
	)

	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/downloads":
			testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
		case "POST /api/v1/downloads":
			var req domain.DownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			if strings.Contains(req.Include, ",") {
				// Return a completely bodyless HTTP 503 for the artist group.
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			results := make([]domain.SubmitResult, len(req.URLs))
			for i, u := range req.URLs {
				results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitAccepted}
			}
			testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{
				Accepted: len(req.URLs), Results: results,
			})
		default:
			http.NotFound(w, r)
		}
	}))
	settle(func() bool { return s.Loaded })

	al := &Link{
		URL:    albumURL,
		State:  LinkReady,
		Lookup: client.Lookup{Type: "album", ID: "901", Title: "Good Album", TrackCount: 10, Storefront: "us"},
	}
	ar := &Link{
		URL:    artistURL,
		State:  LinkReady,
		Lookup: client.Lookup{Type: "artist", ID: "902", Title: "Flaky Artist", Storefront: "us"},
	}
	ar.InitArtistShelvesWithGroups([]client.ArtistSection{
		{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
		{ID: domain.ArtistIncludeMusicVideos, Label: "Music Videos", Count: 2},
	}, 1, 10, []client.ArtistReleaseGroup{
		{Shelves: []string{domain.ArtistIncludeAlbums}, Count: 1, TrackCount: 10},
	})
	ar.ToggleArtistShelf(domain.ArtistIncludeMusicVideos) // separate comma group -> 503

	s.Omni.Text = albumURL + "\n" + artistURL
	s.Omni.Links = []*Link{al, ar}

	s.Submit()
	settle(func() bool { return !s.Omni.Submitting })

	// Good album MUST be pruned; 503-failed artist MUST stay intact in Links & Text with an error.
	if s.Omni.Text != artistURL || len(s.Omni.Links) != 1 || s.Omni.Links[0].URL != artistURL {
		t.Fatalf("after partial bodyless 503: text=%q links=%+v, want only artistURL kept", s.Omni.Text, s.Omni.Links)
	}
	if s.Omni.Result == nil || !hasRefusedLink(s.Omni.Links, *s.Omni.Result) {
		t.Fatalf("missing synthesized error on Omni.Result for 503 link: %+v", s.Omni.Result)
	}
	if s.Notice.Text == "" {
		t.Fatal("expected user-facing notice after partial 503 failure")
	}

	// Unstructured 2xx with partial Accepted < len(urls) must NOT guess and prune URLs.
	if taken := takenSubmitURLs([]string{albumURL, artistURL}, domain.BatchSubmitResponse{Accepted: 1}, nil); len(taken) != 0 {
		t.Fatalf("unstructured partial Accepted pruned ambiguous URLs: %v", taken)
	}
}

func TestSubmitSameArtistDifferentQueryURLsMergedSafelyOnLegacyAndModernBackends(t *testing.T) {
	t.Parallel()
	const (
		artistBase  = "https://music.apple.com/us/artist/same-artist/707"
		artistQuery = "https://music.apple.com/us/artist/same-artist/707?l=en-US"
		albumURL    = "https://music.apple.com/us/album/mixed-album/808"
	)

	makePair := func(firstShelf, secondShelf string, modern bool) (*Link, *Link, *Link) {
		sections := []client.ArtistSection{
			{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
			{ID: domain.ArtistIncludeLive, Label: "Live", Count: 1, TrackCount: 8},
			{ID: domain.ArtistIncludeMusicVideos, Label: "Music Videos", Count: 2},
		}
		groups := []client.ArtistReleaseGroup{
			{Shelves: []string{domain.ArtistIncludeAlbums}, Count: 1, TrackCount: 10},
			{Shelves: []string{domain.ArtistIncludeLive}, Count: 1, TrackCount: 8},
		}
		mkArtist := func(u, onlyShelf string) *Link {
			l := &Link{
				URL:    u,
				State:  LinkReady,
				Lookup: client.Lookup{Type: "artist", ID: "707", Title: "Same Artist", Storefront: "us"},
			}
			if modern {
				l.InitArtistShelvesWithGroups(sections, 2, 18, groups)
			} else {
				l.InitArtistShelves(sections, 2, 18)
			}
			l.SelectedShelves = map[string]bool{onlyShelf: true}
			return l
		}
		al := &Link{
			URL:    albumURL,
			State:  LinkReady,
			Lookup: client.Lookup{Type: "album", ID: "808", Title: "Mixed Album", TrackCount: 10, Storefront: "us"},
		}
		return mkArtist(artistBase, firstShelf), mkArtist(artistQuery, secondShelf), al
	}

	combos := []struct {
		name        string
		firstShelf  string
		secondShelf string
		wantInclude string
	}{
		{"albums-and-music-videos", domain.ArtistIncludeAlbums, domain.ArtistIncludeMusicVideos, "albums,music_videos"},
		{"albums-and-live", domain.ArtistIncludeAlbums, domain.ArtistIncludeLive, "albums,live"},
	}

	for _, tc := range combos {
		t.Run("legacy-proactive/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var artistPosts, albumPosts atomic.Int32
			s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/downloads":
					testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
				case "POST /api/v1/downloads":
					var req domain.DownloadRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					for _, u := range req.URLs {
						if strings.Contains(u, "/artist/") {
							artistPosts.Add(1)
						}
						if u == albumURL {
							albumPosts.Add(1)
						}
					}
					if strings.Contains(req.Include, ",") {
						testkit.Fail(w, http.StatusBadRequest, "invalid_request", "include must be single shelf")
						return
					}
					results := make([]domain.SubmitResult, len(req.URLs))
					for i, u := range req.URLs {
						results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitAccepted}
					}
					testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: len(req.URLs), Results: results})
				default:
					http.NotFound(w, r)
				}
			}))
			settle(func() bool { return s.Loaded })
			s.artistMultiInclude = artistMultiIncludeLegacy

			a1, a2, al := makePair(tc.firstShelf, tc.secondShelf, false)
			s.Omni.Text = artistBase + "\n" + artistQuery + "\n" + albumURL
			s.Omni.Links = []*Link{a1, a2, al}

			s.Submit()
			settle(func() bool { return !s.Omni.Submitting })

			if artistPosts.Load() != 0 {
				t.Fatalf("legacy backend received %d colliding artist POST(s), want 0", artistPosts.Load())
			}
			if albumPosts.Load() != 1 {
				t.Fatalf("album POST count = %d, want 1", albumPosts.Load())
			}
			if len(s.Omni.Links) != 2 || s.Omni.Links[0].URL != artistBase || s.Omni.Links[1].URL != artistQuery {
				t.Fatalf("conflicting artist URLs not preserved: %+v", s.Omni.Links)
			}
			if s.Omni.Text != artistBase+"\n"+artistQuery {
				t.Fatalf("Omni.Text = %q, want both artist URLs preserved", s.Omni.Text)
			}
			if s.Omni.Result == nil || len(s.Omni.Result.Results) < 2 {
				t.Fatalf("expected refusal results for both artist URLs, got %+v", s.Omni.Result)
			}
		})

		t.Run("legacy-reactive/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var singleShelfArtistPosts, commaArtistPosts, albumPosts atomic.Int32
			s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/downloads":
					testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
				case "POST /api/v1/downloads":
					var req domain.DownloadRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					for _, u := range req.URLs {
						if strings.Contains(u, "/artist/") {
							if strings.Contains(req.Include, ",") {
								commaArtistPosts.Add(1)
							} else {
								singleShelfArtistPosts.Add(1)
							}
						}
						if u == albumURL {
							albumPosts.Add(1)
						}
					}
					if strings.Contains(req.Include, ",") {
						testkit.Fail(w, http.StatusBadRequest, "invalid_request", "include must be single shelf")
						return
					}
					results := make([]domain.SubmitResult, len(req.URLs))
					for i, u := range req.URLs {
						results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitAccepted}
					}
					testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: len(req.URLs), Results: results})
				default:
					http.NotFound(w, r)
				}
			}))
			settle(func() bool { return s.Loaded })
			// Unknown capability initially: merged comma include hits 400 once, NEVER splits into single-shelf POSTs.
			a1, a2, al := makePair(tc.firstShelf, tc.secondShelf, false)
			s.Omni.Text = artistBase + "\n" + artistQuery + "\n" + albumURL
			s.Omni.Links = []*Link{a1, a2, al}

			s.Submit()
			settle(func() bool { return !s.Omni.Submitting })

			if singleShelfArtistPosts.Load() != 0 {
				t.Fatalf("legacy backend received %d colliding single-shelf artist POST(s), want 0", singleShelfArtistPosts.Load())
			}
			if commaArtistPosts.Load() != 1 || albumPosts.Load() != 1 {
				t.Fatalf("posts: comma=%d album=%d, want 1 and 1", commaArtistPosts.Load(), albumPosts.Load())
			}
			if s.artistMultiInclude != artistMultiIncludeLegacy {
				t.Fatalf("artistMultiInclude = %v, want legacy", s.artistMultiInclude)
			}
			if s.Omni.Text != artistBase+"\n"+artistQuery || len(s.Omni.Links) != 2 {
				t.Fatalf("both artist URLs must stay intact after reactive 400: text=%q links=%+v", s.Omni.Text, s.Omni.Links)
			}
		})

		t.Run("modern-union/"+tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var artistReqs []domain.DownloadRequest
			var albumPosts atomic.Int32
			s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/downloads":
					testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
				case "POST /api/v1/downloads":
					var req domain.DownloadRequest
					_ = json.NewDecoder(r.Body).Decode(&req)
					for _, u := range req.URLs {
						if strings.Contains(u, "/artist/") {
							mu.Lock()
							artistReqs = append(artistReqs, req)
							mu.Unlock()
						}
						if u == albumURL {
							albumPosts.Add(1)
						}
					}
					results := make([]domain.SubmitResult, len(req.URLs))
					for i, u := range req.URLs {
						results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitPending}
					}
					testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: len(req.URLs), Results: results})
				default:
					http.NotFound(w, r)
				}
			}))
			settle(func() bool { return s.Loaded })
			s.artistMultiInclude = artistMultiIncludeSupported

			a1, a2, al := makePair(tc.firstShelf, tc.secondShelf, true)
			s.Omni.Text = artistBase + "\n" + artistQuery + "\n" + albumURL
			s.Omni.Links = []*Link{a1, a2, al}

			s.Submit()
			settle(func() bool { return !s.Omni.Submitting })

			mu.Lock()
			gotReqs := slices.Clone(artistReqs)
			mu.Unlock()
			if len(gotReqs) != 1 || len(gotReqs[0].URLs) != 1 || gotReqs[0].Include != tc.wantInclude {
				t.Fatalf("modern artist POSTs = %+v, want single deduplicated POST with include=%q", gotReqs, tc.wantInclude)
			}
			if albumPosts.Load() != 1 {
				t.Fatalf("album POST count = %d, want 1", albumPosts.Load())
			}
			if s.Omni.Text != "" || len(s.Omni.Links) != 0 {
				t.Fatalf("all merged artist aliases + album should be pruned on 202: text=%q links=%+v", s.Omni.Text, s.Omni.Links)
			}
		})
	}

	t.Run("legacy-same-shelf-dedupes-single-post", func(t *testing.T) {
		t.Parallel()
		var artistReqs []domain.DownloadRequest
		var mu sync.Mutex
		s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/downloads":
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
			case "POST /api/v1/downloads":
				var req domain.DownloadRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				artistReqs = append(artistReqs, req)
				mu.Unlock()
				results := make([]domain.SubmitResult, len(req.URLs))
				for i, u := range req.URLs {
					results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitAccepted}
				}
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: len(req.URLs), Results: results})
			default:
				http.NotFound(w, r)
			}
		}))
		settle(func() bool { return s.Loaded })
		s.artistMultiInclude = artistMultiIncludeLegacy

		a1, a2, al := makePair(domain.ArtistIncludeAlbums, domain.ArtistIncludeAlbums, false)
		s.Omni.Text = artistBase + "\n" + artistQuery + "\n" + albumURL
		s.Omni.Links = []*Link{a1, a2, al}

		s.Submit()
		settle(func() bool { return !s.Omni.Submitting })

		mu.Lock()
		got := slices.Clone(artistReqs)
		mu.Unlock()
		if len(got) != 1 || got[0].Include != domain.ArtistIncludeAlbums || len(got[0].URLs) != 2 {
			t.Fatalf("legacy same-shelf POSTs = %+v, want 1 deduplicated POST [album, artistBase] with include=albums", got)
		}
		if s.Omni.Text != "" || len(s.Omni.Links) != 0 {
			t.Fatalf("both duplicate artist aliases + album should be pruned: text=%q links=%+v", s.Omni.Text, s.Omni.Links)
		}
	})

	t.Run("modern-503-keeps-both-merged-artist-aliases", func(t *testing.T) {
		t.Parallel()
		s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/downloads":
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
			case "POST /api/v1/downloads":
				var req domain.DownloadRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				if strings.Contains(req.Include, ",") {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				results := make([]domain.SubmitResult, len(req.URLs))
				for i, u := range req.URLs {
					results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitAccepted}
				}
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: len(req.URLs), Results: results})
			default:
				http.NotFound(w, r)
			}
		}))
		settle(func() bool { return s.Loaded })
		s.artistMultiInclude = artistMultiIncludeSupported

		a1, a2, al := makePair(domain.ArtistIncludeAlbums, domain.ArtistIncludeMusicVideos, true)
		s.Omni.Text = artistBase + "\n" + artistQuery + "\n" + albumURL
		s.Omni.Links = []*Link{a1, a2, al}

		s.Submit()
		settle(func() bool { return !s.Omni.Submitting })

		if s.Omni.Text != artistBase+"\n"+artistQuery || len(s.Omni.Links) != 2 {
			t.Fatalf("503 failed merged artist aliases must both be preserved: text=%q links=%+v", s.Omni.Text, s.Omni.Links)
		}
		if s.Omni.Result == nil || !hasRefusedLink(s.Omni.Links, *s.Omni.Result) {
			t.Fatalf("missing error on Omni.Result for 503 merged artist aliases: %+v", s.Omni.Result)
		}
	})
}

func TestArtistLinkNotStartableWhileShelvesLoadingOrFailedAndRetriesCleanly(t *testing.T) {
	t.Parallel()
	const (
		artistURL = "https://music.apple.com/us/artist/slow-artist/4041"
		albumURL  = "https://music.apple.com/us/album/ready-album/4042"
	)

	shelfStarted := make(chan struct{}, 2)
	releaseShelf := make(chan struct{})
	var closeShelf sync.Once
	t.Cleanup(func() { closeShelf.Do(func() { close(releaseShelf) }) })

	var shelfCalls atomic.Int32
	var mu sync.Mutex
	var submitted []domain.DownloadRequest

	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/downloads":
			testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
		case "POST /api/v1/lookup":
			var body struct{ URL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.URL == artistURL {
				testkit.Reply(w, http.StatusOK, client.Lookup{
					Type: "artist", ID: "4041", Title: "Slow Artist", ArtistName: "Slow Artist", Storefront: "us",
				})
				return
			}
			testkit.Reply(w, http.StatusOK, client.Lookup{
				Type: "album", ID: "4042", Title: "Ready Album", TrackCount: 8, Storefront: "us",
			})
		case "GET /api/v1/artists/4041/albums":
			n := shelfCalls.Add(1)
			if n == 1 {
				select {
				case shelfStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseShelf:
				case <-r.Context().Done():
					return
				}
				testkit.Fail(w, http.StatusGatewayTimeout, "upstream_timeout", "the Apple Music catalog did not answer within 15s")
				return
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront: "us", Include: domain.ArtistIncludeAll, PrimaryTotal: 2, PrimaryTrackCount: 14,
				Artist: client.SearchHit{Type: "artist", ID: "4041", Name: "Slow Artist"},
				Sections: []client.ArtistSection{
					{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
					{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1, TrackCount: 4},
				},
				ReleaseGroups: []client.ArtistReleaseGroup{
					{Shelves: []string{domain.ArtistIncludeAlbums}, Count: 1, TrackCount: 10},
					{Shelves: []string{domain.ArtistIncludeSingles}, Count: 1, TrackCount: 4},
				},
			})
		case "POST /api/v1/downloads":
			var req domain.DownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			submitted = append(submitted, req)
			mu.Unlock()
			results := make([]domain.SubmitResult, len(req.URLs))
			for i, u := range req.URLs {
				results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitPending}
			}
			testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: len(req.URLs), Results: results})
		default:
			http.NotFound(w, r)
		}
	}))
	settle(func() bool { return s.Loaded })

	// 1. Lookup returned, shelves STILL IN FLIGHT -> artist MUST NOT be startable.
	s.SetOmniText(artistURL)
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].State == LinkReady && s.Omni.Links[0].shelvesLoading
	})
	testkit.Await(t, shelfStarted)
	if s.CanSubmit() || len(s.Startable()) != 0 {
		t.Fatalf("artist link with shelves still loading is startable: CanSubmit=%v Startable=%d", s.CanSubmit(), len(s.Startable()))
	}
	s.Submit()
	mu.Lock()
	if len(submitted) != 0 {
		mu.Unlock()
		t.Fatalf("Submit sent request while shelves were loading: %+v", submitted)
	}
	mu.Unlock()

	// 2. Shelves return 504 -> artist MUST NOT be startable and MUST have error state.
	closeShelf.Do(func() { close(releaseShelf) })
	settle(func() bool {
		return len(s.Omni.Links) == 1 && !s.Omni.Links[0].shelvesLoading && s.Omni.Links[0].Err != ""
	})
	if s.CanSubmit() || len(s.Startable()) != 0 {
		t.Fatalf("artist link with 504 shelves is startable: CanSubmit=%v Startable=%d", s.CanSubmit(), len(s.Startable()))
	}
	if s.Omni.Links[0].ErrCode != "upstream_timeout" {
		t.Fatalf("504 shelf ErrCode = %q, want upstream_timeout", s.Omni.Links[0].ErrCode)
	}
	s.Submit()
	mu.Lock()
	if len(submitted) != 0 {
		mu.Unlock()
		t.Fatalf("Submit sent request after 504 shelf failure: %+v", submitted)
	}
	mu.Unlock()

	// 3. Mixed batch with a ready album submits ONLY the album and keeps the 504 artist intact.
	s.SetOmniText(artistURL + "\n" + albumURL)
	settle(func() bool {
		return len(s.Omni.Links) == 2 && s.Omni.Links[1].State == LinkReady
	})
	if got := s.Startable(); len(got) != 1 || got[0].URL != albumURL {
		t.Fatalf("mixed batch Startable = %+v, want only ready albumURL", got)
	}
	s.Submit()
	settle(func() bool { return !s.Omni.Submitting && len(s.Omni.Links) == 1 })
	if s.Omni.Links[0].URL != artistURL {
		t.Fatalf("after mixed submit remaining links = %+v, want artistURL", s.Omni.Links)
	}

	// 4. RetryLink immediately retries shelves -> recovers and submits selected shelf.
	s.RetryLink(artistURL)
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].shelvesLoaded && len(s.Omni.Links[0].ArtistSections) == 2
	})
	if !s.CanSubmit() || s.Omni.Links[0].Err != "" {
		t.Fatalf("after shelf retry: CanSubmit=%v Err=%q", s.CanSubmit(), s.Omni.Links[0].Err)
	}
	s.ToggleLinkShelf(artistURL, domain.ArtistIncludeSingles)
	s.Submit()
	settle(func() bool { return !s.Omni.Submitting && len(s.Omni.Links) == 0 })

	mu.Lock()
	defer mu.Unlock()
	if len(submitted) != 2 || submitted[0].URLs[0] != albumURL || submitted[1].URLs[0] != artistURL || submitted[1].Include != domain.ArtistIncludeAlbums {
		t.Fatalf("submitted requests = %+v, want [album, artist(albums)]", submitted)
	}
}

func TestArtistLinkPreviewStorefrontMatchesAccountFallbackWithoutMutatingSearchRegion(t *testing.T) {
	t.Parallel()
	const (
		usArtistURL = "https://music.apple.com/us/artist/region-artist/5051"
		krArtistURL = "https://music.apple.com/kr/artist/region-artist/5051"
	)

	t.Run("jp-only-previews-us-artist-in-jp", func(t *testing.T) {
		t.Parallel()
		var gotShelfSF atomic.Value
		s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/downloads":
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
			case "POST /api/v1/lookup":
				testkit.Reply(w, http.StatusOK, client.Lookup{
					Type: "artist", ID: "5051", Title: "Region Artist", ArtistName: "Region Artist", Storefront: "us",
				})
			case "GET /api/v1/artists/5051/albums":
				sf := r.URL.Query().Get("storefront")
				gotShelfSF.Store(sf)
				if sf == "jp" {
					testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
						Storefront: "jp", Include: domain.ArtistIncludeAll, PrimaryTotal: 2, PrimaryTrackCount: 12,
						Artist: client.SearchHit{Type: "artist", ID: "5051", Name: "Region Artist"},
						Sections: []client.ArtistSection{
							{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
							{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1, TrackCount: 2},
						},
						ReleaseGroups: []client.ArtistReleaseGroup{
							{Shelves: []string{domain.ArtistIncludeAlbums}, Count: 1, TrackCount: 10},
							{Shelves: []string{domain.ArtistIncludeSingles}, Count: 1, TrackCount: 2},
						},
					})
					return
				}
				testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
					Storefront: "us", Include: domain.ArtistIncludeAll, PrimaryTotal: 1, PrimaryTrackCount: 10,
					Artist: client.SearchHit{Type: "artist", ID: "5051", Name: "Region Artist"},
					Sections: []client.ArtistSection{
						{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
					},
					ReleaseGroups: []client.ArtistReleaseGroup{
						{Shelves: []string{domain.ArtistIncludeAlbums}, Count: 1, TrackCount: 10},
					},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		settle(func() bool { return s.Loaded })
		s.Server.Accounts = accountsIn("jp")

		s.SetOmniText(usArtistURL)
		settle(func() bool {
			return len(s.Omni.Links) == 1 && s.Omni.Links[0].shelvesLoaded
		})

		if sf, _ := gotShelfSF.Load().(string); sf != "jp" {
			t.Fatalf("artist shelf query storefront = %q, want jp (default account fallback)", sf)
		}
		rel, trk, _ := s.Omni.Links[0].ArtistSelectedCounts()
		if rel != 2 || trk != 12 {
			t.Fatalf("preview counts = (%d, %d), want (2, 12) from jp catalog", rel, trk)
		}
	})

	t.Run("covered-link-wins-and-search-region-stays-independent", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var shelfSFs []string
		s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/downloads":
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
			case "POST /api/v1/lookup":
				var body struct{ URL string }
				_ = json.NewDecoder(r.Body).Decode(&body)
				sf := LinkStorefront(body.URL)
				testkit.Reply(w, http.StatusOK, client.Lookup{
					Type: "artist", ID: "5051", Title: "Region Artist", ArtistName: "Region Artist", Storefront: sf,
				})
			case "GET /api/v1/artists/5051/albums":
				sf := r.URL.Query().Get("storefront")
				mu.Lock()
				shelfSFs = append(shelfSFs, sf)
				mu.Unlock()
				testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
					Storefront: sf, Include: domain.ArtistIncludeAll, PrimaryTotal: 1, PrimaryTrackCount: 10,
					Artist: client.SearchHit{Type: "artist", ID: "5051", Name: "Region Artist"},
					Sections: []client.ArtistSection{
						{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
					},
					ReleaseGroups: []client.ArtistReleaseGroup{
						{Shelves: []string{domain.ArtistIncludeAlbums}, Count: 1, TrackCount: 10},
					},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		settle(func() bool { return s.Loaded })
		// Default account is JP; US is secondary; user switched Search Region to US.
		s.Server.Accounts = accountsIn("jp", "us")
		s.SetSearchRegion("us")

		// 1. Unserved KR link MUST fall back to default account JP (NOT Search Region US!),
		// and MUST NOT mutate Search.Region.
		s.SetOmniText(krArtistURL)
		settle(func() bool {
			return len(s.Omni.Links) == 1 && s.Omni.Links[0].shelvesLoaded
		})
		if s.Search.Region != "us" {
			t.Fatalf("Search.Region mutated to %q, want us preserved", s.Search.Region)
		}

		// 2. Covered US link MUST prioritize covered storefront US (NOT default JP),
		// even when Search Region is JP.
		s.SetSearchRegion("jp")
		s.SetOmniText(usArtistURL)
		settle(func() bool {
			return len(s.Omni.Links) == 1 && s.Omni.Links[0].URL == usArtistURL && s.Omni.Links[0].shelvesLoaded
		})
		if s.Search.Region != "jp" {
			t.Fatalf("Search.Region mutated to %q, want jp preserved", s.Search.Region)
		}

		mu.Lock()
		got := slices.Clone(shelfSFs)
		mu.Unlock()
		if !slices.Equal(got, []string{"jp", "us"}) {
			t.Fatalf("shelf query storefronts = %v, want [jp us]", got)
		}
	})
}

func TestSubmitMultiAccountSameArtistDifferentStorefrontsNotMergedAndRefused(t *testing.T) {
	t.Parallel()
	const (
		usArtistURL = "https://music.apple.com/us/artist/cross-region/6062"
		jpArtistURL = "https://music.apple.com/jp/artist/cross-region/6062"
	)

	t.Run("multi-account-keeps-us-and-jp-separate-and-surfaces-conflict", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var reqs []domain.DownloadRequest
		s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/downloads":
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
			case "POST /api/v1/downloads":
				var req domain.DownloadRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				reqs = append(reqs, req)
				mu.Unlock()
				if len(req.URLs) == 1 && req.URLs[0] == jpArtistURL {
					w.Header().Set("Content-Type", "application/json; charset=utf-8")
					w.WriteHeader(http.StatusUnprocessableEntity)
					_ = json.NewEncoder(w).Encode(map[string]any{
						"error": map[string]any{
							"code":    "no_urls_accepted",
							"message": "no URL was accepted; see details.results",
							"details": domain.BatchSubmitResponse{
								Accepted: 0,
								Rejected: 1,
								Results: []domain.SubmitResult{{
									URL:    jpArtistURL,
									Status: domain.SubmitInvalid,
									Error: &domain.SubmitError{
										Code:    domain.SubmitCodePendingStorefrontConflict,
										Message: "artist 6062 already has a pending download for storefront us; wait for it to finish or remove it before adding storefront jp",
									},
								}},
							},
						},
					})
					return
				}
				results := make([]domain.SubmitResult, len(req.URLs))
				for i, u := range req.URLs {
					results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitPending}
				}
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: len(req.URLs), Results: results})
			default:
				http.NotFound(w, r)
			}
		}))
		settle(func() bool { return s.Loaded })
		s.Server.Accounts = accountsIn("us", "jp")
		s.artistMultiInclude = artistMultiIncludeSupported

		mk := func(u, sf, onlyShelf string) *Link {
			l := &Link{
				URL:              u,
				State:            LinkReady,
				ArtistStorefront: sf,
				Lookup:           client.Lookup{Type: "artist", ID: "6062", Title: "Cross Region", Storefront: sf, StorefrontRead: sf},
			}
			l.InitArtistShelves([]client.ArtistSection{
				{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
				{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1, TrackCount: 3},
				{ID: domain.ArtistIncludeMusicVideos, Label: "Music Videos", Count: 2},
			}, 2, 13)
			l.SelectedShelves = map[string]bool{onlyShelf: true}
			return l
		}

		usL := mk(usArtistURL, "us", domain.ArtistIncludeAlbums)
		jpL := mk(jpArtistURL, "jp", domain.ArtistIncludeMusicVideos)
		s.Omni.Text = usArtistURL + "\n" + jpArtistURL
		s.Omni.Links = []*Link{usL, jpL}

		s.Submit()
		settle(func() bool { return !s.Omni.Submitting })

		mu.Lock()
		gotReqs := slices.Clone(reqs)
		mu.Unlock()
		if len(gotReqs) != 2 || gotReqs[0].Include != domain.ArtistIncludeAlbums || gotReqs[1].Include != domain.ArtistIncludeMusicVideos {
			t.Fatalf("multi-account requests = %+v, want separate [us albums] and [jp music_videos] without merging", gotReqs)
		}
		if s.Omni.Text != jpArtistURL || len(s.Omni.Links) != 1 || s.Omni.Links[0].URL != jpArtistURL {
			t.Fatalf("after US accepted + JP conflict: text=%q links=%+v, want only JP preserved", s.Omni.Text, s.Omni.Links)
		}
		if s.Omni.Result == nil || !hasRefusedLink(s.Omni.Links, *s.Omni.Result) {
			t.Fatalf("missing conflict refusal on JP link: %+v", s.Omni.Result)
		}
	})

	t.Run("jp-only-coalesces-us-and-jp-urls-under-effective-jp", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var reqs []domain.DownloadRequest
		s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /api/v1/downloads":
				testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
			case "POST /api/v1/downloads":
				var req domain.DownloadRequest
				_ = json.NewDecoder(r.Body).Decode(&req)
				mu.Lock()
				reqs = append(reqs, req)
				mu.Unlock()
				results := make([]domain.SubmitResult, len(req.URLs))
				for i, u := range req.URLs {
					results[i] = domain.SubmitResult{URL: u, Status: domain.SubmitPending}
				}
				testkit.Reply(w, http.StatusAccepted, domain.BatchSubmitResponse{Accepted: len(req.URLs), Results: results})
			default:
				http.NotFound(w, r)
			}
		}))
		settle(func() bool { return s.Loaded })
		s.Server.Accounts = accountsIn("jp")
		s.artistMultiInclude = artistMultiIncludeSupported

		mk := func(u, linkSF, onlyShelf string) *Link {
			l := &Link{
				URL:              u,
				State:            LinkReady,
				ArtistStorefront: "jp",
				Lookup:           client.Lookup{Type: "artist", ID: "6062", Title: "Cross Region", Storefront: linkSF, StorefrontRead: "jp"},
			}
			l.InitArtistShelves([]client.ArtistSection{
				{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 10},
				{ID: domain.ArtistIncludeSingles, Label: "Singles & EPs", Count: 1, TrackCount: 3},
				{ID: domain.ArtistIncludeMusicVideos, Label: "Music Videos", Count: 2},
			}, 2, 13)
			l.SelectedShelves = map[string]bool{onlyShelf: true}
			return l
		}

		usL := mk(usArtistURL, "us", domain.ArtistIncludeAlbums)
		jpL := mk(jpArtistURL, "jp", domain.ArtistIncludeMusicVideos)
		s.Omni.Text = usArtistURL + "\n" + jpArtistURL
		s.Omni.Links = []*Link{usL, jpL}

		s.Submit()
		settle(func() bool { return !s.Omni.Submitting })

		mu.Lock()
		gotReqs := slices.Clone(reqs)
		mu.Unlock()
		if len(gotReqs) != 1 || gotReqs[0].Include != "albums,music_videos" {
			t.Fatalf("jp-only coalesced requests = %+v, want single albums,music_videos POST", gotReqs)
		}
		if s.Omni.Text != "" || len(s.Omni.Links) != 0 {
			t.Fatalf("both coalesced aliases should be pruned: text=%q links=%+v", s.Omni.Text, s.Omni.Links)
		}
	})
}

func TestArtistShelfFailureEvictsCacheOnClearAndZeroSectionArtistNotStartable(t *testing.T) {
	t.Parallel()
	const (
		flakyURL = "https://music.apple.com/us/artist/flaky-repaste/6063"
		emptyURL = "https://music.apple.com/us/artist/empty-discography/6064"
	)

	var flakyShelfCalls atomic.Int32
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/downloads":
			testkit.Reply(w, http.StatusOK, client.DownloadList{EventCursor: 1})
		case "POST /api/v1/lookup":
			var body struct{ URL string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.URL == flakyURL {
				testkit.Reply(w, http.StatusOK, client.Lookup{
					Type: "artist", ID: "6063", Title: "Flaky Artist", ArtistName: "Flaky Artist", Storefront: "us",
				})
				return
			}
			testkit.Reply(w, http.StatusOK, client.Lookup{
				Type: "artist", ID: "6064", Title: "Empty Artist", ArtistName: "Empty Artist", Storefront: "us",
			})
		case "GET /api/v1/artists/6063/albums":
			if flakyShelfCalls.Add(1) == 1 {
				// Bodyless HTTP 504 must still produce non-empty Err and retryable failure.
				w.WriteHeader(http.StatusGatewayTimeout)
				return
			}
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront: "us", Include: domain.ArtistIncludeAll, PrimaryTotal: 1, PrimaryTrackCount: 8,
				Artist:   client.SearchHit{Type: "artist", ID: "6063", Name: "Flaky Artist"},
				Sections: []client.ArtistSection{{ID: domain.ArtistIncludeAlbums, Label: "Albums", Count: 1, TrackCount: 8}},
			})
		case "GET /api/v1/artists/6064/albums":
			// Valid 200 OK artist with zero releases.
			testkit.Reply(w, http.StatusOK, client.ArtistAlbums{
				Storefront: "us", Include: domain.ArtistIncludeAll,
				Artist: client.SearchHit{Type: "artist", ID: "6064", Name: "Empty Artist"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	settle(func() bool { return s.Loaded })

	// 1. Bodyless 504 -> non-empty Err, ArtistShelvesFailed=true, not startable.
	s.SetOmniText(flakyURL)
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].ArtistShelvesFailed()
	})
	if s.Omni.Links[0].Err == "" || s.CanSubmit() {
		t.Fatalf("bodyless 504 state: Err=%q CanSubmit=%v", s.Omni.Links[0].Err, s.CanSubmit())
	}

	// Clearing and re-pasting must NOT restore the stale failed entry from cache.
	s.SetOmniText("")
	s.SetOmniText(flakyURL)
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].ArtistShelvesLoaded() && len(s.Omni.Links[0].ArtistSections) == 1
	})
	if !s.CanSubmit() || flakyShelfCalls.Load() < 2 {
		t.Fatalf("re-paste after 504 did not recover: CanSubmit=%v calls=%d", s.CanSubmit(), flakyShelfCalls.Load())
	}

	// 2. Artist with zero sections and zero albums is loaded, not failed, and not startable.
	s.SetOmniText(emptyURL)
	settle(func() bool {
		return len(s.Omni.Links) == 1 && s.Omni.Links[0].ArtistShelvesLoaded()
	})
	if s.Omni.Links[0].ArtistShelvesFailed() || s.CanSubmit() || len(s.Startable()) != 0 {
		t.Fatalf("zero-section artist: failed=%v CanSubmit=%v startable=%d",
			s.Omni.Links[0].ArtistShelvesFailed(), s.CanSubmit(), len(s.Startable()))
	}
}

func TestArtistPreviewRechecksReadStorefront(t *testing.T) {
	t.Parallel()
	const url = "https://music.apple.com/us/artist/example/5051"
	for _, mode := range []string{"visible", "repaste", "retry", "stale-accounts", "wrapper"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var servesUS atomic.Bool
			servesUS.Store(mode == "stale-accounts")
			s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "GET /api/v1/downloads":
					testkit.Reply(w, 200, client.DownloadList{EventCursor: 1})
				case "GET /api/v1/wrapper/status":
					testkit.Reply(w, 200, client.WrapperStatus{Ready: true, Regions: []string{"us"}})
				case "POST /api/v1/lookup":
					sf := "jp"
					if servesUS.Load() {
						sf = "us"
					}
					testkit.Reply(w, 200, client.Lookup{Type: "artist", ID: "5051", Storefront: "us", StorefrontRead: sf})
				case "GET /api/v1/artists/5051/albums":
					sf := r.URL.Query().Get("storefront")
					if mode == "retry" && !servesUS.Load() {
						testkit.Fail(w, 504, "upstream_timeout", "timeout")
						return
					}
					sections := []client.ArtistSection{{ID: "albums", Count: 1}, {ID: "singles", Count: 1}}
					if sf == "jp" {
						sections = append(sections, client.ArtistSection{ID: "music_videos", Count: 1})
					}
					testkit.Reply(w, 200, client.ArtistAlbums{Storefront: sf, Sections: sections, ReleaseGroups: []client.ArtistReleaseGroup{{Shelves: []string{"albums"}, Count: 1}}})
				default:
					http.NotFound(w, r)
				}
			}))
			settle(func() bool { return s.Loaded })
			s.Server.Accounts = accountsIn("jp")
			s.SetOmniText(url)
			ready := func() bool { return s.Omni.Links[0].ArtistShelvesLoaded() }
			switch mode {
			case "visible", "repaste":
				settle(ready)
				if mode == "visible" {
					s.ToggleLinkShelf(url, "singles")
					s.ToggleLinkShelf(url, "music_videos")
				} else {
					s.SetOmniText("")
				}
				servesUS.Store(true)
				s.Server.Accounts = accountsIn("jp", "us")
				s.accountListChanged()
				s.SetOmniText(url)
				if s.CanSubmit() {
					t.Fatal("old JP shelves can still be submitted while switching to US")
				}
			case "retry":
				settle(func() bool { return s.Omni.Links[0].ArtistShelvesFailed() })
				servesUS.Store(true)
				s.RetryLink(url)
			case "wrapper":
				settle(ready)
				servesUS.Store(true)
				s.fetchServerDomains(DomainWrapper, false)
				settle(func() bool { return s.Server.Wrapper != nil })
			}
			settle(ready)
			l := s.Omni.Links[0]
			if l.ArtistStorefront != "us" || len(l.ArtistSections) != 2 {
				t.Fatalf("US read returned %q shelves %+v", l.ArtistStorefront, l.ArtistSections)
			}
			if mode == "visible" && l.ArtistInclude() != "albums" {
				t.Fatalf("selection after changing regions = %q, want only the surviving selected shelf", l.ArtistInclude())
			}
		})
	}
}

func TestArtistWithoutReadStorefrontRefusesOnlyConflictingCards(t *testing.T) {
	t.Parallel()
	const us = "https://music.apple.com/us/artist/example/5051"
	const jp = "https://music.apple.com/jp/artist/example/5051"
	const other = "https://music.apple.com/jp/artist/other/5052"
	var posts atomic.Int32
	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/downloads":
			testkit.Reply(w, 200, client.DownloadList{EventCursor: 1})
		case "POST /api/v1/downloads":
			var req domain.DownloadRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			posts.Add(1)
			if !slices.Equal(req.URLs, []string{other}) || req.Include != "albums" {
				t.Errorf("unexpected legacy submission %+v", req)
			}
			testkit.Reply(w, 202, domain.BatchSubmitResponse{Accepted: 1, Results: []domain.SubmitResult{{URL: other, Status: domain.SubmitPending}}})
		default:
			http.NotFound(w, r)
		}
	}))
	settle(func() bool { return s.Loaded })
	s.Server.Accounts = accountsIn("jp")               // The client has not learned about US yet.
	s.artistMultiInclude = artistMultiIncludeSupported // #776 supports comma includes but merges regions.
	for _, u := range []string{us, jp, other} {
		_, id, _ := parseLink(u)
		l := &Link{URL: u, State: LinkReady, Lookup: client.Lookup{Type: "artist", ID: id, Storefront: LinkStorefront(u)}}
		l.InitArtistShelves([]client.ArtistSection{{ID: "albums"}, {ID: "singles"}, {ID: "music_videos"}}, 2, 3)
		l.SelectedShelves = map[string]bool{"albums": u != jp, "music_videos": u == jp}
		s.Omni.Links = append(s.Omni.Links, l)
	}
	s.Omni.Text = strings.Join([]string{us, jp, other}, "\n")
	s.Submit()
	settle(func() bool { return !s.Omni.Submitting })
	if posts.Load() != 1 || s.Omni.Text != us+"\n"+jp || s.Omni.Result == nil || s.Omni.Result.Rejected != 2 {
		t.Fatalf("legacy posts=%d, remaining=%q, result=%+v", posts.Load(), s.Omni.Text, s.Omni.Result)
	}
	for _, r := range s.Omni.Result.Results {
		if r.URL != other && (r.Error == nil || r.Error.Code != domain.SubmitCodePendingStorefrontConflict) {
			t.Errorf("missing storefront conflict: %+v", r)
		}
	}
}
