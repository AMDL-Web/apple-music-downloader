package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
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
	"amdl/internal/limits"
)

type artifactCleanerProcessor struct {
	recoveryProcessor
	mu      sync.Mutex
	cleaned []string
}

func (p *artifactCleanerProcessor) CleanupJobArtifacts(job domain.Job) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cleaned = append(p.cleaned, job.ID)
}

func (p *artifactCleanerProcessor) cleanedJobs() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.cleaned...)
}

func TestManagerCleansArtifactsForQueuedCancelAndTerminalDelete(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	now := time.Now().UTC()
	queued := domain.Job{ID: "job-queued-clean", Input: "queued", Type: "song", Storefront: "cn", Status: domain.JobQueued, CreatedAt: now, UpdatedAt: now}
	failed := domain.Job{ID: "job-failed-clean", Input: "failed", Type: "song", Storefront: "cn", Status: domain.JobFailed, CreatedAt: now, UpdatedAt: now}
	for _, job := range []domain.Job{queued, failed} {
		if err := store.CreateJob(context.Background(), job); err != nil {
			t.Fatal(err)
		}
	}
	processor := &artifactCleanerProcessor{}
	manager := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	if err := manager.Cancel(context.Background(), queued.ID); err != nil {
		t.Fatal(err)
	}
	if err := manager.Delete(context.Background(), failed.ID); err != nil {
		t.Fatal(err)
	}
	if got := processor.cleanedJobs(); len(got) != 2 || got[0] != queued.ID || got[1] != failed.ID {
		t.Fatalf("cleaned jobs = %v, want queued cancel then failed delete", got)
	}
}

func TestManagerDeleteSurvivesCorruptOverridesRow(t *testing.T) {
	t.Parallel()
	store, path := dbtest.OpenPath(t, db.Options{})
	now := time.Now().UTC()
	failed := domain.Job{ID: "job-corrupt-overrides", Input: "failed", Type: "song", Storefront: "cn", Status: domain.JobFailed, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateJob(context.Background(), failed); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE runs SET overrides='{broken' WHERE id=?`, failed.ID); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	processor := &artifactCleanerProcessor{}
	manager := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	if err := manager.Delete(context.Background(), failed.ID); err != nil {
		t.Fatalf("Delete with corrupt overrides = %v, want success", err)
	}
	if _, err := store.GetJob(context.Background(), failed.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("job still present after delete: %v", err)
	}
	if got := processor.cleanedJobs(); len(got) != 0 {
		t.Fatalf("cleanup ran without decodable metadata: %v", got)
	}
}

type cancelAfterTotalProcessor struct {
	started chan struct{}
	once    sync.Once
}

func (p *cancelAfterTotalProcessor) ValidateRequest(context.Context, string) (ValidationResult, error) {
	return ValidationResult{Type: "station", Storefront: "cn", ID: "ra.1495777901"}, nil
}

func (p *cancelAfterTotalProcessor) ProcessJob(ctx context.Context, job domain.Job, reporter Reporter) error {
	job.TotalItems = 2
	if err := reporter.SetJob(ctx, &job); err != nil {
		return err
	}
	for i := 1; i <= 2; i++ {
		item := domain.JobItem{
			JobID: job.ID, AdamID: "song", Kind: "song", Index: i, Title: "Song", Status: domain.ItemQueued,
		}
		if err := reporter.AddItem(ctx, &item); err != nil {
			return err
		}
	}
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	return ctx.Err()
}

func TestCancelledJobPreservesProcessorUpdatedTotalItems(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()

	processor := &cancelAfterTotalProcessor{started: make(chan struct{})}
	manager := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	manager.Start(ctx)
	resp := manager.SubmitBatch(ctx, []string{"https://music.apple.com/cn/artist/example/1495777901"}, nil)
	if resp.Accepted != 1 || len(resp.Results) != 1 || resp.Results[0].Status != domain.SubmitAccepted || resp.Results[0].Job == nil {
		t.Fatalf("unexpected submit result: %+v", resp)
	}
	job := *resp.Results[0].Job

	select {
	case <-processor.started:
	case <-time.After(2 * time.Second):
		t.Fatal("processor did not start")
	}
	if err := manager.Cancel(ctx, job.ID); err != nil {
		t.Fatal(err)
	}

	got := waitTerminal(t, manager, job.ID)
	if got.Status != domain.JobCancelled || got.Error != "cancelled" {
		t.Fatalf("status = %s (%q), want %s", got.Status, got.Error, domain.JobCancelled)
	}
	if got.TotalItems != 2 {
		t.Fatalf("total_items = %d, want 2", got.TotalItems)
	}
}

// failingProcessor validates like keyedProcessor but every job fails, so
// tests can observe the failed-terminal state.
type failingProcessor struct{ keyedProcessor }

func (failingProcessor) ProcessJob(context.Context, domain.Job, Reporter) error {
	return errors.New("boom")
}

// Overrides never change after submission: every terminal state keeps them,
// so a retry runs under the same choices.
func TestTerminalJobKeepsOverrides(t *testing.T) {
	t.Parallel()
	newOverrides := func() *config.DownloadOverrides {
		force := true
		return &config.DownloadOverrides{CodecAlternative: &force}
	}
	waitOverrides := func(t *testing.T, m *Manager, jobID string) {
		t.Helper()
		job := waitTerminal(t, m, jobID)
		if job.Overrides == nil || job.Overrides.CodecAlternative == nil || !*job.Overrides.CodecAlternative {
			t.Fatalf("overrides after %s = %+v, want codec_alternative kept", job.Status, job.Overrides)
		}
	}

	t.Run("completed", func(t *testing.T) {
		manager := newTestManager(t)
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		manager.Start(ctx)
		resp := manager.SubmitBatch(ctx, []string{"station|us|ra.1"}, newOverrides())
		if resp.Accepted != 1 {
			t.Fatalf("submit: %+v", resp.Results)
		}
		waitOverrides(t, manager, resp.Results[0].Job.ID)
	})

	t.Run("cancelled", func(t *testing.T) {
		manager := newTestManager(t)
		resp := manager.SubmitBatch(context.Background(), []string{"station|us|ra.1"}, newOverrides())
		if resp.Accepted != 1 {
			t.Fatalf("submit: %+v", resp.Results)
		}
		jobID := resp.Results[0].Job.ID
		if err := manager.Cancel(context.Background(), jobID); err != nil {
			t.Fatal(err)
		}
		waitOverrides(t, manager, jobID)
	})

	t.Run("failed", func(t *testing.T) {
		store := dbtest.Open(t)
		manager := NewManager(store, events.NewHub(), failingProcessor{}, 1, slog.Default())
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		manager.Start(ctx)
		resp := manager.SubmitBatch(ctx, []string{"station|us|ra.1"}, newOverrides())
		if resp.Accepted != 1 {
			t.Fatalf("submit: %+v", resp.Results)
		}
		waitOverrides(t, manager, resp.Results[0].Job.ID)
	})
}

func TestJobCompletionDispatchesHook(t *testing.T) {
	t.Parallel()
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	store := dbtest.Open(t)

	hooksCfg := hooks.Config{Enabled: true, Entries: []hooks.Entry{
		{Name: "on-finish", Type: "webhook", Events: []string{"job_finished"}, URL: server.URL},
	}}
	manager := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.Default())
	dispatcher := hooks.NewDispatcher(hooksCfg, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	manager.Start(ctx)

	resp := manager.SubmitBatch(ctx, []string{"station|us|1"}, nil)
	if resp.Accepted != 1 {
		t.Fatalf("submit = %+v, want 1 accepted", resp)
	}

	waitTerminal(t, manager, resp.Results[0].Job.ID)
	// The finalize sequence has dispatched the hook; draining the dispatcher
	// waits for the call.
	dispatcher.Shutdown(context.Background())
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("webhook calls = %d, want 1 after job completion", got)
	}
}

func TestCancelQueuedJobDispatchesCancelledHookAndNeverRuns(t *testing.T) {
	t.Parallel()
	var calls int32
	var lastEvent string
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Event string `json:"event"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		lastEvent = payload.Event
		mu.Unlock()
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	store := dbtest.Open(t)

	hooksCfg := hooks.Config{Enabled: true, Entries: []hooks.Entry{
		{Name: "on-cancel", Type: "webhook", Events: []string{"job_cancelled"}, URL: server.URL},
	}}
	// A processor that fails the test if the cancelled job ever runs.
	processor := &neverRunProcessor{t: t}
	manager := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	dispatcher := hooks.NewDispatcher(hooksCfg, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)

	// Deliberately do not call manager.Start(ctx): no worker claims the
	// submitted job, so Cancel() must take the "not yet running" path.
	ctx := context.Background()
	resp := manager.SubmitBatch(ctx, []string{"station|us|1"}, nil)
	if resp.Accepted != 1 {
		t.Fatalf("submit = %+v, want 1 accepted", resp)
	}
	jobID := resp.Results[0].Job.ID
	processor.forbid = jobID

	if err := manager.Cancel(ctx, jobID); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	if depth := manager.QueueStats().QueueDepth; depth != 0 {
		t.Fatalf("queue depth after the cancel = %d, want the job off the wait list", depth)
	}

	got, err := store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.JobCancelled || got.StartedAt != nil || got.FinishedAt == nil {
		t.Fatalf("cancelled queued job = status %s started %v finished %v, want cancelled, never started, finished set", got.Status, got.StartedAt, got.FinishedAt)
	}

	// Cancel dispatched the hook before it returned; draining the dispatcher
	// waits for the call.
	dispatcher.Shutdown(context.Background())
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("webhook calls = %d, want exactly 1 for the queued-cancel path", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if lastEvent != "job_cancelled" {
		t.Fatalf("event = %q, want job_cancelled", lastEvent)
	}

	// Workers started afterwards must not resurrect the job into JobRunning
	// or invoke the processor for it. They take jobs in queue order, so once
	// a job submitted after it has run, the cancelled one was passed over.
	manager.Start(ctx)
	defer shutdown(t, manager)
	next := manager.SubmitBatch(ctx, []string{"station|us|1"}, nil)
	if next.Accepted != 1 {
		t.Fatalf("submit after the cancel = %+v, want 1 accepted", next)
	}
	waitTerminal(t, manager, next.Results[0].Job.ID)
	got, err = store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.JobCancelled {
		t.Fatalf("status after late run() = %s, want cancelled (must not resurrect)", got.Status)
	}
}

func TestDeleteRefusesActiveAndFinalizingJobs(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	processor := &cancelAfterTotalProcessor{started: make(chan struct{})}
	manager := NewManager(store, events.NewHub(), processor, 1, slog.Default())

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	manager.Start(ctx)

	resp := manager.SubmitBatch(ctx, []string{"station|cn|1495777901"}, nil)
	if resp.Accepted != 1 {
		t.Fatalf("submit = %+v, want 1 accepted", resp)
	}
	jobID := resp.Results[0].Job.ID
	<-processor.started

	// Running: the job sits in m.cancels until finalize completes.
	if !manager.FinalizeInFlight(jobID) {
		t.Fatal("FinalizeInFlight(running) = false, want true")
	}
	if err := manager.Delete(ctx, jobID); !errors.Is(err, db.ErrJobNotTerminal) {
		t.Fatalf("Delete(running) error = %v, want ErrJobNotTerminal", err)
	}

	// Finalize-in-flight (Cancel's queued path): status row already reads
	// terminal but the marker must still refuse deletion.
	manager.stateMu.Lock()
	manager.finalizing["job_finalizing"] = true
	manager.stateMu.Unlock()
	if err := manager.Delete(ctx, "job_finalizing"); !errors.Is(err, db.ErrJobNotTerminal) {
		t.Fatalf("Delete(finalizing) error = %v, want ErrJobNotTerminal", err)
	}

	if err := manager.Cancel(ctx, jobID); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	// Once run()'s finalize fully completes and clears the m.cancels entry,
	// Delete succeeds exactly on the row it guarded.
	waitTerminal(t, manager, jobID)
	if err := manager.Delete(ctx, jobID); err != nil {
		t.Fatalf("Delete() after the finalize = %v", err)
	}
	if _, err := store.GetJob(ctx, jobID); err == nil {
		t.Fatal("job row still exists after successful Delete")
	}
}

func TestDeleteRefusesJobWhileHookIsPending(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	hookServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))
	defer hookServer.Close()

	store := dbtest.Open(t)
	manager := NewManager(store, events.NewHub(), recoveryProcessor{}, 1, slog.Default())
	dispatcher := hooks.NewDispatcher(hooks.Config{Enabled: true, Entries: []hooks.Entry{{
		Name: "blocking", Type: "webhook", Events: []string{"job_finished"}, URL: hookServer.URL,
	}}}, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)

	job := domain.Job{ID: "job-with-hook", Input: "station|us|1", Type: "song", CanonicalKey: "song:us:1", Status: domain.JobCompleted}
	if err := store.CreateJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	dispatcher.Dispatch("job_finished", job, nil)
	if err := manager.Delete(context.Background(), job.ID); !errors.Is(err, db.ErrJobNotTerminal) {
		t.Fatalf("Delete() while hook pending error = %v, want ErrJobNotTerminal", err)
	}

	close(release)
	dispatcher.Shutdown(context.Background())
	if err := manager.Delete(context.Background(), job.ID); err != nil {
		t.Fatalf("Delete() after hook completed: %v", err)
	}
}

