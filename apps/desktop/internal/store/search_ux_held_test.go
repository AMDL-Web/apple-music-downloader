package store

import (
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"amdl/apps/desktop/internal/testkit"
	"amdl/internal/client"
)

func TestSearchUXHeldOverviewMVBackfillEdgeCases(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var mu sync.Mutex
		mvCalls := map[string]int{}
		cancelProbeStarted := make(chan struct{}, 1)
		cancelProbeDone := make(chan struct{}, 1)
		release := make(chan struct{})
		var closeRelease sync.Once

		s, th := liveInProc(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/v1/search" {
				http.NotFound(w, r)
				return
			}
			term, types := r.URL.Query().Get("term"), r.URL.Query().Get("types")
			if types == "music-videos" {
				mu.Lock()
				mvCalls[term]++
				mu.Unlock()
				switch term {
				case "empty-mv":
					testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, MusicVideos: &client.HitGroup{Items: []client.SearchHit{}}})
				case "flaky-mv":
					http.Error(w, "upstream_error", http.StatusBadGateway)
				case "cancel-mv":
					select {
					case cancelProbeStarted <- struct{}{}:
					default:
					}
					select {
					case <-r.Context().Done():
						select {
						case cancelProbeDone <- struct{}{}:
						default:
						}
						return
					case <-release:
					}
					testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, MusicVideos: group(0, hit("music-video", "late-mv"))})
				default:
					testkit.Reply(w, http.StatusOK, client.SearchResult{Term: term, MusicVideos: group(0, hit("music-video", "mv-"+term))})
				}
				return
			}
			testkit.Reply(w, http.StatusOK, client.SearchResult{
				Term:        term,
				Albums:      group(0, hit("album", "alb-"+term)),
				Songs:       group(0, hit("song", "song-"+term)),
				MusicVideos: &client.HitGroup{Items: []client.SearchHit{}},
			})
		}))
		t.Cleanup(func() { closeRelease.Do(func() { close(release) }) })
		settle := th.Until

		// 1. Genuinely empty MV query probes once and caches empty across tab switches & revisits.
		s.WantSearch("empty-mv")
		settle(func() bool {
			mu.Lock()
			n := mvCalls["empty-mv"]
			mu.Unlock()
			return s.Search.Status == SearchReady && n == 1 && s.Search.More["music-videos"] == PageIdle
		})
		s.FocusGroup("albums")
		s.FocusGroup("")
		s.WantSearch("other")
		settle(func() bool { return s.Search.Term == "other" && s.Search.Status == SearchReady })
		s.WantSearch("empty-mv")
		synctest.Wait()
		th.Drain()
		synctest.Wait()
		mu.Lock()
		gotEmpty := mvCalls["empty-mv"]
		mu.Unlock()
		if gotEmpty != 1 {
			t.Fatalf("empty-mv probed %d times, want 1", gotEmpty)
		}

		// 2. Failed MV backfill never turns a healthy Overview into SearchFailed.
		s.WantSearch("flaky-mv")
		settle(func() bool {
			mu.Lock()
			n := mvCalls["flaky-mv"]
			mu.Unlock()
			return s.Search.Term == "flaky-mv" && s.Search.Status == SearchReady && n == 1
		})
		synctest.Wait()
		th.Drain()
		synctest.Wait()
		if s.Search.Status != SearchReady || s.Search.Result == nil || len(s.Search.Result.Albums.Items) != 1 {
			t.Fatalf("flaky MV backfill broke Overview: status=%v result=%v", s.Search.Status, s.Search.Result)
		}

		// 3. Changing term while Overview MV backfill is in flight cancels the backfill context.
		s.WantSearch("cancel-mv")
		settle(func() bool { return s.Search.Term == "cancel-mv" && s.Search.Status == SearchReady })
		testkit.Await(t, cancelProbeStarted)
		s.WantSearch("after-cancel")
		select {
		case <-cancelProbeDone:
		case <-time.After(3 * time.Second):
			t.Fatal("in-flight Overview MV backfill was not canceled when search moved on")
		}
		settle(func() bool { return s.Search.Term == "after-cancel" && s.Search.Status == SearchReady })

		// 4. Non-MV focused tab skips MV backfill until Overview or music-videos is visited.
		s.FocusGroup("albums")
		s.WantSearch("albums-only")
		settle(func() bool { return s.Search.Term == "albums-only" && s.Search.Status == SearchReady })
		synctest.Wait()
		th.Drain()
		synctest.Wait()
		mu.Lock()
		gotAlbumsOnly := mvCalls["albums-only"]
		mu.Unlock()
		if gotAlbumsOnly != 0 {
			t.Fatalf("albums-only focused tab unexpectedly probed music-videos %d times", gotAlbumsOnly)
		}
		s.FocusGroup("")
		settle(func() bool {
			return s.Search.Result != nil && s.Search.Result.MusicVideos != nil && len(s.Search.Result.MusicVideos.Items) == 1
		})
	})
}
