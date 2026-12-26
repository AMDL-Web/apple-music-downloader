package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/logging"
)

const secretMask = "..."

// getConfig returns the keys clients can change: the runtime keys as they
// run, and the restart keys as saved in config.yaml, which apply on the next
// start; pending_restart names the ones that differ from the running values.
// The file-only keys (server.listen, database.path) are
// omitted. A hand edit of a runtime key shows after POST /config/reload.
func (s *Server) getConfig(w http.ResponseWriter, r *http.Request) {
	s.writeConfigView(w, nil)
}

// reloadConfig re-reads the config file and applies its runtime-mutable
// fields, then answers like GET /config. A file that cannot be read or does
// not validate leaves the previous snapshot in place; the response is still
// 200 and reload_error says why, because the request itself succeeded.
func (s *Server) reloadConfig(w http.ResponseWriter, r *http.Request) {
	prevWrapper := s.currentConfig().Wrapper
	reloadErr := s.cfg.Reload()
	s.applyLoggingConfig()
	if reloadErr == nil && s.currentConfig().Wrapper != prevWrapper {
		s.applyWrapperConfig(r.Context())
	}
	if reloadErr == nil {
		s.configureMediaCDNAuto()
		s.invalidate(domain.StateConfig, domain.StateSystem, domain.StateLibrarySync, domain.StateWrapper, domain.StateAccounts)
	}
	s.writeConfigView(w, reloadErr)
}

func (s *Server) writeConfigView(w http.ResponseWriter, reloadErr error) {
	s.writeConfigResponse(w, s.savedConfig(), reloadErr)
}

// savedConfig is the live snapshot with the restart and file keys as saved
// in config.yaml (config.Store.Saved).
func (s *Server) savedConfig() config.Config {
	if s.cfg == nil {
		return config.Config{}
	}
	return s.cfg.Saved()
}

// pendingRestart names the keys whose saved value waits for a restart; never
// nil, so it encodes as an array.
func (s *Server) pendingRestart(saved config.Config) []string {
	if s.cfg == nil {
		return []string{}
	}
	if keys := s.cfg.PendingRestart(saved); keys != nil {
		return keys
	}
	return []string{}
}

// lockedKeys returns the editable keys currently pinned by an override layer
// (file, env, or cli).
func (s *Server) lockedKeys() map[string]string {
	if s.cfg == nil {
		return nil
	}
	return s.cfg.LockedKeys()
}

// configView builds the mutable config view returned by GET/PUT/reload
// /api/v1/config. Embedded URL credentials in wrapper.address and
// catalog.proxy are redacted, while wrapper.token is returned verbatim so
// local clients can reveal and edit it in place.
func configView(cfg config.Config) (map[string]any, error) {
	view, err := config.MutableView(cfg)
	if err != nil {
		return nil, err
	}
	if wrapperView, ok := view["wrapper"].(map[string]any); ok {
		if _, ok := wrapperView["address"]; ok {
			wrapperView["address"] = config.RedactWrapperAddress(cfg.Wrapper.Address)
		}
	}
	if catalogView, ok := view["catalog"].(map[string]any); ok {
		if _, ok := catalogView["proxy"]; ok {
			catalogView["proxy"] = config.RedactProxyURL(cfg.Catalog.Proxy)
		}
	}
	return view, nil
}

// redactedConfigView builds the mutable config view with all secrets masked
// (including wrapper.token), for shareable diagnostic exports.
func redactedConfigView(cfg config.Config) (map[string]any, error) {
	view, err := configView(cfg)
	if err != nil {
		return nil, err
	}
	if wrapperView, ok := view["wrapper"].(map[string]any); ok {
		if _, ok := wrapperView["token"]; ok {
			if cfg.Wrapper.Token != "" {
				wrapperView["token"] = secretMask
			} else {
				wrapperView["token"] = ""
			}
		}
	}
	if dlView, ok := view["download"].(map[string]any); ok {
		if _, ok := dlView["alac_repair_remote_token"]; ok {
			if cfg.Download.ALACRepairRemoteToken != "" {
				dlView["alac_repair_remote_token"] = secretMask
			} else {
				dlView["alac_repair_remote_token"] = ""
			}
		}
	}
	return view, nil
}

