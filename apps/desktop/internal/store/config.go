package store

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"amdl/apps/desktop/locales"
	"amdl/internal/client"
)

// Config is the backend's runtime configuration (GET /api/v1/config), which
// Settings changes one key at a time.
type Config struct {
	// Values are its sections by name, as JSON decodes them: numbers are
	// float64 and lists []any. Nil until the first read.
	Values map[string]any
	// Persisted means the backend writes changes to amdl.db (or its store).
	Persisted bool
	// LockedKeys maps dotted config keys locked by an override layer to their
	// source ("file", "env", or "cli").
	LockedKeys map[string]string
	// Err says why the last read failed.
	Err string
	// Saving names the keys whose change is on its way; Failed holds the
	// backend's reason for each key whose last change it refused, and
	// Refused that change's value, so a field shows the value its reason is
	// about rather than the saved one. Both stay until the key changes again
	// or ForgetRefusal drops them.
	Saving  map[string]bool
	Failed  map[string]string
	Refused map[string]any
	// Probes holds the latest connectivity test state for network fields
	// (download.media_cdn_ip, catalog.proxy).
	Probes map[string]NetworkProbe
	// Reloading is set while the backend reads its config.yaml again, from
	// ReloadSince; ReloadErr says why that file could not be used, and stays
	// until the next reload answers.
	Reloading   bool
	ReloadSince time.Time
	ReloadErr   string
	// PendingRestart names the keys saved with a value the backend applies
	// when it starts again (the response's pending_restart).
	PendingRestart []string
	// Restarting is set from a restart request until the configuration is
	// read again. Values stay on screen meanwhile, so nothing moves; the
	// reads that fail while the backend is down are retried every
	// restartPoll, for restartWithin, without an Err.
	Restarting bool

	reading bool
	// stale asks WatchConfig for a read though Values are there, from
	// restartSince.
	stale        bool
	restartSince time.Time
	// tried is when the last read started: the next waits ServerEvery,
	// whether it failed or not, as the server's state does, so a change made
	// elsewhere (the console, the CLI) shows within it.
	tried time.Time
	// edits counts the answers that replaced Values with a newer
	// configuration than a read sent before them can hold.
	edits int
	// pending holds the values on their way, which Value shows until the
	// backend answers, and sent when each left.
	pending map[string]any
	sent    map[string]time.Time
}

// SavingFor is how long key's change has been on its way, and whether one
// is.
func (cf *Config) SavingFor(key string, now time.Time) (time.Duration, bool) {
	if !cf.Saving[key] {
		return 0, false
	}
	return now.Sub(cf.sent[key]), true
}

// LockedBy returns the override source ("file", "env", "cli") locking key,
// or "" if the key is editable through the API.
func (cf *Config) LockedBy(key string) string {
	return cf.LockedKeys[key]
}

// configAnswer is the ConfigResponse schema.
type configAnswer struct {
	Config         map[string]any    `json:"config"`
	Persisted      bool              `json:"persisted"`
	ReloadError    string            `json:"reload_error"`
	PendingRestart []string          `json:"pending_restart"`
	LockedKeys     map[string]string `json:"locked_keys"`
}

// NetworkProbe is the connectivity check state for one network config key.
type NetworkProbe struct {
	Testing   bool
	Done      bool
	Succeeded bool
	LatencyMS int64
	Detail    string
	Err       string
	Value     string
	seq       int
}

// ClearProbe drops any previous connectivity check result for key.
func (cf *Config) ClearProbe(key string) {
	delete(cf.Probes, key)
}

// TestNetwork probes connectivity for a candidate catalog_proxy,
// media_cdn_ip, or remote_wrapper value via POST /api/v1/config/test-network
// without saving it.
func (s *Store) TestNetwork(key, target, value string) {
	s.TestNetworkWithToken(key, target, value, "")
}

