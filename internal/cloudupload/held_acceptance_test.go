package cloudupload_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/cloudupload"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/usertoken"

	"github.com/SyngUp/amcore-hiro-go/cloudlibrary"
	ammp4 "github.com/SyngUp/amcore-hiro-go/mp4"
)

func TestHeldPartialUploadErrorRecoveryAndCleanupFailed(t *testing.T) {
	t.Parallel()

	t.Run("audio_uploaded_unconfirmed_reconciles_without_reupload", func(t *testing.T) {
		t.Parallel()
		store := dbtest.Open(t)
		usCloud := newFakeCloudClient()
		var uploadCalls atomic.Int32
		const ghostCloudID uint32 = 77701
		const ghostULID = "i.RECONCILED77701"

		usCloud.uploadErrFn = func(req cloudlibrary.UploadRequest) error {
			n := uploadCalls.Add(1)
			if n == 1 {
				// Simulate: audio uploaded and exists on Apple cloud, but post-complete DAAP readback failed.
				usCloud.rev++
				usCloud.tracks[ghostCloudID] = cloudlibrary.TrackItem{
					CloudID:     ghostCloudID,
					UniversalID: ghostULID,
					Title:       req.Metadata.Title,
					MatchStatus: 3,
					Available:   1,
				}
				return &cloudlibrary.PartialUploadError{
					CloudID:       ghostCloudID,
					AudioUploaded: true,
					CleanedUp:     false,
					Err:           cloudlibrary.ErrDAAPError,
				}
			}
			return errors.New("must NOT re-upload already-uploaded unconfirmed track on retry")
		}

		svc := cloudupload.New(cloudupload.Deps{
			Store:        store,
			Hub:          events.NewHub(),
			Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "acct-us", Region: "us", Enabled: true, State: domain.AccountActive}}},
			CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"acct-us": usCloud}},
			TempDir:      t.TempDir,
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		svc.Start(ctx)
		defer func() { _ = svc.Close() }()

		p := filepath.Join(t.TempDir(), "unconfirmed.m4a")
		if err := os.WriteFile(p, makeTaggedM4A(t, "mp4a", bytes.Repeat([]byte{0x21}, 256), ammp4.TrackTags{Title: "Unconfirmed Track"}), 0o600); err != nil {
			t.Fatal(err)
		}

		job, err := svc.StartUpload(t.Context(), cloudupload.UploadRequest{AccountID: "acct-us", Paths: []string{p}})
		if err != nil {
			t.Fatalf("StartUpload: %v", err)
		}
		done1 := waitJobTerminal(t, svc, job.ID)
		if done1.Status != cloudupload.JobFailed || len(done1.Items) != 1 {
			t.Fatalf("first run = %+v", done1)
		}
		if done1.Items[0].Status != cloudupload.ItemUploadedUnconfirmed || done1.Items[0].CloudID != ghostCloudID {
			t.Fatalf("item = %+v, want status=uploaded_unconfirmed cloud_id=%d", done1.Items[0], ghostCloudID)
		}

		retried, err := svc.RetryJob(t.Context(), job.ID)
		if err != nil {
			t.Fatalf("RetryJob: %v", err)
		}
		done2 := waitJobTerminal(t, svc, retried.ID)
		if done2.Status != cloudupload.JobCompleted || len(done2.Items) != 1 {
			t.Fatalf("retried run = %+v", done2)
		}
		if done2.Items[0].Status != cloudupload.ItemCompleted || done2.Items[0].UniversalID != ghostULID || done2.Items[0].CloudID != ghostCloudID {
			t.Fatalf("reconciled item = %+v, want completed ulid=%s cloud_id=%d", done2.Items[0], ghostULID, ghostCloudID)
		}
		if got := uploadCalls.Load(); got != 1 {
			t.Fatalf("Upload called %d times, want 1 (retry must reconcile via DAAP without re-uploading)", got)
		}
	})

	t.Run("cleanup_failed_persists_status_and_cloud_id", func(t *testing.T) {
		t.Parallel()
		store := dbtest.Open(t)
		usCloud := newFakeCloudClient()
		const orphanID uint32 = 88802
		usCloud.uploadErrFn = func(cloudlibrary.UploadRequest) error {
			return &cloudlibrary.PartialUploadError{
				CloudID:       orphanID,
				AudioUploaded: false,
				CleanedUp:     false,
				CleanupErr:    cloudlibrary.ErrDAAPError,
				Err:           cloudlibrary.ErrUploadRejected,
			}
		}

		svc := cloudupload.New(cloudupload.Deps{
			Store:        store,
			Hub:          events.NewHub(),
			Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "acct-us", Region: "us", Enabled: true, State: domain.AccountActive}}},
			CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"acct-us": usCloud}},
			TempDir:      t.TempDir,
		})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		svc.Start(ctx)
		defer func() { _ = svc.Close() }()

		p := filepath.Join(t.TempDir(), "orphan.m4a")
		if err := os.WriteFile(p, makeTaggedM4A(t, "mp4a", bytes.Repeat([]byte{0x22}, 256), ammp4.TrackTags{Title: "Orphan Track"}), 0o600); err != nil {
			t.Fatal(err)
		}

		job, err := svc.StartUpload(t.Context(), cloudupload.UploadRequest{AccountID: "acct-us", Paths: []string{p}})
		if err != nil {
			t.Fatalf("StartUpload: %v", err)
		}
		done := waitJobTerminal(t, svc, job.ID)
		if done.Status != cloudupload.JobFailed || len(done.Items) != 1 {
			t.Fatalf("cleanup_failed job = %+v", done)
		}
		if done.Items[0].Status != cloudupload.ItemCleanupFailed || done.Items[0].CloudID != orphanID {
			t.Fatalf("item = %+v, want status=cleanup_failed cloud_id=%d", done.Items[0], orphanID)
		}
	})
}