func TestCancelRunningJobDispatchesCancelledHookExactlyOnce(t *testing.T) {
	t.Parallel()
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	store := dbtest.Open(t)

	hooksCfg := hooks.Config{Enabled: true, Entries: []hooks.Entry{
		{Name: "on-cancel", Type: "webhook", Events: []string{"job_cancelled"}, URL: server.URL},
	}}
	processor := &cancelAfterTotalProcessor{started: make(chan struct{})}
	manager := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	dispatcher := hooks.NewDispatcher(hooksCfg, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	manager.Start(ctx)

	resp := manager.SubmitBatch(ctx, []string{"station|us|1"}, nil)
	if resp.Accepted != 1 {
		t.Fatalf("submit = %+v, want 1 accepted", resp)
	}
	jobID := resp.Results[0].Job.ID

	select {
	case <-processor.started:
	case <-time.After(2 * time.Second):
		t.Fatal("processor did not start")
	}
	if err := manager.Cancel(ctx, jobID); err != nil {
		t.Fatal(err)
	}

	got := waitTerminal(t, manager, jobID)
	if got.Status != domain.JobCancelled {
		t.Fatalf("status = %s, want cancelled", got.Status)
	}

	// The finalize sequence has ended and Cancel has returned, so every
	// dispatch (a duplicate included) has happened; draining the dispatcher
	// waits for the calls.
	dispatcher.Shutdown(context.Background())
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("webhook calls = %d, want exactly 1 (no duplicate dispatch between Cancel and run)", got)
	}
}

// neverRunProcessor fails the test if ProcessJob is called for job forbid.
type neverRunProcessor struct {
	t      *testing.T
	forbid string
}

func (p *neverRunProcessor) ValidateRequest(context.Context, string) (ValidationResult, error) {
	return ValidationResult{Type: "station", Storefront: "us", ID: "1"}, nil
}

func (p *neverRunProcessor) ProcessJob(_ context.Context, job domain.Job, _ Reporter) error {
	if job.ID == p.forbid {
		p.t.Error("ProcessJob must not run for a job cancelled while queued")
	}
	return nil
}

// cancelThenReturnNilProcessor blocks until its context is cancelled and then
// returns nil, simulating a processor that finishes "successfully" right as a
// cancel arrives (or one that doesn't surface ctx errors).
type cancelThenReturnNilProcessor struct {
	started chan struct{}
	once    sync.Once
}

