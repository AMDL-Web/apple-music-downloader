package jobs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/ids"
	"amdl/internal/logging"
)

// recordKey names a record in the Manager's in-memory maps.
type recordKey struct {
	kind domain.ResourceKind
	id   string
}

// Storefronts is what the accounts say about storefronts
// (usertoken.Provider): whether an active account serves one, and the
// default account's.
type Storefronts interface {
	Serves(storefront string) bool
	DefaultRegion() string
}

// SetStorefronts wires the accounts' storefronts. Without it, no link pins
// its record and record runs show catalog.default_storefront.
func (m *Manager) SetStorefronts(s Storefronts) {
	m.catalogMu.Lock()
	m.storefronts = s
	m.catalogMu.Unlock()
}

func (m *Manager) accountStorefronts() Storefronts {
	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	return m.storefronts
}

// pinFor is the pin of a record a link of storefront adds: that storefront
// when an account serves it, else none (the default account's).
func (m *Manager) pinFor(storefront string) string {
	s := m.accountStorefronts()
	if s == nil || storefront == "" || !s.Serves(storefront) {
		return ""
	}
	return strings.ToLower(storefront)
}

// readStorefront is the storefront a record pinned to pin is read in: the
// pin, else the default account's, else catalog.default_storefront.
func (m *Manager) readStorefront(pin string) string {
	if pin != "" {
		return pin
	}
	if s := m.accountStorefronts(); s != nil {
		if region := s.DefaultRegion(); region != "" {
			return region
		}
	}
	return m.config().Catalog.DefaultStorefront
}

// recordRunURL is the input a record run shows: the record's catalog link in
// the storefront it is read in (readStorefront).
func (m *Manager) recordRunURL(kind domain.ResourceKind, id, pin string) string {
	return fmt.Sprintf("https://music.apple.com/%s/%s/%s", m.readStorefront(pin), kind, id)
}

// RecordPin is the record's pinned storefront, "" for the default account
// (jobs.RecordReporter).
func (m *Manager) RecordPin(ctx context.Context, kind domain.ResourceKind, id string) (string, error) {
	rec, err := m.recordStatus(ctx, kind, id)
	return rec.pin, err
}

// queueRecordRunLocked inserts a queued run for a record, unless it already
// has one, and admits it as submitOneOff admits a station: job_queued event
// and hook, wait list, worker wake. The run takes the record's priority class
// and overrides. It returns the run and whether it is new; an existing active
// run comes back with false. ErrQueueFull leaves the record to the picker.
// Caller holds coordMu.
func (m *Manager) queueRecordRunLocked(ctx context.Context, kind domain.ResourceKind, id string, trigger domain.RunTrigger, plan *Plan) (domain.Job, bool, error) {
	m.fillFrontLocked(ctx)
	return m.queueRecordRunAtLocked(ctx, kind, id, trigger, plan, nil)
}

