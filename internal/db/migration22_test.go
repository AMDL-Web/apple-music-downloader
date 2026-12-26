package db

import (
	"database/sql"
	"os"
	"testing"
)

// A pending v21 file can have a previous path and completion time even if
// the interrupted job only requested missing tracks.
func TestUpgradeKeepsFileWithoutInferringOverwritePermission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := create1xDatabase(t)
	old, err := sql.Open(DriverName, path)
	if err != nil {
		t.Fatal(err)
	}
	old.SetMaxOpenConns(1)
	defer old.Close()
	if err := migrateWith(ctx, old, 21, migrationEnv{now: now()}); err != nil {
		t.Fatal(err)
	}
	stamp := formatTime(now())
	if _, err := old.ExecContext(ctx, `INSERT INTO files (owner_kind,owner_id,song_id,slot,audio_state,path,completed_at,updated_at)
        VALUES ('album','existing','track','main','pending','kept.m4a',?,?)`, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	upgraded, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	var file, completed string
	var replace bool
	if err := upgraded.readDB.QueryRowContext(ctx, `SELECT path,completed_at,replace_pending FROM files WHERE owner_id='existing'`).Scan(&file, &completed, &replace); err != nil {
		t.Fatal(err)
	}
	if file != "kept.m4a" || completed != stamp || replace {
		t.Fatalf("migrated slot = %q, %q, replace %v", file, completed, replace)
	}
	if _, err := os.Stat(preMigrationBackupPath(path, 21)); err != nil {
		t.Fatal(err)
	}
}
