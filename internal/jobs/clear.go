package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
)

// ClearScope selects which non-active download history ClearDownloads removes.
type ClearScope string

const (
	// ClearCompleted removes completed records and completed record-less runs
	// (matching the Done tab).
	ClearCompleted ClearScope = "completed"
	// ClearFailed removes failed, given-up, missing or unavailable records,
	// failed record-less runs, and failed pending adds (matching the Failed tab).
	ClearFailed ClearScope = "failed"
	// ClearAll removes every non-active record, every terminal record-less run,
	// and every failed pending add.
	ClearAll ClearScope = "all"
)

// ValidClearScope reports whether s is a supported ClearDownloads scope.
func ValidClearScope(s ClearScope) bool {
	return s == ClearCompleted || s == ClearFailed || s == ClearAll
}

// ClearQueueRequest controls Manager.ClearQueue.
type ClearQueueRequest struct {
	// IncludeRunning also stops actively downloading runs; false (default)
	// leaves running downloads untouched and reports them in SkippedRunning.
	IncludeRunning bool
	// IncludePending removes pending (unresolved) pending_adds so the resolver
	// does not immediately queue new records; nil defaults to true.
	IncludePending *bool
}

// ClearQueueResult summarizes what Manager.ClearQueue stopped, paused or removed.
type ClearQueueResult struct {
	CancelledRuns  int `json:"cancelled_runs"`
	PausedRecords  int `json:"paused_records"`
	RemovedRecords int `json:"removed_records"`
	RemovedPending int `json:"removed_pending"`
	SkippedRunning int `json:"skipped_running"`
}

// ClearDownloadsResult summarizes what Manager.ClearDownloads removed and skipped.
type ClearDownloadsResult struct {
	RemovedRecords int `json:"removed_records"`
	RemovedRuns    int `json:"removed_runs"`
	RemovedPending int `json:"removed_pending"`
	SkippedActive  int `json:"skipped_active"`
}

