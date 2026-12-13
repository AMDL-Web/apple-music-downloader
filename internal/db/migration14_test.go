package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestMigrateTo14AddsAccountEnabledDefaultTrue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "amdl.db")

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, raw, 13); err != nil {
		t.Fatal(err)
	}
	nowStr := formatTime(time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC))
	if _, err := raw.ExecContext(ctx, `INSERT INTO accounts(id, name, region, position, library_sync, apple_library, state, added_at, seen_at) VALUES('a1', 'a@icloud.com', 'cn', 0, 1, 1, 'active', ?, ?)`, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open(v13 -> latest): %v", err)
	}
	defer store.Close()

	if got := userVersion(t, store.db); got != latestSchemaVersion() {
		t.Fatalf("user_version = %d, want %d", got, latestSchemaVersion())
	}
	a, err := store.GetAccount(ctx, "a1")
	if err != nil {
		t.Fatalf("GetAccount(a1): %v", err)
	}
	if !a.Enabled {
		t.Fatalf("migrated account a1 Enabled = false, want true")
	}

	off := false
	updated, err := store.UpdateAccount(ctx, "a1", AccountPatch{Enabled: &off})
	if err != nil {
		t.Fatalf("UpdateAccount(enabled=false): %v", err)
	}
	if updated.Enabled {
		t.Fatalf("updated account a1 Enabled = true, want false")
	}

	// Re-syncing a missing account by Apple ID preserves its enabled switch.
	if _, err := store.SyncAccounts(ctx, AccountDiscovery{Complete: true}); err != nil {
		t.Fatalf("SyncAccounts(mark missing): %v", err)
	}
	if _, err := store.SyncAccounts(ctx, AccountDiscovery{
		Complete: true,
		Seen:     []SeenAccount{{ID: "a1-new", Name: "a@icloud.com", Region: "cn"}},
	}); err != nil {
		t.Fatalf("SyncAccounts(replace missing): %v", err)
	}
	replaced, err := store.GetAccount(ctx, "a1-new")
	if err != nil {
		t.Fatalf("GetAccount(a1-new): %v", err)
	}
	if replaced.Enabled {
		t.Fatalf("replaced account Enabled = true, want preserved false")
	}
}
