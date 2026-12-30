package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/limits"
	"amdl/internal/wrapper"

	"github.com/Eyevinn/mp4ff/aac"
	"github.com/Eyevinn/mp4ff/mp4"
)

func mediaLimitConfig(t *testing.T) config.Config {
	t.Helper()
	cfg := config.Default()
	cfg.Download.TempDir = t.TempDir()
	// On early failure, let workers observe t.Context cancellation and close
	// open files before TempDir removes them on Windows.
	t.Cleanup(synctest.Wait)
	return cfg
}

// Run the handler in the caller's synctest bubble so requests can block on
// test gates without a real socket or a server goroutine outside the bubble.
func mediaLimitClient(handler http.HandlerFunc) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		handler(rec, req)
		return rec.Result(), nil
	})}
}

const mediaLimitURL = "https://cdn.example.test/media"

func TestDownloadPublishesWaitingUntilGlobalPermitIsGranted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testDownloadPermitTransitions)
}

func testDownloadPermitTransitions(t *testing.T) {
	client := mediaLimitClient(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("media"))
	})

	cfg := mediaLimitConfig(t)
	cfg.Download.MaxParallelDownloads = 1
	d := (newTestDownloader(&Downloader{cfg: cfg, http: client})).withConfig(cfg)
	releaseHeldPermit, err := d.downloadLimit.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}

	statuses := make(chan domain.ItemStatus, 8)
	var released atomic.Bool
	type result struct {
		media selectedDownloadMedia
		err   error
	}
	done := make(chan result, 1)
	go func() {
		media, downloadErr := d.downloadSelectedEnhancedMedia(
			t.Context(),
			selectedDownloadMedia{info: selectedMediaInfo{MediaURI: mediaLimitURL}},
			"alac",
			"job-waiting",
			"out.m4a",
			&keyPrefetch{},
			func(status domain.ItemStatus, _ string, _ func(*domain.ItemProgress)) {
				if status == domain.ItemDownloading && !released.Load() {
					t.Errorf("published %q before the download permit was granted", status)
				}
				statuses <- status
			},
		)
		done <- result{media: media, err: downloadErr}
	}()

	select {
	case status := <-statuses:
		if status != domain.ItemWaitingDownload {
			t.Fatalf("first status = %q, want waiting_download", status)
		}
	case <-time.After(time.Second):
		t.Fatal("waiting_download was not published")
	}
	released.Store(true)
	releaseHeldPermit()
	select {
	case status := <-statuses:
		if status != domain.ItemDownloading {
			t.Fatalf("status after permit = %q, want downloading", status)
		}
	case <-time.After(time.Second):
		t.Fatal("downloading was not published after permit")
	}

	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if got.media.releaseInFlight != nil {
		got.media.releaseInFlight()
	}
	if got.media.rawPath != "" {
		_ = os.Remove(got.media.rawPath)
	}
}

func TestMediaDownloadLimitSharedAcrossJobClones(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testSharedDownloadLimit)
}

