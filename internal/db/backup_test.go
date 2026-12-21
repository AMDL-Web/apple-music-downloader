package db

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func assertNoBackupFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.Contains(name, ".bak") {
			t.Fatalf("unexpected backup file %q in %s", name, dir)
		}
	}
}

func TestOpenSkipsBackupForFreshAndCurrentDatabases(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "amdl.db")

	// Fresh database (v0 -> latest): no backup should be created.
	store, err := Open(path)
	if err != nil {
		t.Fatalf("open fresh db: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	assertNoBackupFiles(t, dir)

	// Already up-to-date database (latest -> latest): no backup should be created.
	store, err = Open(path)
	if err != nil {
		t.Fatalf("reopen current db: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	assertNoBackupFiles(t, dir)
}

func TestOpenSkipsBackupForNewerAndReleaseCandidateSchemas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		version int
	}{
		{name: "newer", version: latestSchemaVersion() + 1},
		{name: "release-candidate", version: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "amdl.db")
			raw, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := raw.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, tc.version)); err != nil {
				_ = raw.Close()
				t.Fatal(err)
			}
			if err := raw.Close(); err != nil {
				t.Fatal(err)
			}
			store, err := Open(path)
			if err == nil {
				_ = store.Close()
				t.Fatalf("Open accepted schema version %d", tc.version)
			}
			assertNoBackupFiles(t, dir)
		})
	}
}

func TestOpenSkipsBackupForInMemoryAndURIDatabases(t *testing.T) {
	cwd := t.TempDir()
	origWD, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(cwd); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(origWD) })

	store, err := Open(":memory:")
	if err != nil {
		t.Fatalf("open :memory: db: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	assertNoBackupFiles(t, cwd)

	// Pre-populate a file: URI database at v9 and reopen it through Open.
	uriDir := t.TempDir()
	uriFile := filepath.Join(uriDir, "uri.db")
	raw, err := sql.Open("sqlite", uriFile)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	if err := migrateWith(context.Background(), raw, 9, migrationEnv{downloadsDir: "/music", now: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)}); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	uriStore, err := Open("file:" + filepath.ToSlash(uriFile))
	if err != nil {
		t.Fatalf("open file: URI db: %v", err)
	}
	if err := uriStore.Close(); err != nil {
		t.Fatal(err)
	}
	assertNoBackupFiles(t, uriDir)
	assertNoBackupFiles(t, cwd)
}

