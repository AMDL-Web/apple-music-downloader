package media

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	amcore "github.com/SyngUp/amcore-hiro-go"
	"github.com/SyngUp/amcore-hiro-go/ampapi"
	"github.com/SyngUp/amcore-hiro-go/schedule"
)

func TestRetryValueRetriesThenSucceeds(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("temporary")
	var failures []retryFailure
	got, attempts, err := retryValue(context.Background(), 3, func(int) time.Duration { return 0 }, func(attempt int) (string, error) {
		if attempt < 3 {
			return "", wantErr
		}
		return "ok", nil
	}, func(failure retryFailure) {
		failures = append(failures, failure)
	})
	if err != nil || got != "ok" || attempts != 3 {
		t.Fatalf("got value=%q attempts=%d err=%v", got, attempts, err)
	}
	if len(failures) != 2 || !failures[0].WillRetry {
		t.Fatalf("unexpected failures: %+v", failures)
	}
}

func TestRetryValueReportsExhaustion(t *testing.T) {
	t.Parallel()
	wantErr := errors.New("permanent")
	var last retryFailure
	_, attempts, err := retryValue(context.Background(), 3, func(int) time.Duration { return 0 }, func(int) (struct{}, error) {
		return struct{}{}, wantErr
	}, func(failure retryFailure) {
		last = failure
	})
	if !errors.Is(err, wantErr) || attempts != 3 {
		t.Fatalf("attempts=%d err=%v", attempts, err)
	}
	if last.WillRetry || last.Attempt != 3 || last.MaxAttempts != 3 {
		t.Fatalf("unexpected exhaustion state: %+v", last)
	}
}

func TestRetryValueStopsOnNonRetryableError(t *testing.T) {
	t.Parallel()
	wantErr := codecNotFoundError{Codec: "alac"}
	var calls int
	var last retryFailure
	_, attempts, err := retryValue(context.Background(), 2, func(int) time.Duration { return 0 }, func(int) (struct{}, error) {
		calls++
		return struct{}{}, wantErr
	}, func(failure retryFailure) {
		last = failure
	})
	if !errors.As(err, &wantErr) || attempts != 1 || calls != 1 {
		t.Fatalf("attempts=%d calls=%d err=%v", attempts, calls, err)
	}
	if last.WillRetry || last.Attempt != 1 || last.MaxAttempts != 1 {
		t.Fatalf("unexpected non-retryable state: %+v", last)
	}
}

type retryHintError struct{ delay time.Duration }

func (e retryHintError) Error() string             { return "retry later" }
func (e retryHintError) RetryDelay() time.Duration { return e.delay }

func TestRetryValueHonorsLongerDelayHint(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		want := 25 * time.Millisecond
		started := time.Now()
		_, attempts, err := retryValue(context.Background(), 2, func(int) time.Duration { return 0 }, func(attempt int) (struct{}, error) {
			if attempt == 1 {
				return struct{}{}, retryHintError{delay: want}
			}
			return struct{}{}, nil
		}, nil)
		if err != nil || attempts != 2 {
			t.Fatalf("attempts=%d err=%v", attempts, err)
		}
		if elapsed := time.Since(started); elapsed < want {
			t.Fatalf("retry elapsed %s, want at least %s", elapsed, want)
		}
	})
}

func TestRetryBackoffAddsBoundedJitter(t *testing.T) {
	t.Parallel()
	for attempt, base := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 8 * time.Second} {
		got := retryBackoff(attempt + 1)
		if got < base || got > base+base/2 {
			t.Fatalf("attempt %d backoff=%s, want [%s,%s]", attempt+1, got, base, base+base/2)
		}
	}
}

type retryProbeBackend struct {
	mediaBackend
	firstErr error
	calls    []string
}

func (b *retryProbeBackend) fetch(ctx context.Context, req fetchRequest, _ transferProgress) (encryptedMedia, error) {
	label := req.codec
	if limit, ok := schedule.MaxRetriesFromContext(ctx); ok {
		label += fmt.Sprintf("/cap=%d", limit)
	}
	b.calls = append(b.calls, label)
	if req.codec == "aac" {
		return encryptedMedia{}, b.firstErr
	}
	return encryptedMedia{}, context.DeadlineExceeded
}

