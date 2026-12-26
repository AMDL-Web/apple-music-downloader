package jobs

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
)

const maxTrackedPendingHistory = 4096

// errPendingRemoved aborts in-flight resolution when the pending add was
// deleted or cleared before its records/jobs were committed.
var errPendingRemoved = errors.New("pending add removed")

// resolveRow reports the immediate job for the resolution trace. Batch
// status always comes from the members, including later picker matches.
type pendingResolveResult struct {
	jobIDs []string
}

func (r *pendingResolveResult) noteJob(jobID string) {
	if jobID != "" && len(r.jobIDs) == 0 {
		r.jobIDs = []string{jobID}
	}
}

// A zero result still awaits a covering audio run. A job means the run took
// this work, independently of the eventual download outcome.
type pendingResult struct {
	status domain.PendingStatus
	jobID  string
	reason string
}

func matchedJob(id string) pendingResult {
	return pendingResult{status: domain.PendingStatusJobCreated, jobID: id}
}

func pendingFailure(reason string) pendingResult {
	if reason == "" {
		reason = "record cannot be scheduled"
	}
	return pendingResult{status: domain.PendingStatusFailed, reason: reason}
}

type pendingItem struct {
	key         recordKey
	songID      string // empty for a whole record
	observedJob string // the active run whose plan can arrive during resolution
	result      pendingResult
}

type pendingTrackEntry struct {
	status domain.PendingAddStatus
	// items is in resolution order. Both indexes below point at these same
	// items. Once terminal, only the projected public status is retained.
	items      []*pendingItem
	waiting    map[recordKey]*pendingItem
	clearHolds int
	histElem   *list.Element
}

type pendingTracker struct {
	mu      sync.Mutex
	store   *db.Store // bound during resolution and used at admission, both under coordMu
	entries map[int64]*pendingTrackEntry
	// Keep every member of an unfinished batch reachable, even if it already
	// matched a job. A cancel or delete can still change the batch outcome.
	waitingByRecord map[recordKey]map[int64]*pendingItem
	history         list.List

	// A failed run can still appear active between settlement and its terminal
	// write. Guarded by Manager.stateMu, pruned against the live worker set.
	failedRuns map[string]string
}

func newPendingTracker() *pendingTracker {
	return &pendingTracker{
		entries:         make(map[int64]*pendingTrackEntry),
		waitingByRecord: make(map[recordKey]map[int64]*pendingItem),
		failedRuns:      make(map[string]string),
	}
}

func (t *pendingTracker) entryLocked(id int64) *pendingTrackEntry {
	if e := t.entries[id]; e != nil {
		return e
	}
	e := &pendingTrackEntry{status: domain.PendingAddStatus{
		PendingID: id, Status: domain.PendingStatusResolving, UpdatedAt: time.Now().UTC(),
	}}
	t.entries[id] = e
	return e
}

// A duplicate submit can extend a resolving artist. Only a failed row can
// be re-armed with the same AUTOINCREMENT id.
func (t *pendingTracker) markPending(p domain.PendingAdd) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[p.ID]; e != nil && e.status.Status == domain.PendingStatusFailed {
		if p.Kind == "" {
			p.Kind, p.CatalogID = e.status.Kind, e.status.CatalogID
		}
		t.history.Remove(e.histElem)
		delete(t.entries, p.ID)
	}
	e := t.entryLocked(p.ID)
	if e.status.Status == domain.PendingStatusResolving && p.Kind != "" {
		e.status.Kind, e.status.CatalogID = p.Kind, p.CatalogID
	}
}

func (t *pendingTracker) isRemoved(id int64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[id]
	return e != nil && e.status.Status == domain.PendingStatusRemoved
}

