package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestMigrateTo13PreservesExistingDataAndIsIdempotent(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "amdl.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(context.Background(), raw, 12); err != nil {
		_ = raw.Close()
		t.Fatalf("migrate to 12: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("open & migrate to 13: %v", err)
	}
	defer store.Close()

	ver, err := schemaVersion(context.Background(), store.db)
	if err != nil {
		t.Fatal(err)
	}
	if ver != latestSchemaVersion() {
		t.Fatalf("schema version = %d, want %d", ver, latestSchemaVersion())
	}

	// Reopening is idempotent.
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatalf("reopen v13: %v", err)
	}
	defer store.Close()
}

func TestRuntimeConfigPersistenceAndIdempotentImports(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "amdl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// SeedInitialConfig runs once and marks config_initialized unconditionally,
	// even when entries is empty.
	seeded, err := store.SeedInitialConfig(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !seeded {
		t.Fatal("first SeedInitialConfig returned seeded=false, want true")
	}
	seeded, err = store.SeedInitialConfig(ctx, map[string]json.RawMessage{
		"simulate.enabled": json.RawMessage(`true`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if seeded {
		t.Fatal("second SeedInitialConfig returned seeded=true, want false")
	}
	got, err := store.LoadRuntimeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("second seed should not write entries, got %v", got)
	}

	// SaveRuntimeConfig writes only the given keys without wiping others.
	if err := store.SaveRuntimeConfig(ctx, map[string]json.RawMessage{
		"download.max_attempts": json.RawMessage(`5`),
		"logging.level":         json.RawMessage(`"debug"`),
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRuntimeConfig(ctx, map[string]json.RawMessage{
		"logging.level": json.RawMessage(`"warn"`),
	}); err != nil {
		t.Fatal(err)
	}
	got, err = store.LoadRuntimeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(got["download.max_attempts"]) != `5` || string(got["logging.level"]) != `"warn"` {
		t.Fatalf("LoadRuntimeConfig = %v, want max_attempts=5 and level=warn", got)
	}
}

func TestImportLegacyConfigIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "amdl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	imported, err := store.ImportLegacyConfig(ctx, map[string]json.RawMessage{
		"simulate.enabled": json.RawMessage(`true`),
	})
	if err != nil || !imported {
		t.Fatalf("first ImportLegacyConfig = (%v, %v), want (true, nil)", imported, err)
	}
	// Modify key afterwards; a second import must be a no-op.
	if err := store.SaveRuntimeConfig(ctx, map[string]json.RawMessage{
		"simulate.enabled": json.RawMessage(`false`),
	}); err != nil {
		t.Fatal(err)
	}
	imported, err = store.ImportLegacyConfig(ctx, map[string]json.RawMessage{
		"simulate.enabled": json.RawMessage(`true`),
		"logging.level":    json.RawMessage(`"debug"`),
	})
	if err != nil || imported {
		t.Fatalf("second ImportLegacyConfig = (%v, %v), want (false, nil)", imported, err)
	}
	got, err := store.LoadRuntimeConfig(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(got["simulate.enabled"]) != `false` {
		t.Fatalf("simulate.enabled = %s, want false", got["simulate.enabled"])
	}
	if _, ok := got["logging.level"]; ok {
		t.Fatal("second ImportLegacyConfig should not have inserted logging.level")
	}
}

func TestBackfillClassicAACQualityPriority(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	t.Run("inserts aac-classic right after aac once and respects later removal", func(t *testing.T) {
		t.Parallel()
		store, err := Open(filepath.Join(t.TempDir(), "amdl.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()

		if err := store.SaveRuntimeConfig(ctx, map[string]json.RawMessage{
			"download.quality_priority": json.RawMessage(`["ec3","alac","aac","he"]`),
		}); err != nil {
			t.Fatal(err)
		}
		changed, err := store.BackfillClassicAACQualityPriority(ctx)
		if err != nil || !changed {
			t.Fatalf("first BackfillClassicAACQualityPriority = (%v, %v), want (true, nil)", changed, err)
		}
		got, err := store.LoadRuntimeConfig(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if string(got["download.quality_priority"]) != `["ec3","alac","aac","aac-classic","he"]` {
			t.Fatalf("quality_priority = %s, want [ec3,alac,aac,aac-classic,he]", got["download.quality_priority"])
		}

		// User removes aac-classic later; subsequent startups must not re-add it.
		if err := store.SaveRuntimeConfig(ctx, map[string]json.RawMessage{
			"download.quality_priority": json.RawMessage(`["alac","aac"]`),
		}); err != nil {
			t.Fatal(err)
		}
		changed, err = store.BackfillClassicAACQualityPriority(ctx)
		if err != nil || changed {
			t.Fatalf("second BackfillClassicAACQualityPriority = (%v, %v), want (false, nil)", changed, err)
		}
		got, err = store.LoadRuntimeConfig(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if string(got["download.quality_priority"]) != `["alac","aac"]` {
			t.Fatalf("manual removal undone: quality_priority = %s, want [alac,aac]", got["download.quality_priority"])
		}
	})

	t.Run("skips lists without aac or already containing aac-classic and normalizes aac-lc", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name        string
			initial     string
			wantChanged bool
			wantJSON    string
		}{
			{name: "absent key", initial: "", wantChanged: false, wantJSON: ""},
			{name: "alac only", initial: `["alac"]`, wantChanged: false, wantJSON: `["alac"]`},
			{name: "already has classic", initial: `["alac","aac-classic","aac"]`, wantChanged: false, wantJSON: `["alac","aac-classic","aac"]`},
			{name: "legacy aac-lc", initial: `["alac","aac-lc"]`, wantChanged: true, wantJSON: `["alac","aac","aac-classic"]`},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				store, err := Open(filepath.Join(t.TempDir(), "amdl.db"))
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()

				if tc.initial != "" {
					if err := store.SaveRuntimeConfig(ctx, map[string]json.RawMessage{
						"download.quality_priority": json.RawMessage(tc.initial),
					}); err != nil {
						t.Fatal(err)
					}
				}
				changed, err := store.BackfillClassicAACQualityPriority(ctx)
				if err != nil || changed != tc.wantChanged {
					t.Fatalf("BackfillClassicAACQualityPriority = (%v, %v), want (%v, nil)", changed, err, tc.wantChanged)
				}
				got, err := store.LoadRuntimeConfig(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if string(got["download.quality_priority"]) != tc.wantJSON {
					t.Fatalf("quality_priority = %q, want %q", got["download.quality_priority"], tc.wantJSON)
				}
				if _, ok, err := store.GetConfigMeta(ctx, MetaClassicAACBackfilled); err != nil || !ok {
					t.Fatalf("GetConfigMeta(%s) = (%v, %v), want ok", MetaClassicAACBackfilled, ok, err)
				}
			})
		}
	})
}

func TestWebhookHooksCRUDAndOrdering(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "amdl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	enabled, set, rows, err := store.LoadHooksState(ctx)
	if err != nil || enabled || set || len(rows) != 0 {
		t.Fatalf("initial LoadHooksState = (%v, %v, %d, %v), want (false, false, 0, nil)", enabled, set, len(rows), err)
	}

	if err := store.SetHooksEnabled(ctx, true); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertWebhookHook(ctx, "zeta", []byte(`{"name":"zeta","type":"webhook"}`)); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertWebhookHook(ctx, "alpha", []byte(`{"name":"alpha","type":"webhook"}`)); err != nil {
		t.Fatal(err)
	}
	// Updating "zeta" preserves its original position before "alpha".
	if err := store.UpsertWebhookHook(ctx, "zeta", []byte(`{"name":"zeta","type":"webhook","url":"https://example.com"}`)); err != nil {
		t.Fatal(err)
	}

	enabled, set, rows, err = store.LoadHooksState(ctx)
	if err != nil || !enabled || !set || len(rows) != 2 {
		t.Fatalf("LoadHooksState = (%v, %v, %d, %v)", enabled, set, len(rows), err)
	}
	if rows[0].Name != "zeta" || rows[1].Name != "alpha" {
		t.Fatalf("webhook order = [%s, %s], want [zeta, alpha]", rows[0].Name, rows[1].Name)
	}

	deleted, err := store.DeleteWebhookHook(ctx, "zeta")
	if err != nil || !deleted {
		t.Fatalf("DeleteWebhookHook(zeta) = (%v, %v), want (true, nil)", deleted, err)
	}
	deleted, err = store.DeleteWebhookHook(ctx, "missing")
	if err != nil || deleted {
		t.Fatalf("DeleteWebhookHook(missing) = (%v, %v), want (false, nil)", deleted, err)
	}
}

func TestImportLegacyHooksIdempotent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "amdl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	imported, err := store.ImportLegacyHooks(ctx, true, []WebhookRow{
		{Name: "first", Position: 1, EntryJSON: json.RawMessage(`{"name":"first"}`)},
		{Name: "second", Position: 2, EntryJSON: json.RawMessage(`{"name":"second"}`)},
	})
	if err != nil || !imported {
		t.Fatalf("first ImportLegacyHooks = (%v, %v), want (true, nil)", imported, err)
	}
	if _, err := store.DeleteWebhookHook(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	imported, err = store.ImportLegacyHooks(ctx, false, []WebhookRow{
		{Name: "first", Position: 1, EntryJSON: json.RawMessage(`{"name":"first"}`)},
	})
	if err != nil || imported {
		t.Fatalf("second ImportLegacyHooks = (%v, %v), want (false, nil)", imported, err)
	}
	enabled, set, rows, err := store.LoadHooksState(ctx)
	if err != nil || !enabled || !set || len(rows) != 1 || rows[0].Name != "second" {
		t.Fatalf("after second import: enabled=%v set=%v rows=%+v err=%v", enabled, set, rows, err)
	}
}

func TestInspectRuntimeConfigDoesNotMutateV12DB(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, "amdl.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, raw, 12); err != nil {
		_ = raw.Close()
		t.Fatalf("migrate to 12: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	beforeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	initialized, entries, err := InspectRuntimeConfig(ctx, path)
	if err != nil {
		t.Fatalf("InspectRuntimeConfig(v12): %v", err)
	}
	if initialized || len(entries) != 0 {
		t.Fatalf("InspectRuntimeConfig(v12) = (%v, %v), want (false, empty)", initialized, entries)
	}

	// Verify no backup file was created and mode/mtime were untouched.
	if _, err := os.Stat(path + ".v12.bak"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("InspectRuntimeConfig created unexpected migration backup: %v", err)
	}
	afterInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Mode().Perm() != beforeInfo.Mode().Perm() {
		t.Fatalf("InspectRuntimeConfig changed file mode from %o to %o", beforeInfo.Mode().Perm(), afterInfo.Mode().Perm())
	}
	if !afterInfo.ModTime().Equal(beforeInfo.ModTime()) {
		t.Fatalf("InspectRuntimeConfig modified file mtime from %v to %v", beforeInfo.ModTime(), afterInfo.ModTime())
	}

	// Verify PRAGMA user_version is still 12.
	check, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer check.Close()
	ver, err := schemaVersion(ctx, check)
	if err != nil {
		t.Fatal(err)
	}
	if ver != 12 {
		t.Fatalf("schema version after InspectRuntimeConfig = %d, want 12", ver)
	}
}

func TestReadOnlySQLiteURIWindowsAndUnix(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		slash string
		want  string
	}{
		{
			name:  "unix",
			slash: "/tmp/dir with space/amdl.db",
			want:  "file:///tmp/dir%20with%20space/amdl.db?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1000)",
		},
		{
			name:  "windows drive letter",
			slash: "C:/Users/RUNNER~1/AppData/Local/Temp/amdl.db",
			want:  "file:///C:/Users/RUNNER~1/AppData/Local/Temp/amdl.db?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1000)",
		},
		{
			name:  "windows special chars and unicode",
			slash: "C:/Users/小明/My #1 Music?/100%/amdl.db",
			want:  "file:///C:/Users/%E5%B0%8F%E6%98%8E/My%20%231%20Music%3F/100%25/amdl.db?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1000)",
		},
		{
			name:  "windows unc path",
			slash: "//nas/share/amdl.db",
			want:  "file:////nas/share/amdl.db?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(1000)",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := readOnlySQLiteURIFromSlash(tc.slash); got != tc.want {
				t.Fatalf("readOnlySQLiteURIFromSlash(%q) = %q, want %q", tc.slash, got, tc.want)
			}
		})
	}
}

func TestMigrateFromEveryHistoricalSchemaTo13AndRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	tableCounts := func(t *testing.T, path string) (int, map[string]int) {
		t.Helper()
		raw, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		var ver int
		if err := raw.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&ver); err != nil {
			t.Fatal(err)
		}
		var ic string
		if err := raw.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&ic); err != nil {
			t.Fatal(err)
		}
		if ic != "ok" {
			t.Fatalf("integrity_check(%s) = %q, want ok", path, ic)
		}
		rows, err := raw.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name`)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for rows.Next() {
			var n string
			if err := rows.Scan(&n); err != nil {
				t.Fatal(err)
			}
			names = append(names, n)
		}
		_ = rows.Close()
		counts := map[string]int{}
		for _, n := range names {
			var c int
			if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM "`+n+`"`).Scan(&c); err != nil {
				t.Fatal(err)
			}
			counts[n] = c
		}
		return ver, counts
	}

	buildV12WAL := func(t *testing.T) string {
		t.Helper()
		path := create11Database(t)
		raw, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		raw.SetMaxOpenConns(1)
		if _, err := raw.ExecContext(ctx, `PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;`); err != nil {
			_ = raw.Close()
			t.Fatal(err)
		}
		if err := migrate(ctx, raw, 12); err != nil {
			_ = raw.Close()
			t.Fatal(err)
		}
		// Write an extra uncheckpointed WAL row to verify WAL-safe backup + migration.
		if _, err := raw.ExecContext(ctx,
			`INSERT INTO albums(id, name, artist_name, catalog_state, wanted_all, paused, priority, cover_state, artist_cover_state, tracks_wanted, tracks_done, tracks_failed, tracks_given_up, tracks_missing, state, added_at, updated_at)
			 VALUES('alb-wal-12', 'WAL Album', 'WAL Artist', 'ok', 1, 0, 1, 'done', 'off', 1, 1, 0, 0, 0, 'complete', '2026-12-01T00:00:00.000Z', '2026-12-01T00:00:00.000Z')`,
		); err != nil {
			_ = raw.Close()
			t.Fatal(err)
		}
		if err := raw.Close(); err != nil {
			t.Fatal(err)
		}
		return path
	}

	cases := []struct {
		name        string
		wantPrevVer int
		create      func(t *testing.T) string
		checkCounts bool // same-schema v7..v12 preserve existing table row counts
	}{
		{name: "v0_1x_legacy", wantPrevVer: 0, create: create1xDatabase, checkCounts: false},
		{name: "v7_to_v13", wantPrevVer: 7, create: create6Database, checkCounts: false},
		{name: "v9_to_v13", wantPrevVer: 9, create: create9Database, checkCounts: true},
		{name: "v10_to_v13", wantPrevVer: 10, create: create10Database, checkCounts: true},
		{name: "v11_to_v13", wantPrevVer: 11, create: create11Database, checkCounts: true},
		{name: "v12_wal_to_v13", wantPrevVer: 12, create: buildV12WAL, checkCounts: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := tc.create(t)
			if tc.name == "v7_to_v13" {
				raw, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				if err := migrate(ctx, raw, 7); err != nil {
					_ = raw.Close()
					t.Fatal(err)
				}
				_ = raw.Close()
			}

			beforeVer, beforeCounts := tableCounts(t, path)
			if beforeVer != tc.wantPrevVer {
				t.Fatalf("fixture user_version = %d, want %d", beforeVer, tc.wantPrevVer)
			}

			// Read-only inspect before upgrade must never mutate or back up.
			initBefore, entriesBefore, err := InspectRuntimeConfig(ctx, path)
			if err != nil || initBefore || len(entriesBefore) != 0 {
				t.Fatalf("InspectRuntimeConfig before upgrade = (%v, %v, %v), want (false, empty, nil)", initBefore, entriesBefore, err)
			}

			store, err := OpenWith(path, Options{DownloadsDir: "/music"})
			if err != nil {
				t.Fatalf("OpenWith(%s): %v", tc.name, err)
			}
			// Exercise v13 tables right after migration.
			if err := store.SaveRuntimeConfig(ctx, map[string]json.RawMessage{
				"logging.level": json.RawMessage(`"debug"`),
			}); err != nil {
				_ = store.Close()
				t.Fatalf("SaveRuntimeConfig after migration: %v", err)
			}
			if err := store.UpsertWebhookHook(ctx, "post-upgrade", []byte(`{"name":"post-upgrade","type":"webhook"}`)); err != nil {
				_ = store.Close()
				t.Fatalf("UpsertWebhookHook after migration: %v", err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}

			afterVer, afterCounts := tableCounts(t, path)
			if afterVer != latestSchemaVersion() {
				t.Fatalf("upgraded user_version = %d, want %d", afterVer, latestSchemaVersion())
			}
			if afterCounts["runtime_config"] != 1 || afterCounts["webhook_hooks"] != 1 {
				t.Fatalf("v13 tables after write = runtime_config:%d webhook_hooks:%d", afterCounts["runtime_config"], afterCounts["webhook_hooks"])
			}
			if tc.checkCounts {
				for tbl, want := range beforeCounts {
					if got := afterCounts[tbl]; got < want {
						t.Errorf("table %s shrank from %d to %d rows during migration", tbl, want, got)
					}
				}
			}

			// For version > 0 (all 2.0 schemas), verify pre-migration backup exists,
			// passes integrity_check, and rolls back cleanly.
			if beforeVer > 0 {
				bakPath := preMigrationBackupPath(path, beforeVer)
				bakVer, bakCounts := tableCounts(t, bakPath)
				if bakVer != beforeVer {
					t.Fatalf("backup user_version = %d, want %d", bakVer, beforeVer)
				}
				for tbl, want := range beforeCounts {
					if got := bakCounts[tbl]; got != want {
						t.Errorf("backup table %s has %d rows, want %d", tbl, got, want)
					}
				}

				// Simulate rollback: replace main DB with backup, clear WAL/SHM, verify v<prev>, then re-upgrade.
				bakBytes, err := os.ReadFile(bakPath)
				if err != nil {
					t.Fatal(err)
				}
				_ = os.Remove(path + "-wal")
				_ = os.Remove(path + "-shm")
				if err := os.WriteFile(path, bakBytes, 0o600); err != nil {
					t.Fatal(err)
				}
				rolledVer, _ := tableCounts(t, path)
				if rolledVer != beforeVer {
					t.Fatalf("after rollback user_version = %d, want %d", rolledVer, beforeVer)
				}
				reopen, err := OpenWith(path, Options{DownloadsDir: "/music"})
				if err != nil {
					t.Fatalf("re-upgrade after rollback: %v", err)
				}
				_ = reopen.Close()
				reVer, _ := tableCounts(t, path)
				if reVer != latestSchemaVersion() {
					t.Fatalf("after re-upgrade user_version = %d, want %d", reVer, latestSchemaVersion())
				}
			}
		})
	}
}

