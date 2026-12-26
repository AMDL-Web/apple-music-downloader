package store

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func runSixJobSSEStormMeasure(tb testing.TB, numJobs, eventsPerJobPerSec int, duration time.Duration) (uiPosts int64, maxPostDur time.Duration, deliveredEvents int64) {
	tb.Helper()
	jobs := make([]domain.Job, numJobs)
	for i := range numJobs {
		jobs[i] = domain.Job{
			ID:         fmt.Sprintf("storm-j%d", i),
			Type:       "album",
			Title:      fmt.Sprintf("Storm Album %d", i),
			Status:     domain.JobRunning,
			TotalItems: 10,
			CreatedAt:  time.Now().Add(-time.Duration(i) * time.Second),
		}
	}

	var subscribed atomic.Int32
	startEmit := make(chan struct{})
	stopEmit := make(chan struct{})
	var eventSeq atomic.Int64

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/v1/downloads":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.DownloadList{
				Downloads:    jobs,
				Total:        len(jobs),
				StatusCounts: domain.JobStatusCounts{Running: len(jobs), Total: len(jobs)},
				EventCursor:  1,
			})
		case r.URL.Path == "/api/v1/downloads/events":
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			if fl != nil {
				fl.Flush()
			}
			<-r.Context().Done()
		case strings.HasPrefix(r.URL.Path, "/api/v1/downloads/") && strings.HasSuffix(r.URL.Path, "/events"):
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/api/v1/downloads/"), "/events")
			w.Header().Set("Content-Type", "text/event-stream")
			fl, _ := w.(http.Flusher)
			if fl != nil {
				fl.Flush()
			}
			subscribed.Add(1)
			select {
			case <-startEmit:
			case <-r.Context().Done():
				return
			}
			interval := time.Second / time.Duration(eventsPerJobPerSec)
			// Stagger initial phases across jobs so independent per-job timers
			// do not accidentally align in phase.
			var idx int
			_, _ = fmt.Sscanf(id, "storm-j%d", &idx)
			time.Sleep(time.Duration(idx) * (interval / time.Duration(max(numJobs, 1))))
			tick := time.NewTicker(interval)
			defer tick.Stop()
			step := 0
			for {
				select {
				case <-r.Context().Done():
					return
				case <-stopEmit:
					return
				case <-tick.C:
					step++
					seq := eventSeq.Add(1) + 100
					itemIdx := step % 10
					it := domain.JobItem{
						ID:     fmt.Sprintf("%s-it-%d", id, itemIdx),
						JobID:  id,
						Index:  itemIdx + 1,
						Title:  fmt.Sprintf("Track %d", itemIdx+1),
						Status: domain.ItemDownloading,
						Progress: domain.ItemProgress{
							Resolved:      true,
							Download:      float64(step%100) / 100.0,
							DownloadBytes: int64(step) * 32768,
						},
					}
					raw, _ := json.Marshal(it)
					ev := domain.Event{
						ID:      seq,
						JobID:   id,
						ItemID:  it.ID,
						Type:    domain.EventItemProgress,
						Phase:   "downloading",
						Payload: raw,
					}
					evRaw, _ := json.Marshal(ev)
					_, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", ev.ID, ev.Type, evRaw)
					if err != nil {
						return
					}
					if fl != nil {
						fl.Flush()
					}
				}
			}
		case strings.HasPrefix(r.URL.Path, "/api/v1/downloads/"):
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/downloads/")
			items := make([]domain.JobItem, 10)
			for i := range items {
				items[i] = domain.JobItem{
					ID:     fmt.Sprintf("%s-it-%d", id, i),
					JobID:  id,
					Index:  i + 1,
					Title:  fmt.Sprintf("Track %d", i+1),
					Status: domain.ItemDownloading,
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(client.DownloadDetail{
				Job:         domain.Job{ID: id, Type: "album", Status: domain.JobRunning, TotalItems: 10},
				Items:       items,
				EventCursor: 10,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	var (
		measuring atomic.Bool
		posts     atomic.Int64
		maxDurNS  atomic.Int64
		uiMu      sync.Mutex
	)
	postCh := make(chan func(), 4096)
	stopUI := make(chan struct{})
	uiDone := make(chan struct{})
	go func() {
		defer close(uiDone)
		for {
			select {
			case <-stopUI:
				return
			case fn := <-postCh:
				t0 := time.Now()
				uiMu.Lock()
				fn()
				uiMu.Unlock()
				if measuring.Load() {
					posts.Add(1)
					d := time.Since(t0).Nanoseconds()
					for {
						cur := maxDurNS.Load()
						if d <= cur || maxDurNS.CompareAndSwap(cur, d) {
							break
						}
					}
				}
			}
		}
	}()

	s := New(func(fn func()) {
		select {
		case postCh <- fn:
		case <-stopUI:
		}
	}, nil)
	cl, err := client.NewWith(srv.URL, srv.Client().Transport)
	if err != nil {
		tb.Fatal(err)
	}
	uiMu.Lock()
	s.Connect(cl)
	uiMu.Unlock()

	deadline := time.Now().Add(5 * time.Second)
	for int(subscribed.Load()) < numJobs {
		if time.Now().After(deadline) {
			tb.Fatalf("only %d/%d followers subscribed", subscribed.Load(), numJobs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Let initial Detail flushes settle before measuring steady-state storm.
	time.Sleep(80 * time.Millisecond)

	measuring.Store(true)
	close(startEmit)
	time.Sleep(duration)
	measuring.Store(false)
	close(stopEmit)

	uiMu.Lock()
	s.Close()
	uiMu.Unlock()
	close(stopUI)
	<-uiDone

	return posts.Load(), time.Duration(maxDurNS.Load()), eventSeq.Load()
}

func BenchmarkSixJobSSEStormCoalescing(b *testing.B) {
	const dur = 1 * time.Second
	var totalPosts, totalEvents int64
	var maxDur time.Duration
	b.ResetTimer()
	for range b.N {
		posts, mDur, evs := runSixJobSSEStormMeasure(b, 6, 60, dur)
		totalPosts += posts
		totalEvents += evs
		if mDur > maxDur {
			maxDur = mDur
		}
	}
	b.StopTimer()
	avgPosts := float64(totalPosts) / float64(b.N)
	avgEvents := float64(totalEvents) / float64(b.N)
	b.ReportMetric(avgPosts/dur.Seconds(), "ui_posts/s")
	b.ReportMetric(avgEvents/dur.Seconds(), "events/s")
	b.ReportMetric(float64(maxDur.Microseconds()), "max_post_us")
}

// TestStoreSharedSSEBatcherCoalescesSixJobStorm verifies that 6 concurrent
// active job followers emitting 60 ev/s each coalesce through ONE store-wide
// 33ms batcher into <= 35 UI-thread commits/s instead of 60-140+/s.
func TestStoreSharedSSEBatcherCoalescesSixJobStorm(t *testing.T) {
	t.Parallel()
	const dur = 600 * time.Millisecond
	posts, _, events := runSixJobSSEStormMeasure(t, 6, 60, dur)
	if events < 100 {
		t.Fatalf("too few events emitted during storm: %d", events)
	}
	postsPerSec := float64(posts) / dur.Seconds()
	if postsPerSec > 35 {
		t.Fatalf("6-job SSE storm triggered %.1f UI posts/s (posts=%d over %v), want <= 35/s", postsPerSec, posts, dur)
	}
	if posts == 0 {
		t.Fatal("6-job SSE storm delivered 0 UI posts")
	}
}

// TestStoreSharedSSEBatcherPreservesEpochAndCancelFences verifies that the
// shared store-wide SSE batcher honors per-follower cancellation, dbEpoch
// replacement fences (#768), and feed-message ordering barriers.
func TestStoreSharedSSEBatcherPreservesEpochAndCancelFences(t *testing.T) {
	t.Parallel()
	s, _ := newTestStore(t)
	s.ApplySnapshot(client.DownloadList{
		Downloads: []domain.Job{
			{ID: "j1", Status: domain.JobRunning, TotalItems: 1},
			{ID: "j2", Status: domain.JobRunning, TotalItems: 1},
		},
		StatusCounts: domain.JobStatusCounts{Running: 2, Total: 2},
		EventCursor:  10,
	})
	s.applyDetail("j1", client.DownloadDetail{
		Job:         domain.Job{ID: "j1", Status: domain.JobRunning, TotalItems: 1},
		Items:       []domain.JobItem{{ID: "i1", JobID: "j1", Index: 1, Status: domain.ItemDownloading}},
		EventCursor: 10,
	})
	s.applyDetail("j2", client.DownloadDetail{
		Job:         domain.Job{ID: "j2", Status: domain.JobRunning, TotalItems: 1},
		Items:       []domain.JobItem{{ID: "i2", JobID: "j2", Index: 1, Status: domain.ItemDownloading}},
		EventCursor: 10,
	})

	liveCtx := context.Background()
	cancelledCtx, cancel := context.WithCancel(liveCtx)
	cancel()
	curEpoch := s.DBEpoch()

	mkItemEv := func(jobID, itemID string, evID int64, pct float64) decodedJobEvent {
		it := domain.JobItem{
			ID: itemID, JobID: jobID, Index: 1, Status: domain.ItemDownloading,
			Progress: domain.ItemProgress{Resolved: true, Download: pct},
		}
		return decodeJobEvent(jobID, domain.Event{
			ID: evID, JobID: jobID, ItemID: itemID, Type: domain.EventItemProgress, Payload: mustJSON(it),
		})
	}

	// Interleave live j1/j2 events with a cancelled follower's event and a
	// stale-epoch event, plus a feed delete barrier for j2.
	s.applySSEBatch([]sseBatchItem{
		{kind: sseBatchJob, ctx: liveCtx, epoch: curEpoch, jobID: "j1", event: mkItemEv("j1", "i1", 11, 0.25)},
		{kind: sseBatchJob, ctx: liveCtx, epoch: curEpoch, jobID: "j2", event: mkItemEv("j2", "i2", 12, 0.50)},
		{kind: sseBatchJob, ctx: liveCtx, epoch: curEpoch, jobID: "j1", event: mkItemEv("j1", "i1", 13, 0.75)},
		{kind: sseBatchJob, ctx: cancelledCtx, epoch: curEpoch, jobID: "j1", event: mkItemEv("j1", "i1", 14, 0.99)},
		{kind: sseBatchJob, ctx: liveCtx, epoch: curEpoch + 99, jobID: "j1", event: mkItemEv("j1", "i1", 15, 0.99)},
		{kind: sseBatchFeed, ctx: liveCtx, feed: decodedFeedMsg{msg: domain.DownloadFeedMessage{
			EventID: 16, Type: "download_deleted", JobID: "j2",
			StatusCounts: domain.JobStatusCounts{Running: 1, Total: 1},
		}}},
		// Event for deleted j2 after the feed barrier must not resurrect j2.
		{kind: sseBatchJob, ctx: liveCtx, epoch: curEpoch, jobID: "j2", event: mkItemEv("j2", "i2", 17, 0.90)},
	})

	if got := s.Job("j1").Items[0].Progress.Download; got != 0.75 {
		t.Fatalf("j1 download progress = %.2f, want 0.75 (cancelled/stale-epoch events must be dropped)", got)
	}
	if s.Job("j2") != nil {
		t.Fatal("j2 was not deleted at feed barrier or was resurrected by trailing job event")
	}
	if !s.isJobDeleted("j2") {
		t.Fatal("j2 deletion tombstone missing after feed barrier")
	}
}

// TestStoreCloseDoesNotDeadlockWithSyncPostFlush guards against ABBA deadlock
// between sseBatcher.flush() (holding batcher.mu while calling a synchronous
// UI-locked post) and UI-thread Close()/Connect(nil) -> reset().
func TestStoreCloseDoesNotDeadlockWithSyncPostFlush(t *testing.T) {
	t.Parallel()
	var (
		uiMu     sync.Mutex
		inPost   = make(chan struct{})
		postOnce sync.Once
	)
	s := New(func(fn func()) {
		postOnce.Do(func() { close(inPost) })
		uiMu.Lock()
		fn()
		uiMu.Unlock()
	}, nil)

	// Simulate an active connection with a shared batcher.
	ctx, cancel := context.WithCancel(context.Background())
	s.ctx, s.cancel = ctx, cancel
	b := s.newSharedSSEBatcher(ctx)
	s.sseBatch = b
	b.push(sseBatchItem{
		kind: sseBatchFeed,
		ctx:  ctx,
		feed: decodedFeedMsg{msg: domain.DownloadFeedMessage{EventID: 1, Type: "download_deleted", JobID: "x"}},
	})

	// Hold uiMu on the "UI thread" so background flush() blocks inside post()
	// while still holding b.mu, then call s.Close() under uiMu.
	uiMu.Lock()
	flushDone := make(chan struct{})
	go func() {
		b.flush()
		close(flushDone)
	}()
	select {
	case <-inPost:
	case <-time.After(3 * time.Second):
		uiMu.Unlock()
		t.Fatal("flush did not reach post")
	}

	closeDone := make(chan struct{})
	go func() {
		s.Close()
		close(closeDone)
	}()
	select {
	case <-closeDone:
	case <-time.After(3 * time.Second):
		uiMu.Unlock()
		t.Fatal("Store.Close() deadlocked against in-flight sseBatcher.flush()")
	}
	uiMu.Unlock()

	select {
	case <-flushDone:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight sseBatcher.flush() did not unwind after UI lock release")
	}
}