// project derives resource and job references from the same member results
// that decide success. No stale job IDs survive replacement of a member.
func (e *pendingTrackEntry) project() domain.PendingAddStatus {
	out := e.status
	problems, removed := 0, 0
	var reason string
	for _, item := range e.items {
		r := item.result
		if r.status == domain.PendingStatusRemoved {
			removed++
		} else {
			out.Resources = append(out.Resources, domain.ResourceRef{Kind: item.key.kind, ID: item.key.id})
		}
		if r.jobID != "" {
			out.JobIDs = append(out.JobIDs, r.jobID)
		}
		if r.status == domain.PendingStatusFailed || r.status == domain.PendingStatusRemoved {
			problems++
			if reason == "" {
				reason = r.reason
			}
		}
	}
	if out.Status != domain.PendingStatusQueuedForPicker || len(e.waiting) != 0 || e.clearHolds != 0 {
		return out
	}
	switch {
	case removed > 0 && removed == len(e.items):
		out.Status = domain.PendingStatusRemoved
	case problems > 0:
		out.Status, out.Error = domain.PendingStatusFailed, reason
		if len(e.items) > 1 {
			out.Error = fmt.Sprintf("%d of %d records could not be scheduled: %s", problems, len(e.items), reason)
		}
	case len(out.JobIDs) > 0:
		out.Status = domain.PendingStatusJobCreated
	default:
		out.Status = domain.PendingStatusCompleted
		out.AlreadyDownloaded = len(e.items) != 0
	}
	return out
}

func (t *pendingTracker) finishLocked(e *pendingTrackEntry) {
	e.status.UpdatedAt = time.Now().UTC()
	switch e.status.Status {
	case domain.PendingStatusResolving:
		return
	case domain.PendingStatusQueuedForPicker:
		if len(e.waiting) != 0 || e.clearHolds != 0 {
			return
		}
	}
	e.status = e.project()
	id := e.status.PendingID
	for _, item := range e.items {
		links := t.waitingByRecord[item.key]
		delete(links, id)
		if len(links) == 0 {
			delete(t.waitingByRecord, item.key)
		}
	}
	e.items, e.waiting = nil, nil
	if e.histElem != nil {
		t.history.MoveToBack(e.histElem)
		return
	}
	e.histElem = t.history.PushBack(id)
	if t.history.Len() > maxTrackedPendingHistory {
		delete(t.entries, t.history.Remove(t.history.Front()).(int64))
	}
}

func (t *pendingTracker) finishResolve(row domain.PendingAdd, res pendingResolveResult, remaining bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entryLocked(row.ID)
	if e.status.Status != domain.PendingStatusResolving {
		return
	}
	e.status.Kind, e.status.CatalogID = row.Kind, row.CatalogID
	if !remaining {
		e.status.Status = domain.PendingStatusQueuedForPicker
		if len(e.items) == 0 {
			e.status.JobIDs = res.jobIDs
		}
	}
	t.finishLocked(e)
}

func (t *pendingTracker) markFailed(row domain.PendingAdd, reason string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entryLocked(row.ID)
	if e.status.Status == domain.PendingStatusRemoved {
		return
	}
	e.status.Kind, e.status.CatalogID = row.Kind, row.CatalogID
	e.status.Status, e.status.Error = domain.PendingStatusFailed, reason
	t.finishLocked(e)
}

func (t *pendingTracker) markRemoved(ids ...int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, id := range ids {
		e := t.entryLocked(id)
		e.status.Status, e.status.Error = domain.PendingStatusRemoved, ""
		e.status.AlreadyDownloaded = false
		t.finishLocked(e)
		e.status.Resources, e.status.JobIDs = nil, nil
	}
}

func (t *pendingTracker) snapshot(id int64) (domain.PendingAddStatus, map[recordKey]*pendingItem, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[id]
	if e == nil {
		return domain.PendingAddStatus{}, nil, false
	}
	out := e.project()
	if e.histElem != nil {
		out.Resources, out.JobIDs = slices.Clone(out.Resources), slices.Clone(out.JobIDs)
	}
	if len(out.Resources) != 0 {
		ref := out.Resources[0]
		out.Resource = &ref
	}
	return out, maps.Clone(e.waiting), true
}

// Register before inspecting the current run. Only the original waiting
// item may consume a later query result, even across a delete and re-add.
func (t *pendingTracker) watchRecord(id int64, key recordKey, observedJob, songID string) *pendingItem {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entryLocked(id)
	if e.histElem != nil {
		return nil
	}
	links := t.waitingByRecord[key]
	if links == nil {
		links = make(map[int64]*pendingItem)
		t.waitingByRecord[key] = links
	}
	if links[id] != nil {
		return e.waiting[key]
	}
	item := &pendingItem{key: key, songID: songID, observedJob: observedJob}
	links[id] = item
	e.items = append(e.items, item)
	if e.waiting == nil {
		e.waiting = make(map[recordKey]*pendingItem)
	}
	e.waiting[key] = item
	e.status.UpdatedAt = time.Now().UTC()
	return item
}