// TestNetworkWithToken probes connectivity with an optional token (used by
// target == "remote_wrapper" when testing an unsaved Bearer token).
func (s *Store) TestNetworkWithToken(key, target, value, token string) {
	cf := &s.Config
	if s.client == nil {
		return
	}
	if cf.Probes == nil {
		cf.Probes = map[string]NetworkProbe{}
	}
	seq := cf.Probes[key].seq + 1
	cf.Probes[key] = NetworkProbe{Testing: true, Value: value, seq: seq}
	s.markDirty(DirtyConfig)
	c, ctx := s.client, s.ctx
	go func() {
		var ans struct {
			Succeeded bool   `json:"succeeded"`
			LatencyMS int64  `json:"latency_ms"`
			Detail    string `json:"detail"`
			Error     string `json:"error"`
		}
		reqBody := map[string]any{
			"target": target,
			"value":  value,
		}
		if token != "" {
			reqBody["token"] = token
		}
		raw, err := c.WithTimeout(20*time.Second).Call(ctx, http.MethodPost, "/api/v1/config/test-network", nil, reqBody)
		if err == nil {
			err = json.Unmarshal(raw, &ans)
		}
		s.postIf(ctx, func() {
			cur, ok := cf.Probes[key]
			if !ok || cur.seq != seq {
				return
			}
			s.markDirty(DirtyConfig)
			if err != nil {
				cf.Probes[key] = NetworkProbe{
					Done:  true,
					Err:   Reason(err),
					Value: value,
					seq:   seq,
				}
				return
			}
			cf.Probes[key] = NetworkProbe{
				Done:      true,
				Succeeded: ans.Succeeded,
				LatencyMS: ans.LatencyMS,
				Detail:    ans.Detail,
				Err:       ans.Error,
				Value:     value,
				seq:       seq,
			}
		})
	}()
}

// SetRemoteWrapper saves wrapper.address and optional wrapper.token in a single
// atomic PUT /api/v1/config call and refreshes server status immediately.
func (s *Store) SetRemoteWrapper(address, token string, done func(err string)) {
	cf := &s.Config
	if s.client == nil {
		if done != nil {
			done(locales.StoreNotConnected())
		}
		return
	}
	if cf.Saving == nil {
		cf.Saving, cf.Failed, cf.Refused, cf.pending, cf.sent = map[string]bool{}, map[string]string{}, map[string]any{}, map[string]any{}, map[string]time.Time{}
	}
	patch := map[string]any{
		"address": address,
	}
	if token != "" {
		patch["token"] = token
	}
	cf.Saving["wrapper.address"] = true
	cf.sent["wrapper.address"] = s.now()
	cf.ForgetRefusal("wrapper.address")
	cf.ForgetRefusal("wrapper.token")
	s.markDirty(DirtyConfig)
	c, ctx := s.client, s.ctx
	go func() {
		var ans configAnswer
		raw, err := c.Call(ctx, http.MethodPut, "/api/v1/config", nil, map[string]any{"wrapper": patch})
		if err == nil {
			err = json.Unmarshal(raw, &ans)
		}
		s.postIf(ctx, func() {
			delete(cf.Saving, "wrapper.address")
			delete(cf.sent, "wrapper.address")
			s.markDirty(DirtyConfig)
			if err != nil {
				reason := Reason(err)
				cf.Failed["wrapper.address"] = reason
				if done != nil {
					done(reason)
				}
				return
			}
			cf.Values, cf.Persisted, cf.PendingRestart, cf.LockedKeys = ans.Config, ans.Persisted, ans.PendingRestart, ans.LockedKeys
			cf.edits++
			s.refreshServer()
			s.WatchServer()
			if done != nil {
				done("")
			}
		})
	}()
}

