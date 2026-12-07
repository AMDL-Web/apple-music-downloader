package media

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
)

// wantSimulatedProgress is the breakdown a simulated track must finish on when
// it is driven through the real entry point: every stage marked, both meters
// full, and the transfer's byte count at the size the manifest predicted.
// Verified follows the config exactly as the real pipeline does: no integrity
// check configured, no mark.
func wantSimulatedProgress(cfg config.Config, downloadBytes int64) domain.ItemProgress {
	return domain.ItemProgress{
		Download:      1,
		Decrypt:       1,
		DownloadBytes: downloadBytes,
		Resolved:      true,
		Remuxed:       true,
		Verified:      cfg.Download.CheckIntegrity,
		Tagged:        true,
		Saved:         true,
	}
}

// Two simulated tracks share one download and one decrypt permit: the second
// downloads while the first decrypts, instead of waiting for it to finish.
func TestSimulateUsesSharedPipelinedMediaPools(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := simulateConfig(t)
		cfg.Download.QualityPriority = []string{"aac-lc"}
		cfg.Download.CodecAlternative = false
		cfg.Download.MaxParallelDownloads = 1
		cfg.Download.EmbedCover = false
		base := newTestDownloader(withDecryptLimit(&Downloader{cfg: cfg}, 1)).withConfig(cfg)

		reporter := &recordingReporter{}
		var wg sync.WaitGroup
		for i := range 2 {
			wg.Go(func() {
				item := domain.JobItem{ID: fmt.Sprintf("item-%d", i), JobID: "job-1"}
				song := applemusic.Song{ID: item.ID, Name: fmt.Sprintf("Track %d", i), DurationInMillis: 1000}
				err := base.withConfig(cfg).processTrack(t.Context(), domain.Job{ID: item.JobID}, item, song,
					"cn", applemusic.TypeSong, "", "", 1, reporter)
				if err != nil {
					t.Errorf("simulated track %d: %v", i, err)
				}
			})
		}
		wg.Wait()

		// The track that finishes first decrypts while the other downloads:
		// the other starts downloading before the first completes.
		events := reporter.eventList()
		first, completedAt := "", -1
		for i, ev := range events {
			if ev.Type == domain.EventItemCompleted {
				first, completedAt = ev.ItemID, i
				break
			}
		}
		downloadingAt := slices.IndexFunc(events, func(ev domain.Event) bool {
			return ev.ItemID != first && ev.Type == domain.EventItemProgress && ev.Phase == string(domain.ItemDownloading)
		})
		if completedAt < 0 || downloadingAt < 0 || downloadingAt > completedAt {
			t.Fatalf("the second track started downloading at event %d, after the first completed at %d: download and decrypt did not pipeline", downloadingAt, completedAt)
		}
	})
}

