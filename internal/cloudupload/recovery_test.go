package cloudupload_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/usertoken"
	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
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