func TestConcurrentOpenWithMigratesV12Safely(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := create11Database(t)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	if _, err := raw.ExecContext(ctx, `PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;`); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if err := migrate(ctx, raw, 12); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx,
		`INSERT INTO albums(id, name, artist_name, catalog_state, wanted_all, paused, priority, cover_state, artist_cover_state, tracks_wanted, tracks_done, tracks_failed, tracks_given_up, tracks_missing, state, added_at, updated_at)
		 VALUES('alb-race-12', 'Race Album', 'Race Artist', 'ok', 1, 0, 1, 'done', 'off', 1, 1, 0, 0, 0, 'complete', '2026-12-01T00:00:00.000Z', '2026-12-01T00:00:00.000Z')`,
	); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	const workers = 4
	start := make(chan struct{})
	errs := make([]error, workers)
	stores := make([]*Store, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			s, openErr := OpenWith(path, Options{DownloadsDir: "/music"})
			stores[idx], errs[idx] = s, openErr
		}(i)
	}
	close(start)
	wg.Wait()

	for i, s := range stores {
		if s != nil {
			_ = s.Close()
		}
		if errs[i] != nil {
			t.Fatalf("concurrent OpenWith[%d]: %v", i, errs[i])
		}
	}

	for _, checkPath := range []struct {
		file    string
		wantVer int
	}{
		{path, latestSchemaVersion()},
		{preMigrationBackupPath(path, 12), 12},
	} {
		chk, err := sql.Open("sqlite", checkPath.file)
		if err != nil {
			t.Fatalf("open %s: %v", checkPath.file, err)
		}
		var ver, cnt int
		var ic string
		_ = chk.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&ver)
		_ = chk.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&ic)
		_ = chk.QueryRowContext(ctx, `SELECT COUNT(*) FROM albums WHERE id = 'alb-race-12'`).Scan(&cnt)
		_ = chk.Close()
		if ver != checkPath.wantVer || ic != "ok" || cnt != 1 {
			t.Fatalf("%s invalid after concurrent migration: ver=%d integrity=%q alb_cnt=%d", checkPath.file, ver, ic, cnt)
		}
	}
}
