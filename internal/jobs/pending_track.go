package jobs

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
)

const maxTrackedPendingHistory = 4096

type pendingResolveResult struct {
	resources    []domain.ResourceRef
	jobIDs       []string
	alreadyCount int
	pausedCount  int
}

func (r *pendingResolveResult) addResource(kind domain.ResourceKind, id string) {
	if id == "" {
		return
	}
	ref := domain.ResourceRef{Kind: kind, ID: id}
	if !slices.Contains(r.resources, ref) {
		r.resources = append(r.resources, ref)
	}
}

func (r *pendingResolveResult) addJob(jobID string) {
	if jobID == "" {
		return
	}
	if !slices.Contains(r.jobIDs, jobID) {
		r.jobIDs = append(r.jobIDs, jobID)
	}
}

type pendingTrackEntry struct {
	status            domain.PendingStatus
	kind              domain.PendingAddKind
	catalogID         string
	resources         []domain.ResourceRef
	jobIDs            []string
	alreadyDownloaded bool
	errText           string
	updatedAt         time.Time
	// waiting tracks records created/widened by this pending add that had no
	// immediate run (queue full or widened while an active run was in flight).
	// The map value is an optional avoidJobID (the pre-existing running job that
	// planned before this pending add widened the record) so we never bind that
	// older run to this pending add.
	waiting map[recordKey]string
}

type pendingTracker struct {
	mu              sync.Mutex
	entries         map[int64]*pendingTrackEntry
	waitingByRecord map[recordKey]map[int64]string
	historyOrder    []int64
}

func newPendingTracker() *pendingTracker {
	return &pendingTracker{
		entries:         map[int64]*pendingTrackEntry{},
		waitingByRecord: map[recordKey]map[int64]string{},
	}
}

func (t *pendingTracker) clearWatchesLocked(id int64, e *pendingTrackEntry) {
	if e == nil || len(e.waiting) == 0 {
		return
	}
	for key := range e.waiting {
		if waiters := t.waitingByRecord[key]; waiters != nil {
			delete(waiters, id)
			if len(waiters) == 0 {
				delete(t.waitingByRecord, key)
			}
		}
	}
	e.waiting = nil
}

func (t *pendingTracker) ensureEntryLocked(id int64, kind domain.PendingAddKind, catalogID string) *pendingTrackEntry {
	e := t.entries[id]
	if e == nil {
		e = &pendingTrackEntry{
			status:    domain.PendingStatusResolving,
			kind:      kind,
			catalogID: catalogID,
			updatedAt: time.Now().UTC(),
		}
		t.entries[id] = e
	}
	if kind != "" {
		e.kind = kind
	}
	if catalogID != "" {
		e.catalogID = catalogID
	}
	return e
}

func (t *pendingTracker) recordHistoryLocked(id int64) {
	t.historyOrder = append(t.historyOrder, id)
	if len(t.historyOrder) <= maxTrackedPendingHistory {
		return
	}
	pruned := t.historyOrder[:0]
	excess := len(t.historyOrder) - maxTrackedPendingHistory
	for _, cid := range t.historyOrder {
		if excess > 0 {
			if e := t.entries[cid]; e != nil && e.status != domain.PendingStatusResolving && e.status != domain.PendingStatusQueuedForPicker && len(e.waiting) == 0 {
				delete(t.entries, cid)
				excess--
				continue
			}
		}
		pruned = append(pruned, cid)
	}
	t.historyOrder = pruned
}

func (t *pendingTracker) markPending(p domain.PendingAdd) {
	if t == nil || p.ID <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if existing := t.entries[p.ID]; existing != nil {
		t.clearWatchesLocked(p.ID, existing)
	}
	t.entries[p.ID] = &pendingTrackEntry{
		status:    domain.PendingStatusResolving,
		kind:      p.Kind,
		catalogID: p.CatalogID,
		updatedAt: time.Now().UTC(),
	}
}

func (t *pendingTracker) markRetry(id int64, p *domain.PendingAdd) {
	if t == nil || id <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if existing := t.entries[id]; existing != nil {
		t.clearWatchesLocked(id, existing)
	}
	var kind domain.PendingAddKind
	var catalogID string
	if p != nil {
		kind, catalogID = p.Kind, p.CatalogID
	}
	t.entries[id] = &pendingTrackEntry{
		status:    domain.PendingStatusResolving,
		kind:      kind,
		catalogID: catalogID,
		updatedAt: time.Now().UTC(),
	}
}

