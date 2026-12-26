package jobs

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
)

// pickInterval is how often the picker looks for work without being woken:
// slot backoffs end on their own, with nothing to wake it.
const pickInterval = 60 * time.Second

// recordBackoffBase is the first wait after a record run failed with no slot
// to count the failure on (an unresolved record whose resolve failed); each
// further failure waits four times longer, as slots do.
const recordBackoffBase = 30 * time.Minute

// recordBackoff holds a record the picker passes over until a failed run's
// backoff ends. given up records wait for an add, a reset or a resume.
type recordBackoff struct {
	failures int
	until    time.Time
	givenUp  bool
}

// A front request reserves its place in the run order, not a queue slot.
// Keep the original trigger even if library sync updates the record.
type frontRequest struct {
	key     recordKey
	trigger domain.RunTrigger
	order   int64
}

func (m *Manager) forgetFrontLocked(key recordKey) {
	m.deferredFront = slices.DeleteFunc(m.deferredFront, func(r frontRequest) bool { return r.key == key })
}

// frontOrderLocked includes requests that do not have a runs row yet.
// A later front action must precede them even if the old head has left.
func (m *Manager) frontOrderLocked(ctx context.Context) (int64, error) {
	order, err := m.store.FrontQueueOrder(ctx)
	if n := len(m.deferredFront); n > 0 {
		order = min(order, m.deferredFront[n-1].order-db.QueueOrderGap)
	}
	return order, err
}

// promoteLocked moves an existing job, which the store can only position
// relative to other persisted jobs. On a tie, queuedRunOrder takes the
// existing row before later inserts, then the requests in admission order.
func (m *Manager) promoteLocked(ctx context.Context, id string) (domain.Job, []domain.Event, error) {
	job, events, err := m.store.PromoteQueuedJob(ctx, id, domain.PriorityNow)
	if err == nil {
		for i := range m.deferredFront {
			r := &m.deferredFront[i]
			r.order = max(r.order, *job.QueueOrder)
		}
	}
	return job, events, err
}

// fillFrontLocked gives available slots to the most recent requests before
// an ordinary admission or claim. Use the same eligibility and backoff
// checks as any picker pass. Caller holds coordMu.
func (m *Manager) fillFrontLocked(ctx context.Context) {
	for i := len(m.deferredFront) - 1; i >= 0 && ctx.Err() == nil; i-- {
		r := m.deferredFront[i]
		ref := db.RecordRef{Kind: r.key.kind, ID: r.key.id}
		err := m.pickOneLocked(ctx, ref, time.Now().UTC(), &r)
		if errors.Is(err, ErrQueueFull) {
			return
		}
		if err != nil {
			m.logger.Error("queue deferred record", "resource_kind", ref.Kind, "resource_id", ref.ID, "error", err)
			continue
		}
		m.deferredFront = slices.Delete(m.deferredFront, i, i+1)
	}
}

// picker queues one run per record that has work (db.ListEligibleRecords:
// not paused, catalog ok, no active run, unresolved or with a due slot), by
// priority class then age, while the wait list has room. It runs on its own
// goroutine from Start until ctx ends, woken by adds, resolves, resets,
// resumes, run ends and pickInterval.
func (m *Manager) picker(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		wake := m.pickWake.wait()
		if ctx.Err() != nil {
			return
		}
		m.pickOnce(ctx)
		select {
		case <-ctx.Done():
			return
		case <-wake:
		case <-ticker.C:
		}
	}
}

// pickOnce queues the runs one picker pass finds.
func (m *Manager) pickOnce(ctx context.Context) {
	m.stateMu.Lock()
	full := m.waiting.admitted() >= m.capacity
	m.stateMu.Unlock()
	if full {
		return
	}
	now := time.Now().UTC()
	refs, err := m.store.ListEligibleRecords(ctx, now)
	if err != nil {
		if ctx.Err() == nil {
			m.logger.Error("list records with work", "error", err)
		}
		return
	}
	if len(refs) == 0 {
		return
	}
	m.pickRecords(ctx, refs, now)
}

// pickRecords queues a run for each record of a list ListEligibleRecords
// read before coordMu, rechecking each under a per-record lock so long picker
// passes never stall concurrent API operations (Cancel, Move, Delete).
func (m *Manager) pickRecords(ctx context.Context, refs []db.RecordRef, now time.Time) {
	for _, ref := range refs {
		if ctx.Err() != nil {
			return
		}
		if queueFull := m.pickOne(ctx, ref, now); queueFull {
			return
		}
	}
}