func TestTrackFetchRetryBudget(t *testing.T) {
	t.Parallel()
	fullFallback := []string{"aac", "he", "he", "he/cap=1"}
	fastFallback := []string{"aac", "aac", "aac/cap=1", "he/cap=1"}
	for _, tc := range []struct {
		name     string
		firstErr error
		want     []string
	}{
		{"missing codec", codecNotFoundError{Codec: "aac"}, fullFallback},
		{"missing song", &ampapi.RequestError{StatusCode: 404}, fullFallback},
		{"service unavailable", &ampapi.RequestError{StatusCode: 503}, fastFallback},
		{"timeout", context.DeadlineExceeded, fastFallback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				cfg := simulateConfig(t)
				cfg.Download.MaxAttempts = 3
				cfg.Download.EmbedCover = false
				d := newTestDownloader(&Downloader{cfg: cfg, logger: discardLogger()})
				run := newOutputRun(d, newStoreReporter(), false)
				run.song = applemusic.Song{ID: "s1", Name: "Song"}
				backend := &retryProbeBackend{mediaBackend: run.media, firstErr: tc.firstErr}
				run.media = backend
				err := run.runCodecs(t.Context(), []string{"aac", "he"}, run.stageSetter(t.Context()))
				if !errors.Is(err, context.DeadlineExceeded) || !slices.Equal(backend.calls, tc.want) {
					t.Fatalf("fetches = %v, err = %v, want %v and timeout", backend.calls, err, tc.want)
				}
			})
		})
	}
}

type interruptedDownload struct {
	mediaBackend
	interrupted bool
}

func (b *interruptedDownload) fetch(ctx context.Context, req fetchRequest, progress transferProgress) (encryptedMedia, error) {
	if !b.interrupted {
		b.interrupted = true
		progress(23, 100)
		return encryptedMedia{}, context.DeadlineExceeded
	}
	return b.mediaBackend.fetch(ctx, req, progress)
}

func TestDownloadRecoverySnapshotIncludesHeldProgress(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"audio", "video"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				cfg := simulateConfig(t)
				cfg.Download.MaxAttempts = 2
				cfg.Download.ProgressEventIntervalMS = 5000
				cfg.Download.EmbedCover = false
				d := newTestDownloader(&Downloader{cfg: cfg, logger: discardLogger()})
				rep := &recordingReporter{}
				run := newOutputRun(d, rep, false)
				run.song = applemusic.Song{ID: "s1", Name: "Song"}
				run.media = &interruptedDownload{mediaBackend: run.media}
				ctx := t.Context()
				var err error
				want := "AAC download 100%"
				if kind == "video" {
					defer run.releaseMVPathClaim()
					err = run.runMusicVideo(ctx, run.stageSetter(ctx))
					want = "H264 download 100%"
				} else {
					err = run.runCodecs(ctx, []string{"aac"}, run.stageSetter(ctx))
				}
				if err != nil {
					t.Fatal(err)
				}
				for i, ev := range rep.events {
					if ev.Type != domain.EventOperationRecovered {
						continue
					}
					if i == 0 || rep.events[i-1].Type != domain.EventItemProgress {
						t.Fatal("missing final progress before recovery")
					}
					last := itemProgressSnapshot(t, rep.events[i-1])
					got := itemProgressSnapshot(t, ev)
					if last.Progress.Download != 1 || last.Progress.DownloadBytes <= 0 || last.StatusMessage != want ||
						got.Attempt != 2 || got.StatusMessage != last.StatusMessage || got.Progress != last.Progress {
						t.Fatalf("progress %q %+v, recovered %q %+v on attempt %d", last.StatusMessage, last.Progress, got.StatusMessage, got.Progress, got.Attempt)
					}
					return
				}
				t.Fatal("missing download recovery")
			})
		})
	}
}

