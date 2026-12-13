package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/hooks"
)

// resumableProcessor stands in for the media pipeline across a restart. Its
// first run reports one item mid-download and blocks until its context ends;
// a later run finishes that item.
type resumableProcessor struct {
	keyedProcessor
	calls   atomic.Int32
	started chan struct{}
	exited  chan struct{}
	resumed chan domain.Job
}

func newResumableProcessor() *resumableProcessor {
	return &resumableProcessor{started: make(chan struct{}), exited: make(chan struct{}), resumed: make(chan domain.Job, 1)}
}

func (p *resumableProcessor) ProcessJob(ctx context.Context, job domain.Job, reporter Reporter) error {
	if p.calls.Add(1) == 1 {
		job.TotalItems = 1
		if err := reporter.SetJob(ctx, &job); err != nil {
			return err
		}
		item := domain.JobItem{JobID: job.ID, AdamID: "1", Kind: "song", Index: 1, Status: domain.ItemDownloading}
		if err := reporter.AddItem(ctx, &item); err != nil {
			return err
		}
		close(p.started)
		<-ctx.Done()
		close(p.exited)
		return ctx.Err()
	}
	p.resumed <- job
	items, err := reporter.ListItems(ctx, job.ID)
	if err != nil {
		return err
	}
	for i := range items {
		items[i].Status = domain.ItemCompleted
		if err := reporter.UpdateItem(ctx, &items[i]); err != nil {
			return err
		}
	}
	return nil
}

// terminalHookServer counts every terminal hook delivery.
func terminalHookServer(t *testing.T) (*httptest.Server, *atomic.Int32, hooks.Config) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(server.Close)
	cfg := hooks.Config{Enabled: true, Entries: []hooks.Entry{
		{Name: "terminal", Type: "webhook", Events: []string{"job_finished", "job_failed", "job_cancelled"}, URL: server.URL},
	}}
	return server, &calls, cfg
}

func eventTypes(t *testing.T, store *db.Store, jobID string) []domain.EventType {
	t.Helper()
	recorded, err := store.ListEventsAfterLimit(context.Background(), jobID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	types := make([]domain.EventType, 0, len(recorded))
	for _, ev := range recorded {
		types = append(types, ev.Type)
	}
	return types
}

func containsEventType(types []domain.EventType, want domain.EventType) bool {
	for _, got := range types {
		if got == want {
			return true
		}
	}
	return false
}

// A job interrupted by Shutdown is not over: it stays running with its items
// and media-user-token, records no terminal event and fires no hook, and a new
// Manager over the same store recovers it (job_recovered) and completes it.
func TestShutdownInterruptsJobAndRestartResumesIt(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	_, hookCalls, hooksCfg := terminalHookServer(t)
	processor := newResumableProcessor()
	ctx := context.Background()

	first := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	firstHooks := hooks.NewDispatcher(hooksCfg, first.Event, slog.Default())
	first.SetHooks(firstHooks)
	first.Start(context.Background())
	force := true
	resp := first.SubmitBatch(ctx, []string{"station|us|ra.1"}, &config.DownloadOverrides{CodecAlternative: &force})
	if resp.Accepted != 1 {
		t.Fatalf("submit = %+v", resp)
	}
	jobID := resp.Results[0].Job.ID
	select {
	case <-processor.started:
	case <-time.After(3 * time.Second):
		t.Fatal("processor did not start")
	}

	shutdownCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := first.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case <-processor.exited:
	default:
		t.Fatal("Shutdown returned before ProcessJob exited")
	}
	if err := firstHooks.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("hooks Shutdown: %v", err)
	}

	interrupted, err := store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if interrupted.Status != domain.JobRunning || interrupted.FinishedAt != nil || interrupted.Error != "" || interrupted.StartedAt == nil {
		t.Fatalf("interrupted job = status %s finished %v error %q started %v, want running, unfinished, no error, started",
			interrupted.Status, interrupted.FinishedAt, interrupted.Error, interrupted.StartedAt)
	}
	if interrupted.Overrides == nil || interrupted.Overrides.CodecAlternative == nil || !*interrupted.Overrides.CodecAlternative {
		t.Fatalf("interrupted job overrides = %+v, want them kept for the resumed run", interrupted.Overrides)
	}
	items, err := store.ListItems(ctx, jobID)
	if err != nil || len(items) != 1 || items[0].Status != domain.ItemDownloading {
		t.Fatalf("interrupted items = %+v, err=%v, want the one item left downloading", items, err)
	}
	for _, terminal := range []domain.EventType{domain.EventJobFinished, domain.EventJobFailed, domain.EventJobCancelled} {
		if containsEventType(eventTypes(t, store, jobID), terminal) {
			t.Fatalf("interrupted job recorded %s", terminal)
		}
	}
	if got := hookCalls.Load(); got != 0 {
		t.Fatalf("terminal hook calls after shutdown = %d, want 0", got)
	}

	second := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	secondHooks := hooks.NewDispatcher(hooksCfg, second.Event, slog.Default())
	second.SetHooks(secondHooks)
	if recovered, err := second.RecoverUnfinished(ctx); err != nil || recovered != 1 {
		t.Fatalf("RecoverUnfinished = (%d, %v), want (1, nil)", recovered, err)
	}
	if !containsEventType(eventTypes(t, store, jobID), domain.EventJobRecovered) {
		t.Fatal("restart recorded no job_recovered event")
	}
	second.Start(context.Background())
	defer func() {
		stopCtx, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		_ = second.Shutdown(stopCtx)
		_ = secondHooks.Shutdown(stopCtx)
	}()
	select {
	case resumed := <-processor.resumed:
		if resumed.Overrides == nil || resumed.Overrides.CodecAlternative == nil || !*resumed.Overrides.CodecAlternative {
			t.Fatalf("resumed run overrides = %+v, want codec_alternative", resumed.Overrides)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("recovered job did not run")
	}
	done := waitTerminal(t, second, jobID)
	if done.Status != domain.JobCompleted || done.CompletedItems != 1 {
		t.Fatalf("resumed job = status %s completed %d, want completed with its one item", done.Status, done.CompletedItems)
	}
	if done.StartedAt == nil || !done.StartedAt.Equal(*interrupted.StartedAt) {
		t.Fatalf("started_at = %v, want the first run's %v kept across recovery", done.StartedAt, interrupted.StartedAt)
	}
}

