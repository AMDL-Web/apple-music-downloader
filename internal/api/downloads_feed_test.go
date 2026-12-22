package api

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/jobs"
)

// TestDownloadsFeedPushesUpsertsAndDeletes exercises the overview SSE feed:
// initial backlog upsert from a cursor, live upsert on a new milestone, and a
// live delete notification. Deletes carry a persisted tombstone cursor so a
// client can resume past them.
func TestDownloadsFeedPushesUpsertsAndDeletes(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})

	ctx := context.Background()
	job1 := domain.Job{ID: "job1", Input: "song|us|1", Type: "song", CanonicalKey: "song:1", Status: domain.JobCompleted}
	if err := store.CreateJob(ctx, job1); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddEvent(ctx, domain.Event{JobID: job1.ID, Type: "job_finished", Message: "completed"}); err != nil {
		t.Fatal(err)
	}

	ts := newHTTPServer(t, server.Routes())
	defer ts.Close()
	getCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(getCtx, http.MethodGet, ts.URL+"/api/v1/downloads/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	reader := bufio.NewReader(resp.Body)

	readMessage := func() (string, domain.DownloadFeedMessage) {
		t.Helper()
		var eventType string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read feed: %v", err)
			}
			if after, ok := strings.CutPrefix(line, "event: "); ok {
				eventType = strings.TrimSpace(after)
			}
			if after, ok := strings.CutPrefix(line, "data: "); ok {
				var msg domain.DownloadFeedMessage
				if err := json.Unmarshal([]byte(strings.TrimSpace(after)), &msg); err != nil {
					t.Fatalf("bad feed JSON %q: %v", after, err)
				}
				return eventType, msg
			}
		}
	}

	// Backlog: the persisted job_finished milestone yields an upsert for job1.
	et, msg := readMessage()
	if et != "download_upserted" || msg.Job == nil || msg.Job.ID != "job1" {
		t.Fatalf("first message = %s %+v, want download_upserted for job1", et, msg)
	}
	if msg.EventID == 0 {
		t.Fatal("upsert event_id = 0, want the milestone's cursor")
	}
	if msg.StatusCounts != (domain.JobStatusCounts{Completed: 1, Total: 1}) {
		t.Fatalf("backlog status_counts = %+v, want completed=1 total=1", msg.StatusCounts)
	}

	// Live upsert: a new job's milestone wakes the feed.
	job2 := domain.Job{ID: "job2", Input: "song|us|2", Type: "song", CanonicalKey: "song:2", Status: domain.JobRunning}
	if err := store.CreateJob(ctx, job2); err != nil {
		t.Fatal(err)
	}
	if err := manager.Event(ctx, domain.Event{JobID: job2.ID, Type: "job_started", Message: "job started"}); err != nil {
		t.Fatal(err)
	}
	et, msg = readMessage()
	if et != "download_upserted" || msg.Job == nil || msg.Job.ID != "job2" {
		t.Fatalf("live message = %s %+v, want download_upserted for job2", et, msg)
	}
	if msg.StatusCounts != (domain.JobStatusCounts{Completed: 1, Running: 1, Total: 2}) {
		t.Fatalf("live status_counts = %+v, want completed=1 running=1 total=2", msg.StatusCounts)
	}
	upsertID := msg.EventID

	// Live delete: removing a terminal job pushes download_deleted with the
	// persisted tombstone event_id.
	if err := manager.Delete(ctx, job1.ID); err != nil {
		t.Fatal(err)
	}
	et, msg = readMessage()
	// Delete also invalidates stats. If it lands between the previous
	// milestone drain and pushInvalidations, the beacon arrives first.
	if et == "state_invalidated" {
		if msg.Invalidation == nil || msg.Invalidation.Domain != domain.StateStats || msg.EventID != upsertID {
			t.Fatalf("unexpected pre-delete invalidation: %+v at cursor %d, want stats at %d", msg.Invalidation, msg.EventID, upsertID)
		}
		et, msg = readMessage()
	}
	if et != "download_deleted" || msg.JobID != "job1" {
		t.Fatalf("delete message = %s %+v, want download_deleted for job1", et, msg)
	}
	if msg.EventID <= upsertID {
		t.Fatalf("delete event_id = %d, want persisted tombstone after %d", msg.EventID, upsertID)
	}
	if msg.StatusCounts != (domain.JobStatusCounts{Running: 1, Total: 1}) {
		t.Fatalf("delete status_counts = %+v, want running=1 total=1", msg.StatusCounts)
	}
}

func TestDownloadsFeedReplaysDeleteAfterSnapshotCursor(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})

	ctx := context.Background()
	job := domain.Job{ID: "job1", Input: "song|us|1", Type: "song", CanonicalKey: "song:1", Status: domain.JobCompleted}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	finished, err := store.AddEvent(ctx, domain.Event{JobID: job.ID, Type: "job_finished"})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Delete(ctx, job.ID); err != nil {
		t.Fatal(err)
	}

	ts := newHTTPServer(t, server.Routes())
	defer ts.Close()
	getCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(getCtx, http.MethodGet, ts.URL+"/api/v1/downloads/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Last-Event-ID", strconv.FormatInt(finished.ID, 10))
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)

	var sseID int64
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read feed: %v", err)
		}
		if after, ok := strings.CutPrefix(line, "id: "); ok {
			sseID, _ = strconv.ParseInt(strings.TrimSpace(after), 10, 64)
		}
		if after, ok := strings.CutPrefix(line, "data: "); ok {
			var msg domain.DownloadFeedMessage
			if err := json.Unmarshal([]byte(strings.TrimSpace(after)), &msg); err != nil {
				t.Fatalf("bad feed JSON %q: %v", after, err)
			}
			if msg.Type != "download_deleted" || msg.JobID != job.ID {
				t.Fatalf("message = %+v, want replayed delete for %s", msg, job.ID)
			}
			if msg.EventID <= finished.ID || sseID != msg.EventID {
				t.Fatalf("delete cursor = event_id %d / id: %d, want tombstone after %d", msg.EventID, sseID, finished.ID)
			}
			if msg.StatusCounts != (domain.JobStatusCounts{}) {
				t.Fatalf("replayed delete status_counts = %+v, want all zero", msg.StatusCounts)
			}
			return
		}
	}
}

