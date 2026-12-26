package jobview

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
)

func TestWaitPendingFollowsExplicitLifecycleStates(t *testing.T) {
	t.Parallel()
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/library/pending/10":
			switch polls.Add(1) {
			case 1:
				fmt.Fprint(w, `{"pending_id":10,"kind":"song","catalog_id":"1680872726","status":"resolving","updated_at":"2026-10-30T10:00:00Z"}`)
			case 2:
				fmt.Fprint(w, `{"pending_id":10,"kind":"song","catalog_id":"1680872726","status":"queued_for_picker","resource":{"kind":"album","id":"1680872700"},"updated_at":"2026-10-30T10:00:01Z"}`)
			default:
				fmt.Fprint(w, `{"pending_id":10,"kind":"song","catalog_id":"1680872726","status":"job_created","resource":{"kind":"album","id":"1680872700"},"job_ids":["job_b","job_b","job_c"],"updated_at":"2026-10-30T10:00:02Z"}`)
			}
		case "/api/v1/library/pending/12":
			fmt.Fprint(w, `{"pending_id":12,"kind":"song","catalog_id":"1680872726","status":"completed","resource":{"kind":"album","id":"1680872700"},"already_downloaded":true,"updated_at":"2026-10-30T10:00:00Z"}`)
		case "/api/v1/library/pending/13":
			fmt.Fprint(w, `{"pending_id":13,"status":"removed","updated_at":"2026-10-30T10:00:00Z"}`)
		case "/api/v1/library/pending/14":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"resource_not_found","message":"no pending add 14"}}`)
		case "/api/v1/library/pending/15":
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"error":{"code":"store_error","message":"sqlite busy"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	// resolving -> queued_for_picker -> job_created (deduplicated).
	out, err := WaitPending(context.Background(), c, PendingTrack{PendingID: 10}, 2*time.Second, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("WaitPending(10) err = %v", err)
	}
	if out.Status != domain.PendingStatusJobCreated || !slices.Equal(out.JobIDs, []string{"job_b", "job_c"}) || out.JobID != "job_b" {
		t.Fatalf("WaitPending(10) = %+v", out)
	}
	if polls.Load() < 3 {
		t.Fatalf("expected >= 3 polls through resolving and queued_for_picker, got %d", polls.Load())
	}

	// completed + already_downloaded.
	done, err := WaitPending(context.Background(), c, PendingTrack{PendingID: 12}, 2*time.Second, 5*time.Millisecond)
	if err != nil || done.Status != domain.PendingStatusCompleted || !done.AlreadyDownloaded || done.Resource == nil || done.Resource.ID != "1680872700" {
		t.Fatalf("WaitPending(12) = %+v, err=%v", done, err)
	}

	// removed (explicit status and 404).
	for _, pid := range []int64{13, 14} {
		rem, err := WaitPending(context.Background(), c, PendingTrack{PendingID: pid}, 2*time.Second, 5*time.Millisecond)
		if err != nil || !rem.Removed || rem.Status != domain.PendingStatusRemoved {
			t.Fatalf("WaitPending(%d) = %+v, err=%v; want removed", pid, rem, err)
		}
	}

	// HTTP 500 must propagate as error, NEVER swallowed or masked as timeout.
	_, err = WaitPending(context.Background(), c, PendingTrack{PendingID: 15}, 2*time.Second, 5*time.Millisecond)
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) || apiErr.Status != http.StatusInternalServerError {
		t.Fatalf("WaitPending(15) err = %v, want 500 APIError", err)
	}
}

func TestWaitPendingBatchSharedDeadlineCancelAndLookOnce(t *testing.T) {
	t.Parallel()
	var lookOncePolls atomic.Int32
	cancelHit := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/library/pending/1", "/api/v1/library/pending/2", "/api/v1/library/pending/3":
			if r.URL.Path == "/api/v1/library/pending/1" {
				select {
				case cancelHit <- struct{}{}:
				default:
				}
			}
			fmt.Fprintf(w, `{"pending_id":%s,"status":"resolving","updated_at":"2026-10-30T10:00:00Z"}`, r.URL.Path[len("/api/v1/library/pending/"):])
		case "/api/v1/library/pending/20":
			lookOncePolls.Add(1)
			fmt.Fprint(w, `{"pending_id":20,"status":"job_created","job_ids":["job_fast"],"updated_at":"2026-10-30T10:00:00Z"}`)
		case "/api/v1/library/pending/21":
			lookOncePolls.Add(1)
			fmt.Fprint(w, `{"pending_id":21,"status":"queued_for_picker","updated_at":"2026-10-30T10:00:00Z"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	// 1. 3 unresolved tracks share ONE 120ms deadline (must NOT take 3x = 360ms).
	start := time.Now()
	outcomes, err := WaitPendingBatch(context.Background(), c, []PendingTrack{
		{PendingID: 1}, {PendingID: 2}, {PendingID: 3},
	}, 120*time.Millisecond, 10*time.Millisecond)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("WaitPendingBatch err = %v", err)
	}
	if elapsed > 300*time.Millisecond {
		t.Fatalf("3 tracks took %v for 120ms shared deadline; looks serialized", elapsed)
	}
	for i, o := range outcomes {
		if !o.TimedOut {
			t.Errorf("outcomes[%d] = %+v, want TimedOut=true", i, o)
		}
	}

	// Drain any signal from part 1 before testing cancellation.
	select {
	case <-cancelHit:
	default:
	}

	// 2. Parent cancellation returns context.Canceled (NOT TimedOut).
	pctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-cancelHit
		cancel()
	}()
	_, err = WaitPending(pctx, c, PendingTrack{PendingID: 1}, 5*time.Second, 10*time.Millisecond)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled WaitPending err = %v, want context.Canceled", err)
	}

	// 3. timeout=0 performs exactly one snapshot check per track.
	lookOncePolls.Store(0)
	snap, err := WaitPendingBatch(context.Background(), c, []PendingTrack{{PendingID: 20}, {PendingID: 21}}, 0, 10*time.Millisecond)
	if err != nil {
		t.Fatalf("timeout=0 err = %v", err)
	}
	if lookOncePolls.Load() != 2 {
		t.Fatalf("timeout=0 made %d polls, want 2", lookOncePolls.Load())
	}
	if snap[0].TimedOut || snap[0].JobID != "job_fast" {
		t.Fatalf("snap[0] = %+v, want settled job_fast", snap[0])
	}
	if !snap[1].TimedOut || snap[1].Status != domain.PendingStatusQueuedForPicker {
		t.Fatalf("snap[1] = %+v, want TimedOut queued_for_picker", snap[1])
	}
}

