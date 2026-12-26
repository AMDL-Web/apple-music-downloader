package store

import (
	"amdl/internal/client"
	"amdl/internal/domain"
)

// A batch spans one busy period, even when the sidebar is closed. Only
// runs observed in the queue can contribute a completion, never history
// fetched on startup or when opening a record.
type downloadBatch struct {
	active  map[string]*Job
	doneIDs map[string]bool // jobID -> non-album (mixed)
	last    [2]string
	partial bool
}

func (b *downloadBatch) observe(j *Job) {
	if TabActive.Matches(j) {
		if b.active == nil {
			b.active = make(map[string]*Job)
		}
		b.active[j.ID] = j
		return
	}
	if b.active[j.ID] == nil {
		return
	}
	if j.Status == domain.JobCompleted {
		if b.doneIDs == nil {
			b.doneIDs = make(map[string]bool)
		}
		b.doneIDs[j.ID] = j.Type != "album"
		b.last = [2]string{j.ID, b.last[0]}
	}
	delete(b.active, j.ID)
}

func (b *downloadBatch) forget(id string) {
	delete(b.active, id)
	delete(b.doneIDs, id)
	if b.last[0] == id {
		b.last[0], b.last[1] = b.last[1], ""
	} else if b.last[1] == id {
		b.last[1] = ""
	}
}

func (b *downloadBatch) clearDone() {
	clear(b.doneIDs)
	b.last = [2]string{}
}

func (b *downloadBatch) doneCount() int {
	return len(b.doneIDs)
}

func (b *downloadBatch) hasMixedDone() bool {
	for _, nonAlbum := range b.doneIDs {
		if nonAlbum {
			return true
		}
	}
	return false
}

func (b *downloadBatch) resetIfIdle(activeCount int) {
	// An empty page need not mean an empty queue. For complete snapshots
	// trust the tracked rows: the detail stream may be ahead of the counts.
	if len(b.active) == 0 && (!b.partial || activeCount == 0) {
		*b = downloadBatch{}
	}
}

// A reconnect replaces all rows together. An overlapping active run or
// a still-busy partial queue bridges snapshots regardless of row order.
func (b *downloadBatch) snapshot(jobs map[string]*Job, activeCount int) {
	for id := range b.active {
		if j := jobs[id]; j != nil {
			b.observe(j)
		} else {
			delete(b.active, id)
		}
	}
	b.resetIfIdle(activeCount)
	// When the snapshot fits inside one feed page, drop any completed job IDs
	// that were removed from history while disconnected.
	if len(jobs) < client.SnapshotLimit {
		for id := range b.doneIDs {
			if jobs[id] == nil {
				delete(b.doneIDs, id)
			}
		}
		for i := range b.last {
			if b.last[i] != "" && jobs[b.last[i]] == nil {
				b.last[i] = ""
			}
		}
	}
	for _, j := range jobs {
		if TabActive.Matches(j) {
			b.observe(j)
		}
	}
	b.partial = activeCount > len(b.active)
}

// Batch is the sidebar's queue-wide reading. Each run carries one share:
// queued albums do not yet have a track count. Failed or removed runs
// leave the batch rather than being reported as successful downloads.
type Batch struct {
	Running, Queued, Completed int
	Mixed                      bool
	Covers                     [3]*Job
}

func (b Batch) Total() int { return b.Running + b.Queued + b.Completed }

// BatchProgress reads only active runs on track ticks, not the history.
func (s *Store) BatchProgress() float64 {
	active := s.batchSize()
	if active == 0 {
		return 0
	}
	done := s.batch.doneCount()
	sum := float64(done)
	for _, j := range s.batch.active {
		if j.Status == domain.JobRunning {
			sum += j.Progress
		}
	}
	return sum / float64(done+active)
}

func (s *Store) batchSize() int {
	if s.batch.partial {
		return max(len(s.batch.active), s.Count(TabActive))
	}
	return len(s.batch.active)
}

// Batch prefers running covers, then queued and recently completed covers.
// Use the store's stable order, not the order in which progress arrives.
func (s *Store) Batch() Batch {
	b := Batch{Completed: s.batch.doneCount(), Mixed: s.batch.hasMixedDone()}
	var queued [3]*Job
	for _, j := range s.Jobs {
		switch j.Status {
		case domain.JobRunning:
			if b.Running < len(b.Covers) {
				b.Covers[b.Running] = j
			}
			b.Running++
		case domain.JobQueued:
			if b.Queued < len(queued) {
				queued[b.Queued] = j
			}
			b.Queued++
		default:
			continue
		}
		b.Mixed = b.Mixed || j.Type != "album"
	}
	n := min(b.Running, len(b.Covers))
	n += copy(b.Covers[n:], queued[:min(b.Queued, len(queued))])
	for _, id := range s.batch.last {
		if n < len(b.Covers) && s.byID[id] != nil {
			b.Covers[n] = s.byID[id]
			n++
		}
	}
	// A feed snapshot is paginated. Count unseen runs too, but don't
	// assume they are albums or guess their progress.
	if s.batchSize() > b.Running+b.Queued {
		b.Running, b.Queued, b.Mixed = s.Counts.Running, s.Counts.Queued, true
	}
	return b
}
