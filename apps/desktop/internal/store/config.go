package store

import (
	"context"
	"encoding/json"
	"errors"
	"net"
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
	// MediaCDNOptimize tracks the live Apple media CDN edge discovery and
	// throughput benchmark state for download.media_cdn_ip.
	MediaCDNOptimize MediaCDNOptimizeState
	// MediaCDNStatus is the runtime route, separate from the editable IP pool.
	MediaCDNStatus MediaCDNStatus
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
	// restartSince; dirty asks for an immediate read after an SSE
	// state_invalidated beacon or reconnect.
	stale        bool
	dirty        bool
	invSeq       uint64
	restartSince time.Time
	// tried is when the last read started: the next waits ServerEvery,
	// whether it failed or not, as the server's state does, so a change made
	// elsewhere (the console, the CLI) shows within it.
	tried time.Time
	// edits invalidates reads across a successful write or a restart.
	edits uint64
	// Writes return whole snapshots, but only own their key's pending edit.
	// Probe IDs must also survive ClearProbe removing the map entry.
	seq, applied, recoveredSeq uint64
	autoRestartPending         bool
	saves                      map[string]uint64
	// pending holds the values on their way, which Value shows until the
	// backend answers, and sent when each left.
	pending map[string]any
	sent    map[string]time.Time
	// inFlight tracks keys with an active SetConfig PUT; queued coalesces
	// newer SetConfig edits for the same key so rapid toggles never race
	// out of order on the backend.
	inFlight map[string]bool
	queued   map[string]queuedConfigSave
}

type queuedConfigSave struct {
	value any
	seq   uint64
}

// Stale reports whether the configuration was invalidated by a restart, an SSE
// beacon, or a reconnect and should be re-read when watched.
func (cf *Config) Stale() bool { return cf.stale || cf.dirty }

// InvSeq returns a monotonic counter bumped on every config invalidation.
func (cf *Config) InvSeq() uint64 { return cf.invSeq }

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

// MediaCDNStatus describes the backend's choice for the next audio transfer.
type MediaCDNStatus struct {
	State          string `json:"state"`
	EffectiveValue string `json:"effective_value"`
}

// configAnswer is the ConfigResponse schema.
type configAnswer struct {
	Config         map[string]any    `json:"config"`
	MediaCDNStatus MediaCDNStatus    `json:"media_cdn_status"`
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
	seq       uint64
}

const mediaCDNOptimizePollInterval = 250 * time.Millisecond

// MediaCDNOptimizeState tracks GET/POST /api/v1/config/media-cdn/optimize.
type MediaCDNOptimizeState struct {
	Snapshot client.MediaCDNOptimizeSnapshot
	Loaded   bool
	Loading  bool
	Starting bool
	Err      string

	polling bool
	gen     uint64
}

// Running reports whether a media CDN optimization run is currently active.
func (m *MediaCDNOptimizeState) Running() bool {
	return m.Starting || m.Snapshot.State == "running"
}

// Offline reports a temporary loss of all previously visible routes.
func (m *MediaCDNOptimizeState) Offline() bool {
	return m.Snapshot.State == "stale" && m.Snapshot.Note == "offline"
}

// OpenMediaCDNOptimize never displays a cached choice before checking the
// backend. Reuse only results for the same input, including explicit DNS.
func (s *Store) OpenMediaCDNOptimize(currentValue string) {
	m := &s.Config.MediaCDNOptimize
	if m.Running() || s.client == nil {
		return
	}
	if m.Snapshot.State != "completed" && !m.Offline() && m.Snapshot.State != "checking" {
		s.StartMediaCDNOptimize(currentValue)
		return
	}
	m.Snapshot = client.MediaCDNOptimizeSnapshot{State: "checking"}
	s.refreshMediaCDNOptimize(func(next client.MediaCDNOptimizeSnapshot) {
		// The visible drawer owns the single retry after a network change.
		if m.Offline() || next.State == "running" || (next.State == "stale" && next.Note == "network_changed") {
			return
		}
		if next.State != "completed" || next.CurrentValue != currentValue {
			s.StartMediaCDNOptimize(currentValue)
		}
	})
}

