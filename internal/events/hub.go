// Package events is the in-process wake signal for event streams. A Hub
// carries no events: a subscriber is told only that something it watches
// changed, and re-reads the store, which is the source of truth.
package events

import (
	"maps"
	"slices"
	"sync"

	"amdl/internal/domain"
)

// Hub fans wake signals out to per-job and overview subscribers, and tracks
// monotonic per-domain control-plane invalidation revisions. The zero value is
// not usable; call NewHub.
type Hub struct {
	mu        sync.RWMutex
	subs      map[string]map[chan struct{}]struct{}
	allSubs   map[chan struct{}]struct{}
	stateRevs map[domain.StateDomain]uint64
}

// NewHub returns an empty Hub.
func NewHub() *Hub {
	return &Hub{
		subs:      map[string]map[chan struct{}]struct{}{},
		allSubs:   map[chan struct{}]struct{}{},
		stateRevs: map[domain.StateDomain]uint64{},
	}
}

// Subscribe registers a wake channel for events of jobID. The channel has one
// slot and wakes coalesce: any number of events published while the
// subscriber is busy leave exactly one pending wake, so a subscriber must
// drain everything newer than its cursor from the store each time it wakes.
// cancel unregisters and closes the channel; it is safe to call more than
// once.
func (h *Hub) Subscribe(jobID string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	if h.subs[jobID] == nil {
		h.subs[jobID] = map[chan struct{}]struct{}{}
	}
	h.subs[jobID][ch] = struct{}{}
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if subs := h.subs[jobID]; subs != nil {
				delete(subs, ch)
				if len(subs) == 0 {
					delete(h.subs, jobID)
				}
			}
			close(ch)
		})
	}
}

// SubscribeAll registers an overview wake channel that wakes on events of any
// job whose type is an overview milestone (domain.IsOverviewMilestone). It
// coalesces and cancels like Subscribe.
func (h *Hub) SubscribeAll() (<-chan struct{}, func()) {
	ch, cancel, _ := h.SubscribeAllWithState()
	return ch, cancel
}

// SubscribeAllWithState atomically registers an overview wake channel and
// snapshots the current control-plane domain revisions under the same lock, so
// no invalidation occurring between subscribe and stream startup can be missed.
func (h *Hub) SubscribeAllWithState() (<-chan struct{}, func(), map[domain.StateDomain]uint64) {
	ch := make(chan struct{}, 1)
	h.mu.Lock()
	h.allSubs[ch] = struct{}{}
	revs := make(map[domain.StateDomain]uint64, len(h.stateRevs))
	maps.Copy(revs, h.stateRevs)
	h.mu.Unlock()
	var once sync.Once
	return ch, func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			delete(h.allSubs, ch)
			close(ch)
		})
	}, revs
}

// Publish wakes the subscribers of ev's job and, for an overview milestone,
// the overview subscribers. Terminal job milestones, job deletions, and hook
// outcomes also bump domain.StateStats so subscribers refresh stats on demand.
// Call it after ev is persisted. It never blocks: a subscriber that already
// has a wake pending is skipped.
func (h *Hub) Publish(ev domain.Event) {
	if isStatsInvalidatingEvent(ev.Type) {
		h.mu.Lock()
		if h.stateRevs == nil {
			h.stateRevs = map[domain.StateDomain]uint64{}
		}
		h.stateRevs[domain.StateStats]++
		for ch := range h.subs[ev.JobID] {
			wake(ch)
		}
		for ch := range h.allSubs {
			wake(ch)
		}
		h.mu.Unlock()
		return
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[ev.JobID] {
		wake(ch)
	}
	if domain.IsOverviewMilestone(ev.Type) {
		for ch := range h.allSubs {
			wake(ch)
		}
	}
}

// Invalidate bumps the process-monotonic revision for each non-empty control-plane
// domain and wakes all overview subscribers. Repeated invalidations while a
// subscriber is busy coalesce to the latest revision per domain.
func (h *Hub) Invalidate(domains ...domain.StateDomain) {
	if len(domains) == 0 {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stateRevs == nil {
		h.stateRevs = map[domain.StateDomain]uint64{}
	}
	bumped := false
	for _, d := range domains {
		if d == "" {
			continue
		}
		h.stateRevs[d]++
		bumped = true
	}
	if !bumped {
		return
	}
	for ch := range h.allSubs {
		wake(ch)
	}
}

// StateRev returns the current process-monotonic revision for d (0 if never
// invalidated).
func (h *Hub) StateRev(d domain.StateDomain) uint64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.stateRevs[d]
}

// SnapshotState returns a copy of the current control-plane domain revisions,
// used by an overview SSE stream at subscribe time so only changes occurring
// after the stream opens are pushed as state_invalidated frames.
func (h *Hub) SnapshotState() map[domain.StateDomain]uint64 {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make(map[domain.StateDomain]uint64, len(h.stateRevs))
	maps.Copy(out, h.stateRevs)
	return out
}

// ChangedState returns every domain whose current revision exceeds seen[domain],
// sorted by domain name for deterministic delivery. Callers advance seen only
// after successfully transmitting the returned beacons.
func (h *Hub) ChangedState(seen map[domain.StateDomain]uint64) []domain.StateInvalidation {
	h.mu.RLock()
	var changed []domain.StateInvalidation
	for d, rev := range h.stateRevs {
		if rev > seen[d] {
			changed = append(changed, domain.StateInvalidation{Domain: d, Rev: rev})
		}
	}
	h.mu.RUnlock()
	if len(changed) > 1 {
		slices.SortFunc(changed, func(a, b domain.StateInvalidation) int {
			if a.Domain < b.Domain {
				return -1
			}
			if a.Domain > b.Domain {
				return 1
			}
			return 0
		})
	}
	return changed
}

func isStatsInvalidatingEvent(t domain.EventType) bool {
	switch t {
	case domain.EventJobFinished,
		domain.EventJobFailed,
		domain.EventJobCancelled,
		domain.EventJobDeleted,
		domain.EventHookSucceeded,
		domain.EventHookFailed:
		return true
	default:
		return false
	}
}

// Wake wakes the subscribers of jobID without an event: something their
// stream's end depends on changed outside the store, such as the job's
// finalize sequence or its last hook ending.
func (h *Hub) Wake(jobID string) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs[jobID] {
		wake(ch)
	}
}

// wake must run under h.mu (read or write) so it never races cancel's close.
func wake(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