func TestHeldISRCDisambiguationAndAmbiguityFallback(t *testing.T) {
	t.Parallel()

	store := dbtest.Open(t)
	usCloud := newFakeCloudClient()
	cat := &fakeCatalog{
		coverBytes: makeJPEG(t, 800, 800),
		albums: map[string]applemusic.Collection{
			"jp:900": {
				ID: "900", Name: "ISRC Edge Album", Artist: "Edge Artist",
				Tracks: []applemusic.Song{
					{
						ID: "901", ISRC: "JPXXX2500091", Name: "Explicit Match",
						ArtistName: "Edge Artist", AlbumName: "ISRC Edge Album",
						ContentRating: "explicit", DurationInMillis: 200000,
						EnhancedHLS: "https://hls/jp/901.m3u8",
					},
					{
						ID: "902", ISRC: "JPXXX2500092", Name: "Ambiguous Track",
						ArtistName: "Edge Artist", AlbumName: "ISRC Edge Album",
						ContentRating: "explicit", DurationInMillis: 190000,
						EnhancedHLS: "https://hls/jp/902.m3u8",
					},
				},
			},
		},
		isrcSongs: map[string][]applemusic.Song{
			"us:JPXXX2500091": {
				{ID: "8001", ISRC: "JPXXX2500091", Name: "Explicit Match", ContentRating: "clean", DurationInMillis: 200000, EnhancedHLS: "https://hls/us/8001.m3u8"},
				{ID: "8002", ISRC: "JPXXX2500091", Name: "Explicit Match (Extended)", ContentRating: "explicit", DurationInMillis: 240000, EnhancedHLS: "https://hls/us/8002.m3u8"},
				{ID: "8003", ISRC: "JPXXX2500091", Name: "Explicit Match", ContentRating: "explicit", DurationInMillis: 201000, EnhancedHLS: "https://hls/us/8003.m3u8"},
			},
			"us:JPXXX2500092": {
				{ID: "8101", ISRC: "JPXXX2500092", Name: "Ambiguous Track", AlbumName: "Master A", ContentRating: "explicit", DurationInMillis: 190000, EnhancedHLS: "https://hls/us/8101.m3u8"},
				{ID: "8102", ISRC: "JPXXX2500092", Name: "Ambiguous Track", AlbumName: "Master B", ContentRating: "explicit", DurationInMillis: 190500, EnhancedHLS: "https://hls/us/8102.m3u8"},
			},
		},
	}

	svc := cloudupload.New(cloudupload.Deps{
		Store: store,
		Hub:   events.NewHub(),
		Accounts: &fakeAccounts{accounts: []domain.Account{
			{ID: "acct-jp", Region: "jp", Enabled: true, State: domain.AccountActive},
			{ID: "acct-us", Region: "us", Enabled: true, State: domain.AccountActive},
		}},
		CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"acct-us": usCloud}},
		Tokens: &fakeTokens{tokens: map[string]usertoken.Token{
			"acct-jp": {Account: "acct-jp", Value: "tok-jp", Source: usertoken.SourceWrapper},
			"acct-us": {Account: "acct-us", Value: "tok-us", Source: usertoken.SourceWrapper},
		}},
		Catalog: cat,
		Media:   &fakeMediaFetcher{t: t},
		TempDir: t.TempDir,
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	svc.Start(ctx)
	defer func() { _ = svc.Close() }()

	prev, err := svc.PreviewTransfer(t.Context(), cloudupload.TransferRequest{
		AccountID: "acct-us",
		URL:       "https://music.apple.com/jp/album/isrc-edge/900",
	})
	if err != nil {
		t.Fatalf("PreviewTransfer: %v", err)
	}
	if len(prev.Items) != 2 {
		t.Fatalf("preview items = %+v", prev.Items)
	}
	if prev.Items[0].PlannedAction != "catalog_add" || prev.Items[0].TargetCatalogID != "8003" {
		t.Fatalf("item[0] = %+v, want catalog_add target_catalog_id=8003", prev.Items[0])
	}
	if prev.Items[1].PlannedAction != "upload" || prev.Items[1].Reason != "target_catalog_ambiguous" {
		t.Fatalf("item[1] = %+v, want upload reason=target_catalog_ambiguous", prev.Items[1])
	}
}