// TestDownloadsFeedBatchUsesPerJobCursor guards the resume-cursor bug two
// reviewers caught: when one drain batch contains milestones for several jobs,
// each download_upserted must carry that job's own milestone id, not the
// batch-wide max. Otherwise a client that disconnects after an earlier message
// resumes past the later jobs' ids and skips them permanently (the query is
// strict id>afterID). Events are seeded before the connection so they all land
// in a single initial drain batch.
func TestDownloadsFeedBatchUsesPerJobCursor(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})

	ctx := context.Background()
	for _, id := range []string{"jobA", "jobB"} {
		if err := store.CreateJob(ctx, domain.Job{ID: id, Input: "song|us|" + id, Type: "song", CanonicalKey: "song:" + id, Status: domain.JobRunning}); err != nil {
			t.Fatal(err)
		}
	}
	evA, err := store.AddEvent(ctx, domain.Event{JobID: "jobA", Type: "job_started"})
	if err != nil {
		t.Fatal(err)
	}
	evB, err := store.AddEvent(ctx, domain.Event{JobID: "jobB", Type: "job_started"})
	if err != nil {
		t.Fatal(err)
	}
	if evA.ID >= evB.ID {
		t.Fatalf("expected evA.ID < evB.ID, got %d, %d", evA.ID, evB.ID)
	}

	ts := newHTTPServer(t, server.Routes())
	defer ts.Close()
	getCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(getCtx, http.MethodGet, ts.URL+"/api/v1/downloads/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)

	// Read one SSE message, returning both its id: line and decoded data.
	readMessage := func() (int64, domain.DownloadFeedMessage) {
		t.Helper()
		var sseID int64
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read feed: %v", err)
			}
			if after, ok := strings.CutPrefix(line, "id: "); ok {
				sseID, _ = strconv.ParseInt(strings.TrimSpace(after), 10, 64)
			}
			if after, ok := strings.CutPrefix(line, "data: "); ok {
				var msg domain.DownloadFeedMessage
				if err := json.Unmarshal([]byte(strings.TrimSpace(after)), &msg); err != nil {
					t.Fatalf("bad feed JSON %q: %v", after, err)
				}
				return sseID, msg
			}
		}
	}

	// jobA came first (lower id) and must be sent first, carrying evA.ID — NOT
	// the batch max (evB.ID). This is the exact value a client's Last-Event-ID
	// would hold if it disconnected right here.
	sseID, msg := readMessage()
	if msg.Job == nil || msg.Job.ID != "jobA" {
		t.Fatalf("first message = %+v, want jobA", msg)
	}
	if msg.EventID != evA.ID || sseID != evA.ID {
		t.Fatalf("jobA cursor = event_id %d / id: %d, want %d (its own event, not batch max %d)", msg.EventID, sseID, evA.ID, evB.ID)
	}

	sseID, msg = readMessage()
	if msg.Job == nil || msg.Job.ID != "jobB" {
		t.Fatalf("second message = %+v, want jobB", msg)
	}
	if msg.EventID != evB.ID || sseID != evB.ID {
		t.Fatalf("jobB cursor = event_id %d / id: %d, want %d", msg.EventID, sseID, evB.ID)
	}
}

func TestDownloadsFeedReplaysMilestonesAcrossDatabasePages(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	job := domain.Job{ID: "paged-feed", Input: "song|us|1", Type: "song", Status: domain.JobRunning}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	var boundaryID, finalID int64
	for i := 0; i < streamEventPageSize+1; i++ {
		ev, err := store.AddEvent(ctx, domain.Event{JobID: job.ID, Type: "job_started"})
		if err != nil {
			t.Fatal(err)
		}
		if i == streamEventPageSize-1 {
			boundaryID = ev.ID
		}
		finalID = ev.ID
	}

	hub := events.NewHub()
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)})
	sink := &recordingSink{onSend: func(n int) {
		if n == 2 {
			cancel()
		}
	}}
	server.runDownloadsFeed(ctx, sink, 0, make(chan struct{}), nil, streamTicks{})
	var got []domain.DownloadFeedMessage
	for _, frame := range sink.frames {
		var msg domain.DownloadFeedMessage
		if err := json.Unmarshal(frame.data, &msg); err != nil {
			t.Fatal(err)
		}
		got = append(got, msg)
	}
	if len(got) != 2 || got[0].EventID != boundaryID || got[1].EventID != finalID {
		t.Fatalf("paged feed messages = %+v, want page cursors %d then %d", got, boundaryID, finalID)
	}
}

// An event filed after a job's tombstone (a motion artwork lookup racing the
// delete) must not hide the delete from a client replaying past both.
func TestDownloadsFeedDeletesAJobWhoseLatestEventFollowsItsTombstone(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	// The deadline ends the loop when no frame comes, so a regression fails
	// instead of hanging.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	job := domain.Job{ID: "raced", Input: "album|us|1", Type: "album", CanonicalKey: "album:1", Status: domain.JobCompleted}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	finished, err := store.AddEvent(ctx, domain.Event{JobID: job.ID, Type: domain.EventJobFinished})
	if err != nil {
		t.Fatal(err)
	}
	if err := manager.Delete(ctx, job.ID); err != nil {
		t.Fatal(err)
	}
	orphan, err := store.AddEvent(ctx, domain.Event{JobID: job.ID, Type: domain.EventMotionArtworkResolved, Phase: "motion_artwork"})
	if err != nil {
		t.Fatal(err)
	}

	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})
	sink := &recordingSink{onSend: func(int) { cancel() }}
	server.runDownloadsFeed(ctx, sink, finished.ID, make(chan struct{}), nil, streamTicks{})
	if len(sink.frames) != 1 {
		t.Fatalf("frames = %d, want one download_deleted", len(sink.frames))
	}
	var msg domain.DownloadFeedMessage
	if err := json.Unmarshal(sink.frames[0].data, &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Type != "download_deleted" || msg.JobID != job.ID || msg.EventID != orphan.ID {
		t.Fatalf("message = %+v, want download_deleted for %s at event %d", msg, job.ID, orphan.ID)
	}
}