func testSharedDownloadLimit(t *testing.T) {
	entered := make(chan struct{}, 2)
	allow := make(chan struct{}, 2)
	var active, peak atomic.Int32
	client := mediaLimitClient(func(w http.ResponseWriter, r *http.Request) {
		n := active.Add(1)
		for {
			old := peak.Load()
			if n <= old || peak.CompareAndSwap(old, n) {
				break
			}
		}
		entered <- struct{}{}
		select {
		case <-allow:
		case <-r.Context().Done():
			return
		}
		active.Add(-1)
		_, _ = w.Write([]byte("media"))
	})

	cfg := mediaLimitConfig(t)
	cfg.Download.MaxParallelDownloads = 1
	base := newTestDownloader(withDecryptLimit(&Downloader{cfg: cfg, http: client}, 1)).withConfig(cfg)
	a, b := base.withConfig(cfg), base.withConfig(cfg)
	if a.downloadLimit != b.downloadLimit || a.decryptLimit != b.decryptLimit || a.inFlightLimit != b.inFlightLimit {
		t.Fatal("withConfig clones did not share process-wide media limiters")
	}

	results := make(chan selectedDownloadMedia, 2)
	for i, d := range []*Downloader{a, b} {
		go func(d *Downloader, i int) {
			// Distinct output paths: the resume checkpoint is keyed by output
			// path, and in production the output lock keeps same-output
			// downloads from running concurrently.
			got, err := d.downloadSelectedEnhancedMedia(t.Context(), selectedDownloadMedia{info: selectedMediaInfo{MediaURI: mediaLimitURL}}, "alac", "job-pool", fmt.Sprintf("out-%d.m4a", i), &keyPrefetch{}, noStage)
			if err != nil {
				t.Errorf("download: %v", err)
			}
			results <- got
		}(d, i)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first media request did not start")
	}
	synctest.Wait() // Let both clones contend before the first transfer finishes.
	allow <- struct{}{}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("second media request did not start after permit release")
	}
	allow <- struct{}{}
	for range 2 {
		got := <-results
		if got.releaseInFlight != nil {
			got.releaseInFlight()
		}
		if got.rawPath != "" {
			_ = os.Remove(got.rawPath)
		}
	}
	if got := peak.Load(); got != 1 {
		t.Fatalf("peak media requests = %d, want 1", got)
	}
}

func TestMediaInFlightBackpressureAndDownloadFailureRelease(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testInFlightBackpressure)
}

func testInFlightBackpressure(t *testing.T) {
	var hits atomic.Int32
	client := mediaLimitClient(func(w http.ResponseWriter, _ *http.Request) {
		n := hits.Add(1)
		if n == 1 {
			http.Error(w, "retry", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("media"))
	})
	cfg := mediaLimitConfig(t)
	d := newTestDownloader(&Downloader{
		cfg: cfg, http: client,
		downloadLimit: limits.NewSemaphore(2), decryptLimit: limits.NewSemaphore(1), inFlightLimit: limits.NewSemaphore(3),
	})
	input := selectedDownloadMedia{info: selectedMediaInfo{MediaURI: mediaLimitURL}}
	if _, err := d.downloadSelectedEnhancedMedia(t.Context(), input, "alac", "job-backpressure", "out-first.m4a", &keyPrefetch{}, noStage); err == nil {
		t.Fatal("first failed media response unexpectedly succeeded")
	}

	results := make(chan selectedDownloadMedia, 4)
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			got, err := d.downloadSelectedEnhancedMedia(t.Context(), input, "alac", "job-backpressure", fmt.Sprintf("out-%d.m4a", i), &keyPrefetch{}, noStage)
			if err != nil {
				t.Errorf("download after failure: %v", err)
				return
			}
			results <- got
		}(i)
	}
	held := make([]selectedDownloadMedia, 0, 4)
	for range 3 {
		select {
		case got := <-results:
			held = append(held, got)
		case <-time.After(time.Second):
			t.Fatal("three in-flight downloads did not complete")
		}
	}
	synctest.Wait()                   // Give the fourth request a chance to run before checking backpressure.
	if got := hits.Load(); got != 4 { // one failure + three admitted successes
		t.Fatalf("requests before backpressure release = %d, want 4", got)
	}
	held[0].releaseInFlight()
	select {
	case got := <-results:
		held = append(held, got)
	case <-time.After(time.Second):
		t.Fatal("fourth download did not start after in-flight permit release")
	}
	wg.Wait()
	for _, got := range held {
		got.releaseInFlight()
		_ = os.Remove(got.rawPath)
	}
}

func minimalFragmentedMP4(t *testing.T) []byte {
	t.Helper()
	init := mp4.CreateEmptyInit()
	init.AddEmptyTrack(44100, "audio", "und")
	if err := init.Moov.Trak.SetAACDescriptor(aac.AAClc, 44100); err != nil {
		t.Fatal(err)
	}
	frag, err := mp4.CreateFragment(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	frag.AddFullSample(mp4.FullSample{
		Sample: mp4.Sample{Flags: 0x02000000, Dur: 1024, Size: 16},
		Data:   make([]byte, 16),
	})
	var buf bytes.Buffer
	if err := init.Encode(&buf); err != nil {
		t.Fatal(err)
	}
	if err := frag.Encode(&buf); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDecryptLimitIsGlobalAndCanceledWaiterDoesNotEnter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testCanceledDecryptWaiter)
}