func (m *Manager) queueRecordRunAtLocked(ctx context.Context, kind domain.ResourceKind, id string, trigger domain.RunTrigger, plan *Plan, frontOrder *int64) (domain.Job, bool, error) {
	key := recordKey{kind, id}
	if active, found, err := m.store.ActiveRunID(ctx, kind, id); err != nil {
		return domain.Job{}, false, err
	} else if found {
		job, err := m.store.GetJob(ctx, active)
		if err == nil && frontOrder != nil && job.Status == domain.JobQueued {
			if moved, events, perr := m.promoteLocked(ctx, job.ID); perr == nil {
				job = moved
				for _, ev := range events {
					m.hub.Publish(ev)
				}
			} else if !errors.Is(perr, db.ErrJobNotQueued) {
				return domain.Job{}, false, perr
			}
		}
		return job, false, err
	}
	m.stateMu.Lock()
	full := m.waiting.admitted() >= m.capacity
	m.stateMu.Unlock()
	if full {
		return domain.Job{}, false, ErrQueueFull
	}
	rec, err := m.recordStatus(ctx, kind, id)
	if err != nil {
		return domain.Job{}, false, err
	}
	now := time.Now().UTC()
	priority := rec.priority
	if frontOrder != nil {
		priority = domain.PriorityNow
	}
	job := domain.Job{
		ID: ids.NewID("job"), Input: m.recordRunURL(kind, id, rec.pin), Type: string(kind), Overrides: rec.overrides,
		Status: domain.JobQueued, QueueOrder: frontOrder, CreatedAt: now, UpdatedAt: now,
		ResourceKind: kind, ResourceID: id, Trigger: trigger, Priority: priority,
	}
	if rec.preview != nil {
		applyPreviewToJob(&job, *rec.preview)
	}
	if plan != nil {
		if job.Plan, err = encodePlan(*plan); err != nil {
			return domain.Job{}, false, err
		}
	}
	if err := m.store.CreateJob(ctx, job); err != nil {
		if errors.Is(err, db.ErrDuplicateActive) {
			active, found, findErr := m.store.ActiveRunID(ctx, kind, id)
			if findErr != nil || !found {
				return domain.Job{}, false, err
			}
			existing, getErr := m.store.GetJob(ctx, active)
			return existing, false, getErr
		}
		return domain.Job{}, false, err
	}
	// GetJob gives the queue_order the store assigned.
	if stored, err := m.store.GetJob(ctx, job.ID); err == nil {
		job = stored
	}
	m.admittedLocked(ctx, job)
	m.pendingTrack.onRecordJobCreated(key, job)
	return job, true, nil
}

// admittedLocked announces a run just inserted as queued: job_queued event
// and hook, wait list, worker wake. Caller holds coordMu (not stateMu), so a
// worker cannot claim the run before its job_queued event is persisted and
// its hook is dispatched.
func (m *Manager) admittedLocked(ctx context.Context, job domain.Job) {
	// Best effort once the row is committed: the run must still join the wait
	// list, or it would sit queued until restart.
	message := "job queued"
	stored, err := m.store.AddEvent(ctx, domain.Event{
		JobID:   job.ID,
		Type:    domain.EventJobQueued,
		Message: message,
		Payload: domain.MarshalEventPayload(job, map[string]any{"message": message}),
	})
	if err != nil {
		logging.FromContext(ctx, m.logger).Error("record job_queued event", "job_id", job.ID, "error", err)
	}
	m.stateMu.Lock()
	m.waiting.add(job.ID, false)
	m.stateMu.Unlock()
	if err == nil {
		m.hub.Publish(stored)
	}
	// Ordering between the job_queued hook and a later terminal hook is best
	// effort only: both are independent async deliveries. Skip hookRun DB
	// lookups when hooks are disabled or no entry subscribes to job_queued.
	if m.hooks.WouldDispatch(string(domain.EventJobQueued), job) {
		m.hooks.DispatchRun(string(domain.EventJobQueued), job, nil, m.hookRun(ctx, job, nil))
	}
	m.wake.broadcast()
	if job.Title == "" {
		m.prefetchWake.broadcast()
	}
}

// AddOutcome is what AddAlbums did with one album.
type AddOutcome string

const (
	// AddQueued: the add queued a run for the album.
	AddQueued AddOutcome = "queued"
	// AddActive: the album already had a queued or running run.
	AddActive AddOutcome = "active"
	// AddRecorded: the record is stored and needs no run now (paused, a
	// failed slot of an automatic add waiting for its retry), or the queue is
	// full and the picker queues it.
	AddRecorded AddOutcome = "recorded"
	// AddAlreadyDone: every wanted track of the resolved record is done.
	AddAlreadyDone AddOutcome = "already_downloaded"
	// AddTombstoned: the album was removed from amdl and the library monitor
	// does not add it back.
	AddTombstoned AddOutcome = "tombstoned"
)

