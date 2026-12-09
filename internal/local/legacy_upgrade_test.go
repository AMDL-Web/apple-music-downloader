package local

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
)

func writeLegacyLocalConfig(t *testing.T, d Dirs, mutate func(*config.Config)) string {
	t.Helper()
	cfgPath := Backend{Dirs: d}.ConfigPath()
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Database.Path = filepath.Join(d.ServerDir(), "db", "amdl.db")
	cfg.Download.DownloadsDir = filepath.Join(d.Music, "Apple Music")
	cfg.Download.TempDir = filepath.Join(d.Cache, "tmp")
	if mutate != nil {
		mutate(&cfg)
	}
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	out := append([]byte(config.LegacyLocalConfigHeader), raw...)
	if err := os.WriteFile(cfgPath, out, 0o600); err != nil {
		t.Fatal(err)
	}
	return cfgPath
}

func TestLegacyWrapperDetectAndClear(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)

	// Fresh install has nothing to migrate.
	if got, err := DetectLegacyWrapperUpgrade(d); err != nil || got != nil {
		t.Fatalf("fresh install detect = %+v, %v; want nil, nil", got, err)
	}

	// Simulate a v2.3.x standalone install: config.yaml with loopback wrapper,
	// retired wrapper/ directory, and legacy account + anchor in amdl.db.
	cfgPath := writeLegacyLocalConfig(t, d, func(cfg *config.Config) {
		cfg.Wrapper.Address = "http://127.0.0.1:10020"
		cfg.Wrapper.Token = "legacy-secret-token"
		cfg.Download.DownloadsDir = filepath.Join(d.Music, "CustomMusic")
	})

	wrapperDir := filepath.Join(d.Data, "wrapper")
	if err := os.MkdirAll(wrapperDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wrapperDir, "installed.json"), []byte(`{"port":10020}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wrapperDir, "data.img"), []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}

	dbPath := filepath.Join(d.ServerDir(), "db", "amdl.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{
		Seen: []db.SeenAccount{
			{ID: "legacy-uuid-1", Name: "user@icloud.com", Region: "cn"},
			{ID: "legacy-uuid-2", Name: "second@icloud.com", Region: "us"},
		},
		Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceLibrarySyncAnchor(ctx, "legacy-uuid-1", []domain.LibraryAnchorEntry{{SongID: "123"}}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := DetectLegacyWrapperUpgrade(d)
	if err != nil || got == nil {
		t.Fatalf("detect = %+v, %v; want non-nil", got, err)
	}
	if got.WrapperAddress != "http://127.0.0.1:10020" || !got.HasWrapperToken || !got.HasWrapperDir {
		t.Fatalf("unexpected wrapper fields: %+v", got)
	}
	if len(got.Accounts) != 2 || got.PrefillEmail != "user@icloud.com" {
		t.Fatalf("unexpected accounts/prefill: %+v", got)
	}

	// Clear one-click: removes dead wrapper address/token, clears legacy
	// accounts while preserving anchor, and removes <Data>/wrapper.
	if err := ClearLegacyWrapperUpgrade(ctx, d); err != nil {
		t.Fatal(err)
	}
	afterCfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterCfg.Wrapper.Address != "" || afterCfg.Wrapper.Token != "" {
		t.Fatalf("wrapper config not cleared: %+v", afterCfg.Wrapper)
	}
	if afterCfg.Download.DownloadsDir != filepath.Join(d.Music, "CustomMusic") {
		t.Fatalf("other user settings lost: downloads_dir=%q", afterCfg.Download.DownloadsDir)
	}
	if _, err := os.Stat(wrapperDir); !os.IsNotExist(err) {
		t.Fatalf("wrapper dir still exists: %v", err)
	}

	// Nothing left to detect right after cleanup (before signing into a native account).
	if again, err := DetectLegacyWrapperUpgrade(d); err != nil || again != nil {
		t.Fatalf("detect after clear = %+v, %v; want nil", again, err)
	}

	reopened, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if accs, err := reopened.ListAccounts(ctx); err != nil || len(accs) != 0 {
		t.Fatalf("accounts after clear = %+v, %v; want empty", accs, err)
	}
	// First native account signed in adopts the preserved library sync anchor.
	if _, err := reopened.SyncAccounts(ctx, db.AccountDiscovery{
		Seen:     []db.SeenAccount{{ID: "native-1", Name: "user@icloud.com", Region: "cn"}},
		Complete: true,
	}); err != nil {
		t.Fatal(err)
	}
	anchor, err := reopened.LoadLibrarySyncAnchor(ctx, "native-1")
	if err != nil || len(anchor) != 1 || anchor[0].SongID != "123" {
		t.Fatalf("adopted anchor = %v, %v; want 123 preserved", anchor, err)
	}
}

func TestLegacyWrapperDetectSkipsRemoteWrapperAndNativeAccounts(t *testing.T) {
	t.Parallel()

	// Case 1: Custom non-loopback remote wrapper with no local wrapper dir.
	dRemote := tempDirs(t)
	writeLegacyLocalConfig(t, dRemote, func(cfg *config.Config) {
		cfg.Wrapper.Address = "https://wrapper.example.com"
		cfg.Wrapper.Token = "remote-tok"
	})
	if got, err := DetectLegacyWrapperUpgrade(dRemote); err != nil || got != nil {
		t.Fatalf("remote wrapper detect = %+v, %v; want nil", got, err)
	}

	// Case 2: Already has a native Hiro account under <Data>/accounts/accounts/.
	dNative := tempDirs(t)
	if err := os.MkdirAll(filepath.Join(dNative.Data, "wrapper"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dNative.Data, "wrapper", "installed.json"), []byte(`{"port":10020}`), 0o600); err != nil {
		t.Fatal(err)
	}
	nativeAccDir := filepath.Join(dNative.AccountsDir(), "accounts", "0123456789abcdef")
	if err := os.MkdirAll(nativeAccDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nativeAccDir, "session.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := DetectLegacyWrapperUpgrade(dNative); err != nil || got != nil {
		t.Fatalf("native account install detect = %+v, %v; want nil", got, err)
	}
}

func TestLegacyWrapperDetectAndClearFromSQLite(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)
	ctx := context.Background()

	dbPath := filepath.Join(d.ServerDir(), "db", "amdl.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRuntimeConfig(ctx, map[string]json.RawMessage{
		"wrapper.address":        json.RawMessage(`"http://127.0.0.1:10020"`),
		"wrapper.token":          json.RawMessage(`"legacy-db-token"`),
		"download.downloads_dir": json.RawMessage(`"/tmp/custom-music"`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := DetectLegacyWrapperUpgrade(d)
	if err != nil || got == nil {
		t.Fatalf("detect from sqlite = %+v, %v; want non-nil", got, err)
	}
	if got.WrapperAddress != "http://127.0.0.1:10020" || !got.HasWrapperToken {
		t.Fatalf("unexpected sqlite wrapper detect: %+v", got)
	}

	if err := ClearLegacyWrapperUpgrade(ctx, d); err != nil {
		t.Fatal(err)
	}
	if again, err := DetectLegacyWrapperUpgrade(d); err != nil || again != nil {
		t.Fatalf("detect after sqlite clear = %+v, %v; want nil", again, err)
	}
	reopened, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	entries, err := reopened.LoadRuntimeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(entries["wrapper.address"]) != `""` || string(entries["wrapper.token"]) != `""` {
		t.Fatalf("sqlite wrapper keys not cleared: addr=%s tok=%s", entries["wrapper.address"], entries["wrapper.token"])
	}
	if string(entries["download.downloads_dir"]) != `"/tmp/custom-music"` {
		t.Fatalf("other sqlite settings lost: downloads_dir=%s", entries["download.downloads_dir"])
	}
}

func TestClearLegacyWrapperUpgradeMigratesCleanlyOnNextStart(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)
	ctx := context.Background()

	customDownloads := filepath.Join(d.Music, "PreservedMusic")
	cfgPath := writeLegacyLocalConfig(t, d, func(cfg *config.Config) {
		cfg.Wrapper.Address = "http://127.0.0.1:10020"
		cfg.Wrapper.Token = "legacy-secret-token"
		cfg.Download.DownloadsDir = customDownloads
	})

	wrapperDir := filepath.Join(d.Data, "wrapper")
	if err := os.MkdirAll(wrapperDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wrapperDir, "installed.json"), []byte(`{"port":10020}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ClearLegacyWrapperUpgrade(ctx, d); err != nil {
		t.Fatalf("ClearLegacyWrapperUpgrade: %v", err)
	}
	rewritten, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read rewritten config.yaml: %v", err)
	}
	if !config.IsGeneratedFile(rewritten) {
		t.Fatalf("rewritten config.yaml lost generated header, would lock all keys on startup:\n%s", rewritten)
	}

	// Starting the embedded backend right after cleanup must migrate the
	// rewritten config.yaml into amdl.db, remove it, and leave zero locked keys.
	running, err := (Backend{Dirs: d}).Start()
	if err != nil {
		t.Fatalf("Start after ClearLegacyWrapperUpgrade: %v", err)
	}
	defer func() {
		if err := running.Stop(); err != nil {
			t.Errorf("Stop: %v", err)
		}
	}()

	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Fatalf("config.yaml should be removed after migration, stat err = %v", err)
	}
	if _, err := os.Stat(cfgPath + ".migrated"); err != nil {
		t.Fatalf("expected config.yaml.migrated backup: %v", err)
	}

	resp, err := http.Get(running.Base + "/api/v1/config")
	if err != nil {
		t.Fatalf("GET /api/v1/config: %v", err)
	}
	defer resp.Body.Close()
	var got struct {
		Config struct {
			Wrapper struct {
				Address string `json:"address"`
				Token   string `json:"token"`
			} `json:"wrapper"`
			Download struct {
				DownloadsDir string `json:"downloads_dir"`
			} `json:"download"`
		} `json:"config"`
		LockedKeys map[string]string `json:"locked_keys"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatalf("decode GET /api/v1/config: %v", err)
	}
	if len(got.LockedKeys) != 0 {
		t.Fatalf("expected zero locked_keys after upgrade migration, got %v", got.LockedKeys)
	}
	if got.Config.Wrapper.Address != "" || got.Config.Wrapper.Token != "" {
		t.Fatalf("wrapper not cleared after migration: %+v", got.Config.Wrapper)
	}
	if got.Config.Download.DownloadsDir != customDownloads {
		t.Fatalf("downloads_dir = %q, want %q", got.Config.Download.DownloadsDir, customDownloads)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, running.Base+"/api/v1/config", bytes.NewBufferString(`{"logging":{"level":"debug"}}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	putResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT /api/v1/config: %v", err)
	}
	defer putResp.Body.Close()
	if putResp.StatusCode != http.StatusOK {
		t.Fatalf("PUT /api/v1/config after upgrade = %d, want 200", putResp.StatusCode)
	}
}

func TestClearLegacyWrapperUpgradePreservesPartialHandwrittenOverride(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)
	cfgPath := Backend{Dirs: d}.ConfigPath()
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	partial := "logging:\n  level: debug\nwrapper:\n  address: http://127.0.0.1:10020\n  token: dead-token\n"
	if err := os.WriteFile(cfgPath, []byte(partial), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ClearLegacyWrapperUpgrade(context.Background(), d); err != nil {
		t.Fatalf("ClearLegacyWrapperUpgrade: %v", err)
	}
	cfg, explicit, _, err := config.LoadPartial(cfgPath)
	if err != nil {
		t.Fatalf("LoadPartial: %v", err)
	}
	if len(explicit) != 1 || !explicit["logging.level"] || cfg.Logging.Level != "debug" {
		t.Fatalf("partial override expanded or lost keys: explicit=%v level=%q", explicit, cfg.Logging.Level)
	}
}
