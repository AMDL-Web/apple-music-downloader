package api

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"amdl/internal/client"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/hooks"
	"amdl/internal/jobs"
)

// TestEventsClosesWhenLiveJobBecomesTerminal guards the snapshot regression:
// a stream opened while a job was running used to retain that running Job
// value forever, so even after delivering job_finished it never closed.
func TestEventsClosesWhenLiveJobBecomesTerminal(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})

	ctx := context.Background()
	job := domain.Job{ID: "live-sse", Input: "song|us|1", Type: "song", Status: domain.JobRunning}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := manager.Event(ctx, domain.Event{JobID: job.ID, Type: "job_started", Message: "job started"}); err != nil {
		t.Fatal(err)
	}

	ts := newHTTPServer(t, server.Routes())
	defer ts.Close()
	streamCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/api/v1/downloads/"+job.ID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	reader := bufio.NewReader(resp.Body)
	readType := func() string {
		t.Helper()
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read SSE event: %v", err)
			}
			if value, ok := strings.CutPrefix(line, "event: "); ok {
				return strings.TrimSpace(value)
			}
		}
	}
	if got := readType(); got != "job_started" {
		t.Fatalf("first event = %q, want job_started", got)
	}

	job.Status = domain.JobCompleted
	job.UpdatedAt = time.Now().UTC()
	terminal, err := store.FinalizeJob(ctx, job, domain.Event{JobID: job.ID, Type: "job_finished", Message: "completed"})
	if err != nil {
		t.Fatal(err)
	}
	hub.Publish(terminal)
	if got := readType(); got != "job_finished" {
		t.Fatalf("second event = %q, want job_finished", got)
	}
	if _, err := io.ReadAll(reader); err != nil {
		t.Fatalf("stream did not close after live job became terminal: %v", err)
	}
}

func TestEventsRejectsTerminalJob(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})

	ctx := context.Background()
	job := domain.Job{ID: "done1", Input: "song|us|1", Type: "song", Status: domain.JobCompleted}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}

	recorder := requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/downloads/done1/events", "")
	if recorder.Code != http.StatusNoContent || recorder.Body.Len() != 0 {
		t.Fatalf("SSE subscribe to terminal job: status = %d body %q, want an empty %d", recorder.Code, recorder.Body.String(), http.StatusNoContent)
	}

	recorder = requestJSON(t, server.Routes(), http.MethodGet, "/api/v1/downloads/missing/events", "")
	assertErrorCode(t, recorder, http.StatusNotFound, "job_not_found")
}

// TestEventsReplaysBacklogForTerminalJobInsteadOfRejecting guards against the
// regression a PR reviewer caught: rejecting a terminal job's subscription
// before checking for undelivered backlog would let a client miss events it
// never saw (including the terminal event itself, in the narrow window where
// the status write and the terminal event write used to land as separate,
// non-atomic statements). A client that is not yet caught up must still get
// the backlog; only a client with nothing left to receive gets rejected.
func TestEventsReplaysBacklogForTerminalJobInsteadOfRejecting(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})

	ctx := context.Background()
	job := domain.Job{ID: "done2", Input: "song|us|1", Type: "song", Status: domain.JobCompleted}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := manager.Event(ctx, domain.Event{JobID: job.ID, Type: "job_started", Message: "job started"}); err != nil {
		t.Fatal(err)
	}
	stored, err := store.AddEvent(ctx, domain.Event{JobID: job.ID, Type: "job_finished", Message: "completed"})
	if err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/downloads/done2/events", nil)
	recorder := serve(t, server.Routes(), req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("SSE with pending backlog on terminal job: status = %d, want %d; body: %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), "job_started") || !strings.Contains(recorder.Body.String(), "job_finished") {
		t.Fatalf("SSE body missing backlog events: %s", recorder.Body.String())
	}

	// Fully caught up now: a fresh connection resuming at the terminal event
	// gets 204 No Content, which tells EventSource to stop reconnecting.
	req = httptest.NewRequest(http.MethodGet, "/api/v1/downloads/done2/events", nil)
	req.Header.Set("Last-Event-ID", strconv.FormatInt(stored.ID, 10))
	recorder = serve(t, server.Routes(), req)
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("SSE fully caught up on terminal job: status = %d, want %d", recorder.Code, http.StatusNoContent)
	}
}

