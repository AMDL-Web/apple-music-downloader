// Package shellcache persists a small, per-backend-target startup projection
// (derived UI display capabilities, last selected search region, active/custom
// theme definitions, and a read-only desktop update hint) so the app renders
// its last known shell state on frame 0 and silently reconciles when live
// backend data arrives.
//
// Display projections stored here are strictly separate from authoritative
// backend state and never enter business mutations or account selection logic.
package shellcache

import (
	"encoding/json"
	"net/url"
	"path"
	"slices"
	"strings"

	"amdl/apps/desktop/internal/mode"
	"amdl/internal/themes"
)

const (
	// SchemaVersion is the serialized shell_state.json format version.
	SchemaVersion = 1
	// MaxScopes bounds how many distinct backend target scopes are retained.
	MaxScopes = 8
	// MaxStateBytes bounds the serialized payload stored in browser localStorage.
	MaxStateBytes = 256 << 10
)

// CloudAccountHint is the minimal non-sensitive account projection used solely
// to keep cross-region transfer button visibility stable before authoritative
// accounts load. It never enters Store.CloudAccounts() or business mutations.
type CloudAccountHint struct {
	ID     string `json:"id"`
	Region string `json:"region,omitempty"`
}

// AccountHealthHint records the last confirmed sidebar connection account
// warning state so startup grace never flashes false "Live" over a known
// account issue.
type AccountHealthHint struct {
	Issue            string `json:"issue,omitempty"` // "", "locked", "device_limit", "needs_login"
	AllLocalDisabled bool   `json:"all_local_disabled,omitempty"`
	WrapperSignedOut bool   `json:"wrapper_signed_out,omitempty"`
}

// ScopeSnapshot holds the last confirmed shell display projection for one
// backend target scope.
type ScopeSnapshot struct {
	// Accounts display projection (committed only after confirmed account reads).
	HasAccounts           bool               `json:"has_accounts,omitempty"`
	LibraryVisible        bool               `json:"library_visible,omitempty"`
	LocalRegions          []string           `json:"local_regions,omitempty"`
	CloudVisible          bool               `json:"cloud_visible,omitempty"`
	CloudTransferAccounts []CloudAccountHint `json:"cloud_transfer_accounts,omitempty"`
	AccountHealth         AccountHealthHint  `json:"account_health,omitempty"`

	// Wrapper & System display projections (committed independently on confirm).
	HasWrapper        bool     `json:"has_wrapper,omitempty"`
	WrapperRegions    []string `json:"wrapper_regions,omitempty"`
	HasSystem         bool     `json:"has_system,omitempty"`
	DefaultStorefront string   `json:"default_storefront,omitempty"`

	// Last explicitly selected search storefront.
	SearchRegion string `json:"search_region,omitempty"`

	// Last confirmed theme selection and custom themes.
	HasThemes    bool             `json:"has_themes,omitempty"`
	ThemeActive  themes.Selection `json:"theme_active,omitempty"`
	CustomThemes []themes.Theme   `json:"custom_themes,omitempty"`
}

// Clone returns a deep copy of s so callers cannot alias slices/pointers.
func (s ScopeSnapshot) Clone() ScopeSnapshot {
	out := s
	out.LocalRegions = slices.Clone(s.LocalRegions)
	out.WrapperRegions = slices.Clone(s.WrapperRegions)
	out.CloudTransferAccounts = slices.Clone(s.CloudTransferAccounts)
	if len(s.CustomThemes) > 0 {
		out.CustomThemes = make([]themes.Theme, len(s.CustomThemes))
		for i := range s.CustomThemes {
			out.CustomThemes[i] = sanitizeTheme(s.CustomThemes[i])
		}
	}
	return out
}

// UpdaterHint is a read-only cached reminder of the last unskipped update
// discovered for the current desktop build and update channel. It is never
// injected into Updater.Available and never restores PhaseReadyToRestart.
type UpdaterHint struct {
	AppVersion string `json:"app_version"`
	Channel    string `json:"channel"`
	Version    string `json:"version"`
	Level      string `json:"level,omitempty"`
	Breaking   bool   `json:"breaking,omitempty"`
}

func sameVersion(a, b string) bool {
	na := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(a)), "v")
	nb := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(b)), "v")
	return na != "" && na == nb
}

