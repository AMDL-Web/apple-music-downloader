package hooks

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/config"
	"amdl/internal/domain"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError + 100}))
}

type eventCollector struct {
	mu   sync.Mutex
	evs  []domain.Event
	done chan struct{}
	want int
}

type recordingRunner struct {
	mu    sync.Mutex
	calls []string
}

func (r *recordingRunner) Run(_ context.Context, entry Entry, _ Payload) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, entry.Name)
	return nil
}

func (r *recordingRunner) reset() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = nil
}

func (r *recordingRunner) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.calls...)
}

func newEventCollector(want int) *eventCollector {
	return &eventCollector{done: make(chan struct{}), want: want}
}

func (c *eventCollector) record(_ context.Context, ev domain.Event) error {
	c.mu.Lock()
	c.evs = append(c.evs, ev)
	n := len(c.evs)
	c.mu.Unlock()
	if n >= c.want {
		select {
		case <-c.done:
		default:
			close(c.done)
		}
	}
	return nil
}

func (c *eventCollector) wait(t *testing.T) []domain.Event {
	t.Helper()
	select {
	case <-c.done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for hook events")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]domain.Event{}, c.evs...)
}

func boolPtr(b bool) *bool { return &b }

func TestDispatchSkipsWhenGloballyDisabled(t *testing.T) {
	t.Parallel()
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := Config{Enabled: false, Entries: []Entry{
		{Name: "h", Type: "webhook", Events: []string{"job_finished"}, URL: server.URL},
	}}
	d := NewDispatcher(cfg, nil, discardLogger())
	d.Dispatch("job_finished", domain.Job{ID: "j1", Type: "song"}, nil)
	d.Shutdown(context.Background())

	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("calls = %d, want 0 when hooks.enabled = false", got)
	}
}

func TestList(t *testing.T) {
	t.Parallel()
	var nilDispatcher *Dispatcher
	if got := nilDispatcher.List(); got.Enabled || got.Entries == nil || len(got.Entries) != 0 {
		t.Fatalf("nil dispatcher listing = %+v, want disabled with empty non-nil entries", got)
	}

	entries := []Entry{
		{Name: "default-enabled", Type: "webhook", Events: []string{"job_finished"},
			URL: "https://user:pw@api.example.com/bot123:secret/send?token=x", Headers: map[string]string{"X-Token": "secret", "Accept": "*/*"}},
		{Name: "explicit-enabled", Enabled: boolPtr(true), Type: "exec", Events: []string{"job_failed"}, JobTypes: []string{"album"}, Command: "secret.sh"},
		{Name: "disabled", Enabled: boolPtr(false), Type: "webhook", Events: []string{"job_queued"}, JobTypes: []string{},
			URL: "http://jellyfin.local:8096/Library/Refresh", Method: "PUT", MaxAttempts: 3, Body: "{{json .job.id}}"},
	}
	d := NewDispatcher(Config{Enabled: false, Entries: entries}, nil, discardLogger())
	// A webhook shows its origin and header names only: the path, query,
	// user info, header values and body can carry tokens.
	want := Listing{Enabled: false, Entries: []ListedEntry{
		{Name: "default-enabled", Enabled: true, Type: "webhook", Events: []string{"job_finished"}, JobTypes: []string{},
			Method: "POST", Origin: "https://api.example.com", HeaderNames: []string{"Accept", "X-Token"}, MaxAttempts: 1, Revision: EntryRevision(entries[0])},
		{Name: "explicit-enabled", Enabled: true, Type: "exec", Events: []string{"job_failed"}, JobTypes: []string{"album"}},
		{Name: "disabled", Enabled: false, Type: "webhook", Events: []string{"job_queued"}, JobTypes: []string{},
			Method: "PUT", Origin: "http://jellyfin.local:8096", MaxAttempts: 3, Revision: EntryRevision(entries[2])},
	}}
	if got := d.List(); !reflect.DeepEqual(got, want) {
		t.Fatalf("listing = %+v, want %+v", got, want)
	}
}