// watchRecord registers pendingID to receive the next newly created job for
// key (ignoring avoidJobID if non-empty). Caller holds Manager.coordMu so no
// queueRecordRunLocked can slip between adding the record and registering the
// watch.
func (t *pendingTracker) watchRecord(pendingID int64, key recordKey, avoidJobID string) {
	if t == nil || pendingID <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.ensureEntryLocked(pendingID, "", "")
	if e.waiting == nil {
		e.waiting = map[recordKey]string{}
	}
	e.waiting[key] = avoidJobID
	if t.waitingByRecord[key] == nil {
		t.waitingByRecord[key] = map[int64]string{}
	}
	t.waitingByRecord[key][pendingID] = avoidJobID
	ref := domain.ResourceRef{Kind: key.kind, ID: key.id}
	if !slices.Contains(e.resources, ref) {
		e.resources = append(e.resources, ref)
	}
	e.updatedAt = time.Now().UTC()
}

// onRecordJobCreated attaches a newly queued run for key to every pending add
// waiting on the picker for that record. Caller holds Manager.coordMu.
func (t *pendingTracker) onRecordJobCreated(key recordKey, jobID string) {
	if t == nil || jobID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	waiters := t.waitingByRecord[key]
	if len(waiters) == 0 {
		return
	}
	now := time.Now().UTC()
	for pendingID, avoidJobID := range waiters {
		if avoidJobID != "" && jobID == avoidJobID {
			continue
		}
		e := t.entries[pendingID]
		if e == nil {
			delete(waiters, pendingID)
			continue
		}
		if !slices.Contains(e.jobIDs, jobID) {
			e.jobIDs = append(e.jobIDs, jobID)
		}
		delete(e.waiting, key)
		delete(waiters, pendingID)
		if e.status == domain.PendingStatusQueuedForPicker {
			e.status = domain.PendingStatusJobCreated
		}
		e.updatedAt = now
		if len(e.waiting) == 0 {
			t.recordHistoryLocked(pendingID)
		}
	}
	if len(waiters) == 0 {
		delete(t.waitingByRecord, key)
	}
}

func (t *pendingTracker) finishResolve(row domain.PendingAdd, res pendingResolveResult, remaining bool) {
	if t == nil || row.ID <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.ensureEntryLocked(row.ID, row.Kind, row.CatalogID)
	for _, ref := range res.resources {
		if !slices.Contains(e.resources, ref) {
			e.resources = append(e.resources, ref)
		}
	}
	for _, jid := range res.jobIDs {
		if !slices.Contains(e.jobIDs, jid) {
			e.jobIDs = append(e.jobIDs, jid)
		}
	}
	e.errText = ""
	e.updatedAt = time.Now().UTC()
	if remaining {
		e.status = domain.PendingStatusResolving
		return
	}
	switch {
	case len(e.jobIDs) > 0:
		e.status = domain.PendingStatusJobCreated
		t.recordHistoryLocked(row.ID)
	case len(e.waiting) > 0:
		e.status = domain.PendingStatusQueuedForPicker
	default:
		e.status = domain.PendingStatusCompleted
		e.alreadyDownloaded = res.alreadyCount > 0 && res.pausedCount == 0
		t.recordHistoryLocked(row.ID)
	}
}

func (t *pendingTracker) markFailed(row domain.PendingAdd, errText string) {
	if t == nil || row.ID <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.ensureEntryLocked(row.ID, row.Kind, row.CatalogID)
	t.clearWatchesLocked(row.ID, e)
	e.status = domain.PendingStatusFailed
	e.errText = errText
	if e.errText == "" {
		e.errText = "pending add could not be resolved"
	}
	e.updatedAt = time.Now().UTC()
	t.recordHistoryLocked(row.ID)
}

func (t *pendingTracker) markRemoved(ids ...int64) {
	if t == nil || len(ids) == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now().UTC()
	for _, id := range ids {
		if id <= 0 {
			continue
		}
		e := t.ensureEntryLocked(id, "", "")
		t.clearWatchesLocked(id, e)
		e.status = domain.PendingStatusRemoved
		e.errText = ""
		e.updatedAt = now
		t.recordHistoryLocked(id)
	}
}

