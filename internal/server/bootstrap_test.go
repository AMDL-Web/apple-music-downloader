package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"amdl/configs"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/outputrule"
)

func discardBootLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func legacyV2Example() []byte {
	return []byte(strings.Replace(string(configs.Example), "# AMDL configuration reference.", "# Configuration example.", 1))
}

func TestBootstrapMigratesExampleHeaderConfigAndSlimsToBootstrapOnly(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "configs", "config.yaml")
	dbPath := filepath.Join(root, "db", "amdl.db")
	dlDir := filepath.Join(root, "downloads")
	tmpDir := filepath.Join(root, "tmp")

	// Simulate an existing pre-SQLite install created from v2 config.example.yaml.
	_, err := config.EnsureFile(cfgPath, legacyV2Example(),
		config.Seed{Key: "server.listen", Value: ":19080"},
		config.Seed{Key: "database.path", Value: dbPath},
		config.Seed{Key: "download.downloads_dir", Value: dlDir},
		config.Seed{Key: "download.temp_dir", Value: tmpDir},
		config.Seed{Key: "simulate.enabled", Value: "true"},
	)
	if err != nil {
		t.Fatal(err)
	}

	res, err := bootstrapState(context.Background(), Options{ConfigPath: cfgPath}, discardBootLogger())
	if err != nil {
		t.Fatalf("bootstrapState: %v", err)
	}
	defer res.store.Close()

	if !res.cfg.Simulate.Enabled {
		t.Fatal("expected simulate.enabled=true migrated from legacy config.yaml")
	}
	if res.cfg.Server.Listen != ":19080" || res.cfg.Database.Path != dbPath {
		t.Fatalf("bootstrap keys = (%q, %q), want (:19080, %q)", res.cfg.Server.Listen, res.cfg.Database.Path, dbPath)
	}
	// Backup exists.
	if _, err := os.Stat(cfgPath + ".migrated"); err != nil {
		t.Fatalf("expected backup %s.migrated: %v", cfgPath, err)
	}
	// Slimmed config.yaml holds only bootstrap keys, so ZERO editable keys are locked.
	if res.fileExplicit["simulate.enabled"] || res.fileExplicit["download.downloads_dir"] {
		t.Fatalf("editable keys must not remain locked after slimming: %v", res.fileExplicit)
	}
	if !res.fileExplicit["server.listen"] || !res.fileExplicit["database.path"] {
		t.Fatalf("non-default bootstrap keys should remain in slimmed config.yaml: %v", res.fileExplicit)
	}
	slimRaw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(slimRaw), "simulate:") {
		t.Fatalf("slimmed config.yaml still contains runtime section:\n%s", slimRaw)
	}
}