func TestEventsReplaysTerminalBacklogAcrossDatabasePages(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})
	job := domain.Job{ID: "paged-terminal", Input: "song|us|1", Type: "song", Status: domain.JobCompleted}
	if err := store.CreateJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < streamEventPageSize+1; i++ {
		if _, err := store.AddEvent(context.Background(), domain.Event{JobID: job.ID, Type: "item_progress"}); err != nil {
			t.Fatal(err)
		}
	}

	req := httptest.NewRequest(http.MethodGet, "/api/v1/downloads/"+job.ID+"/events", nil)
	recorder := serve(t, server.Routes(), req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body: %s", recorder.Code, recorder.Body.String())
	}
	if got := strings.Count(recorder.Body.String(), "event: item_progress"); got != streamEventPageSize+1 {
		t.Fatalf("replayed events = %d, want %d across pages", got, streamEventPageSize+1)
	}
}

// TestEventsWaitsForPendingHookBeforeClosingTerminalJob guards against the
// gap a PR reviewer caught: a job's own terminal event is not the last event
// its stream will ever see, because post-download hook dispatch is
// fire-and-forget and can keep recording hook_started/hook_succeeded well
// after the job itself reached a terminal status. Connecting while a hook is
// still in flight must not be rejected — the stream must stay open and
// deliver the hook's own events. Once the hook finishes, a fresh connection
// (fully caught up) must go back to being rejected outright, proving
// eventsExhausted picks up the hook's completion rather than staying stuck
// on the stale "pending" state forever.
func TestEventsWaitsForPendingHookBeforeClosingTerminalJob(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)

	release := make(chan struct{})
	hookServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer hookServer.Close()
	dispatcher := hooks.NewDispatcher(hooks.Config{Enabled: true, Entries: []hooks.Entry{
		{Name: "notify", Type: "webhook", Events: []string{"job_finished"}, URL: hookServer.URL},
	}}, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)
	defer dispatcher.Shutdown(context.Background())

	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})

	ctx := context.Background()
	job := domain.Job{ID: "done3", Input: "song|us|1", Type: "song", Status: domain.JobCompleted}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := manager.Event(ctx, domain.Event{JobID: job.ID, Type: "job_finished", Message: "completed"}); err != nil {
		t.Fatal(err)
	}
	// Simulate the hook that finalizeJob would have fired for this terminal
	// job. Dispatch counts it pending before it returns.
	dispatcher.Dispatch("job_finished", job, nil)
	if !dispatcher.Pending(job.ID) {
		t.Fatal("the dispatched hook is not pending")
	}

	ts := newHTTPServer(t, server.Routes())
	defer ts.Close()
	getCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(getCtx, http.MethodGet, ts.URL+"/api/v1/downloads/done3/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d (a pending hook must not be rejected as if the job's stream were exhausted)", resp.StatusCode, http.StatusOK)
	}

	reader := bufio.NewReader(resp.Body)
	readEventType := func() string {
		t.Helper()
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read SSE stream: %v", err)
			}
			if after, ok := strings.CutPrefix(line, "event: "); ok {
				return strings.TrimSpace(after)
			}
		}
	}
	if got := readEventType(); got != "job_finished" {
		t.Fatalf("first event = %q, want job_finished", got)
	}
	if got := readEventType(); got != "hook_started" {
		t.Fatalf("second event = %q, want hook_started (hook is pending, stream must not have closed)", got)
	}

	close(release) // let the blocked webhook call, and hook_succeeded, proceed
	if got := readEventType(); got != "hook_succeeded" {
		t.Fatalf("third event = %q, want hook_succeeded", got)
	}
	// Once the hook is no longer pending the stream has nothing left to wait
	// for and ends; reading to EOF waits for exactly that.
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatalf("the stream did not end after the hook finished: %v", err)
	}
	resp.Body.Close()
	if dispatcher.Pending(job.ID) {
		t.Fatal("the stream ended while the hook was still pending")
	}

	// The hook is done and the job was already terminal: a fresh, fully
	// caught-up connection now gets 204, same as any other exhausted
	// terminal job.
	latestID, err := store.LatestEventID(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	req, err = http.NewRequestWithContext(getCtx, http.MethodGet, ts.URL+"/api/v1/downloads/done3/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Last-Event-ID", strconv.FormatInt(latestID, 10))
	resp, err = ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status after hook completion = %d, want %d (nothing left to deliver)", resp.StatusCode, http.StatusNoContent)
	}
}