func (m *Manager) recordHeldLocked(key recordKey, now time.Time) bool {
	b, held := m.backoff[key]
	return held && (b.givenUp || now.Before(b.until))
}

func (m *Manager) pickOne(ctx context.Context, ref db.RecordRef, now time.Time) (queueFull bool) {
	m.coordMu.Lock()
	defer m.coordMu.Unlock()
	m.fillFrontLocked(ctx)
	err := m.pickOneLocked(ctx, ref, now, nil)
	if errors.Is(err, ErrQueueFull) {
		return true
	}
	if err != nil {
		m.logger.Error("queue a run for a record", "resource_kind", ref.Kind, "resource_id", ref.ID, "error", err)
	}
	return false
}

func (m *Manager) pickOneLocked(ctx context.Context, ref db.RecordRef, now time.Time, front *frontRequest) error {
	key := recordKey{ref.Kind, ref.ID}
	m.stateMu.Lock()
	full := m.waiting.admitted() >= m.capacity
	held := m.recordHeldLocked(key, now)
	m.stateMu.Unlock()
	if full {
		return ErrQueueFull
	}
	if held {
		return nil
	}
	if m.beforePickRecheck != nil {
		m.beforePickRecheck()
	}
	// The list was read before coordMu: a Pause since then has stopped the
	// record's run, so without this check the record would get a new one.
	if st, err := m.recordStatus(ctx, ref.Kind, ref.ID); err != nil || st.paused || st.catalog != domain.CatalogOK {
		if errors.Is(err, db.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	// A run that ended since may have done the work the list saw, so
	// without this check the record would get an empty run.
	if needs, err := m.store.RecordNeedsRun(ctx, ref.Kind, ref.ID, now); err != nil || !needs {
		return err
	}
	// run() notes record backoff before persisting the terminal job row,
	// without holding coordMu. Re-check under stateMu after RecordNeedsRun so
	// a run that finalized between our fast-path read and the DB check cannot
	// have its hold bypassed.
	m.stateMu.Lock()
	held = m.recordHeldLocked(key, now)
	m.stateMu.Unlock()
	if held {
		return nil
	}
	var trigger domain.RunTrigger
	var order *int64
	if front != nil {
		trigger, order = front.trigger, &front.order
	} else {
		trigger = m.pickTrigger(ctx, ref)
	}
	job, created, err := m.queueRecordRunAtLocked(ctx, ref.Kind, ref.ID, trigger, nil, order)
	if created {
		m.logger.Info("job queued", "job_id", job.ID, "resource_kind", ref.Kind, "resource_id", ref.ID, "trigger", job.Trigger)
	}
	return err
}

// pickTrigger is the trigger of a run the picker queues: retry when a slot
// of the record failed before, else what the record's class says it was
// added by.
func (m *Manager) pickTrigger(ctx context.Context, ref db.RecordRef) domain.RunTrigger {
	if hasFailed, err := m.store.HasFailedFile(ctx, ref.Kind, ref.ID); err == nil && hasFailed {
		return domain.TriggerRetry
	}
	if ref.Priority >= domain.PriorityAuto {
		return domain.TriggerLibrarySync
	}
	return domain.TriggerManual
}

// noteRecordRunEnd updates the record's backoff after a run that was not
// stopped. A run that failed without a failed slot (its resolve failed, so
// no slot carries the backoff), or that left its record unresolved, holds the
// record for 30 min, then 2 h, and gives up after
// download.give_up_after_runs such runs; any other ending clears the hold.
// Without it an unresolved record, always eligible, would get a new run as
// soon as the last one ended.
func (m *Manager) noteRecordRunEnd(job domain.Job, settledFailures int, unresolved bool) {
	key := recordKey{job.ResourceKind, job.ResourceID}
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	runLevel := job.Status == domain.JobFailed && settledFailures == 0 && job.FailedItems == 0
	if !runLevel && !unresolved {
		delete(m.backoff, key)
		return
	}
	b := m.backoff[key]
	b.failures++
	b.until = time.Now().Add(recordBackoffBase * time.Duration(math.Pow(4, float64(b.failures-1))))
	if limit := m.config().Download.GiveUpAfterRuns; limit > 0 && b.failures >= limit {
		b.givenUp = true
		m.logger.Warn("record runs keep failing; it waits for an add, reset or resume",
			"resource_kind", job.ResourceKind, "resource_id", job.ResourceID, "runs", b.failures, "error", job.Error)
	}
	m.backoff[key] = b
}
