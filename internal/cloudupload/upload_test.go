package cloudupload_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/cloudupload"
	"amdl/internal/db"
	"amdl/internal/domain"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
	_ "modernc.org/sqlite"
)

type countingRefresher struct {
	mu       sync.Mutex
	calls    atomic.Int32
	accounts []string
}

func (r *countingRefresher) TriggerIncremental(_ context.Context, accountID string) {
	r.calls.Add(1)
	r.mu.Lock()
	r.accounts = append(r.accounts, accountID)
	r.mu.Unlock()
}

func (r *countingRefresher) Accounts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.accounts...)
}

type storeAccounts struct {
	store *db.Store
}

func (a storeAccounts) List(ctx context.Context) ([]domain.Account, error) {
	return a.store.ListAccounts(ctx)
}

type deleteAccountCloudClient struct {
	*fakeCloudClient
	onUpload func(ctx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error)
}

func (c *deleteAccountCloudClient) CloudLibrary(string, string) (cloudupload.CloudClient, error) {
	return c, nil
}

func (c *deleteAccountCloudClient) Upload(ctx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
	if c.onUpload != nil {
		return c.onUpload(ctx, req)
	}
	return c.fakeCloudClient.Upload(ctx, req)
}

func TestDeleteAccountDuringInFlightUploadLeavesZeroOrphans(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	dbPath := filepath.Join(t.TempDir(), "amdl.db")
	store, err := db.Open(dbPath)
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{
		Seen:     []db.SeenAccount{{ID: "acc-del", Name: "del@icloud.com", Region: "us"}},
		Complete: true,
	}); err != nil {
		t.Fatalf("SyncAccounts: %v", err)
	}

	uploadStarted := make(chan struct{})
	releaseUpload := make(chan struct{})
	base := newFakeCloudClient()
	cl := &deleteAccountCloudClient{
		fakeCloudClient: base,
		onUpload: func(uCtx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
			close(uploadStarted)
			<-releaseUpload
			return base.Upload(uCtx, req)
		},
	}

	refresher := &countingRefresher{}
	svc := cloudupload.New(cloudupload.Deps{
		Store:        store,
		Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "acc-del", Enabled: true, Region: "us", State: domain.AccountActive}}},
		CloudClients: cl,
		AppleLibrary: refresher,
	})
	t.Cleanup(func() {
		select {
		case <-releaseUpload:
		default:
			close(releaseUpload)
		}
		_ = svc.Close()
	})

	audioPath := filepath.Join(t.TempDir(), "inflight.flac")
	if err := os.WriteFile(audioPath, makeMinimalFLAC(t, "InFlight", "Artist", "Album", nil), 0o600); err != nil {
		t.Fatal(err)
	}
	job, err := svc.StartUpload(ctx, cloudupload.UploadRequest{
		AccountID: "acc-del",
		Paths:     []string{audioPath},
	})
	if err != nil {
		t.Fatalf("StartUpload: %v", err)
	}
	svc.Start(ctx)

	select {
	case <-uploadStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight cloud upload")
	}

	// Delete the owning account while the upload is in flight, then allow the
	// upload to return an uploaded outcome so checkpoint() runs SaveCloudItem
	// with context.WithoutCancel.
	if err := store.DeleteAccount(ctx, "acc-del"); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}
	close(releaseUpload)

	if err := svc.Close(); err != nil {
		t.Fatalf("svc.Close: %v", err)
	}
	if _, err := svc.GetJob(ctx, job.ID); err != cloudupload.ErrJobNotFound {
		t.Fatalf("GetJob after DeleteAccount = %v, want ErrJobNotFound", err)
	}
	if refresher.calls.Load() != 0 {
		t.Fatalf("AppleLibrary.TriggerIncremental called %d times for deleted account, want 0", refresher.calls.Load())
	}

	// Inspect SQLite tables directly to prove zero orphan rows were re-inserted.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer rawDB.Close()

	for _, table := range []string{"cloud_jobs", "cloud_job_items", "cloud_upload_ledger"} {
		var count int
		if err := rawDB.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&count); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		if count != 0 {
			t.Fatalf("%s has %d orphan row(s) after DeleteAccount + late WithoutCancel SaveCloudItem, want 0", table, count)
		}
	}
}