// AddAlbums adds whole-album records from source, without a catalog read,
// and queues a run for each that needs one. A new record is pinned to
// storefront ("" for the default account). The library monitor
// (domain.SourceLibrarySync) skips albums removed from amdl and adds with the
// auto priority class; other sources clear a removal and add as manual. An
// error stops the batch: the albums before it keep their outcome.
func (m *Manager) AddAlbums(ctx context.Context, source domain.RecordSource, storefront string, albumIDs []string) (map[string]AddOutcome, error) {
	out := make(map[string]AddOutcome, len(albumIDs))
	priority, trigger := domain.PriorityManual, triggerFor(source)
	var tombstoned map[string]bool
	if source == domain.SourceLibrarySync {
		priority = domain.PriorityAuto
		var err error
		if tombstoned, err = m.store.Tombstoned(ctx, domain.ResourceAlbum, albumIDs); err != nil {
			return out, err
		}
	}
	for _, id := range albumIDs {
		if tombstoned[id] {
			out[id] = AddTombstoned
			continue
		}
		outcome, _, err := m.addAlbum(ctx, db.AlbumAdd{ID: id, WantedAll: true, Source: source, Priority: priority, Storefront: storefront}, trigger)
		if err != nil {
			return out, fmt.Errorf("add album %s: %w", id, err)
		}
		out[id] = outcome
	}
	return out, nil
}

// addAlbum stores an album add and queues its run when the record needs one.
// An add that wants more of the album than the record did while its run is
// running is AddRecorded, not AddActive: that run planned its slots before
// the add, and the picker queues a run for the new tracks once it ends. A
// queued audio run plans when it starts and takes them, so the add reports
// it as AddQueued.
func (m *Manager) addAlbum(ctx context.Context, add db.AlbumAdd, trigger domain.RunTrigger) (AddOutcome, domain.Job, error) {
	return m.addAlbumTrackedWithFront(ctx, add, trigger, 0, "", false)
}

func (m *Manager) addAlbumFront(ctx context.Context, add db.AlbumAdd, trigger domain.RunTrigger) (AddOutcome, domain.Job, error) {
	return m.addAlbumTrackedWithFront(ctx, add, trigger, 0, "", true)
}

func (m *Manager) addAlbumTracked(ctx context.Context, add db.AlbumAdd, trigger domain.RunTrigger, pendingID int64, watchSongID string) (AddOutcome, domain.Job, error) {
	return m.addAlbumTrackedWithFront(ctx, add, trigger, pendingID, watchSongID, false)
}

func (m *Manager) addAlbumTrackedWithFront(ctx context.Context, add db.AlbumAdd, trigger domain.RunTrigger, pendingID int64, watchSongID string, front bool) (AddOutcome, domain.Job, error) {
	if add.Now.IsZero() {
		add.Now = time.Now().UTC()
	}
	changed := false
	defer func() {
		if changed {
			m.recordChanged(ctx, domain.ResourceAlbum, add.ID)
		}
	}()
	m.coordMu.Lock()
	defer m.coordMu.Unlock()
	if pendingID > 0 {
		active, err := m.pendingStillActiveLocked(ctx, pendingID)
		if err != nil {
			return "", domain.Job{}, err
		}
		if !active {
			return "", domain.Job{}, errPendingRemoved
		}
	}
	before, err := m.store.GetAlbum(ctx, add.ID)
	if err != nil && !errors.Is(err, db.ErrRecordNotFound) {
		return "", domain.Job{}, err
	}
	if err == nil && trigger == domain.TriggerManual && !add.CreateOnly {
		reset := db.FileReset{Kind: domain.ResourceAlbum, ID: add.ID, SongIDs: add.SongIDs, Now: add.Now}
		if err := m.rearmForAddLocked(ctx, reset, before.TracksDone, before.Overrides, add.Overrides); err != nil {
			return "", domain.Job{}, err
		}
	}
	after, err := m.store.AddAlbum(ctx, add)
	if err != nil {
		return "", domain.Job{}, err
	}
	changed = true
	outcome, job, err := m.afterAddWithFrontLocked(ctx, domain.ResourceAlbum, add.ID, trigger, add.Now, front)
	widened := after.TracksWanted > before.TracksWanted || (after.WantedAll && !before.WantedAll)
	if err != nil {
		return outcome, job, err
	}
	if pendingID > 0 {
		return m.resolvePendingRecordOutcomeLocked(ctx, pendingID, recordKey{domain.ResourceAlbum, add.ID}, watchSongID, outcome, job, add.Now)
	}
	if outcome == AddActive && widened {
		if plan, perr := ParsePlan(job); perr == nil && plan.Scope == ScopeAudio && job.Status == domain.JobQueued {
			return AddQueued, job, nil
		}
		return AddRecorded, domain.Job{}, nil
	}
	return outcome, job, nil
}