func TestSimulateTrackSelectsRealMediaButNeverDownloadsOrWrites(t *testing.T) {
	t.Parallel()
	var encryptedMediaHits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/master.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"audio-alac-stereo-96000-24\",NAME=\"Lossless\",BIT-DEPTH=24,SAMPLE-RATE=96000\n" +
				"#EXT-X-STREAM-INF:BANDWIDTH=3000000,AVERAGE-BANDWIDTH=2500000,AUDIO=\"audio-alac-stereo-96000-24\",CODECS=\"alac\"\n" +
				"media.m3u8\n"))
		case "/media.m3u8":
			_, _ = w.Write([]byte("#EXTM3U\n" +
				"#EXT-X-KEY:METHOD=SAMPLE-AES,URI=\"skd://itunes.apple.com/P000000000/s1/e1/c23\"\n" +
				"#EXT-X-MAP:URI=\"encrypted.mp4\"\n"))
		case "/encrypted.mp4":
			encryptedMediaHits.Add(1)
			_, _ = w.Write([]byte("encrypted media bytes"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	synctest.Test(t, func(t *testing.T) { simulateTrackSelectsRealMedia(t, server.URL, &encryptedMediaHits) })
}

func simulateTrackSelectsRealMedia(t *testing.T, serverURL string, encryptedMediaHits *atomic.Int32) {
	cfg := config.Default()
	cfg.Simulate = config.SimulateConfig{Enabled: true, MinSpeedKBps: 1_000_000, MaxSpeedKBps: 1_000_000}
	cfg.Download.DownloadsDir = t.TempDir()
	song := applemusic.Song{
		ID: "song-1", Name: "Track", ArtistName: "Artist", AlbumName: "Album",
		DurationInMillis: 1000, EnhancedHLS: serverURL + "/master.m3u8",
	}
	downloader := newTestDownloader(&Downloader{
		cfg:     cfg,
		catalog: fakeDownloaderCatalog{song: song},
		http:    bubbleClient(),
	})
	reporter := &recordingReporter{}
	job := domain.Job{ID: "job-1"}
	item := domain.JobItem{ID: "item-1", JobID: "job-1"}

	if err := downloader.processTrack(context.Background(), job, item, applemusic.Song{ID: "song-1"}, "cn", applemusic.TypeAlbum, "Album", "album-1", 1, reporter); err != nil {
		t.Fatalf("simulated processTrack failed: %v", err)
	}
	if encryptedMediaHits.Load() != 0 {
		t.Fatalf("simulate mode downloaded encrypted media %d time(s), want 0", encryptedMediaHits.Load())
	}

	// The manifest's average bandwidth over the one second song.
	wantBytes := estimatedMediaBytes(1000, 2500000)
	seenStatuses := map[string]bool{}
	var codecSelected, itemCompleted, sawDownloadedBytes bool
	for _, ev := range reporter.events {
		switch ev.Type {
		case "item_progress":
			seenStatuses[ev.Phase] = true
			var snapshot domain.JobItem
			if err := json.Unmarshal(ev.Payload, &snapshot); err != nil {
				t.Fatalf("decode item_progress payload: %v", err)
			}
			if got := snapshot.Progress.DownloadBytes; got > 0 && got <= wantBytes {
				sawDownloadedBytes = true
			}
		case "codec_selected":
			codecSelected = true
			if ev.Phase != "alac" {
				t.Fatalf("codec_selected phase = %q, want alac (first quality_priority codec)", ev.Phase)
			}
			var snapshot domain.JobItem
			if err := json.Unmarshal(ev.Payload, &snapshot); err != nil {
				t.Fatalf("decode codec_selected payload: %v", err)
			}
			if snapshot.BitDepth != 24 || snapshot.SampleRate != 96000 || snapshot.Bitrate != 2500000 {
				t.Fatalf("codec_selected snapshot quality = %d/%d/%d, want 24/96000/2500000", snapshot.BitDepth, snapshot.SampleRate, snapshot.Bitrate)
			}
		case "item_completed":
			itemCompleted = true
			var snapshot domain.JobItem
			if err := json.Unmarshal(ev.Payload, &snapshot); err != nil {
				t.Fatalf("decode item_completed payload: %v", err)
			}
			if snapshot.Status != domain.ItemCompleted || snapshot.Progress != wantSimulatedProgress(cfg, wantBytes) || snapshot.Bitrate != 2500000 || snapshot.UpdatedAt.IsZero() {
				t.Fatalf("item_completed snapshot = %+v, want complete REST item state", snapshot)
			}
		case "item_failed", "item_skipped", "codec_failed", "codec_fallback":
			t.Fatalf("unexpected %s event in simulated happy path: %+v", ev.Type, ev)
		}
	}
	for _, status := range []domain.ItemStatus{
		domain.ItemResolving, domain.ItemDownloading,
		domain.ItemDecrypting,
		domain.ItemRemuxing, domain.ItemSaving, domain.ItemTagging,
	} {
		if !seenStatuses[string(status)] {
			t.Errorf("missing item_progress event for status %q", status)
		}
	}
	for _, unexpected := range []domain.ItemStatus{domain.ItemWaitingDownload, domain.ItemWaitingDecrypt} {
		if seenStatuses[string(unexpected)] {
			t.Errorf("uncontended simulated track unexpectedly emitted %q", unexpected)
		}
	}
	if !sawDownloadedBytes {
		t.Error("no item_progress event reported download_bytes")
	}
	if !codecSelected {
		t.Error("missing codec_selected event")
	}
	if !itemCompleted {
		t.Error("missing item_completed event")
	}

	if len(reporter.items) == 0 {
		t.Fatal("expected item updates")
	}
	final := reporter.items[len(reporter.items)-1]
	if final.Status != domain.ItemCompleted || final.Progress != wantSimulatedProgress(cfg, wantBytes) {
		t.Fatalf("final item state = %s/%+v, want completed/%+v", final.Status, final.Progress, wantSimulatedProgress(cfg, wantBytes))
	}
	if final.Codec != "alac" || final.OutputPath == "" {
		t.Fatalf("final item codec/output_path = %q/%q, want alac and a non-empty path", final.Codec, final.OutputPath)
	}
	if final.BitDepth != 24 || final.SampleRate != 96000 || final.Bitrate != 2500000 {
		t.Fatalf("final item quality = %d/%d/%d, want the manifest's real 24/96000/2500000", final.BitDepth, final.SampleRate, final.Bitrate)
	}

	_ = filepath.WalkDir(cfg.Download.DownloadsDir, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			t.Errorf("simulate mode wrote a file to disk: %s", path)
		}
		return nil
	})
}