// writeConfigResponse answers GET, PUT and POST /config/reload alike: the
// ConfigResponse schema for cfg, the configuration as saved.
func (s *Server) writeConfigResponse(w http.ResponseWriter, cfg config.Config, reloadErr error) {
	s.writeConfigResponseExtra(w, cfg, reloadErr, nil)
}

func (s *Server) writeConfigResponseExtra(w http.ResponseWriter, cfg config.Config, reloadErr error, extra map[string]any) {
	view, err := configView(cfg)
	if err != nil {
		writeError(w, http.StatusInternalServerError, CodeInternalError, "render config: "+err.Error())
		return
	}
	resp := map[string]any{
		"config":          view,
		"persisted":       s.cfg != nil && s.cfg.Persistent(),
		"pending_restart": s.pendingRestart(cfg),
	}
	if cfg.Download.MediaCDNAuto {
		resp["media_cdn_status"] = s.mediaCDNAutoStatus(cfg)
	}
	if locked := s.lockedKeys(); len(locked) > 0 {
		resp["locked_keys"] = locked
	}
	if reloadErr != nil {
		resp["reload_error"] = reloadErr.Error()
	}
	for k, v := range extra {
		resp[k] = v
	}
	writeJSON(w, http.StatusOK, resp)
}

// exportConfig returns the versioned portable preferences JSON document
// (excluding machine-local paths, host proxies, remote wrapper credentials,
// logging, and simulation settings) as a downloadable JSON file.
func (s *Server) exportConfig(w http.ResponseWriter, r *http.Request) {
	raw, err := config.MarshalPortableExport(s.savedConfig())
	if err != nil {
		writeError(w, http.StatusInternalServerError, CodeInternalError, "export portable config: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="amdl-config.json"`)
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(raw)
}

// importConfig strictly validates a versioned portable config document,
// rejects unknown or non-portable keys (400), atomically merges unlocked
// portable keys onto the saved configuration (skipping keys locked by
// config.yaml, env, or CLI flags), validates the merged config, persists it,
// and triggers hot-reload invalidations.
func (s *Server) importConfig(w http.ResponseWriter, r *http.Request) {
	var body json.RawMessage
	if !decodeJSONBodyLimit(w, r, &body, false, config.MaxPortableExportBytes) {
		return
	}
	portable, _, err := config.ParsePortableExport(body)
	if err != nil {
		var rejectErr *config.PortableRejectError
		if errors.As(err, &rejectErr) {
			writeErrorDetails(w, http.StatusBadRequest, CodeInvalidRequest, rejectErr.Error(), map[string]any{"keys": rejectErr.Keys})
			return
		}
		writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
		return
	}

	var reject func(http.ResponseWriter)
	var appliedKeys []string
	var skippedLockedKeys []string
	mutated := false
	updated, err := s.cfg.UpdateAndSaveWithLocks(func(current config.Config, lockedMap map[string]string) (config.Config, error) {
		mutated = true
		merged, applied, skipped, err := config.ApplyPortable(current, portable, func(key string) bool {
			_, isLocked := lockedMap[key]
			return isLocked
		})
		if err != nil {
			reject = func(w http.ResponseWriter) {
				var rejectErr *config.PortableRejectError
				if errors.As(err, &rejectErr) {
					writeErrorDetails(w, http.StatusBadRequest, CodeInvalidRequest, rejectErr.Error(), map[string]any{"keys": rejectErr.Keys})
					return
				}
				writeError(w, http.StatusBadRequest, CodeInvalidRequest, err.Error())
			}
			return config.Config{}, err
		}
		if err := merged.Validate(); err != nil {
			reject = func(w http.ResponseWriter) {
				writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
			}
			return config.Config{}, err
		}
		appliedKeys = applied
		skippedLockedKeys = skipped
		return merged, nil
	})
	switch {
	case reject != nil:
		reject(w)
		return
	case errors.Is(err, config.ErrInvalidPersistedConfig):
		writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
		return
	case err != nil && !mutated && !isFileAccessError(err):
		writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, "the config file no longer validates; fix it, then retry: "+err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, CodeInternalError, "persist config: "+err.Error())
		return
	}

	s.configureMediaCDNAuto()
	if len(appliedKeys) > 0 {
		logging.FromContext(r.Context(), s.logger).Debug("portable config imported",
			"applied_keys", appliedKeys,
			"skipped_locked_keys", skippedLockedKeys,
			"pending_restart", s.pendingRestart(updated),
		)
		s.invalidateConfigDomains(appliedKeys, false)
	}
	if appliedKeys == nil {
		appliedKeys = []string{}
	}
	if skippedLockedKeys == nil {
		skippedLockedKeys = []string{}
	}
	s.writeConfigResponseExtra(w, updated, nil, map[string]any{
		"applied_keys":        appliedKeys,
		"skipped_locked_keys": skippedLockedKeys,
	})
}

// updateConfig merges the request body onto the saved config: omitted fields
// keep their current values, present fields (including whole sections) are
// replaced. The merged result must pass full config validation, the same
// Validate a start runs, so a saved value always loads. The file-only keys
// (server.listen, database.path) are rejected, and so is
// wrapper.address while this process runs the wrapper itself. Accepted
// changes are written back to the combined config file; runtime keys apply to
// new requests and newly started jobs at once, restart keys on the next start
// (pending_restart in the response).
func (s *Server) updateConfig(w http.ResponseWriter, r *http.Request) {
	var body json.RawMessage
	if !decodeJSONBody(w, r, &body, false) {
		return
	}
	// Decode, merge, and validate inside the store's atomic update, so two
	// concurrent PUTs can never merge onto the same stale snapshot and
	// silently drop each other's changes. reject carries a request-level
	// failure out of the closure. UpdateAndSave re-reads the file before it
	// calls the closure, so an error with mutated still false is the file
	// itself, not this request.
	var reject func(http.ResponseWriter)
	var prevTempDir string
	var prevWrapper config.WrapperConfig
	var changedKeys []string
	var explicitRPS bool
	var rpsLocked bool
	mutated := false
	updated, err := s.cfg.UpdateAndSaveWithLocks(func(current config.Config, lockedMap map[string]string) (config.Config, error) {
		mutated = true
		prevTempDir = current.Download.TempDir
		prevWrapper = current.Wrapper
		merged := current.Clone()
		decoder := json.NewDecoder(bytes.NewReader(body))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&merged); err != nil {
			reject = func(w http.ResponseWriter) {
				writeError(w, http.StatusBadRequest, jsonErrorCode(err), describeJSONError(err))
			}
			return config.Config{}, err
		}
		var rawWrapper struct {
			Wrapper *struct {
				Token                *string `json:"token"`
				MaxRequestsPerSecond *int    `json:"max_requests_per_second"`
			} `json:"wrapper"`
		}
		_ = json.Unmarshal(body, &rawWrapper)
		explicitToken := rawWrapper.Wrapper != nil && rawWrapper.Wrapper.Token != nil &&
			*rawWrapper.Wrapper.Token != secretMask && strings.TrimSpace(*rawWrapper.Wrapper.Token) != ""
		explicitRPS = rawWrapper.Wrapper != nil && rawWrapper.Wrapper.MaxRequestsPerSecond != nil
		rpsLocked = lockedMap["wrapper.max_requests_per_second"] != ""

		// Preserve saved wrapper credentials when the client sends back the
		// masked token ("...") or redacted address. Only extract embedded URL
		// userinfo and normalize unlocked wrapper fields that were edited:
		// never rewrite a locked startup override (such as bare host:port, a
		// trailing slash, or https://<key>@host) or copy embedded credentials
		// from a locked address into an unlocked database token.
		tokenWasMasked := merged.Wrapper.Token == secretMask
		if tokenWasMasked {
			merged.Wrapper.Token = current.Wrapper.Token
		}
		if current.Wrapper.Address != "" && merged.Wrapper.Address == config.RedactWrapperAddress(current.Wrapper.Address) {
			merged.Wrapper.Address = current.Wrapper.Address
		}
		addrLocked := lockedMap["wrapper.address"] != ""
		tokLocked := lockedMap["wrapper.token"] != ""
		addrChanged := merged.Wrapper.Address != current.Wrapper.Address
		tokChanged := merged.Wrapper.Token != current.Wrapper.Token
		if !addrLocked && !tokLocked && addrChanged && merged.Wrapper.Address != "" && !explicitToken {
			probe := config.NormalizeWrapperConfig(config.WrapperConfig{Address: merged.Wrapper.Address})
			if probe.Token != "" {
				merged.Wrapper.Token = probe.Token
				merged.Wrapper.Address = probe.Address
			}
		}
		if !addrLocked && !tokLocked {
			merged.Wrapper = config.NormalizeWrapperConfig(merged.Wrapper)
		} else {
			if !addrLocked && addrChanged {
				norm := config.NormalizeWrapperConfig(config.WrapperConfig{Address: merged.Wrapper.Address, Token: "keep"})
				merged.Wrapper.Address = norm.Address
			}
			if !tokLocked && tokChanged {
				merged.Wrapper.Token = strings.TrimSpace(merged.Wrapper.Token)
			}
		}
		// Same for catalog.proxy when it contains an embedded password:
		// writing back the redacted URL preserves the saved credentials.
		if current.Catalog.Proxy != "" && merged.Catalog.Proxy == config.RedactProxyURL(current.Catalog.Proxy) {
			merged.Catalog.Proxy = current.Catalog.Proxy
		}
		// Normalize shorthand/flexible cover size inputs (e.g. "2000",
		// "2000 × 2000") into canonical lowercase "{width}x{height}" before
		// lock checks and validation so equivalent shorthand never triggers
		// spurious lock errors and stored values stay canonical.
		if norm, ok := config.NormalizeCoverSize(merged.Download.CoverSize); ok {
			merged.Download.CoverSize = norm
		}
		if merged.Download.EmbedCoverSize != "" {
			if norm, ok := config.NormalizeCoverSize(merged.Download.EmbedCoverSize); ok {
				merged.Download.EmbedCoverSize = norm
			}
		}
		if merged.Download.ArtistSeparator != current.Download.ArtistSeparator {
			err := errors.New("download.artist_separator moved to processing rules; edit the migrated Join list action")
			reject = func(w http.ResponseWriter) {
				writeErrorDetails(w, http.StatusUnprocessableEntity, CodeConfigKeyNotMutable, err.Error(), map[string]any{"keys": []string{"download.artist_separator"}})
			}
			return config.Config{}, err
		}
		if locked := config.RuntimeLockedChanges(current, merged); len(locked) > 0 {
			err := errors.New("fields can only be changed via startup flags, environment variables, or config.yaml and require a restart: " + strings.Join(locked, ", "))
			reject = func(w http.ResponseWriter) {
				writeErrorDetails(w, http.StatusUnprocessableEntity, CodeConfigKeyNotMutable, err.Error(), map[string]any{"keys": locked})
			}
			return config.Config{}, err
		}
		if len(lockedMap) > 0 {
			changedLocked := config.ChangedKeys(current, merged, func(key string) bool {
				_, ok := lockedMap[key]
				return ok
			})
			if len(changedLocked) > 0 {
				lockedBy := make(map[string]string, len(changedLocked))
				parts := make([]string, 0, len(changedLocked))
				for _, k := range changedLocked {
					src := lockedMap[k]
					lockedBy[k] = src
					parts = append(parts, k+" ("+src+")")
				}
				err := errors.New("fields are locked by startup overrides and cannot be changed through the API: " + strings.Join(parts, ", "))
				reject = func(w http.ResponseWriter) {
					writeErrorDetails(w, http.StatusUnprocessableEntity, CodeConfigKeyNotMutable, err.Error(), map[string]any{
						"keys":      changedLocked,
						"locked_by": lockedBy,
					})
				}
				return config.Config{}, err
			}
		}
		if err := merged.Validate(); err != nil {
			reject = func(w http.ResponseWriter) {
				writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
			}
			return config.Config{}, err
		}
		if merged.Download.DownloadsDir != current.Download.DownloadsDir {
			if err := validateConfiguredDir("download.downloads_dir", merged.Download.DownloadsDir, s.dirWritableFn); err != nil {
				reject = func(w http.ResponseWriter) {
					writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
				}
				return config.Config{}, err
			}
		}
		if merged.Download.TempDir != current.Download.TempDir {
			if err := validateConfiguredDir("download.temp_dir", merged.Download.TempDir, s.dirWritableFn); err != nil {
				reject = func(w http.ResponseWriter) {
					writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
				}
				return config.Config{}, err
			}
		}
		changedKeys = config.ChangedKeys(current, merged, func(string) bool { return true })
		return merged, nil
	})
	switch {
	case reject != nil:
		reject(w)
		return
	case errors.Is(err, config.ErrInvalidPersistedConfig):
		writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, err.Error())
		return
	case err != nil && !mutated && !isFileAccessError(err):
		writeError(w, http.StatusUnprocessableEntity, CodeInvalidConfig, "the config file no longer validates; fix it, then retry: "+err.Error())
		return
	case err != nil:
		writeError(w, http.StatusInternalServerError, CodeInternalError, "persist config: "+err.Error())
		return
	}
	// When temp_dir changes to a new path whose parent directory already exists
	// (such as a suggested sibling or hidden same-volume folder), create that
	// single leaf directory best-effort so GET /system immediately inspects it
	// without a transient ENOENT.
	if updated.Download.TempDir != "" && updated.Download.TempDir != prevTempDir {
		ensureLeafDir(updated.Download.TempDir)
	}
	// Another concurrent update may have committed after this one returned;
	// apply the store's final snapshot so an older request cannot restore its
	// logging level after a newer write.
	s.applyLoggingConfig()
	s.configureMediaCDNAuto()
	if updated.Wrapper != prevWrapper {
		endpointAddedOrSwitched := updated.Wrapper.Enabled && strings.TrimSpace(updated.Wrapper.Address) != "" &&
			(updated.Wrapper.Address != prevWrapper.Address || updated.Wrapper.Token != prevWrapper.Token || !prevWrapper.Enabled)
		switch {
		case endpointAddedOrSwitched && !explicitRPS && !rpsLocked && updated.Wrapper.MaxRequestsPerSecond == config.Default().Wrapper.MaxRequestsPerSecond:
			s.setPendingUnlimitedRateInit(updated.Wrapper.Address, updated.Wrapper.Token)
		case endpointAddedOrSwitched || explicitRPS || !updated.Wrapper.Enabled || strings.TrimSpace(updated.Wrapper.Address) == "":
			s.clearPendingUnlimitedRateInit()
		}
		s.applyWrapperConfig(r.Context())
	}
	if len(changedKeys) > 0 {
		logging.FromContext(r.Context(), s.logger).Debug("runtime config updated",
			"keys", changedKeys,
			"pending_restart", s.pendingRestart(updated),
		)
		s.invalidateConfigDomains(changedKeys, updated.Wrapper != prevWrapper)
	}
	s.writeConfigResponse(w, updated, nil)
}