// ClearQueue empties the active download queue: it drops waiting pending adds
// (unless IncludePending is false), stops queued runs (and running runs when
// IncludeRunning is true), removes unstarted records that have no downloaded
// tracks yet, and pauses partially downloaded records so finished tracks stay
// tracked. Files on disk are never touched.
func (m *Manager) ClearQueue(ctx context.Context, req ClearQueueRequest) (ClearQueueResult, error) {
	var out ClearQueueResult
	includePending := req.IncludePending == nil || *req.IncludePending
	if includePending {
		m.coordMu.Lock()
		pendingRows, _ := m.store.ListPending(ctx, domain.PendingAddPending)
		n, err := m.store.ClearPending(ctx, domain.PendingAddPending)
		if err == nil && len(pendingRows) > 0 {
			ids := make([]int64, len(pendingRows))
			for i, r := range pendingRows {
				ids[i] = r.ID
			}
			m.pendingTrack.markRemoved(ids...)
		}
		m.coordMu.Unlock()
		if err != nil {
			return out, err
		}
		out.RemovedPending = n
	}

	// A deferred retry can have historical runs and no active one, so it
	// appears in neither ListOverflowQueuedRecords nor ListActiveJobs. Pause
	// these requests before the snapshot so none can be admitted behind it.
	m.coordMu.Lock()
	deferred := m.deferredFront
	for _, r := range deferred {
		if err := m.store.SetPaused(ctx, r.key.kind, r.key.id, true, time.Now().UTC()); err != nil && !errors.Is(err, db.ErrRecordNotFound) {
			m.coordMu.Unlock()
			return out, err
		}
	}
	m.deferredFront = nil
	m.coordMu.Unlock()

	active, err := m.store.ListActiveJobs(ctx, true)
	if err != nil {
		return out, err
	}
	var queued, running []domain.Job
	for _, j := range active {
		if j.Status == domain.JobRunning {
			running = append(running, j)
		} else {
			queued = append(queued, j)
		}
	}
	if !req.IncludeRunning {
		out.SkippedRunning = len(running)
	}

	targets := make([]domain.Job, 0, len(queued)+len(running))
	targets = append(targets, queued...)
	if req.IncludeRunning {
		targets = append(targets, running...)
	}

	now := time.Now().UTC()
	seenRecords := map[recordKey]bool{}
	var touchedRecords []recordKey
	addRecord := func(kind domain.ResourceKind, id string) {
		key := recordKey{kind: kind, id: id}
		if !seenRecords[key] {
			seenRecords[key] = true
			touchedRecords = append(touchedRecords, key)
		}
	}

	for _, r := range deferred {
		addRecord(r.key.kind, r.key.id)
	}
	release := m.pendingTrack.holdForClear(targets)
	defer release()

	// Pause every targeted record before stopping runs so the picker cannot
	// re-queue any of them in the window while runs wind down.
	for _, j := range targets {
		if j.ResourceID == "" {
			continue
		}
		if err := m.store.SetPaused(ctx, j.ResourceKind, j.ResourceID, true, now); err != nil && !errors.Is(err, db.ErrRecordNotFound) {
			return out, err
		}
		addRecord(j.ResourceKind, j.ResourceID)
	}

	// Also capture unresolved overflow records waiting for a queue slot so the
	// picker does not immediately refill the queue after clearing.
	overflow, err := m.store.ListOverflowQueuedRecords(ctx)
	if err != nil {
		return out, err
	}
	for _, ref := range overflow {
		if err := m.store.SetPaused(ctx, ref.Kind, ref.ID, true, now); err != nil && !errors.Is(err, db.ErrRecordNotFound) {
			return out, err
		}
		addRecord(ref.Kind, ref.ID)
	}
	// Also capture any already-resolved records (such as partially downloaded
	// albums widened while the queue was full) with no active run that still
	// hold pending tracker watches so ClearQueue leaves no orphaned watches.
	// Reconcile watches first so already-completed or unschedulable records are
	// never paused on an empty queue.
	for _, key := range m.pendingTrack.waitingKeys() {
		if seenRecords[key] {
			continue
		}
		if _, active, aerr := m.store.ActiveRunID(ctx, key.kind, key.id); aerr != nil {
			return out, aerr
		} else if active {
			continue
		}
		if err := m.recheckPending(ctx, key, "", now); err != nil {
			return out, err
		}
		if len(m.pendingTrack.snapshotWaiters(key)) == 0 {
			continue
		}
		if err := m.store.SetPaused(ctx, key.kind, key.id, true, now); err != nil && !errors.Is(err, db.ErrRecordNotFound) {
			return out, err
		}
		addRecord(key.kind, key.id)
	}

	// Stop queued jobs first so idle workers cannot claim them while running
	// jobs are cancelling.
	var stoppedIDs []string
	for _, j := range targets {
		cause := context.Canceled
		if j.ResourceID != "" {
			cause = ErrPaused
		}
		err := m.stopRun(ctx, j.ID, cause)
		switch {
		case err == nil:
			out.CancelledRuns++
			stoppedIDs = append(stoppedIDs, j.ID)
		case errors.Is(err, ErrJobNotCancellable), errors.Is(err, db.ErrJobNotFound):
		default:
			return out, err
		}
	}

	if len(stoppedIDs) > 0 {
		m.awaitRunsEnd(ctx, stoppedIDs)
	}

	// Remove records that have no downloaded tracks yet; keep partially
	// downloaded records paused so their progress stays tracked. Defer hub
	// publication until the whole batch has been written so overview SSE
	// clients receive every removal in a single flush instead of flashing
	// through intermediate states.
	var (
		tombstones  []domain.Event
		changedRefs []domain.ResourceRef
	)
	defer func() {
		m.publishClearBatch(ctx, tombstones, changedRefs)
	}()
	for _, key := range touchedRecords {
		hasDone, err := m.store.RecordHasDoneFiles(ctx, key.kind, key.id)
		if err != nil {
			return out, err
		}
		if !hasDone {
			evs, err := m.deleteRecordUnpublished(ctx, key.kind, key.id)
			switch {
			case err == nil:
				out.RemovedRecords++
				tombstones = append(tombstones, evs...)
				changedRefs = append(changedRefs, domain.ResourceRef{Kind: key.kind, ID: key.id})
				continue
			case errors.Is(err, db.ErrRecordNotFound):
				continue
			case errors.Is(err, db.ErrRunActive):
				// The run is still winding down or running a hook; leave the
				// record paused and notify listeners.
			default:
				return out, err
			}
		}
		m.pendingTrack.onRecordPaused(key)
		out.PausedRecords++
		changedRefs = append(changedRefs, domain.ResourceRef{Kind: key.kind, ID: key.id})
	}

	return out, nil
}

// awaitRunsEnd waits until every jobID has no active worker, finalize sequence
// or pending hook left, sharing one pauseWait deadline across the batch.
func (m *Manager) awaitRunsEnd(ctx context.Context, jobIDs []string) {
	deadline := time.NewTimer(pauseWait)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		busy := false
		m.stateMu.Lock()
		for _, id := range jobIDs {
			if m.cancels[id] != nil || m.finalizing[id] || m.hooks.Pending(id) {
				busy = true
				break
			}
		}
		m.stateMu.Unlock()
		if !busy {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-deadline.C:
			return
		case <-tick.C:
		}
	}
}