func testCanceledDecryptWaiter(t *testing.T) {
	cfg := mediaLimitConfig(t)
	rawPath := cfg.Download.TempDir + "/raw.mp4"
	if err := os.WriteFile(rawPath, minimalFragmentedMP4(t), 0o600); err != nil {
		t.Fatal(err)
	}
	entered, allow := make(chan struct{}, 2), make(chan struct{}, 1)
	w := fakeDownloaderWrapper{key: func(ctx context.Context, _, _ string) (wrapper.SampleDecrypter, error) {
		entered <- struct{}{}
		select {
		case <-allow:
			return identitySampleDecrypter{}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	base := newTestDownloader(&Downloader{cfg: cfg, wrapper: w}).withConfig(cfg)
	base.decryptLimit = limits.NewSemaphore(1)
	selected := selectedDownloadMedia{
		info:           selectedMediaInfo{Keys: []string{"skd://test"}},
		encryptedMedia: encryptedMedia{rawPath: rawPath},
	}
	call := func(ctx context.Context, d *Downloader) error {
		return d.downloadEnhancedCodec(ctx, domain.Job{ID: "job"}, &domain.JobItem{ID: "item"}, applemusic.Song{ID: "song"},
			"alac", nil, cfg.Download.TempDir+"/out.m4a", selected, nil, &recordingReporter{}, noStage, nil)
	}
	firstDone := make(chan error, 1)
	go func() { firstDone <- call(t.Context(), base.withConfig(cfg)) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("first decrypt did not enter")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	secondDone := make(chan error, 1)
	go func() { secondDone <- call(ctx, base.withConfig(cfg)) }()
	synctest.Wait()
	if n := base.decryptLimit.Load(); n != 2 {
		t.Fatalf("decrypt load before cancellation = %d, want one holder and one waiter", n)
	}
	cancel()
	select {
	case err := <-secondDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled decrypt waiter returned %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled decrypt waiter did not exit")
	}
	select {
	case <-entered:
		t.Fatal("canceled waiter entered wrapper while global decrypt permit was held")
	default:
	}
	allow <- struct{}{}
	select {
	case <-firstDone:
	case <-time.After(time.Second):
		t.Fatal("first decrypt did not exit")
	}
}

// wrapper-lite answers /key one at a time, so a track's keys are fetched while
// its media downloads, and a track whose keys are not in yet waits in
// waiting_decrypt without a decrypt slot instead of showing as decrypting.
func TestKeysAreFetchedDuringTheDownloadAndAwaitedBeforeDecrypting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testKeyPrefetchDuringDownload)
}

func testKeyPrefetchDuringDownload(t *testing.T) {
	var transferStarted bool
	releaseMedia := make(chan struct{})
	client := mediaLimitClient(func(w http.ResponseWriter, r *http.Request) {
		transferStarted = true
		select {
		case <-releaseMedia:
		case <-r.Context().Done():
			return
		}
		_, _ = w.Write([]byte("media"))
	})

	asked := make(chan []string, 4)
	keysReady := make(chan struct{})
	w := fakeDownloaderWrapper{keys: func(ctx context.Context, songID string, keys []string, needed bool) error {
		asked <- append([]string{songID, fmt.Sprint("needed=", needed)}, keys...)
		select {
		case <-keysReady:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	cfg := mediaLimitConfig(t)
	d := (newTestDownloader(&Downloader{cfg: cfg, wrapper: w, http: client})).withConfig(cfg)
	d.decryptLimit = limits.NewSemaphore(1)

	type result struct {
		media selectedDownloadMedia
		err   error
	}
	keys := &keyPrefetch{}
	defer keys.end()
	downloaded := make(chan result, 1)
	go func() {
		media, err := d.downloadSelectedEnhancedMedia(t.Context(), keyedMedia(mediaLimitURL), "alac", "job-keys", "out.m4a", keys, noStage)
		downloaded <- result{media, err}
	}()
	select {
	case got := <-asked:
		if fmt.Sprint(got) != "[song needed=false skd://k]" {
			t.Fatalf("keys asked for as %v, want a prefetch of song's skd://k", got)
		}
	case <-time.After(time.Second):
		t.Fatal("the keys were not asked for while the media downloaded")
	}
	synctest.Wait()
	if !transferStarted {
		t.Fatal("media transfer did not start while the key prefetch was pending")
	}
	close(releaseMedia)
	var got result
	select {
	case got = <-downloaded:
	case <-time.After(time.Second):
		t.Fatal("download did not finish")
	}
	if got.err != nil {
		t.Fatal(got.err)
	}
	defer got.media.release()

	var mu sync.Mutex
	var seen []string
	decryptDone := make(chan error, 1)
	go func() {
		decryptDone <- d.downloadEnhancedCodec(t.Context(), domain.Job{ID: "job-keys"}, &domain.JobItem{ID: "item"},
			applemusic.Song{ID: "song"}, "alac", nil, cfg.Download.TempDir+"/out.m4a", got.media, keys, &recordingReporter{},
			func(status domain.ItemStatus, message string, _ func(*domain.ItemProgress)) {
				mu.Lock()
				seen = append(seen, string(status)+": "+message)
				mu.Unlock()
			}, nil)
	}()
	select {
	case got := <-asked:
		if fmt.Sprint(got) != "[song needed=true skd://k]" {
			t.Fatalf("keys asked for as %v, want the decrypt phase to need song's skd://k", got)
		}
	case <-time.After(time.Second):
		t.Fatal("the decrypt phase did not wait for the keys")
	}
	mu.Lock()
	before := fmt.Sprint(seen)
	mu.Unlock()
	if before != "[waiting_decrypt: waiting for decryption key]" {
		t.Fatalf("statuses while the keys are missing = %s, want only waiting_decrypt", before)
	}
	release, ok := d.decryptLimit.TryAcquire()
	if !ok {
		t.Fatal("the decrypt slot is held while the track waits for its keys")
	}
	release()
	close(keysReady)
	select {
	case <-decryptDone: // the bytes are not a real stream; reaching decrypt is enough
	case <-time.After(5 * time.Second):
		t.Fatal("decrypt phase did not finish")
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(seen, "decrypting: opening decrypt session") {
		t.Fatalf("statuses = %v, want decrypting once the keys arrived", seen)
	}
}

// prefetchRecorder answers PrefetchKeys by recording the call and blocking
// until its context ends, the way a prefetch waiting for the wrapper does.
type prefetchRecorder struct {
	mu    sync.Mutex
	calls []context.Context
	fail  error
}

func (p *prefetchRecorder) wrapper() fakeDownloaderWrapper {
	return fakeDownloaderWrapper{keys: func(ctx context.Context, _ string, _ []string, needed bool) error {
		if needed {
			return nil
		}
		p.mu.Lock()
		p.calls = append(p.calls, ctx)
		fail := p.fail
		p.mu.Unlock()
		if fail != nil {
			return fail
		}
		<-ctx.Done()
		return ctx.Err()
	}}
}

func (p *prefetchRecorder) started() []context.Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.calls)
}

func keyedMedia(uri string) selectedDownloadMedia {
	return selectedDownloadMedia{info: selectedMediaInfo{MediaURI: uri, Keys: []string{"skd://k"}}, songID: "song"}
}

func noStage(domain.ItemStatus, string, func(*domain.ItemProgress)) {}

// A track prefetches its keys only once it holds an in-flight permit, so a
// long playlist does not queue a prefetch for every track at once, where the
// late ones would run out their wait for a playback permit.
func TestKeyPrefetchWaitsForAnInFlightPermit(t *testing.T) {
	t.Parallel()
	server := hlsServer(t, map[string]string{"/": "media"}, nil)
	synctestKeyPrefetchWaitsForAnInFlightPermit(t, server.URL)
}

func synctestKeyPrefetchWaitsForAnInFlightPermit(t *testing.T, mediaURL string) {
	synctest.Test(t, func(t *testing.T) {
		rec := &prefetchRecorder{}
		cfg := config.Default()
		cfg.Download.TempDir = t.TempDir()
		d := newTestDownloader(&Downloader{cfg: cfg, wrapper: rec.wrapper(), http: bubbleClient()}).withConfig(cfg)
		d.inFlightLimit = limits.NewSemaphore(1)
		held, err := d.inFlightLimit.Acquire(context.Background())
		if err != nil {
			t.Fatal(err)
		}

		keys := &keyPrefetch{}
		defer keys.end()
		done := make(chan error, 1)
		go func() {
			media, err := d.downloadSelectedEnhancedMedia(context.Background(), keyedMedia(mediaURL), "alac", "job-window", "out.m4a", keys, noStage)
			if err == nil {
				media.release()
				cleanupResumableDownload(media.rawPath)
			}
			done <- err
		}()
		synctest.Wait()
		if n := len(rec.started()); n != 0 {
			t.Fatalf("%d key prefetches started without an in-flight permit, want none", n)
		}
		held()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if n := len(rec.started()); n != 1 {
			t.Fatalf("key prefetches after the permit = %d, want 1", n)
		}
	})
}

// A failed transfer leaves the codec's key prefetch running, and the retry
// that needs the same keys does not ask again: asking again would put the key
// at the back of the wrapper's queue.
func TestKeyPrefetchOutlivesAFailedTransfer(t *testing.T) {
	t.Parallel()
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			http.Error(w, "try again", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("media"))
	}))
	defer server.Close()
	synctest.Test(t, func(t *testing.T) {
		rec := &prefetchRecorder{}
		cfg := config.Default()
		cfg.Download.TempDir = t.TempDir()
		d := newTestDownloader(&Downloader{cfg: cfg, wrapper: rec.wrapper(), http: bubbleClient()}).withConfig(cfg)

		keys := &keyPrefetch{}
		if _, err := d.downloadSelectedEnhancedMedia(t.Context(), keyedMedia(server.URL), "alac", "job-retry", "out.m4a", keys, noStage); err == nil {
			t.Fatal("first transfer succeeded, want the server's failure")
		}
		media, err := d.downloadSelectedEnhancedMedia(t.Context(), keyedMedia(server.URL), "alac", "job-retry", "out.m4a", keys, noStage)
		if err != nil {
			t.Fatalf("retry: %v", err)
		}
		media.release()
		cleanupResumableDownload(media.rawPath)
		waitForPrefetches(t, rec, 1)
		started := rec.started()
		if len(started) != 1 {
			t.Fatalf("key prefetches over a failed transfer and its retry = %d, want 1", len(started))
		}
		if err := started[0].Err(); err != nil {
			t.Fatalf("the prefetch ended with the failed transfer: %v", err)
		}
		keys.end()
		if started[0].Err() == nil {
			t.Fatal("the prefetch still runs after the codec attempt ended")
		}
	})
}

// A prefetch that fails is logged, so a key the wrapper keeps refusing shows
// up before the decrypt stage asks for it again.
func TestFailedKeyPrefetchIsLogged(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rec := &prefetchRecorder{fail: fmt.Errorf("wrapper refused the key")}
		var logs syncBuffer
		d := newTestDownloader(&Downloader{cfg: config.Default(), wrapper: rec.wrapper(), logger: slog.New(slog.NewTextHandler(&logs, nil))})
		keys := &keyPrefetch{}
		keys.start(context.Background(), d, "song", []string{"skd://k"})
		defer keys.end()
		synctest.Wait()
		if got := logs.String(); !strings.Contains(got, "key prefetch failed") || !strings.Contains(got, "song_id=song") || !strings.Contains(got, "wrapper refused the key") {
			t.Fatalf("log = %q, want the song and the error", got)
		}
	})
}