func (p *cancelThenReturnNilProcessor) ValidateRequest(context.Context, string) (ValidationResult, error) {
	return ValidationResult{Type: "station", Storefront: "us", ID: "1"}, nil
}

func (p *cancelThenReturnNilProcessor) ProcessJob(ctx context.Context, _ domain.Job, _ Reporter) error {
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	return nil
}

func TestCancelRunningJobWinsOverNilProcessorReturn(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var seen []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Event string `json:"event"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		seen = append(seen, payload.Event)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	store := dbtest.Open(t)

	hooksCfg := hooks.Config{Enabled: true, Entries: []hooks.Entry{
		{Name: "terminal", Type: "webhook", Events: []string{"job_finished", "job_cancelled"}, URL: server.URL},
	}}
	processor := &cancelThenReturnNilProcessor{started: make(chan struct{})}
	manager := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	dispatcher := hooks.NewDispatcher(hooksCfg, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	manager.Start(ctx)

	resp := manager.SubmitBatch(ctx, []string{"station|us|1"}, nil)
	if resp.Accepted != 1 {
		t.Fatalf("submit = %+v, want 1 accepted", resp)
	}
	jobID := resp.Results[0].Job.ID

	select {
	case <-processor.started:
	case <-time.After(2 * time.Second):
		t.Fatal("processor did not start")
	}
	if err := manager.Cancel(ctx, jobID); err != nil {
		t.Fatal(err)
	}

	got := waitTerminal(t, manager, jobID)
	// Even though ProcessJob returned nil, cancellation must win: the job is
	// cancelled and the hook is job_cancelled, never job_finished.
	if got.Status != domain.JobCancelled {
		t.Fatalf("status = %s, want cancelled even though ProcessJob returned nil", got.Status)
	}

	dispatcher.Shutdown(context.Background())
	mu.Lock()
	defer mu.Unlock()
	if len(seen) != 1 || seen[0] != "job_cancelled" {
		t.Fatalf("hook events = %v, want exactly [job_cancelled]", seen)
	}
}

func TestFinalizeJobSkipsHookWhenPersistenceFails(t *testing.T) {
	t.Parallel()
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	store := dbtest.Open(t)

	hooksCfg := hooks.Config{Enabled: true, Entries: []hooks.Entry{
		{Name: "on-cancel", Type: "webhook", Events: []string{"job_cancelled"}, URL: server.URL},
	}}
	manager := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.Default())
	dispatcher := hooks.NewDispatcher(hooksCfg, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)

	// Close the store so the terminal-status write inside finalizeJob fails.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	job := domain.Job{ID: "job-x", Type: "song", Status: domain.JobCancelled, Error: "cancelled"}
	if err := manager.finalizeJob(context.Background(), job, domain.EventJobCancelled, "job cancelled"); err == nil {
		t.Fatal("finalizeJob returned nil, want a persistence error when the store is closed")
	}

	// The hook must not fire when the terminal status could not be persisted.
	// finalizeJob dispatches synchronously, so draining the dispatcher would
	// wait for any call it started.
	dispatcher.Shutdown(context.Background())
	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("webhook calls = %d, want 0 when persistence failed", got)
	}
}

func TestTerminalJobEventPayloadCarriesRESTJobSnapshot(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)

	force := true
	ctx := context.Background()
	now := time.Now().UTC().Add(-time.Minute)
	job := domain.Job{
		ID: "job-terminal-payload", Input: "station|us|1", Type: "song", Storefront: "us",
		CanonicalKey: "song:us:1", Status: domain.JobRunning, TotalItems: 1,
		Overrides: &config.DownloadOverrides{CodecAlternative: &force}, CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateItem(ctx, domain.JobItem{ID: "item-1", JobID: job.ID, AdamID: "1", Kind: "song", Index: 1, Status: domain.ItemCompleted, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}

	manager := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.Default())
	job, err := store.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	job.Status = domain.JobCompleted
	job.UpdatedAt = now.Add(30 * time.Second)
	if _, err := manager.persistTerminal(ctx, job, domain.EventJobFinished, "completed"); err != nil {
		t.Fatal(err)
	}

	recorded, err := store.ListEventsAfterLimit(ctx, job.ID, 0, 0)
	if err != nil || len(recorded) != 1 {
		t.Fatalf("terminal events = %+v, err=%v, want one", recorded, err)
	}
	var snapshot domain.Job
	if err := json.Unmarshal(recorded[0].Payload, &snapshot); err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(recorded[0].Payload, &fields); err != nil {
		t.Fatal(err)
	}
	if snapshot.ID != job.ID || snapshot.Status != domain.JobCompleted || snapshot.CompletedItems != 1 || snapshot.UpdatedAt.IsZero() || fields["message"] != "completed" {
		t.Fatalf("terminal payload = %s, want complete REST job snapshot plus message", recorded[0].Payload)
	}
	if snapshot.FinishedAt == nil || !snapshot.FinishedAt.Equal(job.UpdatedAt) {
		t.Fatalf("terminal payload finished_at = %v, want %v", snapshot.FinishedAt, job.UpdatedAt)
	}
	stored, err := store.GetJob(ctx, job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.FinishedAt == nil || !stored.FinishedAt.Equal(job.UpdatedAt) {
		t.Fatalf("stored finished_at = %v, want %v", stored.FinishedAt, job.UpdatedAt)
	}
}

// itemsProcessor reports one item per status through the Reporter, the way
// the media pipeline does, and returns nil.
type itemsProcessor struct{ statuses []domain.ItemStatus }

func (itemsProcessor) ValidateRequest(_ context.Context, url string) (ValidationResult, error) {
	return keyedProcessor{}.ValidateRequest(context.Background(), url)
}

func (p itemsProcessor) ProcessJob(ctx context.Context, job domain.Job, reporter Reporter) error {
	job.TotalItems = len(p.statuses)
	if err := reporter.SetJob(ctx, &job); err != nil {
		return err
	}
	for i, status := range p.statuses {
		item := domain.JobItem{JobID: job.ID, AdamID: strconv.Itoa(i + 1), Kind: "song", Index: i + 1, Status: status}
		if err := reporter.AddItem(ctx, &item); err != nil {
			return err
		}
	}
	return nil
}

func TestRunDecidesTerminalStatusFromStoreCounters(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		statuses   []domain.ItemStatus
		wantStatus domain.JobStatus
		completed  int
		skipped    int
		failed     int
	}{
		{"all written or present", []domain.ItemStatus{domain.ItemCompleted, domain.ItemSkipped, domain.ItemCompleted}, domain.JobCompleted, 2, 1, 0},
		{"one failed item fails the job", []domain.ItemStatus{domain.ItemCompleted, domain.ItemFailed}, domain.JobFailed, 1, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := dbtest.Open(t)
			manager := NewManager(store, events.NewHub(), itemsProcessor{statuses: tc.statuses}, 1, slog.Default())
			var deliveries atomic.Int32
			manager.SetOnCompleted(func(job domain.Job, items []domain.JobItem) {
				deliveries.Add(1)
				stored, err := store.GetJob(context.Background(), job.ID)
				if err != nil || stored.Status != domain.JobCompleted || len(items) != len(tc.statuses) {
					t.Errorf("delivery before job and items committed: %s, %d items, %v", stored.Status, len(items), err)
				}
			})
			ctx, stop := context.WithCancel(context.Background())
			defer func() {
				stop()
				_ = manager.Wait(context.Background())
			}()
			manager.Start(ctx)

			before := time.Now().UTC().Add(-time.Second)
			resp := manager.SubmitBatch(ctx, []string{"station|us|1"}, nil)
			if resp.Accepted != 1 {
				t.Fatalf("submit = %+v", resp)
			}
			got := waitTerminal(t, manager, resp.Results[0].Job.ID)
			if n := deliveries.Load(); (n == 1) != (tc.wantStatus == domain.JobCompleted) || n > 1 {
				t.Fatalf("delivery count for %s: %d", tc.wantStatus, n)
			}
			if got.Status != tc.wantStatus || got.TotalItems != len(tc.statuses) ||
				got.CompletedItems != tc.completed || got.SkippedItems != tc.skipped || got.FailedItems != tc.failed || got.CancelledItems != 0 {
				t.Fatalf("job = status %s total %d completed %d skipped %d failed %d cancelled %d, want %s %d %d %d %d 0",
					got.Status, got.TotalItems, got.CompletedItems, got.SkippedItems, got.FailedItems, got.CancelledItems,
					tc.wantStatus, len(tc.statuses), tc.completed, tc.skipped, tc.failed)
			}
			if got.StartedAt == nil || got.FinishedAt == nil || got.StartedAt.Before(before) || got.FinishedAt.Before(*got.StartedAt) {
				t.Fatalf("job timing = started %v finished %v, want both set, started after %v and finished after started", got.StartedAt, got.FinishedAt, before)
			}

			recorded, err := store.ListEventsAfterLimit(context.Background(), got.ID, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			terminal := recorded[len(recorded)-1]
			var snapshot domain.Job
			if err := json.Unmarshal(terminal.Payload, &snapshot); err != nil {
				t.Fatalf("terminal payload %s: %v", terminal.Payload, err)
			}
			if snapshot.CompletedItems != tc.completed || snapshot.SkippedItems != tc.skipped || snapshot.FailedItems != tc.failed {
				t.Fatalf("terminal payload counters = %d/%d/%d, want %d/%d/%d", snapshot.CompletedItems, snapshot.SkippedItems, snapshot.FailedItems, tc.completed, tc.skipped, tc.failed)
			}
		})
	}
}

// raceProcessor either completes quickly or, if cancelled during its short
// work window, returns the context error. This maximizes the variety of
// interleavings between run()'s startup claim and a concurrent Cancel.
type raceProcessor struct{}

func (raceProcessor) ValidateRequest(_ context.Context, url string) (ValidationResult, error) {
	parts := strings.SplitN(url, "|", 3)
	return ValidationResult{Type: parts[0], Storefront: parts[1], ID: parts[2]}, nil
}

func (raceProcessor) ProcessJob(ctx context.Context, _ domain.Job, _ Reporter) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(2 * time.Millisecond):
		return nil
	}
}

// TestCancelRacingStartupDispatchesExactlyOneConsistentHook stresses the exact
// interface race between a worker claiming a queued job (run() marking it
// running) and a concurrent Cancel(). For every job — however the two
// interleave — exactly one terminal hook must fire, and it must match the
// persisted final status. Before the startup claim was serialized under m.mu,
// this window could produce both a job_cancelled hook (from Cancel) and a
// job_finished hook (from a resurrected worker), with the job downloaded
// despite the cancel. Run with -race.
func TestCancelRacingStartupDispatchesExactlyOneConsistentHook(t *testing.T) {
	t.Parallel()
	const jobs = 40

	var mu sync.Mutex
	hookEvents := map[string][]string{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Event string `json:"event"`
			Job   struct {
				ID string `json:"id"`
			} `json:"job"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		hookEvents[payload.Job.ID] = append(hookEvents[payload.Job.ID], payload.Event)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	store := dbtest.Open(t)

	hooksCfg := hooks.Config{Enabled: true, Entries: []hooks.Entry{
		{Name: "terminal", Type: "webhook", Events: []string{"job_finished", "job_failed", "job_cancelled"}, URL: server.URL},
	}}
	manager := NewManager(store, events.NewHub(), raceProcessor{}, 4, slog.Default())
	dispatcher := hooks.NewDispatcher(hooksCfg, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)

	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	manager.Start(ctx)

	jobIDs := make([]string, 0, jobs)
	var wg sync.WaitGroup
	for i := 0; i < jobs; i++ {
		url := "station|us|" + strconv.Itoa(i)
		resp := manager.SubmitBatch(ctx, []string{url}, nil)
		if resp.Accepted != 1 || resp.Results[0].Job == nil {
			t.Fatalf("submit %d = %+v, want 1 accepted", i, resp)
		}
		jobID := resp.Results[0].Job.ID
		jobIDs = append(jobIDs, jobID)
		// Fire the cancel concurrently with the worker picking the job up.
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_ = manager.Cancel(context.Background(), id)
		}(jobID)
	}
	wg.Wait()

	for _, id := range jobIDs {
		waitTerminal(t, manager, id)
	}

	dispatcher.Shutdown(context.Background())

	mu.Lock()
	defer mu.Unlock()
	for _, id := range jobIDs {
		job, err := store.GetJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		got := hookEvents[id]
		if len(got) != 1 {
			t.Fatalf("job %s (final status %s): terminal hooks = %v, want exactly one", id, job.Status, got)
		}
		want := hookEventForStatus(job.Status)
		if got[0] != want {
			t.Fatalf("job %s: hook = %q but final status %s maps to %q", id, got[0], job.Status, want)
		}
	}
}

