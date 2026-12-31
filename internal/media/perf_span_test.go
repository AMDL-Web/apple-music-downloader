package media

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/limits"
	"amdl/internal/logging"
	"amdl/internal/wrapper"
)

func TestSimulatedTrackPerfSpansDebugGating(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runWithLevel := func(level string) []logging.Entry {
			sys, err := logging.NewTo(config.LoggingConfig{Level: level, Console: false, BufferSize: 128}, io.Discard)
			if err != nil {
				t.Fatalf("logging.NewTo(%s): %v", level, err)
			}
			cfg := simulateConfig(t)
			cfg.Download.QualityPriority = []string{"aac"}
			cfg.Download.CodecAlternative = false
			cfg.Download.EmbedCover = false
			cfg.Download.CheckIntegrity = true
			d := newTestDownloader(withDecryptLimit(&Downloader{cfg: cfg, logger: sys.Logger}, 1)).withConfig(cfg)
			d.logger = sys.Logger

			ctx := logging.NewContext(t.Context(), sys.Logger)
			reporter := &recordingReporter{}
			item := domain.JobItem{ID: "item-perf-1", JobID: "job-perf-1", AdamID: "1558534271"}
			song := applemusic.Song{ID: "1558534271", Name: "Perf Song", ArtistName: "Perf Artist", DurationInMillis: 1000}
			if err := d.processTrack(ctx, domain.Job{ID: item.JobID}, item, song, "jp", applemusic.TypeSong, "", "", 1, reporter); err != nil {
				t.Fatalf("processTrack(%s): %v", level, err)
			}
			return sys.Store.List(logging.Filter{Limit: 128}).Entries
		}

		// Info level must emit zero perf spans or track timings.
		for _, entry := range runWithLevel("info") {
			if entry.Message == "perf span" || entry.Message == "track timings" {
				t.Fatalf("unexpected debug telemetry at info level: %+v", entry)
			}
		}

		// Debug level must emit full track stage spans and enriched track timings.
		stages := map[string]logging.Entry{}
		var timing *logging.Entry
		for i, entry := range runWithLevel("debug") {
			switch entry.Message {
			case "perf span":
				if st, ok := entry.Attributes["stage"].(string); ok {
					stages[st] = entry
				}
			case "track timings":
				cp := entry
				timing = &cp
			}
			_ = i
		}
		for _, want := range []string{"track_resolve", "select_stream", "cdn_download", "decrypt_mux", "verify", "tag", "commit"} {
			entry, ok := stages[want]
			if !ok {
				t.Errorf("missing perf span for stage %q (got %v)", want, stages)
				continue
			}
			if entry.Attributes["job_id"] != "job-perf-1" || entry.Attributes["item_id"] != "item-perf-1" || entry.Attributes["adam_id"] != "1558534271" {
				t.Errorf("stage %q missing correlation IDs: %+v", want, entry.Attributes)
			}
		}
		if timing == nil {
			t.Fatalf("missing track timings debug record")
		}
		if timing.Attributes["title"] != "Perf Song" || timing.Attributes["artist"] != "Perf Artist" {
			t.Fatalf("track timings missing title/artist metadata: %+v", timing.Attributes)
		}
	})
}

