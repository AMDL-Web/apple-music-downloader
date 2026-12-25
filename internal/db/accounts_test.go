package db

import (
	"context"
	"errors"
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
		// bearing stale account_id="acc-old" MUST return ErrCloudJobAccountMismatch and
		// leave zero orphan ledger rows for acc-old and preserve item status.
		if _, err := store.SyncAccounts(ctx, AccountDiscovery{Seen: nil, Complete: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SyncAccounts(ctx, AccountDiscovery{
			Seen:     []SeenAccount{{ID: "acc-new", Name: "replace@icloud.com", Region: "jp"}},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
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
			DedupeKey:   "file:rep-orphan",
			UpdatedAt:   now.Add(time.Second),
		})
		if !errors.Is(err, ErrCloudJobAccountMismatch) {
			t.Fatalf("late SaveCloudItem after account replacement err = %v, want ErrCloudJobAccountMismatch", err)
		}
		if n := countRows(t, store, `SELECT COUNT(*) FROM cloud_upload_ledger WHERE account_id = 'acc-old'`); n != 0 {
			t.Fatalf("stale acc-old ledger rows = %d, want 0", n)
		}
		if n := countRows(t, store, `SELECT COUNT(*) FROM cloud_upload_ledger`); n != 0 {
			t.Fatalf("unexpected ledger rows written on mismatch = %d, want 0", n)
		}
		jobAfter, err := store.CloudJob(ctx, "cj-inflight-rep")
		if err != nil || len(jobAfter.Items) != 1 || jobAfter.Items[0].Status != domain.CloudItemUploading {
			t.Fatalf("mismatched SaveCloudItem mutated transferred job item: %+v err=%v", jobAfter, err)
		}
	})
}