// runningPlanCoversAlbumLocked checks all outstanding qualities by song
// and slot, including the main slots of newly wanted tracks.
func (m *Manager) runningPlanCoversAlbumLocked(ctx context.Context, albumID string, after domain.Album, plan Plan) bool {
	if after.ResolvedAt == nil {
		return false
	}
	slots, err := m.store.PendingSlots(ctx, domain.ResourceAlbum, albumID, "", time.Now().UTC())
	if err != nil {
		m.logger.Error("check pending album plan", "album_id", albumID, "error", err)
		return false
	}
	return coversRecord(plannedSlots(plan), slots)
}

// rearmLocked sets the failed, given-up and missing slots of a record the
// user asked to download again pending, as a retry does, so the add queues a
// run for them instead of leaving them to the retry schedule or to a reset.
// songIDs limits it to those tracks. A record with an active run is left as
// is: the add reports that run. Caller holds coordMu.
func (m *Manager) rearmLocked(ctx context.Context, kind domain.ResourceKind, id string, songIDs []string, now time.Time) error {
	rec, err := m.recordStatus(ctx, kind, id)
	if err != nil {
		return err
	}
	return m.rearmFilesLocked(ctx, db.FileReset{Kind: kind, ID: id, SongIDs: songIDs, Now: now}, rec.overrides, false)
}

// Check existing slots before the manual add resumes or widens the record.
// Match db.upsertRecord: a manual add replaces overrides until a main slot is done.
func (m *Manager) rearmForAddLocked(ctx context.Context, reset db.FileReset, tracksDone int, saved, requested *config.DownloadOverrides) error {
	if tracksDone == 0 {
		saved = requested
	}
	return m.rearmFilesLocked(ctx, reset, saved, false)
}

func (m *Manager) rearmFilesLocked(ctx context.Context, reset db.FileReset, overrides *config.DownloadOverrides, retryUnavailable bool) error {
	reset.States = []domain.AudioState{domain.AudioFailed, domain.AudioGivenUp, domain.AudioMissing}
	if retryUnavailable {
		// Check the whole retry in one transaction, including secondary slots
		// that would otherwise be reactivated after validating main.
		reset.States = append(reset.States, domain.AudioUnavailable)
		reset.SkipConflictingSecondary = true
	}

	// PendingSlots uses the run planner's wanted, listed and available tracks.
	// ResetFiles alone would also inspect historical slots of removed tracks.
	slots, err := m.store.PendingSlots(ctx, reset.Kind, reset.ID, "", reset.Now)
	if err != nil {
		return err
	}
	only := make(map[string]bool, len(reset.SongIDs))
	for _, id := range reset.SongIDs {
		only[id] = true
	}
	reset.SongIDs = nil
	seen := make(map[string]bool)
	for _, slot := range slots {
		if seen[slot.SongID] || (len(only) > 0 && !only[slot.SongID]) || !slices.Contains(reset.States, slot.State) {
			continue
		}
		seen[slot.SongID] = true
		reset.SongIDs = append(reset.SongIDs, slot.SongID)
	}
	if len(reset.SongIDs) == 0 {
		return nil // An empty filter would reset the whole record.
	}
	download := overrides.Apply(m.config()).Download
	reset.EffectivePriority = download.QualityPriority
	reset.CodecAlternative = &download.CodecAlternative
	_, err = m.store.ResetFiles(ctx, reset)
	if errors.Is(err, db.ErrRunActive) {
		return nil
	}
	return err
}

