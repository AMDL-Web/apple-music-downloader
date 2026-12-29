package jobs

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/hooks"
)

// ErrShutdown is the cancellation cause of a job interrupted because the
// process is stopping. Such a job is not cancelled: it stays running in the
// store with its items, checkpoints and media-user-token, emits no terminal
// event and fires no hook, and RecoverUnfinished resumes it on the next start.
// Only Manager.Shutdown sets this cause; cancelling the context passed to
// Start counts as a user cancel. Check it with
// errors.Is(context.Cause(ctx), ErrShutdown).
var ErrShutdown = errors.New("job manager is shutting down")

type Manager struct {
	store     *db.Store
	hub       *events.Hub
	processor Processor
	logger    *slog.Logger
	// Lock order: submitMu -> coordMu -> stateMu (never reverse).
	// coordMu serializes store-level transitions that must not interleave with
	// each other (claims, queued cancels, moves, deletes, record adds, resets,
	// recovery). stateMu is a leaf lock guarding pure in-memory fields
	// (cancels, finalizing, waiting, unclaimable, remaining, pausedSlots,
	// claimSeq, backoff, prefetchTried) and is never held across SQLite
	// queries, disk I/O, hub publication, or hook dispatch.
	coordMu  sync.Mutex
	stateMu  sync.Mutex
	submitMu sync.Mutex
	// cancels holds each running job's cancel; the cause says why it stopped
	// (context.Canceled, ErrPaused).
	cancels map[string]context.CancelCauseFunc
	// finalizing marks jobs whose terminal status is already persisted but
	// whose finalize sequence (terminal event + hook dispatch) has not finished
	// yet via Cancel's queued path. run()'s finalize window needs no entry here
	// because m.cancels holds the job until finalizeLogged returns. Delete
	// refuses jobs present in either map.
	finalizing map[string]bool
	workers    int
	// downloadWindow is sampled at claim time. remaining holds only active
	// audio runs that have finished planning, and pausedSlots counts planned
	// slots currently parked on non-transfer network waits (cover/lyrics),
	// both guarded by stateMu. claimSeq assigns each claimed run a strictly
	// increasing queue-order sequence so batch-submitted runs never tie on
	// CreatedAt in shared download pools.
	downloadWindow func() int
	remaining      map[string]int
	pausedSlots    map[string]int
	claimSeq       int64
	// capacity is how many submitted or retried jobs may wait for a worker
	// (queueCapacity; tests lower it).
	capacity    int
	hooks       *hooks.Dispatcher
	onCompleted func(domain.Job, []domain.JobItem)
	// active counts jobs currently in ProcessJob. It gates the post-job memory
	// scavenge so only the last-finishing job of a busy burst triggers it (see
	// run).
	active atomic.Int32
	// test hooks; nil in production.
	freeOSMemory      func()
	beforePickRecheck func()

	// waiting is the set of queued jobs, guarded by stateMu. The store holds
	// their run order; this set counts them for admission and QueueStats.
	waiting waitList
	// unclaimable holds queued jobs a worker failed to load or mark running,
	// guarded by stateMu. Workers pass over them until Cancel or Retry, or the
	// next start, so one bad row cannot stall the queue behind it. Such a job
	// stays queued and keeps its place in waiting (and its admission slot).
	unclaimable map[string]bool
	// wake tells the dispatcher that a job may have become claimable.
	wake signal
	// pickWake tells the picker a record may have work; resolveWake tells
	// the resolver a pending add may be resolvable; prefetchWake tells the
	// metadata prefetcher a queued job lacks display metadata.
	pickWake     signal
	resolveWake  signal
	prefetchWake signal
	// prefetchTried records queued job IDs whose metadata prefetch was already
	// attempted in this manager session, guarded by stateMu, so failing
	// lookups do not spin-retry before a worker claims the run.
	prefetchTried map[string]bool
	// backoff holds records the picker passes over after a failed run with no
	// slot to carry the failure, guarded by stateMu (noteRecordRunEnd).
	backoff map[recordKey]recordBackoff
	// deferredFront holds one outstanding front request per record, oldest
	// first. coordMu protects both the requests and their admission.
	deferredFront []frontRequest
	// check is the running or last disk check (StartCheck).
	check   checkState
	checkWG sync.WaitGroup

	// cfg reads the live config (SetConfig); nil means the defaults.
	cfg func() config.Config
	// catalog makes the resolver's catalog reads (SetCatalog), guarded by
	// catalogMu.
	catalogMu sync.Mutex
	catalog   Catalog
	// storefronts says which storefronts the accounts serve
	// (SetStorefronts), guarded by catalogMu.
	storefronts Storefronts

	// liveNotices holds transient WaitNotice entries for active items so REST
	// snapshots (GET /downloads/{id}) reflect the same slow/timeout reason the
	// SSE stream pushes without adding SQLite schema columns or write churn.
	liveNoticeMu sync.RWMutex
	liveNotices  map[string]liveWaitEntry

	// pendingTrack maps pending_id -> deterministic resolution status,
	// resources, and resulting job_ids across resolver and picker transitions.
	pendingTrack *pendingTracker

	// previewCache holds bounded in-memory authoritative Apple Music display
	// metadata from recent browse/search/lookup/recognize reads so new jobs
	// carry their cover and title at creation time with zero extra network I/O.
	previewCache jobPreviewCache

	// lifecycle makes worker shutdown observable. In particular, callers must
	// not close the store or processor dependencies until Shutdown/Wait says
	// every worker (including an in-flight ProcessJob) has returned.
	lifecycleMu   sync.Mutex
	started       bool
	startedAtomic atomic.Bool
	workerCancel  context.CancelCauseFunc
	workerDone    chan struct{}
	workerWG      sync.WaitGroup
}

