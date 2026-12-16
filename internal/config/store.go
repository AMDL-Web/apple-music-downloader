package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// Lock source identifiers reported by Store.LockedKeys and GET /api/v1/config.
const (
	LockFile = "file"
	LockEnv  = "env"
	LockCLI  = "cli"
)

// ErrInvalidPersistedConfig wraps a validation error when saving unlocked keys
// to amdl.db would leave the persisted database configuration invalid if active
// startup overrides (config.yaml / env) were later removed.
var ErrInvalidPersistedConfig = errors.New("saved database configuration would be invalid without startup overrides")

// Backend persists editable configuration keys in SQLite (amdl.db).
type Backend interface {
	LoadRuntimeConfig(ctx context.Context) (map[string]json.RawMessage, error)
	SaveRuntimeConfig(ctx context.Context, entries map[string]json.RawMessage) error
}

// storeState is swapped atomically so live config readers and lock checks
// always observe a consistent pair.
type storeState struct {
	cfg        Config
	lockedKeys map[string]string
	fileExists bool
}

// Store holds the live configuration shared by every component that must
// observe runtime changes after startup. Get returns the current snapshot by
// value; callers must treat slices inside it as read-only, because mutating
// them in place would race with concurrent readers of the same snapshot.
//
// In SQLite-backed mode (NewLayeredStore), amdl.db is the single source of
// truth for editable keys while optional config.yaml, AMDL_* environment
// variables, and CLI flags act as read-only override layers
// (precedence: CLI > env > optional config.yaml > amdl.db > defaults).
// NewFileStore creates a legacy file-backed Store (kept for unit tests), and
// NewStore creates an in-memory Store for tests.
type Store struct {
	state atomic.Pointer[storeState]

	// backend persists editable keys in amdl.db; nil for in-memory or legacy
	// file-only stores.
	backend Backend

	// path is the optional override/bootstrap config.yaml path; empty when
	// running purely from amdl.db or in memory.
	path string

	// Process-scoped override layers (immutable after startup).
	envOverrides map[string]json.RawMessage
	cliOverrides map[string]json.RawMessage

	// saveMu serializes Reload, UpdateAndSave and Saved so reads, writes and
	// snapshot swaps never interleave.
	saveMu sync.Mutex

	// dbCfg caches Default() overlaid with amdl.db's runtime_config (updated on
	// UpdateAndSave and Reload). Guarded by saveMu.
	dbCfg Config

	// savedCache avoids re-reading and re-parsing config.yaml on repeated
	// Saved() calls (e.g. GET /config or /system) when the file's mtime and
	// size have not changed. Guarded by saveMu.
	savedCached   bool
	savedModTime  time.Time
	savedSize     int64
	savedCfg      Config
	savedExplicit map[string]bool
}

// NewStore returns an in-memory Store holding cfg.
func NewStore(cfg Config) *Store {
	s := &Store{}
	s.Set(cfg)
	return s
}

// FileStoreOptions configures a legacy file-backed Store.
type FileStoreOptions struct{}

// NewFileStore returns a Store holding cfg and backed by the config file at
// path.
func NewFileStore(cfg Config, path string) *Store {
	return NewFileStoreWithOptions(cfg, path, FileStoreOptions{})
}

// NewFileStoreWithOptions returns a Store backed by path.
func NewFileStoreWithOptions(cfg Config, path string, _ FileStoreOptions) *Store {
	s := &Store{path: path}
	s.Set(cfg)
	return s
}

// LayeredStoreOptions configures a SQLite-backed Store with optional override
// layers (CLI > env > optional config.yaml > amdl.db > defaults).
type LayeredStoreOptions struct {
	Backend      Backend
	DBBaseline   Config
	FilePath     string
	FileExists   bool
	FileExplicit map[string]bool
	FileCfg      Config
	EnvOverrides map[string]json.RawMessage
	CLIOverrides map[string]json.RawMessage
}

// NewLayeredStore builds a SQLite-backed Store with live as its initial running
// snapshot and opts describing its persistence backend and override layers.
func NewLayeredStore(live Config, opts LayeredStoreOptions) *Store {
	live = live.Clone()
	s := &Store{
		backend:       opts.Backend,
		path:          opts.FilePath,
		dbCfg:         opts.DBBaseline.Clone(),
		envOverrides:  cloneRawMap(opts.EnvOverrides),
		cliOverrides:  cloneRawMap(opts.CLIOverrides),
		savedCfg:      opts.FileCfg.Clone(),
		savedExplicit: maps.Clone(opts.FileExplicit),
	}
	fileExists := opts.FileExists || len(opts.FileExplicit) > 0
	if !fileExists && s.path != "" {
		if _, err := os.Stat(s.path); err == nil {
			fileExists = true
		}
	}
	locked := s.computeLockedKeys(opts.FileExplicit)
	s.state.Store(&storeState{cfg: live, lockedKeys: locked, fileExists: fileExists})
	return s
}