func TestHeldPlaylistAppendIdempotencyOnRetry(t *testing.T) {
	t.Parallel()

	store := dbtest.Open(t)
	usCloud := newFakeCloudClient()
	var attempts atomic.Int32
	usCloud.uploadErrFn = func(cloudlibrary.UploadRequest) error {
		if attempts.Add(1) == 1 {
			return cloudlibrary.ErrUploadRejected
		}
		return nil
	}
	cat := &fakeCatalog{
		coverBytes: makeJPEG(t, 600, 600),
		albums: map[string]applemusic.Collection{
			"jp:600": {
				ID: "600", Name: "Retry Playlist Album", Artist: "Band",
				Tracks: []applemusic.Song{
					{ID: "601", Name: "Track One", ArtistName: "Band", AlbumName: "Retry Playlist Album", DurationInMillis: 180000, EnhancedHLS: "https://hls/jp/601.m3u8"},
					{ID: "602", Name: "Track Two", ArtistName: "Band", AlbumName: "Retry Playlist Album", DurationInMillis: 190000, EnhancedHLS: "https://hls/jp/602.m3u8"},
				},
			},
		},
		songs: map[string]applemusic.Song{
			"us:601": {ID: "601", Name: "Track One", DurationInMillis: 180000, EnhancedHLS: "https://hls/us/601.m3u8"},
		},
	}

	svc := cloudupload.New(cloudupload.Deps{
		Store: store,
		Hub:   events.NewHub(),
		Accounts: &fakeAccounts{accounts: []domain.Account{
			{ID: "acct-jp", Region: "jp", Enabled: true, State: domain.AccountActive},
			{ID: "acct-us", Region: "us", Enabled: true, State: domain.AccountActive},
		}},
		CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"acct-us": usCloud}},
		Tokens: &fakeTokens{tokens: map[string]usertoken.Token{
			"acct-jp": {Account: "acct-jp", Value: "tok-jp", Source: usertoken.SourceWrapper},
			"acct-us": {Account: "acct-us", Value: "tok-us", Source: usertoken.SourceWrapper},
		}},
		Catalog: cat,
		Media:   &fakeMediaFetcher{t: t},
		TempDir: t.TempDir,
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	svc.Start(ctx)
	defer func() { _ = svc.Close() }()

	job, err := svc.StartTransfer(t.Context(), cloudupload.TransferRequest{
		AccountID:          "acct-us",
		URL:                "https://music.apple.com/jp/album/retry-playlist/600",
		CreatePlaylistName: "Idempotent Mirror",
	})
	if err != nil {
		t.Fatalf("StartTransfer: %v", err)
	}
	done1 := waitJobTerminal(t, svc, job.ID)
	if done1.Status != cloudupload.JobFailed || done1.CatalogAddedItems != 1 || done1.FailedItems != 1 {
		t.Fatalf("first attempt = %+v", done1)
	}

	retried, err := svc.RetryJob(t.Context(), job.ID)
	if err != nil {
		t.Fatalf("RetryJob: %v", err)
	}
	done2 := waitJobTerminal(t, svc, retried.ID)
	if done2.Status != cloudupload.JobCompleted || done2.ResolvedPlaylistID == "" {
		t.Fatalf("second attempt = %+v", done2)
	}
	cat.mu.Lock()
	gotPL := append([]string(nil), cat.playlistTracks[done2.ResolvedPlaylistID]...)
	createdCount := len(cat.createdPlaylists)
	cat.mu.Unlock()
	if createdCount != 1 {
		t.Fatalf("created playlists = %d, want 1 (must reuse resolved playlist on retry)", createdCount)
	}
	wantPL := []string{"601", done2.Items[1].UniversalID}
	if !slices.Equal(gotPL, wantPL) {
		t.Fatalf("playlist tracks = %v, want %v (no duplicates)", gotPL, wantPL)
	}
}

