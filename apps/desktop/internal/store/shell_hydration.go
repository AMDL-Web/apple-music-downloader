package store

import (
	"slices"
	"strings"
	"time"

	"amdl/apps/desktop/internal/shellcache"
	"amdl/internal/client"
	"amdl/internal/themes"
)

// accountsRetryDelays bounds exponential backoff retries when the initial
// sidebar GET /api/v1/accounts request fails while SSE is already live.
var accountsRetryDelays = []time.Duration{
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	15 * time.Second,
}

// SetShellSnapshotSink registers a UI-thread callback invoked whenever a
// confirmed backend domain updates the derived startup shell projection.
// Optimistic local edits never trigger this callback.
func (s *Store) SetShellSnapshotSink(fn func(shellcache.ScopeSnapshot)) {
	s.shellSnapshotSink = fn
}

// HydrateShell seeds the startup display projection for the active backend
// target before live backend responses arrive. Hydrated values never populate
// authoritative Server.Accounts or business account queries; they only drive
// frame-0 shell visibility, theme rendering, and search region selection until
// each domain confirms from the backend.
func (s *Store) HydrateShell(snap shellcache.ScopeSnapshot) {
	cp := snap.Clone()
	s.shellHydrated = cp
	if cp.SearchRegion != "" && s.Search.Region == "" {
		s.Search.Region = cp.SearchRegion
	}
	if cp.HasThemes && !s.themesConfirmed && !s.Themes.Loaded {
		active := cp.ThemeActive
		if strings.TrimSpace(active.ThemeID) == "" {
			active.ThemeID = "default"
		}
		clean := make([]themes.Theme, len(cp.CustomThemes))
		for i, th := range cp.CustomThemes {
			clean[i] = sanitizeRemoteTheme(th)
		}
		s.Themes.Active = active
		s.Themes.Custom = clean
		s.Themes.Rev++
		s.markDirty(DirtyThemes)
	}
	s.markDirty(DirtyServer | DirtySearch)
}

// AccountsConfirmed reports whether Store.Server.Accounts reflects confirmed
// backend state for the current connection (or a direct test seed outside a
// same-target rebind). Callers that redirect away from Library or gate
// authoritative account actions must check this rather than Accounts != nil.
func (s *Store) AccountsConfirmed() bool {
	if s.accountsPendingReconfirm {
		return false
	}
	return s.accountsConfirmed || s.Server.Accounts != nil
}

// WrapperConfirmed reports whether Server.Wrapper has been confirmed on the
// current connection.
func (s *Store) WrapperConfirmed() bool {
	if s.wrapperPendingReconfirm {
		return false
	}
	return s.wrapperConfirmed || s.Server.Wrapper != nil
}

// SystemConfirmed reports whether Server.System has been confirmed on the
// current connection.
func (s *Store) SystemConfirmed() bool {
	if s.systemPendingReconfirm {
		return false
	}
	return s.systemConfirmed || s.Server.System != nil
}

// ThemesConfirmed reports whether Themes has been confirmed from the backend
// on the current connection.
func (s *Store) ThemesConfirmed() bool {
	return s.themesConfirmed || s.Themes.Loaded
}

// ReconcileShellDomains issues targeted reads ONLY for hydrated Wrapper /
// System projections that have not yet been confirmed on the current
// connection, keeping Home region/alert state authoritative without triggering
// a full Settings 8-domain fan-out.
func (s *Store) ReconcileShellDomains() {
	if s.client == nil || s.Config.Restarting {
		return
	}
	var domains ServerDomain
	if (s.shellHydrated.HasWrapper || s.Server.Wrapper != nil) && (!s.WrapperConfirmed() || s.Server.dirtyDomains&DomainWrapper != 0) {
		domains |= DomainWrapper
	}
	needsSystemOrder := false
	if len(deriveLocalRegions(s.Server.Accounts)) == 0 && len(s.shellHydrated.LocalRegions) == 0 {
		wrapperRegionCount := len(s.shellHydrated.WrapperRegions)
		if s.Server.Wrapper != nil {
			wrapperRegionCount = len(s.Server.Wrapper.Regions)
		}
		needsSystemOrder = wrapperRegionCount > 1
	}
	if (s.shellHydrated.HasSystem && !s.SystemConfirmed()) || (needsSystemOrder && s.Server.dirtyDomains&DomainSystem != 0) {
		domains |= DomainSystem
	}
	if domains != 0 {
		s.fetchServerDomains(domains, false)
	}
}

