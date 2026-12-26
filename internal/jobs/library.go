package jobs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
)

// RecordCleaner is an optional processor capability: it removes the resume
// checkpoints a record's runs leave for its next run, once the record has no
// remaining resumable slots or is deleted.
type RecordCleaner interface {
	CleanupRecordArtifacts(kind domain.ResourceKind, id string)
}

// RecordArtifactDetacher is an optional processor capability that atomically
// moves a record's deterministic resume directory to a unique trash path while
// the manager still holds coordMu, returning a cleanup closure that removes
// the detached directory lock-free after coordMu is released. Returning nil
// means no post-lock cleanup is needed (either nothing existed or a fallback
// removed it in place).
type RecordArtifactDetacher interface {
	DetachRecordArtifacts(kind domain.ResourceKind, id string) func()
}

// DeleteRecord removes a record from amdl: its tracks, slots, runs and
// resume checkpoints go, a tombstone stays, and its files are kept. Each
// deleted run is published as job_deleted, as Delete does. A record with a
// queued, running or finalizing run, or one whose hooks still run, is
// refused with db.ErrRunActive.
func (m *Manager) DeleteRecord(ctx context.Context, kind domain.ResourceKind, id string) error {
	tombstones, err := m.deleteRecordUnpublished(ctx, kind, id)
	if err != nil {
		return err
	}
	for _, ev := range tombstones {
		m.hub.Publish(ev)
	}
	m.recordChanged(ctx, kind, id)
	if m.hub != nil {
		m.hub.Invalidate(domain.StateUpgrades)
	}
	return nil
}

// deleteRecordUnpublished deletes one record and its runs and cleans up local
// scratch artifacts, returning the persisted tombstone events without waking
// overview SSE subscribers yet so bulk operations (ClearDownloads, ClearQueue)
// can publish the whole batch atomically at the end.
func (m *Manager) deleteRecordUnpublished(ctx context.Context, kind domain.ResourceKind, id string) ([]domain.Event, error) {
	return m.deleteRecordUnpublishedWithOptions(ctx, kind, id, db.DeleteRecordOptions{})
}

func (m *Manager) deleteRecordUnpublishedWithOptions(ctx context.Context, kind domain.ResourceKind, id string, opts db.DeleteRecordOptions) ([]domain.Event, error) {
	m.coordMu.Lock()
	runs, err := m.store.RecordRuns(ctx, kind, id)
	if err != nil {
		m.coordMu.Unlock()
		return nil, err
	}
	m.stateMu.Lock()
	for _, run := range runs {
		if m.cancels[run.ID] != nil || m.finalizing[run.ID] || m.hooks.Pending(run.ID) {
			m.stateMu.Unlock()
			m.coordMu.Unlock()
			return nil, db.ErrRunActive
		}
	}
	m.stateMu.Unlock()
	tombstones, err := m.store.DeleteRecordWithOptions(ctx, kind, id, time.Now().UTC(), opts)
	if err != nil {
		m.coordMu.Unlock()
		return nil, err
	}
	m.pendingTrack.onRecordDeleted(recordKey{kind, id})
	m.stateMu.Lock()
	delete(m.backoff, recordKey{kind, id})
	m.stateMu.Unlock()
	var cleanupRecord func()
	if detacher, ok := m.processor.(RecordArtifactDetacher); ok {
		cleanupRecord = detacher.DetachRecordArtifacts(kind, id)
	} else if cleaner, ok := m.processor.(RecordCleaner); ok {
		// Processors without atomic detach clean up under coordMu (with
		// stateMu released) so a concurrent re-add of the same record cannot
		// race with removal of its deterministic resume directory.
		cleaner.CleanupRecordArtifacts(kind, id)
	}
	m.coordMu.Unlock()
	if cleanupRecord != nil {
		cleanupRecord()
	}
	if cleaner, ok := m.processor.(ArtifactCleaner); ok {
		for _, run := range runs {
			cleaner.CleanupJobArtifacts(run)
		}
	}
	return tombstones, nil
}

// RecordDownload asks for a record's download now.
type RecordDownload struct {
	Kind domain.ResourceKind
	ID   string
	// Codec, when set, adds that quality as another slot of each track whose
	// main slot is done (of SongIDs, or of every track).
	Codec   string
	SongIDs []string
	// Now moves the run to the front of the run order (domain.PriorityNow).
	Now bool
}

// RecordDownloadResult is what DownloadRecord did: the record's queued or
// running run, or AlreadyDownloaded when it needs none. Both are empty when
// the record waits (a failed slot's retry, a full queue the picker drains).
type RecordDownloadResult struct {
	Job               *domain.Job
	AlreadyDownloaded bool
}

