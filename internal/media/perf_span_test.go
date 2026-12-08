package media

import (
	"io"
	"testing"
	"testing/synctest"

	"amdl/internal/applemusic"
	"amdl/internal/config"
	"amdl/internal/domain"
	"amdl/internal/logging"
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
			cfg.Download.QualityPriority = []string{"aac-lc"}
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
		for _, want := range []string{"track_resolve", "select_stream", "cdn_download", "prepare_keys", "decrypt_mux", "verify", "tag", "commit"} {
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