// CheckMediaCDNOptimize reads the current result without starting a new run.
// A pending Apply is valid only for the exact measurement the user saw.
func (s *Store) CheckMediaCDNOptimize(apply func()) {
	m := &s.Config.MediaCDNOptimize
	if m.Running() || (apply == nil && m.Loading) {
		return
	}
	if m.Snapshot.State != "completed" && (apply != nil || !m.Offline()) {
		return
	}
	stamp := m.Snapshot.MeasuredAt
	s.refreshMediaCDNOptimize(func(next client.MediaCDNOptimizeSnapshot) {
		if apply != nil && next.State == "completed" && stamp != nil && next.MeasuredAt != nil && next.MeasuredAt.Equal(*stamp) {
			apply()
		}
	})
}

// DismissMediaCDNCheck drops a pending reopen or Apply on drawer close.
func (s *Store) DismissMediaCDNCheck() {
	m := &s.Config.MediaCDNOptimize
	if m.Loading {
		m.gen++
		m.Loading = false
	}
}

func (s *Store) refreshMediaCDNOptimize(then func(client.MediaCDNOptimizeSnapshot)) {
	m := &s.Config.MediaCDNOptimize
	if s.client == nil {
		return
	}
	m.Loading = true
	m.gen++
	gen := m.gen
	c, ctx := s.client, s.ctx
	go func() {
		snap, err := c.GetMediaCDNOptimize(ctx)
		s.postIf(ctx, func() {
			if m.gen != gen {
				return
			}
			m.Loading = false
			if err != nil {
				m.Err = Reason(err)
				m.Snapshot = client.MediaCDNOptimizeSnapshot{}
			} else {
				m.Snapshot = snap
				m.Loaded = true
				m.Err = ""
				if snap.State == "running" {
					s.scheduleMediaCDNOptimizePoll(ctx)
				}
				then(snap)
			}
			s.markDirty(DirtyConfig)
		})
	}()
}

// StartMediaCDNOptimize kicks off POST /api/v1/config/media-cdn/optimize and
// polls until it finishes or is cancelled.
func (s *Store) StartMediaCDNOptimize(currentValue string) {
	m := &s.Config.MediaCDNOptimize
	if s.client == nil || m.Running() {
		return
	}
	m.Loading = false
	m.Starting = true
	m.Snapshot = client.MediaCDNOptimizeSnapshot{CurrentValue: currentValue}
	m.Err = ""
	m.gen++
	gen := m.gen
	s.markDirty(DirtyConfig)
	c, ctx := s.client, s.ctx
	go func() {
		snap, err := c.StartMediaCDNOptimize(ctx, currentValue)
		s.postIf(ctx, func() {
			if m.gen != gen {
				return
			}
			m.Starting = false
			if err != nil {
				m.Err = Reason(err)
			} else {
				m.Snapshot = snap
				m.Loaded = true
				m.Err = ""
				if snap.State == "running" {
					s.scheduleMediaCDNOptimizePoll(ctx)
				}
			}
			s.markDirty(DirtyConfig)
		})
	}()
}

// CancelMediaCDNOptimize calls POST /api/v1/config/media-cdn/optimize/cancel.
func (s *Store) CancelMediaCDNOptimize() {
	m := &s.Config.MediaCDNOptimize
	if s.client == nil {
		return
	}
	m.Starting = false
	m.Loading = false
	m.polling = false
	m.Snapshot = client.MediaCDNOptimizeSnapshot{State: "cancelled"}
	m.gen++
	gen := m.gen
	c, ctx := s.client, s.ctx
	go func() {
		snap, err := c.CancelMediaCDNOptimize(ctx)
		s.postIf(ctx, func() {
			if m.gen != gen {
				return
			}
			if err != nil {
				m.Err = Reason(err)
			} else {
				m.Snapshot = snap
				m.Loaded = true
				m.Err = ""
			}
			s.markDirty(DirtyConfig)
		})
	}()
}

