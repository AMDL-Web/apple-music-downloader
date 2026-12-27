package store

import (
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
)

// TestSearchUXCancelsSupersededRequests verifies that replacing the search
// term, clearing the search, or switching search region cancels any in-flight
// catalog search HTTP request instead of leaving stale requests running.
func TestSearchUXCancelsSupersededRequests(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		supersede func(s *Store)
	}{
		{
			name:      "new term",
			supersede: func(s *Store) { s.WantSearch("second") },
		},
		{
			name:      "clear search",
			supersede: func(s *Store) { s.WantSearch("") },
		},
		{
			name:      "switch region",
			supersede: func(s *Store) { s.SetSearchRegion("jp") },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				started := make(chan struct{}, 1)
				canceled := make(chan struct{}, 1)
				release := make(chan struct{})
				var closeRelease sync.Once

				s, th := liveInProc(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path != "/api/v1/search" {
						http.NotFound(w, r)
						return
					}
					term, sf := r.URL.Query().Get("term"), r.URL.Query().Get("storefront")
					if term == "first" && sf != "jp" {
						select {
						case started <- struct{}{}:
						default:
						}
						select {
						case <-r.Context().Done():
							select {
							case canceled <- struct{}{}:
							default:
							}
							return
						case <-release:
						}
					}
					testkit.Reply(w, http.StatusOK, client.SearchResult{
						Term:       term,
						Storefront: sf,
						Songs:      group(0, hit("song", "s-"+term+"-"+sf)),
					})
				}))
				t.Cleanup(func() { closeRelease.Do(func() { close(release) }) })
				settle := th.Until
				s.Server.Accounts = accountsIn("us", "jp")
				s.WantSearch("first")

				// Pump the UI queue so searchDelay fires and starts the first HTTP request.
				settle(func() bool { return !s.Search.Sent.IsZero() })
				testkit.Await(t, started)

				tc.supersede(s)

				select {
				case <-canceled:
				case <-time.After(3 * time.Second):
					t.Fatalf("in-flight search request was not canceled on %s", tc.name)
				}

				if tc.name == "new term" {
					settle(func() bool { return s.Search.Term == "second" && s.Search.Status == SearchReady })
				} else if tc.name == "switch region" {
					settle(func() bool {
						return s.Search.Status == SearchReady && s.Search.Result != nil && s.Search.Result.Storefront == "jp"
					})
				}
			})
		})
	}
}

// TestSearchUXOverviewBackfillsMusicVideos verifies that when an Overview
// multi-type search returns hits in other groups while music-videos is omitted
// by Apple, the store silently backfills music-videos in the background so
// Overview displays the Music Videos shelf without requiring a tab switch.
func TestSearchUXOverviewBackfillsMusicVideos(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	mvCalls := map[string]int{}
	var isrcMVCalls atomic.Int32

	s, settle := live(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/search" {
			http.NotFound(w, r)
			return
		}
		term, types := r.URL.Query().Get("term"), r.URL.Query().Get("types")
		if types == "music-videos" {
			if term == "isrc:USUM71703861" {
				isrcMVCalls.Add(1)
			}
			mu.Lock()
			mvCalls[term]++
			mu.Unlock()
			if term == "no-mv-artist" {
				testkit.Reply(w, http.StatusOK, client.SearchResult{
					Term:        term,
					MusicVideos: &client.HitGroup{Items: []client.SearchHit{}},
				})
				return
			}
			testkit.Reply(w, http.StatusOK, client.SearchResult{
				Term: term,
				MusicVideos: group(0,
					hit("music-video", "mv-1"),
					hit("music-video", "mv-2"),
				),
			})
			return
		}
		// Simulate Apple's real multi-type response omitting music-videos.
		testkit.Reply(w, http.StatusOK, client.SearchResult{
			Term:        term,
			Albums:      group(0, hit("album", "alb-1")),
			Songs:       group(0, hit("song", "song-1")),
			MusicVideos: &client.HitGroup{Items: []client.SearchHit{}},
		})
	}))

	// Staying in Overview (Focus == "") should backfill MVs automatically.
	s.WantSearch("YOASOBI")
	settle(func() bool {
		return s.Search.Status == SearchReady &&
			s.Search.Result != nil &&
			s.Search.Result.MusicVideos != nil &&
			len(s.Search.Result.MusicVideos.Items) == 2
	})
	if s.Search.Focus != "" {
		t.Fatalf("unexpected focus change: %q", s.Search.Focus)
	}
	if ids(s.Search.Result.MusicVideos.Items) != "mv-1,mv-2" {
		t.Fatalf("backfilled MVs = %s, want mv-1,mv-2", ids(s.Search.Result.MusicVideos.Items))
	}

	// Standalone ISRC search must never issue a music-videos backfill.
	s.WantSearch("isrc:USUM71703861")
	settle(func() bool { return s.Search.Term == "isrc:USUM71703861" && s.Search.Status == SearchReady })
	if isrcMVCalls.Load() != 0 {
		t.Fatalf("ISRC search issued %d music-videos backfill calls, want 0", isrcMVCalls.Load())
	}

	// Returning to cached YOASOBI must not re-probe music-videos.
	s.WantSearch("YOASOBI")
	mu.Lock()
	gotYOASOBI := mvCalls["YOASOBI"]
	mu.Unlock()
	if gotYOASOBI != 1 {
		t.Fatalf("YOASOBI music-videos backfill count = %d, want 1", gotYOASOBI)
	}
}
