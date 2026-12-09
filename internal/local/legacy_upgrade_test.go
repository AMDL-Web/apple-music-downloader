package local

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
)

func TestLegacyWrapperDetectAndClear(t *testing.T) {
	t.Parallel()
	d := tempDirs(t)

	// Fresh install has nothing to migrate.
	if got, err := DetectLegacyWrapperUpgrade(d); err != nil || got != nil {
		t.Fatalf("fresh install detect = %+v, %v; want nil, nil", got, err)
	}

	// Simulate a v2.3.x standalone install: config.yaml with loopback wrapper,
	// retired wrapper/ directory, and legacy account + anchor in amdl.db.
	if err := (Backend{Dirs: d}).WriteConfig(); err != nil {
		t.Fatal(err)
	}
	cfgPath := Backend{Dirs: d}.ConfigPath()
	cfg, _, err := config.LoadGenerated(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Wrapper.Address = "http://127.0.0.1:10020"
	cfg.Wrapper.Token = "legacy-secret-token"
	cfg.Download.DownloadsDir = filepath.Join(d.Music, "CustomMusic")
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}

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
	if err := (Backend{Dirs: dRemote}).WriteConfig(); err != nil {
		t.Fatal(err)
	}
	cfgPath := Backend{Dirs: dRemote}.ConfigPath()
	cfg, _, err := config.LoadGenerated(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Wrapper.Address = "https://wrapper.example.com"
	cfg.Wrapper.Token = "remote-tok"
	raw, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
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