func TestBootstrapCrashRetryBetweenDBCommitAndSlimming(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "configs", "config.yaml")
	dbPath := filepath.Join(root, "db", "amdl.db")

	_, err := config.EnsureFile(cfgPath, legacyV2Example(),
		config.Seed{Key: "database.path", Value: dbPath},
		config.Seed{Key: "download.downloads_dir", Value: filepath.Join(root, "downloads")},
		config.Seed{Key: "download.temp_dir", Value: filepath.Join(root, "tmp")},
		config.Seed{Key: "download.max_attempts", Value: "7"},
	)
	if err != nil {
		t.Fatal(err)
	}

	// Simulate a crash right after ImportLegacyConfig committed but before
	// config.yaml was slimmed on disk.
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o755); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.ImportLegacyConfig(context.Background(), map[string]json.RawMessage{
		"download.max_attempts": json.RawMessage(`7`),
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	_ = store.Close()

	res, err := bootstrapState(context.Background(), Options{ConfigPath: cfgPath}, discardBootLogger())
	if err != nil {
		t.Fatalf("bootstrapState on crash retry: %v", err)
	}
	defer res.store.Close()

	if res.cfg.Download.MaxAttempts != 7 {
		t.Fatalf("max_attempts = %d, want 7", res.cfg.Download.MaxAttempts)
	}
	if res.fileExplicit["download.max_attempts"] {
		t.Fatalf("crash retry should finish slimming so max_attempts is not file-locked: %v", res.fileExplicit)
	}
	if _, err := os.Stat(cfgPath + ".migrated"); err != nil {
		t.Fatalf("expected .migrated backup after retry: %v", err)
	}
}

func TestBootstrapMigratesHooksAndProtectsExecEntries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("webhooks-only hooks.yaml archived to .migrated", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		hooksPath := filepath.Join(root, "hooks.yaml")
		dbPath := filepath.Join(root, "amdl.db")
		yamlBody := `enabled: true
entries:
  - name: notify
    type: webhook
    events: [job_finished]
    url: "https://example.com/hook"
`
		if err := os.WriteFile(hooksPath, []byte(yamlBody), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := bootstrapState(ctx, Options{
			DatabasePath: dbPath,
			HooksPath:    hooksPath,
		}, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		defer res.store.Close()

		if !res.hooksCfg.Enabled || len(res.hooksCfg.Entries) != 1 || res.hooksCfg.Entries[0].Name != "notify" {
			t.Fatalf("hooksCfg = %+v, want enabled with notify webhook", res.hooksCfg)
		}
		if _, err := os.Stat(hooksPath); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("webhooks-only hooks.yaml should be archived, stat err = %v", err)
		}
		if _, err := os.Stat(hooksPath + ".migrated"); err != nil {
			t.Fatalf("expected hooks.yaml.migrated backup: %v", err)
		}
	})

	t.Run("mixed exec and webhook keeps hooks.yaml for exec only and detects collisions", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		hooksPath := filepath.Join(root, "hooks.yaml")
		dbPath := filepath.Join(root, "amdl.db")
		yamlBody := `enabled: true
entries:
  - name: tag
    type: exec
    events: [job_finished]
    command: "/bin/true"
  - name: notify
    type: webhook
    events: [job_finished]
    url: "https://example.com/hook"
`
		if err := os.WriteFile(hooksPath, []byte(yamlBody), 0o644); err != nil {
			t.Fatal(err)
		}
		res1, err := bootstrapState(ctx, Options{DatabasePath: dbPath, HooksPath: hooksPath}, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		if len(res1.execHooks) != 1 || len(res1.hooksCfg.Entries) != 2 {
			t.Fatalf("first boot: exec=%d total=%d", len(res1.execHooks), len(res1.hooksCfg.Entries))
		}
		// Verify exec hook did NOT enter SQLite webhook_hooks table.
		_, _, stored, err := res1.store.LoadHooksState(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(stored) != 1 || stored[0].Name != "notify" {
			t.Fatalf("stored webhooks = %+v, want only [notify] (never exec)", stored)
		}
		_ = res1.store.Close()

		// Second start: replace notify webhook with exec notify + another stale webhook
		// to verify exec wins on name collision and stale webhook in hooks.yaml is ignored with warning.
		yamlColliding := `enabled: true
entries:
  - name: tag
    type: exec
    events: [job_finished]
    command: "/bin/true"
  - name: notify
    type: exec
    events: [job_finished]
    command: "/bin/echo override"
  - name: stale
    type: webhook
    events: [job_finished]
    url: "https://example.com/stale"
`
		if err := os.WriteFile(hooksPath, []byte(yamlColliding), 0o644); err != nil {
			t.Fatal(err)
		}
		res2, err := bootstrapState(ctx, Options{DatabasePath: dbPath, HooksPath: hooksPath}, discardBootLogger())
		if err != nil {
			t.Fatalf("second boot should not fail on exec/webhook name collision: %v", err)
		}
		defer res2.store.Close()
		if len(res2.hookCollisions) != 1 || res2.hookCollisions[0] != "notify" {
			t.Fatalf("hookCollisions = %v, want [notify]", res2.hookCollisions)
		}
		if len(res2.ignoredHooks) != 1 || res2.ignoredHooks[0] != "stale" {
			t.Fatalf("ignoredHooks = %v, want [stale]", res2.ignoredHooks)
		}
		// Both active entries are exec hooks (notify webhook skipped in favor of exec).
		for _, e := range res2.hooksCfg.Entries {
			if e.Name == "notify" && e.Type != "exec" {
				t.Fatalf("notify entry = %+v, want exec winning collision", e)
			}
		}
	})
}

func TestBootstrapHandWrittenPartialConfigLocksOnlyExplicitKeys(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "config.yaml")
	dbPath := filepath.Join(root, "amdl.db")
	// Hand-written partial config without any generated header.
	if err := os.WriteFile(cfgPath, []byte("catalog:\n  proxy: \"socks5://warp:1080\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := bootstrapState(context.Background(), Options{
		ConfigPath:   cfgPath,
		DatabasePath: dbPath,
	}, discardBootLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer res.store.Close()

	if res.cfg.Catalog.Proxy != "socks5://warp:1080" {
		t.Fatalf("catalog.proxy = %q, want socks5://warp:1080", res.cfg.Catalog.Proxy)
	}
	if !res.fileExplicit["catalog.proxy"] || res.fileExplicit["logging.level"] {
		t.Fatalf("fileExplicit = %v, want only catalog.proxy", res.fileExplicit)
	}
	// Hand-written override keys must NOT leak into runtime_config in amdl.db.
	dbEntries, err := res.store.LoadRuntimeConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, leaked := dbEntries["catalog.proxy"]; leaked {
		t.Fatal("hand-written config.yaml override leaked into amdl.db")
	}
}

func TestBootstrapLocalModeHandWrittenConfigNotImported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "config.yaml")
	dbPath := filepath.Join(root, "amdl.db")
	// Hand-written partial config in LocalMode carrying a secret token.
	yamlBody := "wrapper:\n  address: \"http://127.0.0.1:12340\"\n  token: \"secret-file-token\"\n"
	if err := os.WriteFile(cfgPath, []byte(yamlBody), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := bootstrapState(ctx, Options{
		ConfigPath:        cfgPath,
		DatabasePath:      dbPath,
		LocalMode:         true,
		LocalDownloadsDir: filepath.Join(root, "downloads"),
		LocalTempDir:      filepath.Join(root, "tmp"),
	}, discardBootLogger())
	if err != nil {
		t.Fatalf("bootstrapState(LocalMode): %v", err)
	}
	defer res.store.Close()

	if res.cfg.Wrapper.Token != "secret-file-token" {
		t.Fatalf("effective wrapper.token = %q, want secret-file-token", res.cfg.Wrapper.Token)
	}
	if !res.fileExplicit["wrapper.token"] {
		t.Fatalf("fileExplicit should lock wrapper.token, got %v", res.fileExplicit)
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("hand-written config.yaml in LocalMode was deleted: %v", err)
	}
	dbEntries, err := res.store.LoadRuntimeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(dbEntries["wrapper.token"]); got != "" && got != `""` {
		t.Fatalf("hand-written wrapper.token leaked into amdl.db: %s", got)
	}
}