// Path is the active config.yaml path, or "" when no config file is active.
func (s *Store) Path() string {
	if s.backend != nil {
		if st := s.state.Load(); st == nil || !st.fileExists {
			return ""
		}
	}
	return s.path
}

// Persistent reports whether updates are persisted across restarts (in amdl.db
// or, for legacy stores, config.yaml).
func (s *Store) Persistent() bool {
	return s.backend != nil || s.path != ""
}

// Get returns the current live snapshot.
func (s *Store) Get() Config {
	return s.state.Load().cfg
}

// LockedKeys returns a copy of the editable keys currently pinned by an
// override layer (file, env, or cli). Never returns nil.
func (s *Store) LockedKeys() map[string]string {
	st := s.state.Load()
	if len(st.lockedKeys) == 0 {
		return map[string]string{}
	}
	return maps.Clone(st.lockedKeys)
}

// Set replaces the live snapshot without touching persistence.
func (s *Store) Set(cfg Config) {
	cfg = cfg.Clone()
	var locked map[string]string
	var fileExists bool
	if prev := s.state.Load(); prev != nil {
		fileExists = prev.fileExists
		if len(prev.lockedKeys) > 0 {
			locked = maps.Clone(prev.lockedKeys)
		} else {
			locked = s.computeLockedKeys(nil)
		}
	} else {
		locked = s.computeLockedKeys(nil)
	}
	s.state.Store(&storeState{cfg: cfg, lockedKeys: locked, fileExists: fileExists})
}

// UpdateAndSave applies mutate and persists the result.
func (s *Store) UpdateAndSave(mutate func(current Config) (Config, error)) (Config, error) {
	return s.UpdateAndSaveWithLocks(func(current Config, _ map[string]string) (Config, error) {
		return mutate(current)
	})
}

// UpdateAndSaveWithLocks applies mutate with both the current saved config view
// and the current locked-key map under saveMu, persists unlocked changed keys
// to amdl.db (or config.yaml for legacy file-only stores), and atomically
// updates the live snapshot's runtime fields.
func (s *Store) UpdateAndSaveWithLocks(mutate func(current Config, locked map[string]string) (Config, error)) (Config, error) {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	if s.backend != nil {
		return s.updateAndSaveLayeredLocked(mutate)
	}
	return s.updateAndSaveFileLocked(mutate)
}

func (s *Store) updateAndSaveLayeredLocked(mutate func(current Config, locked map[string]string) (Config, error)) (Config, error) {
	live := s.Get().Clone()
	fileCfg, fileExplicit, fileExists, err := s.readOverrideFileLocked()
	if err != nil {
		return Config{}, err
	}
	locked := s.computeLockedKeys(fileExplicit)
	base, err := s.composeLocked(s.dbCfg, fileCfg, fileExplicit)
	if err != nil {
		return Config{}, err
	}

	updated, err := mutate(base.Clone(), maps.Clone(locked))
	if err != nil {
		return Config{}, err
	}
	// Keep bootstrap and locked keys identical to base so locked override
	// values never leak into amdl.db or get overwritten.
	copyFields(&updated, base, func(key string) bool {
		if !isEditable(key) {
			return true
		}
		_, isLocked := locked[key]
		return isLocked
	})

	changed, err := ChangedEditableEntries(base, updated, func(key string) bool {
		_, isLocked := locked[key]
		return !isLocked
	})
	if err != nil {
		return Config{}, err
	}
	if len(changed) > 0 {
		// Ensure the persisted DB baseline stays self-consistently valid even
		// if optional startup overrides (config.yaml / env) are later removed.
		nextDB := s.dbCfg.Clone()
		copyFields(&nextDB, updated, func(key string) bool {
			_, ok := changed[key]
			return ok
		})
		if err := nextDB.Validate(); err != nil {
			return Config{}, fmt.Errorf("%w: %w", ErrInvalidPersistedConfig, err)
		}
		if err := s.backend.SaveRuntimeConfig(context.Background(), changed); err != nil {
			return Config{}, err
		}
		s.dbCfg = nextDB
	}

	// Publish all validated runtime keys together (including any newly-edited
	// file overrides that updated was validated against) so live never mixes
	// old and new cross-field values.
	copyFields(&live, updated, isRuntime)
	s.state.Store(&storeState{cfg: live, lockedKeys: locked, fileExists: fileExists})
	return updated, nil
}

