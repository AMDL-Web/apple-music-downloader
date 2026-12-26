package jobs

import (
	"slices"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
)

func cancelledInput(t *testing.T, m *Manager, input string) string {
	t.Helper()
	id := submitOne(t, m, input)
	if err := m.Cancel(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	return id
}

func deferRetry(t *testing.T, m *Manager, id string) {
	t.Helper()
	if r, err := m.RetryRun(t.Context(), id); err != nil || r.Job != nil || r.AlreadyDownloaded {
		t.Fatalf("retry at capacity = %+v, %v", r, err)
	}
}

// A station ending only wakes dispatch. The next worker must see the retry
// even if the picker has not run since cancellation made a slot available.
func TestDeferredRetryStartsBeforeQueuedAlbum(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p := &recordProcessor{started: make(chan domain.Job, 2), hold: make(chan struct{}, 1)}
	m, _ := newRecordManager(t, p, config.Default())
	m.capacity = 2
	retry := cancelledInput(t, m, "album|us|retry")
	station := submitOne(t, m, "station|us|playing")
	startManager(t, m)
	next := func() domain.Job {
		t.Helper()
		select {
		case job := <-p.started:
			return job
		case <-time.After(5 * time.Second):
			t.Fatal("worker stalled")
			return domain.Job{}
		}
	}
	if got := next(); got.ID != station {
		t.Fatalf("started %s before station", got.ID)
	}
	submitOne(t, m, "album|us|ordinary")
	tail := submitOne(t, m, "album|us|tail")
	deferRetry(t, m, retry)
	if err := m.Cancel(ctx, tail); err != nil {
		t.Fatal(err)
	}
	if got := m.QueueStats().QueueDepth; got != m.capacity {
		t.Fatalf("queue depth after cancelling tail = %d, want %d", got, m.capacity)
	}
	p.hold <- struct{}{}
	if got := next(); got.ResourceID != "retry" || got.Trigger != domain.TriggerReset || got.Priority != domain.PriorityNow {
		t.Fatalf("started %s (%s, priority %d), want retry at the front", got.ResourceID, got.Trigger, got.Priority)
	}
}

func TestDeferredRetryPrecedesNewSubmissionsAfterSync(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"album|us|new", "station|us|new"} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			m := newTestManager(t)
			m.capacity = 1
			retry := cancelledInput(t, m, "album|us|retry")
			tail := submitOne(t, m, "album|us|tail")
			deferRetry(t, m, retry)
			if _, err := m.AddAlbums(ctx, domain.SourceLibrarySync, "us", []string{"retry"}); err != nil {
				t.Fatal(err)
			}
			if err := m.Cancel(ctx, tail); err != nil {
				t.Fatal(err)
			}
			if got := m.SubmitBatch(ctx, []string{input}, nil).Results[0]; got.Job != nil {
				t.Fatalf("new submission took the retry's slot: %+v", got)
			}
			jobs, err := m.store.ListActiveJobs(ctx, false)
			if err != nil || len(jobs) != 1 || jobs[0].ResourceID != "retry" || jobs[0].Priority != domain.PriorityNow || jobs[0].Trigger != domain.TriggerReset {
				t.Fatalf("queued after sync = %+v, %v", jobs, err)
			}
		})
	}
}

// The cancellation frees one slot, then claiming the promoted station frees
// another. Neither the picker/dispatcher race nor separate admissions should
// reverse the retry order.
func TestDeferredRetriesKeepOrderAcrossClaims(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p := newGateProcessor()
	m, store := newRecordManager(t, p, config.Default())
	m.capacity = 3
	a := cancelledInput(t, m, "album|us|a")
	b := cancelledInput(t, m, "album|us|b")
	ordinary := submitOne(t, m, "station|us|ordinary")
	first := submitOne(t, m, "station|us|first")
	tail := submitOne(t, m, "station|us|tail")
	deferRetry(t, m, a)
	deferRetry(t, m, b)
	if _, err := m.DownloadNow(ctx, first); err != nil {
		t.Fatal(err)
	}
	if err := m.Cancel(ctx, tail); err != nil {
		t.Fatal(err)
	}
	startManager(t, m)
	if got := waitEntered(t, p); got != "station|us|first" {
		t.Fatalf("first started = %s", got)
	}
	jobs, err := store.ListActiveJobs(ctx, false)
	if err != nil || len(jobs) != 3 || jobs[0].ResourceID != "b" || jobs[1].ResourceID != "a" || jobs[2].ID != ordinary {
		t.Fatalf("queue after claim = %+v, %v", jobs, err)
	}
}

func TestDeferredRetryRespectsLaterFrontActions(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"now", "move", "station"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			m := newTestManager(t)
			m.capacity = 3
			retry := cancelledInput(t, m, "album|us|retry")
			station := cancelledInput(t, m, "station|us|radio")
			head := submitOne(t, m, "album|us|ordinary")
			newer := submitOne(t, m, "album|us|newer")
			tail := submitOne(t, m, "album|us|tail")
			deferRetry(t, m, retry)
			switch action {
			case "now":
				if _, err := m.DownloadNow(ctx, newer); err != nil {
					t.Fatal(err)
				}
			case "move":
				if _, err := m.Move(ctx, newer, db.Placement{Edge: db.EdgeFirst}); err != nil {
					t.Fatal(err)
				}
			case "station":
				if err := m.Cancel(ctx, newer); err != nil {
					t.Fatal(err)
				}
				r, err := m.RetryRun(ctx, station)
				if err != nil || r.Job == nil {
					t.Fatalf("station retry = %+v, %v", r, err)
				}
				newer = r.Job.ID
			}
			if err := m.Cancel(ctx, tail); err != nil {
				t.Fatal(err)
			}
			m.pickOnce(ctx)
			id, found, err := m.store.ActiveRunID(ctx, domain.ResourceAlbum, "retry")
			if err != nil || !found {
				t.Fatalf("retry missing: %v", err)
			}
			if got, err := m.store.QueuedJobIDs(ctx); err != nil || !slices.Equal(got, []string{newer, id, head}) {
				t.Fatalf("order = %v, %v, want [%s %s %s]", got, err, newer, id, head)
			}
		})
	}
}

func TestClearQueueStopsDeferredRetryWithHistory(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := newTestManager(t)
	m.capacity = 1
	retry := cancelledInput(t, m, "album|us|retry")
	submitOne(t, m, "station|us|ordinary")
	deferRetry(t, m, retry)
	if _, err := m.ClearQueue(ctx, ClearQueueRequest{}); err != nil {
		t.Fatal(err)
	}
	m.pickOnce(ctx)
	if ids, err := m.store.QueuedJobIDs(ctx); err != nil || len(ids) != 0 {
		t.Fatalf("queued after clear = %v, %v", ids, err)
	}
}
