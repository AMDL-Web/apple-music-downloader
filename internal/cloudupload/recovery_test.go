package cloudupload_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/usertoken"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
	"github.com/SyngUp/amcore-hiro-go/mp4"
)

func testCloudService(t *testing.T, cl *fakeCloudClient, cat cloudupload.CatalogClient) *cloudupload.Service {
	t.Helper()
	svc := cloudupload.New(cloudupload.Deps{
		Store:        dbtest.Open(t),
		Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "B", Enabled: true, Region: "us", State: domain.AccountActive}, {ID: "A", Enabled: true, Region: "jp", State: domain.AccountActive}}},
		Tokens:       &fakeTokens{tokens: map[string]usertoken.Token{"B": {Account: "B", Value: "native", Source: usertoken.SourceWrapper}}},
		CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"B": cl}}, Catalog: cat,
	})
	t.Cleanup(func() {
		if err := svc.Close(); err != nil {
			t.Error(err)
		}
	})
	return svc
}

func TestPartialUploadOnlyRetriesConfirmation(t *testing.T) {
	t.Parallel()
	cl := newFakeCloudClient()
	cl.uploadErrFn = func(cloudlibrary.UploadRequest) error {
		return &cloudlibrary.PartialUploadError{CloudID: 42, AudioUploaded: true, Err: context.DeadlineExceeded}
	}
	svc := testCloudService(t, cl, nil)
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "partial.flac")
	if err := os.WriteFile(path, makeMinimalFLAC(t, "track", "artist", "album", nil), 0600); err != nil {
		t.Fatal(err)
	}
	j, err := svc.StartUpload(ctx, cloudupload.UploadRequest{AccountID: "B", Paths: []string{path}})
	if err != nil {
		t.Fatal(err)
	}
	if err = svc.DeleteJob(ctx, j.ID); !errors.Is(err, cloudupload.ErrJobActive) {
		t.Fatal(err)
	}
	svc.Start(ctx)
	for range 2 {
		failed := waitJobTerminal(t, svc, j.ID)
		if failed.FailedItems != 1 || failed.Items[0].CloudID != 42 || failed.Items[0].Status != cloudupload.ItemUploadedUnconfirmed {
			t.Fatalf("%+v", failed)
		}
		if _, err = svc.RetryJob(ctx, j.ID); err != nil {
			t.Fatal(err)
		}
	}
	_ = waitJobTerminal(t, svc, j.ID)
	cl.mu.Lock()
	cl.tracks[42] = cloudlibrary.TrackItem{CloudID: 42, UniversalID: "i.42"}
	cl.mu.Unlock()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err = svc.RetryJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	done := waitJobTerminal(t, svc, j.ID)
	if done.UploadedItems != 1 || done.FailedItems != 0 || done.Items[0].UniversalID != "i.42" || len(cl.uploads) != 1 {
		t.Fatalf("%+v uploads=%d", done, len(cl.uploads))
	}
	if err := svc.DeleteJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetJob(ctx, j.ID); !errors.Is(err, cloudupload.ErrJobNotFound) {
		t.Fatal(err)
	}
}

type lostResponseCatalog struct{ *fakeCatalog }

func (c lostResponseCatalog) AddPlaylistTracks(ctx context.Context, token, id string, tracks []string) error {
	if err := c.fakeCatalog.AddPlaylistTracks(ctx, token, id, tracks); err != nil {
		return err
	}
	return context.DeadlineExceeded
}