func TestEnrichSubstageTimingsCacheHitAndSlowLyricsDiagnostic(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sys, err := logging.NewTo(config.LoggingConfig{Level: "info", Console: false, BufferSize: 128}, io.Discard)
		if err != nil {
			t.Fatalf("logging.NewTo: %v", err)
		}
		coverBytes := []byte("cover-payload-bytes")
		catalog, _ := coverCatalog(func(ctx context.Context, _, _, _ string) ([]byte, error) {
			time.Sleep(150 * time.Millisecond)
			return coverBytes, nil
		})
		const sampleTTML = `<tt xmlns="http://www.w3.org/ns/ttml"><body><div><p begin="00:00:01.000" end="00:00:02.000">Hello</p></div></body></tt>`
		lyricsCalls := 0
		w := fakeDownloaderWrapper{
			lyricsHook: func(ctx context.Context, _ wrapper.LyricsRequestOptions) (string, error) {
				lyricsCalls++
				if lyricsCalls == 1 {
					time.Sleep(3500 * time.Millisecond)
					return sampleTTML, nil
				}
				return sampleTTML, nil
			},
		}

		cfg := config.Default()
		cfg.Download.EmbedCover = true
		cfg.Download.EmbedLyrics = true
		cfg.Download.CoverFormat = "png"
		cfg.Download.CoverSize = "5000x5000"
		cfg.Download.MaxAttempts = 1
		cache := newCoverCacheWithLimit(catalog, 64<<10)
		d := newTestDownloader(&Downloader{cfg: cfg, catalog: catalog, wrapper: w, covers: cache, logger: sys.Logger})
		d.logger = sys.Logger
		ctx := logging.NewContext(t.Context(), sys.Logger)

		runOnce := func(itemID string) trackTimings {
			song := applemusic.Song{
				ID:         "song-1",
				Name:       "Track",
				ArtworkURL: "https://art.test/album.png",
				HasLyrics:  true,
			}
			r := &trackRun{
				d:        d,
				media:    realMedia{d: d},
				job:      domain.Job{ID: "job-enrich"},
				item:     domain.JobItem{ID: itemID, JobID: "job-enrich", AdamID: "song-1"},
				song:     song,
				target:   trackTarget{collectionType: applemusic.TypeAlbum},
				reporter: &recordingReporter{},
			}
			r.startEnrich(ctx)
			if _, _, err := r.awaitEnrich(ctx); err != nil {
				t.Fatalf("awaitEnrich(%s): %v", itemID, err)
			}
			return r.timings
		}

		// Track 1 misses LRU cover cache and hits a slow (>3s) lyrics fetch.
		t1 := runOnce("item-1")
		if t1.coverCacheHit {
			t.Fatalf("track 1 coverCacheHit = true, want false on cold fetch")
		}
		if t1.coverBytes != len(coverBytes) {
			t.Fatalf("track 1 coverBytes = %d, want %d", t1.coverBytes, len(coverBytes))
		}
		if t1.cover < 150*time.Millisecond || t1.lyrics < 3500*time.Millisecond {
			t.Fatalf("track 1 timings = cover:%s lyrics:%s, want >=150ms / >=3500ms", t1.cover, t1.lyrics)
		}

		// Track 2 hits the completed LRU cover entry directly and fast lyrics.
		t2 := runOnce("item-2")
		if !t2.coverCacheHit {
			t.Fatalf("track 2 coverCacheHit = false, want true on warm LRU hit")
		}
		if t2.coverBytes != len(coverBytes) {
			t.Fatalf("track 2 coverBytes = %d, want %d", t2.coverBytes, len(coverBytes))
		}

		// Slow lyrics (>3s) must emit a redacted Debug record in FlightRecorder,
		// while fast lyrics on track 2 must stay quiet.
		entries := sys.Flight.Snapshot(logging.Filter{Query: "lyrics fetch diagnostic"})
		if len(entries) != 1 {
			t.Fatalf("lyrics fetch diagnostic count = %d, want 1", len(entries))
		}
		if entries[0].Attributes["item_id"] != "item-1" || entries[0].Attributes["status"] != string(domain.LyricsFetched) {
			t.Fatalf("unexpected lyrics diagnostic attrs: %+v", entries[0].Attributes)
		}

		// Fast empty-document failure (<3s, err==nil, LyricsFailed) and errors
		// carrying signed URL query strings must both record redacted diagnostics.
		logSlowOrFailedLyrics(sys.Logger, "job-1", "item-empty", "a-empty", false, 50*time.Millisecond, 1, domain.LyricsFailed, nil)
		logSlowOrFailedLyrics(sys.Logger, "job-1", "item-err", "a-err", false, 80*time.Millisecond, 1, domain.LyricsFailed,
			errors.New("Get \"https://amp-api.music.apple.com/v1/catalog/jp/songs/1/lyrics?sig=supersecret&token=abc\": EOF"))
		entries = sys.Flight.Snapshot(logging.Filter{Query: "lyrics fetch diagnostic"})
		if len(entries) != 3 {
			t.Fatalf("lyrics fetch diagnostic count = %d, want 3", len(entries))
		}
		errText, _ := entries[2].Attributes["err"].(string)
		if strings.Contains(errText, "supersecret") || strings.Contains(errText, "token=abc") {
			t.Fatalf("lyrics diagnostic leaked URL query secret: %q", errText)
		}
	})
}

func TestTransferTimingsExcludeBothPermitWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newTestDownloader(&Downloader{cfg: simulateConfig(t),
			inFlightLimit: limits.NewSemaphore(1), downloadLimit: limits.NewSemaphore(1)})
		freeInFlight := takePermit(t, d.inFlightLimit)
		freeDownload := takePermit(t, d.downloadLimit)
		time.AfterFunc(200*time.Millisecond, freeInFlight)
		time.AfterFunc(500*time.Millisecond, freeDownload)
		var timing trackTimings
		m, err := d.downloadSelectedEnhancedMediaWithBackend(t.Context(), slowProgressBackend{},
			selectedDownloadMedia{timings: &timing}, "alac", "job", "out", &keyPrefetch{}, noStage, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer m.release()
		if timing.waitInFlight != 200*time.Millisecond || timing.waitDownload != 300*time.Millisecond || timing.cdnDownload != 5900*time.Millisecond {
			t.Fatalf("wait inflight=%v download=%v transfer=%v", timing.waitInFlight, timing.waitDownload, timing.cdnDownload)
		}
	})
}
