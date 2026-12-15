package store

import (
	"amdl/internal/client"
	"amdl/internal/domain"
)

// BatchSummary summarizes the jobs that reached a terminal completed or failed
// state during one busy queue period before the queue became idle.
type BatchSummary struct {
	CompletedJobs    int
	FailedJobs       int
	TracksDownloaded int
	Bytes            int64
	// SingleJob is set when exactly one job completed or failed in the batch
	// (CompletedJobs + FailedJobs == 1), preserving single-job notification
	// details and click-to-detail navigation.
	SingleJob *Job
}

type batchOutcome struct {
	job    *Job
	status domain.JobStatus
	tracks int
	bytes  int64
}

// notifyBatch accumulates completed and failed runs observed during one busy
// queue period and emits one summary once the queue becomes idle.
type notifyBatch struct {
	active   map[string]struct{}
	outcomes map[string]batchOutcome
	partial  bool
}

func downloadedTracks(j *Job) int {
	if j.Status == domain.JobFailed {
		// Failed jobs may still have saved some tracks before failing; count
		// only completed items rather than TotalItems.
		return max(0, j.CompletedItems)
	}
	if d := j.Done(); d > 0 {
		return d
	}
	if j.TotalItems > 0 {
		return j.TotalItems
	}
	return 0
}

func (b *notifyBatch) observe(j *Job, notified map[string]domain.JobStatus, fromDetail bool) {
	prev, seen := notified[j.ID]
	if !client.Terminal(j.Status) {
		if seen {
			delete(notified, j.ID) // a retry starts a new run
		}
		delete(b.outcomes, j.ID)
		if b.active == nil {
			b.active = make(map[string]struct{})
		}
		b.active[j.ID] = struct{}{}
		return
	}

	_, wasActive := b.active[j.ID]
	delete(b.active, j.ID)

	if seen && prev == j.Status {
		// Refresh an already-recorded outcome in the current pending batch if
		// a later event/snapshot carries fuller track or byte counts.
		if cur, ok := b.outcomes[j.ID]; ok {
			cur.job = j
			if tr := downloadedTracks(j); tr > cur.tracks {
				cur.tracks = tr
			}
			if bytes := j.Bytes(); bytes > cur.bytes {
				cur.bytes = bytes
			}
			b.outcomes[j.ID] = cur
		}
		return
	}

	notified[j.ID] = j.Status
	if fromDetail && !wasActive && !b.partial {
		// Opening a historical job detail outside the initial snapshot page
		// must not trigger a new completion notification.
		return
	}
	if j.Status != domain.JobCompleted && j.Status != domain.JobFailed {
		return
	}
	if b.outcomes == nil {
		b.outcomes = make(map[string]batchOutcome)
	}
	b.outcomes[j.ID] = batchOutcome{
		job:    j,
		status: j.Status,
		tracks: downloadedTracks(j),
		bytes:  j.Bytes(),
	}
}

func (b *notifyBatch) remove(id string) {
	delete(b.active, id)
}

func (b *notifyBatch) syncPartial(activeCount int) {
	if activeCount > len(b.active) {
		b.partial = true
	} else if activeCount == 0 {
		b.partial = false
	}
}

func (b *notifyBatch) snapshot(jobs map[string]*Job, activeCount int, notified map[string]domain.JobStatus) {
	// Capture active runs that finished while disconnected before marking the
	// snapshot's historical terminal jobs as already notified.
	for id := range b.active {
		j := jobs[id]
		if j == nil {
			delete(b.active, id)
			continue
		}
		if client.Terminal(j.Status) {
			b.observe(j, notified, false)
		}
	}
	for _, j := range jobs {
		if !client.Terminal(j.Status) {
			b.observe(j, notified, false)
		} else {
			notified[j.ID] = j.Status
		}
	}
	b.partial = activeCount > len(b.active)
}

func (b *notifyBatch) takeIfIdle(activeCount int) (BatchSummary, bool) {
	if len(b.active) > 0 || (b.partial && activeCount > 0) {
		return BatchSummary{}, false
	}
	if len(b.outcomes) == 0 {
		*b = notifyBatch{}
		return BatchSummary{}, false
	}
	var sum BatchSummary
	var only *Job
	for _, o := range b.outcomes {
		only = o.job
		switch o.status {
		case domain.JobCompleted:
			sum.CompletedJobs++
			sum.TracksDownloaded += o.tracks
			sum.Bytes += o.bytes
		case domain.JobFailed:
			sum.FailedJobs++
			sum.TracksDownloaded += o.tracks
			sum.Bytes += o.bytes
		}
	}
	if sum.CompletedJobs+sum.FailedJobs == 1 {
		sum.SingleJob = only
	}
	*b = notifyBatch{}
	return sum, true
}
