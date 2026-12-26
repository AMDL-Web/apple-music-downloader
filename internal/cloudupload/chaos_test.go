package cloudupload_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/usertoken"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func assertFileExists(t *testing.T, path string, wantExists bool) {
	t.Helper()
	_, err := os.Stat(path)
	if wantExists && err != nil {
		t.Fatalf("expected %s to exist, got err=%v", path, err)
	}
	if !wantExists && !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected %s to be cleaned up, got err=%v", path, err)
	}
}

// chaosCloudClient wraps fakeCloudClient with context-aware upload blocking
// and per-title fault injection so chaos tests synchronize via channels with
// zero sleeps.
type chaosCloudClient struct {
	*fakeCloudClient
	onUpload func(ctx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error)
}

func (c *chaosCloudClient) CloudLibrary(string, string) (cloudupload.CloudClient, error) {
	return c, nil
}

func (c *chaosCloudClient) Upload(ctx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
	if c.onUpload != nil {
		return c.onUpload(ctx, req)
	}
	return c.fakeCloudClient.Upload(ctx, req)
}

// TestChaosPartialBatchFailureAndIdempotentRetry exercises a 4-track upload
// batch where every failure class occurs in one run (success, transient error,
// AudioUploaded unconfirmed, and CleanupFailed orphan), verifying:
//   - staged temp files + artwork stay intact until the job actually succeeds,
//   - RetryJob skips already-completed items (zero duplicate uploads),
//   - unconfirmed items reconcile without re-uploading audio,
//   - cleanup-failed items delete their orphan CloudID before re-uploading,
//   - all staged files + artwork are deleted once the retried batch succeeds.
func TestChaosPartialBatchFailureAndIdempotentRetry(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	dir := t.TempDir()
	paths := make([]string, 4)
	for i := range paths {
		p := filepath.Join(dir, fmt.Sprintf("track-%d.flac", i+1))
		title := fmt.Sprintf("Chaos Track %d", i+1)
		if err := os.WriteFile(p, makeMinimalFLAC(t, title, "Chaos Artist", "Chaos Album", nil), 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}
	artworkPath := filepath.Join(dir, "cover.jpg")
	if err := os.WriteFile(artworkPath, makeJPEG(t, 32, 32), 0o600); err != nil {
		t.Fatal(err)
	}

	var (
		countsMu     sync.Mutex
		uploadCounts = map[string]int{}
		retryMode    atomic.Bool
	)
	base := newFakeCloudClient()
	cl := &chaosCloudClient{
		fakeCloudClient: base,
		onUpload: func(ctx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
			countsMu.Lock()
			uploadCounts[req.Metadata.Title]++
			attempt := uploadCounts[req.Metadata.Title]
			countsMu.Unlock()

			if !retryMode.Load() {
				switch req.Metadata.Title {
				case "Chaos Track 1":
					return base.Upload(ctx, req)
				case "Chaos Track 2":
					return nil, errors.New("injected HTTP 502 bad gateway")
				case "Chaos Track 3":
					return nil, &cloudlibrary.PartialUploadError{
						CloudID:       503,
						AudioUploaded: true,
						Err:           context.DeadlineExceeded,
					}
				case "Chaos Track 4":
					return nil, &cloudlibrary.PartialUploadError{
						CloudID:       504,
						AudioUploaded: false,
						CleanedUp:     false,
						Err:           errors.New("upload failed"),
						CleanupErr:    errors.New("cleanup 503"),
					}
				}
			}
			// On retry, Track 4 must have deleted orphan CloudID 504 before re-uploading.
			if req.Metadata.Title == "Chaos Track 4" {
				base.mu.Lock()
				deleted504 := false
				for _, del := range base.deletes {
					for _, id := range del {
						if id == 504 {
							deleted504 = true
						}
					}
				}
				base.mu.Unlock()
				if !deleted504 {
					return nil, fmt.Errorf("track 4 re-uploaded (attempt %d) before deleting orphan 504", attempt)
				}
			}
			return base.Upload(ctx, req)
		},
	}

	svc := cloudupload.New(cloudupload.Deps{
		Store:        dbtest.Open(t),
		Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "B", Enabled: true, Region: "us", State: domain.AccountActive}}},
		Tokens:       &fakeTokens{tokens: map[string]usertoken.Token{"B": {Account: "B", Value: "native", Source: usertoken.SourceWrapper}}},
		CloudClients: cl,
	})
	t.Cleanup(func() { _ = svc.Close() })
	svc.Start(ctx)

	j, err := svc.StartUpload(ctx, cloudupload.UploadRequest{
		AccountID:             "B",
		Paths:                 paths,
		ArtworkPath:           artworkPath,
		CleanupPathsAfterDone: true,
	})
	if err != nil {
		t.Fatalf("StartUpload: %v", err)
	}

	failed := waitJobTerminal(t, svc, j.ID)
	if failed.Status != cloudupload.JobFailed {
		t.Fatalf("run 1 status = %q, want failed (%+v)", failed.Status, failed)
	}
	wantStatuses := []cloudupload.ItemStatus{
		cloudupload.ItemCompleted,
		cloudupload.ItemFailed,
		cloudupload.ItemUploadedUnconfirmed,
		cloudupload.ItemCleanupFailed,
	}
	for i, want := range wantStatuses {
		if failed.Items[i].Status != want {
			t.Fatalf("item %d status = %q, want %q", i+1, failed.Items[i].Status, want)
		}
	}

	// All staged files and artwork MUST still exist so RetryJob can resume cleanly.
	for _, p := range paths {
		assertFileExists(t, p, true)
	}
	assertFileExists(t, artworkPath, true)

	// Simulate Track 3 (CloudID 503) becoming visible in the cloud delta before retry.
	base.mu.Lock()
	base.rev++
	base.tracks[503] = cloudlibrary.TrackItem{CloudID: 503, UniversalID: "i.CONFIRMED503", Title: "Chaos Track 3"}
	base.mu.Unlock()
	retryMode.Store(true)

	if _, err := svc.RetryJob(ctx, j.ID); err != nil {
		t.Fatalf("RetryJob: %v", err)
	}
	done := waitJobTerminal(t, svc, j.ID)
	if done.Status != cloudupload.JobCompleted || done.UploadedItems != 4 || done.FailedItems != 0 {
		t.Fatalf("retry result = %+v", done)
	}
	if done.Items[2].UniversalID != "i.CONFIRMED503" {
		t.Fatalf("item 3 universal ID = %q, want i.CONFIRMED503", done.Items[2].UniversalID)
	}

	// Strict idempotency: Track 1 and Track 3 must NEVER have been uploaded a second time.
	countsMu.Lock()
	c1, c2, c3, c4 := uploadCounts["Chaos Track 1"], uploadCounts["Chaos Track 2"], uploadCounts["Chaos Track 3"], uploadCounts["Chaos Track 4"]
	countsMu.Unlock()
	if c1 != 1 || c2 != 2 || c3 != 1 || c4 != 2 {
		t.Fatalf("upload attempts = [%d %d %d %d], want [1 2 1 2]", c1, c2, c3, c4)
	}

	// Upon JobCompleted with CleanupPathsAfterDone=true, every staged file + artwork is deleted.
	for _, p := range paths {
		assertFileExists(t, p, false)
	}
	assertFileExists(t, artworkPath, false)
}