func (t *pendingTracker) snapshot(id int64) (domain.PendingAddStatus, map[recordKey]string, bool) {
	if t == nil || id <= 0 {
		return domain.PendingAddStatus{}, nil, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[id]
	if !ok {
		return domain.PendingAddStatus{}, nil, false
	}
	out := entryToStatus(id, e)
	var waiting map[recordKey]string
	if len(e.waiting) > 0 {
		waiting = make(map[recordKey]string, len(e.waiting))
		for k, v := range e.waiting {
			waiting[k] = v
		}
	}
	return out, waiting, true
}

func entryToStatus(id int64, e *pendingTrackEntry) domain.PendingAddStatus {
	out := domain.PendingAddStatus{
		PendingID:         id,
		Kind:              e.kind,
		CatalogID:         e.catalogID,
		Status:            e.status,
		AlreadyDownloaded: e.alreadyDownloaded,
		Error:             e.errText,
		UpdatedAt:         e.updatedAt,
	}
	if len(e.resources) > 0 {
		out.Resources = slices.Clone(e.resources)
		ref := e.resources[0]
		out.Resource = &ref
	}
	if len(e.jobIDs) > 0 {
		out.JobIDs = slices.Clone(e.jobIDs)
	}
	return out
}

func (t *pendingTracker) resolveWaitingResult(id int64, attachJobs []string, doneKeys, removedKeys, pausedKeys []recordKey) (domain.PendingAddStatus, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[id]
	if !ok {
		return domain.PendingAddStatus{}, false
	}
	now := time.Now().UTC()
	dropWait := func(key recordKey) {
		delete(e.waiting, key)
		if waiters := t.waitingByRecord[key]; waiters != nil {
			delete(waiters, id)
			if len(waiters) == 0 {
				delete(t.waitingByRecord, key)
			}
		}
	}
	for _, jid := range attachJobs {
		if jid != "" && !slices.Contains(e.jobIDs, jid) {
			e.jobIDs = append(e.jobIDs, jid)
		}
	}
	for _, k := range doneKeys {
		dropWait(k)
	}
	for _, k := range removedKeys {
		dropWait(k)
	}
	for _, k := range pausedKeys {
		dropWait(k)
	}
	if e.status == domain.PendingStatusQueuedForPicker {
		switch {
		case len(e.jobIDs) > 0:
			e.status = domain.PendingStatusJobCreated
			e.updatedAt = now
			t.recordHistoryLocked(id)
		case len(e.waiting) == 0:
			switch {
			case len(doneKeys) > 0:
				e.status = domain.PendingStatusCompleted
				e.alreadyDownloaded = true
			case len(removedKeys) > 0 && len(pausedKeys) == 0:
				e.status = domain.PendingStatusRemoved
			case len(pausedKeys) > 0:
				e.status = domain.PendingStatusFailed
				e.errText = "record is paused"
			default:
				e.status = domain.PendingStatusCompleted
			}
			e.updatedAt = now
			t.recordHistoryLocked(id)
		}
	}
	return entryToStatus(id, e), true
}

// GetPendingStatus returns the deterministic lifecycle status, resolved
// resources, and exact job_ids for pending add id. Returns db.ErrPendingNotFound
// when id exists neither in pending_adds nor in the manager's resolution tracker.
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

	out, waiting, ok := m.pendingTrack.snapshot(id)
	if !ok {
		return domain.PendingAddStatus{}, db.ErrPendingNotFound
	}
	if out.Status != domain.PendingStatusQueuedForPicker || len(waiting) == 0 {
		return out, nil
	}

	// Reconcile records still waiting on the picker in case a record was
	// paused, removed, already completed by an in-flight run, or already has a
	// newly active run.
	now := time.Now().UTC()
	var (
		attachJobs  []string
		doneKeys    []recordKey
		removedKeys []recordKey
		pausedKeys  []recordKey
	)
	for key, avoidJobID := range waiting {
		rec, rerr := m.recordStatus(ctx, key.kind, key.id)
		if errors.Is(rerr, db.ErrRecordNotFound) {
			removedKeys = append(removedKeys, key)
			continue
		}
		if rerr != nil {
			return domain.PendingAddStatus{}, rerr
		}
		activeID, found, aerr := m.store.ActiveRunID(ctx, key.kind, key.id)
		if aerr != nil {
			return domain.PendingAddStatus{}, aerr
		}
		if found && activeID != "" && activeID != avoidJobID {
			attachJobs = append(attachJobs, activeID)
			doneKeys = append(doneKeys, key)
			continue
		}
		if rec.paused {
			pausedKeys = append(pausedKeys, key)
			continue
		}
		if !found {
			needs, nerr := m.store.RecordNeedsRun(ctx, key.kind, key.id, now)
			if nerr != nil {
				return domain.PendingAddStatus{}, nerr
			}
			if !needs && rec.resolved && rec.state == domain.RecordComplete {
				doneKeys = append(doneKeys, key)
			}
		}
	}
	if len(attachJobs) > 0 || len(doneKeys) > 0 || len(removedKeys) > 0 || len(pausedKeys) > 0 {
		if updated, ok := m.pendingTrack.resolveWaitingResult(id, attachJobs, doneKeys, removedKeys, pausedKeys); ok {
			return updated, nil
		}
	}
	return out, nil
}
