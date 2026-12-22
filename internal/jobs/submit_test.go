package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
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

func TestSubmitBatchStoresOverridesOnEveryJob(t *testing.T) {
	t.Parallel()
	manager := newTestManager(t)
	force := true
	overrides := &config.DownloadOverrides{CodecAlternative: &force}
	resp := manager.SubmitBatch(context.Background(), []string{
		"station|us|ra.1",
		"playlist|us|pl.u-private",
		"station|us|1",
	}, overrides)
	if resp.Accepted != 3 {
		t.Fatalf("accepted = %d, want 3: %+v", resp.Accepted, resp.Results)
	}
	for _, result := range resp.Results {
		job, err := manager.store.GetJob(context.Background(), result.Job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.Overrides == nil || job.Overrides.CodecAlternative == nil || !*job.Overrides.CodecAlternative {
			t.Fatalf("job %s (%s) overrides = %+v, want codec_alternative", result.Job.ID, result.URL, job.Overrides)
		}
	}
}

func TestSubmitBatchRejectsActiveDuplicateButAllowsAfterCompletion(t *testing.T) {
	t.Parallel()
	manager := newTestManager(t)
	ctx := context.Background()

	first := manager.SubmitBatch(ctx, []string{"station|us|222"}, nil)
	if first.Accepted != 1 {
		t.Fatalf("first submit = %+v, want 1 accepted", first)
	}
	jobID := first.Results[0].Job.ID

	second := manager.SubmitBatch(ctx, []string{"station|us|222"}, nil)
	if second.Results[0].Status != domain.SubmitDuplicateActive || second.Results[0].ExistingJobID != jobID ||
		second.Results[0].Error == nil || second.Results[0].Error.Code != "duplicate_active" {
		t.Fatalf("second submit = %+v, want duplicate_active for %s", second.Results[0], jobID)
	}

	done, err := manager.store.GetJob(ctx, jobID)
	if err != nil {
		t.Fatal(err)
	}
	done.Status = domain.JobCompleted
	if err := manager.store.UpdateJob(ctx, done); err != nil {
		t.Fatal(err)
	}

	// A one-off run is never queued twice: the input gets a new run.
	third := manager.SubmitBatch(ctx, []string{"station|us|222"}, nil)
	if got := third.Results[0]; got.Status != domain.SubmitAccepted || got.Job == nil || got.Job.ID == jobID {
		t.Fatalf("third submit = %+v, want a new run after %s completed", got, jobID)
	}
}

// SubmitBatch answers each URL of a batch on its own: a URL the batch already
// named, a full queue, an invalid URL and a store failure each reject only
// their own entry, with the status and error code clients switch on. A store
// failure is not a verdict on the URL: it is status error with store_error,
// which tells the client to retry, never invalid.
func TestSubmitBatchRejectsEntries(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name          string
		setup         func(t *testing.T, m *Manager)
		urls          []string
		statuses      []domain.SubmitStatus
		codes         []string
		messages      []string
		wantNoDetails bool
		accepted      int
	}{
		{
			name:     "duplicate in request",
			urls:     []string{"album|us|111", "station|us|222", "album|us|111"},
			statuses: []domain.SubmitStatus{domain.SubmitAccepted, domain.SubmitAccepted, domain.SubmitDuplicateInRequest},
			codes:    []string{"", "", "duplicate_in_request"}, accepted: 2,
		},
		{
			name:     "queue full keeps the accepted entry",
			setup:    func(_ *testing.T, m *Manager) { m.capacity = 1 },
			urls:     []string{"station|us|1", "station|us|2", "station|us|3"},
			statuses: []domain.SubmitStatus{domain.SubmitAccepted, domain.SubmitQueueFull, domain.SubmitQueueFull},
			codes:    []string{"", "queue_full", "queue_full"}, accepted: 1,
		},
		{
			name:          "invalid url",
			urls:          []string{"bad:not-a-url"},
			statuses:      []domain.SubmitStatus{domain.SubmitInvalid},
			codes:         []string{"invalid_url"},
			messages:      []string{"bad test url"},
			wantNoDetails: true,
		},
		{
			name: "store failure",
			setup: func(t *testing.T, m *Manager) {
				if err := m.store.Close(); err != nil {
					t.Fatal(err)
				}
			},
			urls:     []string{"station|us|1"},
			statuses: []domain.SubmitStatus{domain.SubmitServerError},
			codes:    []string{"store_error"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			manager := newTestManager(t)
			if tt.setup != nil {
				tt.setup(t, manager)
			}
			resp := manager.SubmitBatch(context.Background(), tt.urls, nil)
			if len(resp.Results) != len(tt.urls) {
				t.Fatalf("results = %+v, want %d", resp.Results, len(tt.urls))
			}
			for i, got := range resp.Results {
				code := ""
				if got.Error != nil {
					code = got.Error.Code
				}
				if got.Status != tt.statuses[i] || code != tt.codes[i] {
					t.Errorf("result %d = %s/%q, want %s/%q", i, got.Status, code, tt.statuses[i], tt.codes[i])
				}
				if i < len(tt.messages) && tt.messages[i] != "" {
					if got.Error == nil || got.Error.Message != tt.messages[i] {
						t.Errorf("result %d message = %+v, want %q", i, got.Error, tt.messages[i])
					}
				}
				if tt.wantNoDetails && got.Error != nil && got.Error.Details != nil {
					t.Errorf("result %d details = %v, want nil", i, got.Error.Details)
				}
			}
			if resp.Accepted != tt.accepted || resp.Rejected != len(tt.urls)-tt.accepted {
				t.Fatalf("resp = %d accepted / %d rejected, want %d / %d", resp.Accepted, resp.Rejected, tt.accepted, len(tt.urls)-tt.accepted)
			}
		})
	}
}

