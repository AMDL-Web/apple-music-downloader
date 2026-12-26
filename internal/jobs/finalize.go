package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/hooks"
	"amdl/internal/limits"
	"amdl/internal/logging"
)

// ErrJobNotCancellable is returned by Cancel for a job that already ended
// completed or failed: there is nothing left to stop. Cancelling a cancelled
// job succeeds again.
var ErrJobNotCancellable = errors.New("the job already finished; only a queued or running job can be cancelled")

// Cancel stops a queued or running job. A record run is not cancelled on its
// own: Cancel pauses its record (Pause), so the picker does not queue the
// record again a minute later; Resume continues it. A station run is
// cancelled and its scratch removed.
func (m *Manager) Cancel(ctx context.Context, jobID string) error {
	job, err := m.store.GetJob(ctx, jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return db.ErrJobNotFound
		}
		return err
	}
	if job.ResourceID != "" && !job.Status.IsTerminal() {
		err := m.Pause(ctx, job.ResourceKind, job.ResourceID)
		if errors.Is(err, db.ErrRecordNotFound) {
			return m.stopRun(ctx, jobID, context.Canceled)
		}
		return err
	}
	return m.stopRun(ctx, jobID, context.Canceled)
}

// stopRun cancels a queued or running run with cause: ErrPaused for a
// paused record, context.Canceled for a user cancel. A paused record's run
// keeps its scratch for the resumed run.
func (m *Manager) stopRun(ctx context.Context, jobID string, cause error) error {
	m.stateMu.Lock()
	if cancel := m.cancels[jobID]; cancel != nil {
		m.stateMu.Unlock()
		// The job is actively running under a worker. Cancelling its context
		// is enough: run() observes ctx.Err() once ProcessJob returns and
		// finalizes the job (status, event, hook dispatch) exactly once.
		// Writing the terminal state here too would race with that write
		// and double-fire the job_cancelled hook.
		cancel(cause)
		logging.FromContext(ctx, m.logger).Info("job cancellation requested", "job_id", jobID, "cause", cause.Error())
		return nil
	}
	m.stateMu.Unlock()

	// The job was not running under a worker. Acquire coordMu (which run()'s
	// startup claim also takes) and re-check m.cancels in case claimNext
	// claimed the job in the window before coordMu was acquired.
	m.coordMu.Lock()
	m.stateMu.Lock()
	if cancel := m.cancels[jobID]; cancel != nil {
		m.stateMu.Unlock()
		m.coordMu.Unlock()
		cancel(cause)
		logging.FromContext(ctx, m.logger).Info("job cancellation requested", "job_id", jobID, "cause", cause.Error())
		return nil
	}
	m.stateMu.Unlock()

	job, err := m.store.GetJob(ctx, jobID)
	if err != nil {
		m.coordMu.Unlock()
		if errors.Is(err, sql.ErrNoRows) {
			return db.ErrJobNotFound
		}
		return err
	}
	if job.Status.IsTerminal() {
		m.coordMu.Unlock()
		if job.Status == domain.JobCancelled {
			return nil
		}
		return ErrJobNotCancellable
	}
	// From here on the cancel is decided, and the caller's context (an HTTP
	// request) must not stop it half-way: items written cancelled with the job
	// row still queued would be reset and downloaded by the next worker.
	ctx = context.WithoutCancel(ctx)
	// No worker holds the job, so nothing else ends its items. A recovered job
	// can carry rows a previous process left mid-download; end them before the
	// terminal write, then re-read the job so the counters in its row snapshot,
	// terminal event and hook payload include them.
	now := time.Now().UTC()
	if err := m.store.CancelUnfinishedItems(ctx, jobID, cancelledItemMessage, now); err != nil {
		m.coordMu.Unlock()
		return fmt.Errorf("cancel unfinished items of job %s: %w", jobID, err)
	}
	if job, err = m.store.GetJob(ctx, jobID); err != nil {
		m.coordMu.Unlock()
		return fmt.Errorf("reload cancelled job %s: %w", jobID, err)
	}
	job.Status = domain.JobCancelled
	job.Error = cancelledError(cause)
	job.UpdatedAt = now
	// Mark the finalize sequence in flight before persisting the terminal
	// status and publishing its event: FinalizeInFlight only acquires stateMu,
	// so any reader (such as per-job SSE eventsExhausted or GET /downloads/{id})
	// that observes the committed terminal state or hub wake must already see
	// FinalizeInFlight == true until hook handoff completes.
	m.stateMu.Lock()
	m.finalizing[jobID] = true
	m.stateMu.Unlock()
	job, persistErr := m.persistTerminal(ctx, job, domain.EventJobCancelled, "job cancelled")
	m.stateMu.Lock()
	if persistErr == nil {
		m.waiting.remove(jobID)
		delete(m.unclaimable, jobID)
	} else {
		delete(m.finalizing, jobID)
	}
	m.stateMu.Unlock()
	if persistErr == nil && m.startedAtomic.Load() {
		// Refill before releasing coordMu, even with every worker busy.
		// Before Start, leave scheduling to the next admission or claim.
		m.fillFrontLocked(ctx)
	}
	m.coordMu.Unlock()

	// Only report success and dispatch hooks once the terminal status is
	// durably persisted.
	if persistErr != nil {
		return persistErr
	}
	if cleaner, ok := m.processor.(ArtifactCleaner); ok && !errors.Is(cause, ErrPaused) {
		cleaner.CleanupJobArtifacts(job)
	}
	m.dispatchHooks(ctx, job)
	m.stateMu.Lock()
	delete(m.finalizing, jobID)
	m.stateMu.Unlock()
	m.wakeStreams(jobID)
	logging.FromContext(ctx, m.logger).Info("queued job cancelled", "job_id", jobID)
	return nil
}