// priorityCaptureProcessor reports the job ID and limits priority the manager
// stamped on each job's processing context.
type priorityCapture struct {
	jobID    string
	priority int64
}

type priorityCaptureProcessor struct {
	keyedProcessor
	priorities chan priorityCapture
}

func (p *priorityCaptureProcessor) ProcessJob(ctx context.Context, job domain.Job, _ Reporter) error {
	priority, ok := limits.PriorityFromContext(ctx)
	if !ok {
		priority = -1
	}
	p.priorities <- priorityCapture{jobID: job.ID, priority: priority}
	return nil
}

func TestRunStampsPoolPriorityInClaimOrder(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	processor := &priorityCaptureProcessor{priorities: make(chan priorityCapture, 3)}
	manager := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = manager.Shutdown(shutdownCtx)
	}()

	// Submit 3 jobs in a single batch (identical CreatedAt), then move the 3rd
	// to run first before starting workers.
	resp := manager.SubmitBatch(context.Background(), []string{
		"station|cn|prio-1",
		"station|cn|prio-2",
		"station|cn|prio-3",
	}, nil)
	if resp.Accepted != 3 {
		t.Fatalf("submit = %+v", resp)
	}
	id1, id2, id3 := resp.Results[0].Job.ID, resp.Results[1].Job.ID, resp.Results[2].Job.ID
	if _, err := manager.Move(context.Background(), id3, db.Placement{Edge: db.EdgeFirst}); err != nil {
		t.Fatalf("Move(id3 -> first): %v", err)
	}

	manager.Start(context.Background())

	var got []priorityCapture
	for range 3 {
		select {
		case cap := <-processor.priorities:
			got = append(got, cap)
		case <-time.After(10 * time.Second):
			t.Fatalf("only %d/3 jobs processed", len(got))
		}
	}
	wantOrder := []string{id3, id1, id2}
	for i, wantID := range wantOrder {
		if got[i].jobID != wantID {
			t.Fatalf("claim %d = %s, want %s (got=%+v)", i, got[i].jobID, wantID, got)
		}
		seq, ok := limits.JobClaimSeq(got[i].priority)
		if !ok || seq != int64(i+1) {
			t.Fatalf("job %s priority = %d (seq=%d ok=%v), want claim seq %d", wantID, got[i].priority, seq, ok, i+1)
		}
		if got[i].priority >= limits.BackgroundPriority {
			t.Fatalf("job %s priority %d must outrank BackgroundPriority %d", wantID, got[i].priority, limits.BackgroundPriority)
		}
		if i > 0 && got[i].priority <= got[i-1].priority {
			t.Fatalf("priorities must strictly increase by claim order: %+v", got)
		}
	}
}

