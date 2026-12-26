package store

import (
	"slices"
	"sort"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/domain"
)

// queueMove is a move waiting for the backend's answer, and the order of
// the queued jobs the screen shows meanwhile.
type queueMove struct {
	gen   int
	order []string
}

// RunningJobs returns the currently running jobs in start order (oldest started
// first, newest started last), matching the console's run order so a queued
// job promoted to running stays in place at the bottom of the running block
// instead of leaping across other running jobs.
func (s *Store) RunningJobs() []*Job {
	if s.runningValid && s.runningVer == s.jobsVer {
		return s.runningCache
	}
	var out []*Job
	for _, j := range s.Jobs {
		if j.Status == domain.JobRunning {
			out = append(out, j)
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return startedBefore(out[a], out[b]) })
	s.runningVer, s.runningValid, s.runningCache = s.jobsVer, true, out
	return out
}

func startedBefore(a, b *Job) bool {
	sa, sb := startedAt(a), startedAt(b)
	if !sa.Equal(sb) {
		return sa.Before(sb)
	}
	if runsBefore(a, b) {
		return true
	}
	if runsBefore(b, a) {
		return false
	}
	return a.seq < b.seq
}

// Queued returns the queued jobs in the order workers take them: the
// lowest queue_order first. A move waiting for its answer already shows in
// its new place.
func (s *Store) Queued() []*Job {
	if s.queuedValid && s.queuedVer == s.jobsVer {
		return s.queuedCache
	}
	var out []*Job
	for _, j := range s.Jobs {
		if j.Status == domain.JobQueued {
			out = append(out, j)
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return runsBefore(out[a], out[b]) })
	m := s.move
	if m != nil {
		at := make(map[string]int, len(m.order))
		for i, id := range m.order {
			at[id] = i
		}
		// A job queued since the move goes after those it placed.
		sort.SliceStable(out, func(a, b int) bool {
			ia, oka := at[out[a].ID]
			ib, okb := at[out[b].ID]
			if oka && okb {
				return ia < ib
			}
			return oka && !okb
		})
	}
	s.queuedVer, s.queuedValid, s.queuedCache = s.jobsVer, true, out
	return out
}

// runsBefore orders queued jobs as the backend's workers take them: priority
// class first (PriorityNow < PriorityManual < PriorityAuto), then ascending
// queue_order; a job without a queue_order goes last within its priority.
func runsBefore(a, b *Job) bool {
	if a.Priority != b.Priority {
		return a.Priority < b.Priority
	}
	switch qa, qb := a.QueueOrder, b.QueueOrder; {
	case qa != nil && qb != nil && *qa != *qb:
		return *qa < *qb
	case (qa == nil) != (qb == nil):
		return qa != nil
	}
	return a.CreatedAt.Before(b.CreatedAt)
}

// MoveJob puts queued job id at place to among the other queued jobs, on
// screen at once, and asks the backend to: first, last, or before the job
// now at to. When the queue changed meanwhile (job_not_queued), the screen
// goes back to the backend's order.
func (s *Store) MoveJob(id string, to int) {
	queued := s.Queued()
	ids := make([]string, len(queued))
	for i, j := range queued {
		ids[i] = j.ID
	}
	from := slices.Index(ids, id)
	if from < 0 || s.client == nil {
		return
	}
	rest := slices.Delete(slices.Clone(ids), from, from+1)
	to = max(0, min(to, len(rest)))
	order := slices.Insert(slices.Clone(rest), to, id)
	if slices.Equal(order, ids) {
		return
	}
	var req domain.MoveRequest
	switch {
	case to == 0:
		req.To = "first"
	case to == len(rest):
		req.To = "last"
	default:
		req.Before = rest[to]
	}
	s.moveGen++
	s.move = &queueMove{gen: s.moveGen, order: order}
	s.markDirty(DirtyJobStatus)
	s.bumpJobs()
	var startedStateCursor int64
	if cur := s.byID[id]; cur != nil {
		startedStateCursor = cur.stateCursor
	}
	gen, c, ctx, epoch, startedSnapSeq := s.moveGen, s.client, s.ctx, s.dbEpoch, s.snapshotSeq
	go func() {
		j, err := c.Move(ctx, id, req)
		s.postEpoch(ctx, epoch, func() { s.applyMove(gen, startedSnapSeq, startedStateCursor, j, err) })
	}()
}

func (s *Store) applyMove(gen int, startedSnapSeq uint64, startedStateCursor int64, j domain.Job, err error) {
	// A later move keeps its order on screen until its own answer.
	if s.move != nil && s.move.gen == gen {
		s.move = nil
		s.markDirty(DirtyJobStatus)
		s.bumpJobs()
	}
	switch {
	case err == nil:
		if s.snapshotSeq > startedSnapSeq {
			return
		}
		if cur := s.byID[j.ID]; cur != nil && (cur.stateCursor > startedStateCursor || (!cur.UpdatedAt.IsZero() && !j.UpdatedAt.IsZero() && j.UpdatedAt.Before(cur.UpdatedAt))) {
			return
		}
		s.upsert(j)
	case client.ErrorCode(err) == "job_not_queued":
		s.setNotice(locales.StoreQueueChanged(), true)
		s.readQueue()
	default:
		s.setNotice(err.Error(), true)
	}
}

// readQueue reads the queued jobs again, as they stand on the backend.
func (s *Store) readQueue() {
	c, ctx, epoch, startedSnapSeq := s.client, s.ctx, s.dbEpoch, s.snapshotSeq
	if c == nil {
		return
	}
	go func() {
		l, err := c.Downloads(ctx, client.ListQuery{Status: []domain.JobStatus{domain.JobQueued}, Sort: "queue_order", Ascending: true, Limit: client.SnapshotLimit})
		s.postEpoch(ctx, epoch, func() {
			// A failed read leaves the order to the feed's next upserts.
			if err != nil || s.snapshotSeq > startedSnapSeq {
				return
			}
			if l.EventCursor > 0 && s.feedCursor > 0 && l.EventCursor < s.feedCursor {
				return
			}
			for _, dj := range l.Downloads {
				if cur := s.byID[dj.ID]; cur != nil {
					if l.EventCursor > 0 && cur.stateCursor > l.EventCursor {
						continue
					}
					if l.EventCursor == 0 && !cur.UpdatedAt.IsZero() && !dj.UpdatedAt.IsZero() && dj.UpdatedAt.Before(cur.UpdatedAt) {
						continue
					}
				}
				if j := s.upsert(dj); j != nil && l.EventCursor > j.stateCursor {
					j.stateCursor = l.EventCursor
				}
			}
		})
	}()
}
