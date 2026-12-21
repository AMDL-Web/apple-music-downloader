package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strconv"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
)

// downloadsFeed is the SSE overview feed: it pushes one DownloadFeedMessage
// per change to the GET /downloads list — download_upserted (the affected
// job's latest snapshot) as jobs are queued, start, progress and finish, and
// download_deleted as jobs are removed. A client first reads GET /downloads
// and resumes from its event_cursor (Last-Event-ID or ?cursor=).
func (s *Server) downloadsFeed(w http.ResponseWriter, r *http.Request) {
	cursor, err := streamCursor(r)
	if err != nil {
		writeCursorError(w, err)
		return
	}
	// Subscribe and snapshot control-plane state revisions atomically before
	// flushing headers or draining backlog so a milestone or invalidation
	// published in the subscribe-to-loop window is never absorbed and lost.
	wake, cancel, seenState := s.hub.SubscribeAllWithState()
	defer cancel()
	stream, err := startSSE(w)
	if err != nil {
		return
	}
	ticks, stop := newStreamTicks()
	defer stop()
	progressTicker := time.NewTicker(feedProgressInterval)
	defer progressTicker.Stop()
	ticks.progress = progressTicker.C
	ctx, end := s.streamContext(r)
	defer end()
	s.runDownloadsFeed(ctx, stream, int64(cursor), wake, seenState, ticks)
}

// feedProgressJobs bounds how many running jobs one progress tick reads; no
// more run at once than download.max_running_jobs allows.
const feedProgressJobs = 64

