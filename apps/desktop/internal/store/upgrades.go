package store

import (
	"context"
	"time"

	"amdl/internal/client"
)

const upgradePollInterval = 220 * time.Millisecond

// UpgradesState tracks backend-hosted major-upgrade migration tools.
type UpgradesState struct {
	Tools   []client.UpgradeTool
	Loaded  bool
	Loading bool
	Busy    bool
	Err     string

	revision  uint64
	polling   bool
	attempted bool
	dirty     bool
}

// Stale reports whether an SSE invalidation or reconnect marked Upgrades dirty.
func (u *UpgradesState) Stale() bool { return u.dirty }

// Polling reports whether an active upgrade poll timer is scheduled.
func (u *UpgradesState) Polling() bool { return u.polling }

// NeedsLoad reports whether Upgrades should be fetched by an observing view:
// either it has never been loaded/attempted yet, or a newer SSE invalidation
// or reconnect marked it dirty. A failed load does not loop until invalidated
// or explicitly retried.
func (u *UpgradesState) NeedsLoad() bool {
	return !u.Loading && ((!u.Loaded && !u.attempted) || u.dirty)
}

// Tool returns a pointer to the tool matching id, or nil.
func (u *UpgradesState) Tool(id string) *client.UpgradeTool {
	for i := range u.Tools {
		if u.Tools[i].ID == id {
			return &u.Tools[i]
		}
	}
	return nil
}

// HasActive reports whether any upgrade tool is currently scanning or migrating.
func (u *UpgradesState) HasActive() bool {
	for _, t := range u.Tools {
		if t.State == client.UpgradeStateScanning || t.State == client.UpgradeStateRunning {
			return true
		}
	}
	return false
}

// ActionableCount returns total pending files across all probed tools.
func (u *UpgradesState) ActionableCount() int {
	total := 0
	for _, t := range u.Tools {
		if t.Probe != nil {
			total += t.Probe.Actionable + t.Probe.DBPathSync
		}
	}
	return total
}

// PendingTool returns the first non-dismissed tool that is currently active or
// has actionable files waiting for migration.
func (u *UpgradesState) PendingTool() *client.UpgradeTool {
	for i := range u.Tools {
		t := &u.Tools[i]
		if t.Dismissed {
			continue
		}
		if t.State == client.UpgradeStateScanning || t.State == client.UpgradeStateRunning {
			return t
		}
		if t.Probe != nil && (t.Probe.Actionable > 0 || t.Probe.DBPathSync > 0) {
			return t
		}
	}
	return nil
}

// LoadUpgrades fetches GET /api/v1/system/upgrades and calls done on the UI
// thread when complete (optional).
func (s *Store) LoadUpgrades(done func()) {
	c, ctx := s.client, s.ctx
	if c == nil || s.Upgrades.Loading {
		if done != nil && s.Upgrades.Loaded {
			done()
		}
		return
	}
	s.Upgrades.revision++
	rev := s.Upgrades.revision
	s.Upgrades.Loading = true
	s.Upgrades.attempted = true
	s.Upgrades.dirty = false
	s.Upgrades.Err = ""
	s.markDirty(DirtyServer)
	go func() {
		list, err := c.ListUpgrades(ctx)
		s.postIf(ctx, func() {
			s.Upgrades.Loading = false
			if done != nil {
				defer done()
			}
			s.markDirty(DirtyServer)
			followUp := s.Upgrades.dirty
			if rev == s.Upgrades.revision {
				if err != nil {
					s.Upgrades.Err = err.Error()
				} else {
					s.Upgrades.Tools = list.Tools
					s.Upgrades.Loaded = true
					s.Upgrades.Err = ""
					if s.Upgrades.HasActive() {
						s.scheduleUpgradePoll(ctx)
					}
				}
			}
			if followUp && s.client != nil {
				s.LoadUpgrades(nil)
			}
		})
	}()
}

