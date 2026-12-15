package jobs

// SetDownloadWindow enables slot-aware admission. Call before Start. The
// callback must only read a snapshot: it runs under mu and must not wait
// for a permit or call back into the manager. Without a media window the
// worker ceiling alone applies.
func (m *Manager) SetDownloadWindow(window func() int) {
	m.downloadWindow = window
	m.remaining = make(map[string]int)
}

// Before a read and PlanRun we cannot tell a selected song from a whole
// album's worth of work. Keep the former three-run lookahead for
// these probes (also one-offs and non-audio resets), not for known slots.
const planLookahead = 3

func (m *Manager) canClaimLocked() bool {
	active := len(m.cancels)
	if active >= m.workers {
		return false
	}
	if active == 0 || m.downloadWindow == nil {
		return true
	}
	window := max(1, m.downloadWindow())
	if active >= window {
		return false
	}
	// Let a few records overlap even when one large plan fills the pool:
	// it may still be fetching metadata or waiting for keys.
	if active < planLookahead {
		return true
	}
	// Split the window among unresolved probes. Charging just one slot
	// each would open another wave before we know their actual fan-out.
	unknown := active - len(m.remaining)
	demand := unknown * ((window + planLookahead - 1) / planLookahead)
	for _, slots := range m.remaining {
		// Charge at least one until finalization, including cover/album
		// post-processing. A cut only stops new claims; never evict a run.
		demand += max(1, slots)
	}
	return demand < window
}

func (m *Manager) plannedAudio(runID string, slots int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.remaining != nil && m.cancels[runID] != nil {
		m.remaining[runID] = slots
		m.wake.broadcast()
	}
}

// The record contract reports one successful outcome write per slot. A
// failed write can be retried and must not release demand twice.
func (m *Manager) slotFinished(runID string, err error) {
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.remaining[runID] > 0 {
		m.remaining[runID]--
		m.wake.broadcast()
	}
}