func TestHeldUnsupportedCodecAndPaddingValidation(t *testing.T) {
	t.Parallel()

	store := dbtest.Open(t)
	usCloud := newFakeCloudClient()
	svc := cloudupload.New(cloudupload.Deps{
		Store:        store,
		Hub:          events.NewHub(),
		Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "acct-us", Region: "us", Enabled: true, State: domain.AccountActive}}},
		CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"acct-us": usCloud}},
		TempDir:      t.TempDir,
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	svc.Start(ctx)
	defer func() { _ = svc.Close() }()

	dir := t.TempDir()
	atmosPath := filepath.Join(dir, "atmos.m4a")
	if err := os.WriteFile(atmosPath, makeTaggedM4A(t, "ec-3", bytes.Repeat([]byte{0xaa}, 128), ammp4.TrackTags{Title: "Atmos"}), 0o600); err != nil {
		t.Fatal(err)
	}
	flacPath := filepath.Join(dir, "track.flac")
	if err := os.WriteFile(flacPath, makeMinimalFLAC(t, "FLAC", "A", "B", nil), 0o600); err != nil {
		t.Fatal(err)
	}

	strictTrue := true
	if _, err := svc.StartUpload(t.Context(), cloudupload.UploadRequest{
		AccountID:        "acct-us",
		Paths:            []string{flacPath},
		StrictMP4Padding: &strictTrue,
	}); !errors.Is(err, cloudupload.ErrInvalidRequest) {
		t.Fatalf("strict padding on FLAC err = %v, want ErrInvalidRequest", err)
	}

	job, err := svc.StartUpload(t.Context(), cloudupload.UploadRequest{AccountID: "acct-us", Paths: []string{atmosPath}})
	if err == nil {
		done := waitJobTerminal(t, svc, job.ID)
		if done.Status != cloudupload.JobFailed || done.UploadedItems != 0 {
			t.Fatalf("Atmos ec-3 must fail without uploading: %+v", done)
		}
	} else if !errors.Is(err, cloudupload.ErrUnsupportedFormat) && !errors.Is(err, cloudupload.ErrInvalidRequest) {
		t.Fatalf("Atmos ec-3 err = %v, want ErrUnsupportedFormat or ErrInvalidRequest", err)
	}

	usCloud.mu.Lock()
	upCount := len(usCloud.uploads)
	usCloud.mu.Unlock()
	if upCount != 0 {
		t.Fatalf("unsupported Atmos reached cloud upload (%d calls)", upCount)
	}
}