func (s *Store) scheduleMediaCDNOptimizePoll(ctx context.Context) {
	m := &s.Config.MediaCDNOptimize
	if m.polling || ctx == nil || s.client == nil {
		return
	}
	m.polling = true
	m.gen++
	gen := m.gen
	c := s.client
	s.after(mediaCDNOptimizePollInterval, func() {
		if ctx.Err() != nil {
			return
		}
		snap, err := c.GetMediaCDNOptimize(ctx)
		s.postIf(ctx, func() {
			if m.gen != gen {
				return
			}
			m.polling = false
			if err == nil {
				m.Snapshot = snap
				m.Loaded = true
				m.Err = ""
				s.markDirty(DirtyConfig)
				if snap.State == "running" {
					s.scheduleMediaCDNOptimizePoll(ctx)
				}
				return
			}
			// Transient poll failure: retry once if still marked running.
			if m.Snapshot.State == "running" {
				s.scheduleMediaCDNOptimizePoll(ctx)
			}
		})
	})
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
	cf.seq++
	seq := cf.seq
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

func (cf *Config) beginSave(key string, now time.Time) uint64 {
	if cf.Saving == nil {
		cf.Saving, cf.Failed, cf.Refused = map[string]bool{}, map[string]string{}, map[string]any{}
		cf.pending, cf.sent = map[string]any{}, map[string]time.Time{}
	}
	if cf.saves == nil {
		cf.saves = make(map[string]uint64)
	}
	cf.seq++
	cf.saves[key], cf.Saving[key], cf.sent[key] = cf.seq, true, now
	cf.ForgetRefusal(key)
	return cf.seq
}

func (cf *Config) finishSave(key string, seq uint64) bool {
	if cf.saves[key] != seq {
		return false
	}
	delete(cf.saves, key)
	delete(cf.Saving, key)
	delete(cf.sent, key)
	delete(cf.pending, key)
	return true
}

// A late success may have reached the server last. Reconcile on the next
// watch instead of rolling back other keys with its full response.
func (cf *Config) acceptWrite(seq uint64, ans configAnswer) bool {
	cf.edits++
	if seq < cf.applied {
		cf.tried = time.Time{}
		cf.dirty = true
		cf.invSeq++
		return false
	}
	cf.applied = seq
	cf.Err = ""
	cf.Values, cf.Persisted, cf.PendingRestart, cf.LockedKeys = ans.Config, ans.Persisted, ans.PendingRestart, ans.LockedKeys
	cf.MediaCDNStatus = ans.MediaCDNStatus
	return true
}

// SetRemoteWrapper saves wrapper.address and wrapper.token atomically,
// enabling the remote wrapper unless wrapper.enabled is locked by an override.
func (s *Store) SetRemoteWrapper(address, token string, done func(err string)) {
	s.SetRemoteWrapperWithRateLimit(address, token, nil, done)
}

// SetRemoteWrapperWithRateLimit saves wrapper.address and wrapper.token
// atomically, optionally setting wrapper.max_requests_per_second (for example
// 0 when connecting an explicit "unlimited" tier backend) unless locked.
func (s *Store) SetRemoteWrapperWithRateLimit(address, token string, maxRPS *int, done func(err string)) {
	patch := map[string]any{"address": address}
	if s.Config.LockedBy("wrapper.enabled") == "" {
		patch["enabled"] = true
	}
	if s.Config.LockedBy("wrapper.token") == "" {
		patch["token"] = token
	}
	if maxRPS != nil && s.Config.LockedBy("wrapper.max_requests_per_second") == "" {
		patch["max_requests_per_second"] = *maxRPS
	}
	s.saveRemoteWrapper(patch, done)
}

// ClearRemoteWrapper clears both wrapper.address and wrapper.token in one PUT,
// and restores wrapper.enabled to true if it was paused and unlocked so the
// next configured address activates immediately.
func (s *Store) ClearRemoteWrapper() {
	s.Config.ClearProbe("wrapper.address")
	patch := map[string]any{"address": "", "token": ""}
	if enabled, ok := s.Config.Value("wrapper.enabled").(bool); ok && !enabled && s.Config.LockedBy("wrapper.enabled") == "" {
		patch["enabled"] = true
	}
	s.saveRemoteWrapper(patch, nil)
}

// ErrSaveSuperseded is passed to a remote-wrapper save callback when a newer
// write to wrapper.address supersedes the in-flight request before it returns.
const ErrSaveSuperseded = "save superseded"

func (s *Store) saveRemoteWrapper(patch map[string]any, done func(string)) {
	const key = "wrapper.address"
	cf := &s.Config
	if s.client == nil {
		if done != nil {
			done(locales.StoreNotConnected())
		}
		return
	}
	seq := cf.beginSave(key, s.now())
	delete(cf.queued, key)
	delete(cf.pending, key)
	cf.ForgetRefusal("wrapper.token")
	if _, hasToken := patch["token"]; hasToken {
		delete(cf.queued, "wrapper.token")
		delete(cf.pending, "wrapper.token")
		delete(cf.saves, "wrapper.token")
		delete(cf.Saving, "wrapper.token")
		delete(cf.sent, "wrapper.token")
	}
	if _, hasEnabled := patch["enabled"]; hasEnabled {
		cf.ForgetRefusal("wrapper.enabled")
		delete(cf.queued, "wrapper.enabled")
		delete(cf.pending, "wrapper.enabled")
		delete(cf.saves, "wrapper.enabled")
		delete(cf.Saving, "wrapper.enabled")
		delete(cf.sent, "wrapper.enabled")
	}
	if _, hasRPS := patch["max_requests_per_second"]; hasRPS {
		cf.ForgetRefusal("wrapper.max_requests_per_second")
		delete(cf.queued, "wrapper.max_requests_per_second")
		delete(cf.pending, "wrapper.max_requests_per_second")
		delete(cf.saves, "wrapper.max_requests_per_second")
		delete(cf.Saving, "wrapper.max_requests_per_second")
		delete(cf.sent, "wrapper.max_requests_per_second")
	}
	s.markDirty(DirtyConfig)
	c, ctx := s.client, s.ctx
	go func() {
		var ans configAnswer
		raw, err := c.Call(ctx, http.MethodPut, "/api/v1/config", nil, map[string]any{"wrapper": patch})
		if err == nil {
			err = json.Unmarshal(raw, &ans)
		}
		s.postIf(ctx, func() {
			if !cf.finishSave(key, seq) {
				if err == nil {
					cf.tried = time.Time{}
					cf.dirty = true
					cf.invSeq++
					s.refreshServer()
					s.WatchServer()
				}
				if done != nil {
					done(ErrSaveSuperseded)
				}
				return
			}
			s.markDirty(DirtyConfig)
			if err != nil {
				cf.Failed[key] = Reason(err)
			} else {
				cf.acceptWrite(seq, ans)
				s.refreshServer()
				s.WatchServer()
			}
			if done != nil {
				done(cf.Failed[key])
			}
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

// WatchConfig reads the configuration on first load, immediately when an SSE
// beacon/reconnect marks it dirty, during a restart (restartPoll), or after
// ServerEvery when SSE is not live.
func (s *Store) WatchConfig() {
	cf := &s.Config
	if s.client == nil || cf.reading || (cf.Restarting && !cf.stale) {
		return
	}
	if cf.stale {
		if s.now().Sub(cf.tried) < restartPoll {
			return
		}
	} else if !cf.dirty {
		if s.Conn.Phase == client.Live {
			if cf.Values != nil {
				return
			}
			if cf.Err != "" && s.now().Sub(cf.tried) < ServerEvery {
				return
			}
		} else {
			if cf.Values != nil && s.now().Sub(cf.tried) < ServerEvery {
				return
			}
			if cf.Values == nil && cf.Err != "" && s.now().Sub(cf.tried) < ServerEvery {
				return
			}
		}
	}
	cf.reading, cf.dirty, cf.tried = true, false, s.now()
	c, ctx, edits := s.client, s.ctx, cf.edits
	go func() {
		var ans configAnswer
		raw, err := c.Call(ctx, http.MethodGet, "/api/v1/config", nil, nil)
		if err == nil {
			err = json.Unmarshal(raw, &ans)
		}
		s.postIf(ctx, func() {
			cf.reading = false
			if edits != cf.edits {
				if cf.dirty && !cf.stale && !cf.Restarting && s.client != nil {
					s.WatchConfig()
				}
				return
			}
			wasRestarting := cf.Restarting || cf.stale
			if err != nil {
				if cf.stale && s.now().Sub(cf.restartSince) < restartWithin {
					return
				}
				cf.Err, cf.stale, cf.Restarting = Reason(err), false, false
				s.markDirty(DirtyConfig)
				if cf.dirty && s.client != nil {
					s.WatchConfig()
				}
				return
			}
			// If a restart just began and this read hit the old backend before
			// it closed its listener, keep polling until PendingRestart clears.
			if wasRestarting && len(ans.PendingRestart) > 0 && s.now().Sub(cf.restartSince) < restartWithin {
				return
			}
			cf.Err, cf.Restarting, cf.stale = "", false, false
			s.markDirty(DirtyConfig)
			cf.Values, cf.Persisted, cf.PendingRestart, cf.LockedKeys = ans.Config, ans.Persisted, ans.PendingRestart, ans.LockedKeys
			cf.MediaCDNStatus = ans.MediaCDNStatus
			if wasRestarting {
				// The recovered backend has applied every pre-restart snapshot.
				cf.seq++
				cf.applied, cf.recoveredSeq = cf.seq, cf.seq
				cf.autoRestartPending = false
				s.refreshServer()
				s.WatchServer()
			} else if cf.autoRestartPending {
				cf.autoRestartPending = false
				if s.AutoRestart && len(ans.PendingRestart) > 0 {
					s.RestartServer()
				}
			}
			// An invalidation arrived while this read was in flight: issue one
			// coalesced follow-up read so external updates are not dropped.
			if cf.dirty && !cf.stale && !cf.Restarting && s.client != nil {
				s.WatchConfig()
			}
		})
	}()
}

// SetConfig sends key's new value, alone: PUT /api/v1/config merges it into
// the rest. Rapid writes to the same key coalesce behind the active PUT so
// they always reach the backend in order without disabling controls while
// saving. The backend answers with the whole configuration, which replaces
// Values; when it refuses, Values keep the old value and Failed says why.
func (s *Store) SetConfig(key string, v any) {
	cf := &s.Config
	section, leaf, ok := strings.Cut(key, ".")
	if s.client == nil || !ok {
		return
	}
	seq := cf.beginSave(key, s.now())
	cf.pending[key] = v
	s.markDirty(DirtyConfig)
	if cf.inFlight[key] {
		if cf.queued == nil {
			cf.queued = make(map[string]queuedConfigSave)
		}
		cf.queued[key] = queuedConfigSave{value: v, seq: seq}
		return
	}
	if cf.inFlight == nil {
		cf.inFlight = make(map[string]bool)
	}
	cf.inFlight[key] = true
	s.sendConfig(key, section, leaf, v, seq)
}

func (s *Store) sendConfig(key, section, leaf string, v any, seq uint64) {
	cf := &s.Config
	c, ctx := s.client, s.ctx
	go func() {
		var ans configAnswer
		raw, err := c.Call(ctx, http.MethodPut, "/api/v1/config", nil, map[string]any{section: map[string]any{leaf: v}})
		if err == nil {
			err = json.Unmarshal(raw, &ans)
		}
		s.postIf(ctx, func() {
			if q, ok := cf.queued[key]; ok {
				delete(cf.queued, key)
				if cf.saves[key] == q.seq {
					if err == nil {
						cf.acceptWrite(seq, ans)
						s.markDirty(DirtyConfig)
					}
					if s.client != nil {
						s.sendConfig(key, section, leaf, q.value, q.seq)
						return
					}
				}
			}
			delete(cf.inFlight, key)
			if !cf.finishSave(key, seq) {
				return
			}
			s.markDirty(DirtyConfig)
			if err != nil {
				cf.Failed[key], cf.Refused[key] = Reason(err), v
				return
			}
			current := cf.acceptWrite(seq, ans)
			if key == "wrapper.address" {
				cf.ForgetRefusal("wrapper.token")
			}
			// Folders and switches show in the server's state, such as
			// the free space of a new downloads folder.
			if key == "download.downloads_dir" || key == "download.temp_dir" {
				s.Server.invalidateStorageProbe()
				s.Server.autoProbePending = true
				s.markDirty(DirtyServer)
			}
			if current && s.AutoRestart && len(ans.PendingRestart) > 0 {
				s.RestartServer()
			} else {
				if !current && s.AutoRestart && !cf.Restarting && seq > cf.recoveredSeq && len(ans.PendingRestart) > 0 {
					cf.autoRestartPending = true
				}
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
	cf.seq++
	seq := cf.seq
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
				cf.acceptWrite(seq, ans)
				s.refreshServer()
			}
		})
	}()
}

// ImportConfig sends a portable configuration JSON payload to
// POST /api/v1/config/import, updates the live store snapshot on success, and
// restarts the embedded backend automatically when restart-class keys changed
// in AutoRestart mode.
func (s *Store) ImportConfig(raw []byte, done func(client.ConfigImportResult, error)) {
	cf := &s.Config
	if s.client == nil {
		if done != nil {
			done(client.ConfigImportResult{}, errors.New("backend is offline"))
		}
		return
	}
	cf.seq++
	seq := cf.seq
	c, ctx := s.client, s.ctx
	go func() {
		res, err := c.ImportConfig(ctx, raw)
		s.postIf(ctx, func() {
			if err == nil {
				ans := configAnswer{
					Config:         res.Config,
					Persisted:      res.Persisted,
					PendingRestart: res.PendingRestart,
					LockedKeys:     res.LockedKeys,
				}
				if res.MediaCDNStatus != nil {
					ans.MediaCDNStatus = MediaCDNStatus{
						State:          res.MediaCDNStatus.State,
						EffectiveValue: res.MediaCDNStatus.EffectiveValue,
					}
				}
				cf.acceptWrite(seq, ans)
				s.markDirty(DirtyConfig)
				if s.AutoRestart && len(res.PendingRestart) > 0 {
					s.RestartServer()
				} else {
					s.refreshServer()
				}
			}
			if done != nil {
				done(res, err)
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
	cf.edits++
	cf.autoRestartPending = false
	cf.Restarting = true
	s.refreshServer()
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

// LibrarySyncEnabling reports whether an EnableLibrarySync sequence is running.
func (s *Store) LibrarySyncEnabling() bool { return s.librarySyncEnabling }

// EnableLibrarySync applies the library-sync onboarding confirmation in strict
// safe order: first clearing anchors for every account in resetAccounts (aborting
// if any reset fails so no stale anchor can trigger unexpected historical
// downloads), then applying account LibrarySync switches, and finally enabling
// library_sync.enabled when enableMaster is true.
func (s *Store) EnableLibrarySync(enableMaster bool, enableAccounts, disableAccounts, resetAccounts []string) {
	if s.client == nil || s.librarySyncEnabling {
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
	s.librarySyncSeq++
	seq := s.librarySyncSeq
	s.librarySyncEnabling = true
	s.accountOps++
	s.markDirty(DirtyServer)
	finish := func(updated []client.Account) {
		if s.librarySyncSeq == seq {
			s.librarySyncEnabling = false
		}
		s.accountOps--
		if len(updated) > 0 {
			s.accountsVersion++
			s.applyUpdatedAccounts(updated)
		}
	}
	go func() {
		for _, id := range resets {
			if _, err := c.ResetLibrarySync(ctx, id); err != nil {
				s.postIf(ctx, func() {
					finish(nil)
					s.markDirty(DirtyServer)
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
					finish(updated)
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
					finish(updated)
					s.markDirty(DirtyServer | DirtySearch)
					s.setNotice(locales.StoreAccountDidNotChange(Reason(err)), true)
					s.refreshServer()
				})
				return
			}
			updated = append(updated, got)
		}
		s.postIf(ctx, func() {
			finish(updated)
			s.markDirty(DirtyServer | DirtySearch)
			if s.Server.Sync != nil && len(resets) > 0 {
				for i := range s.Server.Sync.Accounts {
					if slices.Contains(resets, s.Server.Sync.Accounts[i].AccountID) {
						s.Server.Sync.Accounts[i].AnchorSize = 0
					}
				}
			}
			masterOn := enableMaster
			if enableMaster {
				s.SetConfig("library_sync.enabled", true)
			} else if v, ok := s.Config.Value("library_sync.enabled").(bool); ok {
				masterOn = v
			} else if s.Server.Sync != nil {
				masterOn = s.Server.Sync.Enabled
			}
			if masterOn {
				s.setNotice(locales.StoreLibrarySyncEnabled(), false)
			} else {
				s.setNotice(locales.SyncGuideAlsoEnableMasterHelp(), false)
			}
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

// ErrorKind classifies user-facing backend and transport failures so screens
// (search, links, status) choose accurate titles instead of blaming Apple Music.
type ErrorKind int

const (
	ErrKindUnknown ErrorKind = iota
	ErrKindUnreachable
	ErrKindRateLimit
	ErrKindServer
	ErrKindTimeout
	ErrKindNotFound
	ErrKindAccount
	ErrKindUpstream
)

// ClassifyError maps a backend or transport error into an ErrorKind.
func ClassifyError(err error) ErrorKind {
	if err == nil {
		return ErrKindUnknown
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ErrKindTimeout
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return ErrKindTimeout
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		lower := strings.ToLower(apiErr.Message)
		switch {
		case apiErr.Status == http.StatusTooManyRequests || apiErr.Code == "rate_limited":
			return ErrKindRateLimit
		case apiErr.Code == "catalog_not_found":
			return ErrKindNotFound
		case apiErr.Code == "upstream_timeout" || apiErr.Status == http.StatusGatewayTimeout:
			return ErrKindTimeout
		case strings.Contains(lower, "the apple music engine is not ready"),
			strings.Contains(lower, "no logged-in account"),
			strings.Contains(lower, "native apple music engine unavailable"):
			return ErrKindAccount
		case apiErr.Status == http.StatusBadGateway || apiErr.Status == http.StatusServiceUnavailable:
			if strings.Contains(lower, "apple music") || strings.Contains(lower, "catalog") {
				return ErrKindUpstream
			}
			return ErrKindUnreachable
		case apiErr.Status >= 500:
			return ErrKindServer
		}
		return ErrKindUnknown
	}
	lower := strings.ToLower(err.Error())
	switch {
	case strings.Contains(lower, "context deadline exceeded"),
		strings.Contains(lower, "client.timeout"),
		strings.Contains(lower, "i/o timeout"),
		strings.Contains(lower, "did not answer within"):
		return ErrKindTimeout
	case strings.Contains(lower, "connection refused"),
		strings.Contains(lower, "connectex"),
		strings.Contains(lower, "no such host"),
		strings.Contains(lower, "fetch() failed"),
		strings.Contains(lower, "failed to fetch"),
		strings.Contains(lower, "typeerror: load failed"),
		strings.Contains(lower, "network is unreachable"),
		strings.Contains(lower, "broken pipe"),
		strings.Contains(lower, "connection reset"),
		strings.Contains(lower, "unexpected eof"),
		strings.Contains(lower, "dial tcp"),
		strings.Contains(lower, "eof"):
		return ErrKindUnreachable
	}
	return ErrKindUnknown
}

func isFeatureAbsentErr(err error) bool {
	var apiErr *client.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	return apiErr.Status == http.StatusNotFound || apiErr.Code == "feature_unavailable"
}

// Reason turns a backend or transport error into a concise localized message,
// avoiding raw Go net/http URLs, Wasm fetch() exceptions, and untranslated
// engine errors.
func Reason(err error) string {
	if err == nil {
		return ""
	}
	var apiErr *client.APIError
	if errors.As(err, &apiErr) {
		switch {
		case apiErr.Status == http.StatusTooManyRequests || apiErr.Code == "rate_limited":
			return locales.ErrRateLimited()
		case apiErr.Code == "catalog_not_found":
			if apiErr.Message != "" {
				if friendly := FriendlyDownloadError(apiErr.Message); friendly != apiErr.Message {
					return friendly
				}
			}
			return locales.ErrCatalogNotFound()
		case apiErr.Code == "upstream_timeout" || apiErr.Status == http.StatusGatewayTimeout:
			return locales.ErrCatalogTimeout()
		}
		if apiErr.Message != "" {
			if apiErr.Status == http.StatusBadGateway || apiErr.Status == http.StatusServiceUnavailable {
				if isRawHTTPErrorText(apiErr.Message) {
					return locales.ErrServerUnreachable()
				}
			}
			if apiErr.Status >= 500 && isRawHTTPErrorText(apiErr.Message) {
				return locales.ErrServerError()
			}
			lower := strings.ToLower(apiErr.Message)
			switch {
			case strings.Contains(lower, "the apple music engine is not ready"),
				strings.Contains(lower, "no logged-in account"),
				strings.Contains(lower, "native apple music engine unavailable"),
				strings.Contains(lower, "requires a media-user-token"):
				return locales.DownloadErrNoAccount()
			case strings.Contains(lower, "the apple music catalog did not answer within"):
				return locales.ErrCatalogTimeout()
			}
			if reCatalogMissing.MatchString(apiErr.Message) {
				return FriendlyDownloadError(apiErr.Message)
			}
			return apiErr.Message
		}
		switch apiErr.Status {
		case http.StatusBadGateway, http.StatusServiceUnavailable:
			return locales.ErrServerUnreachable()
		default:
			if apiErr.Status >= 500 {
				return locales.ErrServerError()
			}
		}
	}
	switch ClassifyError(err) {
	case ErrKindTimeout:
		return locales.StoreBackendTimeout()
	case ErrKindUnreachable:
		return locales.ErrServerUnreachable()
	case ErrKindRateLimit:
		return locales.ErrRateLimited()
	case ErrKindServer:
		return locales.ErrServerError()
	}
	return FriendlyDownloadError(err.Error())
}

func isRawHTTPErrorText(msg string) bool {
	lower := strings.ToLower(strings.TrimSpace(msg))
	if lower == "" {
		return true
	}
	for _, prefix := range []string{"http 5", "http 429", "bad gateway", "service unavailable", "internal server error", "gateway timeout", "<html>", "<!doctype"} {
		if strings.HasPrefix(lower, prefix) || strings.Contains(lower, "connection refused") {
			return true
		}
	}
	return false
}