// Back-to-back queued jobs on a single worker must not stall worker handoff
// with debug.FreeOSMemory between jobs; memory reclamation runs only once the
// pool is truly idle and after the finishing job clears FinalizeInFlight.
func TestRunScavengesMemoryOnlyWhenQueueBecomesIdle(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	processor := &priorityCaptureProcessor{priorities: make(chan priorityCapture, 3)}
	manager := NewManager(store, events.NewHub(), processor, 1, slog.Default())
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = manager.Shutdown(shutdownCtx)
	}()

	resp := manager.SubmitBatch(context.Background(), []string{
		"station|cn|scav-1",
		"station|cn|scav-2",
		"station|cn|scav-3",
	}, nil)
	if resp.Accepted != 3 {
		t.Fatalf("submit = %+v", resp)
	}
	ids := []string{resp.Results[0].Job.ID, resp.Results[1].Job.ID, resp.Results[2].Job.ID}

	type scavengeObs struct {
		queued   int
		inFlight bool
	}
	obsCh := make(chan scavengeObs, 8)
	manager.freeOSMemory = func() {
		inFlight := false
		for _, id := range ids {
			if manager.FinalizeInFlight(id) {
				inFlight = true
				break
			}
		}
		obsCh <- scavengeObs{queued: manager.QueueStats().QueueDepth, inFlight: inFlight}
	}

	manager.Start(context.Background())
	for _, id := range ids {
		waitTerminal(t, manager, id)
	}
	var first scavengeObs
	select {
	case first = <-obsCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for idle memory scavenge")
	}
	// Shutdown ensures any extra in-flight worker defers have completed before
	// checking call count.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := manager.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if first.queued != 0 || first.inFlight {
		t.Fatalf("first scavenge ran before queue became idle/released: %+v", first)
	}
	if extra := len(obsCh); extra != 0 {
		t.Fatalf("freeOSMemory called %d times, want 1 (only when queue drains)", 1+extra)
	}
}

// Cancel and Delete answer a missing job with ErrJobNotFound. Cancel refuses a
// job that already completed and succeeds again on a cancelled one.
func TestCancelAndDeleteOfMissingAndFinishedJobs(t *testing.T) {
	t.Parallel()
	manager := newTestManager(t)
	ctx := context.Background()
	if err := manager.Cancel(ctx, "job_missing"); !errors.Is(err, db.ErrJobNotFound) {
		t.Fatalf("Cancel(missing) = %v, want ErrJobNotFound", err)
	}
	if err := manager.Delete(ctx, "job_missing"); !errors.Is(err, db.ErrJobNotFound) {
		t.Fatalf("Delete(missing) = %v, want ErrJobNotFound", err)
	}
	now := time.Now().UTC()
	done := domain.Job{ID: "job-done", Input: "station|us|1", Type: "station", CanonicalKey: "station:us:1", Status: domain.JobCompleted, CreatedAt: now, UpdatedAt: now}
	if err := manager.store.CreateJob(ctx, done); err != nil {
		t.Fatal(err)
	}
	if err := manager.Cancel(ctx, done.ID); !errors.Is(err, ErrJobNotCancellable) {
		t.Fatalf("Cancel(completed) = %v, want ErrJobNotCancellable", err)
	}
	queued := submitOne(t, manager, "station|us|2")
	for range 2 {
		if err := manager.Cancel(ctx, queued); err != nil {
			t.Fatalf("Cancel(queued, then cancelled) = %v, want nil", err)
		}
	}
}