func TestSimulateTrackFallsBackToAACLCWithoutManifest(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := config.Default()
		cfg.Simulate = config.SimulateConfig{Enabled: true, MinSpeedKBps: 1_000_000, MaxSpeedKBps: 1_000_000}
		cfg.Download.DownloadsDir = t.TempDir()
		cfg.Download.MaxAttempts = 1 // avoid retry backoff delays; selection retries mirror the real path
		// No EnhancedHLS manifest: every enhanced codec fails selection and the
		// simulated run must walk the same fallback chain down to AAC-LC.
		downloader := newTestDownloader(&Downloader{
			cfg:     cfg,
			catalog: fakeDownloaderCatalog{song: applemusic.Song{ID: "song-1", Name: "Track", DurationInMillis: 1000}},
		})
		reporter := &recordingReporter{}

		if err := downloader.processTrack(context.Background(), domain.Job{ID: "job-1"}, domain.JobItem{ID: "item-1", JobID: "job-1"}, applemusic.Song{ID: "song-1"}, "cn", applemusic.TypeAlbum, "Album", "album-1", 1, reporter); err != nil {
			t.Fatalf("simulated processTrack failed: %v", err)
		}
		var fallbacks, completed int
		remuxing := false
		for _, ev := range reporter.events {
			switch ev.Type {
			case "codec_fallback":
				fallbacks++
				var raw map[string]any
				if err := json.Unmarshal(ev.Payload, &raw); err != nil {
					t.Fatalf("decode codec_fallback payload: %v", err)
				}
				var snapshot domain.JobItem
				if err := json.Unmarshal(ev.Payload, &snapshot); err != nil {
					t.Fatalf("decode codec_fallback snapshot: %v", err)
				}
				if snapshot.Codec != raw["to_codec"] {
					t.Fatalf("codec_fallback snapshot.Codec = %q, want it to already match to_codec %v", snapshot.Codec, raw["to_codec"])
				}
			case "item_completed":
				completed++
			case "item_progress":
				if ev.Phase == string(domain.ItemRemuxing) {
					remuxing = true
				}
			}
		}
		if fallbacks == 0 {
			t.Error("expected codec_fallback events when the enhanced manifest is missing")
		}
		if completed != 1 {
			t.Fatalf("item_completed events = %d, want 1", completed)
		}
		if !remuxing {
			t.Error("AAC-LC fallback did not publish the production remuxing phase")
		}
		final := reporter.items[len(reporter.items)-1]
		if final.OutputPath == "" {
			t.Fatal("final item OutputPath is empty, want non-empty simulated output path")
		}
		if final.Codec != "aac-lc" || final.Status != domain.ItemCompleted {
			t.Fatalf("final item codec/status = %q/%s, want aac-lc/completed", final.Codec, final.Status)
		}
		if final.CodecFallback == nil || final.CodecFallback.RequestedCodec != "alac" || final.CodecFallback.ActualCodec != "aac-lc" || !final.CodecFallback.IsLossyDowngrade() {
			t.Fatalf("final item CodecFallback = %+v, want alac -> aac-lc downgrade", final.CodecFallback)
		}
	})
}

func TestSimulateTrackWithoutAACLCInPriorityDoesNotImplicitlyFallback(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := config.Default()
		cfg.Simulate = config.SimulateConfig{Enabled: true, MinSpeedKBps: 1_000_000, MaxSpeedKBps: 1_000_000}
		cfg.Download.DownloadsDir = t.TempDir()
		cfg.Download.MaxAttempts = 1
		cfg.Download.QualityPriority = []string{"alac"}
		cfg.Download.CodecAlternative = true
		downloader := newTestDownloader(&Downloader{
			cfg:     cfg,
			catalog: fakeDownloaderCatalog{song: applemusic.Song{ID: "song-1", Name: "Track", DurationInMillis: 1000}},
		})
		reporter := &recordingReporter{}

		err := downloader.processTrack(context.Background(), domain.Job{ID: "job-1"}, domain.JobItem{ID: "item-1", JobID: "job-1"}, applemusic.Song{ID: "song-1"}, "cn", applemusic.TypeAlbum, "Album", "album-1", 1, reporter)
		if err == nil {
			t.Fatal("expected processTrack to fail when alac is unavailable and aac-lc is not in quality_priority")
		}
		for _, ev := range reporter.events {
			if ev.Type == domain.EventCodecFallback {
				t.Fatalf("unexpected codec_fallback event when aac-lc is not listed: %+v", ev)
			}
		}
	})
}

// A simulated track waits for its key where a real one does, in the decrypt
// phase's key wait, which shows as waiting_decrypt, and starts decrypting as
// soon as it holds a decrypt slot instead of sitting in decrypting first.
func TestSimulatedKeyWaitIsBeforeDecrypting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cfg := config.Default()
		cfg.Simulate = config.SimulateConfig{Enabled: true, MinSpeedKBps: 1_000_000, MaxSpeedKBps: 1_000_000}
		m := simulatedMedia{cfg: cfg}

		keyed := make(chan error, 1)
		go func() { keyed <- m.prepareKeys(t.Context(), "song", []string{"skd://k"}) }()
		synctest.Wait()
		select {
		case <-keyed:
			t.Fatal("the simulated key wait returned at once, want it to pause for the key")
		default:
		}
		time.Sleep(simulatedKeyPause)
		if err := <-keyed; err != nil {
			t.Fatal(err)
		}

		var hooks []string
		err := m.decrypt(t.Context(), decryptRequest{codec: "alac", size: 3}, decryptHooks{
			ready:      func() { hooks = append(hooks, "ready") },
			progress:   func(float64) { hooks = append(hooks, "progress") },
			afterInput: func() { hooks = append(hooks, "afterInput") },
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(hooks) < 3 || hooks[0] != "ready" || hooks[len(hooks)-1] != "afterInput" {
			t.Fatalf("decrypt hooks = %v, want ready first: no key pause inside decrypt", hooks)
		}
	})
}