// recordingSink is an sseSink that keeps every frame in memory.
type recordingSink struct {
	frames     []sseFrame
	keepalives int
	onSend     func(n int)
}

type sseFrame struct {
	id, name string
	data     []byte
}

func (r *recordingSink) send(id, name string, data []byte) error {
	r.frames = append(r.frames, sseFrame{id: id, name: name, data: append([]byte(nil), data...)})
	if r.onSend != nil {
		r.onSend(len(r.frames))
	}
	return nil
}

func (r *recordingSink) keepalive() error {
	r.keepalives++
	return nil
}

// TestDownloadsFeedFlushesHeadWithoutBacklog guards against the SSE feed
// withholding its 200 response head until the first change or the 10s
// keepalive: a client connecting when nothing is pending must still open
// promptly. The 3s deadline is below the keepalive interval, so it fails if
// the head isn't flushed up front.
func TestDownloadsFeedFlushesHeadWithoutBacklog(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})

	ts := newHTTPServer(t, server.Routes())
	defer ts.Close()
	getCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(getCtx, http.MethodGet, ts.URL+"/api/v1/downloads/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("feed did not return its response head before the deadline: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
}

// A running job's progress has no milestone, so the feed sends it on its
// progress tick, once per move: a tick with nothing new sends nothing.
func TestDownloadsFeedSendsARunningJobsProgressAsItMoves(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	job := domain.Job{ID: "moving", Input: "album|us|1", Type: "album", CanonicalKey: "album:1", Status: domain.JobRunning}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	done := domain.JobItem{ID: "i1", JobID: job.ID, Index: 1, Status: domain.ItemCompleted, Progress: domain.ItemProgress{Download: 1, Decrypt: 1, Resolved: true, Remuxed: true, Verified: true, Tagged: true, Saved: true}}
	busy := domain.JobItem{ID: "i2", JobID: job.ID, Index: 2, Status: domain.ItemDownloading, Progress: domain.ItemProgress{Resolved: true, Download: 0.2}}
	for _, it := range []domain.JobItem{done, busy} {
		if err := store.CreateItem(ctx, it); err != nil {
			t.Fatal(err)
		}
	}

	hub := events.NewHub()
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)})
	ticks := make(chan time.Time)
	sent := make(chan struct{}, 4)
	sink := &recordingSink{onSend: func(int) { sent <- struct{}{} }}
	go func() {
		defer cancel()
		ticks <- time.Now()
		<-sent
		ticks <- time.Now() // nothing moved
		busy.Progress.Download = 0.8
		if err := store.UpdateItem(ctx, busy); err != nil {
			t.Error(err)
			return
		}
		ticks <- time.Now()
		<-sent
	}()
	server.runDownloadsFeed(ctx, sink, 0, make(chan struct{}), nil, streamTicks{progress: ticks})

	var got []float64
	for _, frame := range sink.frames {
		var msg domain.DownloadFeedMessage
		if err := json.Unmarshal(frame.data, &msg); err != nil {
			t.Fatal(err)
		}
		if msg.Type != "download_upserted" || msg.Job == nil || msg.Job.Progress == nil || msg.StatusCounts.Running != 1 {
			t.Fatalf("message = %+v", msg)
		}
		got = append(got, *msg.Job.Progress)
	}
	if len(got) != 2 || !(got[0] > 0.5 && got[0] < got[1] && got[1] < 1) {
		t.Fatalf("progress sent = %v, want two rising values between one track and two", got)
	}
}

// TestDownloadsFeedPushesStateInvalidations verifies that control-plane writes
// broadcast lightweight state_invalidated beacons over /downloads/events with
// accurate global status_counts and without advancing Last-Event-ID, and that
// newly connected streams do not replay pre-existing invalidations.
func TestDownloadsFeedPushesStateInvalidations(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})

	ctx := context.Background()
	job := domain.Job{ID: "job-inv", Input: "song|us|1", Type: "song", CanonicalKey: "song:1", Status: domain.JobCompleted}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	ev, err := store.AddEvent(ctx, domain.Event{JobID: job.ID, Type: domain.EventJobFinished})
	if err != nil {
		t.Fatal(err)
	}
	// Pre-connect invalidation must NOT be replayed when the SSE stream opens.
	hub.Invalidate(domain.StateHooks)

	ts := newHTTPServer(t, server.Routes())
	defer ts.Close()
	getCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(getCtx, http.MethodGet, ts.URL+"/api/v1/downloads/events?cursor="+strconv.FormatInt(ev.ID, 10), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	reader := bufio.NewReader(resp.Body)

	readFrame := func() (int64, string, domain.DownloadFeedMessage) {
		t.Helper()
		var sseID int64
		var eventType string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read feed: %v", err)
			}
			if after, ok := strings.CutPrefix(line, "id: "); ok {
				sseID, _ = strconv.ParseInt(strings.TrimSpace(after), 10, 64)
			}
			if after, ok := strings.CutPrefix(line, "event: "); ok {
				eventType = strings.TrimSpace(after)
			}
			if after, ok := strings.CutPrefix(line, "data: "); ok {
				var msg domain.DownloadFeedMessage
				if err := json.Unmarshal([]byte(strings.TrimSpace(after)), &msg); err != nil {
					t.Fatalf("bad feed JSON %q: %v", after, err)
				}
				return sseID, eventType, msg
			}
		}
	}

	// Mutate runtime config via PUT /api/v1/config -> expect config + system invalidations.
	putReq, err := http.NewRequestWithContext(getCtx, http.MethodPut, ts.URL+"/api/v1/config", strings.NewReader(`{"download":{"overwrite_existing":true}}`))
	if err != nil {
		t.Fatal(err)
	}
	putReq.Header.Set("Content-Type", "application/json")
	putResp, err := ts.Client().Do(putReq)
	if err != nil {
		t.Fatal(err)
	}
	putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /config status = %d, want 200", putResp.StatusCode)
	}

	seen := map[domain.StateDomain]uint64{}
	for len(seen) < 2 {
		sseID, eventType, msg := readFrame()
		if eventType != "state_invalidated" || msg.Type != "state_invalidated" || msg.Invalidation == nil {
			t.Fatalf("unexpected frame: event=%q msg=%+v", eventType, msg)
		}
		if sseID != ev.ID || msg.EventID != ev.ID {
			t.Fatalf("invalidation moved cursor: id=%d event_id=%d, want %d", sseID, msg.EventID, ev.ID)
		}
		if msg.StatusCounts != (domain.JobStatusCounts{Completed: 1, Total: 1}) {
			t.Fatalf("invalidation status_counts = %+v, want completed=1 total=1", msg.StatusCounts)
		}
		seen[msg.Invalidation.Domain] = msg.Invalidation.Rev
	}
	if seen[domain.StateConfig] != 1 || seen[domain.StateSystem] != 1 {
		t.Fatalf("config update invalidated %+v, want config@1 and system@1", seen)
	}
	if _, replayed := seen[domain.StateHooks]; replayed {
		t.Fatalf("pre-connect hooks invalidation was replayed: %+v", seen)
	}

	// Hook outcome event pushes stats invalidation with unchanged cursor.
	hub.Publish(domain.Event{ID: ev.ID + 1, JobID: job.ID, Type: domain.EventHookSucceeded})
	sseID, eventType, msg := readFrame()
	if eventType != "state_invalidated" || msg.Invalidation == nil || msg.Invalidation.Domain != domain.StateStats || msg.Invalidation.Rev != 1 {
		t.Fatalf("hook_succeeded frame = %q %+v, want state_invalidated stats@1", eventType, msg)
	}
	if sseID != ev.ID || msg.EventID != ev.ID {
		t.Fatalf("stats invalidation moved cursor: id=%d event_id=%d, want %d", sseID, msg.EventID, ev.ID)
	}
}