func TestBootstrapInvalidInitDoesNotCommitInitialized(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	dbPath := filepath.Join(root, "amdl.db")

	// First start with an invalid --init value must fail without marking
	// config_initialized or writing the invalid value to SQLite.
	_, err := bootstrapState(ctx, Options{
		DatabasePath: dbPath,
		Init:         []config.Seed{{Key: "logging.level", Value: "verbose"}},
	}, discardBootLogger())
	if err == nil {
		t.Fatal("expected invalid --init logging.level=verbose to fail")
	}

	// Retry with a valid --init value must succeed and apply the seed.
	res, err := bootstrapState(ctx, Options{
		DatabasePath: dbPath,
		Init:         []config.Seed{{Key: "logging.level", Value: "debug"}},
	}, discardBootLogger())
	if err != nil {
		t.Fatalf("retry with valid --init failed: %v", err)
	}
	defer res.store.Close()
	if res.cfg.Logging.Level != "debug" {
		t.Fatalf("logging.level after retry = %q, want debug", res.cfg.Logging.Level)
	}
}

func TestBootstrapPartialConfigValidatedAfterMergingWithDB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "config.yaml")
	dbPath := filepath.Join(root, "amdl.db")

	// Pre-populate amdl.db with simulate.max_speed_kbps = 10000.
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.SeedInitialConfig(ctx, map[string]json.RawMessage{
		"simulate.max_speed_kbps": json.RawMessage(`10000`),
	}); err != nil {
		_ = store.Close()
		t.Fatal(err)
	}
	_ = store.Close()

	// Hand-written partial config.yaml sets min_speed_kbps=5000 (above default
	// max_speed_kbps=4096, but valid once merged with DB's 10000).
	if err := os.WriteFile(cfgPath, []byte("simulate:\n  min_speed_kbps: 5000\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := bootstrapState(ctx, Options{
		ConfigPath:   cfgPath,
		DatabasePath: dbPath,
	}, discardBootLogger())
	if err != nil {
		t.Fatalf("bootstrapState with cross-layer simulate speeds: %v", err)
	}
	defer res.store.Close()
	if res.cfg.Simulate.MinSpeedKBps != 5000 || res.cfg.Simulate.MaxSpeedKBps != 10000 {
		t.Fatalf("simulate speeds = (%d, %d), want (5000, 10000)", res.cfg.Simulate.MinSpeedKBps, res.cfg.Simulate.MaxSpeedKBps)
	}
}