func TestSyncAccountsIDReplacementDuringInFlightUploadSavesReceiptWithoutDuplicateRetry(t *testing.T) {
	t.Parallel()

	t.Run("single track upload saves receipt under migrated account and avoids duplicate upload", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()

		dbPath := filepath.Join(t.TempDir(), "amdl.db")
		store, err := db.Open(dbPath)
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		t.Cleanup(func() { _ = store.Close() })

		if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{
			Seen:     []db.SeenAccount{{ID: "acc-old", Name: "migrate@icloud.com", Region: "us"}},
			Complete: true,
		}); err != nil {
			t.Fatalf("SyncAccounts initial: %v", err)
		}

		uploadSucceeded := make(chan struct{})
		releaseReceipt := make(chan struct{})
		var uploadCalls atomic.Int32
		base := newFakeCloudClient()
		cl := &deleteAccountCloudClient{
			fakeCloudClient: base,
			onUpload: func(uCtx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
				uploadCalls.Add(1)
				res, err := base.Upload(uCtx, req)
				if err != nil {
					return nil, err
				}
				close(uploadSucceeded)
				<-releaseReceipt
				return res, nil
			},
		}

		refresher := &countingRefresher{}
		svc := cloudupload.New(cloudupload.Deps{
			Store:        store,
			Accounts:     storeAccounts{store: store},
			CloudClients: cl,
			AppleLibrary: refresher,
		})
		t.Cleanup(func() {
			select {
			case <-releaseReceipt:
			default:
				close(releaseReceipt)
			}
			_ = svc.Close()
		})

		audioPath := filepath.Join(t.TempDir(), "migrated.flac")
		if err := os.WriteFile(audioPath, makeMinimalFLAC(t, "Migrated Song", "Artist", "Album", nil), 0o600); err != nil {
			t.Fatal(err)
		}
		job, err := svc.StartUpload(ctx, cloudupload.UploadRequest{
			AccountID:      "acc-old",
			Paths:          []string{audioPath},
			AllowDuplicate: false,
		})
		if err != nil {
			t.Fatalf("StartUpload: %v", err)
		}
		svc.Start(ctx)

		select {
		case <-uploadSucceeded:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for simulated remote upload to succeed")
		}

		// Before the remote success receipt is persisted, SyncAccounts marks
		// acc-old missing and migrates the same Apple ID to acc-new.
		if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{Seen: nil, Complete: true}); err != nil {
			t.Fatalf("SyncAccounts mark missing: %v", err)
		}
		if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{
			Seen:     []db.SeenAccount{{ID: "acc-new", Name: "Migrate@iCloud.com", Region: "us"}},
			Complete: true,
		}); err != nil {
			t.Fatalf("SyncAccounts replace by name: %v", err)
		}
		close(releaseReceipt)

		done := waitJobTerminal(t, svc, job.ID)
		if done.Status != cloudupload.JobCompleted {
			t.Fatalf("job after SyncAccounts ID migration = %+v, want completed (not failed with account mismatch)", done)
		}
		if done.AccountID != "acc-new" {
			t.Fatalf("migrated job account_id = %q, want acc-new", done.AccountID)
		}
		if len(done.Items) != 1 || done.Items[0].Status != cloudupload.ItemCompleted || done.Items[0].Outcome != cloudupload.OutcomeUploaded || done.Items[0].CloudID == 0 || done.Items[0].UniversalID == "" {
			t.Fatalf("migrated job item receipt lost: %+v", done.Items)
		}
		if _, err := svc.RetryJob(ctx, job.ID); !errors.Is(err, cloudupload.ErrJobNotRetryable) {
			t.Fatalf("RetryJob on completed migrated job = %v, want ErrJobNotRetryable", err)
		}
		if got := uploadCalls.Load(); got != 1 {
			t.Fatalf("remote upload count = %d, want 1", got)
		}

		// Verify ledger receipt lives exclusively under acc-new (zero orphans for acc-old).
		hit, ok, err := store.CloudUpload(ctx, "acc-new", done.Items[0].DedupeKey)
		if err != nil || !ok || hit.CloudID != done.Items[0].CloudID {
			t.Fatalf("CloudUpload(acc-new) = (%+v, %v, %v), want cloud_id=%d", hit, ok, err, done.Items[0].CloudID)
		}
		if _, oldOK, err := store.CloudUpload(ctx, "acc-old", done.Items[0].DedupeKey); err != nil || oldOK {
			t.Fatalf("CloudUpload(acc-old) = (%v, %v), want false (no stale account ledger orphan)", oldOK, err)
		}

		// A follow-up allow_duplicate=false upload on acc-new must reuse the saved receipt with zero extra remote uploads.
		second, err := svc.StartUpload(ctx, cloudupload.UploadRequest{
			AccountID:      "acc-new",
			Paths:          []string{audioPath},
			AllowDuplicate: false,
		})
		if err != nil {
			t.Fatalf("second StartUpload: %v", err)
		}
		done2 := waitJobTerminal(t, svc, second.ID)
		if done2.Status != cloudupload.JobCompleted || done2.ReusedItems != 1 || uploadCalls.Load() != 1 {
			t.Fatalf("follow-up allow_duplicate=false upload = %+v, uploadCalls=%d, want reused with 1 total upload", done2, uploadCalls.Load())
		}
		if refreshed := refresher.Accounts(); len(refreshed) == 0 || refreshed[0] != "acc-new" {
			t.Fatalf("AppleLibrary.TriggerIncremental accounts = %v, want acc-new", refreshed)
		}
	})

	t.Run("multi-track batch saves migrated track 1 receipt so RetryJob with allow_duplicate=false only retries track 2", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()

		store, err := db.Open(filepath.Join(t.TempDir(), "amdl.db"))
		if err != nil {
			t.Fatalf("db.Open: %v", err)
		}
		t.Cleanup(func() { _ = store.Close() })

		if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{
			Seen:     []db.SeenAccount{{ID: "acc-old", Name: "batch@icloud.com", Region: "us"}},
			Complete: true,
		}); err != nil {
			t.Fatalf("SyncAccounts initial: %v", err)
		}

		track1Uploaded := make(chan struct{})
		releaseTrack1 := make(chan struct{})
		var (
			countsMu     sync.Mutex
			uploadCounts = map[string]int{}
			failTrack2   atomic.Bool
		)
		failTrack2.Store(true)
		base := newFakeCloudClient()
		cl := &deleteAccountCloudClient{
			fakeCloudClient: base,
			onUpload: func(uCtx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
				countsMu.Lock()
				uploadCounts[req.Metadata.Title]++
				countsMu.Unlock()
				if req.Metadata.Title == "Batch Track 2" && failTrack2.Swap(false) {
					return nil, errors.New("injected transient 502 on track 2")
				}
				res, err := base.Upload(uCtx, req)
				if err != nil {
					return nil, err
				}
				if req.Metadata.Title == "Batch Track 1" {
					close(track1Uploaded)
					<-releaseTrack1
				}
				return res, nil
			},
		}

		svc := cloudupload.New(cloudupload.Deps{
			Store:        store,
			Accounts:     storeAccounts{store: store},
			CloudClients: cl,
		})
		t.Cleanup(func() {
			select {
			case <-releaseTrack1:
			default:
				close(releaseTrack1)
			}
			_ = svc.Close()
		})

		dir := t.TempDir()
		p1 := filepath.Join(dir, "01.flac")
		p2 := filepath.Join(dir, "02.flac")
		if err := os.WriteFile(p1, makeMinimalFLAC(t, "Batch Track 1", "Artist", "Album", nil), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p2, makeMinimalFLAC(t, "Batch Track 2", "Artist", "Album", nil), 0o600); err != nil {
			t.Fatal(err)
		}
		job, err := svc.StartUpload(ctx, cloudupload.UploadRequest{
			AccountID:      "acc-old",
			Paths:          []string{p1, p2},
			AllowDuplicate: false,
		})
		if err != nil {
			t.Fatalf("StartUpload: %v", err)
		}
		svc.Start(ctx)

		select {
		case <-track1Uploaded:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for track 1 upload")
		}
		if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{Seen: nil, Complete: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{
			Seen:     []db.SeenAccount{{ID: "acc-new", Name: "batch@icloud.com", Region: "us"}},
			Complete: true,
		}); err != nil {
			t.Fatal(err)
		}
		close(releaseTrack1)

		failed := waitJobTerminal(t, svc, job.ID)
		if failed.Status != cloudupload.JobFailed {
			t.Fatalf("first run status = %q, want failed (due to track 2)", failed.Status)
		}
		if failed.Items[0].Status != cloudupload.ItemCompleted || failed.Items[0].Outcome != cloudupload.OutcomeUploaded {
			t.Fatalf("track 1 receipt was not saved after migration: %+v", failed.Items[0])
		}
		if failed.Items[1].Status != cloudupload.ItemFailed {
			t.Fatalf("track 2 status = %q, want failed", failed.Items[1].Status)
		}

		if _, err := svc.RetryJob(ctx, job.ID); err != nil {
			t.Fatalf("RetryJob: %v", err)
		}
		done := waitJobTerminal(t, svc, job.ID)
		if done.Status != cloudupload.JobCompleted || done.UploadedItems != 2 {
			t.Fatalf("retried batch = %+v, want completed with 2 uploaded items", done)
		}
		countsMu.Lock()
		c1, c2 := uploadCounts["Batch Track 1"], uploadCounts["Batch Track 2"]
		countsMu.Unlock()
		if c1 != 1 || c2 != 2 {
			t.Fatalf("upload counts = [track1=%d, track2=%d], want [1, 2]", c1, c2)
		}
	})
}