// ClearRemoteWrapper clears both wrapper.address and wrapper.token in one
// atomic PUT /api/v1/config call and refreshes server status immediately.
func (s *Store) ClearRemoteWrapper() {
	cf := &s.Config
	if s.client == nil {
		return
	}
	if cf.Saving == nil {
		cf.Saving, cf.Failed, cf.Refused, cf.pending, cf.sent = map[string]bool{}, map[string]string{}, map[string]any{}, map[string]any{}, map[string]time.Time{}
	}
	cf.Saving["wrapper.address"] = true
	cf.sent["wrapper.address"] = s.now()
	cf.ForgetRefusal("wrapper.address")
	cf.ForgetRefusal("wrapper.token")
	cf.ClearProbe("wrapper.address")
	s.markDirty(DirtyConfig)
	c, ctx := s.client, s.ctx
	go func() {
		var ans configAnswer
		raw, err := c.Call(ctx, http.MethodPut, "/api/v1/config", nil, map[string]any{
			"wrapper": map[string]any{"address": "", "token": ""},
		})
		if err == nil {
			err = json.Unmarshal(raw, &ans)
		}
		s.postIf(ctx, func() {
			delete(cf.Saving, "wrapper.address")
			delete(cf.sent, "wrapper.address")
			s.markDirty(DirtyConfig)
			if err != nil {
				cf.Failed["wrapper.address"] = Reason(err)
				return
			}
			cf.Values, cf.Persisted, cf.PendingRestart, cf.LockedKeys = ans.Config, ans.Persisted, ans.PendingRestart, ans.LockedKeys
			cf.edits++
			s.refreshServer()
			s.WatchServer()
		})
	}()
}

// ForgetRefusal drops the backend's refusal of key's last change, its
// reason and its value, as editing or reverting the field does.
func (cf *Config) ForgetRefusal(key string) {
	delete(cf.Failed, key)
	delete(cf.Refused, key)
}

// Value is key's value, such as "download.cover_size", or nil: the one on
// its way while the backend has not answered.
func (c *Config) Value(key string) any {
	if v, ok := c.pending[key]; ok {
		return v
	}
	section, leaf, ok := strings.Cut(key, ".")
	if !ok {
		return nil
	}
	m, _ := c.Values[section].(map[string]any)
	return m[leaf]
}

// How often the configuration is read while a restart is under way, and for
// how long, as the console waits for the server to come back.
const (
	restartPoll   = 200 * time.Millisecond
	restartWithin = 90 * time.Second
)

// WatchConfig reads the configuration when it has not been read on this
// connection, the last read is older than ServerEvery, or a restart made it
// stale. Views that show it call it every frame, so a change made by
// another client shows while one is on screen.
func (s *Store) WatchConfig() {
	cf := &s.Config
	if s.client == nil || cf.reading ||
		(cf.Values != nil && !cf.stale && s.now().Sub(cf.tried) < ServerEvery) ||
		(cf.Values == nil && cf.Err != "" && s.now().Sub(cf.tried) < ServerEvery) ||
		(cf.stale && s.now().Sub(cf.tried) < restartPoll) {
		return
	}
	cf.reading, cf.tried = true, s.now()
	c, ctx, edits := s.client, s.ctx, cf.edits
	go func() {
		var ans configAnswer
		raw, err := c.Call(ctx, http.MethodGet, "/api/v1/config", nil, nil)
		if err == nil {
			err = json.Unmarshal(raw, &ans)
		}
		s.postIf(ctx, func() {
			cf.reading = false
			wasRestarting := cf.Restarting || cf.stale
			if err != nil {
				if cf.stale && s.now().Sub(cf.restartSince) < restartWithin {
					return
				}
				cf.Err, cf.stale, cf.Restarting = Reason(err), false, false
				s.markDirty(DirtyConfig)
				return
			}
			// If a restart just began and this read hit the old backend before
			// it closed its listener, keep polling until PendingRestart clears.
			if wasRestarting && len(ans.PendingRestart) > 0 && s.now().Sub(cf.restartSince) < restartWithin {
				return
			}
			cf.Err, cf.Restarting, cf.stale = "", false, false
			s.markDirty(DirtyConfig)
			// A change answered while this read was out is newer than it.
			if edits != cf.edits {
				return
			}
			cf.Values, cf.Persisted, cf.PendingRestart, cf.LockedKeys = ans.Config, ans.Persisted, ans.PendingRestart, ans.LockedKeys
			if wasRestarting {
				s.refreshServer()
				s.WatchServer()
			}
		})
	}()
}