func TestBootstrapAlternateDBKeepsLegacyFilesIntactForOriginalDB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "configs", "config.yaml")
	hooksPath := filepath.Join(root, "configs", "hooks.yaml")
	origDB := filepath.Join(root, "orig", "amdl.db")
	altDB := filepath.Join(root, "alt", "test.db")

	_, err := config.EnsureFile(cfgPath, legacyV2Example(),
		config.Seed{Key: "database.path", Value: origDB},
		config.Seed{Key: "download.max_attempts", Value: "8"},
	)
	if err != nil {
		t.Fatal(err)
	}
	hooksYAML := "enabled: true\nentries:\n  - name: notify\n    type: webhook\n    events: [job_finished]\n    url: \"https://example.com/hook\"\n"
	if err := os.WriteFile(hooksPath, []byte(hooksYAML), 0o600); err != nil {
		t.Fatal(err)
	}

	// First upgraded run targets an alternate DB via --db: legacy YAML files
	// must stay intact on disk so the original DB can still migrate them.
	altRes, err := bootstrapState(ctx, Options{
		ConfigPath:   cfgPath,
		HooksPath:    hooksPath,
		DatabasePath: altDB,
	}, discardBootLogger())
	if err != nil {
		t.Fatalf("alternate DB start: %v", err)
	}
	_ = altRes.store.Close()

	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("alternate DB start removed/moved config.yaml: %v", err)
	}
	if _, err := os.Stat(hooksPath); err != nil {
		t.Fatalf("alternate DB start removed/moved hooks.yaml: %v", err)
	}

	// Subsequent normal start against the original DB migrates both cleanly.
	origRes, err := bootstrapState(ctx, Options{
		ConfigPath: cfgPath,
		HooksPath:  hooksPath,
	}, discardBootLogger())
	if err != nil {
		t.Fatalf("original DB start: %v", err)
	}
	defer origRes.store.Close()
	if origRes.cfg.Download.MaxAttempts != 8 {
		t.Fatalf("original DB max_attempts = %d, want 8", origRes.cfg.Download.MaxAttempts)
	}
	if !origRes.hooksCfg.Enabled || len(origRes.hooksCfg.Entries) != 1 || origRes.hooksCfg.Entries[0].Name != "notify" {
		t.Fatalf("original DB hooks = %+v, want notify webhook", origRes.hooksCfg)
	}
}

func TestBootstrapInvalidLegacyMigrationAllowsFixAndRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	cfgPath := filepath.Join(root, "configs", "config.yaml")
	dbPath := filepath.Join(root, "db", "amdl.db")

	badYAML := "# Managed by the amdl backend: test\ndatabase:\n  path: \"" + filepath.ToSlash(dbPath) + "\"\ndownload:\n  cover_format: \"webp\"\n"
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(badYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := bootstrapState(ctx, Options{ConfigPath: cfgPath}, discardBootLogger()); err == nil {
		t.Fatal("expected invalid legacy config.yaml to fail validation")
	}
	if _, err := os.Stat(cfgPath); err != nil {
		t.Fatalf("failed migration should not archive/remove config.yaml: %v", err)
	}

	// Fixing cover_format and retrying must import cleanly.
	goodYAML := strings.Replace(badYAML, `"webp"`, `"png"`, 1)
	if err := os.WriteFile(cfgPath, []byte(goodYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := bootstrapState(ctx, Options{ConfigPath: cfgPath}, discardBootLogger())
	if err != nil {
		t.Fatalf("retry after fixing legacy YAML failed: %v", err)
	}
	defer res.store.Close()
	if res.cfg.Download.CoverFormat != "png" {
		t.Fatalf("cover_format after retry = %q, want png", res.cfg.Download.CoverFormat)
	}
}

func TestSameFilePathOSCaseInsensitivity(t *testing.T) {
	t.Parallel()
	if !sameFilePathOS(`C:/Users/Alice/AMDL/amdl.db`, `c:/users/alice/amdl/amdl.db`, true) {
		t.Fatal("expected Windows case-insensitive paths to match")
	}
	if sameFilePathOS(`/srv/AMDL/amdl.db`, `/srv/amdl/amdl.db`, false) {
		t.Fatal("expected case-sensitive POSIX paths not to match")
	}
}

func TestArchivePreservesEditsAfterParsing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"config.yaml", "hooks.yaml"} {
		path := filepath.Join(t.TempDir(), name)
		original, edited := []byte("# imported\n"), []byte("# updated by user\n")
		if err := os.WriteFile(path, edited, 0600); err != nil {
			t.Fatal(err)
		}
		if name == "config.yaml" {
			_, _, warning := archiveAndSlimLegacyConfig(Options{ConfigPath: path}, config.Default(), nil, original)
			if warning == "" {
				t.Error("stale config archive had no warning")
			}
		} else if err := archiveMigratedFile(path, original); err == nil {
			t.Error("stale hooks archive succeeded")
		}
		if got, err := os.ReadFile(path); err != nil || string(got) != string(edited) {
			t.Errorf("lost newer %s: %v", name, err)
		}
	}
}