func TestHeldJobCancelDeleteAndConcurrentRace(t *testing.T) {
	t.Parallel()

	store := dbtest.Open(t)
	usCloud := newFakeCloudClient()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	usCloud.uploadErrFn = func(cloudlibrary.UploadRequest) error {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		return context.Canceled
	}

	svc := cloudupload.New(cloudupload.Deps{
		Store:        store,
		Hub:          events.NewHub(),
		Accounts:     &fakeAccounts{accounts: []domain.Account{{ID: "acct-us", Region: "us", Enabled: true, State: domain.AccountActive}}},
		CloudClients: &fakeCloudProvider{clients: map[string]*fakeCloudClient{"acct-us": usCloud}},
		TempDir:      t.TempDir,
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	svc.Start(ctx)
	defer func() { _ = svc.Close() }()

	dir := t.TempDir()
	var paths []string
	for i := range 2 {
		p := filepath.Join(dir, "c"+string(rune('0'+i))+".m4a")
		if err := os.WriteFile(p, makeTaggedM4A(t, "mp4a", bytes.Repeat([]byte{byte(i + 1)}, 128), ammp4.TrackTags{Title: "Cancel"}), 0o600); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, p)
	}

	job, err := svc.StartUpload(t.Context(), cloudupload.UploadRequest{AccountID: "acct-us", Paths: paths})
	if err != nil {
		t.Fatalf("StartUpload: %v", err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("upload worker did not start")
	}

	// Active job cannot be deleted.
	if err := svc.DeleteJob(t.Context(), job.ID); !errors.Is(err, cloudupload.ErrJobActive) {
		t.Fatalf("DeleteJob(active) = %v, want ErrJobActive", err)
	}

	// Concurrent reads while cancelling must be race-free.
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		for range 5 {
			_, _ = svc.ListJobs(t.Context(), cloudupload.JobListFilter{})
			_, _ = svc.GetJob(t.Context(), job.ID)
		}
	}()
	go func() {
		defer wg.Done()
		_, _ = svc.CancelJob(t.Context(), job.ID)
	}()
	go func() {
		defer wg.Done()
		// Fake Upload does not observe ctx; unblock it once cancel is in flight.
		time.Sleep(50 * time.Millisecond)
		close(release)
	}()
	wg.Wait()

	done := waitJobTerminal(t, svc, job.ID)
	if done.Status != cloudupload.JobCancelled {
		t.Fatalf("cancelled job status = %s, want cancelled (%+v)", done.Status, done)
	}
	if err := svc.DeleteJob(t.Context(), job.ID); err != nil {
		t.Fatalf("DeleteJob(cancelled): %v", err)
	}
	if _, err := svc.GetJob(t.Context(), job.ID); !errors.Is(err, cloudupload.ErrJobNotFound) {
		t.Fatalf("GetJob(deleted) = %v, want ErrJobNotFound", err)
	}
}