// A retry after a failed prefetch prefetches again: the failure dropped the
// key from the cache, so otherwise the decrypt stage would queue for it anew.
func TestFailedKeyPrefetchStartsAgainOnRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		rec := &prefetchRecorder{fail: fmt.Errorf("wrapper refused the key")}
		d := newTestDownloader(&Downloader{cfg: config.Default(), wrapper: rec.wrapper()})
		keys := &keyPrefetch{}
		defer keys.end()
		keys.start(context.Background(), d, "song", []string{"skd://k"})
		synctest.Wait()
		if !keys.failed.Load() {
			t.Fatal("the first prefetch never failed")
		}
		keys.start(context.Background(), d, "song", []string{"skd://k"})
		waitForPrefetches(t, rec, 2)
	})
}

// waitForPrefetches lets the bubble settle, a prefetch starting in its own
// goroutine, and checks rec has seen at least n prefetches.
func waitForPrefetches(t *testing.T, rec *prefetchRecorder, n int) {
	t.Helper()
	synctest.Wait()
	if got := len(rec.started()); got < n {
		t.Fatalf("key prefetches = %d, want %d", got, n)
	}
}

// Uncontended tracks with pre-warmed keys must not emit spurious
// waiting_download or waiting_decrypt transitions between active stages.
func TestUncontendedStagesSkipWaitingTransitions(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testUncontendedStages)
}