// DownloadRecord resumes a record and queues its run when it needs one,
// after adding the asked-for quality slots. An extra quality needs the main
// slot done (db.ErrMainNotDone) and a codec main does not hold
// (db.ErrQualityPresent); with several tracks, those errors return only when
// no track took the slot.
func (m *Manager) DownloadRecord(ctx context.Context, r RecordDownload) (RecordDownloadResult, error) {
	now := time.Now().UTC()
	if _, err := m.recordStatus(ctx, r.Kind, r.ID); err != nil {
		return RecordDownloadResult{}, err
	}
	defer m.recordChanged(ctx, r.Kind, r.ID)
	if r.Codec != "" {
		if err := m.requestSlots(ctx, r, now); err != nil {
			return RecordDownloadResult{}, err
		}
	}
	m.coordMu.Lock()
	if err := m.store.SetPaused(ctx, r.Kind, r.ID, false, now); err != nil {
		m.coordMu.Unlock()
		return RecordDownloadResult{}, err
	}
	if r.Codec == "" {
		if err := m.rearmLocked(ctx, r.Kind, r.ID, r.SongIDs, now); err != nil {
			m.coordMu.Unlock()
			return RecordDownloadResult{}, err
		}
	}
	outcome, job, err := m.afterAddLocked(ctx, r.Kind, r.ID, domain.TriggerManual, now)
	m.coordMu.Unlock()
	if err != nil {
		return RecordDownloadResult{}, err
	}
	switch outcome {
	case AddAlreadyDone:
		return RecordDownloadResult{AlreadyDownloaded: true}, nil
	case AddQueued, AddActive:
		if r.Now && job.Status == domain.JobQueued {
			if moved, err := m.DownloadNow(ctx, job.ID); err == nil {
				job = moved
			} else if !errors.Is(err, db.ErrJobNotQueued) {
				return RecordDownloadResult{}, err
			}
		}
		return RecordDownloadResult{Job: &job}, nil
	}
	return RecordDownloadResult{}, nil
}

// requestSlots adds the codec slot to the asked-for tracks of a record in one transaction.
func (m *Manager) requestSlots(ctx context.Context, r RecordDownload, now time.Time) error {
	return m.store.RequestSlots(ctx, r.Kind, r.ID, r.SongIDs, r.Codec, now)
}

// ResetSelection is a reset of every record a filter selects (POST
// /library/reset).
type ResetSelection struct {
	Kinds  []domain.ResourceKind
	Filter db.RecordFilter
	What   ResetWhat
	Slot   string
	Codecs []string
	States []domain.AudioState
}

// ResetSelectionResult counts the records ResetMany re-armed and those it
// skipped because a run of theirs was queued or running (or conflicted with an
// existing secondary quality slot).
type ResetSelectionResult struct {
	Reset           int `json:"reset"`
	SkippedActive   int `json:"skipped_active"`
	SkippedConflict int `json:"skipped_conflict,omitempty"`
}

// ResetMany resets every record a selection names, one at a time. A record
// with an active run is skipped and counted, not refused.
func (m *Manager) ResetMany(ctx context.Context, sel ResetSelection) (ResetSelectionResult, error) {
	var out ResetSelectionResult
	filter := sel.Filter
	filter.Limit, filter.Offset = 0, 0
	if filter.Now.IsZero() {
		filter.Now = time.Now().UTC()
	}
	var refs []domain.ResourceRef
	for _, kind := range sel.Kinds {
		if kind != domain.ResourceAlbum && kind != domain.ResourcePlaylist && kind != domain.ResourceMusicVideo {
			return out, fmt.Errorf("unknown record kind %q", kind)
		}
		ids, err := m.store.ListRecordIDs(ctx, kind, filter)
		if err != nil {
			return out, err
		}
		for _, id := range ids {
			refs = append(refs, domain.ResourceRef{Kind: kind, ID: id})
		}
	}
	var firstConflict error
	for _, ref := range refs {
		res, err := m.Reset(ctx, ResetRequest{Kind: ref.Kind, ID: ref.ID, What: sel.What, Slot: sel.Slot, Codecs: sel.Codecs, States: sel.States})
		switch {
		case errors.Is(err, db.ErrRunActive):
			out.SkippedActive++
		case errors.Is(err, db.ErrRecordNotFound):
			// Deleted since the list was read.
		case errors.Is(err, db.ErrQualityPresent):
			out.SkippedConflict++
			if firstConflict == nil {
				firstConflict = err
			}
			m.logger.Warn("skip record reset: main codec conflicts with existing secondary quality slot",
				"kind", ref.Kind, "id", ref.ID, "error", err)
		case err != nil:
			return out, err
		case res.Slots > 0 || res.Run != nil || sel.What == ResetAll || sel.What == ResetCovers:
			out.Reset++
		}
	}
	if out.Reset == 0 && out.SkippedActive == 0 && out.SkippedConflict > 0 {
		return out, firstConflict
	}
	return out, nil
}

// AudioStatesForFlags are the slot states an audio reset of records
// selected by flags re-arms: failed, given-up or missing slots for those
// flags, every state otherwise.
func AudioStatesForFlags(flags []db.RecordFlag) []domain.AudioState {
	var out []domain.AudioState
	for _, f := range flags {
		switch f {
		case db.FlagFailed:
			out = append(out, domain.AudioFailed, domain.AudioUnavailable)
		case db.FlagWaiting:
			out = append(out, domain.AudioFailed)
		case db.FlagGivenUp:
			out = append(out, domain.AudioGivenUp)
		case db.FlagMissing:
			out = append(out, domain.AudioMissing)
		default:
			return nil
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// DeletePending drops a pending add atomically with respect to in-flight
// resolver commits so a deleted pending add never creates records or jobs.
func (m *Manager) DeletePending(ctx context.Context, id int64) error {
	m.coordMu.Lock()
	defer m.coordMu.Unlock()
	if err := m.store.DeletePending(ctx, id); err != nil {
		return err
	}
	m.pendingTrack.markRemoved(id)
	return nil
}
