package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/domain"
)

func seedGroupCommitFixture(t *testing.T, n int) (*Store, domain.Job, []domain.JobItem) {
	t.Helper()
	s := openStore(t)
	ctx := t.Context()
	stamp := now()
	job := domain.Job{
		ID:        "job-gc",
		Type:      "album",
		Status:    domain.JobRunning,
		CreatedAt: stamp,
		UpdatedAt: stamp,
	}
	must(t, s.CreateJob(ctx, job))
	items := make([]domain.JobItem, n)
	for i := range items {
		items[i] = domain.JobItem{
			ID:        fmt.Sprintf("item-%03d", i),
			JobID:     job.ID,
			AdamID:    strconv.Itoa(1000 + i),
			Kind:      "song",
			Index:     i,
			Title:     fmt.Sprintf("Track %d", i),
			Status:    domain.ItemDownloading,
			CreatedAt: stamp,
			UpdatedAt: stamp,
		}
	}
	must(t, s.CreateItems(ctx, items))
	return s, job, items
}

func waitForCondition(t *testing.T, timeout time.Duration, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestUpdateItemAndAddEventIdleZeroDelay(t *testing.T) {
	t.Parallel()
	s, job, items := seedGroupCommitFixture(t, 1)
	ctx := t.Context()

	item := items[0]
	item.Progress.Download = 0.75
	item.Progress.DownloadBytes = 123456
	item.StatusMessage = "idle write"
	item.UpdatedAt = now()

	txBefore := s.itemProgressTxCount()
	start := time.Now()
	stored, err := s.UpdateItemAndAddEvent(ctx, item, domain.Event{
		JobID:   job.ID,
		ItemID:  item.ID,
		Type:    domain.EventItemProgress,
		Phase:   string(item.Status),
		Message: "idle-ev",
		Payload: json.RawMessage(`{"ok":true}`),
	})
	elapsed := time.Since(start)
	must(t, err)

	if stored.ID <= 0 {
		t.Fatalf("expected positive event ID, got %d", stored.ID)
	}
	if stored.CreatedAt.IsZero() {
		t.Fatal("expected CreatedAt to be populated")
	}
	if got := s.itemProgressTxCount() - txBefore; got != 1 {
		t.Fatalf("idle tx count = %d, want 1", got)
	}
	if q := s.itemProgressQueuedCount(); q != 0 {
		t.Fatalf("queued count after idle call = %d, want 0", q)
	}
	// Sanity guard against accidental fixed batching window timers.
	if elapsed > 2*time.Second {
		t.Fatalf("idle UpdateItemAndAddEvent took %v, expected immediate commit", elapsed)
	}

	gotItems, err := s.ListItems(ctx, job.ID)
	must(t, err)
	if len(gotItems) != 1 || gotItems[0].Progress.Download != 0.75 || gotItems[0].Progress.DownloadBytes != 123456 || gotItems[0].StatusMessage != "idle write" {
		t.Fatalf("persisted item = %+v, want download=0.75 bytes=123456 msg='idle write'", gotItems)
	}
	events, err := s.ListEventsAfterLimit(ctx, job.ID, 0, 10)
	must(t, err)
	if len(events) != 1 || events[0].ID != stored.ID || events[0].Message != "idle-ev" {
		t.Fatalf("persisted events = %+v, want single event ID %d", events, stored.ID)
	}
}

func TestUpdateItemAndAddEventGroupCommitCoalescing(t *testing.T) {
	t.Parallel()
	const (
		workers   = 32
		perWorker = 20
		totalOps  = workers * perWorker
	)
	s, job, items := seedGroupCommitFixture(t, workers)
	ctx := t.Context()

	type callRecord struct {
		itemID  string
		step    int
		eventID int64
		msg     string
	}
	records := make([][]callRecord, workers)
	for w := range workers {
		records[w] = make([]callRecord, perWorker)
	}

	type callInput struct {
		item  domain.JobItem
		event domain.Event
	}
	inputs := make([][]callInput, workers)
	for w := range workers {
		inputs[w] = make([]callInput, perWorker)
		local := items[w]
		for step := 1; step <= perWorker; step++ {
			local.Progress.Download = float64(step) / float64(perWorker)
			local.Progress.DownloadBytes = int64(step * 4096)
			if step == perWorker {
				local.Status = domain.ItemCompleted
				local.Progress.Saved = true
			}
			local.UpdatedAt = now()
			msg := fmt.Sprintf("w%02d-s%02d", w, step)
			payload, err := json.Marshal(map[string]any{"worker": w, "step": step})
			must(t, err)
			inputs[w][step-1] = callInput{
				item: local,
				event: domain.Event{
					JobID:   job.ID,
					ItemID:  local.ID,
					Type:    domain.EventItemProgress,
					Phase:   string(local.Status),
					Message: msg,
					Payload: payload,
				},
			}
		}
	}

	txBefore := s.itemProgressTxCount()
	startGate := make(chan struct{})
	var ready, wg sync.WaitGroup
	ready.Add(workers)

	for w := range workers {
		wg.Go(func() {
			ready.Done()
			<-startGate
			for step := 1; step <= perWorker; step++ {
				in := inputs[w][step-1]
				ev, err := s.UpdateItemAndAddEvent(ctx, in.item, in.event)
				if err != nil {
					t.Errorf("worker %d step %d: %v", w, step, err)
					return
				}
				if ev.ID <= 0 {
					t.Errorf("worker %d step %d: non-positive event ID %d", w, step, ev.ID)
					return
				}
				records[w][step-1] = callRecord{
					itemID:  in.item.ID,
					step:    step,
					eventID: ev.ID,
					msg:     in.event.Message,
				}
			}
		})
	}
	ready.Wait()
	close(startGate)
	wg.Wait()

	txExecuted := s.itemProgressTxCount() - txBefore
	t.Logf("group commit coalescing: %d concurrent calls (%d workers x %d) committed in %d SQLite transactions (avg %.2f ops/tx)",
		totalOps, workers, perWorker, txExecuted, float64(totalOps)/float64(txExecuted))

	// 32 concurrent workers hammering SQLite must coalesce significantly fewer
	// transactions than total calls.
	if txExecuted >= totalOps/2 {
		t.Fatalf("expected significant coalescing (< %d tx for %d calls), got %d tx", totalOps/2, totalOps, txExecuted)
	}
	if q := s.itemProgressQueuedCount(); q != 0 {
		t.Fatalf("queued count after completion = %d, want 0", q)
	}

	// Verify every run_item has its exact final state.
	gotItems, err := s.ListItems(ctx, job.ID)
	must(t, err)
	if len(gotItems) != workers {
		t.Fatalf("got %d items, want %d", len(gotItems), workers)
	}
	for w, it := range gotItems {
		if it.Status != domain.ItemCompleted || !it.Progress.Saved || it.Progress.Download != 1 || it.Progress.DownloadBytes != int64(perWorker*4096) {
			t.Fatalf("item %d final state = %+v, want completed with download=1 bytes=%d saved=true", w, it, perWorker*4096)
		}
	}

	// Verify every persisted run_event matches the exact returned Event.ID and
	// per-item ordering is strictly increasing.
	events, err := s.ListEventsAfterLimit(ctx, job.ID, 0, totalOps+10)
	must(t, err)
	if len(events) != totalOps {
		t.Fatalf("persisted events = %d, want %d", len(events), totalOps)
	}
	byID := make(map[int64]domain.Event, len(events))
	for i, ev := range events {
		if i > 0 && ev.ID <= events[i-1].ID {
			t.Fatalf("non-monotonic event IDs at %d: %d <= %d", i, ev.ID, events[i-1].ID)
		}
		byID[ev.ID] = ev
	}
	seenIDs := make(map[int64]bool, totalOps)
	for w := range workers {
		var prevID int64
		for step := range perWorker {
			rec := records[w][step]
			if seenIDs[rec.eventID] {
				t.Fatalf("duplicate returned event ID %d", rec.eventID)
			}
			seenIDs[rec.eventID] = true
			if rec.eventID <= prevID {
				t.Fatalf("worker %d step %d event ID %d <= prev %d", w, step+1, rec.eventID, prevID)
			}
			prevID = rec.eventID
			dbEv, ok := byID[rec.eventID]
			if !ok {
				t.Fatalf("returned event ID %d missing from run_events", rec.eventID)
			}
			if dbEv.ItemID != rec.itemID || dbEv.Message != rec.msg {
				t.Fatalf("event ID %d mismatch: db=(%s,%s) caller=(%s,%s)", rec.eventID, dbEv.ItemID, dbEv.Message, rec.itemID, rec.msg)
			}
		}
	}
}

func TestUpdateItemAndAddEventBatchCapAndFIFO(t *testing.T) {
	t.Parallel()
	const queuedWriters = maxGroupCommitBatch + 15 // 47 queued behind 1 active leader
	s, job, items := seedGroupCommitFixture(t, queuedWriters+1)
	ctx := t.Context()

	var maxSeenBatch atomic.Int32
	s.itemProgress.beforeBatchTx = func(batchLen int) {
		for {
			cur := maxSeenBatch.Load()
			if int32(batchLen) <= cur || maxSeenBatch.CompareAndSwap(cur, int32(batchLen)) {
				break
			}
		}
	}
	defer func() { s.itemProgress.beforeBatchTx = nil }()

	// Hold the single writer connection so Leader 0 blocks in BeginTx while
	// 47 followers queue deterministically in FIFO order.
	holdTx, err := s.db.BeginTx(ctx, nil)
	must(t, err)
	defer func() { _ = holdTx.Rollback() }()

	txBefore := s.itemProgressTxCount()
	leader0Done := make(chan error, 1)
	go func() {
		it := items[0]
		it.Progress.Download = 1
		_, err := s.UpdateItemAndAddEvent(ctx, it, domain.Event{
			JobID: job.ID, ItemID: it.ID, Type: domain.EventItemProgress, Message: "leader-0",
		})
		leader0Done <- err
	}()
	// Wait until leader 0 has taken active ownership.
	waitForCondition(t, 5*time.Second, "leader 0 active", func() bool {
		s.itemProgress.mu.Lock()
		defer s.itemProgress.mu.Unlock()
		return s.itemProgress.active
	})

	// Enqueue 47 waiters one-by-one so FIFO order is deterministic.
	returnedIDs := make([]int64, queuedWriters)
	var wg sync.WaitGroup
	for i := range queuedWriters {
		expectedQueued := i + 1
		wg.Go(func() {
			it := items[i+1]
			it.Progress.Download = 1
			ev, err := s.UpdateItemAndAddEvent(ctx, it, domain.Event{
				JobID: job.ID, ItemID: it.ID, Type: domain.EventItemProgress, Message: fmt.Sprintf("waiter-%02d", i),
			})
			if err != nil {
				t.Errorf("waiter %d: %v", i, err)
				return
			}
			returnedIDs[i] = ev.ID
		})
		waitForCondition(t, 5*time.Second, fmt.Sprintf("queued=%d", expectedQueued), func() bool {
			return s.itemProgressQueuedCount() == expectedQueued
		})
	}

	// Release the writer lock so Leader 0 finishes and hands off through the queue.
	must(t, holdTx.Rollback())
	must(t, <-leader0Done)
	wg.Wait()

	// Expect exactly 3 SQLite transactions: leader-0 (1), batch-1 (32), batch-2 (15).
	txExecuted := s.itemProgressTxCount() - txBefore
	if txExecuted != 3 {
		t.Fatalf("tx count = %d, want 3 (1 + 32 + 15)", txExecuted)
	}
	if got := maxSeenBatch.Load(); got != maxGroupCommitBatch {
		t.Fatalf("max batch size = %d, want %d", got, maxGroupCommitBatch)
	}
	for i := 1; i < queuedWriters; i++ {
		if returnedIDs[i] <= returnedIDs[i-1] {
			t.Fatalf("FIFO violated at waiter %d: id %d <= prev %d", i, returnedIDs[i], returnedIDs[i-1])
		}
	}
}

func TestUpdateItemAndAddEventFaultIsolationAndFallback(t *testing.T) {
	t.Parallel()
	const healthyCount = 13
	// items[0] = leader0, items[1..13] = healthy, items[14] = bad, items[15] = cancelled while queued
	s, job, items := seedGroupCommitFixture(t, healthyCount+3)
	ctx := t.Context()

	badItem := items[healthyCount+1]
	cancelItem := items[healthyCount+2]

	// Inject a real SQLite constraint abort when inserting an event for badItem.
	_, err := s.db.ExecContext(ctx, fmt.Sprintf(`
		CREATE TRIGGER fail_bad_item_event
		BEFORE INSERT ON run_events
		WHEN NEW.item_id = '%s'
		BEGIN
			SELECT RAISE(ABORT, 'injected constraint failure');
		END`, badItem.ID))
	must(t, err)

	var seenBatchSize atomic.Int32
	s.itemProgress.beforeBatchTx = func(batchLen int) {
		seenBatchSize.Store(int32(batchLen))
	}
	defer func() { s.itemProgress.beforeBatchTx = nil }()

	holdTx, err := s.db.BeginTx(ctx, nil)
	must(t, err)
	defer func() { _ = holdTx.Rollback() }()

	// Launch leader 0 to hold active=true while blocked on holdTx.
	leader0Done := make(chan error, 1)
	go func() {
		it := items[0]
		it.Progress.Download = 0.5
		_, err := s.UpdateItemAndAddEvent(ctx, it, domain.Event{
			JobID: job.ID, ItemID: it.ID, Type: domain.EventItemProgress, Message: "leader-0",
		})
		leader0Done <- err
	}()
	waitForCondition(t, 5*time.Second, "leader 0 active", func() bool {
		s.itemProgress.mu.Lock()
		defer s.itemProgress.mu.Unlock()
		return s.itemProgress.active
	})

	// Enqueue 13 healthy items + 1 bad item + 1 waiter that will be cancelled while queued.
	type res struct {
		ev  domain.Event
		err error
	}
	healthyRes := make([]res, healthyCount)
	var badRes, cancelRes res

	cancelCtx, cancelWaiter := context.WithCancel(ctx)
	defer cancelWaiter()
	cancelDone := make(chan struct{})

	var wg sync.WaitGroup
	for i := range healthyCount {
		wg.Go(func() {
			it := items[i+1]
			it.Progress.Download = 0.88
			it.StatusMessage = "healthy-updated"
			ev, err := s.UpdateItemAndAddEvent(ctx, it, domain.Event{
				JobID: job.ID, ItemID: it.ID, Type: domain.EventItemProgress, Message: fmt.Sprintf("healthy-%02d", i),
			})
			healthyRes[i] = res{ev: ev, err: err}
		})
	}
	wg.Go(func() {
		it := badItem
		it.Progress.Download = 0.99
		it.StatusMessage = "must-not-persist"
		ev, err := s.UpdateItemAndAddEvent(ctx, it, domain.Event{
			JobID: job.ID, ItemID: it.ID, Type: domain.EventItemProgress, Message: "bad-event",
		})
		badRes = res{ev: ev, err: err}
	})
	go func() {
		defer close(cancelDone)
		it := cancelItem
		it.Progress.Download = 0.77
		it.StatusMessage = "cancelled-must-not-persist"
		ev, err := s.UpdateItemAndAddEvent(cancelCtx, it, domain.Event{
			JobID: job.ID, ItemID: it.ID, Type: domain.EventItemProgress, Message: "cancelled-event",
		})
		cancelRes = res{ev: ev, err: err}
	}()

	// Wait until all 15 waiters are queued.
	waitForCondition(t, 5*time.Second, "all 15 waiters queued", func() bool {
		return s.itemProgressQueuedCount() == healthyCount+2
	})

	// Cancel the queued waiter BEFORE releasing holdTx; it must unlink and return immediately.
	cancelWaiter()
	select {
	case <-cancelDone:
	case <-time.After(2 * time.Second):
		t.Fatal("queued waiter did not return promptly after ctx cancellation")
	}
	if !errors.Is(cancelRes.err, context.Canceled) {
		t.Fatalf("cancelled waiter err = %v, want context.Canceled", cancelRes.err)
	}
	if q := s.itemProgressQueuedCount(); q != healthyCount+1 {
		t.Fatalf("queued count after cancel = %d, want %d", q, healthyCount+1)
	}

	// Release holdTx so Leader 2 drains all remaining 14 waiters (13 healthy + 1 bad) in one batch.
	must(t, holdTx.Rollback())
	must(t, <-leader0Done)
	wg.Wait()

	if got := seenBatchSize.Load(); got != healthyCount+1 {
		t.Fatalf("batch size = %d, want %d (proving healthy + bad shared one batch)", got, healthyCount+1)
	}

	// Bad item must receive the real trigger error.
	if badRes.err == nil || !strings.Contains(badRes.err.Error(), "injected constraint failure") {
		t.Fatalf("bad item err = %v, want injected constraint failure", badRes.err)
	}
	// Every healthy sibling must succeed.
	for i, r := range healthyRes {
		if r.err != nil || r.ev.ID <= 0 {
			t.Fatalf("healthy[%d] = (%+v, %v), want success", i, r.ev, r.err)
		}
	}

	// Verify DB state: healthy items updated; bad & cancelled items untouched; no bad/cancelled events stored.
	dbItems, err := s.ListItems(ctx, job.ID)
	must(t, err)
	itemByID := make(map[string]domain.JobItem, len(dbItems))
	for _, it := range dbItems {
		itemByID[it.ID] = it
	}
	for i := range healthyCount {
		got := itemByID[items[i+1].ID]
		if got.StatusMessage != "healthy-updated" || got.Progress.Download != 0.88 {
			t.Fatalf("healthy item %s state = %+v, want updated", got.ID, got)
		}
	}
	if got := itemByID[badItem.ID]; got.StatusMessage != "" || got.Progress.Download != 0 {
		t.Fatalf("bad item was modified in DB: %+v", got)
	}
	if got := itemByID[cancelItem.ID]; got.StatusMessage != "" || got.Progress.Download != 0 {
		t.Fatalf("cancelled item was modified in DB: %+v", got)
	}

	events, err := s.ListEventsAfterLimit(ctx, job.ID, 0, 100)
	must(t, err)
	// leader0 + 13 healthy = 14 events total.
	if len(events) != healthyCount+1 {
		t.Fatalf("stored events = %d, want %d", len(events), healthyCount+1)
	}
	evByID := make(map[int64]domain.Event, len(events))
	for _, ev := range events {
		if ev.ItemID == badItem.ID || ev.ItemID == cancelItem.ID {
			t.Fatalf("failed/cancelled item event leaked into DB: %+v", ev)
		}
		evByID[ev.ID] = ev
	}
	for i, r := range healthyRes {
		if ev, ok := evByID[r.ev.ID]; !ok || ev.ItemID != items[i+1].ID {
			t.Fatalf("healthy[%d] event ID %d missing or mismatched in DB: %+v", i, r.ev.ID, ev)
		}
	}
}

func TestUpdateItemAndAddEventLeaderAndFallbackCancellation(t *testing.T) {
	t.Parallel()

	t.Run("LeaderCancelMidBatchDoesNotPoisonFollowers", func(t *testing.T) {
		t.Parallel()
		s, job, items := seedGroupCommitFixture(t, 7)
		ctx := t.Context()

		leader2Ctx, cancelLeader2 := context.WithCancel(ctx)
		defer cancelLeader2()

		var hooked atomic.Bool
		s.itemProgress.beforeBatchTx = func(batchLen int) {
			if batchLen == 6 {
				hooked.Store(true)
				// Cancel the batch leader's ctx right before the shared WithoutCancel tx runs.
				cancelLeader2()
			}
		}
		defer func() { s.itemProgress.beforeBatchTx = nil }()

		holdTx, err := s.db.BeginTx(ctx, nil)
		must(t, err)
		defer func() { _ = holdTx.Rollback() }()

		leader0Done := make(chan error, 1)
		go func() {
			_, err := s.UpdateItemAndAddEvent(ctx, items[0], domain.Event{
				JobID: job.ID, ItemID: items[0].ID, Type: domain.EventItemProgress, Message: "leader-0",
			})
			leader0Done <- err
		}()
		waitForCondition(t, 5*time.Second, "leader 0 active", func() bool {
			s.itemProgress.mu.Lock()
			defer s.itemProgress.mu.Unlock()
			return s.itemProgress.active
		})

		// Queue leader2 first so it is promoted as the batch leader, then 5 followers.
		errs := make([]error, 6)
		ids := make([]int64, 6)
		var wg sync.WaitGroup
		wg.Go(func() {
			ev, err := s.UpdateItemAndAddEvent(leader2Ctx, items[1], domain.Event{
				JobID: job.ID, ItemID: items[1].ID, Type: domain.EventItemProgress, Message: "leader-2",
			})
			ids[0], errs[0] = ev.ID, err
		})
		waitForCondition(t, 5*time.Second, "leader 2 queued first", func() bool {
			return s.itemProgressQueuedCount() == 1
		})
		for i := 1; i < 6; i++ {
			wg.Go(func() {
				ev, err := s.UpdateItemAndAddEvent(ctx, items[i+1], domain.Event{
					JobID: job.ID, ItemID: items[i+1].ID, Type: domain.EventItemProgress, Message: fmt.Sprintf("f-%d", i),
				})
				ids[i], errs[i] = ev.ID, err
			})
		}
		waitForCondition(t, 5*time.Second, "6 waiters queued", func() bool {
			return s.itemProgressQueuedCount() == 6
		})

		must(t, holdTx.Rollback())
		must(t, <-leader0Done)
		wg.Wait()

		if !hooked.Load() {
			t.Fatal("expected 6-item batch hook to fire")
		}
		for i := range 6 {
			if errs[i] != nil || ids[i] <= 0 {
				t.Fatalf("member %d = (id=%d, err=%v), want committed success", i, ids[i], errs[i])
			}
		}
		events, err := s.ListEventsAfterLimit(ctx, job.ID, 0, 20)
		must(t, err)
		if len(events) != 7 {
			t.Fatalf("events count = %d, want 7", len(events))
		}
	})

	t.Run("FallbackHonorsClaimedWaiterCancellation", func(t *testing.T) {
		t.Parallel()
		s, job, items := seedGroupCommitFixture(t, 5)
		ctx := t.Context()

		badItem := items[2]
		claimedCancelItem := items[3]
		_, err := s.db.ExecContext(ctx, fmt.Sprintf(`
			CREATE TRIGGER fail_fallback_bad
			BEFORE INSERT ON run_events
			WHEN NEW.item_id = '%s'
			BEGIN
				SELECT RAISE(ABORT, 'fallback trigger fail');
			END`, badItem.ID))
		must(t, err)

		claimedCtx, cancelClaimed := context.WithCancel(ctx)
		defer cancelClaimed()

		s.itemProgress.beforeBatchTx = func(batchLen int) {
			if batchLen == 4 {
				// Cancel sibling AFTER it was already claimed into the failing batch.
				cancelClaimed()
			}
		}
		defer func() { s.itemProgress.beforeBatchTx = nil }()

		holdTx, err := s.db.BeginTx(ctx, nil)
		must(t, err)
		defer func() { _ = holdTx.Rollback() }()

		leader0Done := make(chan error, 1)
		go func() {
			_, err := s.UpdateItemAndAddEvent(ctx, items[0], domain.Event{
				JobID: job.ID, ItemID: items[0].ID, Type: domain.EventItemProgress, Message: "l0",
			})
			leader0Done <- err
		}()
		waitForCondition(t, 5*time.Second, "leader 0 active", func() bool {
			s.itemProgress.mu.Lock()
			defer s.itemProgress.mu.Unlock()
			return s.itemProgress.active
		})

		errs := make([]error, 4)
		var wg sync.WaitGroup
		ctxs := []context.Context{ctx, ctx, claimedCtx, ctx}
		for i := range 4 {
			wg.Go(func() {
				it := items[i+1]
				it.StatusMessage = fmt.Sprintf("u-%d", i+1)
				_, err := s.UpdateItemAndAddEvent(ctxs[i], it, domain.Event{
					JobID: job.ID, ItemID: it.ID, Type: domain.EventItemProgress, Message: fmt.Sprintf("m-%d", i+1),
				})
				errs[i] = err
			})
		}
		waitForCondition(t, 5*time.Second, "4 waiters queued", func() bool {
			return s.itemProgressQueuedCount() == 4
		})

		must(t, holdTx.Rollback())
		must(t, <-leader0Done)
		wg.Wait()

		if errs[0] != nil || errs[3] != nil {
			t.Fatalf("healthy items failed: errs[0]=%v errs[3]=%v", errs[0], errs[3])
		}
		if errs[1] == nil || !strings.Contains(errs[1].Error(), "fallback trigger fail") {
			t.Fatalf("bad item err = %v, want fallback trigger fail", errs[1])
		}
		if !errors.Is(errs[2], context.Canceled) {
			t.Fatalf("claimed cancelled item err = %v, want context.Canceled", errs[2])
		}

		events, err := s.ListEventsAfterLimit(ctx, job.ID, 0, 20)
		must(t, err)
		if len(events) != 3 { // leader0 + items[1] + items[4]
			t.Fatalf("stored events = %d, want 3: %+v", len(events), events)
		}
		for _, ev := range events {
			if ev.ItemID == badItem.ID || ev.ItemID == claimedCancelItem.ID {
				t.Fatalf("unexpected persisted event for failed/cancelled item: %+v", ev)
			}
		}
	})

	t.Run("PromotedWaiterCancelledHandsOffCleanly", func(t *testing.T) {
		t.Parallel()
		s, job, items := seedGroupCommitFixture(t, 3)
		ctx := t.Context()

		// Directly exercise the case where a waiter is promoted to leader and
		// its context is already cancelled before runPromotedItemProgress runs.
		waiter1Ctx, cancelWaiter1 := context.WithCancel(ctx)
		defer cancelWaiter1()

		holdTx, err := s.db.BeginTx(ctx, nil)
		must(t, err)
		defer func() { _ = holdTx.Rollback() }()

		leader0Done := make(chan error, 1)
		go func() {
			_, err := s.UpdateItemAndAddEvent(ctx, items[0], domain.Event{
				JobID: job.ID, ItemID: items[0].ID, Type: domain.EventItemProgress, Message: "l0",
			})
			leader0Done <- err
		}()
		waitForCondition(t, 5*time.Second, "leader 0 active", func() bool {
			s.itemProgress.mu.Lock()
			defer s.itemProgress.mu.Unlock()
			return s.itemProgress.active
		})

		waiter1Res := make(chan error, 1)
		go func() {
			_, err := s.UpdateItemAndAddEvent(waiter1Ctx, items[1], domain.Event{
				JobID: job.ID, ItemID: items[1].ID, Type: domain.EventItemProgress, Message: "w1-cancel",
			})
			waiter1Res <- err
		}()
		waitForCondition(t, 5*time.Second, "waiter 1 queued", func() bool {
			return s.itemProgressQueuedCount() == 1
		})

		waiter2Res := make(chan error, 1)
		go func() {
			_, err := s.UpdateItemAndAddEvent(ctx, items[2], domain.Event{
				JobID: job.ID, ItemID: items[2].ID, Type: domain.EventItemProgress, Message: "w2-ok",
			})
			waiter2Res <- err
		}()
		waitForCondition(t, 5*time.Second, "waiter 2 queued", func() bool {
			return s.itemProgressQueuedCount() == 2
		})

		// Cancel waiter 1 concurrently with releasing holdTx so either handoffLocked
		// skips waiter 1 or waiter 1 cancels after promotion and hands off to waiter 2.
		cancelWaiter1()
		must(t, holdTx.Rollback())
		must(t, <-leader0Done)

		if err := <-waiter1Res; !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter 1 err = %v, want context.Canceled", err)
		}
		must(t, <-waiter2Res)

		s.itemProgress.mu.Lock()
		active, queued := s.itemProgress.active, s.itemProgress.queued
		s.itemProgress.mu.Unlock()
		if active || queued != 0 {
			t.Fatalf("after handoff: active=%v queued=%d, want false/0", active, queued)
		}

		events, err := s.ListEventsAfterLimit(ctx, job.ID, 0, 10)
		must(t, err)
		if len(events) != 2 {
			t.Fatalf("stored events = %d, want 2: %+v", len(events), events)
		}
		for _, ev := range events {
			if ev.ItemID == items[1].ID {
				t.Fatalf("cancelled waiter 1 persisted: %+v", ev)
			}
		}
	})
}