func TestWaitPendingBatchOver8TracksDoesNotStarveRemainingTracks(t *testing.T) {
	t.Parallel()
	const total = 20
	var polled [total + 1]atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var id int
		if _, err := fmt.Sscanf(r.URL.Path, "/api/v1/library/pending/%d", &id); err != nil || id < 1 || id > total {
			http.NotFound(w, r)
			return
		}
		polled[id].Add(1)
		// Tracks 1..8 stay resolving across the entire 300ms budget; tracks 9..20
		// resolve immediately on their first poll and must NOT be starved by 1..8.
		if id <= 8 {
			fmt.Fprintf(w, `{"pending_id":%d,"status":"resolving","updated_at":"2026-10-30T10:00:00Z"}`, id)
			return
		}
		fmt.Fprintf(w, `{"pending_id":%d,"status":"job_created","job_ids":["job_%02d"],"updated_at":"2026-10-30T10:00:00Z"}`, id, id)
	}))
	t.Cleanup(srv.Close)

	c, err := client.New(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	tracks := make([]PendingTrack, total)
	for i := range total {
		tracks[i] = PendingTrack{PendingID: int64(i + 1)}
	}
	outcomes, err := WaitPendingBatch(context.Background(), c, tracks, 300*time.Millisecond, 10*time.Millisecond)
	if err != nil {
		t.Fatalf("WaitPendingBatch(20) err = %v", err)
	}
	for i := range total {
		id := i + 1
		if polled[id].Load() == 0 {
			t.Errorf("track %d was starved (0 polls)", id)
		}
		if id <= 8 {
			if !outcomes[i].TimedOut {
				t.Errorf("track %d = %+v, want TimedOut=true", id, outcomes[i])
			}
		} else {
			wantJob := fmt.Sprintf("job_%02d", id)
			if outcomes[i].TimedOut || outcomes[i].JobID != wantJob {
				t.Errorf("track %d = %+v, want settled job %q", id, outcomes[i], wantJob)
			}
		}
	}
}
