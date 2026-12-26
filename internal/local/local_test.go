package local

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	_ "modernc.org/sqlite"
)

func tempDirs(t *testing.T) Dirs {
	root := t.TempDir()
	return Dirs{Data: filepath.Join(root, "data"), Cache: filepath.Join(root, "cache"), Music: filepath.Join(root, "music")}
}

func TestEnsureInitializedSeedsSQLiteWithoutConfigYAML(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := tempDirs(t)
	if st := Inspect(d); st.Configured {
		t.Fatalf("Inspect before init = %+v, want Configured=false", st)
	}
	if err := (Backend{Dirs: d}).EnsureInitialized(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.ServerDir(), "config.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("fresh local install should not create config.yaml, stat err = %v", err)
	}

	st := Inspect(d)
	if !st.Configured {
		t.Fatalf("Inspect after init = %+v, want Configured=true", st)
	}

	store, err := db.Open(d.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	entries, err := store.LoadRuntimeConfig(ctx)
	_ = store.Close()
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := config.ApplyDBEntries(config.Default(), entries)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Download.DownloadsDir != filepath.Join(d.Music, "AMDL") || !filepath.IsAbs(cfg.Download.TempDir) {
		t.Errorf("seeded config = downloads %q, temp %q", cfg.Download.DownloadsDir, cfg.Download.TempDir)
	}
	if !strings.Contains(cfg.Download.LibraryPathFormat, "{SongNumber") {
		t.Errorf("first config library layout = %q", cfg.Download.LibraryPathFormat)
	}
}

func TestLegacyLocalConfigMigratesAndDropsRemovedKeys(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := tempDirs(t)
	legacyPath := filepath.Join(d.ServerDir(), "config.yaml")
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyYAML := `# Written by the AMDL clients
server:
  listen: "127.0.0.1:0"
database:
  path: "` + filepath.ToSlash(d.DBPath()) + `"
download:
  memory_mode: low
  max_attempts: 6
  downloads_dir: "` + filepath.ToSlash(d.DefaultDownloads()) + `"
  temp_dir: "` + filepath.ToSlash(filepath.Join(d.Cache, "tmp")) + `"
`
	if err := os.WriteFile(legacyPath, []byte(legacyYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	if err := (Backend{Dirs: d, LogOutput: &log}).EnsureInitialized(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "download.memory_mode") {
		t.Errorf("log = %q, want mention of dropped download.memory_mode", log.String())
	}
	if _, err := os.Stat(legacyPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("legacy config.yaml should be removed after migration, stat err = %v", err)
	}
	if _, err := os.Stat(legacyPath + ".migrated"); err != nil {
		t.Errorf("expected backup %s.migrated: %v", legacyPath, err)
	}
	if !Inspect(d).Configured {
		t.Fatal("Inspect after migration = Configured:false")
	}
}

func TestEnsureInitializedSlimsCustomDatabasePathImmediately(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := tempDirs(t)
	customDB := filepath.Join(t.TempDir(), "custom dir", "amdl.db")
	legacyPath := filepath.Join(d.ServerDir(), "config.yaml")
	if err := os.MkdirAll(filepath.Dir(legacyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	legacyYAML := "# Written by the AMDL clients\n" +
		"database:\n  path: \"" + filepath.ToSlash(customDB) + "\"\n" +
		"logging:\n  level: \"debug\"\n"
	if err := os.WriteFile(legacyPath, []byte(legacyYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Backend{Dirs: d}).EnsureInitialized(ctx); err != nil {
		t.Fatal(err)
	}
	slimRaw, err := os.ReadFile(legacyPath)
	if err != nil {
		t.Fatalf("slimmed bootstrap config.yaml missing: %v", err)
	}
	if strings.Contains(string(slimRaw), "logging:") {
		t.Fatalf("slimmed config.yaml still contains runtime keys:\n%s", slimRaw)
	}
	st := Inspect(d)
	if !st.Configured || !sameLocalPath(st.DatabasePath, customDB) {
		t.Fatalf("Inspect = %+v, want Configured=true DatabasePath=%s", st, customDB)
	}
}

func TestConnectableAddrAndLoopbackCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		in       string
		wantConn string
		loopback bool
	}{
		{"0.0.0.0:18080", "127.0.0.1:18080", false},
		{"[::]:18080", "[::1]:18080", false},
		{":18080", "127.0.0.1:18080", false},
		{"192.168.1.5:18080", "192.168.1.5:18080", false},
		{"127.0.0.1:18080", "127.0.0.1:18080", true},
		{"[::1]:18080", "[::1]:18080", true},
		{"localhost:18080", "localhost:18080", true},
	} {
		if got := ConnectableAddr(tc.in); got != tc.wantConn {
			t.Errorf("ConnectableAddr(%q) = %q, want %q", tc.in, got, tc.wantConn)
		}
		if got := IsLoopbackAddr(tc.in); got != tc.loopback {
			t.Errorf("IsLoopbackAddr(%q) = %v, want %v", tc.in, got, tc.loopback)
		}
	}
}

func TestServeWildcardWritesConnectableRuntimeURL(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- Backend{Dirs: d}.Serve(ctx, "0.0.0.0:0") }()

	deadline := time.Now().Add(healthDeadline)
	var rt Runtime
	var ok bool
	for time.Now().Before(deadline) {
		if rt, ok = ReadRuntime(context.Background(), d); ok {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !ok {
		cancel()
		t.Fatalf("Serve(0.0.0.0:0) never wrote a healthy runtime.json (serve err: %v)", <-served)
	}
	if !strings.HasPrefix(rt.URL, "http://127.0.0.1:") && !strings.HasPrefix(rt.URL, "http://[::1]:") {
		t.Errorf("runtime.URL = %q, want loopback http://127.0.0.1:<port> or http://[::1]:<port>", rt.URL)
	}
	if rt.Listen == "" || IsLoopbackAddr(rt.Listen) {
		t.Errorf("runtime.Listen = %q, want wildcard listen address", rt.Listen)
	}
	cancel()
	if err := <-served; err != nil {
		t.Fatalf("Serve shutdown: %v", err)
	}
}

func TestStartFindStop(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)
	if _, ok := Find(context.Background(), d); ok {
		t.Fatal("nothing runs yet")
	}
	r, err := Backend{Dirs: d}.Start()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.ServerDir(), "config.yaml")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("local Start should not create config.yaml, stat err = %v", err)
	}
	if u, ok := Find(context.Background(), d); !ok || u != r.Base {
		t.Errorf("Find = %q, %v; want %s", u, ok, r.Base)
	}
	if err := r.Stop(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.ServerDir(), "runtime.json")); !os.IsNotExist(err) {
		t.Errorf("runtime file after Stop: %v", err)
	}
	if _, ok := Find(context.Background(), d); ok {
		t.Error("a stopped backend is not found")
	}
}

func TestOneBackendPerDataDirectory(t *testing.T) {
	defer func(prev time.Duration) { lockPoll = prev }(lockPoll)
	lockPoll = 10 * time.Millisecond
	d := tempDirs(t)
	b := Backend{Dirs: d}
	first, err := b.Start()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.Start(); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second Start: %v, want ErrBusy", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- b.Serve(ctx, "127.0.0.1:0") }()
	time.Sleep(3 * lockPoll)
	if u, _ := Find(context.Background(), d); u != first.Base {
		t.Fatalf("while the first runs, Find = %q", u)
	}
	if err := first.Stop(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(healthDeadline)
	for {
		if u, ok := Find(context.Background(), d); ok && u != first.Base {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("Serve did not take over")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-served; err != nil {
		t.Fatal(err)
	}
	if _, ok := Find(context.Background(), d); ok {
		t.Error("the runtime file outlived Serve")
	}
}

func TestInspectDoesNotMigrateV12Database(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)
	if err := os.MkdirAll(filepath.Dir(d.DBPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := sql.Open("sqlite", d.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`PRAGMA user_version = 12; CREATE TABLE jobs (id TEXT PRIMARY KEY);`); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	st := Inspect(d)
	if st.Configured {
		t.Fatalf("Inspect(v12 without config.yaml) = %+v, want Configured=false", st)
	}
	if _, err := os.Stat(d.DBPath() + ".v12.bak"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Inspect created unexpected migration backup: %v", err)
	}
	check, err := sql.Open("sqlite", d.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	var ver int
	if err := check.QueryRow(`PRAGMA user_version`).Scan(&ver); err != nil {
		t.Fatal(err)
	}
	if ver != 12 {
		t.Fatalf("user_version after Inspect = %d, want 12", ver)
	}
}

func TestEnsureInitializedPreservesHandWrittenConfig(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := tempDirs(t)
	cfgPath := filepath.Join(d.ServerDir(), "config.yaml")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte("wrapper:\n  token: \"handwritten-secret\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Backend{Dirs: d}).EnsureInitialized(ctx); err != nil {
		t.Fatalf("EnsureInitialized: %v", err)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("hand-written config.yaml should remain on disk: %v", err)
	}
	store, err := db.Open(d.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	entries, err := store.LoadRuntimeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(entries["wrapper.token"]); got != "" && got != `""` {
		t.Fatalf("hand-written wrapper.token leaked into amdl.db: %s", got)
	}
}

func TestInspectFindsMigratedCustomDatabasePath(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := tempDirs(t)
	customDB := filepath.Join(t.TempDir(), "custom", "amdl.db")
	if err := os.MkdirAll(filepath.Dir(customDB), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(customDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SeedInitialConfig(ctx, map[string]json.RawMessage{
		"logging.level": json.RawMessage(`"debug"`),
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	_ = store.Close()

	cfgPath := filepath.Join(d.ServerDir(), "config.yaml")
	if err := config.WriteBootstrapFile(cfgPath, "", customDB); err != nil {
		t.Fatal(err)
	}

	st := Inspect(d)
	if !st.Configured || st.DatabasePath != customDB {
		t.Fatalf("Inspect(custom DB) = %+v, want Configured=true DatabasePath=%s", st, customDB)
	}
}

func TestEnsureInitializedBackfillsClassicAACOnExistingDB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := tempDirs(t)
	if err := os.MkdirAll(filepath.Dir(d.DBPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(d.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SeedInitialConfig(ctx, map[string]json.RawMessage{
		"download.quality_priority": json.RawMessage(`["alac","aac"]`),
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	_ = store.Close()

	if err := (Backend{Dirs: d}).EnsureInitialized(ctx); err != nil {
		t.Fatalf("EnsureInitialized: %v", err)
	}
	_, entries, err := db.InspectRuntimeConfig(ctx, d.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	if string(entries["download.quality_priority"]) != `["alac","aac","aac-classic"]` {
		t.Fatalf("quality_priority after EnsureInitialized = %s, want [alac,aac,aac-classic]", entries["download.quality_priority"])
	}
}

func TestInspectReadsPersistedDownloadsDir(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := tempDirs(t)

	// Uninitialized data directory returns Configured=false without creating files.
	if st := Inspect(d); st.Configured || st.DownloadsDir != "" {
		t.Fatalf("Inspect(fresh) = %+v, want unconfigured", st)
	}
	if _, err := os.Stat(d.DBPath()); !os.IsNotExist(err) {
		t.Fatalf("Inspect(fresh) created database: err=%v", err)
	}

	if err := os.MkdirAll(filepath.Dir(d.DBPath()), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(d.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	wantDir := filepath.Join(t.TempDir(), "custom-downloads")
	rawDir, err := json.Marshal(wantDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SeedInitialConfig(ctx, map[string]json.RawMessage{
		"download.downloads_dir": rawDir,
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	_ = store.Close()

	st := Inspect(d)
	if !st.Configured || st.DownloadsDir != wantDir {
		t.Fatalf("Inspect(seeded) = %+v, want Configured=true DownloadsDir=%q", st, wantDir)
	}
}
