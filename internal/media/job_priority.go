package media

import (
	"context"
	"sync"

	"amdl/internal/limits"
)

const maxTailPromoteTracks = 4

// tailPromoteThreshold returns the maximum remaining unstarted track count at
// which an already-started multi-track job enters the finishing-tail priority
// band (up to 25% of the album, capped at 4 tracks, min 1 for 2+ tracks).
func tailPromoteThreshold(total int) int {
	if total <= 1 {
		return 0
	}
	return min(maxTailPromoteTracks, max(1, total/4))
}

type transferStartedKey struct{}

// noteTransferStarted notifies the enclosing job's completion-affinity tracker
// that the current track has acquired a transfer permit and begun downloading.
func noteTransferStarted(ctx context.Context) {
	if fn, ok := ctx.Value(transferStartedKey{}).(func()); ok && fn != nil {
		fn()
	}
}

// jobCompletionTracker monitors one running job's track progress and
// monotonically raises its shared PriorityPromoter into the finishing-tail and
// final-track priority bands once the job has already started transferring and
// only a small tail of tracks remains.
//
// Requiring started > 0 prevents a brand-new small album or single from
// starving an older large album, while ensuring any album that has already
// placed most of its tracks into the download pool finishes its final track(s)
// promptly instead of stalling behind newly admitted albums.
type jobCompletionTracker struct {
	promoter *limits.PriorityPromoter
	claimSeq int64

	mu             sync.Mutex
	total          int
	unstarted      int
	unfinished     int
	started        int
	currentPrio    int64
	startedTracks  []bool
	finishedTracks []bool
}

// attachJobCompletionTracker wraps a download job's context in a
// PriorityPromoter when ctx carries a JobNormalPriority rank from jobs.Manager.
// Untagged contexts (e.g. direct unit tests) are returned unchanged.
func attachJobCompletionTracker(ctx context.Context, total int) (*jobCompletionTracker, context.Context) {
	if total <= 0 {
		return nil, ctx
	}
	prio, ok := limits.PriorityFromContext(ctx)
	if !ok {
		return nil, ctx
	}
	claimSeq, ok := limits.JobClaimSeq(prio)
	if !ok {
		return nil, ctx
	}
	promoter, promotedCtx := limits.NewPriorityPromoter(ctx)
	return &jobCompletionTracker{
		promoter:       promoter,
		claimSeq:       claimSeq,
		total:          total,
		unstarted:      total,
		unfinished:     total,
		currentPrio:    prio,
		startedTracks:  make([]bool, total),
		finishedTracks: make([]bool, total),
	}, promotedCtx
}

// withTrack attaches an idempotent transfer-start hook for track index idx onto
// trackCtx so downloadLimit acquisition escalates the job's priority when it
// enters its finishing tail.
func (t *jobCompletionTracker) withTrack(trackCtx context.Context, idx int) context.Context {
	if t == nil || idx < 0 || idx >= len(t.startedTracks) {
		return trackCtx
	}
	return context.WithValue(trackCtx, transferStartedKey{}, func() {
		t.markTransferStarted(idx)
	})
}

func (t *jobCompletionTracker) markTransferStarted(idx int) {
	if t == nil || idx < 0 || idx >= len(t.startedTracks) {
		return
	}
	var promoteTo int64
	t.mu.Lock()
	if !t.startedTracks[idx] {
		t.startedTracks[idx] = true
		t.started++
		if !t.finishedTracks[idx] && t.unstarted > 0 {
			t.unstarted--
		}
		promoteTo = t.nextPromotionLocked()
	}
	t.mu.Unlock()
	t.promote(promoteTo)
}

func (t *jobCompletionTracker) markFinished(idx int) {
	if t == nil || idx < 0 || idx >= len(t.finishedTracks) {
		return
	}
	var promoteTo int64
	t.mu.Lock()
	if !t.finishedTracks[idx] {
		t.finishedTracks[idx] = true
		if t.unfinished > 0 {
			t.unfinished--
		}
		if !t.startedTracks[idx] {
			if t.unstarted > 0 {
				t.unstarted--
			}
			if t.total > 0 {
				t.total--
			}
		}
		promoteTo = t.nextPromotionLocked()
	}
	t.mu.Unlock()
	t.promote(promoteTo)
}

func (t *jobCompletionTracker) nextPromotionLocked() int64 {
	if t.unfinished <= 0 || t.started <= 0 {
		return 0
	}
	var target int64
	switch {
	case t.unfinished == 1:
		target = limits.JobFinalTrackPriority(t.claimSeq)
	case t.unstarted > 0 && t.unstarted <= tailPromoteThreshold(t.total):
		target = limits.JobTailPriority(t.unstarted, t.claimSeq)
	default:
		return 0
	}
	if target < t.currentPrio {
		t.currentPrio = target
		return target
	}
	return 0
}

func (t *jobCompletionTracker) promote(target int64) {
	if target <= 0 || t.promoter == nil {
		return
	}
	t.promoter.PromoteFromContext(limits.WithPriority(context.Background(), target))
}