func (t *pendingTracker) snapshotWaiters(key recordKey) map[int64]*pendingItem {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out map[int64]*pendingItem
	for id, item := range t.waitingByRecord[key] {
		if item.result.status == "" {
			if out == nil {
				out = make(map[int64]*pendingItem)
			}
			out[id] = item
		}
	}
	return out
}

func (t *pendingTracker) waitingKeys() []recordKey {
	t.mu.Lock()
	defer t.mu.Unlock()
	var keys []recordKey
	for key, links := range t.waitingByRecord {
		for _, item := range links {
			if item.result.status == "" {
				keys = append(keys, key)
				break
			}
		}
	}
	return keys
}

func (t *pendingTracker) apply(id int64, item *pendingItem, result pendingResult) {
	if result.status == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.entries[id]; e != nil && e.waiting[item.key] == item {
		t.updateLocked(e, item, result)
	}
}

func (t *pendingTracker) updateLocked(e *pendingTrackEntry, item *pendingItem, result pendingResult) {
	delete(e.waiting, item.key)
	item.result = result
	t.finishLocked(e)
}

func (t *pendingTracker) onRecordDeleted(key recordKey) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, item := range t.waitingByRecord[key] {
		t.updateLocked(t.entries[id], item, pendingResult{status: domain.PendingStatusRemoved, reason: "record was removed"})
	}
}

func (t *pendingTracker) onRecordPaused(key recordKey) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, item := range t.waitingByRecord[key] {
		if item.result.status == "" || item.result.status == domain.PendingStatusJobCreated {
			t.updateLocked(t.entries[id], item, pendingFailure("record is paused"))
		}
	}
}

// ClearQueue temporarily pauses runs before deciding which records to delete.
// Keep the affected batches open until every member has its final disposition.
func (t *pendingTracker) holdForClear(targets []domain.Job) func() {
	t.mu.Lock()
	held := make(map[int64]*pendingTrackEntry)
	for _, job := range targets {
		for id := range t.waitingByRecord[recordKey{job.ResourceKind, job.ResourceID}] {
			held[id] = t.entries[id]
		}
	}
	for _, e := range held {
		e.clearHolds++
	}
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		for id, e := range held {
			e.clearHolds--
			if t.entries[id] == e && e.histElem == nil {
				t.finishLocked(e)
			}
		}
	}
}

// A song targets its main slot, even if a different track or an extra
// quality made this record eligible for an audio run.
func songResult(slot db.PendingSlot, queuedJob string) pendingResult {
	switch {
	case slot.State == domain.AudioDone:
		return pendingResult{status: domain.PendingStatusCompleted}
	case slot.Due && queuedJob != "":
		return matchedJob(queuedJob)
	case slot.Due || slot.State == domain.AudioRunning:
		return pendingResult{}
	case slot.LastError != "":
		return pendingFailure(slot.LastError)
	case slot.State == "" || slot.State == domain.AudioUnavailable:
		return pendingFailure("track is unavailable")
	default:
		return pendingFailure("track cannot be scheduled: " + string(slot.State))
	}
}

type slotKey struct{ song, slot string }

func plannedSlots(plan Plan) map[slotKey]bool {
	if !plan.Planned || plan.Scope != ScopeAudio {
		return nil
	}
	keys := make(map[slotKey]bool, len(plan.Slots))
	for _, slot := range plan.Slots {
		name := slot.Slot
		if name == "" {
			name = domain.SlotMain
		}
		keys[slotKey{slot.SongID, name}] = true
	}
	return keys
}

// Whole records include outstanding secondary qualities too. A main slot
// already done and present in the plan counts exactly once.
func coversRecord(plan map[slotKey]bool, slots []db.PendingSlot) bool {
	matched := false
	for _, slot := range slots {
		if plan[slotKey{slot.SongID, slot.Slot}] {
			matched = true
			continue
		}
		if slot.Due || slot.State == domain.AudioRunning {
			return false
		}
		if slot.Slot == domain.SlotMain && slot.State != domain.AudioDone && slot.State != domain.AudioUnavailable {
			return false
		}
	}
	return matched
}