func TestRegionalUnavailableStopsCodecFallbackAndMarksRightsRestricted(t *testing.T) {
	t.Parallel()
	cfg := simulateConfig(t)
	cfg.Download.MaxAttempts = 3
	cfg.Download.EmbedCover = false
	d := newTestDownloader(&Downloader{cfg: cfg, logger: discardLogger()})
	rep := newStoreReporter()
	run := newOutputRun(d, rep, false)
	run.song = applemusic.Song{ID: "1802004514", Name: "I beg you[Live]", DurationInMillis: 240000}
	backend := &retryProbeBackend{mediaBackend: run.media, firstErr: amcore.ErrRegionalUnavailable}
	run.media = backend

	err := run.finish(t.Context(), run.runCodecs(t.Context(), []string{"aac", "he"}, run.stageSetter(t.Context())))
	var unavail slotUnavailableError
	if !errors.As(err, &unavail) || !unavail.rightsRestricted {
		t.Fatalf("err = %v, want rights-restricted slotUnavailableError", err)
	}
	if !slices.Equal(backend.calls, []string{"aac"}) {
		t.Fatalf("fetches = %v, want single attempt [aac] without codec fallback", backend.calls)
	}
	if run.item.Status != domain.ItemUnavailable {
		t.Fatalf("item status = %q, want %q", run.item.Status, domain.ItemUnavailable)
	}
	if run.item.StatusMessage != domain.RightsUnavailableMessage {
		t.Fatalf("item status_message = %q, want %q", run.item.StatusMessage, domain.RightsUnavailableMessage)
	}
	if run.item.Error != "" {
		t.Fatalf("item error = %q, want empty", run.item.Error)
	}
	var gotUnavailable bool
	for _, ev := range rep.events {
		if ev.Type == domain.EventCodecFailed || ev.Type == domain.EventOperationExhausted || ev.Type == domain.EventItemFailed {
			t.Fatalf("unexpected failure event emitted for rights-restricted track: %+v", ev)
		}
		if ev.Type == domain.EventItemUnavailable {
			gotUnavailable = true
			if ev.Phase != domain.EventPhaseRightsUnavailable {
				t.Fatalf("event phase = %q, want %q", ev.Phase, domain.EventPhaseRightsUnavailable)
			}
		}
	}
	if !gotUnavailable {
		t.Fatal("expected EventItemUnavailable event")
	}
}

func TestCatalogStreamingPlaceholderSkipsPlaybackAndMarksRightsRestricted(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.DownloadsDir = t.TempDir()
	cfg.Download.TempDir = t.TempDir()
	cfg.Download.EmbedCover = false
	cfg.Download.SaveAlbumCover = false
	cfg.Download.SaveArtistCover = false
	d := newTestDownloader(&Downloader{cfg: cfg, logger: discardLogger()})
	rep := newStoreReporter()
	run := newOutputRun(d, rep, false)
	run.initial = applemusic.Song{
		ID:                        "1802004863",
		Name:                      "春はゆく[Live]",
		ArtistName:                "Aimer",
		AlbumID:                   "1802004324",
		AlbumName:                 "Fate/stay night [Heaven's Feel] Concert",
		DurationInMillis:          0,
		EnhancedHLS:               "",
		ExtendedAssetURLsResolved: true,
	}
	run.target.collectionType = applemusic.TypeAlbum
	run.metadata = newTrackMetadataResolver(d, "jp")
	backend := &retryProbeBackend{mediaBackend: run.media, firstErr: errors.New("playback should not be called")}
	run.media = backend

	err := run.run(t.Context())
	var unavail slotUnavailableError
	if !errors.As(err, &unavail) || !unavail.rightsRestricted {
		t.Fatalf("run() err = %v, want rights-restricted slotUnavailableError", err)
	}
	if len(backend.calls) != 0 {
		t.Fatalf("expected zero playback fetch calls for confirmed placeholder, got %v", backend.calls)
	}
	if run.item.Status != domain.ItemUnavailable || run.item.StatusMessage != domain.RightsUnavailableMessage {
		t.Fatalf("item = (%q, %q), want (%q, %q)", run.item.Status, run.item.StatusMessage, domain.ItemUnavailable, domain.RightsUnavailableMessage)
	}
}