// AccountsRetryIn returns how long the UI should wait before retrying a failed
// sidebar accounts fetch while SSE is live. Returns (0, false) when no retry
// is pending, preserving zero idle polling when accounts have loaded.
func (s *Store) AccountsRetryIn(now time.Time) (time.Duration, bool) {
	if s.accountsRetryAt.IsZero() {
		return 0, false
	}
	d := s.accountsRetryAt.Sub(now)
	if d < 0 {
		return 0, true
	}
	return d, true
}

// HydratedAccountHealth returns the last confirmed account warning summary
// from the shell projection, used during startup grace before live accounts
// arrive.
func (s *Store) HydratedAccountHealth() (shellcache.AccountHealthHint, bool) {
	if !s.shellHydrated.HasAccounts && !s.shellHydrated.HasWrapper {
		return shellcache.AccountHealthHint{}, false
	}
	return s.shellHydrated.AccountHealth, true
}

// CloudVisible reports whether the Library "Upload to Cloud" entry should be
// displayed. Before authoritative accounts arrive, it uses the hydrated display
// projection without exposing cached accounts to Store.CloudAccounts().
func (s *Store) CloudVisible() bool {
	if s.accountsConfirmed || s.Server.Accounts != nil {
		return len(s.CloudAccounts()) > 0
	}
	return s.shellHydrated.HasAccounts && s.shellHydrated.CloudVisible
}

// CloudTransferVisible reports whether the cross-region transfer entry should
// be displayed for an item from sourceAccountID / storefront. When
// authoritative accounts are loaded it mirrors CloudTargetAccounts exactly;
// before they arrive it checks the minimal hydrated ID/region hint while still
// excluding the source account and same-storefront targets.
func (s *Store) CloudTransferVisible(sourceAccountID, storefront string) bool {
	sourceAccountID = strings.TrimSpace(sourceAccountID)
	storefront = strings.ToLower(strings.TrimSpace(storefront))
	if s.accountsConfirmed || s.Server.Accounts != nil {
		targets := s.CloudTargetAccounts(sourceAccountID)
		if sourceAccountID == "" && storefront != "" {
			for _, acc := range targets {
				if !strings.EqualFold(acc.Region, storefront) {
					return true
				}
			}
			return false
		}
		return len(targets) > 0
	}
	if !s.shellHydrated.HasAccounts || len(s.shellHydrated.CloudTransferAccounts) == 0 {
		return false
	}
	for _, acc := range s.shellHydrated.CloudTransferAccounts {
		if sourceAccountID != "" && acc.ID == sourceAccountID {
			continue
		}
		if sourceAccountID == "" && storefront != "" && strings.EqualFold(acc.Region, storefront) {
			continue
		}
		return true
	}
	return false
}

func deriveLocalRegions(accounts []client.Account) []string {
	var out []string
	for _, a := range accounts {
		r := strings.ToLower(strings.TrimSpace(a.Region))
		if a.State == client.AccountMissing || !a.Enabled || r == "" || slices.Contains(out, r) {
			continue
		}
		if a.Default {
			out = slices.Insert(out, 0, r)
		} else {
			out = append(out, r)
		}
	}
	return out
}

func deriveAccountHealth(accounts []client.Account, w *client.WrapperStatus, prev shellcache.AccountHealthHint, hasWrapper bool) shellcache.AccountHealthHint {
	out := prev
	if accounts != nil {
		issue := ""
		hasDeviceLimit := false
		hasNeedsLogin := false
		hasUsableLocal := false
		hasDisabledActive := false
		for _, acc := range accounts {
			usable := acc.State == client.AccountActive && acc.Enabled && !acc.Locked && !acc.NeedsLogin && !acc.DeviceLimitReached
			if usable {
				hasUsableLocal = true
			}
			if acc.State == client.AccountActive && !acc.Enabled && !acc.Locked && !acc.NeedsLogin && !acc.DeviceLimitReached {
				hasDisabledActive = true
			}
			if acc.State != client.AccountActive || !acc.Enabled {
				continue
			}
			if acc.Locked {
				issue = "locked"
			} else if acc.DeviceLimitReached {
				hasDeviceLimit = true
			} else if acc.NeedsLogin {
				hasNeedsLogin = true
			}
		}
		if issue == "" {
			if hasDeviceLimit {
				issue = "device_limit"
			} else if hasNeedsLogin {
				issue = "needs_login"
			}
		}
		out.Issue = issue
		remoteReady := w != nil && w.Remote != nil && w.Remote.Active && w.Remote.Ready
		out.AllLocalDisabled = len(accounts) > 0 && !remoteReady && !hasUsableLocal && hasDisabledActive
	}
	if hasWrapper {
		out.WrapperSignedOut = w != nil && w.Ready && !w.LoggedIn
	}
	return out
}

