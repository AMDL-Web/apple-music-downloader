package cloudupload_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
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
	calls atomic.Int32
}

func (r *countingRefresher) TriggerIncremental(context.Context, string) {
	r.calls.Add(1)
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