// Load only when a record actually has song waiters. A single query handles
// both a full queue draining and a worker settling an omitted song.
func pendingMainSlots(ctx context.Context, store *db.Store, key recordKey, waiters map[int64]*pendingItem, now time.Time) (map[string]db.PendingSlot, error) {
	for _, item := range waiters {
		if item.songID == "" {
			continue
		}
		slots, err := store.PendingSlots(ctx, key.kind, key.id, "", now)
		if err != nil {
			return nil, err
		}
		main := make(map[string]db.PendingSlot, len(slots))
		for _, slot := range slots {
			if slot.Slot == domain.SlotMain {
				main[slot.SongID] = slot
			}
		}
		return main, nil
	}
	return nil, nil
}

// onRecordJobCreated runs under coordMu before a worker can claim the job.
// A plan-less audio job takes every due slot. Read the main slots once for
// all song waiters, never assume an unrelated reset covers a failed lookup.
func (t *pendingTracker) onRecordJobCreated(key recordKey, job domain.Job) {
	waiters := t.snapshotWaiters(key)
	if len(waiters) == 0 {
		return
	}
	plan, err := ParsePlan(job)
	if err == nil && plan.Scope != ScopeAudio {
		return
	}
	var main map[string]db.PendingSlot
	if err == nil {
		main, err = pendingMainSlots(context.Background(), t.store, key, waiters, time.Now().UTC())
	}
	for id, item := range waiters {
		switch {
		case err != nil:
			t.apply(id, item, pendingFailure(err.Error()))
		case item.songID == "":
			t.apply(id, item, matchedJob(job.ID))
		default:
			t.apply(id, item, songResult(main[item.songID], job.ID))
		}
	}
}

// Inspect a whole record with the picker's own all-quality predicate. Its
// main-slot rollup alone cannot distinguish complete from overflow.
func (m *Manager) wholeRecordResult(ctx context.Context, key recordKey, rec recordStatus, now time.Time) (pendingResult, error) {
	needs, err := m.store.RecordNeedsRun(ctx, key.kind, key.id, now)
	switch {
	case err != nil:
		return pendingResult{}, err
	case needs:
		return pendingResult{}, nil
	case rec.state == domain.RecordComplete:
		return pendingResult{status: domain.PendingStatusCompleted}, nil
	default:
		return pendingFailure("record has no downloadable tracks"), nil
	}
}

// resolvePendingRecordOutcomeLocked registers first, then checks durable
// state, so a concurrent plan, settlement or pause either sees this waiter
// or is visible in the re-read. Caller holds coordMu.
func (m *Manager) resolvePendingRecordOutcomeLocked(ctx context.Context, id int64, key recordKey, songID string, outcome AddOutcome, job domain.Job, now time.Time) (AddOutcome, domain.Job, error) {
	t := m.pendingTrack
	t.store = m.store
	item := t.watchRecord(id, key, job.ID, songID)
	if item == nil {
		return AddRecorded, domain.Job{}, nil
	}
	result, err := m.inspectPendingAdd(ctx, key, songID, outcome, job, now)
	if err != nil {
		return "", domain.Job{}, err
	}
	t.apply(id, item, result)
	switch result.status {
	case domain.PendingStatusJobCreated:
		return outcome, job, nil
	case domain.PendingStatusCompleted:
		return AddAlreadyDone, domain.Job{}, nil
	default:
		return AddRecorded, domain.Job{}, nil
	}
}