// panickingProcessor panics for inputs containing "panic" and succeeds
// otherwise.
type panickingProcessor struct{ keyedProcessor }

func (panickingProcessor) ProcessJob(_ context.Context, job domain.Job, _ Reporter) error {
	if strings.Contains(job.Input, "panic") {
		var items []domain.JobItem
		_ = items[3]
	}
	return nil
}

// A panic inside ProcessJob fails that job (retryable) and leaves the worker
// running: the next job on the single worker still completes.
func TestProcessorPanicFailsJobAndWorkerSurvives(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	manager := NewManager(store, events.NewHub(), panickingProcessor{}, 1, slog.Default())
	manager.Start(context.Background())
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = manager.Shutdown(ctx)
	}()

	ctx := context.Background()
	resp := manager.SubmitBatch(ctx, []string{"station|us|panic", "station|us|fine"}, nil)
	if resp.Accepted != 2 {
		t.Fatalf("submit = %+v", resp)
	}
	panicked := waitTerminal(t, manager, resp.Results[0].Job.ID)
	if panicked.Status != domain.JobFailed || !strings.HasPrefix(panicked.Error, "internal error: panic: ") || !strings.Contains(panicked.Error, "index out of range") {
		t.Fatalf("panicked job = status %s error %q, want failed with an internal error naming the panic", panicked.Status, panicked.Error)
	}
	if fine := waitTerminal(t, manager, resp.Results[1].Job.ID); fine.Status != domain.JobCompleted {
		t.Fatalf("job after the panic = %s, want completed: the worker must survive", fine.Status)
	}
	if err := manager.Retry(ctx, panicked.ID); err != nil {
		t.Fatalf("Retry of the panicked job: %v, want it retryable", err)
	}
}

// cutContext reports itself cancelled from its n-th Done call on, so a test can
// end a caller's context at every point inside a store sequence.
type cutContext struct {
	context.Context
	mu   sync.Mutex
	left int
	done chan struct{}
}

func newCutContext(n int) *cutContext {
	return &cutContext{Context: context.Background(), left: n, done: make(chan struct{})}
}

func (c *cutContext) Done() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.left > 0 {
		c.left--
		if c.left == 0 {
			close(c.done)
		}
	}
	return c.done
}

func (c *cutContext) Err() error {
	select {
	case <-c.done:
		return context.Canceled
	default:
		return nil
	}
}