func TestEventsExhaustedAfterJobDeletion(t *testing.T) {
	t.Parallel()
	store := openStore(t)

	server := newServer(t, Deps{
		Store:   store,
		Manager: jobs.NewManager(store, events.NewHub(), stubProcessor{}, 1, quietLogger),
	})
	if !server.eventsExhausted(context.Background(), "already-deleted") {
		t.Fatal("eventsExhausted = false for a deleted job; an existing stream would never close")
	}
}

// TestEventsKeepStreamingThroughAFailedRead guards a terminal job's stream
// against a transient store error: a read that fails is not the end of the
// replay, so the event stored meanwhile still goes out before the stream
// closes.
func TestEventsKeepStreamingThroughAFailedRead(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})
	ctx := context.Background()
	job := domain.Job{ID: "flaky", Input: "song|us|1", Type: "song", Status: domain.JobCompleted}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	started, err := store.AddEvent(ctx, domain.Event{JobID: job.ID, Type: "job_started"})
	if err != nil {
		t.Fatal(err)
	}
	// The first two reads fail; during the first, the job's last event is
	// stored, as a write racing the stream would be.
	reads := 0
	server.readEvents = func(ctx context.Context, jobID string, after int64, limit int) ([]domain.Event, error) {
		reads++
		switch reads {
		case 1:
			if _, err := store.AddEvent(ctx, domain.Event{JobID: job.ID, Type: "job_finished"}); err != nil {
				t.Error(err)
			}
			return nil, errors.New("database is locked")
		case 2:
			return nil, errors.New("database is locked")
		}
		return store.ListEventsAfterLimit(ctx, jobID, after, limit)
	}
	redrain := make(chan time.Time, 4)
	for range 4 {
		redrain <- time.Now()
	}
	sink := &recordingSink{}
	done := make(chan struct{})
	go func() {
		server.runJobEventStream(ctx, sink, job.ID, 0, []domain.Event{started}, make(chan struct{}), streamTicks{redrain: redrain})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream did not close after the store recovered")
	}
	var names []string
	for _, f := range sink.frames {
		names = append(names, f.name)
	}
	if strings.Join(names, ",") != "job_started,job_finished" {
		t.Fatalf("sent %v; a failed read ended the stream before job_finished", names)
	}
}

// TestQueuedHookAppearsPendingInDetailAndFollowJobReceivesOutcome guards the
// race where both execution slots of a hook pool are busy so a third terminal
// job's hook is queued before hook_started is written: GET /downloads/{id} must
// report hooks_pending=true and FollowJob must stay attached until hook_succeeded
// arrives.
func TestQueuedHookAppearsPendingInDetailAndFollowJobReceivesOutcome(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	started := make(chan struct{}, 2)
	hookServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hookServer.Close()

	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	dispatcher := hooks.NewDispatcher(hooks.Config{Enabled: true, Entries: []hooks.Entry{{
		Name: "notify", Type: "webhook", Events: []string{"job_finished"}, URL: hookServer.URL,
	}}}, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)
	defer dispatcher.Shutdown(context.Background())

	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})
	ts := newHTTPServer(t, server.Routes())
	defer ts.Close()

	ctx := context.Background()
	for _, id := range []string{"busy1", "busy2", "queued3"} {
		job := domain.Job{ID: id, Input: "song|us|" + id, Type: "song", Status: domain.JobCompleted, CompletedItems: 1}
		if err := store.CreateJob(ctx, job); err != nil {
			t.Fatal(err)
		}
		if err := manager.Event(ctx, domain.Event{JobID: id, Type: domain.EventJobFinished, Message: "completed"}); err != nil {
			t.Fatal(err)
		}
	}

	// Occupy both webhook concurrency slots with busy1 and busy2.
	dispatcher.Dispatch("job_finished", domain.Job{ID: "busy1", Type: "song", Status: domain.JobCompleted, CompletedItems: 1}, nil)
	dispatcher.Dispatch("job_finished", domain.Job{ID: "busy2", Type: "song", Status: domain.JobCompleted, CompletedItems: 1}, nil)
	for range 2 {
		select {
		case <-started:
		case <-time.After(3 * time.Second):
			t.Fatal("webhook pool did not saturate in time")
		}
	}

	// Now dispatch queued3 while both slots are occupied: queued3 is pending
	// before hook_started is recorded.
	dispatcher.Dispatch("job_finished", domain.Job{ID: "queued3", Type: "song", Status: domain.JobCompleted, CompletedItems: 1}, nil)

	cl, err := client.New(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	detail, err := cl.Download(ctx, "queued3")
	if err != nil {
		t.Fatalf("Download(queued3): %v", err)
	}
	if !detail.HooksPending || !detail.HooksRunning() {
		t.Fatalf("queued3 detail HooksPending=%v HooksRunning=%v Hooks=%+v, want pending=true running=true", detail.HooksPending, detail.HooksRunning(), detail.Hooks)
	}

	var seenHookSucceeded bool
	detailSeen := make(chan struct{}, 1)
	followErr := make(chan error, 1)
	go func() {
		followCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		followErr <- cl.FollowJob(followCtx, "queued3", client.JobHandlers{
			Detail: func(d client.DownloadDetail) {
				if d.HooksPending {
					select {
					case detailSeen <- struct{}{}:
					default:
					}
				}
			},
			Event: func(ev domain.Event) {
				if ev.Type == domain.EventHookSucceeded {
					seenHookSucceeded = true
				}
			},
		})
	}()

	select {
	case <-detailSeen:
	case <-time.After(3 * time.Second):
		t.Fatal("FollowJob did not fetch pending detail in time")
	}
	close(release)

	if err := <-followErr; err != nil {
		t.Fatalf("FollowJob(queued3): %v", err)
	}
	if !seenHookSucceeded {
		t.Fatal("FollowJob exited without receiving hook_succeeded for queued hook")
	}
}