func NewManager(store *db.Store, hub *events.Hub, processor Processor, workers int, logger *slog.Logger) *Manager {
	if workers <= 0 {
		workers = 1
	}
	return &Manager{
		store: store, hub: hub, processor: processor,
		logger: logger, cancels: map[string]context.CancelCauseFunc{}, finalizing: map[string]bool{}, workers: workers,
		capacity: queueCapacity, unclaimable: map[string]bool{}, workerDone: make(chan struct{}),
		backoff: map[recordKey]recordBackoff{}, liveNotices: map[string]liveWaitEntry{},
		prefetchTried: map[string]bool{}, pendingTrack: newPendingTracker(),
	}
}

type liveWaitEntry struct {
	jobID  string
	notice domain.WaitNotice
}

func (m *Manager) recordLiveNotice(item domain.JobItem) {
	if m == nil {
		return
	}
	active := !item.Finished() &&
		item.Status != domain.ItemFailed &&
		item.Status != domain.ItemCancelled &&
		item.Status != domain.ItemUnavailable
	m.liveNoticeMu.Lock()
	if active && item.WaitNotice != nil {
		if m.liveNotices == nil {
			m.liveNotices = map[string]liveWaitEntry{}
		}
		m.liveNotices[item.ID] = liveWaitEntry{jobID: item.JobID, notice: *item.WaitNotice}
	} else {
		delete(m.liveNotices, item.ID)
	}
	m.liveNoticeMu.Unlock()
}

func (m *Manager) clearJobLiveNotices(jobID string) {
	if m == nil || jobID == "" {
		return
	}
	m.liveNoticeMu.Lock()
	for id, entry := range m.liveNotices {
		if entry.jobID == jobID {
			delete(m.liveNotices, id)
		}
	}
	m.liveNoticeMu.Unlock()
}

// AttachLiveNotices overlays any active transient WaitNotice onto items read
// from the store so REST snapshots stay consistent with SSE item_progress.
func (m *Manager) AttachLiveNotices(items []domain.JobItem) {
	if m == nil || len(items) == 0 {
		return
	}
	m.liveNoticeMu.RLock()
	if len(m.liveNotices) == 0 {
		m.liveNoticeMu.RUnlock()
		return
	}
	for i := range items {
		if items[i].Finished() ||
			items[i].Status == domain.ItemFailed ||
			items[i].Status == domain.ItemCancelled ||
			items[i].Status == domain.ItemUnavailable {
			continue
		}
		if entry, ok := m.liveNotices[items[i].ID]; ok {
			cp := entry.notice
			items[i].WaitNotice = &cp
		}
	}
	m.liveNoticeMu.RUnlock()
}

// SetHooks wires the post-download hook dispatcher. Called after
// construction because the dispatcher's event recorder is Manager.Event
// itself. A nil dispatcher (the zero value, since hooks is unset until this
// is called) is a safe no-op — Dispatcher.Dispatch handles a nil receiver.
func (m *Manager) SetHooks(d *hooks.Dispatcher) {
	m.hooks = d
	d.OnIdle(m.wakeStreams)
	d.OnExec(func() {
		if m.hub != nil {
			m.hub.Invalidate(domain.StateHooks)
		}
	}, m.applyHookUpdates)
}