// runDownloadsFeed drives the overview feed loop. It drains milestone events
// newer than lastID into one message per affected job (deduped to the latest
// action and snapshot) on every wake and re-drain tick. A write error (client
// gone) ends the loop. The feed never ends on its own.
func (s *Server) runDownloadsFeed(ctx context.Context, sink sseSink, lastID int64, wake <-chan struct{}, seenState map[domain.StateDomain]uint64, ticks streamTicks) {
	writeWith := func(emit func(id, name string, data []byte) error, msg domain.DownloadFeedMessage) error {
		raw, err := json.Marshal(msg)
		if err != nil {
			return fmt.Errorf("encode feed message: %w", err)
		}
		return emit(strconv.FormatInt(msg.EventID, 10), msg.Type, raw)
	}
	write := func(msg domain.DownloadFeedMessage) error {
		return writeWith(sink.send, msg)
	}
	drain := func() error {
		for {
			events, err := s.store.ListMilestoneEventsAfterLimit(ctx, lastID, streamEventPageSize)
			if err != nil {
				return nil // keep the connection; the next wake or tick retries
			}
			if len(events) == 0 {
				return nil
			}
			counts, err := s.store.CountJobsByStatus(ctx, db.JobListFilter{})
			if err != nil {
				return nil // do not advance the cursor until counts can accompany the message
			}
			total := 0
			for _, count := range counts {
				total += count
			}
			statusCounts := makeJobStatusCounts(counts, total)
			type pendingMessage struct {
				eventID int64
				deleted bool
				// record is set for a record_changed event, keyed by its
				// record instead of a job.
				record *domain.RecordChange
			}
			// One upsert per job (or record) in this bounded page, carrying
			// its own highest milestone id rather than a page-wide cursor.
			latest := map[string]pendingMessage{}
			var order []string
			for _, ev := range events {
				key, msg := ev.JobID, pendingMessage{eventID: ev.ID, deleted: ev.Type == domain.EventJobDeleted}
				if ev.Type == domain.EventRecordChanged {
					var change domain.RecordChange
					if json.Unmarshal(ev.Payload, &change) != nil || change.ResourceID == "" ||
						(change.ResourceKind != domain.ResourceAlbum && change.ResourceKind != domain.ResourcePlaylist && change.ResourceKind != domain.ResourceMusicVideo) {
						continue
					}
					key, msg.record = "\x00"+string(change.ResourceKind)+"\x00"+change.ResourceID, &change
				}
				if _, seen := latest[key]; !seen {
					order = append(order, key)
				}
				if ev.ID > latest[key].eventID {
					latest[key] = msg
				}
			}
			// Send in ascending per-job cursor order so Last-Event-ID only moves
			// forward and a mid-page disconnect never skips a later message.
			sort.Slice(order, func(i, j int) bool { return latest[order[i]].eventID < latest[order[j]].eventID })
			var retryPage bool
			batchErr := sendSSEBatch(sink, func(emit func(id, name string, data []byte) error) error {
				for _, jobID := range order {
					pending := latest[jobID]
					if pending.record != nil {
						msg, err := s.recordMessage(ctx, pending.record.ResourceKind, pending.record.ResourceID, pending.eventID, statusCounts)
						if err != nil {
							retryPage = true
							return nil // as for a job snapshot: retry this page on the next wake
						}
						if err := writeWith(emit, msg); err != nil {
							return err
						}
						lastID = pending.eventID
						continue
					}
					if pending.deleted {
						if err := writeWith(emit, domain.DownloadFeedMessage{Type: "download_deleted", JobID: jobID, EventID: pending.eventID, StatusCounts: statusCounts}); err != nil {
							return err
						}
						lastID = pending.eventID
						continue
					}
					snap, err := s.jobSnapshot(ctx, jobID)
					if errors.Is(err, sql.ErrNoRows) {
						// The job is gone although its latest event here is not the
						// tombstone: the tombstone is in a later page, or an event was
						// filed after it (a motion artwork lookup racing the delete).
						// Say so now; a later tombstone repeats it, and clients apply
						// download_deleted idempotently.
						if err := writeWith(emit, domain.DownloadFeedMessage{Type: "download_deleted", JobID: jobID, EventID: pending.eventID, StatusCounts: statusCounts}); err != nil {
							return err
						}
						lastID = pending.eventID
						continue
					}
					if err != nil {
						// A transient store error must not advance the cursor past a
						// milestone that may never repeat (e.g. job_finished). Stop
						// this round; the next wake or tick retries the same page.
						retryPage = true
						return nil
					}
					if err := writeWith(emit, domain.DownloadFeedMessage{Type: "download_upserted", Job: snap, EventID: pending.eventID, StatusCounts: statusCounts}); err != nil {
						return err
					}
					if msg, ok := s.resourceMessage(ctx, snap, pending.eventID, statusCounts); ok {
						if err := writeWith(emit, msg); err != nil {
							return err
						}
					}
					lastID = pending.eventID
				}
				return nil
			})
			if batchErr != nil {
				return batchErr
			}
			if retryPage {
				return nil
			}
			if len(events) < streamEventPageSize {
				return nil
			}
		}
	}

	// pushProgress sends each running job whose progress moved since it was
	// last sent, at the cursor already reached: it is no event, so a client
	// resuming from it misses nothing.
	sent := map[string]float64{}
	pushProgress := func() error {
		if !s.manager.HasActiveJobs() && len(sent) == 0 {
			return nil
		}
		running, err := s.store.ListRunningJobs(ctx, feedProgressJobs)
		if err != nil {
			return nil // the next tick tries again
		}
		if len(running) == 0 {
			clear(sent)
			return nil
		}
		if s.fillProgress(ctx, running) != nil {
			return nil // the next tick tries again
		}
		live := make(map[string]bool, len(running))
		var moved []domain.Job
		for _, job := range running {
			live[job.ID] = true
			if last, ok := sent[job.ID]; !ok || last != *job.Progress {
				moved = append(moved, job)
			}
		}
		for id := range sent {
			if !live[id] {
				delete(sent, id)
			}
		}
		if len(moved) == 0 {
			return nil
		}
		counts, err := s.store.CountJobsByStatus(ctx, db.JobListFilter{})
		if err != nil {
			return nil
		}
		total := 0
		for _, count := range counts {
			total += count
		}
		statusCounts := makeJobStatusCounts(counts, total)
		return sendSSEBatch(sink, func(emit func(id, name string, data []byte) error) error {
			for i := range moved {
				job := moved[i]
				if err := writeWith(emit, domain.DownloadFeedMessage{Type: "download_upserted", Job: &job, EventID: lastID, StatusCounts: statusCounts}); err != nil {
					return err
				}
				sent[job.ID] = *job.Progress
			}
			return nil
		})
	}

	// pushCheck sends check_updated when the disk check moved since it was
	// last sent, at the cursor already reached, like pushProgress.
	var checkVersion uint64
	if _, v, ok := s.manager.CheckStatus(); ok {
		checkVersion = v
	}
	pushCheck := func() error {
		run, v, ok := s.manager.CheckStatus()
		if !ok || v == checkVersion {
			return nil
		}
		counts, err := s.store.CountJobsByStatus(ctx, db.JobListFilter{})
		if err != nil {
			return nil
		}
		total := 0
		for _, count := range counts {
			total += count
		}
		checkVersion = v
		return write(domain.DownloadFeedMessage{Type: "check_updated", Check: &run, EventID: lastID, StatusCounts: makeJobStatusCounts(counts, total)})
	}

	// seenState holds the control-plane domain revisions captured atomically
	// when SubscribeAllWithState registered this stream; only invalidations
	// occurring after subscribe are pushed.
	if seenState == nil {
		if s.hub != nil {
			seenState = s.hub.SnapshotState()
		} else {
			seenState = map[domain.StateDomain]uint64{}
		}
	}
	pushInvalidations := func() error {
		if s.hub == nil {
			return nil
		}
		changed := s.hub.ChangedState(seenState)
		if len(changed) == 0 {
			return nil
		}
		counts, err := s.store.CountJobsByStatus(ctx, db.JobListFilter{})
		if err != nil {
			return nil // retry on the next wake or redrain tick without advancing seenState
		}
		total := 0
		for _, count := range counts {
			total += count
		}
		statusCounts := makeJobStatusCounts(counts, total)
		return sendSSEBatch(sink, func(emit func(id, name string, data []byte) error) error {
			for i := range changed {
				inv := changed[i]
				if err := writeWith(emit, domain.DownloadFeedMessage{
					Type:         "state_invalidated",
					Invalidation: &inv,
					EventID:      lastID,
					StatusCounts: statusCounts,
				}); err != nil {
					return err
				}
				seenState[inv.Domain] = inv.Rev
			}
			return nil
		})
	}

	if err := drain(); err != nil {
		return
	}
	if err := pushInvalidations(); err != nil {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-wake:
			if !ok || drain() != nil || pushInvalidations() != nil {
				return
			}
		case <-ticks.redrain:
			if drain() != nil || pushInvalidations() != nil {
				return
			}
		case <-ticks.progress:
			if pushProgress() != nil || pushCheck() != nil {
				return
			}
		case <-ticks.keepalive:
			if sink.keepalive() != nil {
				return
			}
		}
	}
}

