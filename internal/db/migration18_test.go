package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMigrateTo18CompositeOrderIndexAndQueryPlans(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "v17.db")

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	raw.SetMaxOpenConns(1)
	if err := migrateWith(ctx, raw, 17, migrationEnv{now: now}); err != nil {
		raw.Close()
		t.Fatalf("migrate to 17: %v", err)
	}
	ts := formatTime(now)
	if _, err := raw.ExecContext(ctx, `INSERT INTO apple_library_items
		(account_id, kind, item_id, catalog_id, url, name, artist_name, album_name, add_order, updated_at)
		VALUES ('acc-1', 'songs', 'i.1', '1001', 'https://music.apple.com/us/song/1001', 'Alpha', 'Artist', 'Album', 10, ?)`, ts); err != nil {
		raw.Close()
		t.Fatalf("seed apple_library_items: %v", err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	if ver := userVersion(t, store.db); ver != latestSchemaVersion() {
		t.Fatalf("user_version = %d, want %d", ver, latestSchemaVersion())
	}

	cases := []struct {
		name  string
		query string
		args  []any
	}{
		{
			name:  "ScanAppleLibrary",
			query: appleLibraryScanQuery,
			args:  []any{"acc-1", "songs"},
		},
		{
			name: "ListAppleLibrarySortAddedDesc",
			query: `SELECT ` + appleLibraryColumns + ` FROM apple_library_items
				WHERE account_id=? AND kind=?
				ORDER BY add_order DESC, name COLLATE NOCASE ASC, item_id ASC LIMIT ? OFFSET ?`,
			args: []any{"acc-1", "songs", 200, 0},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := explainPlan(t, store.db, tc.query, tc.args...)
			if !strings.Contains(plan, "idx_apple_library_items_order") {
				t.Errorf("%s plan does not use idx_apple_library_items_order:\n%s", tc.name, plan)
			}
			if strings.Contains(strings.ToUpper(plan), "USE TEMP B-TREE FOR ORDER BY") {
				t.Errorf("%s plan still uses temp B-tree for ORDER BY:\n%s", tc.name, plan)
			}
		})
	}

	// Verify idempotency: running migrateTo18 again succeeds cleanly.
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateTo18(ctx, tx, migrationEnv{now: now}); err != nil {
		_ = tx.Rollback()
		t.Fatalf("second migrateTo18 failed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}