// TestDownloadsFeedDeliversInvalidationDuringSubscribeWindow ensures that an
// invalidation occurring after SubscribeAllWithState returns (e.g. while SSE
// headers flush) but before runDownloadsFeed starts its loop is pushed instead
// of being silently absorbed into the initial snapshot.
func TestDownloadsFeedDeliversInvalidationDuringSubscribeWindow(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)})

	// Pre-subscribe invalidation must not be replayed.
	hub.Invalidate(domain.StateHooks)
	wake, cancelSub, seenState := hub.SubscribeAllWithState()
	defer cancelSub()

	// Invalidation landing in the window between subscribe and runDownloadsFeed.
	hub.Invalidate(domain.StateAccounts)

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	sink := &recordingSink{onSend: func(int) { cancel() }}
	server.runDownloadsFeed(ctx, sink, 0, wake, seenState, streamTicks{})

	if len(sink.frames) != 1 {
		t.Fatalf("frames = %d, want 1 state_invalidated(accounts)", len(sink.frames))
	}
	var msg domain.DownloadFeedMessage
	if err := json.Unmarshal(sink.frames[0].data, &msg); err != nil {
		t.Fatal(err)
	}
	if msg.Type != "state_invalidated" || msg.Invalidation == nil || msg.Invalidation.Domain != domain.StateAccounts || msg.Invalidation.Rev != 1 {
		t.Fatalf("frame = %+v, want state_invalidated accounts@1", msg)
	}
}

