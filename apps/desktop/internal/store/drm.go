package store

import (
	"slices"

	"amdl/internal/drm"
)

// DRMState holds the backend-synced PlayReady/Widevine credential pool and
// derived high-quality music-video capabilities.
type DRMState struct {
	Loaded            bool
	Loading           bool
	Importing         bool
	Saving            bool
	VerifyingAll      bool
	Verifying         map[string]bool
	Err               string
	MaxCredentials    int
	Credentials       []drm.Credential
	Capabilities      drm.Capabilities
	Rev               uint64
	dirty             bool
	reorderInFlight   bool
	hasPendingReorder bool
	pendingReorder    []string
}

func defaultDRMState() DRMState {
	return DRMState{
		MaxCredentials: drm.MaxCredentials,
		Verifying:      map[string]bool{},
	}
}

// EnabledIDs returns the currently enabled credential IDs in priority order.
func (ds *DRMState) EnabledIDs() []string {
	out := make([]string, 0, len(ds.Credentials))
	for _, c := range ds.Credentials {
		if c.Enabled {
			out = append(out, c.ID)
		}
	}
	return out
}

// DisabledIDs returns the currently disabled credential IDs in stored order.
func (ds *DRMState) DisabledIDs() []string {
	out := make([]string, 0, len(ds.Credentials))
	for _, c := range ds.Credentials {
		if !c.Enabled {
			out = append(out, c.ID)
		}
	}
	return out
}

// ByID finds a stored credential by id, or returns nil if absent.
func (ds *DRMState) ByID(id string) *drm.Credential {
	for i := range ds.Credentials {
		if ds.Credentials[i].ID == id {
			return &ds.Credentials[i]
		}
	}
	return nil
}

// LoadDRM fetches GET /api/v1/drm/credentials off the UI thread.
func (s *Store) LoadDRM() {
	if s.client == nil || s.DRM.Loading {
		return
	}
	c, ctx := s.client, s.ctx
	s.DRM.Loading = true
	s.DRM.dirty = false
	s.markDirty(DirtyDRM)
	go func() {
		snap, err := c.DRMCredentials(ctx)
		s.postIf(ctx, func() {
			s.DRM.Loading = false
			if err != nil {
				s.DRM.Err = err.Error()
				s.markDirty(DirtyDRM)
				return
			}
			if s.DRM.reorderInFlight || s.DRM.hasPendingReorder {
				s.DRM.dirty = true
				return
			}
			s.applyDRMSnapshot(snap)
			if s.DRM.dirty {
				s.LoadDRM()
			}
		})
	}()
}

// ImportDRMCredential uploads a .prd or .wvd credential blob to the backend,
// refreshes the pool snapshot immediately so the new row appears without
// waiting on network probing, and triggers live verification asynchronously
// when verify is true.
func (s *Store) ImportDRMCredential(fileName string, raw []byte, verify bool, done func(drm.Credential, error)) {
	if s.client == nil {
		if done != nil {
			done(drm.Credential{}, errNoBackend)
		}
		return
	}
	c, ctx := s.client, s.ctx
	s.DRM.Importing = true
	s.DRM.Err = ""
	s.markDirty(DirtyDRM)
	go func() {
		// Always persist with verify=false first so the credential enters the
		// pool immediately after local validation; live probing runs per-row.
		cred, err := c.ImportDRMCredential(ctx, fileName, raw, false)
		var snap drm.Snapshot
		var snapErr error
		if err == nil {
			snap, snapErr = c.DRMCredentials(ctx)
		}
		s.postIf(ctx, func() {
			s.DRM.Importing = false
			if err != nil {
				s.DRM.Err = err.Error()
				s.markDirty(DirtyDRM)
				if done != nil {
					done(drm.Credential{}, err)
				}
				return
			}
			if snapErr == nil {
				s.applyDRMSnapshot(snap)
			} else {
				s.DRM.Err = ""
				s.LoadDRM()
			}
			if verify && cred.ID != "" {
				s.VerifyDRMCredential(cred.ID)
			}
			if done != nil {
				done(cred, nil)
			}
		})
	}()
}

// SetDRMOrder optimistically updates enabled/disabled credential ordering and
// capabilities on the UI thread, then persists via serialized PUT
// /api/v1/drm/credentials/order requests (coalescing rapid successive edits).
func (s *Store) SetDRMOrder(enabledIDs []string) {
	byID := make(map[string]drm.Credential, len(s.DRM.Credentials))
	for _, c := range s.DRM.Credentials {
		byID[c.ID] = c
	}
	seen := make(map[string]bool, len(enabledIDs))
	next := make([]drm.Credential, 0, len(s.DRM.Credentials))
	for _, id := range enabledIDs {
		c, ok := byID[id]
		if !ok || seen[id] {
			continue
		}
		seen[id] = true
		c.Enabled = true
		next = append(next, c)
	}
	for _, c := range s.DRM.Credentials {
		if seen[c.ID] {
			continue
		}
		c.Enabled = false
		next = append(next, c)
	}
	s.DRM.Credentials = next
	s.DRM.Capabilities = drm.ComputeCapabilities(next)
	s.DRM.Err = ""
	s.DRM.Rev++
	s.markDirty(DirtyDRM)

	if s.client == nil {
		return
	}
	s.DRM.pendingReorder = slices.Clone(enabledIDs)
	s.DRM.hasPendingReorder = true
	if !s.DRM.reorderInFlight {
		s.flushDRMReorder()
	}
}