// SetConfig sends key's new value, alone: PUT /api/v1/config merges it into
// the rest. The backend answers with the whole configuration, which replaces
// Values; when it refuses, Values keep the old value and Failed says why.
func (s *Store) SetConfig(key string, v any) {
	cf := &s.Config
	section, leaf, ok := strings.Cut(key, ".")
	if s.client == nil || !ok {
		return
	}
	if cf.Saving == nil {
		cf.Saving, cf.Failed, cf.Refused, cf.pending, cf.sent = map[string]bool{}, map[string]string{}, map[string]any{}, map[string]any{}, map[string]time.Time{}
	}
	cf.Saving[key], cf.pending[key], cf.sent[key] = true, v, s.now()
	cf.ForgetRefusal(key)
	s.markDirty(DirtyConfig)
	c, ctx := s.client, s.ctx
	go func() {
		var ans configAnswer
		raw, err := c.Call(ctx, http.MethodPut, "/api/v1/config", nil, map[string]any{section: map[string]any{leaf: v}})
		if err == nil {
			err = json.Unmarshal(raw, &ans)
		}
		s.postIf(ctx, func() {
			delete(cf.Saving, key)
			delete(cf.pending, key)
			delete(cf.sent, key)
			s.markDirty(DirtyConfig)
			if err != nil {
				cf.Failed[key], cf.Refused[key] = Reason(err), v
				return
			}
			cf.Values, cf.Persisted, cf.PendingRestart, cf.LockedKeys = ans.Config, ans.Persisted, ans.PendingRestart, ans.LockedKeys
			cf.edits++
			// Folders and switches show in the server's state, such as
			// the free space of a new downloads folder.
			if key == "download.downloads_dir" || key == "download.temp_dir" {
				s.Server.StorageProbe.Result = nil
				s.Server.StorageProbe.Err = ""
				s.Server.autoProbePending = true
				s.Server.autoProbeAfterSeq = s.Server.readSeq
				s.markDirty(DirtyServer)
			}
			if s.AutoRestart && len(ans.PendingRestart) > 0 {
				s.RestartServer()
			} else {
				s.refreshServer()
			}
		})
	}()
}

// ReloadConfig makes the backend read its config.yaml again.
func (s *Store) ReloadConfig() {
	cf := &s.Config
	if s.client == nil || cf.Reloading {
		return
	}
	cf.Reloading, cf.ReloadSince = true, s.now()
	s.markDirty(DirtyConfig)
	c, ctx := s.client, s.ctx
	go func() {
		var ans configAnswer
		raw, err := c.Call(ctx, http.MethodPost, "/api/v1/config/reload", nil, nil)
		if err == nil {
			err = json.Unmarshal(raw, &ans)
		}
		s.postIf(ctx, func() {
			cf.Reloading, cf.ReloadErr = false, ""
			s.markDirty(DirtyConfig)
			switch {
			case err != nil:
				cf.ReloadErr = Reason(err)
			case ans.ReloadError != "":
				cf.ReloadErr = ans.ReloadError
			default:
				cf.Values, cf.Persisted, cf.PendingRestart, cf.LockedKeys = ans.Config, ans.Persisted, ans.PendingRestart, ans.LockedKeys
				cf.edits++
				s.refreshServer()
			}
		})
	}()
}

// RestartServer asks the backend to stop and start again in place (POST
// /api/v1/system/restart), which applies PendingRestart. The configuration
// is read again once the backend answers.
func (s *Store) RestartServer() {
	cf := &s.Config
	if s.client == nil || cf.Restarting {
		return
	}
	cf.Restarting = true
	cf.restartSince = s.now()
	s.markDirty(DirtyConfig)
	c, ctx := s.client, s.ctx
	go func() {
		_, err := c.Call(ctx, http.MethodPost, "/api/v1/system/restart", nil, nil)
		s.postIf(ctx, func() {
			if err != nil {
				cf.Restarting = false
				s.markDirty(DirtyConfig)
				s.setNotice(locales.StoreServerDidNotRestart(Reason(err)), true)
				return
			}
			// WatchConfig reads again until the restarted backend answers;
			// WatchServer pauses while Restarting is true so the status board
			// never flashes connection-refused errors mid-restart, and refreshes
			// immediately once WatchConfig confirms the new backend is up.
			cf.stale, cf.restartSince = true, s.now()
			s.markDirty(DirtyConfig)
		})
	}()
}