// resourceMessage is the resource_updated message that follows a record
// run's download_upserted: the record as GET /library/{kind} lists it. A
// station's run, or a record gone or unreadable, sends none.
func (s *Server) resourceMessage(ctx context.Context, job *domain.Job, eventID int64, counts domain.JobStatusCounts) (domain.DownloadFeedMessage, bool) {
	if job == nil || job.ResourceID == "" {
		return domain.DownloadFeedMessage{}, false
	}
	msg, err := s.recordMessage(ctx, job.ResourceKind, job.ResourceID, eventID, counts)
	if err != nil || msg.Type != "resource_updated" {
		return msg, false
	}
	return msg, true
}

// recordMessage is the message for a record's record_changed: resource_updated
// with the record as GET /library/{kind} lists it, or resource_deleted when
// it is gone.
func (s *Server) recordMessage(ctx context.Context, kind domain.ResourceKind, id string, eventID int64, counts domain.JobStatusCounts) (domain.DownloadFeedMessage, error) {
	msg := domain.DownloadFeedMessage{Type: "resource_updated", ResourceKind: kind, ResourceID: id, EventID: eventID, StatusCounts: counts}
	var err error
	switch kind {
	case domain.ResourceAlbum:
		var a domain.Album
		if a, err = s.store.GetAlbum(ctx, id); err == nil {
			msg.Resource = albumResource{Album: a}
		}
	case domain.ResourcePlaylist:
		var p domain.Playlist
		if p, err = s.store.GetPlaylist(ctx, id); err == nil {
			msg.Resource = playlistResource{Playlist: p}
		}
	case domain.ResourceMusicVideo:
		var mv domain.MusicVideo
		if mv, err = s.store.GetMusicVideo(ctx, id); err == nil {
			msg.Resource = musicVideoResource{MusicVideo: mv}
		}
	default:
		return msg, fmt.Errorf("unknown record kind %q", kind)
	}
	if errors.Is(err, db.ErrRecordNotFound) {
		msg.Type = "resource_deleted"
		return msg, nil
	}
	if err != nil {
		return msg, err
	}
	active, _, err := s.store.ActiveRunID(ctx, kind, id)
	if err != nil {
		return msg, err
	}
	activity, err := s.store.RecordActivity(ctx, kind, id)
	if err != nil {
		return msg, err
	}
	switch r := msg.Resource.(type) {
	case albumResource:
		r.ActiveJobID, r.ActivityAt = active, activity
		msg.Resource = r
	case playlistResource:
		r.ActiveJobID, r.ActivityAt = active, activity
		msg.Resource = r
	case musicVideoResource:
		r.ActiveJobID, r.ActivityAt = active, activity
		msg.Resource = r
	}
	return msg, nil
}