func (s *Store) flushDRMReorder() {
	if s.client == nil || !s.DRM.hasPendingReorder || s.DRM.reorderInFlight {
		return
	}
	c, ctx := s.client, s.ctx
	idsCopy := slices.Clone(s.DRM.pendingReorder)
	s.DRM.pendingReorder = nil
	s.DRM.hasPendingReorder = false
	s.DRM.reorderInFlight = true
	s.DRM.Saving = true
	go func() {
		snap, err := c.ReorderDRMCredentials(ctx, idsCopy)
		s.postIf(ctx, func() {
			s.DRM.reorderInFlight = false
			if s.DRM.hasPendingReorder {
				s.flushDRMReorder()
				return
			}
			s.DRM.Saving = false
			if err != nil {
				s.DRM.Err = err.Error()
				s.markDirty(DirtyDRM)
				s.LoadDRM()
				return
			}
			s.applyDRMSnapshot(snap)
			if s.DRM.dirty {
				s.LoadDRM()
			}
		})
	}()
}

// VerifyDRMCredential triggers a live read-only Apple Music license probe for id.
func (s *Store) VerifyDRMCredential(id string) {
	if s.client == nil || id == "" {
		return
	}
	if s.DRM.Verifying == nil {
		s.DRM.Verifying = map[string]bool{}
	}
	if s.DRM.Verifying[id] {
		return
	}
	c, ctx := s.client, s.ctx
	s.DRM.Verifying[id] = true
	s.DRM.Err = ""
	s.markDirty(DirtyDRM)
	go func() {
		cred, err := c.VerifyDRMCredential(ctx, id)
		s.postIf(ctx, func() {
			delete(s.DRM.Verifying, id)
			if err != nil {
				if s.DRM.ByID(id) != nil {
					s.DRM.Err = err.Error()
				}
				s.markDirty(DirtyDRM)
				return
			}
			s.DRM.Err = ""
			for i := range s.DRM.Credentials {
				if s.DRM.Credentials[i].ID == cred.ID {
					s.DRM.Credentials[i] = cred
					break
				}
			}
			s.DRM.Capabilities = drm.ComputeCapabilities(s.DRM.Credentials)
			s.DRM.Rev++
			s.markDirty(DirtyDRM)
		})
	}()
}

// VerifyAllDRMCredentials runs read-only live verification across the whole pool.
func (s *Store) VerifyAllDRMCredentials() {
	if s.client == nil || s.DRM.VerifyingAll || len(s.DRM.Credentials) == 0 {
		return
	}
	c, ctx := s.client, s.ctx
	s.DRM.VerifyingAll = true
	s.DRM.Err = ""
	s.markDirty(DirtyDRM)
	go func() {
		snap, err := c.VerifyAllDRMCredentials(ctx)
		s.postIf(ctx, func() {
			s.DRM.VerifyingAll = false
			if err != nil {
				s.DRM.Err = err.Error()
				s.markDirty(DirtyDRM)
				return
			}
			s.applyDRMSnapshot(snap)
		})
	}()
}

// DeleteDRMCredential removes credential id from the backend pool.
func (s *Store) DeleteDRMCredential(id string) {
	if s.client == nil || id == "" {
		return
	}
	c, ctx := s.client, s.ctx
	s.DRM.Saving = true
	s.DRM.Err = ""
	s.markDirty(DirtyDRM)
	go func() {
		err := c.DeleteDRMCredential(ctx, id)
		var snap drm.Snapshot
		var snapErr error
		if err == nil {
			snap, snapErr = c.DRMCredentials(ctx)
		}
		s.postIf(ctx, func() {
			s.DRM.Saving = false
			if err != nil {
				s.DRM.Err = err.Error()
				s.markDirty(DirtyDRM)
				return
			}
			if snapErr == nil {
				s.applyDRMSnapshot(snap)
			} else {
				s.DRM.Credentials = slices.DeleteFunc(slices.Clone(s.DRM.Credentials), func(x drm.Credential) bool {
					return x.ID == id
				})
				s.DRM.Capabilities = drm.ComputeCapabilities(s.DRM.Credentials)
				s.DRM.Rev++
				s.markDirty(DirtyDRM)
			}
		})
	}()
}

func (s *Store) applyDRMSnapshot(snap drm.Snapshot) {
	s.DRM.Loaded = true
	s.DRM.Err = ""
	if snap.MaxCredentials > 0 {
		s.DRM.MaxCredentials = snap.MaxCredentials
	} else {
		s.DRM.MaxCredentials = drm.MaxCredentials
	}
	s.DRM.Credentials = slices.Clone(snap.Credentials)
	s.DRM.Capabilities = snap.Capabilities
	s.DRM.Rev++
	s.markDirty(DirtyDRM)
}