// Delete removes a terminal job and its items/events from the store. It
// refuses while the job is running, finalizing, or still executing a hook:
// deleting earlier would orphan late hook events and make an active per-job
// stream impossible to exhaust cleanly. The check and delete both happen
// under coordMu, which run()'s claim and Cancel's queued path also hold, so a job
// cannot start (or finish) finalizing between the check and the delete.
func (m *Manager) Delete(ctx context.Context, jobID string) error {
	deleted, err := m.deleteJobUnpublished(ctx, jobID)
	if err != nil {
		return err
	}
	// Broadcast the persisted tombstone so live overview subscribers can drop the
	// job immediately; missed broadcasts are replayed from run_events by cursor.
	m.hub.Publish(deleted)
	logging.FromContext(ctx, m.logger).Info("job deleted", "job_id", jobID)
	return nil
}

// deleteJobUnpublished removes a terminal job and returns its persisted
// tombstone event without waking overview SSE subscribers yet.
func (m *Manager) deleteJobUnpublished(ctx context.Context, jobID string) (domain.Event, error) {
	m.coordMu.Lock()
	m.stateMu.Lock()
	busy := m.cancels[jobID] != nil || m.finalizing[jobID] || m.hooks.Pending(jobID)
	m.stateMu.Unlock()
	if busy {
		m.coordMu.Unlock()
		return domain.Event{}, db.ErrJobNotTerminal
	}
	// The full row is only needed to locate leftover artifacts. A terminal row
	// whose persisted overrides no longer decode must stay deletable — its
	// cleanup metadata is unavailable either way — so a scan failure degrades
	// to deleting without artifact cleanup instead of wedging the job forever.
	job, jobErr := m.store.GetJob(ctx, jobID)
	if jobErr != nil && errors.Is(jobErr, sql.ErrNoRows) {
		m.coordMu.Unlock()
		return domain.Event{}, db.ErrJobNotFound
	}
	deleted, err := m.store.DeleteJob(ctx, jobID)
	m.coordMu.Unlock()
	if err != nil {
		return domain.Event{}, err
	}
	if jobErr != nil {
		logging.FromContext(ctx, m.logger).Warn("job deleted without artifact cleanup", "job_id", jobID, "error", jobErr)
	} else if cleaner, ok := m.processor.(ArtifactCleaner); ok {
		cleaner.CleanupJobArtifacts(job)
	}
	return deleted, nil
}