// TestChaosCancelMidBatchUploadAndConcurrentRetryRaces cancels a 3-track batch
// mid-upload on track 2 from concurrent callers, verifies track 1 stays
// completed while tracks 2 & 3 are cancelled, then races concurrent RetryJob
// calls and asserts track 1 is never re-uploaded and staged files clean up.
func TestChaosCancelMidBatchUploadAndConcurrentRetryRaces(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	dir := t.TempDir()
	paths := make([]string, 3)
	for i := range paths {
		p := filepath.Join(dir, fmt.Sprintf("cancel-%d.flac", i+1))
		if err := os.WriteFile(p, makeMinimalFLAC(t, fmt.Sprintf("Cancel Track %d", i+1), "Artist", "Album", nil), 0o600); err != nil {
			t.Fatal(err)
		}
		paths[i] = p
	}

	track2Entered := make(chan struct{}, 1)
	var (
		blockTrack2  atomic.Bool
		countsMu     sync.Mutex
		uploadCounts = map[string]int{}
	)
	blockTrack2.Store(true)

	base := newFakeCloudClient()
	cl := &chaosCloudClient{
		fakeCloudClient: base,
		onUpload: func(ctx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
			countsMu.Lock()
			uploadCounts[req.Metadata.Title]++
			countsMu.Unlock()

			if req.Metadata.Title == "Cancel Track 2" && blockTrack2.Load() {
				select {
				case track2Entered <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return base.Upload(ctx, req)
		},
	}

	svc := cloudupload.New(cloudupload.Deps{
		Store:        dbtest.Open(t),
		Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "B", Enabled: true, Region: "us", State: domain.AccountActive}}},
		CloudClients: cl,
	})
	t.Cleanup(func() { _ = svc.Close() })
	svc.Start(ctx)

	j, err := svc.StartUpload(ctx, cloudupload.UploadRequest{
		AccountID:             "B",
		Paths:                 paths,
		CleanupPathsAfterDone: true,
	})
	if err != nil {
		t.Fatalf("StartUpload: %v", err)
	}

	select {
	case <-track2Entered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for track 2 upload to start")
	}

	// Race two concurrent CancelJob calls against the running batch.
	var cancelWG sync.WaitGroup
	cancelErrs := make([]error, 2)
	for i := range 2 {
		cancelWG.Add(1)
		go func(idx int) {
			defer cancelWG.Done()
			_, cancelErrs[idx] = svc.CancelJob(ctx, j.ID)
		}(i)
	}
	cancelWG.Wait()
	if cancelErrs[0] != nil && cancelErrs[1] != nil {
		t.Fatalf("both concurrent CancelJob calls failed: %v, %v", cancelErrs[0], cancelErrs[1])
	}

	cancelled := waitJobTerminal(t, svc, j.ID)
	if cancelled.Status != cloudupload.JobCancelled {
		t.Fatalf("job status = %q, want cancelled", cancelled.Status)
	}
	if cancelled.Items[0].Status != cloudupload.ItemCompleted ||
		cancelled.Items[1].Status != cloudupload.ItemCancelled ||
		cancelled.Items[2].Status != cloudupload.ItemCancelled {
		t.Fatalf("item statuses after mid-batch cancel = [%s %s %s]",
			cancelled.Items[0].Status, cancelled.Items[1].Status, cancelled.Items[2].Status)
	}
	// Staged files must remain on disk while cancelled (until retry completes or DeleteJob).
	for _, p := range paths {
		assertFileExists(t, p, true)
	}

	// Race two concurrent RetryJob calls: exactly one must succeed, the other gets ErrJobNotRetryable.
	blockTrack2.Store(false)
	var retryWG sync.WaitGroup
	retryErrs := make([]error, 2)
	for i := range 2 {
		retryWG.Add(1)
		go func(idx int) {
			defer retryWG.Done()
			_, retryErrs[idx] = svc.RetryJob(ctx, j.ID)
		}(i)
	}
	retryWG.Wait()

	succeeded := 0
	for _, e := range retryErrs {
		if e == nil {
			succeeded++
		} else if !errors.Is(e, cloudupload.ErrJobNotRetryable) {
			t.Fatalf("unexpected concurrent RetryJob error: %v", e)
		}
	}
	if succeeded != 1 {
		t.Fatalf("expected exactly 1 RetryJob winner, got %d (errs=%v)", succeeded, retryErrs)
	}

	done := waitJobTerminal(t, svc, j.ID)
	if done.Status != cloudupload.JobCompleted || done.UploadedItems != 3 {
		t.Fatalf("post-cancel retry = %+v", done)
	}
	countsMu.Lock()
	c1, c2, c3 := uploadCounts["Cancel Track 1"], uploadCounts["Cancel Track 2"], uploadCounts["Cancel Track 3"]
	countsMu.Unlock()
	if c1 != 1 || c2 != 2 || c3 != 1 {
		t.Fatalf("upload counts = [%d %d %d], want [1 2 1]", c1, c2, c3)
	}
	for _, p := range paths {
		assertFileExists(t, p, false)
	}
}