func TestDispatchRunsEveryEnabledMatch(t *testing.T) {
	t.Parallel()
	runner := &recordingRunner{}
	const runnerType = "match-test"
	cfg := Config{Enabled: true, Entries: []Entry{
		{Name: "first", Type: runnerType, Events: []string{"job_finished"}},
		{Name: "second", Type: runnerType, Events: []string{"job_finished"}},
		{Name: "queued", Type: runnerType, Events: []string{"job_queued"}},
		{Name: "disabled", Enabled: boolPtr(false), Type: runnerType, Events: []string{"job_finished"}},
		{Name: "wrong-event", Type: runnerType, Events: []string{"job_failed"}},
		{Name: "wrong-job-type", Type: runnerType, Events: []string{"job_finished"}, JobTypes: []string{"album"}},
	}}
	force := true
	tests := []struct {
		name  string
		event string
		want  []string
	}{
		{name: "job finished", event: "job_finished", want: []string{"first", "second"}},
		{name: "job queued", event: "job_queued", want: []string{"queued"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner.reset()
			job := domain.Job{ID: "job-1", Type: "song", Overrides: &config.DownloadOverrides{CodecAlternative: &force}}
			d := NewDispatcher(cfg, nil, discardLogger())
			d.runner = runner
			d.Dispatch(tt.event, job, nil)
			if err := d.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			got := runner.snapshot()
			sort.Strings(got)
			if strings.Join(got, ",") != strings.Join(tt.want, ",") {
				t.Fatalf("called hooks = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDispatchRunsMatchingWebhookAndRecordsSuccessEvent(t *testing.T) {
	t.Parallel()
	var gotBody []byte
	var mu sync.Mutex
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotBody, _ = io.ReadAll(r.Body)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := Config{Enabled: true, Entries: []Entry{
		{Name: "emby-refresh", Type: "webhook", Events: []string{"job_finished"}, URL: server.URL},
	}}
	collector := newEventCollector(2) // hook_started + hook_succeeded
	d := NewDispatcher(cfg, collector.record, discardLogger())

	job := domain.Job{ID: "job-1", Type: "album", Status: domain.JobCompleted, Input: "https://music.apple.com/us/album/x/1"}
	items := []domain.JobItem{{ID: "item-1", Title: "Song 1", Status: domain.ItemCompleted, OutputPath: "/data/out/1.m4a"}}
	d.Dispatch("job_finished", job, items)

	evs := collector.wait(t)
	d.Shutdown(context.Background())

	var sawStarted, sawSucceeded bool
	for _, ev := range evs {
		if ev.JobID != "job-1" || ev.Phase != "emby-refresh" {
			t.Fatalf("unexpected event: %+v", ev)
		}
		switch ev.Type {
		case "hook_started":
			sawStarted = true
		case "hook_succeeded":
			sawSucceeded = true
		default:
			t.Fatalf("unexpected event type: %s", ev.Type)
		}
	}
	if !sawStarted || !sawSucceeded {
		t.Fatalf("events = %+v, want hook_started and hook_succeeded", evs)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(gotBody) == 0 {
		t.Fatal("webhook received empty body, want the JSON payload")
	}
}

// A webhook answering a non-2xx status fails the attempt and records
// hook_failed. TestDispatchRetriesAfterTheRetryDelay covers the retries.
func TestDispatchWebhookFailureRecordsFailure(t *testing.T) {
	t.Parallel()
	var attempts int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&attempts, 1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	cfg := Config{Enabled: true, Entries: []Entry{
		{Name: "flaky", Type: "webhook", Events: []string{"job_finished"}, URL: server.URL},
	}}
	collector := newEventCollector(2) // hook_started + hook_failed
	d := NewDispatcher(cfg, collector.record, discardLogger())
	d.Dispatch("job_finished", domain.Job{ID: "job-1", Type: "song"}, nil)
	evs := collector.wait(t)
	d.Shutdown(context.Background())

	if got := atomic.LoadInt32(&attempts); got != 1 {
		t.Fatalf("attempts = %d, want 1 (max_attempts unset)", got)
	}
	if last := evs[len(evs)-1]; last.Type != domain.EventHookFailed || !strings.Contains(last.Message, "500") {
		t.Fatalf("last event = %s %q, want hook_failed naming the 500", last.Type, last.Message)
	}
}

func TestDispatchExecRunsCommandWithEnvAndStdin(t *testing.T) {
	t.Parallel()
	outPath := filepath.Join(t.TempDir(), "out.txt")
	cmd := "cat > " + outPath + " && printf '%s' \"$AMDL_JOB_ID:$AMDL_JOB_STATUS\" >> " + outPath
	if runtime.GOOS == "windows" {
		cmd = `findstr "^" > "` + outPath + `" && echo %AMDL_JOB_ID%:%AMDL_JOB_STATUS% >> "` + outPath + `"`
	}
	cfg := Config{Enabled: true, Entries: []Entry{
		{
			Name: "post-process", Type: "exec", Events: []string{"job_finished"},
			Command: cmd,
		},
	}}
	collector := newEventCollector(2)
	d := NewDispatcher(cfg, collector.record, discardLogger())
	job := domain.Job{ID: "job-42", Type: "song", Status: domain.JobCompleted}
	d.Dispatch("job_finished", job, nil)
	collector.wait(t)
	d.Shutdown(context.Background())

	got, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read output file: %v", err)
	}
	if len(got) == 0 {
		t.Fatal("exec hook produced no output; stdin payload or env vars may not be wired")
	}
	if !strings.Contains(string(got), "job-42:completed") {
		t.Fatalf("output = %q, want to contain job-42:completed", got)
	}
}

// TestPendingTracksInFlightHookExecution guards the fix for a PR review
// finding: a job's own terminal event is not the last event its stream will
// ever see, because hook dispatch is fire-and-forget and can keep recording
// hook_started/hook_succeeded/hook_failed well after that. Pending must
// report true for the whole time an execution is in flight and only flip to
// false once its terminal hook event has actually been recorded.
func TestPendingTracksInFlightHookExecution(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := Config{Enabled: true, Entries: []Entry{
		{Name: "h", Type: "webhook", Events: []string{"job_finished"}, URL: server.URL},
	}}
	collector := newEventCollector(2) // hook_started + hook_succeeded
	d := NewDispatcher(cfg, collector.record, discardLogger())

	if d.Pending("job-1") {
		t.Fatal("Pending before Dispatch = true, want false")
	}
	d.Dispatch("job_finished", domain.Job{ID: "job-1", Type: "song"}, nil)
	// Dispatch counts the execution before it returns, so no wait is needed.
	if !d.Pending("job-1") {
		t.Fatal("Pending after Dispatch = false while the hook is blocked")
	}

	close(release) // let the blocked webhook call, and hook_succeeded, proceed
	collector.wait(t)
	d.Shutdown(context.Background())

	if d.Pending("job-1") {
		t.Fatal("Pending after hook completion = true, want false")
	}
}

// A stream that saw a job's last hook event may still have read the hook as
// pending; OnIdle is how it learns, at once, that nothing more will come.
func TestOnIdleRunsWhenTheLastHookEnds(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer server.Close()
	cfg := Config{Enabled: true, Entries: []Entry{
		{Name: "a", Type: "webhook", Events: []string{"job_finished"}, URL: server.URL},
		{Name: "b", Type: "webhook", Events: []string{"job_finished"}, URL: server.URL},
	}}
	d := NewDispatcher(cfg, newEventCollector(4).record, discardLogger())
	idle := make(chan string, 4)
	d.OnIdle(func(jobID string) {
		if d.Pending(jobID) {
			t.Errorf("OnIdle ran while %s still had a hook pending", jobID)
		}
		idle <- jobID
	})
	d.Dispatch("job_finished", domain.Job{ID: "job-1", Type: "song"}, nil)
	select {
	case got := <-idle:
		if got != "job-1" {
			t.Fatalf("OnIdle(%q), want job-1", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("OnIdle never ran")
	}
	d.Shutdown(context.Background())
	if len(idle) != 0 {
		t.Errorf("OnIdle ran %d more times for two hooks of one job", len(idle))
	}
}

// TestShutdownRejectsDispatchAfterClose exercises the WaitGroup safety fix:
// a Shutdown that has already flipped closed=true must not race a concurrent
// Dispatch's wg.Add against its own wg.Wait. Run under -race to catch a
// regression back to the unguarded version.
func TestShutdownRejectsDispatchAfterClose(t *testing.T) {
	t.Parallel()
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := Config{Enabled: true, Entries: []Entry{
		{Name: "h", Type: "webhook", Events: []string{"job_finished"}, URL: server.URL},
	}}
	d := NewDispatcher(cfg, nil, discardLogger())

	d.Shutdown(context.Background())
	d.Dispatch("job_finished", domain.Job{ID: "job-1", Type: "song"}, nil)
	d.Shutdown(context.Background())

	if got := atomic.LoadInt32(&calls); got != 0 {
		t.Fatalf("calls = %d, want 0: Dispatch after Shutdown must be a no-op", got)
	}
}

func TestShutdownCanBeWaitedAgainAfterTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		started := make(chan struct{})
		release := make(chan struct{})
		released := false
		defer func() {
			if !released {
				close(release)
			}
		}()

		d := NewDispatcher(Config{Enabled: true, Entries: []Entry{{
			Name: "blocking", Type: "webhook", Events: []string{"job_finished"}, URL: "http://blocking.test/hook",
		}}}, nil, discardLogger())
		d.runner = runnerFunc(func(_ context.Context, _ Entry, _ Payload) error {
			close(started)
			<-release
			return nil
		})
		d.Dispatch("job_finished", domain.Job{ID: "job-1", Type: "song"}, nil)
		<-started

		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
		defer cancel()
		if err := d.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
			released = true
			close(release)
			_ = d.Wait(t.Context())
			t.Fatalf("Shutdown error = %v, want deadline exceeded", err)
		}

		released = true
		close(release)
		if err := d.Wait(t.Context()); err != nil {
			t.Fatalf("Wait after timed-out Shutdown: %v", err)
		}
	})
}

// TestConcurrentDispatchAndShutdownDoesNotRace fuzzes the exact race the
// mutex guard exists to prevent: a producer goroutine calling Dispatch while
// another goroutine calls Shutdown. Must be run with -race.
func TestConcurrentDispatchAndShutdownDoesNotRace(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	cfg := Config{Enabled: true, Entries: []Entry{
		{Name: "h", Type: "webhook", Events: []string{"job_finished"}, URL: server.URL},
	}}
	d := NewDispatcher(cfg, nil, discardLogger())

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			d.Dispatch("job_finished", domain.Job{ID: "job-1", Type: "song"}, nil)
		}
	}()

	d.Shutdown(context.Background())
	wg.Wait()
}

func TestWouldDispatchFastPath(t *testing.T) {
	t.Parallel()
	var nilDisp *Dispatcher
	if nilDisp.Pending("job-1") {
		t.Fatal("nil *Dispatcher Pending = true, want false")
	}
	if nilDisp.WouldDispatch("job_finished", domain.Job{Type: "album"}) {
		t.Fatal("nil dispatcher must report false")
	}
	disabled := NewDispatcher(Config{Enabled: false, Entries: []Entry{
		{Name: "h", Type: "webhook", Events: []string{"job_finished"}, URL: "http://example.test"},
	}}, nil, discardLogger())
	if disabled.WouldDispatch("job_finished", domain.Job{Type: "album"}) {
		t.Fatal("disabled dispatcher must report false")
	}
	enabled := NewDispatcher(Config{Enabled: true, Entries: []Entry{
		{Name: "song-only", Type: "webhook", Events: []string{"job_finished"}, JobTypes: []string{"song"}, URL: "http://example.test"},
		{Name: "artist-only", Type: "webhook", Events: []string{"job_failed"}, JobTypes: []string{"artist"}, URL: "http://example.test"},
	}}, nil, discardLogger())
	if enabled.WouldDispatch("job_queued", domain.Job{Type: "album"}) {
		t.Fatal("unmatched event must report false")
	}
	// Album records may carry individual songs, so WouldDispatch conservatively returns true.
	if !enabled.WouldDispatch("job_finished", domain.Job{Type: "album", ResourceKind: domain.ResourceAlbum}) {
		t.Fatal("album job must match song-scoped hook conservatively")
	}
	if enabled.WouldDispatch("job_finished", domain.Job{Type: "playlist", ResourceKind: domain.ResourcePlaylist}) {
		t.Fatal("playlist job must not match song-only hook")
	}
	if !enabled.WouldDispatch("job_failed", domain.Job{Type: "album", Trigger: domain.TriggerArtist}) {
		t.Fatal("artist-triggered job must match artist-scoped hook")
	}
}

func TestSkipEmptySkipsZeroCompletedFinishedJobs(t *testing.T) {
	t.Parallel()
	var ran []string
	var mu sync.Mutex
	d := NewDispatcher(Config{Enabled: true, Entries: []Entry{
		{Name: "skip-empty", Type: "webhook", Events: []string{"job_finished", "job_failed"}, SkipEmpty: true, URL: "http://example.test"},
		{Name: "always", Type: "webhook", Events: []string{"job_finished"}, URL: "http://example.test"},
	}}, nil, discardLogger())
	d.runner = runnerFunc(func(_ context.Context, entry Entry, payload Payload) error {
		mu.Lock()
		ran = append(ran, entry.Name+":"+payload.Event+":"+payload.Job.ID)
		mu.Unlock()
		return nil
	})

	emptyJob := domain.Job{ID: "j-empty", Type: "album", CompletedItems: 0, SkippedItems: 5}
	if !d.WouldDispatch("job_finished", emptyJob) {
		t.Fatal("always hook should still match empty finished job")
	}
	onlySkip := NewDispatcher(Config{Enabled: true, Entries: []Entry{
		{Name: "skip-empty", Type: "webhook", Events: []string{"job_finished"}, SkipEmpty: true, URL: "http://example.test"},
	}}, nil, discardLogger())
	if onlySkip.WouldDispatch("job_finished", emptyJob) {
		t.Fatal("skip_empty hook must not match empty job_finished in WouldDispatch")
	}
	if !onlySkip.WouldDispatch("job_finished", domain.Job{ID: "j-ok", Type: "album", CompletedItems: 1}) {
		t.Fatal("skip_empty hook must match non-empty job_finished")
	}

	d.Dispatch("job_finished", emptyJob, nil)
	d.Dispatch("job_failed", emptyJob, nil)
	d.Dispatch("job_finished", domain.Job{ID: "j-written", Type: "album", CompletedItems: 2}, nil)
	if err := d.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	want := map[string]bool{
		"always:job_finished:j-empty":       true,
		"skip-empty:job_failed:j-empty":     true,
		"skip-empty:job_finished:j-written": true,
		"always:job_finished:j-written":     true,
	}
	if len(ran) != len(want) {
		t.Fatalf("ran = %v, want %v", ran, want)
	}
	for _, r := range ran {
		if !want[r] {
			t.Errorf("unexpected execution %q", r)
		}
	}
}

type runnerFunc func(ctx context.Context, entry Entry, payload Payload) error

func (f runnerFunc) Run(ctx context.Context, entry Entry, payload Payload) error {
	return f(ctx, entry, payload)
}

func TestWebhookAndExecPoolsAreIsolatedAndBounded(t *testing.T) {
	t.Parallel()
	releaseExec := make(chan struct{})
	execStarted := make(chan struct{}, 2)
	webhookDone := make(chan struct{}, 1)

	var failedMu sync.Mutex
	var failedMsgs []string
	rec := func(_ context.Context, ev domain.Event) error {
		if ev.Type == domain.EventHookFailed {
			failedMu.Lock()
			failedMsgs = append(failedMsgs, ev.JobID+":"+ev.Message)
			failedMu.Unlock()
		}
		return nil
	}

	d := NewDispatcher(Config{Enabled: true, Entries: []Entry{
		{Name: "slow-exec", Type: "exec", Events: []string{"job_finished"}, Command: "/bin/true"},
		{Name: "fast-hook", Type: "webhook", Events: []string{"job_finished"}, URL: "http://example.test"},
	}}, rec, discardLogger())
	// Low-cap waiting queue for saturation testing.
	d.execPool.maxWaiting = 1
	d.runner = runnerFunc(func(ctx context.Context, entry Entry, _ Payload) error {
		if entry.Type == typeExec {
			select {
			case execStarted <- struct{}{}:
			default:
			}
			select {
			case <-releaseExec:
			case <-ctx.Done():
				return ctx.Err()
			}
			return nil
		}
		select {
		case webhookDone <- struct{}{}:
		default:
		}
		return nil
	})

	// Fill both exec running slots.
	d.Dispatch("job_finished", domain.Job{ID: "j1", Type: "album"}, nil)
	d.Dispatch("job_finished", domain.Job{ID: "j2", Type: "album"}, nil)
	for range 2 {
		select {
		case <-execStarted:
		case <-time.After(3 * time.Second):
			t.Fatal("exec slots did not fill in time")
		}
	}

	// Webhook must still run immediately while exec pool is 100% occupied.
	select {
	case <-webhookDone:
	case <-time.After(3 * time.Second):
		t.Fatal("webhook was starved by saturated exec pool")
	}

	// One exec can wait (maxWaiting=1); the next must saturate and fail fast.
	d.Dispatch("job_finished", domain.Job{ID: "j3", Type: "album"}, nil)
	d.Dispatch("job_finished", domain.Job{ID: "j4", Type: "album"}, nil)

	close(releaseExec)
	if err := d.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	failedMu.Lock()
	defer failedMu.Unlock()
	foundSaturated := false
	for _, msg := range failedMsgs {
		if strings.Contains(msg, "j4:") && strings.Contains(msg, "saturated") {
			foundSaturated = true
		}
	}
	if !foundSaturated {
		t.Fatalf("expected saturated failure for j4, got %v", failedMsgs)
	}
}

func TestPerEntryTimeoutIsApplied(t *testing.T) {
	t.Parallel()
	var gotDeadline time.Duration
	d := NewDispatcher(Config{Enabled: true, Entries: []Entry{
		{Name: "custom-timeout", Type: "exec", Events: []string{"job_finished"}, Command: "/bin/true", TimeoutSeconds: 45},
	}}, nil, discardLogger())
	d.runner = runnerFunc(func(ctx context.Context, _ Entry, _ Payload) error {
		dl, ok := ctx.Deadline()
		if !ok {
			t.Error("attempt context missing deadline")
			return nil
		}
		gotDeadline = time.Until(dl)
		return nil
	})
	d.Dispatch("job_finished", domain.Job{ID: "j1", Type: "album"}, nil)
	if err := d.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if gotDeadline < 40*time.Second || gotDeadline > 46*time.Second {
		t.Fatalf("attempt deadline remaining = %s, want ~45s", gotDeadline)
	}
}

type captureSlogHandler struct {
	mu      sync.Mutex
	records []slog.Record
}

func (h *captureSlogHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *captureSlogHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.records = append(h.records, r.Clone())
	h.mu.Unlock()
	return nil
}
func (h *captureSlogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *captureSlogHandler) WithGroup(string) slog.Handler      { return h }

func TestDispatcherLogsTerminalFailureAtErrorLevel(t *testing.T) {
	t.Parallel()
	cap := &captureSlogHandler{}
	logger := slog.New(cap)
	d := NewDispatcher(Config{Enabled: true, Entries: []Entry{
		{Name: "failing-hook", Type: "webhook", Events: []string{"job_finished"}, URL: "https://example.invalid/hook", MaxAttempts: 1},
	}}, nil, logger)
	d.runner = runnerFunc(func(context.Context, Entry, Payload) error {
		return errors.New("unexpected status 500")
	})

	d.Dispatch("job_finished", domain.Job{ID: "j1", Type: "album"}, nil)
	if err := d.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}

	cap.mu.Lock()
	defer cap.mu.Unlock()
	foundErr := false
	for _, r := range cap.records {
		if r.Level == slog.LevelError && strings.Contains(r.Message, "hook execution failed") {
			foundErr = true
			break
		}
	}
	if !foundErr {
		t.Fatalf("expected terminal hook failure logged at ERROR level; got %d records", len(cap.records))
	}
}