func (m *Manager) inspectPendingAdd(ctx context.Context, key recordKey, songID string, outcome AddOutcome, job domain.Job, now time.Time) (pendingResult, error) {
	plan, err := ParsePlan(job)
	if err != nil {
		return pendingResult{}, err
	}
	// An add that observed the run before planning owns the match even
	// if the worker finished that slot between registration and this read.
	beforePlan := job.Status == domain.JobRunning && !plan.Planned
	if beforePlan {
		job, err = m.store.GetJob(ctx, job.ID)
		if err != nil {
			return pendingResult{}, err
		}
		plan, err = ParsePlan(job)
		if err != nil {
			return pendingResult{}, err
		}
	}
	rec, err := m.recordStatus(ctx, key.kind, key.id)
	if err != nil {
		return pendingResult{}, err
	}
	if rec.paused {
		return pendingFailure("record is paused"), nil
	}
	if rec.catalog != domain.CatalogOK {
		return pendingFailure("record catalog state is " + string(rec.catalog)), nil
	}
	queued := job.Status == domain.JobQueued && plan.Scope == ScopeAudio
	planned := plannedSlots(plan)
	if songID != "" {
		covered := planned[slotKey{songID, domain.SlotMain}]
		if beforePlan && covered {
			return matchedJob(job.ID), nil
		}
		// A later submission cannot reuse a slot that already gave up,
		// even while the rest of its old plan is still running.
		slots, err := m.store.PendingSlots(ctx, key.kind, key.id, songID, now)
		if err != nil {
			return pendingResult{}, err
		}
		var main db.PendingSlot
		if len(slots) != 0 {
			main = slots[0]
		}
		if result := songResult(main, ""); result.status != "" {
			return result, nil
		}
		if covered || (queued && main.Due) {
			return matchedJob(job.ID), nil
		}
	} else if queued {
		return matchedJob(job.ID), nil
	} else if rec.resolved && len(planned) != 0 {
		slots, err := m.store.PendingSlots(ctx, key.kind, key.id, "", now)
		if err != nil {
			return pendingResult{}, err
		}
		if coversRecord(planned, slots) {
			return matchedJob(job.ID), nil
		}
	}
	if outcome == AddActive {
		m.stateMu.Lock()
		reason := m.pendingTrack.failedRuns[job.ID]
		m.stateMu.Unlock()
		if reason != "" {
			return pendingFailure(reason), nil
		}
		if job.Status == domain.JobFailed && job.FailedItems == 0 {
			return pendingFailure(job.Error), nil
		}
		if job.Status == domain.JobRunning && !plan.Planned && plan.Scope == ScopeAudio {
			return pendingResult{}, nil
		}
	}
	if songID != "" {
		return pendingResult{}, nil
	}
	return m.wholeRecordResult(ctx, key, rec, now)
}

// PlanRun has durably selected these slots. Match songs directly from that
// plan, even when the next event will be given_up or unavailable. Omitted
// work is rechecked at settlement before the next picker pass.
func (m *Manager) onRunPlanned(ctx context.Context, job domain.Job, plan Plan) {
	key := recordKey{job.ResourceKind, job.ResourceID}
	waiters := m.pendingTrack.snapshotWaiters(key)
	if len(waiters) == 0 {
		return
	}
	planned := plannedSlots(plan)
	if len(planned) == 0 {
		return
	}
	var checked, covers bool
	var err error
	for id, item := range waiters {
		if item.observedJob != "" && item.observedJob != job.ID {
			continue
		}
		if item.songID != "" {
			if planned[slotKey{item.songID, domain.SlotMain}] {
				m.pendingTrack.apply(id, item, matchedJob(job.ID))
			}
			continue
		}
		if !checked {
			checked = true
			var slots []db.PendingSlot
			slots, err = m.store.PendingSlots(context.WithoutCancel(ctx), key.kind, key.id, "", time.Now().UTC())
			covers = err == nil && coversRecord(planned, slots)
		}
		if err != nil {
			m.pendingTrack.apply(id, item, pendingFailure(err.Error()))
		} else if covers {
			m.pendingTrack.apply(id, item, matchedJob(job.ID))
		}
	}
}

func (m *Manager) onRecordRunSettled(ctx context.Context, job domain.Job, stopped bool, runErr error, rest settled) {
	// Pause and ClearQueue send the final pause/delete notification. A stopped
	// worker only releases slots and cannot decide which of the two applies.
	if stopped {
		return
	}
	reason := ""
	if rest.unplanned || (runErr != nil && rest.failures == 0) {
		reason = errRunNotPlanned.Error()
		if runErr != nil {
			reason = runErr.Error()
		}
		m.stateMu.Lock()
		for id := range m.pendingTrack.failedRuns {
			if m.cancels[id] == nil {
				delete(m.pendingTrack.failedRuns, id)
			}
		}
		m.pendingTrack.failedRuns[job.ID] = reason
		m.stateMu.Unlock()
	}
	key := recordKey{job.ResourceKind, job.ResourceID}
	if err := m.recheckPending(ctx, key, reason, time.Now().UTC()); err != nil {
		m.logger.Error("check pending records after run", "job_id", job.ID, "error", err)
	}
}