func TestTrackFetchSplitsSelectAndDownloadRetryCapsOnFinalAttempt(t *testing.T) {
	t.Parallel()
	var selectCaps []int
	w := fakeDownloaderWrapper{
		m3u8Hook: func(ctx context.Context, _ string) (string, error) {
			if limit, ok := schedule.MaxRetriesFromContext(ctx); ok {
				selectCaps = append(selectCaps, limit)
			} else {
				selectCaps = append(selectCaps, -1)
			}
			return "", errors.New("manifest failed")
		},
	}
	cfg := config.Default()
	cfg.Download.MaxAttempts = 1
	cfg.Download.EmbedCover = false
	d := newTestDownloader(&Downloader{cfg: cfg, wrapper: w, logger: discardLogger()})
	run := newOutputRun(d, newStoreReporter(), false)
	run.song = applemusic.Song{ID: "s-cap", Name: "Song", EnhancedHLS: "https://hls.test/master.m3u8"}
	if err := run.runCodecs(t.Context(), []string{"alac"}, run.stageSetter(t.Context())); err == nil {
		t.Fatal("expected manifest failure error")
	}
	if !slices.Equal(selectCaps, []int{0}) {
		t.Fatalf("control-plane select retry caps = %v, want [0] on final attempt", selectCaps)
	}

	// Verify Store/FPS key prefetch keeps cap=0 while CDN media transfer gets cap=1.
	keyCapCh := make(chan int, 1)
	var fetchCap int
	base := newOutputRun(d, newStoreReporter(), false).media
	probe := &finalAttemptKeyAndTransferProbe{
		mediaBackend: base,
		onPrefetchKeys: func(ctx context.Context) {
			if limit, ok := schedule.MaxRetriesFromContext(ctx); ok {
				keyCapCh <- limit
			} else {
				keyCapCh <- -1
			}
		},
		onFetch: func(ctx context.Context) {
			if limit, ok := schedule.MaxRetriesFromContext(ctx); ok {
				fetchCap = limit
			} else {
				fetchCap = -1
			}
		},
	}
	var keys keyPrefetch
	defer keys.end()
	_, dlCtx := withFinalAttemptCaps(t.Context())
	_, _ = d.downloadSelectedEnhancedMediaWithBackend(
		dlCtx,
		probe,
		selectedDownloadMedia{
			songID: "s-cap",
			info:   selectedMediaInfo{MediaURI: "https://cdn.test/seg.mp4", Keys: []string{"skd://itunes.apple.com/P1/s1/e1"}},
		},
		"alac",
		"owner-1",
		t.TempDir()+"/out.m4a",
		&keys,
		run.stageSetter(t.Context()), nil,
	)
	gotKeyCap := <-keyCapCh
	if gotKeyCap != 0 || fetchCap != 1 {
		t.Fatalf("final attempt caps: keyPrefetch=%d transfer=%d, want 0 and 1", gotKeyCap, fetchCap)
	}
}

type finalAttemptKeyAndTransferProbe struct {
	mediaBackend
	onPrefetchKeys func(context.Context)
	onFetch        func(context.Context)
}

func (p *finalAttemptKeyAndTransferProbe) prefetchKeys(ctx context.Context, _ string, _ []string) (bool, error) {
	p.onPrefetchKeys(ctx)
	return false, errors.New("fps 429")
}

func (p *finalAttemptKeyAndTransferProbe) fetch(ctx context.Context, _ fetchRequest, _ transferProgress) (encryptedMedia, error) {
	p.onFetch(ctx)
	return encryptedMedia{}, errors.New("stop after probe")
}

type mkdirErrorBackend struct {
	mediaBackend
	fetchCalls   []string
	decryptCalls int
	mkdirErr     error
}

func (b *mkdirErrorBackend) fetch(ctx context.Context, req fetchRequest, progress transferProgress) (encryptedMedia, error) {
	b.fetchCalls = append(b.fetchCalls, req.codec)
	return b.mediaBackend.fetch(ctx, req, progress)
}

func (b *mkdirErrorBackend) decrypt(ctx context.Context, req decryptRequest, hooks decryptHooks) error {
	b.decryptCalls++
	return b.mediaBackend.decrypt(ctx, req, hooks)
}

func (b *mkdirErrorBackend) mkdirAll(string) error {
	return b.mkdirErr
}