func (s *Store) updateAndSaveFileLocked(mutate func(current Config, locked map[string]string) (Config, error)) (Config, error) {
	live := s.Get().Clone()
	base, err := s.readLegacyFileLocked(live.Clone(), func(string) bool { return true }, true)
	if err != nil {
		return Config{}, err
	}
	locked := s.computeLockedKeys(nil)
	updated, err := mutate(base.Clone(), maps.Clone(locked))
	if err != nil {
		return Config{}, err
	}
	copyFields(&updated, base, func(key string) bool { return !isEditable(key) })
	if s.path != "" {
		if err := saveEditableFields(s.path, updated); err != nil {
			return Config{}, err
		}
		s.savedCached = false
	}
	copyFields(&live, updated, isRuntime)
	s.state.Store(&storeState{cfg: live, lockedKeys: locked})
	return updated, nil
}

// Reload re-reads amdl.db (when SQLite-backed) and any optional config.yaml,
// recomputes the effective runtime snapshot and locked keys, and atomically
// swaps them in. When a key is removed from config.yaml, it falls back to its
// amdl.db value (then Default). When config.yaml cannot be read or fails
// validation, the previous snapshot stays active and the error is returned.
func (s *Store) Reload() error {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.savedCached = false
	if s.backend != nil {
		return s.reloadLayeredLocked()
	}
	cfg, err := s.readLegacyFileLocked(s.Get().Clone(), isRuntime, false)
	if err != nil {
		return err
	}
	s.state.Store(&storeState{cfg: cfg, lockedKeys: s.computeLockedKeys(nil)})
	return nil
}

func (s *Store) reloadLayeredLocked() error {
	dbEntries, err := s.backend.LoadRuntimeConfig(context.Background())
	if err != nil {
		return err
	}
	nextDB, _, err := ApplyDBEntries(Default(), dbEntries)
	if err != nil {
		return err
	}
	fileCfg, fileExplicit, fileExists, err := s.readOverrideFileLocked()
	if err != nil {
		return err
	}
	effective, err := s.composeLocked(nextDB, fileCfg, fileExplicit)
	if err != nil {
		return err
	}
	if err := effective.Validate(); err != nil {
		return err
	}
	live := s.Get().Clone()
	copyFields(&live, effective, isRuntime)
	s.dbCfg = nextDB
	s.savedCfg = fileCfg
	s.savedExplicit = maps.Clone(fileExplicit)
	s.state.Store(&storeState{cfg: live, lockedKeys: s.computeLockedKeys(fileExplicit), fileExists: fileExists})
	return nil
}

// Saved returns the configuration the next start will run with, as far as it
// differs from the running one: the live snapshot with non-runtime (restart
// and bootstrap) fields from the saved persistence and override layers.
func (s *Store) Saved() Config {
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	live := s.Get().Clone()
	if s.backend != nil {
		fileCfg, fileExplicit, _ := s.readCachedOverrideFileLocked()
		composed, err := s.composeLocked(s.dbCfg, fileCfg, fileExplicit)
		if err != nil || composed.Validate() != nil {
			return live
		}
		saved := live.Clone()
		copyFields(&saved, composed, func(key string) bool { return !isRuntime(key) })
		return saved
	}
	if s.path == "" {
		return live
	}
	info, err := os.Stat(s.path)
	if err != nil {
		s.savedCached = false
		return live
	}
	if !s.savedCached || !info.ModTime().Equal(s.savedModTime) || info.Size() != s.savedSize {
		loaded, err := Load(s.path)
		if err != nil {
			s.savedCached = false
			return live
		}
		s.savedCfg = loaded
		s.savedModTime = info.ModTime()
		s.savedSize = info.Size()
		s.savedCached = true
	}
	saved := live.Clone()
	copyFields(&saved, s.savedCfg, func(key string) bool { return !isRuntime(key) })
	return saved
}