func TestRetryPlaylistAfterLostResponse(t *testing.T) {
	t.Parallel()
	song := applemusic.Song{ID: "123", Name: "Track", DurationInMillis: 1000, EnhancedHLS: "hls"}
	cat := lostResponseCatalog{&fakeCatalog{songs: map[string]applemusic.Song{"us:123": song, "jp:123": song}}}
	svc := testCloudService(t, newFakeCloudClient(), cat)
	ctx := t.Context()
	svc.Start(ctx)
	j, err := svc.StartTransfer(ctx, cloudupload.TransferRequest{AccountID: "B", URL: "https://music.apple.com/jp/song/track/123", CreatePlaylistName: "mirror"})
	if err != nil {
		t.Fatal(err)
	}
	failed := waitJobTerminal(t, svc, j.ID)
	if failed.Status != cloudupload.JobFailed || failed.ResolvedPlaylistID == "" {
		t.Fatalf("%+v", failed)
	}
	if _, err = svc.RetryJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	done := waitJobTerminal(t, svc, j.ID)
	if done.Status != cloudupload.JobCompleted || !done.Items[0].PlaylistAppended || len(cat.createdPlaylists) != 1 || len(cat.playlistTracks[failed.ResolvedPlaylistID]) != 1 || len(cat.addedToLibrary) != 1 {
		t.Fatalf("%+v", done)
	}
}

type blockingCloud struct {
	*fakeCloudClient
	started chan struct{}
}

func (c *blockingCloud) CloudLibrary(string, string) (cloudupload.CloudClient, error) { return c, nil }

func (c *blockingCloud) Upload(ctx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
	close(c.started)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestCloudQueueCancelRunningAndQueued(t *testing.T) {
	t.Parallel()
	cl := &blockingCloud{newFakeCloudClient(), make(chan struct{})}
	svc := cloudupload.New(cloudupload.Deps{Store: dbtest.Open(t), Accounts: &fakeAccounts{accounts: []domain.Account{{ID: "B", Enabled: true, State: domain.AccountActive, Region: "us"}}}, CloudClients: cl})
	defer svc.Close()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "waiting.flac")
	if err := os.WriteFile(path, makeMinimalFLAC(t, "track", "artist", "album", nil), 0600); err != nil {
		t.Fatal(err)
	}
	req := cloudupload.UploadRequest{AccountID: "B", Paths: []string{path}}
	first, err := svc.StartUpload(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.StartUpload(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	svc.Start(ctx)
	select {
	case <-cl.started:
	case <-time.After(5 * time.Second):
		t.Fatal("no upload started")
	}
	queued, err := svc.CancelJob(ctx, second.ID)
	if err != nil || queued.Status != cloudupload.JobCancelled {
		t.Fatalf("%+v %v", queued, err)
	}
	running, err := svc.CancelJob(ctx, first.ID)
	if err != nil || running.Status != cloudupload.JobCancelled || running.Items[0].Status != cloudupload.ItemCancelled {
		t.Fatalf("running job: %+v, %v", running, err)
	}
}

func TestPreviewMissingSourceAndAmbiguousTarget(t *testing.T) {
	t.Parallel()
	src := applemusic.Song{ID: "123", Name: "Track", DurationInMillis: 1000, ISRC: "JPXXX2500001", EnhancedHLS: "url"}
	one, two := src, src
	one.ID, two.ID = "456", "789"
	cat := &fakeCatalog{songs: map[string]applemusic.Song{"jp:123": src}, isrcSongs: map[string][]applemusic.Song{"us:" + src.ISRC: {one, two}}}
	svc := cloudupload.New(cloudupload.Deps{Store: dbtest.Open(t), Accounts: &fakeAccounts{accounts: []domain.Account{{ID: "B", Enabled: true, State: domain.AccountActive, Region: "us"}}}, Catalog: cat})
	req := cloudupload.TransferRequest{AccountID: "B", URL: "https://music.apple.com/jp/song/x/123", Quality: cloudupload.QualityLosslessALAC}
	p, err := svc.PreviewTransfer(t.Context(), req)
	if err != nil || len(p.Warnings) < 2 || p.Summary.Upload != 1 || p.Items[0].Reason != "target_catalog_ambiguous" {
		t.Fatalf("%+v, %v", p, err)
	}
	if _, err := svc.StartTransfer(t.Context(), req); !errors.Is(err, cloudupload.ErrNoSourceAccount) {
		t.Fatal(err)
	}
}

func TestUploadRejectsUnsupportedMP4Codec(t *testing.T) {
	t.Parallel()
	svc := testCloudService(t, newFakeCloudClient(), nil)
	path := filepath.Join(t.TempDir(), "unsupported.m4a")
	if err := os.WriteFile(path, makeTaggedM4A(t, "ec-3", []byte("audio"), mp4.TrackTags{Title: "Track"}), 0600); err != nil {
		t.Fatal(err)
	}
	_, err := svc.StartUpload(t.Context(), cloudupload.UploadRequest{AccountID: "B", Paths: []string{path}})
	if !errors.Is(err, cloudupload.ErrUnsupportedFormat) {
		t.Fatal(err)
	}
}

func TestInterruptedCloudJobRequiresExplicitRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := dbtest.Open(t)
	deps := cloudupload.Deps{
		Store:        store,
		Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "B", Enabled: true, Region: "us", State: domain.AccountActive}}},
		CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"B": newFakeCloudClient()}},
	}
	path := filepath.Join(t.TempDir(), "pending.flac")
	if err := os.WriteFile(path, makeMinimalFLAC(t, "track", "artist", "album", nil), 0600); err != nil {
		t.Fatal(err)
	}
	j, err := cloudupload.New(deps).StartUpload(ctx, cloudupload.UploadRequest{AccountID: "B", Paths: []string{path}})
	if err != nil {
		t.Fatal(err)
	}
	j.Status = cloudupload.JobRunning
	if err = store.SetCloudJob(ctx, j.JobSummary); err != nil {
		t.Fatal(err)
	}
	svc := cloudupload.New(deps)
	svc.Start(ctx)
	defer svc.Close()
	recovered, err := svc.GetJob(ctx, j.ID)
	if err != nil || recovered.Status != cloudupload.JobFailed || recovered.FailedItems != 1 || recovered.FinishedAt == nil {
		t.Fatalf("recovered %+v, %v", recovered, err)
	}
	if _, err = svc.RetryJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	done := waitJobTerminal(t, svc, j.ID)
	if done.Status != cloudupload.JobCompleted || done.UploadedItems != 1 || done.FailedItems != 0 {
		t.Fatalf("retried %+v", done)
	}
}