// ResetLibrarySync clears the library sync's anchor of account ("" for the
// default account): its next check records the library as it is then and
// queues nothing.
func (s *Store) ResetLibrarySync(account string) {
	if s.client == nil {
		return
	}
	c, ctx := s.client, s.ctx
	go func() {
		_, err := c.ResetLibrarySync(ctx, account)
		s.postIf(ctx, func() {
			if err != nil {
				s.setNotice(locales.StoreLibrarySyncResetFailed(Reason(err)), true)
				return
			}
			s.setNotice(locales.StoreLibrarySyncResetDone(), false)
			s.refreshServer()
		})
	}()
}

// EnableLibrarySync applies the library-sync onboarding confirmation in strict
// safe order: first clearing anchors for every account in resetAccounts (aborting
// if any reset fails so no stale anchor can trigger unexpected historical
// downloads), then applying account LibrarySync switches, and finally enabling
// library_sync.enabled when enableMaster is true.
func (s *Store) EnableLibrarySync(enableMaster bool, enableAccounts, disableAccounts, resetAccounts []string) {
	if s.client == nil {
		return
	}
	if len(resetAccounts) == 0 && len(enableAccounts) == 0 && len(disableAccounts) == 0 {
		if enableMaster {
			s.SetConfig("library_sync.enabled", true)
		}
		return
	}
	c, ctx := s.client, s.ctx
	resets := append([]string(nil), resetAccounts...)
	enables := append([]string(nil), enableAccounts...)
	disables := append([]string(nil), disableAccounts...)
	s.accountOps++
	s.markDirty(DirtyServer)
	go func() {
		for _, id := range resets {
			if _, err := c.ResetLibrarySync(ctx, id); err != nil {
				s.postIf(ctx, func() {
					s.accountOps--
					s.setNotice(locales.StoreLibrarySyncResetFailed(Reason(err)), true)
					s.refreshServer()
				})
				return
			}
		}
		updated := make([]client.Account, 0, len(enables)+len(disables))
		on, off := true, false
		for _, id := range enables {
			got, err := c.UpdateAccount(ctx, id, client.AccountPatch{LibrarySync: &on})
			if err != nil {
				s.postIf(ctx, func() {
					s.accountOps--
					s.applyUpdatedAccounts(updated)
					s.markDirty(DirtyServer | DirtySearch)
					s.setNotice(locales.StoreAccountDidNotChange(Reason(err)), true)
					s.refreshServer()
				})
				return
			}
			updated = append(updated, got)
		}
		for _, id := range disables {
			got, err := c.UpdateAccount(ctx, id, client.AccountPatch{LibrarySync: &off})
			if err != nil {
				s.postIf(ctx, func() {
					s.accountOps--
					s.applyUpdatedAccounts(updated)
					s.markDirty(DirtyServer | DirtySearch)
					s.setNotice(locales.StoreAccountDidNotChange(Reason(err)), true)
					s.refreshServer()
				})
				return
			}
			updated = append(updated, got)
		}
		s.postIf(ctx, func() {
			s.accountOps--
			s.applyUpdatedAccounts(updated)
			s.markDirty(DirtyServer | DirtySearch)
			if s.Server.Sync != nil && len(resets) > 0 {
				for i := range s.Server.Sync.Accounts {
					if slices.Contains(resets, s.Server.Sync.Accounts[i].AccountID) {
						s.Server.Sync.Accounts[i].AnchorSize = 0
					}
				}
			}
			if enableMaster {
				s.SetConfig("library_sync.enabled", true)
			}
			s.setNotice(locales.StoreLibrarySyncEnabled(), false)
			s.refreshServer()
		})
	}()
}

func (s *Store) applyUpdatedAccounts(updated []client.Account) {
	for _, got := range updated {
		if a := s.account(got.ID); a != nil {
			*a = got
		}
	}
}

// Reason is an error in the backend's words: its message, or the error.
func Reason(err error) string {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Message != "" {
		return apiErr.Message
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return locales.StoreBackendTimeout()
	}
	return err.Error()
}