// Reconcile all remaining waiters from one record read, before a follow-up
// queue admission can consume them. Leave only work the picker can still take.
func (m *Manager) recheckPending(ctx context.Context, key recordKey, backoff string, now time.Time) error {
	waiters := m.pendingTrack.snapshotWaiters(key)
	if len(waiters) == 0 {
		return nil
	}
	var result pendingResult
	var main map[string]db.PendingSlot
	rec, err := m.recordStatus(ctx, key.kind, key.id)
	switch {
	case errors.Is(err, db.ErrRecordNotFound):
		m.pendingTrack.onRecordDeleted(key)
		return nil
	case err != nil:
	case rec.paused:
		result = pendingFailure("record is paused")
	case rec.catalog != domain.CatalogOK:
		result = pendingFailure("record catalog state is " + string(rec.catalog))
	default:
		result, err = m.wholeRecordResult(ctx, key, rec, now)
		if err == nil {
			main, err = pendingMainSlots(ctx, m.store, key, waiters, now)
		}
	}
	for id, item := range waiters {
		r := result
		if err != nil {
			r = pendingFailure(err.Error())
		} else if item.songID != "" && main != nil {
			r = songResult(main[item.songID], "")
		}
		if r.status == "" && backoff != "" {
			r = pendingFailure(backoff)
		}
		m.pendingTrack.apply(id, item, r)
	}
	return err
}

// pendingStillActiveLocked reports whether pendingID is still an active
// pending_adds row that has not been deleted or cleared. Caller holds coordMu.
func (m *Manager) pendingStillActiveLocked(ctx context.Context, pendingID int64) (bool, error) {
	if pendingID <= 0 {
		return true, nil
	}
	if m.pendingTrack.isRemoved(pendingID) {
		return false, nil
	}
	row, err := m.store.GetPending(ctx, pendingID)
	if errors.Is(err, db.ErrPendingNotFound) {
		m.pendingTrack.markRemoved(pendingID)
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return row.State == domain.PendingAddPending, nil
}

// GetPendingStatus returns the deterministic lifecycle status, resolved
// resources, and exact job_ids for pending add id without mutating tracker or
// database state. Returns db.ErrPendingNotFound when id exists neither in
// pending_adds nor in the manager's resolution tracker.
func (m *Manager) GetPendingStatus(ctx context.Context, id int64) (domain.PendingAddStatus, error) {
	if id <= 0 {
		return domain.PendingAddStatus{}, db.ErrPendingNotFound
	}
	row, err := m.store.GetPending(ctx, id)
	if err == nil {
		out := domain.PendingAddStatus{
			PendingID: row.ID,
			Kind:      row.Kind,
			CatalogID: row.CatalogID,
			Status:    domain.PendingStatusResolving,
			UpdatedAt: row.AddedAt,
		}
		if row.State == domain.PendingAddFailed {
			out.Status = domain.PendingStatusFailed
			out.Error = row.LastError
			if out.Error == "" {
				out.Error = "pending add could not be resolved"
			}
		}
		// Preserve any partial resources/job_ids recorded during a re-resolve.
		if tracked, _, ok := m.pendingTrack.snapshot(id); ok {
			if len(tracked.Resources) > 0 {
				out.Resources = tracked.Resources
				out.Resource = tracked.Resource
			}
			if len(tracked.JobIDs) > 0 {
				out.JobIDs = tracked.JobIDs
			}
			if !tracked.UpdatedAt.IsZero() {
				out.UpdatedAt = tracked.UpdatedAt
			}
		}
		return out, nil
	}
	if !errors.Is(err, db.ErrPendingNotFound) {
		return domain.PendingAddStatus{}, err
	}

	out, _, ok := m.pendingTrack.snapshot(id)
	if !ok {
		return domain.PendingAddStatus{}, db.ErrPendingNotFound
	}
	return out, nil
}