// PendingRestart returns the restart and bootstrap keys whose value in saved
// differs from the running snapshot, in Config order. Keys locked by process
// overrides (env, cli) are excluded because they already take effect
// immediately and cannot change across an in-place restart.
func (s *Store) PendingRestart(saved Config) []string {
	st := s.state.Load()
	return changedKeys(st.cfg, saved, func(key string) bool {
		if isRuntime(key) {
			return false
		}
		if src, locked := st.lockedKeys[key]; locked && (src == LockEnv || src == LockCLI) {
			return false
		}
		if _, ok := s.envOverrides[key]; ok {
			return false
		}
		if _, ok := s.cliOverrides[key]; ok {
			return false
		}
		return true
	})
}

func (s *Store) computeLockedKeys(fileExplicit map[string]bool) map[string]string {
	locked := map[string]string{}
	for key := range fileExplicit {
		if isEditable(key) {
			locked[key] = LockFile
		}
	}
	for key := range s.envOverrides {
		if isEditable(key) {
			locked[key] = LockEnv
		}
	}
	for key := range s.cliOverrides {
		if isEditable(key) {
			locked[key] = LockCLI
		}
	}
	return locked
}

func (s *Store) composeLocked(dbCfg, fileCfg Config, fileExplicit map[string]bool) (Config, error) {
	out := dbCfg.Clone()
	if len(fileExplicit) > 0 {
		copyFields(&out, fileCfg, func(key string) bool { return fileExplicit[key] })
	}
	var err error
	if len(s.envOverrides) > 0 {
		if out, err = ApplyOverrideEntries(out, s.envOverrides); err != nil {
			return Config{}, err
		}
	}
	if len(s.cliOverrides) > 0 {
		if out, err = ApplyOverrideEntries(out, s.cliOverrides); err != nil {
			return Config{}, err
		}
	}
	// Startup consumed this obsolete key. Do not reapply a stale file or
	// environment value on reload, especially after the rule was disabled.
	out.Download.ArtistSeparator = ""
	ClampLimits(&out)
	return out, nil
}

// readOverrideFileLocked reads s.path for layered stores. A missing file (or
// empty s.path) yields empty explicit keys and fileExists=false with no error.
func (s *Store) readOverrideFileLocked() (Config, map[string]bool, bool, error) {
	if s.path == "" {
		return Default(), nil, false, nil
	}
	cfg, explicit, _, err := LoadPartial(s.path)
	if errors.Is(err, fs.ErrNotExist) {
		s.savedCached = false
		s.savedExplicit = nil
		return Default(), nil, false, nil
	}
	if err != nil {
		return Config{}, nil, true, err
	}
	if info, statErr := os.Stat(s.path); statErr == nil {
		s.savedCfg = cfg
		s.savedExplicit = maps.Clone(explicit)
		s.savedModTime = info.ModTime()
		s.savedSize = info.Size()
		s.savedCached = true
	}
	return cfg, explicit, true, nil
}

// readCachedOverrideFileLocked reads s.path using the mtime+size cache; on any
// error (or missing file) it falls back cleanly to no file overrides.
func (s *Store) readCachedOverrideFileLocked() (Config, map[string]bool, bool) {
	if s.path == "" {
		return Default(), nil, false
	}
	info, err := os.Stat(s.path)
	if err != nil {
		s.savedCached = false
		s.savedExplicit = nil
		return Default(), nil, false
	}
	if !s.savedCached || !info.ModTime().Equal(s.savedModTime) || info.Size() != s.savedSize {
		cfg, explicit, _, err := LoadPartial(s.path)
		if err != nil {
			s.savedCached = false
			return s.savedCfg, s.savedExplicit, true
		}
		s.savedCfg = cfg
		s.savedExplicit = maps.Clone(explicit)
		s.savedModTime = info.ModTime()
		s.savedSize = info.Size()
		s.savedCached = true
	}
	return s.savedCfg, s.savedExplicit, true
}

// readLegacyFileLocked returns base with the fields keep accepts replaced by
// the backing file's; used only for legacy NewFileStore instances.
func (s *Store) readLegacyFileLocked(base Config, keep func(key string) bool, missingOK bool) (Config, error) {
	if s.path == "" {
		return base, nil
	}
	loaded, err := Load(s.path)
	if missingOK && errors.Is(err, fs.ErrNotExist) {
		return base, nil
	}
	if err != nil {
		return Config{}, err
	}
	copyFields(&base, loaded, keep)
	return base, nil
}

func cloneRawMap(in map[string]json.RawMessage) map[string]json.RawMessage {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]json.RawMessage, len(in))
	for k, v := range in {
		cp := make(json.RawMessage, len(v))
		copy(cp, v)
		out[k] = cp
	}
	return out
}