// ScanUpgrade triggers POST /api/v1/system/upgrades/{id}/scan and starts
// polling until scanning completes.
func (s *Store) ScanUpgrade(toolID string, opts client.UpgradeOptions) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	s.Upgrades.Busy = true
	s.Upgrades.Err = ""
	s.markDirty(DirtyServer)
	go func() {
		snap, err := c.ScanUpgrade(ctx, toolID, opts)
		s.postIf(ctx, func() {
			s.Upgrades.Busy = false
			if err != nil {
				s.Upgrades.Err = err.Error()
			} else {
				s.upsertUpgradeTool(snap)
				s.Upgrades.Loaded = true
				s.scheduleUpgradePoll(ctx)
			}
			s.markDirty(DirtyServer)
		})
	}()
}

// RunUpgrade triggers POST /api/v1/system/upgrades/{id}/run and starts polling
// until migration reaches a terminal state.
func (s *Store) RunUpgrade(toolID string, opts client.UpgradeOptions) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	s.Upgrades.Busy = true
	s.Upgrades.Err = ""
	s.markDirty(DirtyServer)
	go func() {
		snap, err := c.RunUpgrade(ctx, toolID, opts)
		s.postIf(ctx, func() {
			s.Upgrades.Busy = false
			if err != nil {
				s.Upgrades.Err = err.Error()
			} else {
				s.upsertUpgradeTool(snap)
				s.Upgrades.Loaded = true
				s.scheduleUpgradePoll(ctx)
			}
			s.markDirty(DirtyServer)
		})
	}()
}

// CancelUpgrade triggers POST /api/v1/system/upgrades/{id}/cancel.
func (s *Store) CancelUpgrade(toolID string) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	s.Upgrades.Busy = true
	s.Upgrades.Err = ""
	s.markDirty(DirtyServer)
	go func() {
		snap, err := c.CancelUpgrade(ctx, toolID)
		s.postIf(ctx, func() {
			s.Upgrades.Busy = false
			if err != nil {
				s.Upgrades.Err = err.Error()
			} else {
				s.upsertUpgradeTool(snap)
				s.scheduleUpgradePoll(ctx)
			}
			s.markDirty(DirtyServer)
		})
	}()
}

// DismissUpgrade triggers POST /api/v1/system/upgrades/{id}/dismiss.
func (s *Store) DismissUpgrade(toolID string, dismissed bool) {
	c, ctx := s.client, s.ctx
	if c == nil {
		return
	}
	go func() {
		snap, err := c.DismissUpgrade(ctx, toolID, dismissed)
		s.postIf(ctx, func() {
			if err != nil {
				s.Upgrades.Err = err.Error()
			} else {
				s.upsertUpgradeTool(snap)
			}
			s.markDirty(DirtyServer)
		})
	}()
}

func (s *Store) upsertUpgradeTool(snap client.UpgradeTool) {
	// A list already on its way cannot describe this mutation.
	s.Upgrades.revision++
	for i := range s.Upgrades.Tools {
		if s.Upgrades.Tools[i].ID == snap.ID {
			s.Upgrades.Tools[i] = snap
			return
		}
	}
	s.Upgrades.Tools = append(s.Upgrades.Tools, snap)
}

func (s *Store) scheduleUpgradePoll(ctx context.Context) {
	if s.Upgrades.polling || ctx == nil || s.client == nil {
		return
	}
	s.Upgrades.polling = true
	s.Upgrades.revision++
	gen := s.Upgrades.revision
	c := s.client
	s.after(upgradePollInterval, func() {
		if ctx.Err() != nil {
			return
		}
		list, err := c.ListUpgrades(ctx)
		s.postIf(ctx, func() {
			s.Upgrades.polling = false
			if s.Upgrades.revision != gen {
				if !s.Upgrades.Loading && s.Upgrades.HasActive() {
					s.scheduleUpgradePoll(ctx)
				}
				return
			}
			if err != nil {
				s.Upgrades.Err = err.Error()
				s.markDirty(DirtyServer)
				return
			}
			s.Upgrades.Tools = list.Tools
			s.Upgrades.Loaded = true
			s.Upgrades.Err = ""
			s.markDirty(DirtyServer)
			if s.Upgrades.HasActive() {
				s.scheduleUpgradePoll(ctx)
			}
		})
	})
}