// ClearDownloads removes non-active download history for scope: matching album
// and playlist records (writing tombstones just like single-record DeleteRecord
// so library sync does not re-add them), terminal record-less runs, and (for
// failed/all) failed pending adds. Active, finalizing or hook-running items are
// skipped and counted in SkippedActive. Files on disk are never touched.
func (m *Manager) ClearDownloads(ctx context.Context, scope ClearScope) (ClearDownloadsResult, error) {
	var out ClearDownloadsResult
	var (
		filter             db.RecordFilter
		stationStatuses    []domain.JobStatus
		clearFailedPending bool
	)
	switch scope {
	case ClearCompleted:
		filter = db.RecordFilter{States: []domain.RecordState{domain.RecordComplete}}
		stationStatuses = []domain.JobStatus{domain.JobCompleted}
	case ClearFailed:
		filter = db.RecordFilter{
			Flags: []db.RecordFlag{db.FlagFailed, db.FlagGivenUp, db.FlagMissing},
			Now:   time.Now().UTC(),
		}
		stationStatuses = []domain.JobStatus{domain.JobFailed}
		clearFailedPending = true
	case ClearAll:
		filter = db.RecordFilter{ExcludePausedIncomplete: true}
		stationStatuses = []domain.JobStatus{domain.JobCompleted, domain.JobFailed, domain.JobCancelled}
		clearFailedPending = true
	default:
		return out, fmt.Errorf("unknown clear scope %q", scope)
	}

	var refs []domain.ResourceRef
	for _, kind := range []domain.ResourceKind{domain.ResourceAlbum, domain.ResourcePlaylist, domain.ResourceMusicVideo} {
		ids, err := m.store.ListRecordIDs(ctx, kind, filter)
		if err != nil {
			return out, err
		}
		for _, id := range ids {
			refs = append(refs, domain.ResourceRef{Kind: kind, ID: id})
		}
	}
	var (
		tombstones  []domain.Event
		changedRefs []domain.ResourceRef
	)
	defer func() {
		m.publishClearBatch(ctx, tombstones, changedRefs)
	}()

	deleteOpts := db.DeleteRecordOptions{PreservePausedIncomplete: scope == ClearAll}
	for _, ref := range refs {
		evs, err := m.deleteRecordUnpublishedWithOptions(ctx, ref.Kind, ref.ID, deleteOpts)
		switch {
		case err == nil:
			out.RemovedRecords++
			tombstones = append(tombstones, evs...)
			changedRefs = append(changedRefs, ref)
		case errors.Is(err, db.ErrRunActive):
			out.SkippedActive++
		case errors.Is(err, db.ErrRecordNotFound), errors.Is(err, db.ErrRecordPausedIncomplete):
		default:
			return out, err
		}
	}

	runIDs, err := m.store.ListNoRecordTerminalJobIDs(ctx, stationStatuses)
	if err != nil {
		return out, err
	}
	for _, id := range runIDs {
		ev, err := m.deleteJobUnpublished(ctx, id)
		switch {
		case err == nil:
			out.RemovedRuns++
			tombstones = append(tombstones, ev)
		case errors.Is(err, db.ErrJobNotTerminal):
			out.SkippedActive++
		case errors.Is(err, db.ErrJobNotFound):
		default:
			return out, err
		}
	}

	if clearFailedPending {
		m.coordMu.Lock()
		failedRows, _ := m.store.ListPending(ctx, domain.PendingAddFailed)
		n, err := m.store.ClearPending(ctx, domain.PendingAddFailed)
		if err == nil && len(failedRows) > 0 {
			ids := make([]int64, len(failedRows))
			for i, r := range failedRows {
				ids[i] = r.ID
			}
			m.pendingTrack.markRemoved(ids...)
		}
		m.coordMu.Unlock()
		if err != nil {
			return out, err
		}
		out.RemovedPending = n
	}

	return out, nil
}

// publishClearBatch persists record_changed milestones for changedRefs in one
// transaction and then wakes SSE subscribers with the full batch of tombstones
// and record changes together.
func (m *Manager) publishClearBatch(ctx context.Context, tombstones []domain.Event, changedRefs []domain.ResourceRef) {
	if len(tombstones) == 0 && len(changedRefs) == 0 {
		return
	}
	var recordEvents []domain.Event
	if len(changedRefs) > 0 {
		var err error
		recordEvents, err = m.store.AddRecordChanges(context.WithoutCancel(ctx), changedRefs)
		if err != nil {
			m.logger.Warn("record batch clear changes for the feed", "count", len(changedRefs), "error", err)
		}
	}
	if m.hub == nil {
		return
	}
	for _, ev := range tombstones {
		m.hub.Publish(ev)
	}
	for _, ev := range recordEvents {
		m.hub.Publish(ev)
	}
	if len(changedRefs) > 0 {
		m.hub.Invalidate(domain.StateUpgrades)
	}
}