func TestLocalStorageFatalErrorStopsRetriesAndCodecFallback(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		// Local filesystem errors: fatal and non-retryable across media & jobs.
		{"fs os.ErrPermission", fmt.Errorf("create output directory: %w", &fs.PathError{Op: "mkdir", Path: "/ro/album", Err: os.ErrPermission}), true},
		{"fs EACCES", fmt.Errorf("create output directory: %w", &fs.PathError{Op: "mkdir", Path: "/ro/album", Err: syscall.EACCES}), true},
		{"fs ENOTDIR", fmt.Errorf("create output directory: %w", &fs.PathError{Op: "mkdir", Path: "/file/album", Err: syscall.ENOTDIR}), true},
		{"fs ENOSPC", fmt.Errorf("write output: %w", &fs.PathError{Op: "write", Path: "/full/track.m4a", Err: syscall.ENOSPC}), true},
		{"fs ENAMETOOLONG", fmt.Errorf("create output directory: %w", &fs.PathError{Op: "mkdir", Path: "/long", Err: syscall.ENAMETOOLONG}), true},
		{"fs LinkError EACCES", &os.LinkError{Op: "rename", Old: "/a", New: "/b", Err: syscall.EACCES}, true},
		// Network socket EACCES (e.g. firewall/SELinux blocking TCP connect): MUST remain retryable.
		{"tcp connect EACCES", &net.OpError{Op: "dial", Net: "tcp", Err: &os.SyscallError{Syscall: "connect", Err: syscall.EACCES}}, false},
		// Bare non-FS errno: MUST NOT be misclassified as local storage failure.
		{"bare EACCES", fmt.Errorf("upstream rejected: %w", syscall.EACCES), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isLocalStorageFatalError(tc.err); got != tc.want {
				t.Fatalf("isLocalStorageFatalError(%v) = %v, want %v", tc.err, got, tc.want)
			}
			if got := isNonRetryableError(tc.err); got != tc.want {
				t.Fatalf("isNonRetryableError(%v) = %v, want %v", tc.err, got, tc.want)
			}
			wrapped := wrapLocalStorageError(tc.err)
			if got := jobs.IsNonRetryable(wrapped); got != tc.want {
				t.Fatalf("jobs.IsNonRetryable(wrapLocalStorageError(%v)) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}

	t.Run("mkdir EACCES aborts on first codec without retries or codec fallback", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			cfg := simulateConfig(t)
			cfg.Download.MaxAttempts = 3
			cfg.Download.EmbedCover = false
			d := newTestDownloader(&Downloader{cfg: cfg, logger: discardLogger()})
			rep := newStoreReporter()
			run := newOutputRun(d, rep, false)
			run.song = applemusic.Song{ID: "s-ro", Name: "Song", ArtistName: "Artist", AlbumName: "Album", TrackNumber: 1}
			backend := &mkdirErrorBackend{
				mediaBackend: run.media,
				mkdirErr:     &fs.PathError{Op: "mkdir", Path: "/ro/Artist/Album", Err: syscall.EACCES},
			}
			run.media = backend

			err := run.finish(t.Context(), run.runCodecs(t.Context(), []string{"aac", "he", "aac-classic"}, run.stageSetter(t.Context())))
			if !errors.Is(err, syscall.EACCES) {
				t.Fatalf("err = %v, want syscall.EACCES", err)
			}
			if !jobs.IsNonRetryable(err) {
				t.Fatalf("err = %v, want jobs.IsNonRetryable == true so SlotFailed stops cross-run retries", err)
			}
			if !slices.Equal(backend.fetchCalls, []string{"aac"}) {
				t.Fatalf("fetch calls = %v, want single [aac] without codec fallback", backend.fetchCalls)
			}
			if backend.decryptCalls != 1 {
				t.Fatalf("decrypt calls = %d, want 1 (no decrypt retry storm)", backend.decryptCalls)
			}
			if run.item.Codec != "aac" {
				t.Fatalf("item.Codec = %q, want aac (must not be overwritten by fallback codec)", run.item.Codec)
			}
			for _, ev := range rep.events {
				if ev.Type == domain.EventCodecFallback {
					t.Fatalf("unexpected EventCodecFallback emitted on local permission error: %+v", ev)
				}
			}
		})
	})

	t.Run("preflight check rejects unwritable or non-dir output before streaming", func(t *testing.T) {
		t.Parallel()
		base := t.TempDir()
		blocker := filepath.Join(base, "not-a-dir")
		if err := os.WriteFile(blocker, []byte("file"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := checkOutputDir(filepath.Join(blocker, "Artist", "Album")); err == nil || !isLocalStorageFatalError(err) {
			t.Fatalf("checkOutputDir(nested under regular file) = %v, want local storage fatal error", err)
		}
		// Verify pipeline stops before fetching any stream when outputDirChecker rejects.
		cfg := simulateConfig(t)
		cfg.Download.DownloadsDir = blocker
		cfg.Download.MaxAttempts = 3
		cfg.Download.EmbedCover = false
		d := newTestDownloader(&Downloader{cfg: cfg, logger: discardLogger()})
		rep := newStoreReporter()
		run := newOutputRun(d, rep, false)
		run.song = applemusic.Song{ID: "s-pre", Name: "Song", ArtistName: "Artist", AlbumName: "Album", TrackNumber: 1}
		backend := &preflightCheckBackend{mediaBackend: run.media}
		run.media = backend
		err := run.finish(t.Context(), run.runCodecs(t.Context(), []string{"aac", "he"}, run.stageSetter(t.Context())))
		if err == nil || !isLocalStorageFatalError(err) {
			t.Fatalf("preflight run err = %v, want local storage fatal error", err)
		}
		if len(backend.fetchCalls) != 0 {
			t.Fatalf("preflight failed but fetch was still called: %v", backend.fetchCalls)
		}
		if runtime.GOOS != "windows" && os.Geteuid() != 0 {
			roDir := filepath.Join(base, "ro")
			if err := os.MkdirAll(roDir, 0o555); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })
			if err := checkOutputDir(filepath.Join(roDir, "Artist", "Album")); err == nil || !isLocalStorageFatalError(err) {
				t.Fatalf("checkOutputDir(nested under read-only dir) = %v, want local storage fatal error", err)
			}
		}
	})
}

