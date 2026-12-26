package db

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"amdl/internal/domain"
)

// The first discovery hands the rows from before accounts to one account,
// which becomes the default with the single account's switches; later
// accounts start with both off.
func TestSyncAccountsAdoptsUnownedRows(t *testing.T) {
	t.Parallel()
	store, err := Open(create6Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	res, err := store.SyncAccounts(ctx, AccountDiscovery{
		Seen:     []SeenAccount{{ID: "jp", Name: "jp@example.com", Region: "JP"}, {ID: "us", Name: "us@example.com", Region: "us"}},
		Adopt:    "us",
		Complete: true, AdoptLibrarySync: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Adopted != "us" || len(res.Added) != 2 {
		t.Fatalf("sync = %+v", res)
	}
	accounts, err := store.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 2 || accounts[0].ID != "us" || accounts[0].Position != 0 || !accounts[0].LibrarySync || !accounts[0].AppleLibrary {
		t.Fatalf("default = %+v", accounts)
	}
	if jp := accounts[1]; jp.ID != "jp" || jp.Position != 1 || jp.LibrarySync || !jp.AppleLibrary || jp.Region != "jp" || jp.Name != "jp@example.com" {
		t.Fatalf("second = %+v", jp)
	}
	anchor, err := store.LoadLibrarySyncAnchor(ctx, "us")
	if err != nil || len(anchor) != 2 {
		t.Fatalf("us anchor = %v, %v", anchor, err)
	}
	if counts, err := store.AppleLibraryCounts(ctx, "us"); err != nil || counts["albums"] != 1 || counts["playlists"] != 1 {
		t.Fatalf("us counts = %v, %v", counts, err)
	}
	if tracks, _, found, err := store.AppleLibraryPlaylistTracks(ctx, "us", "p.x"); err != nil || !found || len(tracks) != 1 {
		t.Fatalf("us p.x tracks = %v, %v, %v", tracks, found, err)
	}
	if v, err := store.AppleLibraryMeta(ctx, "us", "kind:albums"); err != nil || v == "" {
		t.Fatalf("us meta = %q, %v", v, err)
	}
	for _, table := range accountTables {
		var n int
		if err := store.db.QueryRow(`SELECT COUNT(*) FROM ` + table + ` WHERE account_id = ''`).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s keeps %d unowned rows (%v)", table, n, err)
		}
	}

	// A later discovery that misses one marks it missing and keeps its row;
	// adoption does not run again.
	res, err = store.SyncAccounts(ctx, AccountDiscovery{Seen: []SeenAccount{{ID: "jp", Region: "jp"}, {ID: "kr", Region: "kr"}}, Complete: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Adopted != "" || len(res.Added) != 1 || res.Added[0] != "kr" {
		t.Fatalf("second sync = %+v", res)
	}
	accounts, _ = store.ListAccounts(ctx)
	want := map[string]domain.AccountState{"us": domain.AccountMissing, "jp": domain.AccountActive, "kr": domain.AccountActive}
	for _, a := range accounts {
		if a.State != want[a.ID] {
			t.Errorf("%s state = %s, want %s", a.ID, a.State, want[a.ID])
		}
	}
	if accounts[1].Name != "jp@example.com" {
		t.Errorf("an empty name replaced the stored one: %+v", accounts[1])
	}
	if accounts[2].ID != "kr" || accounts[2].Position != 2 {
		t.Errorf("new account placed at %+v, want position 2", accounts[2])
	}
}

func TestSyncAccountsAdoptsPastAnEmptyID(t *testing.T) {
	t.Parallel()
	store, err := Open(create6Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	res, err := store.SyncAccounts(ctx, AccountDiscovery{Seen: []SeenAccount{{ID: ""}, {ID: "acc1"}}, Complete: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Adopted != "acc1" {
		t.Fatalf("sync = %+v, want acc1 to adopt", res)
	}
	accounts, err := store.ListAccounts(ctx)
	if err != nil || len(accounts) != 1 || accounts[0].ID != "acc1" || accounts[0].Position != 0 || !accounts[0].AppleLibrary {
		t.Fatalf("accounts = %+v, %v", accounts, err)
	}
	unowned := func() int {
		total := 0
		for _, table := range accountTables {
			var n int
			if err := store.db.QueryRow(`SELECT COUNT(*) FROM ` + table + ` WHERE account_id = ''`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			total += n
		}
		return total
	}
	if n := unowned(); n != 0 {
		t.Fatalf("%d rows left without an account", n)
	}

	// Rows without an account that show up while the table has accounts go
	// to the default account on the next discovery.
	if _, err := store.db.Exec(`INSERT INTO library_sync_anchor(account_id, position, song_id) VALUES('', 99, 'late')`); err != nil {
		t.Fatal(err)
	}
	res, err = store.SyncAccounts(ctx, AccountDiscovery{Seen: []SeenAccount{{ID: "acc1"}}, Complete: true})
	if err != nil || res.Adopted != "acc1" {
		t.Fatalf("second sync = %+v, %v", res, err)
	}
	if n := unowned(); n != 0 {
		t.Fatalf("%d rows left without an account after the second sync", n)
	}
	var owner string
	if err := store.db.QueryRow(`SELECT account_id FROM library_sync_anchor WHERE song_id = 'late'`).Scan(&owner); err != nil || owner != "acc1" {
		t.Fatalf("late row owner = %q, %v", owner, err)
	}
}

func TestUpdateAndDeleteAccount(t *testing.T) {
	t.Parallel()
	store, err := Open(create6Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if _, err := store.SyncAccounts(ctx, AccountDiscovery{Seen: []SeenAccount{{ID: "a"}, {ID: "b"}, {ID: "c"}}, Complete: true}); err != nil {
		t.Fatal(err)
	}
	on, top := true, 0
	got, err := store.UpdateAccount(ctx, "c", AccountPatch{LibrarySync: &on, Position: &top})
	if err != nil || !got.LibrarySync || got.Position != 0 {
		t.Fatalf("update c = %+v, %v", got, err)
	}
	order := func() []string {
		accounts, err := store.ListAccounts(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for i, a := range accounts {
			if a.Position != i {
				t.Errorf("%s at position %d, want %d", a.ID, a.Position, i)
			}
			ids = append(ids, a.ID)
		}
		return ids
	}
	if ids := order(); !reflect.DeepEqual(ids, []string{"c", "a", "b"}) {
		t.Fatalf("order = %v", ids)
	}
	if _, err := store.UpdateAccount(ctx, "nobody", AccountPatch{LibrarySync: &on}); err != ErrAccountNotFound {
		t.Fatalf("update unknown = %v", err)
	}

	// "a" adopted the unowned rows; deleting it drops them and moves "b" up.
	if err := store.DeleteAccount(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if ids := order(); !reflect.DeepEqual(ids, []string{"c", "b"}) {
		t.Fatalf("order after delete = %v", ids)
	}
	for _, table := range accountTables {
		var n int
		if err := store.db.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s keeps %d rows after the delete (%v)", table, n, err)
		}
	}
	var albums int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM albums`).Scan(&albums); err != nil || albums != 1 {
		t.Errorf("albums = %d (%v), want the record kept", albums, err)
	}
	if err := store.DeleteAccount(ctx, "a"); err != ErrAccountNotFound {
		t.Fatalf("second delete = %v", err)
	}
}

func TestSyncAccountsReplacesMissingAccountByName(t *testing.T) {
	t.Parallel()
	store, err := Open(create6Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	// Seed a legacy v2.3 account that adopted the unowned rows with library_sync=true.
	if _, err := store.SyncAccounts(ctx, AccountDiscovery{
		Seen:             []SeenAccount{{ID: "legacy-uuid-1", Name: "Alice@iCloud.com", Region: "us"}},
		Complete:         true,
		AdoptLibrarySync: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Startup on v2.4 before signing in marks the legacy account missing.
	if _, err := store.SyncAccounts(ctx, AccountDiscovery{Seen: nil, Complete: true}); err != nil {
		t.Fatal(err)
	}
	// Signing in with the same Apple ID natively produces a new native ID.
	// SyncAccounts should transfer the missing row's switches/position/tables and remove the stale row.
	if _, err := store.SyncAccounts(ctx, AccountDiscovery{
		Seen:     []SeenAccount{{ID: "native-sha256-id", Name: "alice@icloud.com", Region: "us"}},
		Complete: true,
	}); err != nil {
		t.Fatal(err)
	}

	accounts, err := store.ListAccounts(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(accounts) != 1 {
		t.Fatalf("accounts = %+v, want single replaced account", accounts)
	}
	got := accounts[0]
	if got.ID != "native-sha256-id" || got.State != domain.AccountActive || got.Position != 0 || !got.LibrarySync || !got.AppleLibrary {
		t.Fatalf("replaced account = %+v", got)
	}
	anchor, err := store.LoadLibrarySyncAnchor(ctx, "native-sha256-id")
	if err != nil || len(anchor) != 2 {
		t.Fatalf("transferred anchor = %v, %v", anchor, err)
	}
	if counts, err := store.AppleLibraryCounts(ctx, "native-sha256-id"); err != nil || counts["albums"] != 1 || counts["playlists"] != 1 {
		t.Fatalf("transferred counts = %v, %v", counts, err)
	}
}

func TestResetLegacyAccountsForMigration(t *testing.T) {
	t.Parallel()
	store, err := Open(create6Database(t))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()

	if _, err := store.SyncAccounts(ctx, AccountDiscovery{
		Seen: []SeenAccount{
			{ID: "legacy-1", Name: "one@icloud.com", Region: "cn"},
			{ID: "legacy-2", Name: "two@icloud.com", Region: "us"},
		},
		Adopt:            "legacy-1",
		Complete:         true,
		AdoptLibrarySync: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.ResetLegacyAccountsForMigration(ctx); err != nil {
		t.Fatal(err)
	}
	accounts, err := store.ListAccounts(ctx)
	if err != nil || len(accounts) != 0 {
		t.Fatalf("accounts after reset = %+v, %v; want empty", accounts, err)
	}
	// The first native sign-in adopts the preserved default account's anchor & cache.
	res, err := store.SyncAccounts(ctx, AccountDiscovery{
		Seen:             []SeenAccount{{ID: "native-1", Name: "one@icloud.com", Region: "cn"}},
		Complete:         true,
		AdoptLibrarySync: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Adopted != "native-1" {
		t.Fatalf("sync = %+v, want Adopted=native-1", res)
	}
	anchor, err := store.LoadLibrarySyncAnchor(ctx, "native-1")
	if err != nil || len(anchor) != 2 {
		t.Fatalf("re-adopted anchor = %v, %v", anchor, err)
	}
	if counts, err := store.AppleLibraryCounts(ctx, "native-1"); err != nil || counts["albums"] != 1 || counts["playlists"] != 1 {
		t.Fatalf("re-adopted counts = %v, %v", counts, err)
	}
}

func TestAccountSyncMigrationAndDeleteIncludeCloudTables(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

	seedCloudForAccount := func(t *testing.T, store *Store, acctID, libID string, rev uint32, jobID, dedupeKey string, cloudID uint32) {
		t.Helper()
		ctx := t.Context()
		if _, err := store.db.ExecContext(ctx,
			`INSERT INTO cloud_account_state(account_id, persistent_library_id, last_daap_revision, updated_at) VALUES(?, ?, ?, ?)`,
			acctID, libID, rev, formatTime(now)); err != nil {
			t.Fatalf("seed cloud_account_state: %v", err)
		}
		if err := store.CreateCloudJob(ctx, domain.CloudJobDetail{
			JobSummary: domain.CloudJobSummary{
				ID:               jobID,
				Kind:             domain.CloudJobKindUploadFiles,
				AccountID:        acctID,
				TargetStorefront: "us",
				Title:            "Upload " + acctID,
				Status:           domain.CloudJobCompleted,
				CreatedAt:        now,
				UpdatedAt:        now,
			},
			Items: []domain.CloudJobItem{{
				ID:         jobID + "-item-1",
				JobID:      jobID,
				Position:   0,
				SourceKind: "file",
				SourceRef:  "/tmp/a.m4a",
				Title:      "Track",
				Status:     domain.CloudItemCompleted,
				Outcome:    domain.CloudOutcomeUploaded,
				CloudID:    cloudID,
				DedupeKey:  dedupeKey,
				UpdatedAt:  now,
			}},
		}, []byte(`{}`)); err != nil {
			t.Fatalf("CreateCloudJob: %v", err)
		}
		if err := store.SaveCloudItem(ctx, acctID, domain.CloudJobItem{
			ID:         jobID + "-item-1",
			JobID:      jobID,
			Position:   0,
			SourceKind: "file",
			SourceRef:  "/tmp/a.m4a",
			Title:      "Track",
			Status:     domain.CloudItemCompleted,
			Outcome:    domain.CloudOutcomeUploaded,
			CloudID:    cloudID,
			DedupeKey:  dedupeKey,
			UpdatedAt:  now,
		}); err != nil {
			t.Fatalf("SaveCloudItem: %v", err)
		}
	}

	countRows := func(t *testing.T, store *Store, query string, args ...any) int {
		t.Helper()
		var n int
		if err := store.db.QueryRow(query, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}

	t.Run("SyncAccounts replacement preserves cloud identity ledger and jobs", func(t *testing.T) {
		t.Parallel()
		store, err := Open(create6Database(t))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ctx := t.Context()

		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen:     []SeenAccount{{ID: "acc-old", Name: "alice@icloud.com", Region: "us"}},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		seedCloudForAccount(t, store, "acc-old", "DEADBEEF01020304", 42, "cj-old", "file:sha256-aaa", 777)

		// Mark missing, then rediscover under a new native ID with the same Apple ID name.
		if _, err := store.SyncAccounts(ctx, AccountDiscovery{Seen: nil, Complete: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen:     []SeenAccount{{ID: "acc-new", Name: "Alice@iCloud.com", Region: "us"}},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}

		libID, rev, err := store.CloudIdentity(ctx, "acc-new")
		if err != nil || libID != "DEADBEEF01020304" || rev != 42 {
			t.Fatalf("CloudIdentity(acc-new) = (%q, %d, %v), want (DEADBEEF01020304, 42, nil)", libID, rev, err)
		}
		hit, ok, err := store.CloudUpload(ctx, "acc-new", "file:sha256-aaa")
		if err != nil || !ok || hit.CloudID != 777 {
			t.Fatalf("CloudUpload(acc-new) = (%+v, %v, %v), want cloud_id=777", hit, ok, err)
		}
		jobsPage, err := store.ListCloudJobs(ctx, domain.CloudJobListFilter{AccountID: "acc-new", Limit: 10})
		if err != nil || len(jobsPage.Jobs) != 1 || jobsPage.Jobs[0].ID != "cj-old" || jobsPage.Jobs[0].TotalItems != 1 {
			t.Fatalf("ListCloudJobs(acc-new) = (%+v, %v), want migrated job cj-old with 1 item", jobsPage, err)
		}
		for _, table := range []string{"cloud_account_state", "cloud_upload_ledger", "cloud_jobs"} {
			if n := countRows(t, store, `SELECT COUNT(*) FROM `+table+` WHERE account_id = 'acc-old'`); n != 0 {
				t.Fatalf("%s left %d orphaned rows for acc-old", table, n)
			}
		}
	})

	t.Run("ResetLegacyAccountsForMigration transfers default cloud rows and prunes others", func(t *testing.T) {
		t.Parallel()
		store, err := Open(create6Database(t))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ctx := t.Context()

		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen: []SeenAccount{
				{ID: "legacy-1", Name: "one@icloud.com", Region: "us"},
				{ID: "legacy-2", Name: "two@icloud.com", Region: "jp"},
			},
			Adopt:    "legacy-1",
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		seedCloudForAccount(t, store, "legacy-1", "1111222233334444", 11, "cj-1", "file:one", 101)
		seedCloudForAccount(t, store, "legacy-2", "5555666677778888", 22, "cj-2", "file:two", 202)

		if err := store.ResetLegacyAccountsForMigration(ctx); err != nil {
			t.Fatal(err)
		}
		if n := countRows(t, store, `SELECT COUNT(*) FROM cloud_job_items WHERE job_id = 'cj-2'`); n != 0 {
			t.Fatalf("legacy-2 cloud_job_items left %d orphans after ResetLegacyAccountsForMigration", n)
		}
		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen:     []SeenAccount{{ID: "native-1", Name: "one@icloud.com", Region: "us"}},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		libID, rev, err := store.CloudIdentity(ctx, "native-1")
		if err != nil || libID != "1111222233334444" || rev != 11 {
			t.Fatalf("CloudIdentity(native-1) = (%q, %d, %v), want (1111222233334444, 11, nil)", libID, rev, err)
		}
		hit, ok, err := store.CloudUpload(ctx, "native-1", "file:one")
		if err != nil || !ok || hit.CloudID != 101 {
			t.Fatalf("CloudUpload(native-1) = (%+v, %v, %v), want cloud_id=101", hit, ok, err)
		}
		jobsPage, err := store.ListCloudJobs(ctx, domain.CloudJobListFilter{AccountID: "native-1", Limit: 10})
		if err != nil || len(jobsPage.Jobs) != 1 || jobsPage.Jobs[0].ID != "cj-1" || jobsPage.Jobs[0].TotalItems != 1 {
			t.Fatalf("ListCloudJobs(native-1) = (%+v, %v), want cj-1 with 1 item", jobsPage, err)
		}
	})

	t.Run("DeleteAccount removes all cloud tables including cloud_job_items without touching other accounts", func(t *testing.T) {
		t.Parallel()
		store, err := Open(create6Database(t))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ctx := t.Context()

		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen:     []SeenAccount{{ID: "acc-del"}, {ID: "acc-keep"}},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		seedCloudForAccount(t, store, "acc-del", "AAAABBBBCCCCDDDD", 7, "cj-del", "file:del", 301)
		seedCloudForAccount(t, store, "acc-keep", "EEEEFFFF00001111", 9, "cj-keep", "file:keep", 302)

		if err := store.DeleteAccount(ctx, "acc-del"); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"cloud_account_state", "cloud_upload_ledger", "cloud_jobs"} {
			if n := countRows(t, store, `SELECT COUNT(*) FROM `+table+` WHERE account_id = 'acc-del'`); n != 0 {
				t.Fatalf("%s left %d orphaned rows after DeleteAccount", table, n)
			}
		}
		if n := countRows(t, store, `SELECT COUNT(*) FROM cloud_job_items WHERE job_id = 'cj-del'`); n != 0 {
			t.Fatalf("cloud_job_items left %d orphaned rows after DeleteAccount", n)
		}
		// Ensure acc-keep's cloud state, ledger, jobs, and items stayed intact.
		libID, rev, err := store.CloudIdentity(ctx, "acc-keep")
		if err != nil || libID != "EEEEFFFF00001111" || rev != 9 {
			t.Fatalf("acc-keep CloudIdentity altered: (%q, %d, %v)", libID, rev, err)
		}
		if hit, ok, err := store.CloudUpload(ctx, "acc-keep", "file:keep"); err != nil || !ok || hit.CloudID != 302 {
			t.Fatalf("acc-keep CloudUpload altered: (%+v, %v, %v)", hit, ok, err)
		}
		if n := countRows(t, store, `SELECT COUNT(*) FROM cloud_job_items WHERE job_id = 'cj-keep'`); n != 1 {
			t.Fatalf("acc-keep cloud_job_items = %d, want 1", n)
		}
	})

	t.Run("DeleteAccount and account replacement block late WithoutCancel SaveCloudItem orphans", func(t *testing.T) {
		t.Parallel()
		store, err := Open(create6Database(t))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ctx := t.Context()

		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen: []SeenAccount{
				{ID: "acc-del", Name: "del@icloud.com", Region: "us"},
				{ID: "acc-old", Name: "replace@icloud.com", Region: "jp"},
			},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateCloudJob(ctx, domain.CloudJobDetail{
			JobSummary: domain.CloudJobSummary{
				ID:               "cj-inflight-del",
				Kind:             domain.CloudJobKindUploadFiles,
				AccountID:        "acc-del",
				TargetStorefront: "us",
				Title:            "In-flight Delete",
				Status:           domain.CloudJobRunning,
				CreatedAt:        now,
				UpdatedAt:        now,
			},
			Items: []domain.CloudJobItem{{
				ID:         "cj-inflight-del-1",
				JobID:      "cj-inflight-del",
				Position:   1,
				SourceKind: "local_file",
				SourceRef:  "/tmp/del.flac",
				Title:      "Del Track",
				Status:     domain.CloudItemUploading,
				DedupeKey:  "file:del-orphan",
				UpdatedAt:  now,
			}},
		}, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		if err := store.CreateCloudJob(ctx, domain.CloudJobDetail{
			JobSummary: domain.CloudJobSummary{
				ID:               "cj-inflight-rep",
				Kind:             domain.CloudJobKindUploadFiles,
				AccountID:        "acc-old",
				TargetStorefront: "jp",
				Title:            "In-flight Replace",
				Status:           domain.CloudJobRunning,
				CreatedAt:        now,
				UpdatedAt:        now,
			},
			Items: []domain.CloudJobItem{{
				ID:         "cj-inflight-rep-1",
				JobID:      "cj-inflight-rep",
				Position:   1,
				SourceKind: "local_file",
				SourceRef:  "/tmp/rep.flac",
				Title:      "Rep Track",
				Status:     domain.CloudItemUploading,
				DedupeKey:  "file:rep-orphan",
				UpdatedAt:  now,
			}},
		}, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}

		// 1. DeleteAccount removes acc-del and its job; late WithoutCancel SaveCloudItem
		// MUST return ErrJobNotFound and create zero rows in cloud_jobs, cloud_job_items,
		// and cloud_upload_ledger.
		if err := store.DeleteAccount(ctx, "acc-del"); err != nil {
			t.Fatal(err)
		}
		cancelled, cancel := context.WithCancel(ctx)
		cancel()
		err = store.SaveCloudItem(context.WithoutCancel(cancelled), "acc-del", domain.CloudJobItem{
			ID:          "cj-inflight-del-1",
			JobID:       "cj-inflight-del",
			Position:    1,
			SourceKind:  "local_file",
			SourceRef:   "/tmp/del.flac",
			Title:       "Del Track",
			Status:      domain.CloudItemCompleted,
			Outcome:     domain.CloudOutcomeUploaded,
			CloudID:     9001,
			UniversalID: "i.9001",
			DedupeKey:   "file:del-orphan",
			UpdatedAt:   now.Add(time.Second),
		})
		if !errors.Is(err, ErrJobNotFound) {
			t.Fatalf("late SaveCloudItem after DeleteAccount err = %v, want ErrJobNotFound", err)
		}
		if n := countRows(t, store, `SELECT COUNT(*) FROM cloud_jobs WHERE id = 'cj-inflight-del'`); n != 0 {
			t.Fatalf("cloud_jobs = %d, want 0", n)
		}
		if n := countRows(t, store, `SELECT COUNT(*) FROM cloud_job_items WHERE job_id = 'cj-inflight-del'`); n != 0 {
			t.Fatalf("cloud_job_items = %d, want 0", n)
		}
		if n := countRows(t, store, `SELECT COUNT(*) FROM cloud_upload_ledger WHERE account_id = 'acc-del'`); n != 0 {
			t.Fatalf("cloud_upload_ledger = %d, want 0", n)
		}

		// 2. Replace acc-old -> acc-new via SyncAccounts; late WithoutCancel SaveCloudItem
		// for THIS migrated job bearing prior owner "acc-old" MUST succeed, record the
		// receipt on the migrated job and write cloud_upload_ledger under acc-new with
		// zero orphan rows for acc-old — while unrelated accounts, non-migrated jobs,
		// and post-completion stale writes stay blocked by ErrCloudJobAccountMismatch.
		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen: []SeenAccount{
				{ID: "acc-old", Name: "replace@icloud.com", Region: "jp"},
				{ID: "acc-other", Name: "other@icloud.com", Region: "us"},
			},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen:     []SeenAccount{{ID: "acc-other", Name: "other@icloud.com", Region: "us"}},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen: []SeenAccount{
				{ID: "acc-other", Name: "other@icloud.com", Region: "us"},
				{ID: "acc-new", Name: "replace@icloud.com", Region: "jp"},
			},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}

		// 2a. Unrelated account must still be rejected with ErrCloudJobAccountMismatch.
		err = store.SaveCloudItem(context.WithoutCancel(cancelled), "acc-other", domain.CloudJobItem{
			ID:          "cj-inflight-rep-1",
			JobID:       "cj-inflight-rep",
			Position:    1,
			SourceKind:  "local_file",
			SourceRef:   "/tmp/rep.flac",
			Title:       "Rep Track",
			Status:      domain.CloudItemCompleted,
			Outcome:     domain.CloudOutcomeUploaded,
			CloudID:     9099,
			UniversalID: "i.9099",
			DedupeKey:   "file:rep-unrelated",
			UpdatedAt:   now.Add(time.Second),
		})
		if !errors.Is(err, ErrCloudJobAccountMismatch) {
			t.Fatalf("unrelated SaveCloudItem err = %v, want ErrCloudJobAccountMismatch", err)
		}

		// 2b. Brand-new job created directly on acc-new was never migrated from acc-old -> rejected.
		if err := store.CreateCloudJob(ctx, domain.CloudJobDetail{
			JobSummary: domain.CloudJobSummary{
				ID:               "cj-native-new",
				Kind:             domain.CloudJobKindUploadFiles,
				AccountID:        "acc-new",
				TargetStorefront: "jp",
				Title:            "Native New Job",
				Status:           domain.CloudJobRunning,
				CreatedAt:        now,
				UpdatedAt:        now,
			},
			Items: []domain.CloudJobItem{{
				ID:         "cj-native-new-1",
				JobID:      "cj-native-new",
				Position:   1,
				SourceKind: "local_file",
				SourceRef:  "/tmp/new.flac",
				Title:      "New Track",
				Status:     domain.CloudItemUploading,
				DedupeKey:  "file:native-new",
				UpdatedAt:  now,
			}},
		}, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		err = store.SaveCloudItem(context.WithoutCancel(cancelled), "acc-old", domain.CloudJobItem{
			ID:          "cj-native-new-1",
			JobID:       "cj-native-new",
			Position:    1,
			SourceKind:  "local_file",
			SourceRef:   "/tmp/new.flac",
			Title:       "New Track",
			Status:      domain.CloudItemCompleted,
			Outcome:     domain.CloudOutcomeUploaded,
			CloudID:     9098,
			UniversalID: "i.9098",
			DedupeKey:   "file:native-new",
			UpdatedAt:   now.Add(time.Second),
		})
		if !errors.Is(err, ErrCloudJobAccountMismatch) {
			t.Fatalf("stale acc-old write to non-migrated acc-new job err = %v, want ErrCloudJobAccountMismatch", err)
		}

		// An item ID belongs to its own job, even if the caller owns the supplied parent.
		if err := store.SaveCloudItem(ctx, "acc-old", domain.CloudJobItem{
			ID: "cj-native-new-1", JobID: "cj-inflight-rep", Position: 2, Status: domain.CloudItemFailed, UpdatedAt: now,
		}); !errors.Is(err, ErrCloudJobAccountMismatch) {
			t.Fatalf("cross-job item overwrite: %v", err)
		}

		// 2c. Genuine migrated job cj-inflight-rep accepts receipt from prior owner acc-old
		// and persists ledger under current owner acc-new with zero orphans under acc-old.
		err = store.SaveCloudItem(context.WithoutCancel(cancelled), "acc-old", domain.CloudJobItem{
			ID:          "cj-inflight-rep-1",
			JobID:       "cj-inflight-rep",
			Position:    1,
			SourceKind:  "local_file",
			SourceRef:   "/tmp/rep.flac",
			Title:       "Rep Track",
			Status:      domain.CloudItemCompleted,
			Outcome:     domain.CloudOutcomeUploaded,
			CloudID:     9002,
			UniversalID: "i.9002",
			DedupeKey:   "file:rep-migrated",
			UpdatedAt:   now.Add(time.Second),
		})
		if err != nil {
			t.Fatalf("migrated SaveCloudItem after SyncAccounts replacement err = %v, want nil", err)
		}
		if n := countRows(t, store, `SELECT COUNT(*) FROM cloud_upload_ledger WHERE account_id = 'acc-old'`); n != 0 {
			t.Fatalf("stale acc-old ledger rows = %d, want 0", n)
		}
		if hit, ok, err := store.CloudUpload(ctx, "acc-new", "file:rep-migrated"); err != nil || !ok || hit.CloudID != 9002 {
			t.Fatalf("CloudUpload(acc-new) = (%+v, %v, %v), want cloud_id=9002", hit, ok, err)
		}
		if hit, ok, err := store.CloudJobUpload(ctx, "cj-inflight-rep", "acc-old", "file:rep-migrated"); err != nil || !ok || hit.CloudID != 9002 {
			t.Fatalf("worker checking with its original claim missed migrated receipt: hit=%+v ok=%v err=%v", hit, ok, err)
		}
		jobAfter, err := store.CloudJob(ctx, "cj-inflight-rep")
		if err != nil || jobAfter.AccountID != "acc-new" || len(jobAfter.Items) != 1 || jobAfter.Items[0].Status != domain.CloudItemCompleted || jobAfter.Items[0].CloudID != 9002 {
			t.Fatalf("migrated job item not saved: %+v err=%v", jobAfter, err)
		}

		// 2d. Once the migrated job settles, migration provenance is cleared and stale acc-old is rejected again.
		finishedAt := now.Add(2 * time.Second)
		if err := store.SetCloudJob(ctx, domain.CloudJobSummary{
			ID:         "cj-inflight-rep",
			Status:     domain.CloudJobCompleted,
			FinishedAt: &finishedAt,
			UpdatedAt:  finishedAt,
		}); err != nil {
			t.Fatal(err)
		}
		err = store.SaveCloudItem(ctx, "acc-old", domain.CloudJobItem{
			ID:         "cj-inflight-rep-1",
			JobID:      "cj-inflight-rep",
			Position:   1,
			SourceKind: "local_file",
			SourceRef:  "/tmp/rep.flac",
			Title:      "Rep Track",
			Status:     domain.CloudItemFailed,
			UpdatedAt:  now.Add(3 * time.Second),
		})
		if !errors.Is(err, ErrCloudJobAccountMismatch) {
			t.Fatalf("post-completion stale acc-old SaveCloudItem err = %v, want ErrCloudJobAccountMismatch", err)
		}

		if _, _, err := store.CloudJobUpload(ctx, "cj-inflight-rep", "acc-old", "file:rep-migrated"); !errors.Is(err, ErrCloudJobAccountMismatch) {
			t.Fatalf("expired worker could check another account's receipt: %v", err)
		}

		// 2e. A queued (not yet running) job migrated across SyncAccounts must NOT accept
		// writes from the old account ID because no worker ever ran it under acc-old.
		if err := store.CreateCloudJob(ctx, domain.CloudJobDetail{
			JobSummary: domain.CloudJobSummary{
				ID:               "cj-queued-mig",
				Kind:             domain.CloudJobKindUploadFiles,
				AccountID:        "acc-new",
				TargetStorefront: "jp",
				Title:            "Queued Before Migration",
				Status:           domain.CloudJobQueued,
				CreatedAt:        now,
				UpdatedAt:        now,
			},
			Items: []domain.CloudJobItem{{
				ID:         "cj-queued-mig-1",
				JobID:      "cj-queued-mig",
				Position:   1,
				SourceKind: "local_file",
				SourceRef:  "/tmp/queued.flac",
				Title:      "Queued Track",
				Status:     domain.CloudItemQueued,
				DedupeKey:  "file:queued-mig",
				UpdatedAt:  now,
			}},
		}, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen:     []SeenAccount{{ID: "acc-other", Name: "other@icloud.com", Region: "us"}},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen: []SeenAccount{
				{ID: "acc-other", Name: "other@icloud.com", Region: "us"},
				{ID: "acc-v3", Name: "replace@icloud.com", Region: "jp"},
			},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		err = store.SaveCloudItem(ctx, "acc-new", domain.CloudJobItem{
			ID:          "cj-queued-mig-1",
			JobID:       "cj-queued-mig",
			Position:    1,
			SourceKind:  "local_file",
			SourceRef:   "/tmp/queued.flac",
			Title:       "Queued Track",
			Status:      domain.CloudItemCompleted,
			Outcome:     domain.CloudOutcomeUploaded,
			CloudID:     9097,
			UniversalID: "i.9097",
			DedupeKey:   "file:queued-mig",
			UpdatedAt:   now.Add(4 * time.Second),
		})
		if !errors.Is(err, ErrCloudJobAccountMismatch) {
			t.Fatalf("stale SaveCloudItem on queued-only migrated job err = %v, want ErrCloudJobAccountMismatch", err)
		}
	})

	t.Run("DeleteAccount cleans self-managed cloud files only after commit and never touches external, symlink, or shared files", func(t *testing.T) {
		t.Parallel()
		store, err := Open(create6Database(t))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		ctx := t.Context()

		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen: []SeenAccount{
				{ID: "acc-del", Name: "del@icloud.com", Region: "us"},
				{ID: "acc-keep", Name: "keep@icloud.com", Region: "jp"},
			},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}

		dir := t.TempDir()
		writeTmp := func(name string) string {
			p := filepath.Join(dir, name)
			if err := os.WriteFile(p, []byte(name), 0o600); err != nil {
				t.Fatal(err)
			}
			return p
		}
		managedAudio := writeTmp("cloud-upload-audio.flac")
		managedCover := writeTmp("cloud-upload-cover.png")
		extAudio := writeTmp("external-audio.flac")
		extCover := writeTmp("external-cover.jpg")
		libAudio := writeTmp("library-track.m4a")
		sharedAudio := writeTmp("shared-audio.flac")
		sharedAlias := filepath.Join(dir, "shared-alias.flac")
		if err := os.Symlink(sharedAudio, sharedAlias); err != nil {
			t.Fatal(err)
		}
		replaced := writeTmp("replaced.flac")
		symlinkTarget := writeTmp("symlink-target.flac")
		symlinkPath := filepath.Join(dir, "symlink-audio.flac")
		if err := os.Symlink(symlinkTarget, symlinkPath); err != nil {
			t.Fatal(err)
		}
		keepAudio := writeTmp("keep-audio.flac")

		marshalInput := func(cleanup bool, artwork string) []byte {
			b, err := json.Marshal(struct {
				ArtworkPath string
				Cleanup     bool
			}{ArtworkPath: artwork, Cleanup: cleanup})
			if err != nil {
				t.Fatal(err)
			}
			return b
		}

		// Cancelled self-managed upload on acc-del -> MUST be deleted after commit.
		if err := store.CreateCloudJob(ctx, domain.CloudJobDetail{
			JobSummary: domain.CloudJobSummary{
				ID: "cj-managed", Kind: domain.CloudJobKindUploadFiles, AccountID: "acc-del",
				TargetStorefront: "us", Title: "Managed", Status: domain.CloudJobCancelled,
				CreatedAt: now, UpdatedAt: now,
			},
			Items: []domain.CloudJobItem{
				{ID: "cj-managed-1", JobID: "cj-managed", Position: 1, SourceKind: "local_file", SourceRef: managedAudio, LocalPath: managedAudio, Status: domain.CloudItemCancelled, UpdatedAt: now},
				{ID: "cj-managed-2", JobID: "cj-managed", Position: 2, SourceKind: "local_file", SourceRef: sharedAudio, LocalPath: sharedAudio, Status: domain.CloudItemCancelled, UpdatedAt: now},
				{ID: "cj-managed-4", JobID: "cj-managed", Position: 4, SourceKind: "local_file", SourceRef: replaced, LocalPath: replaced, Status: domain.CloudItemCancelled, UpdatedAt: now},
				{ID: "cj-managed-3", JobID: "cj-managed", Position: 3, SourceKind: "local_file", SourceRef: symlinkPath, LocalPath: symlinkPath, Status: domain.CloudItemCancelled, UpdatedAt: now},
			},
		}, marshalInput(true, managedCover)); err != nil {
			t.Fatal(err)
		}
		// A foreign replacement may preserve both length and mtime.
		info, err := os.Stat(replaced)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replaced, replaced+".original"); err != nil {
			t.Fatal(err)
		}
		writeTmp("replaced.flac")
		if err := os.Chtimes(replaced, info.ModTime(), info.ModTime()); err != nil {
			t.Fatal(err)
		}
		// Cancelled external upload (Cleanup=false) -> MUST stay intact.
		if err := store.CreateCloudJob(ctx, domain.CloudJobDetail{
			JobSummary: domain.CloudJobSummary{
				ID: "cj-ext", Kind: domain.CloudJobKindUploadFiles, AccountID: "acc-del",
				TargetStorefront: "us", Title: "External", Status: domain.CloudJobCancelled,
				CreatedAt: now, UpdatedAt: now,
			},
			Items: []domain.CloudJobItem{
				{ID: "cj-ext-1", JobID: "cj-ext", Position: 1, SourceKind: "local_file", SourceRef: extAudio, LocalPath: extAudio, Status: domain.CloudItemCancelled, UpdatedAt: now},
			},
		}, marshalInput(false, extCover)); err != nil {
			t.Fatal(err)
		}
		// Library upload -> MUST stay intact even if Cleanup were true.
		if err := store.CreateCloudJob(ctx, domain.CloudJobDetail{
			JobSummary: domain.CloudJobSummary{
				ID: "cj-lib", Kind: domain.CloudJobKindUploadLibrary, AccountID: "acc-del",
				TargetStorefront: "us", Title: "Lib", Status: domain.CloudJobCancelled,
				CreatedAt: now, UpdatedAt: now,
			},
			Items: []domain.CloudJobItem{
				{ID: "cj-lib-1", JobID: "cj-lib", Position: 1, SourceKind: "library_song", SourceRef: "song-1", LocalPath: libAudio, Status: domain.CloudItemCancelled, UpdatedAt: now},
			},
		}, marshalInput(true, "")); err != nil {
			t.Fatal(err)
		}
		// Surviving account acc-keep references keepAudio and sharedAudio -> both MUST stay intact.
		if err := store.CreateCloudJob(ctx, domain.CloudJobDetail{
			JobSummary: domain.CloudJobSummary{
				ID: "cj-keep", Kind: domain.CloudJobKindUploadFiles, AccountID: "acc-keep",
				TargetStorefront: "jp", Title: "Keep", Status: domain.CloudJobCancelled,
				CreatedAt: now, UpdatedAt: now,
			},
			Items: []domain.CloudJobItem{
				{ID: "cj-keep-1", JobID: "cj-keep", Position: 1, SourceKind: "local_file", SourceRef: keepAudio, LocalPath: keepAudio, Status: domain.CloudItemCancelled, UpdatedAt: now},
				{ID: "cj-keep-2", JobID: "cj-keep", Position: 2, SourceKind: "local_file", SourceRef: sharedAlias, LocalPath: sharedAlias, Status: domain.CloudItemCancelled, UpdatedAt: now},
			},
		}, marshalInput(true, "")); err != nil {
			t.Fatal(err)
		}

		// Force DeleteAccount transaction to abort & roll back -> ZERO files may be removed.
		if _, err := store.db.ExecContext(ctx, `CREATE TRIGGER abort_cloud_job_delete BEFORE DELETE ON cloud_jobs BEGIN SELECT RAISE(ABORT, 'injected rollback'); END`); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteAccount(ctx, "acc-del"); err == nil {
			t.Fatal("DeleteAccount succeeded despite abort trigger")
		}
		for _, p := range []string{managedAudio, managedCover, extAudio, extCover, libAudio, sharedAudio, symlinkTarget, keepAudio, replaced} {
			if _, err := os.Stat(p); err != nil {
				t.Fatalf("file %s deleted despite rolled-back DeleteAccount: %v", p, err)
			}
		}

		// Drop abort trigger -> DeleteAccount commits -> ONLY managedAudio & managedCover are deleted.
		if _, err := store.db.ExecContext(ctx, `DROP TRIGGER abort_cloud_job_delete`); err != nil {
			t.Fatal(err)
		}
		if err := store.DeleteAccount(ctx, "acc-del"); err != nil {
			t.Fatalf("DeleteAccount after dropping trigger: %v", err)
		}
		for _, gone := range []string{managedAudio, managedCover} {
			if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("managed file %s leaked after DeleteAccount commit: err=%v", gone, err)
			}
		}
		for _, kept := range []string{extAudio, extCover, libAudio, sharedAudio, symlinkTarget, keepAudio, replaced} {
			if _, err := os.Stat(kept); err != nil {
				t.Fatalf("non-managed/protected file %s was erroneously deleted: %v", kept, err)
			}
		}
		if _, err := os.Lstat(symlinkPath); err != nil {
			t.Fatalf("symlink %s was erroneously deleted: %v", symlinkPath, err)
		}
	})
}