func TestHookRunEnrichesAlbumResourceAndTrackMeta(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	manager := NewManager(store, events.NewHub(), recoveryProcessor{}, 1, slog.Default())
	ctx := context.Background()
	now := time.Now().UTC()

	if _, err := store.AddAlbum(ctx, db.AlbumAdd{
		ID:        "alb-meta",
		Source:    domain.SourceManual,
		WantedAll: true,
		Now:       now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{
			ID:                "alb-meta",
			Name:              "Test Album",
			ArtistName:        "Test Artist",
			ArtistID:          "art-1",
			ReleaseDate:       "2026-04-12",
			Genre:             "Electronic",
			UPC:               "00602557123456",
			ContentRating:     "explicit",
			Artwork:           domain.Artwork{URL: "https://example.test/cover.jpg"},
			ReleaseTrackCount: 1,
		},
		Tracks: []domain.Track{{
			AlbumID:     "alb-meta",
			SongID:      "song-1",
			DiscNumber:  2,
			TrackNumber: 4,
			SongNumber:  4,
			Name:        "Song 1",
			ArtistName:  "Test Artist",
			ISRC:        "USRC17607839",
			Wanted:      true,
		}},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}

	job := domain.Job{
		ID:           "job-alb",
		Type:         "album",
		ResourceKind: domain.ResourceAlbum,
		ResourceID:   "alb-meta",
		Status:       domain.JobCompleted,
	}
	items := []domain.JobItem{{
		ID:         "item-1",
		AdamID:     "song-1",
		Status:     domain.ItemCompleted,
		OutputPath: "/music/Test Artist/Test Album/04. Song 1.m4a",
	}}
	rc := manager.hookRun(ctx, job, items)
	if rc.Resource == nil {
		t.Fatal("Resource is nil")
	}
	if rc.Resource.UPC != "00602557123456" || rc.Resource.ArtistName != "Test Artist" ||
		rc.Resource.ArtistID != "art-1" || rc.Resource.ReleaseDate != "2026-04-12" ||
		rc.Resource.Genre != "Electronic" || rc.Resource.ContentRating != "explicit" ||
		rc.Resource.ArtworkURL != "https://example.test/cover.jpg" {
		t.Fatalf("unexpected Resource payload: %+v", rc.Resource)
	}
	tm, ok := rc.TrackMeta["song-1"]
	if !ok || tm.ISRC != "USRC17607839" || tm.DiscNumber != 2 || tm.TrackNumber != 4 {
		t.Fatalf("unexpected TrackMeta: %+v", rc.TrackMeta)
	}
}

func TestHookRunPopulatesMusicVideoISRC(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := dbtest.Open(t)
	manager := NewManager(store, events.NewHub(), recoveryProcessor{}, 1, slog.Default())
	now := time.Now().UTC()

	if _, err := store.AddMusicVideo(ctx, db.MusicVideoAdd{
		ID:     "mv-900",
		Source: domain.SourceManual,
		Now:    now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMusicVideoRead(ctx, db.MusicVideoRead{
		MusicVideo: domain.MusicVideo{
			ID:            "mv-900",
			Name:          "Hero",
			ArtistName:    "YOASOBI",
			ArtistID:      "1490256993",
			ReleaseDate:   "2023-09-29",
			Genre:         "J-Pop",
			ISRC:          "JPU902302999",
			ContentRating: "clean",
			Artwork:       domain.Artwork{URL: "https://example.test/mv.jpg"},
		},
		Storefront: "jp",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}

	job := domain.Job{
		ID:           "job-mv",
		Type:         "music-video",
		ResourceKind: domain.ResourceMusicVideo,
		ResourceID:   "mv-900",
		Status:       domain.JobCompleted,
	}
	items := []domain.JobItem{{
		ID:         "item-mv",
		AdamID:     "mv-900",
		Kind:       "music-video",
		Status:     domain.ItemCompleted,
		OutputPath: "/music-videos/YOASOBI/Hero.m4v",
	}}
	rc := manager.hookRun(ctx, job, items)
	if rc.Resource == nil || rc.Resource.Kind != "music-video" || rc.Resource.Name != "Hero" {
		t.Fatalf("unexpected Resource payload: %+v", rc.Resource)
	}
	payload := hooks.BuildPayload("job_completed", job, items, rc)
	if len(payload.Items) != 1 || payload.Items[0].ISRC != "JPU902302999" {
		t.Fatalf("hook payload items = %+v, want ISRC=JPU902302999", payload.Items)
	}
}

type blockingArtifactCleaner struct {
	keyedProcessor
	mu      sync.Mutex
	entered chan struct{}
	release chan struct{}
}

func (p *blockingArtifactCleaner) reset() (entered <-chan struct{}, release func()) {
	p.mu.Lock()
	e := make(chan struct{}, 1)
	r := make(chan struct{})
	p.entered = e
	p.release = r
	p.mu.Unlock()
	var once sync.Once
	return e, func() { once.Do(func() { close(r) }) }
}

func (p *blockingArtifactCleaner) CleanupJobArtifacts(domain.Job) {
	p.mu.Lock()
	e := p.entered
	r := p.release
	p.mu.Unlock()
	if e != nil {
		select {
		case e <- struct{}{}:
		default:
		}
	}
	if r != nil {
		<-r
	}
}

// TestQueuedCancelSetsFinalizeInFlightBeforeTerminalVisible guards the window
// between persistTerminal committing JobCancelled / waking hub subscribers and
// hook handoff completing: FinalizeInFlight must already be true the instant
// either the terminal DB status or the hub wake becomes visible.
func TestQueuedCancelSetsFinalizeInFlightBeforeTerminalVisible(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := dbtest.Open(t)
	hub := events.NewHub()
	cleaner := &blockingArtifactCleaner{}
	manager := NewManager(store, hub, cleaner, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

	const rounds = 32
	for i := range rounds {
		jobID := fmt.Sprintf("job-queued-cancel-%d", i)
		now := time.Now().UTC()
		if err := store.CreateJob(ctx, domain.Job{
			ID:           jobID,
			Input:        fmt.Sprintf("station|us|%d", i),
			Type:         "station",
			CanonicalKey: fmt.Sprintf("station:us:%d", i),
			Status:       domain.JobQueued,
			CreatedAt:    now,
			UpdatedAt:    now,
		}); err != nil {
			t.Fatalf("round %d CreateJob: %v", i, err)
		}

		entered, release := cleaner.reset()
		wake, unsubscribe := hub.Subscribe(jobID)

		var (
			hubSawFalse    atomic.Bool
			pollerSawFalse atomic.Bool
			wg             sync.WaitGroup
		)
		stopPoller := make(chan struct{})

		// Observer 1: checks FinalizeInFlight the instant hub.Publish wakes
		// per-job SSE subscribers from inside persistTerminal.
		wg.Go(func() {
			select {
			case <-wake:
				if !manager.FinalizeInFlight(jobID) {
					hubSawFalse.Store(true)
				}
			case <-stopPoller:
			}
		})

		// Observer 2: polls SQLite status continuously and checks
		// FinalizeInFlight the instant the row reads terminal.
		wg.Go(func() {
			for {
				status, err := store.GetJobStatus(ctx, jobID)
				if err == nil && status.IsTerminal() {
					if !manager.FinalizeInFlight(jobID) {
						pollerSawFalse.Store(true)
					}
					return
				}
				select {
				case <-stopPoller:
					return
				default:
				}
			}
		})

		cancelErr := make(chan error, 1)
		go func() {
			cancelErr <- manager.Cancel(ctx, jobID)
		}()

		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			release()
			close(stopPoller)
			unsubscribe()
			t.Fatalf("round %d: timed out waiting for CleanupJobArtifacts", i)
		}

		// Wait for both observers to see the terminal state / hub wake while
		// stopRun is still paused before clearing m.finalizing[jobID].
		obsDone := make(chan struct{})
		go func() {
			wg.Wait()
			close(obsDone)
		}()
		select {
		case <-obsDone:
		case <-time.After(5 * time.Second):
			close(stopPoller)
			release()
			unsubscribe()
			t.Fatalf("round %d: observers did not observe terminal state in time", i)
		}

		if !manager.FinalizeInFlight(jobID) {
			release()
			unsubscribe()
			t.Fatalf("round %d: FinalizeInFlight = false while paused before hook dispatch", i)
		}

		release()
		unsubscribe()

		if err := <-cancelErr; err != nil {
			t.Fatalf("round %d: Cancel error = %v", i, err)
		}
		if hubSawFalse.Load() {
			t.Fatalf("round %d: FinalizeInFlight was false when hub.Publish woke SSE subscriber", i)
		}
		if pollerSawFalse.Load() {
			t.Fatalf("round %d: FinalizeInFlight was false when terminal status became visible in store", i)
		}
		if manager.FinalizeInFlight(jobID) {
			t.Fatalf("round %d: FinalizeInFlight still true after Cancel returned", i)
		}
	}
}

type itemStatusProcessor struct {
	keyedProcessor
	statuses []domain.ItemStatus
}

func (p itemStatusProcessor) ProcessJob(ctx context.Context, job domain.Job, r Reporter) error {
	now := time.Now().UTC()
	for i, st := range p.statuses {
		if err := r.AddItem(ctx, &domain.JobItem{
			ID:        fmt.Sprintf("item-%d", i+1),
			JobID:     job.ID,
			AdamID:    fmt.Sprintf("song-%d", i+1),
			Kind:      "song",
			Index:     i + 1,
			Title:     fmt.Sprintf("Track %d", i+1),
			Status:    st,
			CreatedAt: now,
			UpdatedAt: now,
		}); err != nil {
			return err
		}
	}
	return nil
}

func TestRunAllItemsUnavailableFinalizesAsFailed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name          string
		statuses      []domain.ItemStatus
		wantStatus    domain.JobStatus
		wantCompleted bool
	}{
		{
			name:          "all unavailable fails with zero on disk",
			statuses:      []domain.ItemStatus{domain.ItemUnavailable, domain.ItemUnavailable},
			wantStatus:    domain.JobFailed,
			wantCompleted: false,
		},
		{
			name:          "all skipped existing stays completed",
			statuses:      []domain.ItemStatus{domain.ItemSkipped, domain.ItemSkipped},
			wantStatus:    domain.JobCompleted,
			wantCompleted: true,
		},
		{
			name:          "mixed completed and unavailable stays completed",
			statuses:      []domain.ItemStatus{domain.ItemCompleted, domain.ItemUnavailable},
			wantStatus:    domain.JobCompleted,
			wantCompleted: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := dbtest.Open(t)
			manager := NewManager(store, events.NewHub(), itemStatusProcessor{statuses: tc.statuses}, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			var completedCalls atomic.Int32
			manager.SetOnCompleted(func(domain.Job, []domain.JobItem) {
				completedCalls.Add(1)
			})
			manager.Start(context.Background())
			t.Cleanup(func() {
				shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = manager.Shutdown(shutdownCtx)
			})

			jobID := submitOne(t, manager, "station|cn|unavail-"+tc.name)
			done := waitTerminal(t, manager, jobID)
			if done.Status != tc.wantStatus {
				t.Fatalf("status = %s (error=%q), want %s", done.Status, done.Error, tc.wantStatus)
			}
			if gotCompleted := completedCalls.Load() > 0; gotCompleted != tc.wantCompleted {
				t.Fatalf("onCompleted called=%v, want %v", gotCompleted, tc.wantCompleted)
			}
			if tc.wantStatus == domain.JobFailed && done.Error == "" {
				t.Fatalf("expected non-empty error on all-unavailable failed job")
			}
		})
	}
}

// R5 regression: ListItems errors in checkAllItemsUnavailable must propagate
// (never swallow into false/JobCompleted), and an all-unavailable record must
// appear under FlagFailed and re-queue cleanly via RetryRun.
func TestAllUnavailableFailedFilterRetryRunAndErrorPropagation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("store error propagates instead of returning completed", func(t *testing.T) {
		t.Parallel()
		store := dbtest.Open(t)
		m := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		_, err := m.checkAllItemsUnavailable(ctx, domain.Job{ID: "job_closed", SkippedItems: 1})
		if err == nil {
			t.Fatal("checkAllItemsUnavailable swallowed closed-DB error as nil")
		}
	})

	t.Run("all-unavailable record matches FlagFailed and RetryRun re-arms it", func(t *testing.T) {
		t.Parallel()
		store := dbtest.Open(t)
		m := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_unavail", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: "alb_unavail", Name: "Region Locked", ArtistName: "Artist"}, Storefront: "cn", Now: now,
			Tracks: []domain.Track{{SongID: "s1", TrackNumber: 1, Name: "Track 1", Availability: domain.Available}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileUnavailable(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_unavail", SongID: "s1", Slot: domain.SlotMain,
		}, "run_prev", now); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateJob(ctx, domain.Job{
			ID: "run_prev", Input: "https://music.apple.com/cn/album/alb_unavail", Type: "album",
			CanonicalKey: "album:cn:alb_unavail", Status: domain.JobFailed, Error: "no tracks available for download",
			ResourceKind: domain.ResourceAlbum, ResourceID: "alb_unavail",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		// Failed filter AND CountRecords must both include the all-unavailable record.
		list, total, err := store.ListAlbums(ctx, db.RecordFilter{Flags: []db.RecordFlag{db.FlagFailed}, Now: now})
		if err != nil || total != 1 || len(list) != 1 || list[0].Record.ID != "alb_unavail" {
			t.Fatalf("ListAlbums(FlagFailed) = (%+v, %d, %v), want [alb_unavail]", list, total, err)
		}
		counts, err := store.CountRecords(ctx, domain.ResourceAlbum, now)
		if err != nil || counts.Flags[db.FlagFailed] != 1 {
			t.Fatalf("CountRecords(FlagFailed) = (%+v, %v), want 1", counts, err)
		}

		// RetryRun must re-arm the unavailable slot and queue a fresh run.
		res, err := m.RetryRun(ctx, "run_prev")
		if err != nil {
			t.Fatalf("RetryRun: %v", err)
		}
		if res.Job == nil || res.AlreadyDownloaded {
			t.Fatalf("RetryRun on all-unavailable failed job = %+v, want queued retry job", res)
		}
	})

	// Item 7a (R5 residual): FlagFailed bulk ResetMany must re-arm unavailable slots
	// consistently with FlagFailed filtering.
	t.Run("FlagFailed bulk ResetMany re-arms all-unavailable record", func(t *testing.T) {
		t.Parallel()
		store := dbtest.Open(t)
		m := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_unavail_bulk", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: "alb_unavail_bulk", Name: "Region Locked", ArtistName: "Artist"}, Storefront: "cn", Now: now,
			Tracks: []domain.Track{{SongID: "s1", TrackNumber: 1, Name: "Track 1", Availability: domain.Available}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileUnavailable(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_unavail_bulk", SongID: "s1", Slot: domain.SlotMain,
		}, "run_prev_bulk", now); err != nil {
			t.Fatal(err)
		}
		flags := []db.RecordFlag{db.FlagFailed}
		res, err := m.ResetMany(ctx, ResetSelection{
			Kinds:  []domain.ResourceKind{domain.ResourceAlbum},
			Filter: db.RecordFilter{Flags: flags, Now: now},
			What:   ResetAudio,
			States: AudioStatesForFlags(flags),
		})
		if err != nil {
			t.Fatalf("ResetMany(FlagFailed): %v", err)
		}
		if res.Reset != 1 {
			t.Fatalf("ResetMany(FlagFailed) on all-unavailable record = %+v, want reset=1", res)
		}
		if active, found, err := store.ActiveRunID(ctx, domain.ResourceAlbum, "alb_unavail_bulk"); err != nil || !found || active == "" {
			t.Fatalf("expected queued run after FlagFailed ResetMany, got active=%q found=%v err=%v", active, found, err)
		}
	})

	// Item 7b (R5 residual): When main slot is done (record state=complete) and
	// secondary quality slot ended unavailable, RetryRun on that failed run must
	// re-arm the secondary slot and queue a retry instead of returning AlreadyDownloaded.
	t.Run("RetryRun on secondary-slot all-unavailable failed run queues retry", func(t *testing.T) {
		t.Parallel()
		store := dbtest.Open(t)
		m := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_sec_unavail", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: "alb_sec_unavail", Name: "Atmos Missing", ArtistName: "Artist"}, Storefront: "us", Now: now,
			Tracks: []domain.Track{{SongID: "s1", TrackNumber: 1, Name: "Track 1", Availability: domain.Available}},
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileDone(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_unavail", SongID: "s1", Slot: domain.SlotMain,
		}, db.FileOutcome{Path: "a/1.m4a", Codec: "alac", Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.RequestSlots(ctx, domain.ResourceAlbum, "alb_sec_unavail", []string{"s1"}, "ec3", now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileUnavailable(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_unavail", SongID: "s1", Slot: "ec3",
		}, "run_sec_prev", now); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateJob(ctx, domain.Job{
			ID: "run_sec_prev", Input: "https://music.apple.com/us/album/alb_sec_unavail", Type: "album",
			CanonicalKey: "album:us:alb_sec_unavail", Status: domain.JobFailed, Error: "no tracks available for download",
			ResourceKind: domain.ResourceAlbum, ResourceID: "alb_sec_unavail",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		res, err := m.RetryRun(ctx, "run_sec_prev")
		if err != nil {
			t.Fatalf("RetryRun(secondary unavailable): %v", err)
		}
		if res.Job == nil || res.AlreadyDownloaded {
			t.Fatalf("RetryRun(secondary unavailable) = %+v, want queued retry job (not AlreadyDownloaded)", res)
		}
	})

	// R5 R3 counterexample: When main is done as ec3 and both secondary ec3
	// (conflicting) and secondary aac (retryable) are unavailable, RetryRun
	// must skip only conflicting ec3 and still re-arm and queue aac instead of
	// returning AlreadyDownloaded.
	t.Run("RetryRun skips conflicting ec3 secondary slot but still retries unavailable aac slot", func(t *testing.T) {
		t.Parallel()
		store := dbtest.Open(t)
		m := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_sec_mix", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: "alb_sec_mix", Name: "Mixed Slots", ArtistName: "Artist"}, Storefront: "us", Now: now,
			Tracks: []domain.Track{{SongID: "s1", TrackNumber: 1, Name: "Track 1", Availability: domain.Available}},
		}); err != nil {
			t.Fatal(err)
		}
		// Main done first as alac so RequestSlots can attach ec3 + aac; then both
		// secondary slots end unavailable and main switches/finishes as ec3.
		if err := store.MarkFileDone(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_mix", SongID: "s1", Slot: domain.SlotMain,
		}, db.FileOutcome{Path: "a/1-alac.m4a", Codec: "alac", Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.RequestSlots(ctx, domain.ResourceAlbum, "alb_sec_mix", []string{"s1"}, "ec3", now); err != nil {
			t.Fatal(err)
		}
		if err := store.RequestSlots(ctx, domain.ResourceAlbum, "alb_sec_mix", []string{"s1"}, "aac", now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileUnavailable(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_mix", SongID: "s1", Slot: "ec3",
		}, "run_mix_prev", now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileUnavailable(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_mix", SongID: "s1", Slot: "aac",
		}, "run_mix_prev", now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileDone(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_mix", SongID: "s1", Slot: domain.SlotMain,
		}, db.FileOutcome{Path: "a/1-ec3.m4a", Codec: "ec3", Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateJob(ctx, domain.Job{
			ID: "run_mix_prev", Input: "https://music.apple.com/us/album/alb_sec_mix", Type: "album",
			CanonicalKey: "album:us:alb_sec_mix", Status: domain.JobFailed, Error: "no tracks available for download",
			ResourceKind: domain.ResourceAlbum, ResourceID: "alb_sec_mix",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		res, err := m.RetryRun(ctx, "run_mix_prev")
		if err != nil {
			t.Fatalf("RetryRun(mixed unavailable): %v", err)
		}
		if res.Job == nil || res.AlreadyDownloaded {
			t.Fatalf("RetryRun(mixed unavailable) = %+v, want queued retry job for aac (not AlreadyDownloaded)", res)
		}
		files, err := store.ListFiles(ctx, domain.ResourceAlbum, "alb_sec_mix")
		if err != nil {
			t.Fatal(err)
		}
		states := map[string]domain.AudioState{}
		for _, f := range files {
			states[f.Slot] = f.AudioState
		}
		if states[domain.SlotMain] != domain.AudioDone {
			t.Fatalf("main slot state = %q, want done", states[domain.SlotMain])
		}
		if states["ec3"] != domain.AudioUnavailable {
			t.Fatalf("conflicting secondary ec3 slot state = %q, want unavailable", states["ec3"])
		}
		if states["aac"] != domain.AudioPending {
			t.Fatalf("retryable secondary aac slot state = %q, want pending", states["aac"])
		}
	})

	// R5 R4 counterexample: Adding a second track in AudioMissing must NOT
	// short-circuit RetryRun and skip re-arming track 1's retryable unavailable
	// secondary aac slot (while still skipping track 1's conflicting ec3 slot).
	t.Run("RetryRun resets both missing track 2 and retryable unavailable aac on track 1", func(t *testing.T) {
		t.Parallel()
		store := dbtest.Open(t)
		m := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_sec_mix2", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: "alb_sec_mix2", Name: "Mixed Two Tracks", ArtistName: "Artist"}, Storefront: "us", Now: now,
			Tracks: []domain.Track{
				{SongID: "s1", TrackNumber: 1, Name: "Track 1", Availability: domain.Available},
				{SongID: "s2", TrackNumber: 2, Name: "Track 2", Availability: domain.Available},
			},
		}); err != nil {
			t.Fatal(err)
		}
		// Track 1: main done as ec3; secondary ec3 (conflicting) and aac (retryable) both unavailable.
		if err := store.MarkFileDone(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_mix2", SongID: "s1", Slot: domain.SlotMain,
		}, db.FileOutcome{Path: "a/1-alac.m4a", Codec: "alac", Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.RequestSlots(ctx, domain.ResourceAlbum, "alb_sec_mix2", []string{"s1"}, "ec3", now); err != nil {
			t.Fatal(err)
		}
		if err := store.RequestSlots(ctx, domain.ResourceAlbum, "alb_sec_mix2", []string{"s1"}, "aac", now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileUnavailable(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_mix2", SongID: "s1", Slot: "ec3",
		}, "run_mix2_prev", now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileUnavailable(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_mix2", SongID: "s1", Slot: "aac",
		}, "run_mix2_prev", now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileDone(ctx, domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_mix2", SongID: "s1", Slot: domain.SlotMain,
		}, db.FileOutcome{Path: "a/1-ec3.m4a", Codec: "ec3", Now: now}); err != nil {
			t.Fatal(err)
		}
		// Track 2: main was done, then file went missing on disk.
		s2Main := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb_sec_mix2", SongID: "s2", Slot: domain.SlotMain}
		if err := store.MarkFileDone(ctx, s2Main, db.FileOutcome{Path: "a/2.m4a", Codec: "alac", Now: now}); err != nil {
			t.Fatal(err)
		}
		if marked, err := store.MarkFileMissing(ctx, s2Main, now); err != nil || !marked {
			t.Fatalf("MarkFileMissing(s2) = (%v, %v)", marked, err)
		}
		if err := store.CreateJob(ctx, domain.Job{
			ID: "run_mix2_prev", Input: "https://music.apple.com/us/album/alb_sec_mix2", Type: "album",
			CanonicalKey: "album:us:alb_sec_mix2", Status: domain.JobFailed, Error: "track failed",
			ResourceKind: domain.ResourceAlbum, ResourceID: "alb_sec_mix2",
			CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}

		res, err := m.RetryRun(ctx, "run_mix2_prev")
		if err != nil {
			t.Fatalf("RetryRun(two-track mixed): %v", err)
		}
		if res.Job == nil || res.AlreadyDownloaded {
			t.Fatalf("RetryRun(two-track mixed) = %+v, want queued retry job", res)
		}
		files, err := store.ListFiles(ctx, domain.ResourceAlbum, "alb_sec_mix2")
		if err != nil {
			t.Fatal(err)
		}
		states := map[string]domain.AudioState{}
		for _, f := range files {
			states[f.SongID+":"+f.Slot] = f.AudioState
		}
		if states["s1:main"] != domain.AudioDone {
			t.Fatalf("s1:main = %q, want done", states["s1:main"])
		}
		if states["s1:ec3"] != domain.AudioUnavailable {
			t.Fatalf("s1:ec3 = %q, want unavailable", states["s1:ec3"])
		}
		if states["s1:aac"] != domain.AudioPending {
			t.Fatalf("s1:aac = %q, want pending (must not be skipped when s2 is missing)", states["s1:aac"])
		}
		if states["s2:main"] != domain.AudioPending {
			t.Fatalf("s2:main = %q, want pending", states["s2:main"])
		}
	})
}

// R4 regression: ResetMany logs and surfaces secondary-slot quality conflicts
// rather than silently returning zero reset with nil error.
func TestResetManyReportsQualityConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	store := dbtest.Open(t)
	m := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))

	if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "alb_c", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "alb_c", Name: "Conflict Album", ArtistName: "A"}, Storefront: "us", Now: now,
		Tracks: []domain.Track{{SongID: "s1", TrackNumber: 1, Name: "T1", Availability: domain.Available}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb_c", SongID: "s1", Slot: domain.SlotMain,
	}, db.FileOutcome{Path: "c/1.m4a", Codec: "alac", Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.RequestSlots(ctx, domain.ResourceAlbum, "alb_c", []string{"s1"}, "aac", now); err != nil {
		t.Fatal(err)
	}

	// All selected records conflict -> returns ErrQualityPresent with SkippedConflict=1.
	res, err := m.ResetMany(ctx, ResetSelection{
		Kinds:  []domain.ResourceKind{domain.ResourceAlbum},
		Filter: db.RecordFilter{States: []domain.RecordState{domain.RecordComplete}},
		What:   ResetAudio,
		Slot:   domain.SlotMain,
		Codecs: []string{"aac"},
	})
	if !errors.Is(err, db.ErrQualityPresent) || res.SkippedConflict != 1 || res.Reset != 0 {
		t.Fatalf("ResetMany(all conflict) = (%+v, %v), want SkippedConflict=1 and ErrQualityPresent", res, err)
	}
}

func TestManagerHasCompletionHook(t *testing.T) {
	t.Parallel()
	job := domain.Job{ID: "job-1", Type: "album", ResourceKind: domain.ResourceAlbum}

	var nilMgr *Manager
	if nilMgr.HasCompletionHook(job) {
		t.Fatal("nil Manager must report false")
	}

	store := dbtest.Open(t)
	m := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if m.HasCompletionHook(job) {
		t.Fatal("Manager without hooks must report false")
	}

	m.SetHooks(hooks.NewDispatcher(hooks.Config{
		Enabled: true,
		Entries: []hooks.Entry{
			{Name: "failed-only", Type: "webhook", Events: []string{"job_failed"}, URL: "http://example.test"},
		},
	}, m.Event, slog.New(slog.NewTextHandler(io.Discard, nil))))
	if m.HasCompletionHook(job) {
		t.Fatal("job_failed-only hook must report false")
	}

	// SkipEmpty hooks still match in-memory ProcessJob snapshots whose
	// CompletedItems has not been reloaded from SQLite yet.
	m.SetHooks(hooks.NewDispatcher(hooks.Config{
		Enabled: true,
		Entries: []hooks.Entry{
			{Name: "library-scan", Type: "webhook", Events: []string{"job_finished"}, URL: "http://example.test", SkipEmpty: true},
		},
	}, m.Event, slog.New(slog.NewTextHandler(io.Discard, nil))))
	if !m.HasCompletionHook(job) {
		t.Fatal("enabled SkipEmpty job_finished hook must report true even when CompletedItems == 0")
	}
}