// afterAddLocked queues a run for a record just added when it needs one and
// is not paused. Caller holds coordMu.
func (m *Manager) afterAddLocked(ctx context.Context, kind domain.ResourceKind, id string, trigger domain.RunTrigger, now time.Time) (AddOutcome, domain.Job, error) {
	return m.afterAddWithFrontLocked(ctx, kind, id, trigger, now, false)
}

func (m *Manager) afterAddWithFrontLocked(ctx context.Context, kind domain.ResourceKind, id string, trigger domain.RunTrigger, now time.Time, front bool) (AddOutcome, domain.Job, error) {
	key := recordKey{kind, id}
	m.stateMu.Lock()
	delete(m.backoff, key)
	m.stateMu.Unlock()
	rec, err := m.recordStatus(ctx, kind, id)
	if err != nil {
		return "", domain.Job{}, err
	}
	if trigger == domain.TriggerManual {
		if rec.catalog, err = m.recatalogLocked(ctx, kind, id, rec.catalog, now); err != nil {
			return "", domain.Job{}, err
		}
	}
	if rec.paused || rec.catalog != domain.CatalogOK {
		m.forgetFrontLocked(key)
		return AddRecorded, domain.Job{}, nil
	}
	needs, err := m.store.RecordNeedsRun(ctx, kind, id, now)
	if err != nil {
		return "", domain.Job{}, err
	}
	if !needs {
		m.forgetFrontLocked(key)
		if active, found, err := m.store.ActiveRunID(ctx, kind, id); err != nil {
			return "", domain.Job{}, err
		} else if !found {
			if rec.resolved && rec.state == domain.RecordComplete {
				return AddAlreadyDone, domain.Job{}, nil
			}
			return AddRecorded, domain.Job{}, nil
		} else if job, err := m.store.GetJob(ctx, active); err == nil {
			if front && job.Status == domain.JobQueued {
				if moved, events, perr := m.promoteLocked(ctx, job.ID); perr == nil {
					job = moved
					for _, ev := range events {
						m.hub.Publish(ev)
					}
				} else if !errors.Is(perr, db.ErrJobNotQueued) {
					return "", domain.Job{}, perr
				}
			}
			return AddActive, job, nil
		}
		return AddRecorded, domain.Job{}, nil
	}
	var job domain.Job
	var created bool
	if front {
		order, orderErr := m.frontOrderLocked(ctx)
		if orderErr != nil {
			return "", domain.Job{}, orderErr
		}
		job, created, err = m.queueRecordRunAtLocked(ctx, kind, id, trigger, nil, &order)
		if err == nil || errors.Is(err, ErrQueueFull) {
			m.forgetFrontLocked(key)
		}
		if errors.Is(err, ErrQueueFull) {
			m.deferredFront = append(m.deferredFront, frontRequest{key: key, trigger: trigger, order: order})
		}
	} else {
		job, created, err = m.queueRecordRunLocked(ctx, kind, id, trigger, nil)
	}
	if errors.Is(err, ErrQueueFull) {
		m.pickWake.broadcast()
		return AddRecorded, domain.Job{}, nil
	}
	if err != nil {
		return "", domain.Job{}, err
	}
	if !created {
		return AddActive, job, nil
	}
	return AddQueued, job, nil
}