type preflightCheckBackend struct {
	mediaBackend
	fetchCalls []string
}

func (b *preflightCheckBackend) checkOutputDir(dir string) error {
	return checkOutputDir(dir)
}

func (b *preflightCheckBackend) fetch(ctx context.Context, req fetchRequest, progress transferProgress) (encryptedMedia, error) {
	b.fetchCalls = append(b.fetchCalls, req.codec)
	return b.mediaBackend.fetch(ctx, req, progress)
}

type readOnlyOutputBackend struct {
	preflightCheckBackend
	writableDir string
}

func (b *readOnlyOutputBackend) checkOutputDir(dir string) error {
	if dir == b.writableDir {
		return nil
	}
	return wrapLocalStorageError(&fs.PathError{Op: "access", Path: dir, Err: syscall.EACCES})
}

func TestOverwritePreflightChecksSelectedQualityDirectory(t *testing.T) {
	t.Parallel()
	cfg := simulateConfig(t)
	cfg.Download.PlaylistPathFormat = "{Quality}/{SongName}"
	cfg.Download.OverwriteExisting = true
	d := newTestDownloader(&Downloader{cfg: cfg, logger: discardLogger()})
	run := newOutputRun(d, newStoreReporter(), false)
	run.target.collectionType = applemusic.TypePlaylist
	run.song = applemusic.Song{ID: "song", Name: "Song"}
	path := run.target.outputPath(cfg, run.song, "aac-classic", "256Kbps")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	backend := &readOnlyOutputBackend{preflightCheckBackend{mediaBackend: run.media}, filepath.Dir(path)}
	run.media = backend
	ctx := t.Context()
	if err := run.finish(ctx, run.runCodecs(ctx, []string{"aac-classic"}, run.stageSetter(ctx))); err != nil {
		t.Fatal(err)
	}
	if len(backend.fetchCalls) != 1 || run.item.Status != domain.ItemCompleted || run.item.OutputPath != path {
		t.Fatalf("overwrite %q: transfers=%v status=%s path=%q", path, backend.fetchCalls, run.item.Status, run.item.OutputPath)
	}
}