type chaosMediaFetcher struct {
	fn func(ctx context.Context, req cloudupload.FetchSongRequest) (cloudupload.FetchSongResult, error)
}

func (f chaosMediaFetcher) FetchSongToDir(ctx context.Context, req cloudupload.FetchSongRequest) (cloudupload.FetchSongResult, error) {
	return f.fn(ctx, req)
}

// TestChaosTransferTempDirCleanupOnFaultsAndCancel verifies that isolated
// cloud-song-* temp directories and staged upload files are never leaked on
// mid-download cancel, upload failure, or queued-job cancel+delete.
func TestChaosTransferTempDirCleanupOnFaultsAndCancel(t *testing.T) {
	t.Parallel()

	t.Run("CancelDuringMediaFetchRemovesTempDir", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		tempRoot := t.TempDir()
		fetchStarted := make(chan struct{}, 1)

		srcSong := applemusic.Song{ID: "901", Name: "Temp Track", ArtistName: "A", AlbumName: "Alb", DurationInMillis: 1000, EnhancedHLS: "hls"}
		cat := &fakeCatalog{songs: map[string]applemusic.Song{"jp:901": srcSong}}
		fetcher := chaosMediaFetcher{
			fn: func(ctx context.Context, req cloudupload.FetchSongRequest) (cloudupload.FetchSongResult, error) {
				partial := filepath.Join(req.Dir, "partial.m4a")
				if err := os.WriteFile(partial, []byte("partial-stream"), 0o600); err != nil {
					return cloudupload.FetchSongResult{}, err
				}
				select {
				case fetchStarted <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return cloudupload.FetchSongResult{}, ctx.Err()
			},
		}

		svc := cloudupload.New(cloudupload.Deps{
			Store: dbtest.Open(t),
			Accounts: &fakeAccounts{accounts: []domain.Account{
				{ID: "A", Enabled: true, Region: "jp", State: domain.AccountActive},
				{ID: "B", Enabled: true, Region: "us", State: domain.AccountActive},
			}},
			Tokens:       &fakeTokens{tokens: map[string]usertoken.Token{"B": {Account: "B", Value: "native", Source: usertoken.SourceWrapper}}},
			CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"B": newFakeCloudClient()}},
			Catalog:      cat,
			Media:        fetcher,
			TempDir:      func() string { return tempRoot },
		})
		t.Cleanup(func() { _ = svc.Close() })
		svc.Start(ctx)

		j, err := svc.StartTransfer(ctx, cloudupload.TransferRequest{
			AccountID:     "B",
			URL:           "https://music.apple.com/jp/song/temp/901",
			CatalogPolicy: cloudupload.CatalogForceUpload,
			LocalCopy:     cloudupload.LocalCopyTempOnly,
		})
		if err != nil {
			t.Fatalf("StartTransfer: %v", err)
		}
		select {
		case <-fetchStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for FetchSongToDir")
		}
		cancelled, err := svc.CancelJob(ctx, j.ID)
		if err != nil || cancelled.Status != cloudupload.JobCancelled {
			t.Fatalf("CancelJob = (%+v, %v)", cancelled, err)
		}
		entries, err := os.ReadDir(tempRoot)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("leaked cloud temp dirs after cancel: %v", entries)
		}
	})

	t.Run("UploadErrorAfterMediaFetchRemovesTempDir", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		tempRoot := t.TempDir()

		srcSong := applemusic.Song{ID: "902", Name: "Fail Upload Track", ArtistName: "A", AlbumName: "Alb", DurationInMillis: 1000, EnhancedHLS: "hls"}
		cat := &fakeCatalog{songs: map[string]applemusic.Song{"jp:902": srcSong}}
		aacBytes := makeTaggedM4A(t, "mp4a", []byte("aac-audio-bytes"), ammp4.TrackTags{Title: "Fail Upload Track"})
		fetcher := chaosMediaFetcher{
			fn: func(_ context.Context, req cloudupload.FetchSongRequest) (cloudupload.FetchSongResult, error) {
				out := filepath.Join(req.Dir, "song.m4a")
				if err := os.WriteFile(out, aacBytes, 0o600); err != nil {
					return cloudupload.FetchSongResult{}, err
				}
				return cloudupload.FetchSongResult{Path: out, Codec: "aac"}, nil
			},
		}
		cl := newFakeCloudClient()
		cl.uploadErrFn = func(cloudlibrary.UploadRequest) error {
			return errors.New("injected cloud 500")
		}

		svc := cloudupload.New(cloudupload.Deps{
			Store: dbtest.Open(t),
			Accounts: &fakeAccounts{accounts: []domain.Account{
				{ID: "A", Enabled: true, Region: "jp", State: domain.AccountActive},
				{ID: "B", Enabled: true, Region: "us", State: domain.AccountActive},
			}},
			Tokens:       &fakeTokens{tokens: map[string]usertoken.Token{"B": {Account: "B", Value: "native", Source: usertoken.SourceWrapper}}},
			CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"B": cl}},
			Catalog:      cat,
			Media:        fetcher,
			TempDir:      func() string { return tempRoot },
		})
		t.Cleanup(func() { _ = svc.Close() })
		svc.Start(ctx)

		j, err := svc.StartTransfer(ctx, cloudupload.TransferRequest{
			AccountID:     "B",
			URL:           "https://music.apple.com/jp/song/fail/902",
			CatalogPolicy: cloudupload.CatalogForceUpload,
			LocalCopy:     cloudupload.LocalCopyTempOnly,
		})
		if err != nil {
			t.Fatalf("StartTransfer: %v", err)
		}
		failed := waitJobTerminal(t, svc, j.ID)
		if failed.Status != cloudupload.JobFailed {
			t.Fatalf("status = %q, want failed", failed.Status)
		}
		entries, err := os.ReadDir(tempRoot)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Fatalf("leaked cloud temp dirs after upload error: %v", entries)
		}
	})

	t.Run("CancelQueuedThenDeleteCleansStagedFiles", func(t *testing.T) {
		t.Parallel()
		ctx := t.Context()
		dir := t.TempDir()
		f1 := filepath.Join(dir, "running.flac")
		f2 := filepath.Join(dir, "queued.flac")
		art2 := filepath.Join(dir, "queued_art.jpg")
		for _, p := range []string{f1, f2} {
			if err := os.WriteFile(p, makeMinimalFLAC(t, filepath.Base(p), "Artist", "Album", nil), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(art2, makeJPEG(t, 16, 16), 0o600); err != nil {
			t.Fatal(err)
		}

		firstStarted := make(chan struct{}, 1)
		releaseFirst := make(chan struct{})
		base := newFakeCloudClient()
		cl := &chaosCloudClient{
			fakeCloudClient: base,
			onUpload: func(ctx context.Context, req cloudlibrary.UploadRequest) (*cloudlibrary.UploadResult, error) {
				select {
				case firstStarted <- struct{}{}:
				default:
				}
				select {
				case <-releaseFirst:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return base.Upload(ctx, req)
			},
		}

		svc := cloudupload.New(cloudupload.Deps{
			Store:        dbtest.Open(t),
			Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "B", Enabled: true, Region: "us", State: domain.AccountActive}}},
			CloudClients: cl,
		})
		t.Cleanup(func() {
			select {
			case <-releaseFirst:
			default:
				close(releaseFirst)
			}
			_ = svc.Close()
		})

		j1, err := svc.StartUpload(ctx, cloudupload.UploadRequest{AccountID: "B", Paths: []string{f1}, CleanupPathsAfterDone: true})
		if err != nil {
			t.Fatal(err)
		}
		j2, err := svc.StartUpload(ctx, cloudupload.UploadRequest{
			AccountID:             "B",
			Paths:                 []string{f2},
			ArtworkPath:           art2,
			CleanupPathsAfterDone: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		svc.Start(ctx)

		select {
		case <-firstStarted:
		case <-time.After(5 * time.Second):
			t.Fatal("first upload never started")
		}

		// Cancel queued job j2 -> staged files stay until DeleteJob.
		if _, err := svc.CancelJob(ctx, j2.ID); err != nil {
			t.Fatalf("CancelJob(j2): %v", err)
		}
		assertFileExists(t, f2, true)
		assertFileExists(t, art2, true)

		// Delete cancelled job j2 -> staged file + artwork must be removed!
		if err := svc.DeleteJob(ctx, j2.ID); err != nil {
			t.Fatalf("DeleteJob(j2): %v", err)
		}
		assertFileExists(t, f2, false)
		assertFileExists(t, art2, false)

		close(releaseFirst)
		done1 := waitJobTerminal(t, svc, j1.ID)
		if done1.Status != cloudupload.JobCompleted {
			t.Fatalf("j1 = %+v, want completed", done1)
		}
		assertFileExists(t, f1, false)
	})
}

// TestChaosConcurrentAccountOpsAndGracefulShutdown exercises concurrent
// ListTracks, EditTracks, StartUpload, GetJob, ListJobs, and Close on the same
// account under -race to ensure per-account locks never deadlock or race.
func TestChaosConcurrentAccountOpsAndGracefulShutdown(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := t.TempDir()

	base := newFakeCloudClient()
	base.tracks[1] = cloudlibrary.TrackItem{CloudID: 1, UniversalID: "i.SEED1", Title: "Seed"}
	svc := testCloudService(t, base, nil)
	svc.Start(ctx)

	var wg sync.WaitGroup
	// Upload workers
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 6 {
			p := filepath.Join(dir, fmt.Sprintf("conc-%d.flac", i))
			if err := os.WriteFile(p, makeMinimalFLAC(t, fmt.Sprintf("Conc %d", i), "Art", "Alb", nil), 0o600); err != nil {
				t.Errorf("write: %v", err)
				return
			}
			j, err := svc.StartUpload(ctx, cloudupload.UploadRequest{
				AccountID:             "B",
				Paths:                 []string{p},
				CleanupPathsAfterDone: true,
			})
			if err == nil && i%2 == 0 {
				_, _ = svc.CancelJob(ctx, j.ID)
			}
		}
	}()

	// Concurrent ListTracks + EditTracks contending on the exact same account semaphore.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 10 {
			_, _ = svc.ListTracks(ctx, "B", false)
			title := fmt.Sprintf("Edited %d", i)
			_, _ = svc.EditTracks(ctx, cloudupload.EditTracksRequest{
				AccountID: "B",
				Edits:     []cloudupload.TrackEdit{{CloudID: 1, Title: &title}},
			})
		}
	}()

	// Concurrent ListJobs reader.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range 15 {
			_, _ = svc.ListJobs(ctx, cloudupload.JobListFilter{Limit: 20})
		}
	}()

	wg.Wait()
	if err := svc.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
