package api

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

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