func validateConfiguredDir(key, raw string, writableFn func(string) bool) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%s cannot be empty", key)
	}
	if writableFn == nil {
		writableFn = dirWritable
	}
	abs := domain.AbsolutePath(trimmed)
	cur := filepath.Clean(abs)
	for {
		info, err := os.Stat(cur)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s (%s) is not a directory", key, cur)
			}
			if !writableFn(cur) {
				return fmt.Errorf("%s (%s) is not writable", key, cur)
			}
			return nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s (%s) is not accessible: %w", key, cur, err)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return fmt.Errorf("%s (%s) has no accessible parent directory", key, abs)
		}
		cur = parent
	}
}

func ensureLeafDir(path string) {
	if _, err := os.Stat(path); err == nil {
		return
	}
	parent := filepath.Dir(filepath.Clean(path))
	if info, err := os.Stat(parent); err != nil || !info.IsDir() {
		return
	}
	_ = os.Mkdir(path, 0o755)
}

// isFileAccessError reports an error reading or writing the config file
// itself (permissions, I/O), as opposed to its content not validating.
func isFileAccessError(err error) bool {
	var pathErr *fs.PathError
	return errors.As(err, &pathErr)
}

func (s *Server) applyLoggingConfig() {
	if s.logSystem == nil {
		return
	}
	// The level was validated with the config, so SetLevel cannot fail here.
	_ = s.logSystem.FollowLevel(func() string { return s.currentConfig().Logging.Level })
}

func (s *Server) applyWrapperConfig(ctx context.Context) {
	cfgAware, ok := s.wrapper.(remoteWrapperConfigurer)
	if !ok {
		return
	}
	if err := cfgAware.ConfigureRemote(s.currentConfig().Wrapper); err != nil {
		s.logger.Warn("apply remote wrapper config failed", "error", err)
		return
	}
	if s.tokens != nil {
		s.tokens.RefreshSoon()
	}
	s.syncAccountsNow(ctx)
}