func testUncontendedStages(t *testing.T) {
	client := mediaLimitClient(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("media"))
	})

	w := fakeDownloaderWrapper{}
	cfg := mediaLimitConfig(t)
	cfg.Download.MaxParallelDownloads = 2
	d := (newTestDownloader(&Downloader{cfg: cfg, wrapper: w, http: client})).withConfig(cfg)
	d.decryptLimit = limits.NewSemaphore(2)

	var dlStatuses []domain.ItemStatus
	keys := &keyPrefetch{}
	defer keys.end()
	got, err := d.downloadSelectedEnhancedMedia(
		t.Context(),
		keyedMedia(mediaLimitURL),
		"alac", "job-uncontended", "out.m4a", keys,
		func(status domain.ItemStatus, _ string, _ func(*domain.ItemProgress)) {
			dlStatuses = append(dlStatuses, status)
		},
	)
	if err != nil {
		t.Fatal(err)
	}
	defer got.release()
	if got.rawPath != "" {
		defer func() { _ = os.Remove(got.rawPath) }()
	}
	if slices.Contains(dlStatuses, domain.ItemWaitingDownload) {
		t.Fatalf("uncontended download published waiting_download: %v", dlStatuses)
	}
	if len(dlStatuses) == 0 || dlStatuses[0] != domain.ItemDownloading {
		t.Fatalf("download statuses = %v, want first status downloading", dlStatuses)
	}

	// Wait for the background key prefetch to finish marking keys.warmed.
	select {
	case <-keys.done:
	case <-time.After(time.Second):
		t.Fatal("key prefetch did not complete")
	}
	if !keys.ready([]string{"skd://k"}) {
		t.Fatal("keyPrefetch never became ready after successful prefetch")
	}

	var decStatuses []domain.ItemStatus
	// The bytes are not a real stream; reaching decrypt without waiting_decrypt
	// is what this verifies.
	_ = d.downloadEnhancedCodec(
		t.Context(), domain.Job{ID: "job-uncontended"}, &domain.JobItem{ID: "item"},
		applemusic.Song{ID: "song"}, "alac", nil, cfg.Download.TempDir+"/out.m4a",
		got, keys, &recordingReporter{},
		func(status domain.ItemStatus, _ string, _ func(*domain.ItemProgress)) {
			decStatuses = append(decStatuses, status)
		}, nil,
	)
	if slices.Contains(decStatuses, domain.ItemWaitingDecrypt) {
		t.Fatalf("uncontended decrypt with warmed keys published waiting_decrypt: %v", decStatuses)
	}
	if len(decStatuses) == 0 || decStatuses[0] != domain.ItemDecrypting {
		t.Fatalf("decrypt statuses = %v, want first status decrypting", decStatuses)
	}

	// When the decrypt pool IS contended, waiting_decrypt must still be published
	// even if keys are already warmed.
	held, err := d.decryptLimit.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	held2, err := d.decryptLimit.Acquire(t.Context())
	if err != nil {
		held()
		t.Fatal(err)
	}
	contended := make(chan domain.ItemStatus, 8)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.downloadEnhancedCodec(
			t.Context(), domain.Job{ID: "job-uncontended"}, &domain.JobItem{ID: "item2"},
			applemusic.Song{ID: "song"}, "alac", nil, cfg.Download.TempDir+"/out2.m4a",
			got, keys, &recordingReporter{},
			func(status domain.ItemStatus, _ string, _ func(*domain.ItemProgress)) {
				contended <- status
			}, nil,
		)
	}()
	select {
	case st := <-contended:
		if st != domain.ItemWaitingDecrypt {
			t.Fatalf("first contended decrypt status = %q, want waiting_decrypt", st)
		}
	case <-time.After(time.Second):
		t.Fatal("contended decrypt did not publish waiting_decrypt")
	}
	held()
	held2()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("contended decrypt did not finish after slot release")
	}
}

