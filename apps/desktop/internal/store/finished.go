package store

import (
	"sort"
	"time"

	"amdl/internal/domain"
)

// Finished returns the feed's completed downloads, the one that finished
// last first, each record once by its latest run: the queue shows it large
// while nothing downloads, and the ones before it as a row of covers.
func (s *Store) Finished() []*Job {
	if s.finishedValid && s.finishedVer == s.jobsVer {
		return s.finishedCache
	}
	var out []*Job
	for _, j := range s.Jobs {
		if j.Status == domain.JobCompleted {
			out = append(out, j)
		}
	}
	// The feed lists jobs by creation, so a job retried long after it was
	// added would otherwise sit far down.
	sort.SliceStable(out, func(a, b int) bool { return finishedAt(out[a]).After(finishedAt(out[b])) })
	kept := out[:0]
	if len(out) > 8 {
		seen := make(map[targetKey]struct{}, len(out))
		for _, j := range out {
			tk := j.targetKey()
			if _, ok := seen[tk]; ok {
				continue
			}
			seen[tk] = struct{}{}
			kept = append(kept, j)
		}
	} else {
	next:
		for _, j := range out {
			for _, k := range kept {
				if sameTarget(j, k) {
					continue next
				}
			}
			kept = append(kept, j)
		}
	}
	s.finishedVer, s.finishedValid, s.finishedCache = s.jobsVer, true, kept
	return kept
}

// sameTarget reports whether runs a and b download the same thing: one
// record, or, for runs of no record, the same run.
func sameTarget(a, b *Job) bool {
	if a.ResourceID != "" {
		return a.ResourceKind == b.ResourceKind && a.ResourceID == b.ResourceID
	}
	return a.ID == b.ID
}

// targetKey is a zero-allocation map key equivalent to Job.Target().
type targetKey struct {
	kind  domain.ResourceKind
	id    string
	isRun bool
}

func (j *Job) targetKey() targetKey {
	if j.ResourceID != "" {
		return targetKey{kind: j.ResourceKind, id: j.ResourceID}
	}
	return targetKey{id: j.ID, isRun: true}
}

// Target is what the run downloads: its record, or a station run itself,
// so the runs of one record notify once.
func (j *Job) Target() string {
	if j.ResourceID != "" {
		return string(j.ResourceKind) + ":" + j.ResourceID
	}
	return "run:" + j.ID
}

func finishedAt(j *Job) time.Time {
	if j.FinishedAt != nil {
		return *j.FinishedAt
	}
	return j.UpdatedAt
}

// WantTracks reads the tracks of j, which the feed lists without them,
// once: the latest download shows its quality, size and folder from them.
// Concurrency is bounded by tracksSem so fast scrolling never bursts hundreds
// of simultaneous GET /downloads/{id} requests.
func (s *Store) WantTracks(j *Job) {
	if len(j.Items) > 0 || s.tracksRead[j.ID] || s.client == nil {
		return
	}
	s.tracksRead[j.ID] = true
	id, c, ctx, epoch, sem := j.ID, s.client, s.ctx, s.dbEpoch, s.tracksSem
	go func() {
		if sem != nil {
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				return
			}
		}
		d, err := c.Download(ctx, id)
		s.postEpoch(ctx, epoch, func() {
			// The hero leaves its facts out rather than show an error.
			if err == nil && s.byID[id] != nil {
				s.applyDetail(id, d)
			}
		})
	}()
}
