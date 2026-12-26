package api

import (
	"strings"

	"amdl/internal/domain"
)

// invalidate broadcasts control-plane state invalidation beacons over the
// overview SSE feed. Nil-safe for tests built without a Hub.
func (s *Server) invalidate(domains ...domain.StateDomain) {
	if s == nil || s.hub == nil {
		return
	}
	s.hub.Invalidate(domains...)
}

// invalidateConfigDomains maps a set of updated dotted config keys to the
// control-plane domains affected by those keys.
func (s *Server) invalidateConfigDomains(changedKeys []string, wrapperChanged bool) {
	if s == nil || s.hub == nil {
		return
	}
	domains := []domain.StateDomain{domain.StateConfig, domain.StateSystem}
	hasWrapper := wrapperChanged
	hasLibrarySync := false
	hasAppleLibrary := false
	hasDownloadsDir := false
	for _, k := range changedKeys {
		if strings.HasPrefix(k, "wrapper.") {
			hasWrapper = true
		}
		if strings.HasPrefix(k, "library_sync.") {
			hasLibrarySync = true
		}
		if strings.HasPrefix(k, "apple_library.") {
			hasAppleLibrary = true
		}
		if k == "download.downloads_dir" {
			hasDownloadsDir = true
		}
	}
	if hasWrapper {
		domains = append(domains, domain.StateWrapper, domain.StateAccounts)
	}
	if hasLibrarySync || hasAppleLibrary {
		domains = append(domains, domain.StateLibrarySync)
	}
	if hasAppleLibrary {
		domains = append(domains, domain.StateLibrary)
	}
	if hasDownloadsDir {
		if inv, ok := s.upgrades.(interface{ InvalidateProbes() }); ok {
			inv.InvalidateProbes()
		}
		domains = append(domains, domain.StateUpgrades)
	}
	s.hub.Invalidate(domains...)
}

// syncRev clears cached GET /stats snapshots whenever the stats domain revision
// advances monotonically, so clients refreshing immediately on
// state_invalidated(stats) never read a stale 30s cache entry and a delayed
// goroutine reading an older rev cannot roll c.rev backwards.
func (c *statsCache) syncRev(rev uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if rev > c.rev {
		clear(c.entries)
		c.rev = rev
	}
}
