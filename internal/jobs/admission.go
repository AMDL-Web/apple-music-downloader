package jobs

import "sync"

// SetDownloadWindow enables slot-aware admission. Call before Start. The
// callback must only read a snapshot: it runs under stateMu and must not wait
// for a permit or call back into the manager. Without a media window the
// worker ceiling alone applies.
func (m *Manager) SetDownloadWindow(window func() int) {
	m.downloadWindow = window
	m.remaining = make(map[string]int)
	m.pausedSlots = make(map[string]int)
}

// Before a read and PlanRun we cannot tell a selected song from a whole
// album's worth of work. Keep the former three-run lookahead for
// these probes (also one-offs and non-audio resets), not for known slots.
const planLookahead = 3

// Caller holds stateMu.
func (m *Manager) canClaimLocked() bool {
	active := len(m.cancels)
	if active >= m.workers {
		return false
	}
	if active == 0 || m.downloadWindow == nil {
		return true
	}
	window := max(1, m.downloadWindow())
	// Split the window among unresolved probes. Charging just one slot
	// each would open another wave before we know their actual fan-out.
	unknown := active - len(m.remaining)
	producing := unknown
	demand := unknown * ((window + planLookahead - 1) / planLookahead)
	for id, slots := range m.remaining {
		// A run waiting only on artwork, lyrics enrichment, or album
		// finalization still counts against workers, but no longer needs a
		// transfer slot.
		effective := slots - m.pausedSlots[id]
		if effective > 0 {
			producing++
			demand += effective
		}
	}
	// Overlap some reads even if a large plan alone fills the window:
	// its tracks may still be fetching metadata or waiting for keys.
	return producing < min(planLookahead, window) || demand < window
}

func (m *Manager) plannedAudio(runID string, slots int) {
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	if m.remaining != nil && m.cancels[runID] != nil {
		m.remaining[runID] = slots
		m.wake.broadcast()
	}
}

// PauseSlotTransfer temporarily removes one planned slot from transfer
// admission demand while it waits on non-transfer network work (such as slow
// embedded cover or lyrics enrichment). The returned function restores demand
// at most once.
func (m *Manager) PauseSlotTransfer(runID string) func() {
	m.stateMu.Lock()
	if m.remaining == nil || m.cancels[runID] == nil {
		m.stateMu.Unlock()
		return func() {}
	}
	if m.pausedSlots == nil {
		m.pausedSlots = make(map[string]int)
	}
	m.pausedSlots[runID]++
	m.wake.broadcast()
	m.stateMu.Unlock()
	return sync.OnceFunc(func() {
		m.stateMu.Lock()
		if m.pausedSlots[runID] > 0 {
			m.pausedSlots[runID]--
		}
		m.stateMu.Unlock()
	})
}

// The record contract reports one successful outcome write per slot. A
// failed write can be retried and must not release demand twice.
func (m *Manager) slotFinished(runID string, err error) {
	if err != nil {
		return
	}
	m.stateMu.Lock()
	defer m.stateMu.Unlock()
	if m.remaining[runID] > 0 {
		m.remaining[runID]--
		m.wake.broadcast()
	}
}
