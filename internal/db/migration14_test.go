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

func TestDisablingDefaultAccountPromotesNextEnabledAccount(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "amdl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if _, err := store.SyncAccounts(ctx, AccountDiscovery{
		Complete: true,
		Seen: []SeenAccount{
			{ID: "cn", Name: "cn@icloud.com", Region: "cn"},
			{ID: "jp", Name: "jp@icloud.com", Region: "jp"},
			{ID: "us", Name: "us@icloud.com", Region: "us"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	off, on := false, true
	// Disabling default "cn" promotes the first enabled active account ("jp") to position 0.
	updated, err := store.UpdateAccount(ctx, "cn", AccountPatch{Enabled: &off})
	if err != nil {
		t.Fatal(err)
	}
	if updated.Enabled || updated.Position != 1 {
		t.Fatalf("disabled cn = %+v, want Enabled=false Position=1", updated)
	}
	list, err := store.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if list[0].ID != "jp" || list[0].Position != 0 || !list[0].Enabled || list[1].ID != "cn" || list[2].ID != "us" {
		t.Fatalf("order after disabling cn = %+v, want [jp, cn, us]", list)
	}

	// Deleting default "jp" skips disabled "cn" and promotes enabled "us" to position 0.
	if err := store.DeleteAccount(ctx, "jp"); err != nil {
		t.Fatal(err)
	}
	list, err = store.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != "us" || list[0].Position != 0 || list[1].ID != "cn" {
		t.Fatalf("order after deleting jp = %+v, want [us, cn]", list)
	}

	// Disabling the last enabled account ("us") keeps order; re-enabling "cn" promotes "cn" to position 0.
	if _, err := store.UpdateAccount(ctx, "us", AccountPatch{Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	reEnabled, err := store.UpdateAccount(ctx, "cn", AccountPatch{Enabled: &on})
	if err != nil {
		t.Fatal(err)
	}
	if !reEnabled.Enabled || reEnabled.Position != 0 {
		t.Fatalf("re-enabled cn = %+v, want Enabled=true Position=0", reEnabled)
	}
}