// ValidFor reports whether h still matches the running desktop version, active
// update channel, and has not been skipped by the user.
func (h *UpdaterHint) ValidFor(appVersion, channel, skippedVersion string) bool {
	if h == nil {
		return false
	}
	if strings.TrimSpace(h.Version) == "" {
		return false
	}
	if !sameVersion(h.AppVersion, appVersion) {
		return false
	}
	if strings.TrimSpace(channel) == "" || strings.TrimSpace(h.Channel) != strings.TrimSpace(channel) {
		return false
	}
	if skippedVersion != "" && sameVersion(h.Version, skippedVersion) {
		return false
	}
	return true
}

// Clone returns a copy of h, or nil when h is nil.
func (h *UpdaterHint) Clone() *UpdaterHint {
	if h == nil {
		return nil
	}
	cp := *h
	return &cp
}

// State is the root persisted shell cache structure.
type State struct {
	Version              int                      `json:"version"`
	Scopes               map[string]ScopeSnapshot `json:"scopes,omitempty"`
	Order                []string                 `json:"order,omitempty"`
	Updater              *UpdaterHint             `json:"updater,omitempty"`
	LegacyPlayerMigrated bool                     `json:"legacy_player_migrated,omitempty"`
}

// ScopeKey computes a canonical backend-target isolation key.
// Standalone mode uses "standalone" (already scoped per OS user data dir).
// Remote and browser-console modes preserve reverse-proxy path prefixes while
// stripping credentials, query strings, and fragments.
func ScopeKey(m mode.Kind, remoteURL string, browserConsole bool) string {
	if m == mode.Standalone && !browserConsole {
		return "standalone"
	}
	norm := NormalizeRemoteKey(remoteURL)
	if norm == "" {
		if m == mode.Standalone {
			return "standalone"
		}
		return ""
	}
	if browserConsole {
		return "web:" + norm
	}
	return "remote:" + norm
}

// NormalizeRemoteKey canonicalizes a backend base URL (scheme, lowercase host,
// cleaned reverse-proxy path prefix, no userinfo/query/fragment).
func NormalizeRemoteKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	host := strings.ToLower(strings.TrimSpace(u.Host))
	if scheme == "" || host == "" {
		return ""
	}
	p := path.Clean("/" + u.EscapedPath())
	if p == "/" {
		p = ""
	} else {
		p = strings.TrimRight(p, "/")
	}
	return scheme + "://" + host + p
}

// GetScope returns the stored snapshot for scopeKey (or zero value if absent).
func (st *State) GetScope(scopeKey string) (ScopeSnapshot, bool) {
	if st == nil || scopeKey == "" || len(st.Scopes) == 0 {
		return ScopeSnapshot{}, false
	}
	snap, ok := st.Scopes[scopeKey]
	if !ok {
		return ScopeSnapshot{}, false
	}
	return snap.Clone(), true
}

// SetScope stores snap under scopeKey and enforces the MaxScopes LRU bound.
func (st *State) SetScope(scopeKey string, snap ScopeSnapshot) {
	if st == nil || scopeKey == "" {
		return
	}
	st.Version = SchemaVersion
	if st.Scopes == nil {
		st.Scopes = make(map[string]ScopeSnapshot)
	}
	st.Scopes[scopeKey] = snap.Clone()
	if idx := slices.Index(st.Order, scopeKey); idx >= 0 {
		st.Order = slices.Delete(st.Order, idx, idx+1)
	}
	st.Order = append(st.Order, scopeKey)
	for len(st.Order) > MaxScopes {
		oldest := st.Order[0]
		st.Order = st.Order[1:]
		delete(st.Scopes, oldest)
	}
}