// recatalogLocked clears a record's not_in_storefront or gone mark when the
// user asks for it again: only a run's read can find it again, and the mark
// kept every run from starting. A run whose read still finds nothing marks
// it again. Caller holds coordMu.
func (m *Manager) recatalogLocked(ctx context.Context, kind domain.ResourceKind, id string, state domain.CatalogState, now time.Time) (domain.CatalogState, error) {
	if state == domain.CatalogOK {
		return state, nil
	}
	if err := m.store.SetCatalogState(ctx, kind, id, domain.CatalogOK, now); err != nil {
		return state, err
	}
	return domain.CatalogOK, nil
}

func triggerFor(source domain.RecordSource) domain.RunTrigger {
	switch source {
	case domain.SourceLibrarySync:
		return domain.TriggerLibrarySync
	case domain.SourceArtist:
		return domain.TriggerArtist
	case domain.SourceImport1x:
		return domain.TriggerImport1x
	}
	return domain.TriggerManual
}

// Pause stops a record: the picker no longer queues runs for it, and its
// active run is cancelled with the cause ErrPaused (its running slots go back
// to pending and its resume checkpoints stay). It returns once that run has
// ended, up to pauseWait, so a delete or reset right after is not refused.
// Pausing a paused record does nothing more.
func (m *Manager) Pause(ctx context.Context, kind domain.ResourceKind, id string) error {
	m.coordMu.Lock()
	if err := m.store.SetPaused(ctx, kind, id, true, time.Now().UTC()); err != nil {
		m.coordMu.Unlock()
		return err
	}
	m.forgetFrontLocked(recordKey{kind, id})
	active, found, err := m.store.ActiveRunID(ctx, kind, id)
	m.coordMu.Unlock()
	m.pendingTrack.onRecordPaused(recordKey{kind, id})
	defer m.recordChanged(ctx, kind, id)
	if err != nil || !found {
		return err
	}
	err = m.stopRun(ctx, active, ErrPaused)
	if errors.Is(err, ErrJobNotCancellable) {
		// The run finished between the lookup and the stop.
		return nil
	}
	if err != nil {
		return err
	}
	m.awaitRunEnd(ctx, active)
	return nil
}

// pauseWait bounds how long Pause waits for its run to wind down; a run
// slower than that still ends on its own.
const pauseWait = 10 * time.Second