func TestDeleteAccountDuringInFlightManagedFormUploadCleansStagedFilesAfterWorkerExits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	store, err := db.Open(filepath.Join(t.TempDir(), "amdl.db"))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{
		Seen:     []db.SeenAccount{{ID: "acc-del", Name: "del@icloud.com", Region: "us"}},
		Complete: true,
	}); err != nil {
		t.Fatalf("SyncAccounts: %v", err)
	}

	uploadStarted := make(chan struct{})
	releaseUpload := make(chan struct{})
	base := newFakeCloudClient()
	cl := &deleteAccountCloudClient{
		fakeCloudClient: base,
		onUpload: func(uCtx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
			close(uploadStarted)
			<-releaseUpload
			return base.Upload(uCtx, req)
		},
	}

	svc := cloudupload.New(cloudupload.Deps{
		Store:        store,
		Accounts:     storeAccounts{store: store},
		CloudClients: cl,
	})
	t.Cleanup(func() {
		select {
		case <-releaseUpload:
		default:
			close(releaseUpload)
		}
		_ = svc.Close()
	})

	dir := t.TempDir()
	audioPath := filepath.Join(dir, "cloud-upload-staged.flac")
	coverPath := filepath.Join(dir, "cloud-upload-cover.jpg")
	if err := os.WriteFile(audioPath, makeMinimalFLAC(t, "Staged", "Artist", "Album", nil), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(coverPath, makeJPEG(t, 16, 16), 0o600); err != nil {
		t.Fatal(err)
	}
	req := cloudupload.UploadRequest{
		AccountID:             "acc-del",
		Paths:                 []string{audioPath},
		ArtworkPath:           coverPath,
		CleanupPathsAfterDone: true,
	}
	cancelled, err := svc.StartUpload(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CancelJob(ctx, cancelled.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.StartUpload(ctx, req); err != nil {
		t.Fatal(err)
	}
	svc.Start(ctx)

	select {
	case <-uploadStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for in-flight staged upload")
	}

	if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{Complete: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{Seen: []db.SeenAccount{{ID: "new", Name: "del@icloud.com"}}}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteAccount(ctx, "new"); err != nil {
		t.Fatalf("DeleteAccount: %v", err)
	}
	disconnected, cancel := context.WithCancel(ctx)
	cancel()
	svc.ForgetAccount(disconnected, "new")
	// While the worker is still in flight, staged files must not be unlinked out from under it.
	if _, err := os.Stat(audioPath); err != nil {
		t.Fatalf("staged audio removed while upload worker still active: %v", err)
	}
	if _, err := os.Stat(coverPath); err != nil {
		t.Fatalf("staged cover removed while upload worker still active: %v", err)
	}

	close(releaseUpload)
	if err := svc.Close(); err != nil {
		t.Fatalf("svc.Close: %v", err)
	}
	// Once the worker exits after discovering the job was deleted, staged files must be cleaned up.
	if _, err := os.Stat(audioPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged audio leaked after worker exit: %v", err)
	}
	if _, err := os.Stat(coverPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("staged cover leaked after worker exit: %v", err)
	}
}

type migratingClient struct {
	*fakeCloudClient
	store *db.Store
}

func (c *migratingClient) CloudLibrary(id, _ string) (cloudupload.CloudClient, error) {
	if id == "new" {
		return nil, errors.New("new client unavailable")
	}
	return c, nil
}

func (c *migratingClient) ListTracksDelta(ctx context.Context, rev uint32) (cloudlibrary.TrackDelta, error) {
	if _, err := c.store.SyncAccounts(ctx, db.AccountDiscovery{Complete: true}); err != nil {
		return cloudlibrary.TrackDelta{}, err
	}
	if _, err := c.store.SyncAccounts(ctx, db.AccountDiscovery{Seen: []db.SeenAccount{{ID: "new", Name: "user"}}}); err != nil {
		return cloudlibrary.TrackDelta{}, err
	}
	return c.fakeCloudClient.ListTracksDelta(ctx, rev)
}

func TestCloudRebindFailureStopsBatch(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()
	store, err := db.Open(filepath.Join(dir, "amdl.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.SyncAccounts(ctx, db.AccountDiscovery{Seen: []db.SeenAccount{{ID: "old", Name: "user"}}}); err != nil {
		t.Fatal(err)
	}
	c := &migratingClient{newFakeCloudClient(), store}
	s := cloudupload.New(cloudupload.Deps{Store: store, Accounts: storeAccounts{store}, CloudClients: c})
	defer s.Close()
	paths := []string{filepath.Join(dir, "a.flac"), filepath.Join(dir, "b.flac")}
	for _, p := range paths {
		if err := os.WriteFile(p, makeMinimalFLAC(t, filepath.Base(p), "Artist", "Album", nil), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	j, err := s.StartUpload(ctx, cloudupload.UploadRequest{AccountID: "old", Paths: paths})
	if err != nil {
		t.Fatal(err)
	}
	s.Start(ctx)
	done := waitJobTerminal(t, s, j.ID)
	c.mu.Lock()
	defer c.mu.Unlock()
	if done.Status != cloudupload.JobFailed || done.FailedItems != 2 || len(c.uploads) != 0 {
		t.Fatalf("rebind failure: status %s, failed %d, uploads via old client %d", done.Status, done.FailedItems, len(c.uploads))
	}
}