// syncBuffer is a bytes.Buffer safe for a logger and a test reading it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestDownloadPoolsSaturateAtHostBudget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		cfg, procs     int
		lowMemory      bool
		primary, extra int
	}{
		{"one CPU", 16, 1, false, 4, 2},
		{"two CPUs", 16, 2, false, 6, 2},
		{"memory wins", 16, 2, true, 4, 2},
		{"memory only", 16, 12, true, 4, 2},
		{"operator limit", 2, 2, false, 2, 2},
		{"minimum", 0, 1, true, 1, 2},
		{"unrestricted", 16, 4, false, 16, defaultMaxGlobalExtraConns},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dl, pool := newDownloadPools(tc.cfg, tc.procs, tc.lowMemory)
			for sem, want := range map[*limits.Semaphore]int{dl: tc.primary, pool.extraConns: tc.extra} {
				var held []func()
				var mu sync.Mutex
				var wg sync.WaitGroup
				for range want + 3 {
					wg.Go(func() {
						if release, ok := sem.TryAcquire(); ok {
							mu.Lock()
							held = append(held, release)
							mu.Unlock()
						}
					})
				}
				wg.Wait()
				if len(held) != want {
					t.Fatalf("admitted %d, want %d", len(held), want)
				}
				for _, release := range held {
					release()
				}
				if sem.Load() != 0 {
					t.Fatal("leaked download permit")
				}
			}
		})
	}
}