func TestOpenCreatesWALSafeBackupBeforeMigration(t *testing.T) {
	t.Parallel()
	path := create9Database(t)

	// Switch the v9 database to WAL mode and write a committed row that stays
	// uncheckpointed in the WAL file while an idle peer connection keeps SQLite
	// from auto-checkpointing on close.
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	writer.SetMaxOpenConns(1)
	for _, stmt := range []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA wal_autocheckpoint=0`,
		`INSERT INTO runs(id, input, type, status, plan, created_at, updated_at)
			VALUES('run-wal-only', 'https://music.apple.com/us/album/99', 'album', 'completed', '{"scope":"audio"}', '2026-11-04T00:00:00.000Z', '2026-11-04T00:00:00.000Z')`,
	} {
		if _, err := writer.Exec(stmt); err != nil {
			_ = writer.Close()
			t.Fatalf("%s: %v", stmt, err)
		}
	}

	// Keep a second idle connection attached so closing writer does not checkpoint WAL.
	holder, err := sql.Open("sqlite", path)
	if err != nil {
		_ = writer.Close()
		t.Fatal(err)
	}
	holder.SetMaxOpenConns(1)
	var one int
	if err := holder.QueryRow(`SELECT 1`).Scan(&one); err != nil {
		_ = holder.Close()
		_ = writer.Close()
		t.Fatal(err)
	}
	before := dumpAll(t, holder)
	if err := writer.Close(); err != nil {
		_ = holder.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })

	// Confirm the WAL file actually holds uncheckpointed pages and that the main
	// database file does not contain the new row yet.
	walInfo, err := os.Stat(path + "-wal")
	if err != nil {
		t.Fatalf("expected active WAL file: %v", err)
	}
	if walInfo.Size() == 0 {
		t.Fatal("expected non-empty WAL file with uncheckpointed rows")
	}
	mainBytes, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(mainBytes, []byte("run-wal-only")) {
		t.Fatal("expected run-wal-only to remain uncheckpointed in WAL before Open")
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open v9 database with active WAL: %v", err)
	}
	defer store.Close()

	if got := userVersion(t, store.db); got != latestSchemaVersion() {
		t.Fatalf("live user_version = %d, want %d", got, latestSchemaVersion())
	}
	var liveScope string
	if err := store.db.QueryRow(`SELECT scope FROM runs WHERE id = 'run-wal-only'`).Scan(&liveScope); err != nil {
		t.Fatalf("query live run-wal-only: %v", err)
	}
	if liveScope != "audio" {
		t.Fatalf("live run-wal-only scope = %q, want audio", liveScope)
	}

	backupPath := path + ".v9.bak"
	info, err := os.Stat(backupPath)
	if err != nil {
		t.Fatalf("expected backup file %s: %v", backupPath, err)
	}
	if runtime.GOOS != "windows" {
		if got := info.Mode().Perm(); got != 0o600 {
			t.Fatalf("backup permissions = %04o, want 0600", got)
		}
	}
	// Verify no leftover temp files or WAL sidecars for the backup.
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".tmp") {
			t.Fatalf("leftover temp file %q", name)
		}
		if name == filepath.Base(backupPath)+"-wal" || name == filepath.Base(backupPath)+"-shm" {
			t.Fatalf("backup should be standalone without sidecar %q", name)
		}
	}

	// Copy the backup file alone into an isolated directory to verify it is a
	// completely self-contained SQLite database at schema v9 with all WAL rows.
	isolated := filepath.Join(t.TempDir(), "restored.db")
	bakBytes, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(isolated, bakBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	bakDB, err := sql.Open("sqlite", isolated)
	if err != nil {
		t.Fatal(err)
	}
	defer bakDB.Close()

	if got := userVersion(t, bakDB); got != 9 {
		t.Fatalf("backup user_version = %d, want 9", got)
	}
	bakDump := dumpAll(t, bakDB)
	if !reflect.DeepEqual(bakDump, before) {
		t.Fatalf("backup data mismatch vs pre-migration state")
	}
	if _, ok := bakDump["runs"]["run-wal-only"]; !ok {
		t.Fatal("backup is missing uncheckpointed WAL row run-wal-only")
	}
}

func TestOpenBackupEscapesSingleQuotesInPath(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "user's dir")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "amdl's.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	if err := migrateWith(context.Background(), raw, 9, migrationEnv{downloadsDir: "/music", now: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)}); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open path with quotes: %v", err)
	}
	defer store.Close()

	backupPath := path + ".v9.bak"
	bakDB, err := sql.Open("sqlite", backupPath)
	if err != nil {
		t.Fatal(err)
	}
	defer bakDB.Close()
	if got := userVersion(t, bakDB); got != 9 {
		t.Fatalf("backup user_version = %d, want 9", got)
	}
}

func TestOpenPreservesExistingPreMigrationBackup(t *testing.T) {
	t.Parallel()
	path := create9Database(t)
	backupPath := path + ".v9.bak"
	sentinel := []byte("original-v9-snapshot-sentinel")
	if err := os.WriteFile(backupPath, sentinel, 0o600); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open with pre-existing backup: %v", err)
	}
	defer store.Close()

	if got := userVersion(t, store.db); got != latestSchemaVersion() {
		t.Fatalf("user_version = %d, want %d", got, latestSchemaVersion())
	}
	got, err := os.ReadFile(backupPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, sentinel) {
		t.Fatalf("pre-existing backup was overwritten: got %q, want %q", got, sentinel)
	}
}

func TestOpenAbortsMigrationWhenBackupFails(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not enforce POSIX directory write bits the same way")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permission checks")
	}

	path := create9Database(t)
	dir := filepath.Dir(path)

	// Enable WAL and keep an idle connection open so the -wal and -shm files
	// already exist and are writable; making the directory read-only then lets
	// OpenWith pass its PRAGMAs and fail specifically during backup creation.
	holder, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	holder.SetMaxOpenConns(1)
	if _, err := holder.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		_ = holder.Close()
		t.Fatal(err)
	}
	if _, err := holder.Exec(`INSERT INTO runs(id, input, type, status, plan, created_at, updated_at)
		VALUES('run-before-fail', 'https://music.apple.com/us/album/88', 'album', 'completed', '{"scope":"audio"}', '2026-11-04T00:00:00.000Z', '2026-11-04T00:00:00.000Z')`); err != nil {
		_ = holder.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })

	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	store, err := Open(path)
	if err == nil {
		_ = store.Close()
		t.Fatal("Open succeeded despite read-only directory preventing backup creation")
	}
	if !strings.Contains(err.Error(), "backup") {
		t.Fatalf("expected backup error, got: %v", err)
	}

	// Restore directory permissions and verify the database remained untouched at v9.
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	assertNoBackupFiles(t, dir)

	if got := userVersion(t, holder); got != 9 {
		t.Fatalf("database user_version after backup failure = %d, want 9 (untouched)", got)
	}
	if cols := columnsOf(t, holder, "runs"); cols["scope"] {
		t.Fatal("migration 10 ran despite backup failure: runs.scope column exists")
	}
	var count int
	if err := holder.QueryRow(`SELECT COUNT(*) FROM runs WHERE id = 'run-before-fail'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("expected run-before-fail to remain intact, count = %d", count)
	}
}

func TestVacuumIntoTargetFormatsNoLockURI(t *testing.T) {
	t.Parallel()
	plain, err := vacuumIntoTarget("/amdl/data/amdl.db.bak-123.tmp", false)
	if err != nil {
		t.Fatalf("plain target: %v", err)
	}
	if plain != "/amdl/data/amdl.db.bak-123.tmp" {
		t.Fatalf("plain target = %q", plain)
	}

	uri, err := vacuumIntoTarget("/amdl/data/amdl.db.bak-123.tmp", true)
	if err != nil {
		t.Fatalf("nolock URI target: %v", err)
	}
	if !strings.HasPrefix(uri, "file:") || !strings.HasSuffix(uri, "?nolock=1") || !strings.Contains(uri, "/amdl/data/amdl.db.bak-123.tmp") {
		t.Fatalf("nolock URI target = %q, want file:...?nolock=1", uri)
	}

	// Verify SQLite itself accepts the URI form generated for nolock platforms.
	path := create9Database(t)
	db, err := sql.Open(DriverName, "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	dst := filepath.Join(filepath.Dir(path), "uri-backup.db")
	dstURI, err := vacuumIntoTarget(dst, true)
	if err != nil {
		t.Fatal(err)
	}
	escaped := strings.ReplaceAll(dstURI, "'", "''")
	if _, err := db.ExecContext(context.Background(), fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		t.Fatalf("VACUUM INTO %q failed: %v", dstURI, err)
	}
	bakDB, err := sql.Open(DriverName, dst)
	if err != nil {
		t.Fatal(err)
	}
	defer bakDB.Close()
	if got := userVersion(t, bakDB); got != 9 {
		t.Fatalf("URI backup user_version = %d, want 9", got)
	}
}
