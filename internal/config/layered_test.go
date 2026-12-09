package config

import (
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"

	"amdl/configs"
)

type memBackend struct {
	mu      sync.Mutex
	entries map[string]json.RawMessage
}

func newMemBackend(initial map[string]json.RawMessage) *memBackend {
	m := &memBackend{entries: map[string]json.RawMessage{}}
	for k, v := range initial {
		m.entries[k] = append(json.RawMessage(nil), v...)
	}
	return m
}

func (m *memBackend) LoadRuntimeConfig(_ context.Context) (map[string]json.RawMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]json.RawMessage, len(m.entries))
	for k, v := range m.entries {
		out[k] = append(json.RawMessage(nil), v...)
	}
	return out, nil
}

func (m *memBackend) SaveRuntimeConfig(_ context.Context, entries map[string]json.RawMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for k, v := range entries {
		m.entries[k] = append(json.RawMessage(nil), v...)
	}
	return nil
}

func TestIsGeneratedFileHeaders(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  string
		want bool
	}{
		{"example", "# Configuration example. config.yaml is the one source\nserver:\n  listen: :18080\n", true},
		{"managed", managedFileHeader + "server:\n  listen: :18080\n", true},
		{"local", "# Written by the AMDL clients (the desktop app)\nserver:\n  listen: 127.0.0.1:0\n", true},
		{"bom_example", "\xef\xbb\xbf# Configuration example.\n", true},
		{"current_example", string(configs.Example), false},
		{"bootstrap", bootstrapFileHeader + "server:\n  listen: :18080\n", false},
		{"handwritten", "server:\n  listen: :18080\n", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IsGeneratedFile([]byte(tc.raw)); got != tc.want {
				t.Fatalf("IsGeneratedFile(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestLoadPartialExtractsOnlyExplicitKeys(t *testing.T) {
	t.Parallel()
	path := writeConfig(t, "server:\n  listen: \":18080\"\ncatalog:\n  proxy: \"socks5://warp:1080\"\n")
	cfg, explicit, _, err := LoadPartial(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Listen != ":18080" || cfg.Catalog.Proxy != "socks5://warp:1080" {
		t.Fatalf("unexpected cfg: listen=%q proxy=%q", cfg.Server.Listen, cfg.Catalog.Proxy)
	}
	want := map[string]bool{"server.listen": true, "catalog.proxy": true}
	if !maps.Equal(explicit, want) {
		t.Fatalf("explicit = %v, want %v", explicit, want)
	}
}

func TestApplyDBEntriesIgnoresUnknownRetiredAndBootstrapKeys(t *testing.T) {
	t.Parallel()
	cfg, ignored, err := ApplyDBEntries(Default(), map[string]json.RawMessage{
		"logging.level":         json.RawMessage(`"debug"`),
		"download.max_attempts": json.RawMessage(`99`), // clamped to maxAttemptsLimit
		"server.listen":         json.RawMessage(`":9999"`),
		"tools.ffmpeg":          json.RawMessage(`"/usr/bin/ffmpeg"`),
		"future.new_key":        json.RawMessage(`true`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Logging.Level != "debug" {
		t.Fatalf("logging.level = %q, want debug", cfg.Logging.Level)
	}
	if cfg.Download.MaxAttempts != maxAttemptsLimit {
		t.Fatalf("max_attempts = %d, want clamped %d", cfg.Download.MaxAttempts, maxAttemptsLimit)
	}
	if cfg.Server.Listen != Default().Server.Listen {
		t.Fatalf("server.listen should not be applied from DB, got %q", cfg.Server.Listen)
	}
	wantIgnored := []string{"future.new_key", "server.listen", "tools.ffmpeg"}
	if !reflect.DeepEqual(ignored, wantIgnored) {
		t.Fatalf("ignored = %v, want %v", ignored, wantIgnored)
	}
}

func TestLayeredStorePrecedenceNeverLeaksLockedValuesToDB(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	filePath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(filePath, []byte("catalog:\n  proxy: \"socks5://file-proxy:1080\"\nlogging:\n  level: \"warn\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fileCfg, fileExplicit, _, err := LoadPartial(filePath)
	if err != nil {
		t.Fatal(err)
	}

	backend := newMemBackend(map[string]json.RawMessage{
		"logging.level":         json.RawMessage(`"info"`),
		"download.max_attempts": json.RawMessage(`4`),
	})
	dbBaseline, _, err := ApplyDBEntries(Default(), backend.entries)
	if err != nil {
		t.Fatal(err)
	}
	envEntries, _, err := LoadEnv([]string{
		"AMDL_WRAPPER_TOKEN=secret-env-token",
		"AMDL_CATALOG_PROXY=socks5://env-proxy:1080",
	})
	if err != nil {
		t.Fatal(err)
	}

	live := dbBaseline
	CopyKeys(&live, fileCfg, func(k string) bool { return fileExplicit[k] })
	live, err = ApplyOverrideEntries(live, envEntries)
	if err != nil {
		t.Fatal(err)
	}

	store := NewLayeredStore(live, LayeredStoreOptions{
		Backend:      backend,
		DBBaseline:   dbBaseline,
		FilePath:     filePath,
		FileExplicit: fileExplicit,
		FileCfg:      fileCfg,
		EnvOverrides: envEntries,
	})

	// Check precedence: env beats file for catalog.proxy, file beats DB for logging.level.
	got := store.Get()
	if got.Catalog.Proxy != "socks5://env-proxy:1080" || got.Logging.Level != "warn" || got.Wrapper.Token != "secret-env-token" {
		t.Fatalf("unexpected live config: proxy=%q level=%q token=%q", got.Catalog.Proxy, got.Logging.Level, got.Wrapper.Token)
	}
	wantLocks := map[string]string{
		"catalog.proxy": LockEnv,
		"logging.level": LockFile,
		"wrapper.token": LockEnv,
	}
	if !maps.Equal(store.LockedKeys(), wantLocks) {
		t.Fatalf("LockedKeys = %v, want %v", store.LockedKeys(), wantLocks)
	}

	// Update an unlocked key: ONLY that key is persisted to DB; secret env token
	// and file overrides must NOT be written into DB.
	_, err = store.UpdateAndSaveWithLocks(func(cur Config, locked map[string]string) (Config, error) {
		if !maps.Equal(locked, wantLocks) {
			t.Fatalf("mutate locked = %v, want %v", locked, wantLocks)
		}
		cur.Download.MaxAttempts = 6
		cur.Download.MaxRunningJobs = 5 // restart key
		return cur, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	savedEntries, _ := backend.LoadRuntimeConfig(context.Background())
	if _, leaked := savedEntries["wrapper.token"]; leaked {
		t.Fatal("env-locked wrapper.token leaked into SQLite runtime_config")
	}
	if _, leaked := savedEntries["catalog.proxy"]; leaked {
		t.Fatal("env-locked catalog.proxy leaked into SQLite runtime_config")
	}
	if string(savedEntries["logging.level"]) != `"info"` {
		t.Fatalf("file-locked logging.level in DB changed to %s, want \"info\"", savedEntries["logging.level"])
	}
	if string(savedEntries["download.max_attempts"]) != `6` || string(savedEntries["download.max_running_jobs"]) != `5` {
		t.Fatalf("unexpected saved entries: %v", savedEntries)
	}
	if store.Get().Download.MaxAttempts != 6 {
		t.Fatalf("live max_attempts = %d, want 6", store.Get().Download.MaxAttempts)
	}
	if store.Get().Download.MaxRunningJobs != Default().Download.MaxRunningJobs {
		t.Fatalf("restart key should not change live snapshot, got %d", store.Get().Download.MaxRunningJobs)
	}
	if pending := store.PendingRestart(store.Saved()); !reflect.DeepEqual(pending, []string{"download.max_running_jobs"}) {
		t.Fatalf("PendingRestart = %v, want [download.max_running_jobs]", pending)
	}

	// Remove logging.level from config.yaml and Reload: it must fall back to the
	// DB value ("info"), NOT Default() if DB had something else.
	if err := backend.SaveRuntimeConfig(context.Background(), map[string]json.RawMessage{
		"logging.level": json.RawMessage(`"debug"`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filePath, []byte("catalog:\n  proxy: \"socks5://file-proxy:1080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("Reload: %v", err)
	}
	if got := store.Get().Logging.Level; got != "debug" {
		t.Fatalf("after removing logging.level from file, live = %q, want DB value \"debug\"", got)
	}
	if _, stillLocked := store.LockedKeys()["logging.level"]; stillLocked {
		t.Fatal("logging.level should no longer be locked after removal from config.yaml")
	}
}

func TestLayeredStoreReloadPicksUpNewlyCreatedFileAndUnlocksOnRemoval(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	filePath := filepath.Join(dir, "config.yaml")
	backend := newMemBackend(map[string]json.RawMessage{
		"logging.level": json.RawMessage(`"info"`),
	})
	dbBaseline, _, err := ApplyDBEntries(Default(), backend.entries)
	if err != nil {
		t.Fatal(err)
	}

	// Start with no config.yaml on disk, while retaining the watch path.
	store := NewLayeredStore(dbBaseline, LayeredStoreOptions{
		Backend:    backend,
		DBBaseline: dbBaseline,
		FilePath:   filePath,
		FileExists: false,
	})
	if got := store.Path(); got != "" {
		t.Fatalf("Path() without file = %q, want empty", got)
	}

	// Operator creates config.yaml after startup and reloads.
	if err := os.WriteFile(filePath, []byte("logging:\n  level: \"debug\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("Reload after creating file: %v", err)
	}
	if got := store.Get().Logging.Level; got != "debug" {
		t.Fatalf("live logging.level = %q, want debug", got)
	}
	if got := store.LockedKeys()["logging.level"]; got != LockFile {
		t.Fatalf("locked logging.level = %q, want %q", got, LockFile)
	}
	if got := store.Path(); got != filePath {
		t.Fatalf("Path() after creating file = %q, want %q", got, filePath)
	}

	// Operator removes config.yaml and reloads: falls back to DB value and unlocks.
	if err := os.Remove(filePath); err != nil {
		t.Fatal(err)
	}
	if err := store.Reload(); err != nil {
		t.Fatalf("Reload after removing file: %v", err)
	}
	if got := store.Get().Logging.Level; got != "info" {
		t.Fatalf("live logging.level after removal = %q, want info", got)
	}
	if _, locked := store.LockedKeys()["logging.level"]; locked {
		t.Fatal("logging.level should unlock after removing config.yaml")
	}
	if got := store.Path(); got != "" {
		t.Fatalf("Path() after removing file = %q, want empty", got)
	}
}