// Unmarshal parses persisted shell cache bytes. Corrupted or mismatched-version
// payloads degrade cleanly to an empty State without erroring startup.
func Unmarshal(raw []byte) State {
	if len(raw) == 0 {
		return State{Version: SchemaVersion}
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil || st.Version != SchemaVersion {
		return State{Version: SchemaVersion}
	}
	if len(st.Scopes) > 0 {
		clean := make(map[string]ScopeSnapshot, len(st.Scopes))
		for k, v := range st.Scopes {
			if strings.TrimSpace(k) == "" {
				continue
			}
			clean[k] = sanitizeScope(v)
		}
		st.Scopes = clean
		// Rebuild LRU order keeping only existing scopes, bounded by MaxScopes.
		order := make([]string, 0, len(clean))
		seen := make(map[string]bool, len(clean))
		for _, k := range st.Order {
			if _, ok := clean[k]; ok && !seen[k] {
				order = append(order, k)
				seen[k] = true
			}
		}
		for k := range clean {
			if !seen[k] {
				order = append(order, k)
				seen[k] = true
			}
		}
		for len(order) > MaxScopes {
			oldest := order[0]
			order = order[1:]
			delete(st.Scopes, oldest)
		}
		st.Order = order
	} else {
		st.Scopes = nil
		st.Order = nil
	}
	if st.Updater != nil && strings.TrimSpace(st.Updater.Version) == "" {
		st.Updater = nil
	}
	return st
}

// Marshal encodes st into compact JSON bounded by maxBytes (when > 0).
func Marshal(st State, maxBytes int) ([]byte, error) {
	st.Version = SchemaVersion
	if len(st.Scopes) > 0 {
		clean := make(map[string]ScopeSnapshot, len(st.Scopes))
		for k, v := range st.Scopes {
			clean[k] = sanitizeScope(v)
		}
		st.Scopes = clean
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return nil, err
	}
	if maxBytes > 0 && len(raw) > maxBytes {
		// Evict oldest scopes first to fit browser storage quotas.
		cp := State{
			Version:              SchemaVersion,
			Scopes:               make(map[string]ScopeSnapshot, len(st.Scopes)),
			Order:                slices.Clone(st.Order),
			Updater:              st.Updater.Clone(),
			LegacyPlayerMigrated: st.LegacyPlayerMigrated,
		}
		for k, v := range st.Scopes {
			cp.Scopes[k] = v
		}
		for len(cp.Order) > 1 {
			oldest := cp.Order[0]
			cp.Order = cp.Order[1:]
			delete(cp.Scopes, oldest)
			if next, merr := json.Marshal(cp); merr == nil && len(next) <= maxBytes {
				return next, nil
			}
		}
		// If a single scope still exceeds maxBytes (e.g. huge custom theme
		// list), drop custom theme definitions while keeping the active ID and
		// lightweight capability flags.
		for k, v := range cp.Scopes {
			v.CustomThemes = nil
			cp.Scopes[k] = v
		}
		if next, merr := json.Marshal(cp); merr == nil {
			return next, nil
		}
	}
	return raw, nil
}

func sanitizeScope(s ScopeSnapshot) ScopeSnapshot {
	out := s.Clone()
	out.LocalRegions = cleanRegions(out.LocalRegions)
	out.WrapperRegions = cleanRegions(out.WrapperRegions)
	out.DefaultStorefront = strings.ToLower(strings.TrimSpace(out.DefaultStorefront))
	out.SearchRegion = strings.ToLower(strings.TrimSpace(out.SearchRegion))
	switch out.AccountHealth.Issue {
	case "", "locked", "device_limit", "needs_login":
	default:
		out.AccountHealth.Issue = ""
	}
	if len(out.CloudTransferAccounts) > 0 {
		dst := out.CloudTransferAccounts[:0]
		for _, a := range out.CloudTransferAccounts {
			id := strings.TrimSpace(a.ID)
			if id == "" {
				continue
			}
			dst = append(dst, CloudAccountHint{
				ID:     id,
				Region: strings.ToLower(strings.TrimSpace(a.Region)),
			})
		}
		out.CloudTransferAccounts = dst
	}
	return out
}

func cleanRegions(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	for _, r := range in {
		r = strings.ToLower(strings.TrimSpace(r))
		if r == "" || slices.Contains(out, r) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func sanitizeTheme(t themes.Theme) themes.Theme {
	out := t.Clone()
	const assetPrefix = "/api/v1/themes/assets/"
	scrub := func(bg *themes.Background) {
		if bg == nil {
			return
		}
		if bg.AssetID != "" && themes.ValidateAssetID(bg.AssetID) != nil {
			bg.AssetID = ""
		}
		// Never persist external HTTP(S) ImageURLs to shell_state.json or
		// browser localStorage because they may embed signed query params or
		// userinfo; only retain validated relative theme asset paths.
		if bg.ImageURL != "" {
			trimmed := strings.TrimSpace(bg.ImageURL)
			if strings.HasPrefix(trimmed, assetPrefix) && themes.ValidateAssetID(strings.TrimPrefix(trimmed, assetPrefix)) == nil {
				bg.ImageURL = trimmed
			} else {
				bg.ImageURL = ""
			}
		}
	}
	scrub(out.Background)
	scrub(out.DarkBackground)
	scrub(out.LightBackground)
	return out
}