func TestDownloaderRuntimeCapacity(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.MaxParallelDownloads = 16
	store := config.NewStore(cfg)
	d := NewDownloaderFrom(store, nil, nil, nil, nil).withConfig(cfg)
	want := 16
	if limits.ConstrainedMemory() || runtime.GOMAXPROCS(0) == 1 {
		want = 4
	} else if runtime.GOMAXPROCS(0) == 2 {
		want = 6
	}
	if got := d.PressureSnapshot(); d.DownloadWindow() != want || got.Disk.Downloads != want ||
		d.inFlightLimit.Limit() != want+config.MaxParallelDecrypts || (want < 16 && got.Bandwidth.Extra != 2) {
		t.Fatalf("inconsistent window %d, flight %d, pressure %+v, want %d downloads", d.DownloadWindow(), d.inFlightLimit.Limit(), got, want)
	}
	if d.cfg.Download.MaxParallelDownloads != 16 || store.Get().Download.MaxParallelDownloads != 16 {
		t.Fatal("runtime clamping changed the configured limit")
	}
}

func BenchmarkDownloadPools(b *testing.B) {
	for _, procs := range []int{1, 2, 4} {
		b.Run(fmt.Sprintf("procs=%d", procs), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				newDownloadPools(16, procs, false)
			}
		})
	}
}