func TestJobQueuedDispatchesHook(t *testing.T) {
	t.Parallel()
	var calls int32
	var mu sync.Mutex
	var gotEvent, gotStatus string
	var gotTotal, gotItems int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload struct {
			Event string `json:"event"`
			Job   struct {
				Status     string `json:"status"`
				TotalItems int    `json:"total_items"`
			} `json:"job"`
			Items []struct{} `json:"items"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		mu.Lock()
		gotEvent = payload.Event
		gotStatus = payload.Job.Status
		gotTotal = payload.Job.TotalItems
		gotItems = len(payload.Items)
		mu.Unlock()
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	store := dbtest.Open(t)

	hooksCfg := hooks.Config{Enabled: true, Entries: []hooks.Entry{
		{Name: "on-queued", Type: "webhook", Events: []string{"job_queued"}, URL: server.URL},
	}}
	manager := NewManager(store, events.NewHub(), keyedProcessor{}, 1, slog.Default())
	dispatcher := hooks.NewDispatcher(hooksCfg, manager.Event, slog.Default())
	manager.SetHooks(dispatcher)

	// Deliberately do NOT start workers: the creation hook fires from
	// SubmitBatch itself, so the job stays queued and only job_queued can fire.
	resp := manager.SubmitBatch(context.Background(), []string{"station|us|1"}, nil)
	if resp.Accepted != 1 {
		t.Fatalf("submit = %+v, want 1 accepted", resp)
	}

	// SubmitBatch dispatched the hook before it returned; draining the
	// dispatcher waits for the call.
	dispatcher.Shutdown(context.Background())

	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("webhook calls = %d, want 1 after job creation", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if gotEvent != "job_queued" {
		t.Fatalf("event = %q, want job_queued", gotEvent)
	}
	if gotStatus != string(domain.JobQueued) {
		t.Fatalf("job status = %q, want %q", gotStatus, domain.JobQueued)
	}
	if gotTotal != 0 || gotItems != 0 {
		t.Fatalf("creation payload total_items=%d items=%d, want 0 and 0 (no tracks resolved yet)", gotTotal, gotItems)
	}
}

func TestRetryRefusesActiveCompletedMissingAndDuplicateJobs(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	ctx := context.Background()
	now := time.Now().UTC()
	manager := NewManager(store, events.NewHub(), recoveryProcessor{}, 1, slog.Default())

	for i, status := range []domain.JobStatus{domain.JobQueued, domain.JobRunning, domain.JobCompleted} {
		job := domain.Job{ID: "job-" + string(status), Input: "in", Type: "song", CanonicalKey: "song:cn:" + strconv.Itoa(i), Status: status, CreatedAt: now, UpdatedAt: now}
		if err := store.CreateJob(ctx, job); err != nil {
			t.Fatal(err)
		}
		if err := manager.Retry(ctx, job.ID); !errors.Is(err, ErrJobNotRetryable) {
			t.Fatalf("Retry(%s job) = %v, want ErrJobNotRetryable", status, err)
		}
	}

	if err := manager.Retry(ctx, "no-such-job"); !errors.Is(err, db.ErrJobNotFound) {
		t.Fatalf("Retry(missing job) = %v, want ErrJobNotFound", err)
	}

	// The same canonical key already has an active job (resubmitted by the
	// user): retrying the old failed job must be refused, not trip the
	// partial unique index.
	failed := domain.Job{ID: "job-old-failed", Input: "in", Type: "song", CanonicalKey: "song:cn:dup", Status: domain.JobFailed, CreatedAt: now, UpdatedAt: now}
	active := domain.Job{ID: "job-new-active", Input: "in", Type: "song", CanonicalKey: "song:cn:dup", Status: domain.JobQueued, CreatedAt: now, UpdatedAt: now}
	for _, job := range []domain.Job{failed, active} {
		if err := store.CreateJob(ctx, job); err != nil {
			t.Fatal(err)
		}
	}
	if err := manager.Retry(ctx, failed.ID); !errors.Is(err, db.ErrDuplicateActive) {
		t.Fatalf("Retry(failed job with active duplicate) = %v, want ErrDuplicateActive", err)
	}
	if depth := manager.QueueStats().QueueDepth; depth != 0 {
		t.Fatalf("queue depth = %d, want 0 after refused retries", depth)
	}
}

// A run of no record whose link names an album, as the 1.x history the
// upgrade imports, is retried as an add of that link: the album becomes a
// record and the new run is its run, so what it downloads counts.
func TestRetryOfARunOfNoRecordAddsItsRecord(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	ctx := context.Background()
	now := time.Now().UTC()
	manager := NewManager(store, events.NewHub(), recoveryProcessor{}, 1, slog.Default())
	old := domain.Job{ID: "job-1x", Input: "https://music.apple.com/cn/album/x/555", Type: "album", CanonicalKey: "album:cn:555",
		Status: domain.JobCancelled, Trigger: domain.TriggerImport1x, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateJob(ctx, old); err != nil {
		t.Fatal(err)
	}
	res, err := manager.RetryRun(ctx, old.ID)
	if err != nil {
		t.Fatal(err)
	}
	if res.Job == nil || res.Job.ResourceKind != domain.ResourceAlbum || res.Job.ResourceID != "555" {
		t.Fatalf("retry = %+v, want a run of album record 555", res.Job)
	}
	if _, err := store.GetAlbum(ctx, "555"); err != nil {
		t.Fatalf("album record 555 after the retry: %v", err)
	}
}

// holdProcessor reports every ProcessJob entry and blocks it until release is
// closed, so a test can see whether a second worker also entered the job.
type holdProcessor struct {
	keyedProcessor
	entered chan string
	release chan struct{}
}

func (p *holdProcessor) ProcessJob(ctx context.Context, job domain.Job, _ Reporter) error {
	p.entered <- job.ID
	select {
	case <-p.release:
	case <-ctx.Done():
	}
	return nil
}

// A job cancelled while queued and retried is one queued job again: two idle
// workers must not both run it.
func TestRetryOfQueuedCancelledJobRunsItOnce(t *testing.T) {
	t.Parallel()
	store := dbtest.Open(t)
	processor := &holdProcessor{entered: make(chan string, 4), release: make(chan struct{})}
	manager := NewManager(store, events.NewHub(), processor, 2, slog.Default())
	ctx := context.Background()

	resp := manager.SubmitBatch(ctx, []string{"station|us|1"}, nil)
	if resp.Accepted != 1 {
		t.Fatalf("submit = %+v, want 1 accepted", resp)
	}
	jobID := resp.Results[0].Job.ID
	if err := manager.Cancel(ctx, jobID); err != nil {
		t.Fatal(err)
	}
	if err := manager.Retry(ctx, jobID); err != nil {
		t.Fatal(err)
	}

	manager.Start(ctx)
	select {
	case <-processor.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("no worker started the retried job")
	}
	close(processor.release)
	waitTerminal(t, manager, jobID)
	// Shutdown waits for both workers, so any second entry is in the
	// channel by now.
	shutdown(t, manager)
	if len(processor.entered) != 0 {
		t.Errorf("job %s entered ProcessJob a second time", <-processor.entered)
	}
}

func TestFullBatchStillReportsExistingOneOffAndOneEvent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := newTestManager(t)
	m.capacity = 1
	const station = "station|us|1"
	first := m.SubmitBatch(ctx, []string{station}, nil)
	if first.Accepted != 1 {
		t.Fatalf("initial admission: %+v", first)
	}
	id := first.Results[0].Job.ID
	batch := m.SubmitBatch(ctx, []string{"station|us|2", station}, nil)
	if batch.Results[0].Status != domain.SubmitQueueFull || batch.Results[1].Status != domain.SubmitDuplicateActive || batch.Results[1].ExistingJobID != id {
		t.Fatalf("full batch lost the duplicate: %+v", batch.Results)
	}
	m.capacity = 2
	same := m.SubmitBatch(ctx, []string{station}, nil)
	if same.Accepted != 0 || same.Results[0].ExistingJobID != id {
		t.Fatal("uncontended insert lost duplicate id")
	}
	log, err := m.store.ListEventsAfterLimit(ctx, id, 0, 10)
	if err != nil || len(log) != 1 || log[0].Type != domain.EventJobQueued {
		t.Fatalf("events=%v err=%v", log, err)
	}
	if m.waiting.admitted() != 1 {
		t.Fatalf("waiting=%d", m.waiting.admitted())
	}
}

func TestSubmitBatchWithTrackIndicesAlbumAndPlaylist(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := newTestManager(t)
	now := time.Now().UTC()

	// Album with 5 tracks, selecting positions 1, 3, and out-of-range 99.
	resp := m.SubmitBatchWith(ctx, []string{"album|us|501"}, nil, SubmitOptions{TrackIndices: []int{1, 3, 99}})
	if resp.Accepted != 1 || resp.Results[0].Job == nil {
		t.Fatalf("album submit = %+v, want 1 accepted job", resp)
	}
	albumJob := *resp.Results[0].Job
	if err := m.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "501", Name: "Five Tracks", ReleaseTrackCount: 5},
		Tracks: []domain.Track{
			{SongID: "s1", TrackNumber: 1, SongNumber: 1, Name: "One"},
			{SongID: "s2", TrackNumber: 2, SongNumber: 2, Name: "Two"},
			{SongID: "s3", TrackNumber: 3, SongNumber: 3, Name: "Three"},
			{SongID: "s4", TrackNumber: 4, SongNumber: 4, Name: "Four"},
			{SongID: "s5", TrackNumber: 5, SongNumber: 5, Name: "Five"},
		},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	albumPlan, err := m.PlanRun(ctx, albumJob)
	if err != nil {
		t.Fatal(err)
	}
	if len(albumPlan.Slots) != 2 || albumPlan.Slots[0].Position != 1 || albumPlan.Slots[1].Position != 3 {
		t.Fatalf("albumPlan.Slots = %+v, want positions [1, 3]", albumPlan.Slots)
	}
	for _, slot := range albumPlan.Slots {
		if err := m.SlotDone(ctx, albumJob.ID, slot.FileKey, db.FileOutcome{Codec: "alac", Path: "/tmp/" + slot.SongID + ".m4a", Now: now}); err != nil {
			t.Fatal(err)
		}
	}
	albumJob.Status = domain.JobCompleted
	if err := m.store.UpdateJob(ctx, albumJob); err != nil {
		t.Fatal(err)
	}
	// Unselected album tracks must not be left due for the background picker.
	if needs, err := m.store.RecordNeedsRun(ctx, domain.ResourceAlbum, "501", now); err != nil || needs {
		t.Fatalf("album RecordNeedsRun = (%v, %v), want (false, nil)", needs, err)
	}
	if eligible, err := m.store.ListEligibleRecords(ctx, now); err != nil || len(eligible) != 0 {
		t.Fatalf("ListEligibleRecords after album = (%+v, %v), want empty", eligible, err)
	}

	// Submitting another track subset on the already-resolved album downloads only that subset.
	resp2 := m.SubmitBatchWith(ctx, []string{"album|us|501"}, nil, SubmitOptions{TrackIndices: []int{4}})
	if resp2.Accepted != 1 || resp2.Results[0].Job == nil {
		t.Fatalf("second album submit = %+v, want 1 accepted job", resp2)
	}
	albumPlan2, err := m.PlanRun(ctx, *resp2.Results[0].Job)
	if err != nil {
		t.Fatal(err)
	}
	if len(albumPlan2.Slots) != 1 || albumPlan2.Slots[0].Position != 4 {
		t.Fatalf("albumPlan2.Slots = %+v, want position [4]", albumPlan2.Slots)
	}

	// Playlist with 5 tracks, selecting positions 2, 4, and out-of-range 99.
	plResp := m.SubmitBatchWith(ctx, []string{"playlist|us|pl.502"}, nil, SubmitOptions{TrackIndices: []int{2, 4, 99}})
	if plResp.Accepted != 1 || plResp.Results[0].Job == nil {
		t.Fatalf("playlist submit = %+v, want 1 accepted job", plResp)
	}
	plJob := *plResp.Results[0].Job
	if err := m.ApplyPlaylistRead(ctx, db.PlaylistRead{
		Playlist: domain.Playlist{ID: "pl.502", Name: "Mix"},
		Tracks: []domain.PlaylistTrack{
			{SongID: "p1", Position: 1, Name: "P1"},
			{SongID: "p2", Position: 2, Name: "P2"},
			{SongID: "p3", Position: 3, Name: "P3"},
			{SongID: "p4", Position: 4, Name: "P4"},
			{SongID: "p5", Position: 5, Name: "P5"},
		},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	plPlan, err := m.PlanRun(ctx, plJob)
	if err != nil {
		t.Fatal(err)
	}
	if len(plPlan.Slots) != 2 || plPlan.Slots[0].Position != 2 || plPlan.Slots[1].Position != 4 {
		t.Fatalf("plPlan.Slots = %+v, want positions [2, 4]", plPlan.Slots)
	}
	for _, slot := range plPlan.Slots {
		if err := m.SlotDone(ctx, plJob.ID, slot.FileKey, db.FileOutcome{Codec: "alac", Path: "/tmp/" + slot.SongID + ".m4a", Now: now}); err != nil {
			t.Fatal(err)
		}
	}
	plJob.Status = domain.JobCompleted
	if err := m.store.UpdateJob(ctx, plJob); err != nil {
		t.Fatal(err)
	}
	// Unselected playlist tracks must not be left due for the background picker.
	if needs, err := m.store.RecordNeedsRun(ctx, domain.ResourcePlaylist, "pl.502", now); err != nil || needs {
		t.Fatalf("playlist RecordNeedsRun = (%v, %v), want (false, nil)", needs, err)
	}
}

func TestSubmitBatchWithTrackIndicesIgnoredForNonContainerKinds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := newTestManager(t)

	resp := m.SubmitBatchWith(ctx, []string{
		"song|us|901",
		"artist|us|902",
		"music-video|us|903",
	}, nil, SubmitOptions{TrackIndices: []int{2, 3}})
	if resp.Accepted != 3 {
		t.Fatalf("resp = %+v, want 3 accepted", resp)
	}
	// Music video job must not carry TrackIndices in its plan.
	mvJob := resp.Results[2].Job
	if mvJob == nil {
		t.Fatalf("music-video result = %+v, want queued job", resp.Results[2])
	}
	stored, err := m.store.GetJob(ctx, mvJob.ID)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ParsePlan(stored)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.TrackIndices) != 0 {
		t.Fatalf("music-video plan.TrackIndices = %v, want empty", plan.TrackIndices)
	}
}
