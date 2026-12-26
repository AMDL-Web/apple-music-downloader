package jobs

import (
	"container/list"
	"context"
	"errors"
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

type pendingRecordWatch struct {
	watchID    uint64
	avoidJobID string
	songID     string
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
	waiting          map[recordKey]pendingRecordWatch
	completedRecords int
	removedRecords   int
	pausedRecords    int
	// histElem points to this entry's node in pendingTracker.history when it is
	// in a terminal state, enabling O(1) deduplicated FIFO eviction.
	histElem *list.Element
}

type pendingTracker struct {
	mu              sync.Mutex
	entries         map[int64]*pendingTrackEntry
	waitingByRecord map[recordKey]map[int64]pendingRecordWatch
	nextWatchID     uint64
	history         *list.List
	maxHistory      int
}

func newPendingTracker() *pendingTracker {
	return &pendingTracker{
		entries:         map[int64]*pendingTrackEntry{},
		waitingByRecord: map[recordKey]map[int64]pendingRecordWatch{},
		history:         list.New(),
		maxHistory:      maxTrackedPendingHistory,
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

func (t *pendingTracker) removeFromHistoryLocked(e *pendingTrackEntry) {
	if e != nil && e.histElem != nil {
		t.history.Remove(e.histElem)
		e.histElem = nil
	}
}

func (t *pendingTracker) isTerminalLocked(e *pendingTrackEntry) bool {
	return e != nil &&
		e.status != domain.PendingStatusResolving &&
		e.status != domain.PendingStatusQueuedForPicker &&
		len(e.waiting) == 0
}

func (t *pendingTracker) recordHistoryLocked(id int64, e *pendingTrackEntry) {
	if !t.isTerminalLocked(e) {
		t.removeFromHistoryLocked(e)
		return
	}
	if e.histElem != nil {
		t.history.MoveToBack(e.histElem)
	} else {
		e.histElem = t.history.PushBack(id)
	}
	limit := t.maxHistory
	if limit <= 0 {
		limit = maxTrackedPendingHistory
	}
	for t.history.Len() > limit {
		front := t.history.Front()
		if front == nil {
			break
		}
		evictID := front.Value.(int64)
		t.history.Remove(front)
		if old := t.entries[evictID]; old != nil && old.histElem == front {
			old.histElem = nil
			t.clearWatchesLocked(evictID, old)
			delete(t.entries, evictID)
		}
	}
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

func (t *pendingTracker) isRemoved(id int64) bool {
	if t == nil || id <= 0 {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entries[id]
	return e != nil && e.status == domain.PendingStatusRemoved
}

func (t *pendingTracker) markPending(p domain.PendingAdd) {
	if t == nil || p.ID <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if existing := t.entries[p.ID]; existing != nil {
		switch existing.status {
		case domain.PendingStatusResolving:
			// Duplicate submit reusing the same in-flight pending_id while still
			// resolving must preserve already-recorded resources, job_ids, and
			// waiting watches so concurrent resolution never loses tracked items.
			if (existing.kind == "" || existing.kind == p.Kind) &&
				(existing.catalogID == "" || existing.catalogID == p.CatalogID) {
				if p.Kind != "" {
					existing.kind = p.Kind
				}
				if p.CatalogID != "" {
					existing.catalogID = p.CatalogID
				}
				existing.errText = ""
				existing.updatedAt = time.Now().UTC()
				t.removeFromHistoryLocked(existing)
				return
			}
		case domain.PendingStatusQueuedForPicker,
			domain.PendingStatusJobCreated,
			domain.PendingStatusCompleted,
			domain.PendingStatusRemoved:
			// Pending IDs are AUTOINCREMENT and rows are deleted before reaching
			// these states; never regress an already-progressed entry back to
			// resolving or wipe its recorded jobs/watches.
			return
		}
		t.clearWatchesLocked(p.ID, existing)
		t.removeFromHistoryLocked(existing)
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
		t.removeFromHistoryLocked(existing)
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

// watchRecord registers pendingID to receive the next newly created audio run
// for key (ignoring avoidJobID if non-empty, and assigning a monotonic watchID
// so deleting and recreating the record can never cross-bind).
// Caller holds Manager.coordMu.
func (t *pendingTracker) watchRecord(pendingID int64, key recordKey, avoidJobID, songID string) {
	if t == nil || pendingID <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.ensureEntryLocked(pendingID, "", "")
	if e.status == domain.PendingStatusRemoved {
		return
	}
	t.removeFromHistoryLocked(e)
	t.nextWatchID++
	w := pendingRecordWatch{
		watchID:    t.nextWatchID,
		avoidJobID: avoidJobID,
		songID:     songID,
	}
	if e.waiting == nil {
		e.waiting = map[recordKey]pendingRecordWatch{}
	}
	e.waiting[key] = w
	if t.waitingByRecord[key] == nil {
		t.waitingByRecord[key] = map[int64]pendingRecordWatch{}
	}
	t.waitingByRecord[key][pendingID] = w
	ref := domain.ResourceRef{Kind: key.kind, ID: key.id}
	if !slices.Contains(e.resources, ref) {
		e.resources = append(e.resources, ref)
	}
	e.updatedAt = time.Now().UTC()
}

// waitingKeys returns a snapshot of all record keys that currently have
// pending adds waiting for the picker.
func (t *pendingTracker) waitingKeys() []recordKey {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.waitingByRecord) == 0 {
		return nil
	}
	keys := make([]recordKey, 0, len(t.waitingByRecord))
	for k := range t.waitingByRecord {
		keys = append(keys, k)
	}
	return keys
}

// isAudioDownloadRun reports whether job is a normal audio download run rather
// than a covers/lyrics-only reset run.
func isAudioDownloadRun(job domain.Job) bool {
	plan, err := ParsePlan(job)
	if err != nil {
		return false
	}
	return plan.Scope == ScopeAudio
}

func jobMatchesPendingWatch(job domain.Job, w pendingRecordWatch) bool {
	if job.ID == "" || (w.avoidJobID != "" && job.ID == w.avoidJobID) {
		return false
	}
	plan, err := ParsePlan(job)
	if err != nil || plan.Scope != ScopeAudio {
		return false
	}
	if w.songID != "" {
		if len(plan.SongIDs) > 0 && !slices.Contains(plan.SongIDs, w.songID) {
			return false
		}
		if plan.Planned {
			matched := false
			for _, slot := range plan.Slots {
				if slot.SongID == w.songID && (slot.Slot == "" || slot.Slot == domain.SlotMain) {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
	}
	return true
}

// settleQueuedEntryLocked transitions a queued_for_picker entry to its final
// state once all waiting records have settled. While len(e.waiting) > 0, the
// entry MUST remain queued_for_picker (still exposing known job_ids).
func (t *pendingTracker) settleQueuedEntryLocked(id int64, e *pendingTrackEntry, now time.Time) {
	if e.status != domain.PendingStatusQueuedForPicker || len(e.waiting) > 0 {
		return
	}
	switch {
	case len(e.jobIDs) > 0:
		e.status = domain.PendingStatusJobCreated
	case e.completedRecords > 0:
		e.status = domain.PendingStatusCompleted
		e.alreadyDownloaded = true
	case e.removedRecords > 0 && e.pausedRecords == 0:
		e.status = domain.PendingStatusRemoved
		if e.errText == "" {
			e.errText = "target record was removed before a job was queued"
		}
	case e.pausedRecords > 0:
		e.status = domain.PendingStatusFailed
		if e.errText == "" {
			e.errText = "record is paused"
		}
	default:
		e.status = domain.PendingStatusCompleted
	}
	e.updatedAt = now
	t.recordHistoryLocked(id, e)
}

// onRecordJobCreated attaches a newly queued audio run for key to every
// matching pending add waiting on the picker for that record. Non-audio runs
// (such as ResetCovers / ResetLyrics) are ignored. Caller holds coordMu.
func (t *pendingTracker) onRecordJobCreated(key recordKey, job domain.Job) {
	if t == nil || job.ID == "" || !isAudioDownloadRun(job) {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	waiters := t.waitingByRecord[key]
	if len(waiters) == 0 {
		return
	}
	now := time.Now().UTC()
	for pendingID, w := range waiters {
		if !jobMatchesPendingWatch(job, w) {
			continue
		}
		e := t.entries[pendingID]
		if e == nil || e.status == domain.PendingStatusRemoved {
			delete(waiters, pendingID)
			continue
		}
		if cur, ok := e.waiting[key]; !ok || cur.watchID != w.watchID {
			delete(waiters, pendingID)
			continue
		}
		if !slices.Contains(e.jobIDs, job.ID) {
			e.jobIDs = append(e.jobIDs, job.ID)
		}
		delete(e.waiting, key)
		delete(waiters, pendingID)
		e.updatedAt = now
		// Only transition queued_for_picker -> job_created once ALL waiting
		// records for this pending add have been scheduled or settled.
		if e.status == domain.PendingStatusQueuedForPicker && len(e.waiting) == 0 {
			e.status = domain.PendingStatusJobCreated
			t.recordHistoryLocked(pendingID, e)
		}
	}
	if len(waiters) == 0 {
		delete(t.waitingByRecord, key)
	}
}

// onRecordDeleted detaches all watches on key without retaining per-key
// state so deleting and re-adding a record can never bind a new job to an old
// pending_id and repeated deletions never leak memory. Caller holds coordMu.
func (t *pendingTracker) onRecordDeleted(key recordKey) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	waiters := t.waitingByRecord[key]
	if len(waiters) == 0 {
		return
	}
	delete(t.waitingByRecord, key)
	now := time.Now().UTC()
	for pendingID := range waiters {
		e := t.entries[pendingID]
		if e == nil || e.status == domain.PendingStatusRemoved {
			continue
		}
		delete(e.waiting, key)
		e.removedRecords++
		e.updatedAt = now
		t.settleQueuedEntryLocked(pendingID, e, now)
	}
}

// onRecordPaused detaches watches on a paused record so ClearQueue / Pause
// does not leak waitingByRecord entries or leave waiters hanging.
func (t *pendingTracker) onRecordPaused(key recordKey) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	waiters := t.waitingByRecord[key]
	if len(waiters) == 0 {
		return
	}
	delete(t.waitingByRecord, key)
	now := time.Now().UTC()
	for pendingID := range waiters {
		e := t.entries[pendingID]
		if e == nil || e.status == domain.PendingStatusRemoved {
			continue
		}
		delete(e.waiting, key)
		e.pausedRecords++
		e.updatedAt = now
		t.settleQueuedEntryLocked(pendingID, e, now)
	}
}

func (t *pendingTracker) finishResolve(row domain.PendingAdd, res pendingResolveResult, remaining bool) {
	if t == nil || row.ID <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.ensureEntryLocked(row.ID, row.Kind, row.CatalogID)
	// Terminal monotonicity: once removed, a late resolve must never overwrite it.
	if e.status == domain.PendingStatusRemoved {
		t.clearWatchesLocked(row.ID, e)
		return
	}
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
	e.completedRecords += res.alreadyCount
	e.pausedRecords += res.pausedCount
	e.errText = ""
	e.updatedAt = time.Now().UTC()
	if remaining {
		e.status = domain.PendingStatusResolving
		t.removeFromHistoryLocked(e)
		return
	}
	// Check waiting BEFORE jobIDs so a partial artist batch (e.g. capacity=1
	// with 1 job created and 2 albums still waiting for picker) stays in
	// queued_for_picker until all associated records are scheduled or settled.
	switch {
	case len(e.waiting) > 0:
		e.status = domain.PendingStatusQueuedForPicker
		t.removeFromHistoryLocked(e)
	case len(e.jobIDs) > 0:
		e.status = domain.PendingStatusJobCreated
		t.recordHistoryLocked(row.ID, e)
	case e.completedRecords > 0 && e.pausedRecords == 0 && e.removedRecords == 0:
		e.status = domain.PendingStatusCompleted
		e.alreadyDownloaded = true
		t.recordHistoryLocked(row.ID, e)
	case e.removedRecords > 0 && e.pausedRecords == 0 && e.completedRecords == 0:
		e.status = domain.PendingStatusRemoved
		e.errText = "target record was removed before a job was queued"
		t.recordHistoryLocked(row.ID, e)
	case e.pausedRecords > 0 && e.completedRecords == 0:
		e.status = domain.PendingStatusFailed
		e.errText = "record is paused"
		t.recordHistoryLocked(row.ID, e)
	default:
		e.status = domain.PendingStatusCompleted
		e.alreadyDownloaded = e.completedRecords > 0
		t.recordHistoryLocked(row.ID, e)
	}
}

func (t *pendingTracker) markFailed(row domain.PendingAdd, errText string) {
	if t == nil || row.ID <= 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.ensureEntryLocked(row.ID, row.Kind, row.CatalogID)
	if e.status == domain.PendingStatusRemoved {
		t.clearWatchesLocked(row.ID, e)
		return
	}
	t.clearWatchesLocked(row.ID, e)
	e.status = domain.PendingStatusFailed
	e.errText = errText
	if e.errText == "" {
		e.errText = "pending add could not be resolved"
	}
	e.updatedAt = time.Now().UTC()
	t.recordHistoryLocked(row.ID, e)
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
		t.recordHistoryLocked(id, e)
	}
}

func (t *pendingTracker) snapshot(id int64) (domain.PendingAddStatus, map[recordKey]pendingRecordWatch, bool) {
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
	var waiting map[recordKey]pendingRecordWatch
	if len(e.waiting) > 0 {
		waiting = make(map[recordKey]pendingRecordWatch, len(e.waiting))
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

func (t *pendingTracker) resolveWaitingResult(id int64, attachByKey map[recordKey]string, doneKeys, removedKeys, pausedKeys []recordKey, expectedWatch map[recordKey]uint64) (domain.PendingAddStatus, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[id]
	if !ok {
		return domain.PendingAddStatus{}, false
	}
	if e.status == domain.PendingStatusRemoved {
		return entryToStatus(id, e), true
	}
	now := time.Now().UTC()
	matchesWatch := func(key recordKey) bool {
		w, stillWaiting := e.waiting[key]
		if !stillWaiting {
			return false
		}
		if wid, has := expectedWatch[key]; has && w.watchID != wid {
			return false
		}
		return true
	}
	dropWait := func(key recordKey) {
		delete(e.waiting, key)
		if waiters := t.waitingByRecord[key]; waiters != nil {
			delete(waiters, id)
			if len(waiters) == 0 {
				delete(t.waitingByRecord, key)
			}
		}
	}
	for key, jid := range attachByKey {
		if !matchesWatch(key) {
			continue
		}
		if jid != "" && !slices.Contains(e.jobIDs, jid) {
			e.jobIDs = append(e.jobIDs, jid)
		}
		dropWait(key)
	}
	for _, k := range doneKeys {
		if !matchesWatch(k) {
			continue
		}
		dropWait(k)
		e.completedRecords++
	}
	for _, k := range removedKeys {
		if !matchesWatch(k) {
			continue
		}
		dropWait(k)
		e.removedRecords++
	}
	for _, k := range pausedKeys {
		if !matchesWatch(k) {
			continue
		}
		dropWait(k)
		e.pausedRecords++
	}
	t.settleQueuedEntryLocked(id, e, now)
	return entryToStatus(id, e), true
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
	// newly active matching audio run.
	now := time.Now().UTC()
	var (
		attachByKey   = map[recordKey]string{}
		expectedWatch = map[recordKey]uint64{}
		doneKeys      []recordKey
		removedKeys   []recordKey
		pausedKeys    []recordKey
	)
	for key, w := range waiting {
		expectedWatch[key] = w.watchID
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
		if found && activeID != "" && activeID != w.avoidJobID {
			if job, jerr := m.store.GetJob(ctx, activeID); jerr == nil && jobMatchesPendingWatch(job, w) {
				attachByKey[key] = activeID
				continue
			}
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
				if w.songID != "" {
					marks, merr := m.store.SongMarks(ctx, []string{w.songID})
					if merr != nil {
						return domain.PendingAddStatus{}, merr
					}
					if mark, ok := marks[w.songID]; !ok || mark.ID != key.id {
						removedKeys = append(removedKeys, key)
						continue
					}
				}
				doneKeys = append(doneKeys, key)
			}
		}
	}
	if len(attachByKey) > 0 || len(doneKeys) > 0 || len(removedKeys) > 0 || len(pausedKeys) > 0 {
		if updated, ok := m.pendingTrack.resolveWaitingResult(id, attachByKey, doneKeys, removedKeys, pausedKeys, expectedWatch); ok {
			return updated, nil
		}
	}
	return out, nil
}