func TestOptionalBootstrapFileOnlyDefaultsWhenAbsent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "override.yaml")
	if _, exists, err := readOptionalFile(path); err != nil || exists {
		t.Fatalf("missing file: exists=%v err=%v", exists, err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, exists, err := readOptionalFile(path); err != nil || !exists {
		t.Fatalf("empty file: exists=%v err=%v", exists, err)
	}
	if _, _, err := readOptionalFile(dir); err == nil {
		t.Fatal("directory treated as missing config")
	}
}

func TestBootstrapArtistSeparatorMovesOnce(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"sqlite", "yaml"} {
		t.Run(source, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			opts := Options{DatabasePath: filepath.Join(root, "amdl.db"), ConfigPath: filepath.Join(root, "config.yaml")}
			open := func() *bootstrapResult {
				b, err := bootstrapState(t.Context(), opts, discardBootLogger())
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			b := open()
			if len(b.outputRules) != 0 {
				t.Fatal("empty default must not create a rule")
			}
			if err := b.store.UpsertOutputRule(t.Context(), "artist-separator", []byte(`{"id":"artist-separator","enabled":true,"actions":[{"processor":"text_replace","params":{"field":"tag","tag_key":"DATE","match_mode":"regex","pattern":"(?s)^\\s*([0-9]{4}).*$","replacement":"$1","on_empty":"original"}}]}`)); err != nil {
				t.Fatal(err)
			}
			if source == "sqlite" {
				if err := b.store.SaveRuntimeConfig(t.Context(), map[string]json.RawMessage{"download.artist_separator": json.RawMessage(`"; "`)}); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(opts.ConfigPath, []byte("download:\n  artist_separator: \"; \"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			b.store.Close()
			b = open()
			if b.cfg.Download.ArtistSeparator != "" || len(b.outputRules) != 2 || b.outputRules[0].Actions[0].Processor != "text_replace" || b.outputRules[0].Actions[0].Params["tag_key"] != "DATE" {
				t.Fatalf("migration: %#v", b.outputRules)
			}
			rule := b.outputRules[1]
			if !rule.Enabled || rule.ID != "artist-separator-2" || rule.Actions[0].Processor != "join" || rule.Actions[0].Params["separator"] != "; " || rule.Actions[0].Params["targets"] != "artist,album_artist" || rule.Actions[0].Params["apply_to"] != "both" {
				t.Fatalf("converted rule: %+v", rule)
			}
			b.store.Close()
			b = open()
			if len(b.outputRules) != 2 || b.cfg.Download.ArtistSeparator != "" {
				t.Fatalf("restart: %+v", b.outputRules)
			}
			if ok, err := b.store.DeleteOutputRule(t.Context(), rule.ID); err != nil || !ok {
				t.Fatalf("delete: %v %v", ok, err)
			}
			b.store.Close()
			b = open()
			defer b.store.Close()
			if len(b.outputRules) != 1 || b.cfg.Download.ArtistSeparator != "" {
				t.Fatalf("rule resurrected: %+v", b.outputRules)
			}
		})
	}
}

func TestBootstrapArtistSeparatorEdgeCases(t *testing.T) {
	t.Parallel()

	t.Run("empty YAML override clears legacy DB value and never resurrects over user rule", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		opts := Options{DatabasePath: filepath.Join(root, "amdl.db"), ConfigPath: filepath.Join(root, "config.yaml")}

		b, err := bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		if err := b.store.SaveRuntimeConfig(t.Context(), map[string]json.RawMessage{"download.artist_separator": json.RawMessage(`"; "`)}); err != nil {
			t.Fatal(err)
		}
		b.store.Close()

		// Explicitly mask the legacy DB value with artist_separator: "" in config.yaml.
		if err := os.WriteFile(opts.ConfigPath, []byte("download:\n  artist_separator: \"\"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		b, err = bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		if len(b.outputRules) != 0 {
			t.Fatalf("masked empty override should not create rule: %+v", b.outputRules)
		}
		// User creates their own custom " + " rule.
		userRule := outputrule.ArtistSeparatorRule("user-sep", " + ")
		raw, err := outputrule.EncodeRule(userRule)
		if err != nil {
			t.Fatal(err)
		}
		if err := b.store.UpsertOutputRule(t.Context(), userRule.ID, raw); err != nil {
			t.Fatal(err)
		}
		b.store.Close()

		// Remove the deprecated YAML override and restart: old DB "; " must NOT resurrect.
		if err := os.Remove(opts.ConfigPath); err != nil {
			t.Fatal(err)
		}
		b, err = bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		defer b.store.Close()
		if len(b.outputRules) != 1 || b.outputRules[0].ID != "user-sep" || b.outputRules[0].Actions[0].Params["separator"] != " + " {
			t.Fatalf("stale DB separator resurrected after YAML override removal: %+v", b.outputRules)
		}
	})

	t.Run("invalid YAML artist_separator after migration warns instead of blocking startup", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		opts := Options{DatabasePath: filepath.Join(root, "amdl.db"), ConfigPath: filepath.Join(root, "config.yaml")}

		if err := os.WriteFile(opts.ConfigPath, []byte("download:\n  artist_separator: \"; \"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		b, err := bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		b.store.Close()

		// After migration, an invalid deprecated YAML value must warn, not block startup.
		if err := os.WriteFile(opts.ConfigPath, []byte("download:\n  artist_separator: \"/\"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		b, err = bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatalf("already-migrated artist_separator blocked startup: %v", err)
		}
		defer b.store.Close()
		if b.cfg.Download.ArtistSeparator != "" || len(b.outputRules) != 1 {
			t.Fatalf("unexpected post-migration state: sep=%q rules=%+v", b.cfg.Download.ArtistSeparator, b.outputRules)
		}
		if !slices.Contains(b.migrationWarns, "download.artist_separator was already migrated; edit it in Processing rules") {
			t.Fatalf("expected deprecation warning, got %v", b.migrationWarns)
		}
	})

	t.Run("generated-header YAML with invalid artist_separator after migration still starts", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		opts := Options{DatabasePath: filepath.Join(root, "amdl.db"), ConfigPath: filepath.Join(root, "config.yaml")}

		if err := os.WriteFile(opts.ConfigPath, []byte("download:\n  artist_separator: \"; \"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		b, err := bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		b.store.Close()

		// Write a generated-header YAML with invalid artist_separator: "/".
		if err := os.WriteFile(opts.ConfigPath, []byte("# Configuration example.\ndownload:\n  artist_separator: \"/\"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		b, err = bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatalf("generated-header YAML with already-migrated artist_separator blocked startup: %v", err)
		}
		defer b.store.Close()
		if len(b.outputRules) != 1 || b.cfg.Download.ArtistSeparator != "" {
			t.Fatalf("unexpected state: rules=%d sep=%q", len(b.outputRules), b.cfg.Download.ArtistSeparator)
		}
	})

	t.Run("migration respects MaxBundleRules cap and does not write a 33rd rule", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		opts := Options{DatabasePath: filepath.Join(root, "amdl.db"), ConfigPath: filepath.Join(root, "config.yaml")}

		b, err := bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		for i := range outputrule.MaxBundleRules {
			id := "rule-" + string(rune('a'+i/26)) + string(rune('a'+i%26))
			raw, err := outputrule.EncodeRule(outputrule.Rule{
				ID: id, Name: id, Enabled: true,
				Actions: []outputrule.Action{{Processor: outputrule.ProcessorRemoveTag, Params: map[string]string{"tag_key": "COMPOSER"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := b.store.UpsertOutputRule(t.Context(), id, raw); err != nil {
				t.Fatal(err)
			}
		}
		b.store.Close()

		if err := os.WriteFile(opts.ConfigPath, []byte("download:\n  artist_separator: \"; \"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		b, err = bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		defer b.store.Close()
		if len(b.outputRules) != outputrule.MaxBundleRules {
			t.Fatalf("migration bypassed rule cap: got %d rules, want %d", len(b.outputRules), outputrule.MaxBundleRules)
		}
		if _, err := outputrule.CheckText(outputrule.ExportBundle(b.outputRules).JSON()); err != nil {
			t.Fatalf("exported rules after capped migration failed CheckText: %v", err)
		}
	})
}

func TestBootstrapRuleReadsLeaveStoredRowsIntact(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	opts := Options{DatabasePath: filepath.Join(root, "amdl.db"), ConfigPath: filepath.Join(root, "config.yaml")}
	b, err := bootstrapState(t.Context(), opts, discardBootLogger())
	if err != nil {
		t.Fatal(err)
	}
	const original = `{"id":"cleanup","name":"My album","enabled":false,"actions":[{"processor":"text_replace","params":{"field":"album","apply_to":"both","match_mode":"regex","pattern":"([ \t]* - (Single|EP))+$","replacement":""}},{"processor":"set","params":{"field":"tag","tag_key":"RAW","template":"{album_raw}","mode":"if_empty"}}]}`
	if err := b.store.UpsertOutputRule(t.Context(), "cleanup", []byte(original)); err != nil {
		t.Fatal(err)
	}
	b.store.Close()
	b, err = bootstrapState(t.Context(), opts, discardBootLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer b.store.Close()
	m, err := outputrule.NewManager(dbRulesStore{s: b.store}, b.outputRules)
	if err != nil {
		t.Fatal(err)
	}
	rules := m.List().Rules
	if len(rules) != 1 || rules[0].Enabled || len(rules[0].Actions) != 2 || rules[0].Actions[0].Processor != "text_replace" || rules[0].Actions[1].Params["template"] != "{album_raw}" {
		t.Fatalf("loaded rules: %+v", rules)
	}
	saved, err := b.store.LoadOutputRules(t.Context())
	if err != nil || len(saved) != 1 || string(saved[0].RuleJSON) != original {
		t.Fatalf("reading changed SQLite rows: %v %+v", err, saved)
	}
}

func TestBootstrapBackfillsClassicAACForExistingUsers(t *testing.T) {
	t.Parallel()

	t.Run("existing DB with alac+aac gets aac-classic after aac once and honors later removal", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		dbPath := filepath.Join(root, "amdl.db")
		store, err := db.Open(dbPath)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.SeedInitialConfig(t.Context(), map[string]json.RawMessage{
			"download.quality_priority": json.RawMessage(`["alac","aac"]`),
		}); err != nil {
			store.Close()
			t.Fatal(err)
		}
		store.Close()

		opts := Options{DatabasePath: dbPath}
		b, err := bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"alac", "aac", "aac-classic"}
		if !slices.Equal(b.cfg.Download.QualityPriority, want) || !slices.Equal(b.dbBaseline.Download.QualityPriority, want) {
			b.store.Close()
			t.Fatalf("bootstrapped quality_priority = cfg:%v db:%v, want %v", b.cfg.Download.QualityPriority, b.dbBaseline.Download.QualityPriority, want)
		}
		if !slices.Contains(b.migrationNotes, "added aac-classic after aac in download.quality_priority") {
			b.store.Close()
			t.Fatalf("expected migration note, got %v", b.migrationNotes)
		}

		// User removes aac-classic; next bootstrap must keep ["alac", "aac"].
		if err := b.store.SaveRuntimeConfig(t.Context(), map[string]json.RawMessage{
			"download.quality_priority": json.RawMessage(`["alac","aac"]`),
		}); err != nil {
			b.store.Close()
			t.Fatal(err)
		}
		b.store.Close()

		b, err = bootstrapState(t.Context(), opts, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		defer b.store.Close()
		if !slices.Equal(b.cfg.Download.QualityPriority, []string{"alac", "aac"}) {
			t.Fatalf("manual removal of aac-classic was undone: got %v", b.cfg.Download.QualityPriority)
		}
	})

	t.Run("legacy generated config.yaml imports and backfills aac-classic", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		cfgPath := filepath.Join(root, "config.yaml")
		dbPath := filepath.Join(root, "amdl.db")
		legacyYAML := "# Configuration example.\ndownload:\n  quality_priority: [alac, aac, he]\n"
		if err := os.WriteFile(cfgPath, []byte(legacyYAML), 0o600); err != nil {
			t.Fatal(err)
		}

		b, err := bootstrapState(t.Context(), Options{ConfigPath: cfgPath, DatabasePath: dbPath}, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		defer b.store.Close()
		want := []string{"alac", "aac", "aac-classic", "he"}
		if !slices.Equal(b.cfg.Download.QualityPriority, want) {
			t.Fatalf("imported legacy quality_priority = %v, want %v", b.cfg.Download.QualityPriority, want)
		}
	})

	t.Run("hand-written override config.yaml is honored literally", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		cfgPath := filepath.Join(root, "config.yaml")
		dbPath := filepath.Join(root, "amdl.db")
		if err := os.WriteFile(cfgPath, []byte("download:\n  quality_priority: [alac, aac]\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		b, err := bootstrapState(t.Context(), Options{ConfigPath: cfgPath, DatabasePath: dbPath}, discardBootLogger())
		if err != nil {
			t.Fatal(err)
		}
		defer b.store.Close()
		if !slices.Equal(b.cfg.Download.QualityPriority, []string{"alac", "aac"}) {
			t.Fatalf("hand-written override quality_priority = %v, want [alac aac]", b.cfg.Download.QualityPriority)
		}
	})
}

func TestBootstrapSeedPortableJSON(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dbPath := filepath.Join(root, "amdl.db")

	firstSeed := []byte(`{"schema":1,"config":{"catalog":{"default_storefront":"jp"},"download":{"quality_priority":["aac","aac-classic","alac"],"cover_format":"png"}}}`)
	b1, err := bootstrapState(t.Context(), Options{
		LocalMode:         true,
		DatabasePath:      dbPath,
		LocalDownloadsDir: filepath.Join(root, "music"),
		LocalTempDir:      filepath.Join(root, "temp"),
		Init: []config.Seed{
			{Key: "download.max_running_jobs", Value: "1"},
			{Key: "wrapper.enabled", Value: "true"},
			{Key: "wrapper.address", Value: "https://wrapper-demo.amdl.dev"},
		},
		SeedPortableJSON: firstSeed,
	}, discardBootLogger())
	if err != nil {
		t.Fatalf("first bootstrap with portable seed: %v", err)
	}
	if b1.cfg.Catalog.DefaultStorefront != "jp" || b1.cfg.Download.CoverFormat != "png" ||
		!slices.Equal(b1.cfg.Download.QualityPriority, []string{"aac", "aac-classic", "alac"}) ||
		b1.cfg.Download.MaxRunningJobs != 1 ||
		!b1.cfg.Wrapper.Enabled || b1.cfg.Wrapper.Address != "https://wrapper-demo.amdl.dev" {
		b1.store.Close()
		t.Fatalf("seeded cfg = storefront:%q cover:%q quality:%v jobs:%d wrapper:%+v",
			b1.cfg.Catalog.DefaultStorefront, b1.cfg.Download.CoverFormat,
			b1.cfg.Download.QualityPriority, b1.cfg.Download.MaxRunningJobs, b1.cfg.Wrapper)
	}
	b1.store.Close()

	// Subsequent boot with a different portable seed or init wrapper must never overwrite saved DB settings.
	secondSeed := []byte(`{"schema":1,"config":{"catalog":{"default_storefront":"us"},"download":{"cover_format":"jpg"}}}`)
	b2, err := bootstrapState(t.Context(), Options{
		LocalMode:         true,
		DatabasePath:      dbPath,
		LocalDownloadsDir: filepath.Join(root, "music"),
		LocalTempDir:      filepath.Join(root, "temp"),
		Init:              []config.Seed{{Key: "wrapper.address", Value: "https://other.example.com"}},
		SeedPortableJSON:  secondSeed,
	}, discardBootLogger())
	if err != nil {
		t.Fatalf("second bootstrap: %v", err)
	}
	defer b2.store.Close()
	if b2.cfg.Catalog.DefaultStorefront != "jp" || b2.cfg.Download.CoverFormat != "png" ||
		b2.cfg.Wrapper.Address != "https://wrapper-demo.amdl.dev" {
		t.Fatalf("second seed overwrote persisted DB: storefront=%q cover=%q wrapper=%q",
			b2.cfg.Catalog.DefaultStorefront, b2.cfg.Download.CoverFormat, b2.cfg.Wrapper.Address)
	}

	// Non-portable / secret keys in portable seed must be rejected before opening/seeding DB.
	badSeed := []byte(`{"schema":1,"config":{"wrapper":{"token":"secret"}}}`)
	if _, err := bootstrapState(t.Context(), Options{
		LocalMode:        true,
		DatabasePath:     filepath.Join(t.TempDir(), "bad.db"),
		SeedPortableJSON: badSeed,
	}, discardBootLogger()); err == nil {
		t.Fatal("expected secret-bearing portable seed to be rejected")
	}
}