func TestCloudRetryCleansUpOrphanBeforeReupload(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	cl := newFakeCloudClient()
	cl.uploadErrFn = func(cloudlibrary.UploadRequest) error {
		if len(cl.uploads) == 1 {
			return &cloudlibrary.PartialUploadError{CloudID: 71, Err: context.DeadlineExceeded, CleanupErr: context.DeadlineExceeded}
		}
		if len(cl.deletes) != 1 || len(cl.deletes[0]) != 1 || cl.deletes[0][0] != 71 {
			return errors.New("attempted upload before cleanup")
		}
		return nil
	}
	svc := testCloudService(t, cl, nil)
	svc.Start(ctx)
	path := filepath.Join(t.TempDir(), "cleanup.flac")
	if err := os.WriteFile(path, makeMinimalFLAC(t, "track", "artist", "album", nil), 0600); err != nil {
		t.Fatal(err)
	}
	j, err := svc.StartUpload(ctx, cloudupload.UploadRequest{AccountID: "B", Paths: []string{path}})
	if err != nil {
		t.Fatal(err)
	}
	failed := waitJobTerminal(t, svc, j.ID)
	if failed.FailedItems != 1 || failed.Items[0].CloudID != 71 || failed.Items[0].Status != cloudupload.ItemCleanupFailed {
		t.Fatalf("failure %+v", failed)
	}
	if _, err = svc.RetryJob(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	done := waitJobTerminal(t, svc, j.ID)
	if done.Status != cloudupload.JobCompleted || done.UploadedItems != 1 || done.Items[0].CloudID == 71 {
		t.Fatalf("retried %+v", done)
	}
}