func TestUpdateItemAndAddEventConcurrentCancelStress(t *testing.T) {
	t.Parallel()
	const (
		workers   = 32
		perWorker = 15
	)
	s, job, items := seedGroupCommitFixture(t, workers)
	baseCtx := t.Context()

	type outcome struct {
		msg string
		id  int64
		err error
	}
	var (
		mu       sync.Mutex
		outcomes = make([]outcome, 0, workers*perWorker)
	)

	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			local := items[w]
			for step := range perWorker {
				msg := fmt.Sprintf("stress-w%02d-s%02d", w, step)
				callCtx := baseCtx
				var cancel context.CancelFunc
				switch step % 4 {
				case 0:
					// Pre-cancelled context
					callCtx, cancel = context.WithCancel(baseCtx)
					cancel()
				case 1:
					// Short deadline to race with queueing, promotion, and claiming
					callCtx, cancel = context.WithTimeout(baseCtx, time.Duration(100+w*30)*time.Microsecond)
				default:
					cancel = func() {}
				}

				local.Progress.Download = float64(step+1) / float64(perWorker)
				local.UpdatedAt = now()
				ev, err := s.UpdateItemAndAddEvent(callCtx, local, domain.Event{
					JobID: job.ID, ItemID: local.ID, Type: domain.EventItemProgress, Message: msg,
				})
				cancel()

				mu.Lock()
				outcomes = append(outcomes, outcome{msg: msg, id: ev.ID, err: err})
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	// Ensure write lane is cleanly idle after stress.
	s.itemProgress.mu.Lock()
	active := s.itemProgress.active
	queued := s.itemProgress.queued
	s.itemProgress.mu.Unlock()
	if active || queued != 0 {
		t.Fatalf("after stress: active=%v queued=%d, want false/0", active, queued)
	}

	// Exact DB consistency check: err==nil <=> persisted with exact ID; err!=nil <=> absent from DB.
	events, err := s.ListEventsAfterLimit(baseCtx, job.ID, 0, workers*perWorker+10)
	must(t, err)
	dbByMsg := make(map[string]int64, len(events))
	for _, ev := range events {
		dbByMsg[ev.Message] = ev.ID
	}

	var succeeded int
	for _, out := range outcomes {
		dbID, exists := dbByMsg[out.msg]
		if out.err == nil {
			succeeded++
			if !exists || dbID != out.id {
				t.Fatalf("call %s succeeded with id=%d, but DB has exists=%v id=%d", out.msg, out.id, exists, dbID)
			}
		} else if exists {
			t.Fatalf("call %s returned err=%v, yet event persisted in DB with id=%d", out.msg, out.err, dbID)
		}
	}
	if succeeded == 0 {
		t.Fatal("expected non-zero successful writes under stress")
	}
	if len(events) != succeeded {
		t.Fatalf("DB event count = %d, want %d succeeded calls", len(events), succeeded)
	}
}

func TestUpdateItemAndAddEventCloseSafety(t *testing.T) {
	t.Parallel()
	s, job, items := seedGroupCommitFixture(t, 8)
	ctx := t.Context()

	must(t, s.Close())

	var wg sync.WaitGroup
	for i := range items {
		wg.Go(func() {
			_, err := s.UpdateItemAndAddEvent(ctx, items[i], domain.Event{
				JobID: job.ID, ItemID: items[i].ID, Type: domain.EventItemProgress, Message: "after-close",
			})
			if err == nil {
				t.Errorf("item %d: expected error after Close, got nil", i)
			}
		})
	}
	wg.Wait()

	s.itemProgress.mu.Lock()
	active := s.itemProgress.active
	queued := s.itemProgress.queued
	s.itemProgress.mu.Unlock()
	if active || queued != 0 {
		t.Fatalf("after Close storm: active=%v queued=%d, want false/0", active, queued)
	}
}

func waitForQueued(t *testing.T, s *Store, wantQueued int, wantActive bool) {
	t.Helper()
	waitForCondition(t, 2*time.Second, fmt.Sprintf("queued=%d active=%v", wantQueued, wantActive), func() bool {
		s.itemProgress.mu.Lock()
		defer s.itemProgress.mu.Unlock()
		return s.itemProgress.queued == wantQueued && s.itemProgress.active == wantActive
	})
}

func TestUpdateItemAndAddEventReplayPanicPreservesCommittedFollower(t *testing.T) {
	t.Parallel()
	s, job, items := seedGroupCommitFixture(t, 4)
	ctx := t.Context()

	// Trigger causes the multi-item batch to fail on "poison", forcing per-item replay.
	_, err := s.db.ExecContext(ctx, `
		CREATE TRIGGER fail_poison_event BEFORE INSERT ON run_events
		WHEN NEW.message = 'poison'
		BEGIN
			SELECT RAISE(ABORT, 'poison event');
		END;
	`)
	must(t, err)

	// Inject a panic on replay index 2 AFTER index 0 and follower index 1 have already committed!
	s.itemProgress.beforeSingleReplay = func(idx int) {
		if idx == 2 {
			panic("injected replay panic")
		}
	}

	holdTx, err := s.db.BeginTx(ctx, nil)
	must(t, err)

	l0Done := make(chan error, 1)
	go func() {
		_, err := s.UpdateItemAndAddEvent(ctx, items[0], domain.Event{
			JobID: job.ID, ItemID: items[0].ID, Type: domain.EventItemProgress, Message: "l0",
		})
		l0Done <- err
	}()
	waitForQueued(t, s, 0, true)

	// Promoted leader (batch[0]): panics during replay idx 2 in its own goroutine.
	leaderPanicked := make(chan any, 1)
	go func() {
		defer func() {
			leaderPanicked <- recover()
		}()
		_, _ = s.UpdateItemAndAddEvent(ctx, items[1], domain.Event{
			JobID: job.ID, ItemID: items[1].ID, Type: domain.EventItemProgress, Message: "ok-leader",
		})
	}()
	waitForQueued(t, s, 1, true)

	// Follower 1 (batch[1]): valid write that commits during replay idx 1 BEFORE panic at idx 2.
	type res struct {
		ev  domain.Event
		err error
	}
	f1Res := make(chan res, 1)
	go func() {
		ev, err := s.UpdateItemAndAddEvent(ctx, items[2], domain.Event{
			JobID: job.ID, ItemID: items[2].ID, Type: domain.EventItemProgress, Message: "ok-follower-1",
		})
		f1Res <- res{ev: ev, err: err}
	}()
	waitForQueued(t, s, 2, true)

	// Follower 2 (batch[2]): triggers batch rollback ("poison") AND panics at replay idx 2.
	f2Res := make(chan res, 1)
	go func() {
		ev, err := s.UpdateItemAndAddEvent(ctx, items[3], domain.Event{
			JobID: job.ID, ItemID: items[3].ID, Type: domain.EventItemProgress, Message: "poison",
		})
		f2Res <- res{ev: ev, err: err}
	}()
	waitForQueued(t, s, 3, true)

	must(t, holdTx.Rollback())
	must(t, <-l0Done)

	if p := <-leaderPanicked; p == nil {
		t.Fatal("expected promoted leader goroutine to panic at replay idx 2")
	}
	r1 := <-f1Res
	if r1.err != nil || r1.ev.ID <= 0 {
		t.Fatalf("already-committed follower 1 got (%+v, %v), want valid ID and nil err", r1.ev, r1.err)
	}
	r2 := <-f2Res
	if r2.err == nil {
		t.Fatalf("aborted follower 2 got nil error, want abort error")
	}

	// Verify write lane recovered cleanly and remains usable after panic.
	s.itemProgress.beforeSingleReplay = nil
	_, err = s.UpdateItemAndAddEvent(ctx, items[0], domain.Event{
		JobID: job.ID, ItemID: items[0].ID, Type: domain.EventItemProgress, Message: "post-panic-ok",
	})
	must(t, err)
}

func TestUpdateItemAndAddEventDeadlineIsolationWhenWriterBlocked(t *testing.T) {
	t.Parallel()
	s, job, items := seedGroupCommitFixture(t, 4)
	ctx := t.Context()

	// Hold the single s.db writer connection in an explicit transaction so
	// subsequent transactions block waiting for the connection pool.
	holdTx, err := s.db.BeginTx(ctx, nil)
	must(t, err)
	released := false
	defer func() {
		if !released {
			_ = holdTx.Rollback()
		}
	}()

	// Leader 0 enters uncontended fast path and blocks on s.db.
	leaderErrCh := make(chan error, 1)
	go func() {
		_, err := s.UpdateItemAndAddEvent(ctx, items[0], domain.Event{
			JobID: job.ID, ItemID: items[0].ID, Type: domain.EventItemProgress, Message: "leader-0",
		})
		leaderErrCh <- err
	}()
	waitForQueued(t, s, 0, true)

	// Enqueue an un-deadlined follower (item 1) and a tight-deadline follower (item 2).
	f1ErrCh := make(chan error, 1)
	go func() {
		_, err := s.UpdateItemAndAddEvent(ctx, items[1], domain.Event{
			JobID: job.ID, ItemID: items[1].ID, Type: domain.EventItemProgress, Message: "follower-1",
		})
		f1ErrCh <- err
	}()
	waitForQueued(t, s, 1, true)

	shortCtx, cancelShort := context.WithTimeout(ctx, 40*time.Millisecond)
	defer cancelShort()
	f2ErrCh := make(chan error, 1)
	go func() {
		_, err := s.UpdateItemAndAddEvent(shortCtx, items[2], domain.Event{
			JobID: job.ID, ItemID: items[2].ID, Type: domain.EventItemProgress, Message: "deadline-2",
		})
		f2ErrCh <- err
	}()

	// Item 2 must time out promptly at its 40ms deadline while holdTx is still held.
	select {
	case err := <-f2ErrCh:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("deadline follower err = %v, want DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("deadline follower hung past its context deadline")
	}

	// Now also test a deadline-bearing promoted leader timing out on BeginTx when s.db is held.
	// Release holdTx so leader-0 and follower-1 drain, then re-acquire holdTx.
	must(t, holdTx.Rollback())
	released = true
	must(t, <-leaderErrCh)
	must(t, <-f1ErrCh)

	holdTx2, err := s.db.BeginTx(ctx, nil)
	must(t, err)
	released2 := false
	defer func() {
		if !released2 {
			_ = holdTx2.Rollback()
		}
	}()

	// Leader occupies write lane with short timeout so follower behind it gets promoted while holdTx2 is still held.
	l2Ctx, cancelL2 := context.WithTimeout(ctx, 25*time.Millisecond)
	defer cancelL2()
	l2Done := make(chan error, 1)
	go func() {
		_, err := s.UpdateItemAndAddEvent(l2Ctx, items[0], domain.Event{
			JobID: job.ID, ItemID: items[0].ID, Type: domain.EventItemProgress, Message: "l2",
		})
		l2Done <- err
	}()
	waitForQueued(t, s, 0, true)

	// Queue an un-deadlined waiter followed by a 50ms deadline waiter; cancel the
	// un-deadlined waiter right after l2 finishes or let the 50ms waiter be next.
	pCtx, cancelP := context.WithTimeout(ctx, 45*time.Millisecond)
	defer cancelP()
	pDone := make(chan error, 1)
	go func() {
		_, err := s.UpdateItemAndAddEvent(pCtx, items[3], domain.Event{
			JobID: job.ID, ItemID: items[3].ID, Type: domain.EventItemProgress, Message: "promoted-deadline",
		})
		pDone <- err
	}()

	if err := <-l2Done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("l2 err = %v, want DeadlineExceeded", err)
	}
	select {
	case err := <-pDone:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("promoted deadline err = %v, want DeadlineExceeded", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("promoted deadline waiter hung past its context deadline")
	}

	must(t, holdTx2.Rollback())
	released2 = true
}

func TestUpdateItemAndAddEventAllBatchCallersCancelUnblocksWriter(t *testing.T) {
	t.Parallel()
	s, job, items := seedGroupCommitFixture(t, 4)
	ctx := t.Context()

	holdTx, err := s.db.BeginTx(ctx, nil)
	must(t, err)
	released := false
	defer func() {
		if !released {
			_ = holdTx.Rollback()
		}
	}()

	lCtx, cancelL := context.WithCancel(ctx)
	lDone := make(chan error, 1)
	go func() {
		_, err := s.UpdateItemAndAddEvent(lCtx, items[0], domain.Event{
			JobID: job.ID, ItemID: items[0].ID, Type: domain.EventItemProgress, Message: "l0",
		})
		lDone <- err
	}()
	waitForQueued(t, s, 0, true)

	c1, cancel1 := context.WithCancel(ctx)
	c2, cancel2 := context.WithCancel(ctx)
	d1, d2 := make(chan error, 1), make(chan error, 1)
	batchStarted := make(chan int, 1)
	s.itemProgress.beforeBatchTx = func(n int) {
		batchStarted <- n
	}
	go func() {
		_, err := s.UpdateItemAndAddEvent(c1, items[1], domain.Event{
			JobID: job.ID, ItemID: items[1].ID, Type: domain.EventItemProgress, Message: "b1",
		})
		d1 <- err
	}()
	waitForQueued(t, s, 1, true)
	go func() {
		_, err := s.UpdateItemAndAddEvent(c2, items[2], domain.Event{
			JobID: job.ID, ItemID: items[2].ID, Type: domain.EventItemProgress, Message: "b2",
		})
		d2 <- err
	}()
	waitForQueued(t, s, 2, true)

	// Cancel leader l0 so b1 is promoted and claims [b1, b2] while holdTx still blocks s.db!
	cancelL()
	<-lDone
	if got := <-batchStarted; got != 2 {
		t.Fatalf("batch len = %d, want 2", got)
	}

	// Cancel both b1 and b2 while their shared batch transaction is blocked on BeginTx.
	cancel1()
	cancel2()
	for i, ch := range []chan error{d1, d2} {
		select {
		case err := <-ch:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("caller %d err = %v, want Canceled", i+1, err)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("caller %d hung after all batch contexts canceled", i+1)
		}
	}

	must(t, holdTx.Rollback())
	released = true
}