// run processes a job claimNext marked running under ctx, whose cancel func
// claimNext registered in m.cancels, and finalizes it. A concurrent Cancel
// finds that func and cancels ctx; run then finalizes the job cancelled. A
// record run whose record was paused, removed or found gone while the run
// waited ends cancelled without processing; any other record run settles its
// slots when it ends (settleRecordRun) and wakes the picker.
func (m *Manager) run(ctx context.Context, cancel context.CancelCauseFunc, job domain.Job, claimSeq int64) {
	jobID := job.ID
	started := time.Now()
	jobLogger := m.logger.With("job_id", job.ID, "job_type", job.Type, "storefront", job.Storefront)
	ctx = logging.NewContext(ctx, jobLogger)
	// Rank every pool acquire this job makes by its monotonic claim sequence
	// (reflecting QueueOrder, including user reordering and recovery front-
	// placement) so batch-submitted jobs sharing CreatedAt never tie and
	// interleave. The media pipeline dynamically promotes nearly-finished jobs
	// into the finishing-tail priority band as their remaining tracks drain.
	ctx = limits.WithPriority(ctx, limits.JobNormalPriority(claimSeq))
	jobLogger.Info("job started")

	// A download's decrypt/remux pipeline allocates on the order of a track's
	// size per parallel track; once the job returns, that memory is garbage but
	// Go's scavenger only hands it back to the OS lazily (MADV_FREE), so RSS
	// appears stuck at the peak long after the download finished. Force a
	// scavenge only once the worker pool and wait queue both go idle, and after
	// releasing the worker slot and waking dispatch so back-to-back queued jobs
	// never stall on stop-the-world GC.
	m.active.Add(1)
	defer func() {
		cancel(nil)
		m.stateMu.Lock()
		delete(m.cancels, jobID)
		delete(m.remaining, jobID)
		delete(m.pausedSlots, jobID)
		idle := m.active.Add(-1) == 0 && len(m.waiting.ids) == 0
		m.stateMu.Unlock()
		m.wake.broadcast()
		m.wakeStreams(jobID)
		if job.ResourceID != "" {
			m.pickWake.broadcast()
		}
		if idle {
			if m.freeOSMemory != nil {
				m.freeOSMemory()
			} else {
				debug.FreeOSMemory()
			}
		}
	}()

	if job.ResourceID != "" {
		if reason := m.recordStopReason(ctx, job); reason != "" {
			job.Status = domain.JobCancelled
			job.Error = reason
			m.finalizeLogged(job, domain.EventJobCancelled, "job cancelled: "+reason)
			jobLogger.Info("job not started", "reason", reason)
			return
		}
	}

	message := "job started"
	if err := m.Event(ctx, domain.Event{JobID: job.ID, Type: domain.EventJobStarted, Message: message, Payload: domain.MarshalEventPayload(job, map[string]any{"message": message})}); err != nil {
		jobLogger.Warn("record job_started event", "error", err)
	}

	err := m.processRecovered(ctx, job, jobLogger)
	panicked := errors.Is(err, errProcessorPanic)
	if !panicked && errors.Is(context.Cause(ctx), ErrShutdown) {
		// Interrupted, not finished: the row stays running with its items,
		// checkpoints and media-user-token, and no terminal event or hook
		// fires, so RecoverUnfinished resumes it on the next start. A panic is
		// excluded because recovery would only run into it again. A nil error
		// counts as interrupted too: ProcessJob need not surface ctx errors, so
		// nil does not prove every item ended, and a resumed job that had
		// finished only resolves again and skips its finished items.
		jobLogger.Info("job interrupted by shutdown; it resumes on the next start", "duration_ms", time.Since(started).Milliseconds())
		return
	}
	stopped := !panicked && errors.Is(ctx.Err(), context.Canceled)
	var rest settled
	if job.ResourceID != "" {
		var runErr error
		if !stopped {
			runErr = err
		}
		rest = m.settleRecordRun(context.Background(), job, stopped, runErr)
		// Run cleanup before finalizeLogged marks the run terminal, while
		// ActiveRunID still blocks any concurrent run of the same record.
		if rest.cleanResume {
			if cleaner, ok := m.processor.(RecordCleaner); ok {
				cleaner.CleanupRecordArtifacts(job.ResourceKind, job.ResourceID)
			}
		}
	}
	settledFailures := rest.failures
	// The reload carries the item counters the terminal decision and the
	// terminal event payload use, derived by the store from run_items.
	latest, loadErr := m.store.GetJob(context.Background(), job.ID)
	if loadErr == nil {
		job = latest
	} else {
		jobLogger.Error("reload job before finalize", "error", loadErr)
	}

	// The record's backoff is noted before the terminal write: once the run
	// reads finished, the picker may look at the record again.
	finish := func(eventType domain.EventType, message string) {
		if job.ResourceID != "" && !stopped {
			rec, recErr := m.recordStatus(context.Background(), job.ResourceKind, job.ResourceID)
			m.noteRecordRunEnd(job, settledFailures, recErr == nil && !rec.resolved)
		}
		m.finalizeLogged(job, eventType, message)
	}
	switch {
	case panicked:
		// A panic is a defect, not a verdict on the input: fail the job so
		// Retry stays available, whatever else happened meanwhile.
		job.Status = domain.JobFailed
		job.Error = err.Error()
		finish(domain.EventJobFailed, err.Error())
	case errors.Is(ctx.Err(), context.Canceled):
		// Cancellation takes priority over ProcessJob's return value: a job
		// cancelled mid-flight must never be reported as completed, even if
		// ProcessJob happened to return nil (e.g. it finished its last item
		// just as the cancel arrived, or it doesn't surface ctx errors).
		job.Status = domain.JobCancelled
		job.Error = cancelledError(context.Cause(ctx))
		finish(domain.EventJobCancelled, "job cancelled")
	case err != nil:
		job.Status = domain.JobFailed
		job.Error = err.Error()
		finish(domain.EventJobFailed, err.Error())
	case loadErr != nil:
		// Without the reload the counters are the claim-time ones, so success
		// cannot be judged. Failing keeps Retry available, and a retry skips the
		// items that did finish.
		job.Status = domain.JobFailed
		job.Error = fmt.Sprintf("read final item states: %v", loadErr)
		finish(domain.EventJobFailed, job.Error)
	default:
		switch {
		case job.FailedItems > 0:
			job.Status = domain.JobFailed
		case settledFailures > 0:
			job.Status = domain.JobFailed
			job.Error = fmt.Sprintf("%d tracks failed", settledFailures)
		case rest.unplanned:
			// Completed would clear the record's backoff and let the picker
			// queue the same run again at once.
			job.Status = domain.JobFailed
			job.Error = errRunNotPlanned.Error()
		default:
			allUnavail, unavailErr := m.checkAllItemsUnavailable(context.Background(), job)
			switch {
			case unavailErr != nil:
				job.Status = domain.JobFailed
				job.Error = fmt.Sprintf("read final item states: %v", unavailErr)
			case allUnavail:
				job.Status = domain.JobFailed
				job.Error = "no tracks available for download"
			default:
				job.Status = domain.JobCompleted
			}
		}
		finish(domain.EventJobFinished, string(job.Status))
	}
	attrs := []any{
		"status", string(job.Status), "duration_ms", time.Since(started).Milliseconds(),
		"total_items", job.TotalItems, "completed_items", job.CompletedItems, "skipped_items", job.SkippedItems,
		"failed_items", job.FailedItems, "cancelled_items", job.CancelledItems,
	}
	if err != nil {
		attrs = append(attrs, "error", err)
		if body := logging.UpstreamBody(err); body != "" {
			attrs = append(attrs, "upstream_body", body)
		}
	}
	switch job.Status {
	case domain.JobFailed:
		jobLogger.Error("job finished", attrs...)
	case domain.JobCancelled:
		jobLogger.Warn("job finished", attrs...)
	default:
		jobLogger.Info("job finished", attrs...)
	}
}