// TestDownloadsFeedMixedPageBatchParity verifies that a single batched drain
// page containing mixed job upserts (across album, playlist, music-video, and
// missing-record jobs), explicit job deletions, missing-row tombstones, and
// record_changed upserts/deletes emits the exact expected SSE frames, cursors,
// status counts, and payloads.
func TestDownloadsFeedMixedPageBatchParity(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})

	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb-1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddPlaylist(ctx, db.PlaylistAdd{ID: "pl-1", Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddMusicVideo(ctx, db.MusicVideoAdd{ID: "mv-1", Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}

	// Jobs: album (running with item), playlist (completed), music-video (queued),
	// and a job pointing to a non-existent record (resource_updated must be silently omitted).
	for _, j := range []domain.Job{
		{ID: "job-alb", Input: "album|us|alb-1", Type: "album", CanonicalKey: "album:alb-1", Status: domain.JobRunning, ResourceKind: domain.ResourceAlbum, ResourceID: "alb-1", TotalItems: 2, CreatedAt: now, UpdatedAt: now},
		{ID: "job-pl", Input: "playlist|us|pl-1", Type: "playlist", CanonicalKey: "playlist:pl-1", Status: domain.JobCompleted, ResourceKind: domain.ResourcePlaylist, ResourceID: "pl-1", CreatedAt: now, UpdatedAt: now},
		{ID: "job-mv", Input: "music-video|us|mv-1", Type: "music-video", CanonicalKey: "mv:mv-1", Status: domain.JobQueued, ResourceKind: domain.ResourceMusicVideo, ResourceID: "mv-1", CreatedAt: now, UpdatedAt: now},
		{ID: "job-orphan-rec", Input: "album|us|alb-gone", Type: "album", CanonicalKey: "album:alb-gone", Status: domain.JobCompleted, ResourceKind: domain.ResourceAlbum, ResourceID: "alb-gone", CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.CreateJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.CreateItem(ctx, domain.JobItem{
		ID: "item-1", JobID: "job-alb", Index: 1, Status: domain.ItemCompleted,
		Progress: domain.ItemProgress{Download: 1, Decrypt: 1, Resolved: true, Remuxed: true, Verified: true, Tagged: true, Saved: true},
	}); err != nil {
		t.Fatal(err)
	}

	// Emit milestones in deterministic order:
	evAlb, err := store.AddEvent(ctx, domain.Event{JobID: "job-alb", Type: domain.EventJobStarted})
	if err != nil {
		t.Fatal(err)
	}
	evDel, err := store.AddEvent(ctx, domain.Event{JobID: "job-tombstone", Type: domain.EventJobDeleted})
	if err != nil {
		t.Fatal(err)
	}
	evMissingRow, err := store.AddEvent(ctx, domain.Event{JobID: "job-missing-row", Type: domain.EventJobFinished})
	if err != nil {
		t.Fatal(err)
	}
	evPL, err := store.AddEvent(ctx, domain.Event{JobID: "job-pl", Type: domain.EventJobFinished})
	if err != nil {
		t.Fatal(err)
	}
	evMV, err := store.AddEvent(ctx, domain.Event{JobID: "job-mv", Type: domain.EventJobQueued})
	if err != nil {
		t.Fatal(err)
	}
	evOrphanRec, err := store.AddEvent(ctx, domain.Event{JobID: "job-orphan-rec", Type: domain.EventJobFinished})
	if err != nil {
		t.Fatal(err)
	}
	plChange, _ := json.Marshal(domain.RecordChange{ResourceKind: domain.ResourcePlaylist, ResourceID: "pl-1"})
	evRecUpd, err := store.AddEvent(ctx, domain.Event{Type: domain.EventRecordChanged, Payload: plChange})
	if err != nil {
		t.Fatal(err)
	}
	albGone, _ := json.Marshal(domain.RecordChange{ResourceKind: domain.ResourceAlbum, ResourceID: "alb-deleted"})
	evRecDel, err := store.AddEvent(ctx, domain.Event{Type: domain.EventRecordChanged, Payload: albGone})
	if err != nil {
		t.Fatal(err)
	}

	// Expected frames (11 total):
	// 1-2: job-alb (download_upserted + resource_updated alb-1)
	// 3:   job-tombstone (download_deleted)
	// 4:   job-missing-row (download_deleted fallback)
	// 5-6: job-pl (download_upserted + resource_updated pl-1)
	// 7-8: job-mv (download_upserted + resource_updated mv-1)
	// 9:   job-orphan-rec (download_upserted only; missing record silently omitted)
	// 10:  record_changed pl-1 (resource_updated)
	// 11:  record_changed alb-deleted (resource_deleted)
	const wantFrames = 11
	runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sink := &recordingSink{onSend: func(n int) {
		if n >= wantFrames {
			cancel()
		}
	}}
	server.runDownloadsFeed(runCtx, sink, 0, make(chan struct{}), nil, streamTicks{})

	if len(sink.frames) != wantFrames {
		t.Fatalf("frames = %d, want %d", len(sink.frames), wantFrames)
	}

	wantCounts := domain.JobStatusCounts{Queued: 1, Running: 1, Completed: 2, Total: 4}
	type frameExpect struct {
		typ     string
		eventID int64
		jobID   string
		resKind domain.ResourceKind
		resID   string
	}
	want := []frameExpect{
		{"download_upserted", evAlb.ID, "job-alb", "", ""},
		{"resource_updated", evAlb.ID, "", domain.ResourceAlbum, "alb-1"},
		{"download_deleted", evDel.ID, "job-tombstone", "", ""},
		{"download_deleted", evMissingRow.ID, "job-missing-row", "", ""},
		{"download_upserted", evPL.ID, "job-pl", "", ""},
		{"resource_updated", evPL.ID, "", domain.ResourcePlaylist, "pl-1"},
		{"download_upserted", evMV.ID, "job-mv", "", ""},
		{"resource_updated", evMV.ID, "", domain.ResourceMusicVideo, "mv-1"},
		{"download_upserted", evOrphanRec.ID, "job-orphan-rec", "", ""},
		{"resource_updated", evRecUpd.ID, "", domain.ResourcePlaylist, "pl-1"},
		{"resource_deleted", evRecDel.ID, "", domain.ResourceAlbum, "alb-deleted"},
	}

	for i, w := range want {
		frame := sink.frames[i]
		if frame.name != w.typ || frame.id != strconv.FormatInt(w.eventID, 10) {
			t.Fatalf("frame[%d] header = (event=%q, id=%q), want (%q, %d)", i, frame.name, frame.id, w.typ, w.eventID)
		}
		var msg domain.DownloadFeedMessage
		if err := json.Unmarshal(frame.data, &msg); err != nil {
			t.Fatalf("frame[%d] unmarshal: %v", i, err)
		}
		if msg.Type != w.typ || msg.EventID != w.eventID || msg.StatusCounts != wantCounts {
			t.Fatalf("frame[%d] = (type=%q, event_id=%d, counts=%+v), want (%q, %d, %+v)",
				i, msg.Type, msg.EventID, msg.StatusCounts, w.typ, w.eventID, wantCounts)
		}
		if w.typ == "download_upserted" {
			if msg.Job == nil || msg.Job.ID != w.jobID {
				t.Fatalf("frame[%d] job = %+v, want %s", i, msg.Job, w.jobID)
			}
			// Verify exact parity with single-item jobSnapshot.
			single, err := server.jobSnapshot(ctx, w.jobID)
			if err != nil {
				t.Fatalf("jobSnapshot(%s): %v", w.jobID, err)
			}
			singleJSON, _ := json.Marshal(single)
			gotJSON, _ := json.Marshal(msg.Job)
			if !reflect.DeepEqual(gotJSON, singleJSON) {
				t.Fatalf("frame[%d] job JSON mismatch:\ngot:  %s\nwant: %s", i, gotJSON, singleJSON)
			}
		}
		if w.typ == "download_deleted" && msg.JobID != w.jobID {
			t.Fatalf("frame[%d] job_id = %q, want %q", i, msg.JobID, w.jobID)
		}
		if w.resKind != "" {
			if msg.ResourceKind != w.resKind || msg.ResourceID != w.resID {
				t.Fatalf("frame[%d] resource = (%q, %q), want (%q, %q)", i, msg.ResourceKind, msg.ResourceID, w.resKind, w.resID)
			}
			if w.typ == "resource_updated" && msg.Resource == nil {
				t.Fatalf("frame[%d] resource_updated has nil Resource", i)
			}
			if w.typ == "resource_deleted" && msg.Resource != nil {
				t.Fatalf("frame[%d] resource_deleted has non-nil Resource: %+v", i, msg.Resource)
			}
		}
	}
}

// TestDownloadsFeedCorruptRecordDoesNotStallPage guards against a single
// record with corrupt artwork or overrides JSON aborting the batch record
// lookup and permanently stalling the SSE drain cursor. Healthy terminal jobs
// on the same page must still be delivered, jobs referencing corrupt records
// must still emit download_upserted (skipping resource_updated), corrupt
// record_changed events must neither stall nor emit a false resource_deleted,
// and the cursor must advance past the page.
func TestDownloadsFeedCorruptRecordDoesNotStallPage(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "corrupt_feed.db")
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	for _, id := range []string{"alb-ok", "alb-bad-art"} {
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: id, WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.AddPlaylist(ctx, db.PlaylistAdd{ID: "pl-bad-ovr", Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"mv-ok", "mv-bad-art"} {
		if _, err := store.AddMusicVideo(ctx, db.MusicVideoAdd{ID: id, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	if _, err := raw.ExecContext(ctx, `UPDATE albums SET artwork = '{broken' WHERE id = ?`, "alb-bad-art"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE playlists SET overrides = '{broken' WHERE id = ?`, "pl-bad-ovr"); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `UPDATE music_videos SET artwork = '{broken' WHERE id = ?`, "mv-bad-art"); err != nil {
		t.Fatal(err)
	}

	for _, j := range []domain.Job{
		{ID: "job-ok-1", Input: "album|us|alb-ok", Type: "album", CanonicalKey: "album:alb-ok", Status: domain.JobCompleted, ResourceKind: domain.ResourceAlbum, ResourceID: "alb-ok", CreatedAt: now, UpdatedAt: now},
		{ID: "job-bad-art", Input: "album|us|alb-bad-art", Type: "album", CanonicalKey: "album:alb-bad-art", Status: domain.JobCompleted, ResourceKind: domain.ResourceAlbum, ResourceID: "alb-bad-art", CreatedAt: now, UpdatedAt: now},
		{ID: "job-bad-ovr", Input: "playlist|us|pl-bad-ovr", Type: "playlist", CanonicalKey: "playlist:pl-bad-ovr", Status: domain.JobCompleted, ResourceKind: domain.ResourcePlaylist, ResourceID: "pl-bad-ovr", CreatedAt: now, UpdatedAt: now},
		{ID: "job-ok-2", Input: "music-video|us|mv-ok", Type: "music-video", CanonicalKey: "mv:mv-ok", Status: domain.JobCompleted, ResourceKind: domain.ResourceMusicVideo, ResourceID: "mv-ok", CreatedAt: now, UpdatedAt: now},
	} {
		if err := store.CreateJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}

	evOK1, err := store.AddEvent(ctx, domain.Event{JobID: "job-ok-1", Type: domain.EventJobFinished})
	if err != nil {
		t.Fatal(err)
	}
	evBadArt, err := store.AddEvent(ctx, domain.Event{JobID: "job-bad-art", Type: domain.EventJobFinished})
	if err != nil {
		t.Fatal(err)
	}
	evBadOvr, err := store.AddEvent(ctx, domain.Event{JobID: "job-bad-ovr", Type: domain.EventJobFinished})
	if err != nil {
		t.Fatal(err)
	}
	mvBadPayload, _ := json.Marshal(domain.RecordChange{ResourceKind: domain.ResourceMusicVideo, ResourceID: "mv-bad-art"})
	if _, err := store.AddEvent(ctx, domain.Event{Type: domain.EventRecordChanged, Payload: mvBadPayload}); err != nil {
		t.Fatal(err)
	}
	albGonePayload, _ := json.Marshal(domain.RecordChange{ResourceKind: domain.ResourceAlbum, ResourceID: "alb-missing"})
	evAlbGone, err := store.AddEvent(ctx, domain.Event{Type: domain.EventRecordChanged, Payload: albGonePayload})
	if err != nil {
		t.Fatal(err)
	}
	evOK2, err := store.AddEvent(ctx, domain.Event{JobID: "job-ok-2", Type: domain.EventJobFinished})
	if err != nil {
		t.Fatal(err)
	}
	// Trailing corrupt record_changed at the end of the page must still advance
	// the cursor past itself so subsequent wakes only drain newer events.
	albBadTailPayload, _ := json.Marshal(domain.RecordChange{ResourceKind: domain.ResourceAlbum, ResourceID: "alb-bad-art"})
	if _, err := store.AddEvent(ctx, domain.Event{Type: domain.EventRecordChanged, Payload: albBadTailPayload}); err != nil {
		t.Fatal(err)
	}

	// Expected page-1 frames (7):
	// 1-2: job-ok-1 (download_upserted + resource_updated alb-ok)
	// 3:   job-bad-art (download_upserted only; corrupt artwork skipped)
	// 4:   job-bad-ovr (download_upserted only; corrupt overrides skipped)
	// --:  record_changed mv-bad-art (skipped; neither stalls nor emits resource_deleted)
	// 5:   record_changed alb-missing (resource_deleted)
	// 6-7: job-ok-2 (download_upserted + resource_updated mv-ok)
	// Plus 1 follow-up frame on wake (job-next, proving cursor advanced): 8 total.
	const page1Frames = 7
	const totalFrames = 8

	hub := events.NewHub()
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)})
	runCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	wake := make(chan struct{}, 1)
	page1Done := make(chan struct{}, 1)
	sink := &recordingSink{onSend: func(n int) {
		if n == page1Frames {
			select {
			case page1Done <- struct{}{}:
			default:
			}
		}
		if n >= totalFrames {
			cancel()
		}
	}}

	var evNextID atomic.Int64
	go func() {
		select {
		case <-page1Done:
		case <-runCtx.Done():
			return
		}
		if err := store.CreateJob(ctx, domain.Job{
			ID: "job-next", Input: "song|us|99", Type: "song", CanonicalKey: "song:99",
			Status: domain.JobCompleted, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Error(err)
			cancel()
			return
		}
		ev, err := store.AddEvent(ctx, domain.Event{JobID: "job-next", Type: domain.EventJobFinished})
		if err != nil {
			t.Error(err)
			cancel()
			return
		}
		evNextID.Store(ev.ID)
		wake <- struct{}{}
	}()

	server.runDownloadsFeed(runCtx, sink, 0, wake, nil, streamTicks{})

	if len(sink.frames) != totalFrames {
		t.Fatalf("frames = %d, want %d (cursor stalled on corrupt record)", len(sink.frames), totalFrames)
	}

	type frameExpect struct {
		typ     string
		eventID int64
		jobID   string
		resKind domain.ResourceKind
		resID   string
	}
	want := []frameExpect{
		{"download_upserted", evOK1.ID, "job-ok-1", "", ""},
		{"resource_updated", evOK1.ID, "", domain.ResourceAlbum, "alb-ok"},
		{"download_upserted", evBadArt.ID, "job-bad-art", "", ""},
		{"download_upserted", evBadOvr.ID, "job-bad-ovr", "", ""},
		{"resource_deleted", evAlbGone.ID, "", domain.ResourceAlbum, "alb-missing"},
		{"download_upserted", evOK2.ID, "job-ok-2", "", ""},
		{"resource_updated", evOK2.ID, "", domain.ResourceMusicVideo, "mv-ok"},
		{"download_upserted", evNextID.Load(), "job-next", "", ""},
	}
	for i, w := range want {
		var msg domain.DownloadFeedMessage
		if err := json.Unmarshal(sink.frames[i].data, &msg); err != nil {
			t.Fatalf("frame[%d] unmarshal: %v", i, err)
		}
		if msg.Type != w.typ || msg.EventID != w.eventID {
			t.Fatalf("frame[%d] = (type=%q, event_id=%d), want (%q, %d)", i, msg.Type, msg.EventID, w.typ, w.eventID)
		}
		if w.jobID != "" && (msg.Job == nil || msg.Job.ID != w.jobID) {
			t.Fatalf("frame[%d] job = %+v, want %q", i, msg.Job, w.jobID)
		}
		if w.resKind != "" && (msg.ResourceKind != w.resKind || msg.ResourceID != w.resID) {
			t.Fatalf("frame[%d] resource = (%q, %q), want (%q, %q)", i, msg.ResourceKind, msg.ResourceID, w.resKind, w.resID)
		}
	}
}

// TestDownloadsFeedDrainQueryCountBounded guards against per-item SQLite query
// fan-out inside drain(): draining 120 mixed job and record milestones across
// all three record kinds must issue a bounded constant number of SQLite
// queries rather than scaling linearly with item count.
func TestDownloadsFeedDrainQueryCountBounded(t *testing.T) {
	// Not parallel: installs a sqlite connection hook scoped to this test's DB path.
	dbPath := filepath.Join(t.TempDir(), "query_count.db")
	target := filepath.ToSlash(dbPath)
	var (
		counting    atomic.Bool
		selectCount atomic.Int64
	)
	sqlite.RegisterConnectionHook(func(conn sqlite.ExecQuerierContext, dsn string) error {
		if !strings.Contains(dsn, target) {
			return nil
		}
		reg, ok := conn.(sqlite.AuthorizerRegisterer)
		if !ok {
			return nil
		}
		return reg.RegisterAuthorizer(func(action sqlite.AuthorizerActionCode, _, _, _, _ string) sqlite.AuthorizerReturnCode {
			if counting.Load() && action == sqlite.AuthorizerActionCode(sqlite3.SQLITE_SELECT) {
				selectCount.Add(1)
			}
			return sqlite.AuthorizerReturnCode(sqlite3.SQLITE_OK)
		})
	})

	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	drainCount := func(n int) int64 {
		// Seed n new mixed milestones: jobs across album/playlist/music-video + record_changed.
		var expectedFrames int
		startID, err := store.LatestGlobalEventID(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < n; i++ {
			suffix := fmt.Sprintf("%d-%d", startID, i)
			var kind domain.ResourceKind
			switch i % 3 {
			case 0:
				kind = domain.ResourceAlbum
				if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "a-" + suffix, WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
					t.Fatal(err)
				}
			case 1:
				kind = domain.ResourcePlaylist
				if _, err := store.AddPlaylist(ctx, db.PlaylistAdd{ID: "p-" + suffix, Source: domain.SourceManual, Now: now}); err != nil {
					t.Fatal(err)
				}
			case 2:
				kind = domain.ResourceMusicVideo
				if _, err := store.AddMusicVideo(ctx, db.MusicVideoAdd{ID: "m-" + suffix, Source: domain.SourceManual, Now: now}); err != nil {
					t.Fatal(err)
				}
			}
			resID := map[domain.ResourceKind]string{
				domain.ResourceAlbum:      "a-" + suffix,
				domain.ResourcePlaylist:   "p-" + suffix,
				domain.ResourceMusicVideo: "m-" + suffix,
			}[kind]
			if i%4 == 0 {
				payload, _ := json.Marshal(domain.RecordChange{ResourceKind: kind, ResourceID: resID})
				if _, err := store.AddEvent(ctx, domain.Event{Type: domain.EventRecordChanged, Payload: payload}); err != nil {
					t.Fatal(err)
				}
				expectedFrames++
				continue
			}
			jobID := "j-" + suffix
			if err := store.CreateJob(ctx, domain.Job{
				ID: jobID, Input: string(kind) + "|us|" + resID, Type: string(kind), CanonicalKey: string(kind) + ":" + resID,
				Status: domain.JobRunning, ResourceKind: kind, ResourceID: resID, CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			if err := store.CreateItem(ctx, domain.JobItem{ID: "it-" + suffix, JobID: jobID, Index: 1, Status: domain.ItemCompleted}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.AddEvent(ctx, domain.Event{JobID: jobID, Type: domain.EventJobStarted}); err != nil {
				t.Fatal(err)
			}
			expectedFrames += 2
		}

		hub := events.NewHub()
		server := &Server{store: store, hub: hub, manager: jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)}
		runCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		sink := &recordingSink{onSend: func(count int) {
			if count >= expectedFrames {
				cancel()
			}
		}}
		selectCount.Store(0)
		counting.Store(true)
		server.runDownloadsFeed(runCtx, sink, startID, make(chan struct{}), nil, streamTicks{})
		counting.Store(false)
		if len(sink.frames) != expectedFrames {
			t.Fatalf("n=%d: sent %d frames, want %d", n, len(sink.frames), expectedFrames)
		}
		return selectCount.Load()
	}

	small := drainCount(24)
	large := drainCount(120)
	// A mixed page executes at most 8 top-level SQLite queries (events, status
	// counts, runs, run_items counts, run_items progress, and 1 per record kind).
	// Because SQLITE_SELECT also fires for correlated scalar subqueries (2 per
	// record kind) and IN-list planning, the authorizer sees a small constant
	// count (15) independent of item count N (vs. 600+ before batching).
	if small != large {
		t.Fatalf("SQLite SELECT count scaled with page size: n=24 -> %d, n=120 -> %d (want constant)", small, large)
	}
	if large > 16 {
		t.Fatalf("n=120 drained with %d SQLITE_SELECT authorizations, want <= 16 (<= 8 top-level queries)", large)
	}
}

// BenchmarkDownloadsFeedDrain measures draining one full mixed page of job
// milestones (with associated album/playlist/music-video records and items)
// and record_changed events through runDownloadsFeed.
func BenchmarkDownloadsFeedDrain(b *testing.B) {
	for _, n := range []int{256, 512} {
		b.Run(fmt.Sprintf("items=%d", n), func(b *testing.B) {
			store, err := db.Open(filepath.Join(b.TempDir(), "bench.db"))
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _ = store.Close() })

			ctx := context.Background()
			now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
			var expectedFrames int

			// Seed a mixed burst of n milestones:
			// - 60% jobs backed by album/playlist/music-video records (emit download_upserted + resource_updated)
			// - 20% record_changed events across all three kinds (emit resource_updated)
			// - 20% deleted job tombstones (emit download_deleted)
			for i := 0; i < n; i++ {
				switch i % 5 {
				case 0, 1, 2:
					var kind domain.ResourceKind
					resID := fmt.Sprintf("rec-%d", i)
					switch i % 3 {
					case 0:
						kind = domain.ResourceAlbum
						if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: resID, WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
							b.Fatal(err)
						}
					case 1:
						kind = domain.ResourcePlaylist
						if _, err := store.AddPlaylist(ctx, db.PlaylistAdd{ID: resID, Source: domain.SourceManual, Now: now}); err != nil {
							b.Fatal(err)
						}
					case 2:
						kind = domain.ResourceMusicVideo
						if _, err := store.AddMusicVideo(ctx, db.MusicVideoAdd{ID: resID, Source: domain.SourceManual, Now: now}); err != nil {
							b.Fatal(err)
						}
					}
					jobID := fmt.Sprintf("job-%d", i)
					job := domain.Job{
						ID:           jobID,
						Input:        string(kind) + "|us|" + resID,
						Type:         string(kind),
						CanonicalKey: string(kind) + ":" + resID,
						Status:       domain.JobRunning,
						ResourceKind: kind,
						ResourceID:   resID,
						CreatedAt:    now,
						UpdatedAt:    now,
					}
					if err := store.CreateJob(ctx, job); err != nil {
						b.Fatal(err)
					}
					if err := store.CreateItem(ctx, domain.JobItem{
						ID:       fmt.Sprintf("item-%d", i),
						JobID:    jobID,
						Index:    1,
						Status:   domain.ItemCompleted,
						Progress: domain.ItemProgress{Download: 1, Decrypt: 1, Resolved: true, Remuxed: true, Verified: true, Tagged: true, Saved: true},
					}); err != nil {
						b.Fatal(err)
					}
					if _, err := store.AddEvent(ctx, domain.Event{JobID: jobID, Type: domain.EventJobStarted}); err != nil {
						b.Fatal(err)
					}
					expectedFrames += 2 // download_upserted + resource_updated
				case 3:
					var kind domain.ResourceKind
					resID := fmt.Sprintf("chg-%d", i)
					switch i % 3 {
					case 0:
						kind = domain.ResourceAlbum
						if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: resID, WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
							b.Fatal(err)
						}
					case 1:
						kind = domain.ResourcePlaylist
						if _, err := store.AddPlaylist(ctx, db.PlaylistAdd{ID: resID, Source: domain.SourceManual, Now: now}); err != nil {
							b.Fatal(err)
						}
					case 2:
						kind = domain.ResourceMusicVideo
						if _, err := store.AddMusicVideo(ctx, db.MusicVideoAdd{ID: resID, Source: domain.SourceManual, Now: now}); err != nil {
							b.Fatal(err)
						}
					}
					payload, _ := json.Marshal(domain.RecordChange{ResourceKind: kind, ResourceID: resID})
					if _, err := store.AddEvent(ctx, domain.Event{Type: domain.EventRecordChanged, Payload: payload}); err != nil {
						b.Fatal(err)
					}
					expectedFrames++
				case 4:
					if _, err := store.AddEvent(ctx, domain.Event{JobID: fmt.Sprintf("del-%d", i), Type: domain.EventJobDeleted}); err != nil {
						b.Fatal(err)
					}
					expectedFrames++
				}
			}

			hub := events.NewHub()
			manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
			server := &Server{
				store:   store,
				hub:     hub,
				manager: manager,
			}

			wake := make(chan struct{})
			b.ResetTimer()
			for b.Loop() {
				runCtx, cancel := context.WithCancel(ctx)
				frames := 0
				sink := &recordingSink{onSend: func(count int) {
					frames = count
					if count >= expectedFrames {
						cancel()
					}
				}}
				server.runDownloadsFeed(runCtx, sink, 0, wake, nil, streamTicks{})
				cancel()
				if frames != expectedFrames {
					b.Fatalf("sent %d frames, want %d", frames, expectedFrames)
				}
			}
		})
	}
}