func (s *Store) emitShellSnapshot() {
	if s.shellSnapshotSink != nil {
		s.shellSnapshotSink(s.shellHydrated.Clone())
	}
}

// confirmAccounts commits an authoritative backend account snapshot into the
// shell projection and clears any pending reconfirmation or backoff state.
func (s *Store) confirmAccounts(accounts []client.Account) {
	s.accountsConfirmed = true
	s.accountsPendingReconfirm = false
	s.accountsFailCount = 0
	s.accountsRetryAt = time.Time{}

	snap := s.shellHydrated
	snap.HasAccounts = true
	libOn := false
	var cloudHints []shellcache.CloudAccountHint
	for _, a := range accounts {
		if a.Enabled && a.AppleLibrary {
			libOn = true
		}
		if eligibleCloudAccount(a) {
			cloudHints = append(cloudHints, shellcache.CloudAccountHint{
				ID:     strings.TrimSpace(a.ID),
				Region: strings.ToLower(strings.TrimSpace(a.Region)),
			})
		}
	}
	snap.LibraryVisible = libOn
	snap.LocalRegions = deriveLocalRegions(accounts)
	snap.CloudVisible = len(cloudHints) > 0
	snap.CloudTransferAccounts = cloudHints
	snap.AccountHealth = deriveAccountHealth(accounts, s.Server.Wrapper, snap.AccountHealth, s.WrapperConfirmed())
	s.shellHydrated = snap
	if s.Cloud != nil {
		s.markDirty(DirtyCloudLibrary)
	}
	s.emitShellSnapshot()
}

func (s *Store) confirmWrapper(w *client.WrapperStatus) {
	s.wrapperConfirmed = true
	s.wrapperPendingReconfirm = false

	snap := s.shellHydrated
	snap.HasWrapper = true
	var regions []string
	if w != nil && len(w.Regions) > 0 {
		for _, raw := range w.Regions {
			r := strings.ToLower(strings.TrimSpace(raw))
			if r == "" || slices.Contains(regions, r) {
				continue
			}
			regions = append(regions, r)
		}
		slices.Sort(regions)
	}
	snap.WrapperRegions = regions
	var accts []client.Account
	if s.AccountsConfirmed() {
		accts = s.Server.Accounts
	}
	snap.AccountHealth = deriveAccountHealth(accts, w, snap.AccountHealth, true)
	s.shellHydrated = snap
	s.emitShellSnapshot()
	s.markDirty(DirtySearch)
	s.followSearchOwner()
}

func (s *Store) confirmSystem(sys *client.SystemInfo) {
	s.systemConfirmed = true
	s.systemPendingReconfirm = false

	snap := s.shellHydrated
	snap.HasSystem = true
	if sys != nil {
		snap.DefaultStorefront = strings.ToLower(strings.TrimSpace(sys.DefaultStorefront))
	} else {
		snap.DefaultStorefront = ""
	}
	s.shellHydrated = snap
	s.emitShellSnapshot()
	s.markDirty(DirtySearch)
	s.followSearchOwner()
}

func (s *Store) confirmThemes(active themes.Selection, custom []themes.Theme) {
	s.themesConfirmed = true
	if strings.TrimSpace(active.ThemeID) == "" {
		active.ThemeID = "default"
	}
	clean := make([]themes.Theme, len(custom))
	for i, th := range custom {
		clean[i] = sanitizeRemoteTheme(th)
	}
	snap := s.shellHydrated
	snap.HasThemes = true
	snap.ThemeActive = active
	snap.CustomThemes = clean
	s.shellHydrated = snap
	s.emitShellSnapshot()
}

func (s *Store) confirmSearchRegion(region string) {
	region = strings.ToLower(strings.TrimSpace(region))
	if s.shellHydrated.SearchRegion == region {
		return
	}
	s.shellHydrated.SearchRegion = region
	s.emitShellSnapshot()
}

func (s *Store) noteAccountsReadFailed() {
	idx := s.accountsFailCount
	if idx >= len(accountsRetryDelays) {
		idx = len(accountsRetryDelays) - 1
	}
	s.accountsFailCount++
	s.accountsRetryAt = s.now().Add(accountsRetryDelays[idx])
	// Bump accountsInvSeq and DirtyServer so root's accounts effect schedules
	// a single bounded retry even while SSE is live.
	s.accountsInvSeq++
	s.markDirty(DirtyServer)
}