// logClaimFailure logs a worker that could not claim jobID. Losing the race
// with Shutdown is expected: the row is still queued, and the next start
// recovers it.
func (m *Manager) logClaimFailure(parent context.Context, jobID, op string, err error) {
	if errors.Is(context.Cause(parent), ErrShutdown) {
		m.logger.Info("job left queued by shutdown; recovery runs it on the next start", "job_id", jobID)
		return
	}
	m.logger.Error(op, "job_id", jobID, "error", err)
}

// errProcessorPanic wraps the value of a panic inside Processor.ProcessJob, so
// the job fails with "internal error: panic: <value>" instead of taking the
// process down.
var errProcessorPanic = errors.New("internal error: panic")

// processRecovered runs ProcessJob and turns a panic into an error wrapping
// errProcessorPanic, logging the stack while it is still available. The worker
// goroutine survives and the job finalizes like any other failure.
func (m *Manager) processRecovered(ctx context.Context, job domain.Job, logger *slog.Logger) (err error) {
	defer func() {
		if r := recover(); r != nil {
			logger.Error("job processor panicked", "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			err = fmt.Errorf("%w: %v", errProcessorPanic, r)
		}
	}()
	return m.processor.ProcessJob(ctx, job, m)
}

// cancelledError is the error a cancelled run records for its cause.
func cancelledError(cause error) string {
	if errors.Is(cause, ErrPaused) {
		return "paused"
	}
	return "cancelled"
}

// recordStopReason says why a claimed record run must not start: its record
// was paused, removed, or found gone from the catalog while the run waited.
func (m *Manager) recordStopReason(ctx context.Context, job domain.Job) string {
	rec, err := m.recordStatus(ctx, job.ResourceKind, job.ResourceID)
	switch {
	case errors.Is(err, db.ErrRecordNotFound):
		return "removed"
	case err != nil:
		// Let the run try: it reads the record again when it plans.
		m.logger.Error("read the record of a claimed run", "job_id", job.ID, "error", err)
		return ""
	case rec.paused:
		return "paused"
	case rec.catalog != domain.CatalogOK:
		return string(rec.catalog)
	}
	return ""
}

// cancelledItemMessage is the status message of an item whose job the user
// cancelled. internal/media writes the same text for items a running job ends.
const cancelledItemMessage = "Cancelled"

// finalizeJob persists a job's terminal status, emits the corresponding
// domain event, and dispatches any post-download hooks subscribed to that
// status. Shared by run() and Cancel() so every path that reaches a terminal
// status goes through hook dispatch exactly once.
//
// The hook is dispatched only after the terminal status is durably persisted:
// an external system must not be told a job completed/cancelled when the
// backend could not even record that fact. A persistence failure is returned
// so callers can propagate or log it, and no hook fires.
func (m *Manager) finalizeJob(ctx context.Context, job domain.Job, eventType domain.EventType, message string) error {
	job.UpdatedAt = time.Now().UTC()
	job, err := m.persistTerminal(ctx, job, eventType, message)
	if err != nil {
		return err
	}
	m.dispatchHooks(ctx, job)
	return nil
}

// persistTerminal atomically persists job's terminal status, with finished_at
// set to job.UpdatedAt, together with its terminal domain event
// (Store.FinalizeJob), then publishes the stored event to the hub, and returns
// job as persisted. The atomicity matters to the per-job streams: they read a
// job's status and its events table independently, so if these two writes
// ever landed as separate statements, such a reader could observe the
// terminal status with the terminal event still missing and wrongly conclude
// no more events are pending.
func (m *Manager) persistTerminal(ctx context.Context, job domain.Job, eventType domain.EventType, message string) (domain.Job, error) {
	m.clearJobLiveNotices(job.ID)
	finishedAt := job.UpdatedAt
	job.FinishedAt = &finishedAt
	ev := domain.Event{JobID: job.ID, Type: eventType, Message: message, Payload: domain.MarshalEventPayload(job, map[string]any{"message": message})}
	stored, err := m.store.FinalizeJob(ctx, job, ev)
	if err != nil {
		return job, err
	}
	m.hub.Publish(stored)
	if job.CompletedItems > 0 && m.hub != nil {
		m.hub.Invalidate(domain.StateUpgrades)
	}
	return job, nil
}

// allItemsUnavailable reports whether a run landed zero tracks on disk
// (completed_items == 0, no already-on-disk skipped_existing tracks) and ended
// with only unavailable items, so it must not be marked JobCompleted.
// checkAllItemsUnavailable reports whether a zero-completed run ended with
// every item unavailable (and zero skipped_existing/already-on-disk items).
// Store errors are propagated instead of being swallowed into JobCompleted.
func (m *Manager) checkAllItemsUnavailable(ctx context.Context, job domain.Job) (bool, error) {
	if job.CompletedItems != 0 || job.SkippedItems == 0 || job.FailedItems != 0 || job.CancelledItems != 0 {
		return false, nil
	}
	items, err := m.store.ListItems(ctx, job.ID)
	if err != nil {
		return false, err
	}
	if len(items) == 0 {
		return false, nil
	}
	unavailable := 0
	for _, it := range items {
		switch it.Status {
		case domain.ItemUnavailable:
			unavailable++
		case domain.ItemCompleted, domain.ItemSkipped:
			return false, nil
		}
	}
	return unavailable > 0, nil
}

// dispatchHooks fires any post-download hooks subscribed to job's terminal
// status. Must be called only after persistTerminal has durably committed the
// terminal status and its event, and never while holding coordMu or stateMu (Dispatch is
// non-blocking, but the store read here should not extend the lock).
func (m *Manager) dispatchHooks(ctx context.Context, job domain.Job) {
	hookEvent := hookEventForStatus(job.Status)
	dispatch := hookEvent != "" && m.hooks.WouldDispatch(hookEvent, job)
	deliver := job.Status == domain.JobCompleted && m.onCompleted != nil
	if dispatch || deliver {
		items, err := m.store.ListItems(ctx, job.ID)
		if err != nil {
			// The hook still fires: its job counters are right, and a
			// refresh-style hook needs no items. Only the per-item list and
			// AMDL_OUTPUT_PATHS are missing.
			m.logger.Error("list items for post-download delivery", "job_id", job.ID, "hook_event", hookEvent, "error", err)
		} else if deliver {
			m.onCompleted(job, items)
		}
		if dispatch {
			m.hooks.DispatchRun(hookEvent, job, items, m.hookRun(ctx, job, items))
		}
	}
}

// hookRun reads what a hook dispatch says of a run's record: the record's
// rollup, and for a failed run whether every failed slot waits for an
// automatic retry. A failed read leaves the part out; the hook still fires.
func (m *Manager) hookRun(ctx context.Context, job domain.Job, items []domain.JobItem) hooks.RunContext {
	var run hooks.RunContext
	if job.ResourceID == "" {
		return run
	}
	res := &hooks.ResourcePayload{Kind: string(job.ResourceKind), ID: job.ResourceID}
	var rollup domain.Rollup
	switch job.ResourceKind {
	case domain.ResourceAlbum:
		a, err := m.store.GetAlbum(ctx, job.ResourceID)
		if err != nil {
			return run
		}
		res.Name = a.Name
		res.ArtistName = a.ArtistName
		res.ArtistID = a.ArtistID
		res.ReleaseDate = a.ReleaseDate
		res.Genre = a.Genre
		res.UPC = a.UPC
		res.ContentRating = a.ContentRating
		res.ArtworkURL = a.Artwork.URL
		rollup, run.WantedAll = a.Rollup, a.WantedAll
		if len(items) > 0 {
			if tracks, err := m.store.ListAlbumTracks(ctx, job.ResourceID); err == nil && len(tracks) > 0 {
				meta := make(map[string]hooks.TrackMeta, len(tracks))
				for _, tr := range tracks {
					if tr.SongID == "" {
						continue
					}
					meta[tr.SongID] = hooks.TrackMeta{
						ISRC:        tr.ISRC,
						DiscNumber:  tr.DiscNumber,
						TrackNumber: tr.TrackNumber,
					}
				}
				run.TrackMeta = meta
			}
		}
	case domain.ResourcePlaylist:
		p, err := m.store.GetPlaylist(ctx, job.ResourceID)
		if err != nil {
			return run
		}
		res.Name = p.Name
		res.ArtworkURL = p.Artwork.URL
		rollup, run.WantedAll = p.Rollup, true
	case domain.ResourceMusicVideo:
		mv, err := m.store.GetMusicVideo(ctx, job.ResourceID)
		if err != nil {
			return run
		}
		res.Name = mv.Name
		res.ArtistName = mv.ArtistName
		res.ArtistID = mv.ArtistID
		res.ReleaseDate = mv.ReleaseDate
		res.Genre = mv.Genre
		res.ContentRating = mv.ContentRating
		res.ArtworkURL = mv.Artwork.URL
		rollup, run.WantedAll = mv.Rollup, true
		if mv.ISRC != "" {
			run.TrackMeta = map[string]hooks.TrackMeta{
				mv.ID: {ISRC: mv.ISRC},
			}
		}
	default:
		return run
	}
	res.State, res.TracksDone, res.TracksWanted = string(rollup.State), rollup.TracksDone, rollup.TracksWanted
	run.Resource = res
	if job.Status != domain.JobFailed {
		return run
	}
	failed := 0
	for _, item := range items {
		if item.Status != domain.ItemFailed || item.OwnerID == "" {
			continue
		}
		failed++
		f, err := m.store.GetFile(ctx, domain.FileKey{OwnerKind: item.OwnerKind, OwnerID: item.OwnerID, SongID: item.AdamID, Slot: item.Slot})
		if err != nil || f.AudioState != domain.AudioFailed {
			return run
		}
	}
	run.WillRetry = failed > 0
	return run
}

// finalizeLogged is the worker-path wrapper around finalizeJob: there is no
// caller to return an error to, so a persistence failure is logged (and the
// hook is correctly skipped by finalizeJob).
func (m *Manager) finalizeLogged(job domain.Job, eventType domain.EventType, message string) {
	if err := m.finalizeJob(context.Background(), job, eventType, message); err != nil {
		m.logger.Error("finalize job", "job_id", job.ID, "status", string(job.Status), "error", err)
	}
}

// BuildHookPayload reconstructs the terminal hook payload for a finished,
// failed, or cancelled job from persisted job, item, and catalog records. It
// does not return an exact historical snapshot: record rollups and track
// metadata reflect current store state, and timestamp is the current UTC time.
func (m *Manager) BuildHookPayload(ctx context.Context, jobID string) (hooks.Payload, error) {
	job, err := m.store.GetJob(ctx, jobID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return hooks.Payload{}, db.ErrJobNotFound
		}
		return hooks.Payload{}, err
	}
	event := hookEventForStatus(job.Status)
	if event == "" {
		return hooks.Payload{}, db.ErrJobNotTerminal
	}
	items, err := m.store.ListItems(ctx, jobID)
	if err != nil {
		return hooks.Payload{}, fmt.Errorf("list items for job %s: %w", jobID, err)
	}
	return hooks.BuildPayload(event, job, items, m.hookRun(ctx, job, items)), nil
}

// hookEventForStatus maps a job's final status to the hook event name hook
// entries subscribe to in hooks.yaml. Returns "" for non-terminal statuses.
func hookEventForStatus(status domain.JobStatus) string {
	switch status {
	case domain.JobCompleted:
		return string(domain.EventJobFinished)
	case domain.JobFailed:
		return string(domain.EventJobFailed)
	case domain.JobCancelled:
		return string(domain.EventJobCancelled)
	default:
		return ""
	}
}