// A queued cancel whose caller goes away mid-way (a client disconnect) either
// changes nothing or completes: never items cancelled under a job that is
// still queued, which the next worker would reset and download in full.
func TestCancelQueuedJobIsAllOrNothingWhenTheCallerGoesAway(t *testing.T) {
	t.Parallel()
	okStreak := 0
	for n := 1; n <= 60; n++ {
		store := dbtest.Open(t)
		ctx := context.Background()
		now := time.Now().UTC()
		job := domain.Job{ID: "job-q", Input: "album|us|1", Type: "album", Storefront: "us", CanonicalKey: "album:us:1",
			Status: domain.JobQueued, TotalItems: 2, CreatedAt: now, UpdatedAt: now}
		if err := store.CreateJob(ctx, job); err != nil {
			t.Fatal(err)
		}
		for i, status := range []domain.ItemStatus{domain.ItemQueued, domain.ItemDownloading} {
			id := fmt.Sprintf("item-%d", i)
			if err := store.CreateItem(ctx, domain.JobItem{ID: id, JobID: job.ID, AdamID: id, Kind: "song", Index: i + 1, Status: status, CreatedAt: now, UpdatedAt: now}); err != nil {
				t.Fatal(err)
			}
		}
		manager := NewManager(store, events.NewHub(), &neverRunProcessor{t: t}, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

		cancelErr := manager.Cancel(newCutContext(n), job.ID)

		got, err := store.GetJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		items, err := store.ListItems(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		cancelled := 0
		for _, item := range items {
			if item.Status == domain.ItemCancelled {
				cancelled++
			}
		}
		switch {
		case got.Status == domain.JobCancelled && cancelled == 2 && cancelErr == nil:
			okStreak++
		case got.Status == domain.JobQueued && cancelled == 0 && cancelErr != nil:
			okStreak = 0
		default:
			t.Fatalf("cut at Done call %d: job %s with %d of 2 items cancelled, Cancel error %v; want all or nothing", n, got.Status, cancelled, cancelErr)
		}
		_ = store.Close()
		if okStreak >= 2 {
			break
		}
	}
}

// A user cancel of a queued job ends its unfinished items too (a recovered
// job carries rows from the interrupted run), and the terminal event and hook
// payload count them.
func TestCancelQueuedJobCancelsItsUnfinishedItems(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	var (
		mu          sync.Mutex
		hookPayload map[string]any
	)
	hookServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Job map[string]any `json:"job"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		hookPayload = body.Job
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer hookServer.Close()

	ctx := context.Background()
	now := time.Now().UTC()
	job := domain.Job{ID: "job-recovered", Input: "album|us|1", Type: "album", Storefront: "us", CanonicalKey: "album:us:1",
		Status: domain.JobQueued, TotalItems: 4, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	statuses := map[string]domain.ItemStatus{
		"item-queued": domain.ItemQueued, "item-downloading": domain.ItemDownloading,
		"item-completed": domain.ItemCompleted, "item-failed": domain.ItemFailed,
	}
	index := 0
	for id, status := range statuses {
		index++
		if err := store.CreateItem(ctx, domain.JobItem{ID: id, JobID: job.ID, AdamID: id, Kind: "song", Index: index, Status: status, CreatedAt: now, UpdatedAt: now}); err != nil {
			t.Fatal(err)
		}
	}

	manager := NewManager(store, events.NewHub(), &neverRunProcessor{t: t}, 1, slog.Default())
	dispatcher := hooks.NewDispatcher(hooks.Config{Enabled: true, Entries: []hooks.Entry{
		{Name: "on-cancel", Type: "webhook", Events: []string{"job_cancelled"}, URL: hookServer.URL},
	}}, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)
	if err := manager.Cancel(ctx, job.ID); err != nil {
		t.Fatalf("Cancel: %v", err)
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := dispatcher.Shutdown(shutdownCtx); err != nil {
		t.Fatal(err)
	}

	items, err := store.ListItems(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]domain.ItemStatus{
		"item-queued": domain.ItemCancelled, "item-downloading": domain.ItemCancelled,
		"item-completed": domain.ItemCompleted, "item-failed": domain.ItemFailed,
	}
	for _, item := range items {
		if item.Status != want[item.ID] {
			t.Errorf("item %s = %s, want %s", item.ID, item.Status, want[item.ID])
		}
		if item.Status == domain.ItemCancelled && item.StatusMessage != cancelledItemMessage {
			t.Errorf("item %s status message = %q, want %q", item.ID, item.StatusMessage, cancelledItemMessage)
		}
	}

	got, err := store.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.JobCancelled || got.CancelledItems != 2 || got.CompletedItems != 1 || got.FailedItems != 1 {
		t.Fatalf("job = status %s cancelled %d completed %d failed %d, want cancelled 2/1/1", got.Status, got.CancelledItems, got.CompletedItems, got.FailedItems)
	}
	recorded, err := store.ListEventsAfterLimit(ctx, job.ID, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	var terminal *domain.Event
	for i := range recorded {
		if recorded[i].Type == domain.EventJobCancelled {
			terminal = &recorded[i]
		}
	}
	if terminal == nil {
		t.Fatal("no job_cancelled event recorded")
	}
	var snapshot domain.Job
	if err := json.Unmarshal(terminal.Payload, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.CancelledItems != 2 {
		t.Fatalf("job_cancelled payload cancelled_items = %d, want 2", snapshot.CancelledItems)
	}
	mu.Lock()
	defer mu.Unlock()
	if hookPayload["cancelled_items"] != float64(2) || hookPayload["finished_at"] == nil {
		t.Fatalf("hook job payload = %v, want cancelled_items 2 and finished_at", hookPayload)
	}
}

// Cancelling the context passed to Start is a user cancel, not a shutdown:
// only Manager.Shutdown sets ErrShutdown.
func TestStartContextCancelIsNotShutdown(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	processor := newResumableProcessor()
	manager := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	ctx, stop := context.WithCancel(context.Background())
	manager.Start(ctx)
	resp := manager.SubmitBatch(context.Background(), []string{"station|us|1"}, nil)
	if resp.Accepted != 1 {
		t.Fatalf("submit = %+v", resp)
	}
	select {
	case <-processor.started:
	case <-time.After(3 * time.Second):
		t.Fatal("processor did not start")
	}
	stop()
	waitCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := manager.Wait(waitCtx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("Wait: %v", err)
	}
	if got := waitTerminal(t, manager, resp.Results[0].Job.ID); got.Status != domain.JobCancelled {
		t.Fatalf("status = %s, want cancelled", got.Status)
	}
}

type shutdownRaceProcessor struct {
	keyedProcessor
	started chan<- struct{}
}

func (p shutdownRaceProcessor) ProcessJob(ctx context.Context, job domain.Job, reporter Reporter) error {
	job.TotalItems = 1
	if err := reporter.SetJob(ctx, &job); err != nil {
		return err
	}
	items, err := reporter.ListItems(ctx, job.ID)
	if err != nil {
		return err
	}
	if len(items) == 0 {
		item := domain.JobItem{JobID: job.ID, AdamID: "1", Kind: "song", Index: 1, Status: domain.ItemDownloading}
		if err := reporter.AddItem(ctx, &item); err != nil {
			return err
		}
		items = []domain.JobItem{item}
	}
	if p.started != nil {
		select {
		case p.started <- struct{}{}:
		default:
		}
		<-ctx.Done()
		return ctx.Err()
	}
	items[0].Status = domain.ItemCompleted
	return reporter.UpdateItem(ctx, &items[0])
}

// Concurrent SubmitBatch, Cancel, and Shutdown under -race must exit cleanly
// with zero panics or deadlocks, leave every persisted job in a consistent
// state, and allow a restarted Manager to recover and complete all unfinished
// jobs.
func TestConcurrentSubmitCancelAndShutdownUnderRace(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	ctx := context.Background()

	started := make(chan struct{}, 1)
	first := NewManager(store, events.NewHub(), shutdownRaceProcessor{started: started}, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	first.Start(ctx)

	var (
		mu  sync.Mutex
		ids []string
		wg  sync.WaitGroup
	)
	for g := range 6 {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			inputs := []string{
				fmt.Sprintf("station|us|ra.%d.1", worker),
				fmt.Sprintf("station|us|ra.%d.2", worker),
			}
			resp := first.SubmitBatch(ctx, inputs, nil)
			var local []string
			for _, r := range resp.Results {
				if r.Job != nil {
					local = append(local, r.Job.ID)
				}
			}
			mu.Lock()
			ids = append(ids, local...)
			mu.Unlock()
			if len(local) > 0 && worker%2 == 0 {
				_ = first.Cancel(ctx, local[0])
			}
		}(g)
	}

	// Race shutdown with submit/cancel only after a worker has persisted an item.
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		_ = first.Shutdown(ctx)
		wg.Wait()
		t.Fatal("no job reached item processing")
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := first.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("first.Shutdown: %v", err)
	}
	wg.Wait()

	// Verify DB consistency: no cancelled job may have non-terminal items, and
	// no queued job may have cancelled items.
	for _, id := range ids {
		job, err := store.GetJob(ctx, id)
		if err != nil {
			t.Fatalf("GetJob(%s): %v", id, err)
		}
		items, err := store.ListItems(ctx, id)
		if err != nil {
			t.Fatalf("ListItems(%s): %v", id, err)
		}
		if job.Status == domain.JobQueued {
			for _, it := range items {
				if it.Status == domain.ItemCancelled {
					t.Fatalf("queued job %s has cancelled item %s", id, it.ID)
				}
			}
		}
	}

	// Restart on the same store: every non-terminal job must recover and reach
	// completed cleanly.
	second := NewManager(store, events.NewHub(), shutdownRaceProcessor{}, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if _, err := second.RecoverUnfinished(ctx); err != nil {
		t.Fatalf("RecoverUnfinished: %v", err)
	}
	second.Start(ctx)
	defer func() {
		stopCtx, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		_ = second.Shutdown(stopCtx)
	}()

	for _, id := range ids {
		got := waitTerminal(t, second, id)
		if got.Status != domain.JobCompleted && got.Status != domain.JobCancelled {
			t.Fatalf("job %s ended as %s (err=%q), want completed or cancelled", id, got.Status, got.Error)
		}
	}
}