// SetOnCompleted installs an embedded host's delivery callback before Start.
// The callback must enqueue its work, not block the job worker on delivery.
func (m *Manager) SetOnCompleted(fn func(domain.Job, []domain.JobItem)) {
	m.onCompleted = fn
}

// wakeStreams tells the job's event streams that it may have nothing left
// to deliver: its worker or finalize sequence, or its last hook, has just
// ended. Their end depends on that state, which no event announces, so
// without the wake they would notice only at their next re-drain.
func (m *Manager) wakeStreams(jobID string) {
	if m.hub != nil {
		m.hub.Wake(jobID)
	}
}

// ListHooks returns the sanitized hook configuration snapshot used by
// Dispatch. Nil-safe for tests and deployments with no dispatcher configured.
func (m *Manager) ListHooks() hooks.Listing {
	if m == nil {
		return (*hooks.Dispatcher)(nil).List()
	}
	return m.hooks.List()
}

// HooksPending reports whether jobID has a post-download hook still running.
// A job's own terminal event is not the last event it will ever emit: hook
// dispatch is fire-and-forget and can keep recording hook_started/
// hook_succeeded/hook_failed events well after the job itself reached a
// terminal status, so callers deciding whether an event stream has anything
// left to deliver must check this too. Nil-safe (nil *Manager, unset hooks).
func (m *Manager) HooksPending(jobID string) bool {
	if m == nil {
		return false
	}
	return m.hooks.Pending(jobID)
}

// FinalizeInFlight reports whether jobID's finalize sequence (terminal event
// + hook dispatch) may still be in flight even though its status row already
// reads terminal. In that window hook dispatch has not necessarily
// incremented the dispatcher's pending count yet, so HooksPending alone can
// misreport that no more events will ever arrive. run()'s window is covered
// by the job's m.cancels entry (held until finalizeLogged returns, i.e.
// after dispatch); Cancel's queued path is covered by m.finalizing. Both
// marks are also held during the whole run, which is harmless to callers
// that gate on a terminal status first. Nil-safe like HooksPending.
func (m *Manager) FinalizeInFlight(jobID string) bool {
	if m == nil {
		return false
	}
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	return m.cancels[jobID] != nil || m.finalizing[jobID]
}

// HasActiveJobs reports whether the manager has any job actively running, or
// has not been started yet (in which case callers should inspect the store
// directly, e.g. in tests that seed running rows without starting workers).
func (m *Manager) HasActiveJobs() bool {
	if m == nil || !m.startedAtomic.Load() {
		return true
	}
	return m.active.Load() > 0
}

// Start runs the dispatcher, picker, resolver and prefetcher until Shutdown
// or until ctx ends. The dispatcher stays in workerWG while starting runs.
func (m *Manager) Start(ctx context.Context) {
	m.lifecycleMu.Lock()
	if m.started {
		m.lifecycleMu.Unlock()
		return
	}
	workerCtx, cancel := context.WithCancelCause(ctx)
	m.started = true
	m.startedAtomic.Store(true)
	m.workerCancel = cancel
	m.workerWG.Add(4)
	m.lifecycleMu.Unlock()

	go m.dispatch(workerCtx)
	go func() {
		defer m.workerWG.Done()
		m.picker(workerCtx, pickInterval)
	}()
	go func() {
		defer m.workerWG.Done()
		m.resolver(workerCtx, resolveInterval)
	}()
	go func() {
		defer m.workerWG.Done()
		m.prefetcher(workerCtx)
	}()
	go func() {
		m.workerWG.Wait()
		close(m.workerDone)
	}()
}

// Shutdown cancels all workers with the cause ErrShutdown and waits for
// in-flight jobs to return. Those jobs stay running in the store for
// RecoverUnfinished (see ErrShutdown). The supplied context bounds only the
// wait; worker cancellation remains in effect if the deadline expires, and a
// later Wait can still observe their eventual completion.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.lifecycleMu.Lock()
	started := m.started
	cancel := m.workerCancel
	m.lifecycleMu.Unlock()
	if started {
		cancel(ErrShutdown)
	}
	return m.Wait(ctx)
}

// Wait blocks until every worker and in-flight disk check has returned, or
// until ctx expires.
func (m *Manager) Wait(ctx context.Context) error {
	m.lifecycleMu.Lock()
	started := m.started
	done := m.workerDone
	m.lifecycleMu.Unlock()
	if started {
		select {
		case <-done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	checksDone := make(chan struct{})
	go func() {
		m.checkWG.Wait()
		close(checksDone)
	}()
	select {
	case <-checksDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