func TestOutputPreflightAllowsAdoptionWithoutWriteAccess(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		kind              applemusic.URLType
		name, pattern     string
		exists, overwrite bool
	}{
		{applemusic.TypeAlbum, "codec", "{AlbumName}/{SongNumber}. {SongName} [{Codec}]", true, false},
		{applemusic.TypeAlbum, "quality", "{AlbumName}/{SongNumber}. {SongName} [{Codec} {Quality}]", true, false},
		{applemusic.TypePlaylist, "playlist directory", "{Quality}/{SongName}", true, false},
		{applemusic.TypeStation, "station directory", "{Quality}/{SongName}", true, false},
		{applemusic.TypePlaylist, "missing", "{Quality}/{SongName}", false, false},
		{applemusic.TypeAlbum, "overwrite", "{AlbumName}/{SongNumber}. {SongName} [{Codec}]", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := simulateConfig(t)
			switch tc.kind {
			case applemusic.TypePlaylist:
				cfg.Download.PlaylistPathFormat = tc.pattern
			case applemusic.TypeStation:
				cfg.Download.StationPathFormat = tc.pattern
			default:
				cfg.Download.LibraryPathFormat = tc.pattern
			}
			cfg.Download.OverwriteExisting = tc.overwrite
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			d := newTestDownloader(&Downloader{cfg: cfg, logger: discardLogger()})
			run := newOutputRun(d, newStoreReporter(), false)
			run.target.collectionType = tc.kind
			run.song = applemusic.Song{ID: "song", Name: "Song", AlbumName: "Album"}
			backend := &readOnlyOutputBackend{preflightCheckBackend: preflightCheckBackend{mediaBackend: run.media}}
			run.media = backend
			path := run.target.outputPath(cfg, run.song, "aac-classic", "256Kbps")
			if tc.exists {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("existing"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			ctx := t.Context()
			err := run.finish(ctx, run.runCodecs(ctx, []string{"aac-classic"}, run.stageSetter(ctx)))
			if len(backend.fetchCalls) != 0 {
				t.Fatalf("unexpected transfers: %v", backend.fetchCalls)
			}
			if !tc.exists || tc.overwrite {
				if !errors.Is(err, syscall.EACCES) || !jobs.IsNonRetryable(err) {
					t.Fatalf("expected fatal write refusal, got %v", err)
				}
				return
			}
			if err != nil || run.item.Status != domain.ItemSkipped || run.item.OutputPath != path {
				t.Fatalf("adopt %q: status=%s path=%q err=%v", path, run.item.Status, run.item.OutputPath, err)
			}
		})
	}
}

// R4 regression: main-slot codec fallback must exclude qualities already held
// by secondary slots on the same track so fallback never creates duplicate slots.
func TestSlotCodecsExcludesSecondarySlotCodecsFromFallback(t *testing.T) {
	t.Parallel()
	cfg := simulateConfig(t)
	cfg.Download.CodecAlternative = true
	cfg.Download.QualityPriority = []string{"alac", "aac", "he"}
	d := newTestDownloader(&Downloader{cfg: cfg, logger: discardLogger()})
	run := newOutputRun(d, newStoreReporter(), false)

	// Main slot wants [alac, aac, he] while secondary slot already holds "aac".
	run.slot = &jobs.PlannedSlot{
		FileKey:         domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain},
		QualityPriority: []string{"alac", "aac", "he"},
		ExcludedCodecs:  []string{"aac"},
	}
	got, err := run.slotCodecs()
	if err != nil {
		t.Fatalf("slotCodecs: %v", err)
	}
	if !slices.Equal(got, []string{"alac", "he"}) {
		t.Fatalf("slotCodecs with secondary aac = %v, want [alac he]", got)
	}

	// Secondary slot migrated to flac must also exclude alac on main.
	run.slot.ExcludedCodecs = []string{"flac", "aac", "he"}
	if _, err := run.slotCodecs(); !errors.Is(err, db.ErrQualityPresent) || !jobs.IsNonRetryable(err) {
		t.Fatalf("slotCodecs when all candidates collide = %v, want non-retryable ErrQualityPresent", err)
	}
}