// awaitRunEnd waits until run jobID has no worker, finalize sequence or
// hook left, up to pauseWait or ctx's end.
func (m *Manager) awaitRunEnd(ctx context.Context, jobID string) {
	deadline := time.NewTimer(pauseWait)
	defer deadline.Stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		m.stateMu.Lock()
		busy := m.cancels[jobID] != nil || m.finalizing[jobID] || m.hooks.Pending(jobID)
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

// Resume clears a record's paused flag and queues its run at the front of the
// pending queue (domain.PriorityNow) when it needs one, so the record a client
// reads back names that run (active_job_id); a full queue leaves it to the picker.
func (m *Manager) Resume(ctx context.Context, kind domain.ResourceKind, id string) error {
	now := time.Now().UTC()
	m.coordMu.Lock()
	if err := m.store.SetPaused(ctx, kind, id, false, now); err != nil {
		m.coordMu.Unlock()
		return err
	}
	_, _, err := m.afterAddWithFrontLocked(ctx, kind, id, domain.TriggerManual, now, true)
	m.coordMu.Unlock()
	m.recordChanged(ctx, kind, id)
	m.pickWake.broadcast()
	return err
}

// ResetWhat is what a reset re-arms.
type ResetWhat string

const (
	// ResetAll re-arms every slot, clears failures and the paused flag.
	ResetAll ResetWhat = "all"
	// ResetAudio re-downloads the selected slots; a done file is replaced at
	// its stored path once the new copy is complete.
	ResetAudio ResetWhat = "audio"
	// ResetLyrics refreshes the lyrics of the selected done slots.
	ResetLyrics ResetWhat = "lyrics"
	// ResetCovers rewrites the record's cover files.
	ResetCovers ResetWhat = "covers"
)

// ResetRequest selects what Reset re-arms in one record.
type ResetRequest struct {
	Kind domain.ResourceKind
	ID   string
	What ResetWhat
	// SongIDs limits the reset to these tracks; empty is every track.
	SongIDs []string
	// Slot limits an audio reset to one slot (domain.SlotMain or a codec).
	Slot string
	// Codecs, for an audio reset of main slots, becomes their codec order.
	Codecs []string
	// States limits an audio reset to slots in these states (missing for
	// "download missing"); empty is every state.
	States []domain.AudioState
	// ReplaceSlots, when non-nil, lists the "<song_id>:<slot>" keys whose
	// existing files the caller confirmed overwriting. Any resetting slot with
	// an existing file outside this set aborts with db.ErrOverwriteChanged
	// before any database write. Nil preserves legacy behavior.
	ReplaceSlots *[]string
}

// ResetResult is what Reset did.
type ResetResult struct {
	// Slots is how many slots went back to pending.
	Slots int64
	// Run is the queued run, nil when nothing needs one or the queue is full
	// (the picker queues it then).
	Run *domain.Job
}

// Reset re-arms slots of one record and queues a run with trigger reset.
// A record with a queued or running run is refused with db.ErrRunActive:
// pause it first, or the run would overwrite the reset with its own outcome.
func (m *Manager) Reset(ctx context.Context, r ResetRequest) (ResetResult, error) {
	res, err := m.reset(ctx, r)
	if err == nil {
		m.recordChanged(ctx, r.Kind, r.ID)
		if res.Slots > 0 && m.hub != nil {
			m.hub.Invalidate(domain.StateUpgrades)
		}
	}
	return res, err
}

func (m *Manager) reset(ctx context.Context, r ResetRequest) (ResetResult, error) {
	switch r.What {
	case ResetAll, ResetAudio, "", ResetLyrics, ResetCovers:
	default:
		return ResetResult{}, fmt.Errorf("unknown reset %q", r.What)
	}
	now := time.Now().UTC()
	m.coordMu.Lock()
	defer m.coordMu.Unlock()
	if _, found, err := m.store.ActiveRunID(ctx, r.Kind, r.ID); err != nil {
		return ResetResult{}, err
	} else if found {
		return ResetResult{}, db.ErrRunActive
	}
	rec, err := m.recordStatus(ctx, r.Kind, r.ID)
	if err != nil {
		return ResetResult{}, err
	}
	var result ResetResult
	var plan *Plan
	switch r.What {
	case ResetAll, ResetAudio, "":
		effCfg := rec.overrides.Apply(m.config())
		codecAlt := effCfg.Download.CodecAlternative
		reset := db.FileReset{
			Kind:              r.Kind,
			ID:                r.ID,
			SongIDs:           r.SongIDs,
			EffectivePriority: effCfg.Download.QualityPriority,
			CodecAlternative:  &codecAlt,
			ReplaceSlots:      r.ReplaceSlots,
			Now:               now,
		}
		if r.What == ResetAudio {
			reset.Slot, reset.QualityPriority, reset.States = r.Slot, r.Codecs, r.States
		}
		if reset.Slot == "" && len(reset.QualityPriority) == 0 {
			reset.SkipConflictingSecondary = true
		}
		resetRes, err := m.store.ResetFilesDetail(ctx, reset)
		if err != nil {
			return ResetResult{}, err
		}
		result.Slots = resetRes.Slots
		allowReplace := r.What == ResetAll || len(reset.States) == 0 || slices.Contains(reset.States, domain.AudioDone)
		if allowReplace && len(resetRes.ReplaceSlots) > 0 {
			plan = &Plan{Replace: true, ReplaceSlots: resetRes.ReplaceSlots}
		}
		if r.What == ResetAll {
			if err := m.store.SetCoverStates(ctx, r.Kind, r.ID, domain.CoverPending, domain.CoverPending, now); err != nil {
				return ResetResult{}, err
			}
			if err := m.store.SetPaused(ctx, r.Kind, r.ID, false, now); err != nil {
				return ResetResult{}, err
			}
			rec.paused = false
		}
	case ResetLyrics:
		plan = &Plan{Scope: ScopeLyrics, SongIDs: r.SongIDs}
	case ResetCovers:
		if err := m.store.SetCoverStates(ctx, r.Kind, r.ID, domain.CoverPending, domain.CoverPending, now); err != nil {
			return ResetResult{}, err
		}
		plan = &Plan{Scope: ScopeCovers, SongIDs: r.SongIDs}
	}
	m.stateMu.Lock()
	delete(m.backoff, recordKey{r.Kind, r.ID})
	m.stateMu.Unlock()
	if _, err := m.recatalogLocked(ctx, r.Kind, r.ID, rec.catalog, now); err != nil {
		return result, err
	}
	if rec.paused {
		return result, nil
	}
	if plan == nil || plan.Scope == ScopeAudio {
		needs, err := m.store.RecordNeedsRun(ctx, r.Kind, r.ID, now)
		if err != nil || !needs {
			return result, err
		}
	} else if plan.Scope == ScopeLyrics {
		slots, err := m.doneSlots(ctx, r.Kind, r.ID, plan.SongIDs)
		if err != nil || len(slots) == 0 {
			return result, err
		}
	}
	job, _, err := m.queueRecordRunLocked(ctx, r.Kind, r.ID, domain.TriggerReset, plan)
	if errors.Is(err, ErrQueueFull) && (plan == nil || plan.Scope == ScopeAudio) {
		m.pickWake.broadcast()
		return result, nil
	}
	if err != nil {
		return result, err
	}
	result.Run = &job
	return result, nil
}

// DownloadNow moves a queued run to the front of the run order with the
// highest priority class (domain.PriorityNow).
func (m *Manager) DownloadNow(ctx context.Context, jobID string) (domain.Job, error) {
	m.coordMu.Lock()
	moved, events, err := m.promoteLocked(ctx, jobID)
	m.coordMu.Unlock()
	if err != nil {
		return domain.Job{}, err
	}
	for _, ev := range events {
		m.hub.Publish(ev)
	}
	return moved, nil
}

// config returns the live config, or the defaults when SetConfig was not
// called (tests).
// recordChanged tells the overview feed that a record changed outside its
// runs (domain.EventRecordChanged). The change itself is already stored, so
// a failed write is logged, not returned. Call it without coordMu or stateMu held.
func (m *Manager) recordChanged(ctx context.Context, kind domain.ResourceKind, id string) {
	ev, err := m.store.AddRecordChange(context.WithoutCancel(ctx), kind, id)
	if err != nil {
		logging.FromContext(ctx, m.logger).Warn("record a record change for the feed", "kind", kind, "id", id, "error", err)
		return
	}
	if m.hub != nil {
		m.hub.Publish(ev)
	}
}

// recordsChanged records record_changed events for all refs in one transaction
// and publishes them to the hub. Call it without coordMu or stateMu held.
func (m *Manager) recordsChanged(ctx context.Context, refs []domain.ResourceRef) {
	if len(refs) == 0 {
		return
	}
	events, err := m.store.AddRecordChanges(context.WithoutCancel(ctx), refs)
	if err != nil {
		logging.FromContext(ctx, m.logger).Warn("record batch record changes for the feed", "count", len(refs), "error", err)
		return
	}
	if m.hub != nil {
		for _, ev := range events {
			m.hub.Publish(ev)
		}
	}
}

func (m *Manager) config() config.Config {
	if m.cfg == nil {
		return config.Default()
	}
	return m.cfg()
}

// SetConfig wires the live config the Manager reads give_up_after_runs,
// max_attempts, downloads_dir and the default storefront from.
func (m *Manager) SetConfig(get func() config.Config) { m.cfg = get }