// TestQueuedCancelSSEDeliversHookOutcome verifies that cancelling a queued job
// keeps an open per-job SSE stream alive across persistTerminal -> hook
// dispatch so post-cancel hook events are delivered before the stream closes.
func TestQueuedCancelSSEDeliversHookOutcome(t *testing.T) {
	t.Parallel()
	hookHit := make(chan struct{}, 1)
	hookRelease := make(chan struct{})
	hookServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case hookHit <- struct{}{}:
		default:
		}
		<-hookRelease
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hookServer.Close()

	store := openStore(t)
	hub := events.NewHub()
	manager := jobs.NewManager(store, hub, stubProcessor{}, 1, quietLogger)
	dispatcher := hooks.NewDispatcher(hooks.Config{Enabled: true, Entries: []hooks.Entry{{
		Name: "on-cancel", Type: "webhook", Events: []string{"job_cancelled"}, URL: hookServer.URL,
	}}}, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)
	defer dispatcher.Shutdown(context.Background())

	server := newServer(t, Deps{Store: store, Hub: hub, Manager: manager})
	ts := newHTTPServer(t, server.Routes())
	defer ts.Close()

	ctx := context.Background()
	now := time.Now().UTC()
	job := domain.Job{
		ID: "queued-cancel-sse", Input: "station|us|99", Type: "station",
		CanonicalKey: "station:us:99", Status: domain.JobQueued,
		CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := manager.Event(ctx, domain.Event{JobID: job.ID, Type: domain.EventJobQueued, Message: "job queued"}); err != nil {
		t.Fatal(err)
	}

	streamCtx, cancelStream := context.WithTimeout(ctx, 5*time.Second)
	defer cancelStream()
	req, err := http.NewRequestWithContext(streamCtx, http.MethodGet, ts.URL+"/api/v1/downloads/"+job.ID+"/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusOK)
	}

	reader := bufio.NewReader(resp.Body)
	readEventType := func() (string, error) {
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				return "", err
			}
			if value, ok := strings.CutPrefix(line, "event: "); ok {
				return strings.TrimSpace(value), nil
			}
		}
	}
	if got, err := readEventType(); err != nil || got != "job_queued" {
		t.Fatalf("first event = (%q, %v), want (job_queued, nil)", got, err)
	}

	if err := manager.Cancel(ctx, job.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	select {
	case <-hookHit:
	case <-time.After(3 * time.Second):
		t.Fatal("job_cancelled webhook was not invoked")
	}
	close(hookRelease)

	var seen []string
	for {
		ev, err := readEventType()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read SSE stream after cancel: %v (seen=%v)", err, seen)
		}
		seen = append(seen, ev)
	}
	hasCancelled, hasHookSucceeded := false, false
	for _, ev := range seen {
		if ev == "job_cancelled" {
			hasCancelled = true
		}
		if ev == "hook_succeeded" {
			hasHookSucceeded = true
		}
	}
	if !hasCancelled || !hasHookSucceeded {
		t.Fatalf("SSE events after queued cancel = %v, want both job_cancelled and hook_succeeded", seen)
	}
}
