//go:build !js

package ui

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"amdl/apps/desktop/internal/store"
	"amdl/apps/desktop/internal/testkit"
	"amdl/apps/desktop/locales"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/jobs"
)

type uiResetNopProcessor struct{}

func (uiResetNopProcessor) ValidateRequest(_ context.Context, raw string) (jobs.ValidationResult, error) {
	if strings.Contains(raw, "/album/") {
		parts := strings.Split(strings.TrimSuffix(raw, "/"), "/")
		id := parts[len(parts)-1]
		return jobs.ValidationResult{
			Type:       "album",
			Storefront: "jp",
			ID:         id,
		}, nil
	}
	return jobs.ValidationResult{}, nil
}

func (uiResetNopProcessor) ProcessJob(context.Context, domain.Job, jobs.Reporter) error {
	return nil
}

// TestPost28RedownloadPreviewAndExecutionParity reproduces the post-v2.8.0
// redownload preview/execution mismatches against real SQLite + jobs.Manager +
// Desktop UI:
//  1. Two completed ALAC tracks where track 2 failed a redownload while its
//     old ALAC file remains on disk, overwrite_existing=false, global=AAC:
//     Queue modal must warn 2 existing files (matching backend Replace=2),
//     Cancel writes 0, and Partial "Missing tracks" queues Replace=0.
//  2. Old record with saved overrides.quality_priority=[ec3, alac] and an
//     extra secondary alac slot under global=[alac, aac] fallback=false:
//     modal must preview Dolby Atmos (not ALAC) and must NOT disable Confirm.
//  3. redl_growth: modal previews 1 existing file (s1 done, s2 failed with no
//     file); another client completes s2 before Confirm (no SSE); Confirm
//     must NOT expand replacement count to 2.
func TestPost28RedownloadPreviewAndExecutionParity(t *testing.T) {
	t.Parallel()
	ui.TakeTurn(t)
	ctx := context.Background()
	now := time.Now().UTC()

	type harness struct {
		dbStore *db.Store
		mgr     *jobs.Manager
		cfg     config.Config
		mu      sync.Mutex
		posts   int
		lastJob *domain.Job
		a       *App
		run     func(func() bool)
	}

	newHarness := func(t *testing.T, cfg config.Config) *harness {
		t.Helper()
		dbStore := dbtest.Open(t)
		mgr := jobs.NewManager(dbStore, events.NewHub(), uiResetNopProcessor{}, 4, slog.New(slog.DiscardHandler))
		h := &harness{dbStore: dbStore, mgr: mgr, cfg: cfg}
		mgr.SetConfig(func() config.Config {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.cfg
		})

		c := testkit.Serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/downloads" {
				var req struct {
					URLs      []string                  `json:"urls"`
					Overrides *config.DownloadOverrides `json:"overrides,omitempty"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				resp := mgr.SubmitBatch(ctx, req.URLs, req.Overrides)
				h.mu.Lock()
				h.posts++
				if len(resp.Results) > 0 && resp.Results[0].Job != nil {
					j := *resp.Results[0].Job
					h.lastJob = &j
				}
				h.mu.Unlock()
				w.WriteHeader(http.StatusAccepted)
				_ = json.NewEncoder(w).Encode(resp)
				return
			}
			rest := strings.TrimPrefix(r.URL.Path, "/api/v1/library/albums/")
			if rest == r.URL.Path {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if r.Method == http.MethodGet && !strings.Contains(rest, "/") {
				id := rest
				alb, err := dbStore.GetAlbum(ctx, id)
				if err != nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				files, err := dbStore.ListFiles(ctx, domain.ResourceAlbum, id)
				if err != nil {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				bySong := map[string][]map[string]any{}
				var order []string
				for _, f := range files {
					if _, ok := bySong[f.SongID]; !ok {
						order = append(order, f.SongID)
					}
					bySong[f.SongID] = append(bySong[f.SongID], map[string]any{
						"slot":             f.Slot,
						"audio_state":      f.AudioState,
						"quality_priority": f.QualityPriority,
						"codec":            f.Codec,
						"quality_label":    f.QualityLabel,
						"bit_depth":        f.BitDepth,
						"sample_rate":      f.SampleRate,
						"bitrate":          f.Bitrate,
						"file_size":        f.FileSize,
						"path":             f.Path,
						"completed_at":     f.CompletedAt,
					})
				}
				tracks := make([]map[string]any, 0, len(order))
				for _, sid := range order {
					tracks = append(tracks, map[string]any{"song_id": sid, "files": bySong[sid]})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id":                alb.ID,
					"pinned_storefront": alb.PinnedStorefront,
					"storefront_read":   alb.StorefrontRead,
					"overrides":         alb.Overrides,
					"tracks":            tracks,
				})
				return
			}
			if r.Method == http.MethodPost && strings.HasSuffix(rest, "/reset") {
				id := strings.TrimSuffix(rest, "/reset")
				var req client.RecordReset
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				h.mu.Lock()
				h.posts++
				h.mu.Unlock()
				res, err := mgr.Reset(ctx, jobs.ResetRequest{
					Kind:         domain.ResourceAlbum,
					ID:           id,
					What:         jobs.ResetWhat(req.What),
					SongIDs:      req.Songs,
					Slot:         req.Slot,
					Codecs:       req.Codecs,
					States:       req.States,
					ReplaceSlots: req.ReplaceSlots,
				})
				if err != nil {
					status := http.StatusInternalServerError
					code := "store_error"
					switch {
					case errors.Is(err, db.ErrQualityPresent):
						status, code = http.StatusConflict, "quality_present"
					case errors.Is(err, db.ErrOverwriteChanged):
						status, code = http.StatusConflict, "overwrite_changed"
					}
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "message": err.Error()}})
					return
				}
				h.mu.Lock()
				if res.Run != nil {
					j := *res.Run
					h.lastJob = &j
				}
				h.mu.Unlock()
				_ = json.NewEncoder(w).Encode(map[string]any{"slots": res.Slots, "job": res.Run})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))

		a, run := threadApp(t, remoteSettings(), c, nil)
		a.Screen = ScreenQueue
		a.Settings.HideSidebar = true
		a.Store.Conn.Phase = client.Live
		a.Store.Loaded = true
		prioAny := make([]any, len(cfg.Download.QualityPriority))
		for i, p := range cfg.Download.QualityPriority {
			prioAny[i] = p
		}
		a.Store.Config.Values = map[string]any{
			"download": map[string]any{
				"quality_priority":   prioAny,
				"codec_alternative":  cfg.Download.CodecAlternative,
				"overwrite_existing": cfg.Download.OverwriteExisting,
			},
		}
		a.Store.ApplySnapshot(client.DownloadList{})
		h.a = a
		h.run = run
		return h
	}

	seedAlbum := func(t *testing.T, s *db.Store, id string, songs []string, overrides *config.DownloadOverrides) {
		t.Helper()
		if _, err := s.AddAlbum(ctx, db.AlbumAdd{
			ID: id, WantedAll: true, Source: domain.SourceManual, Overrides: overrides, Now: now,
		}); err != nil {
			t.Fatal(err)
		}
		tracks := make([]domain.Track, len(songs))
		for i, sid := range songs {
			tracks[i] = domain.Track{SongID: sid, DiscNumber: 1, TrackNumber: i + 1, SongNumber: i + 1, Name: "Track " + sid}
		}
		if err := s.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: id, Name: "Moonlight", ArtistName: "Band", ReleaseTrackCount: len(songs)},
			Tracks:     tracks,
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("failed_old_file_parity", func(t *testing.T) {
		cfg := config.Default()
		cfg.Download.OverwriteExisting = false
		cfg.Download.QualityPriority = []string{"aac", "alac"}
		h := newHarness(t, cfg)
		seedAlbum(t, h.dbStore, "alb-1", []string{"s1", "s2"}, nil)
		k1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1", SongID: "s1", Slot: domain.SlotMain}
		k2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1", SongID: "s2", Slot: domain.SlotMain}
		if err := h.dbStore.MarkFileDone(ctx, k1, db.FileOutcome{Path: "/music/1.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := h.dbStore.MarkFileDone(ctx, k2, db.FileOutcome{Path: "/music/2.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.dbStore.MarkFileFailed(ctx, k2, db.FileFailure{Error: "timeout", RunID: "r0", Now: now.Add(time.Second), GiveUpAfter: 5}); err != nil {
			t.Fatal(err)
		}

		tt := stillTester(h.a.View, 1280, 800)
		defer tt.Close()

		hit := client.SearchHit{Type: "album", ID: "alb-1", Name: "Moonlight", URL: "https://music.apple.com/jp/album/moonlight/alb-1"}
		h.a.downloadAgain(hit)
		h.run(func() bool {
			return h.a.asking != nil && h.a.asking.overwriteSig != nil && h.a.asking.overwriteSig.Peek().Loaded
		})
		tt.Frame()
		wantTwo := locales.DownloadSheetOverwriteMany(2)
		if !tt.HasText(wantTwo) {
			t.Fatalf("Queue redownload modal must warn %q when s2 failed with old file still on disk, got %q", wantTwo, tt.Texts())
		}
		// Cancel writes 0.
		if err := tt.Click(locales.ActionCancel()); err != nil {
			t.Fatalf("cancel: %v", err)
		}
		tt.Frame()
		h.mu.Lock()
		postsAfterCancel := h.posts
		h.mu.Unlock()
		if postsAfterCancel != 0 {
			t.Fatalf("Cancel triggered %d POSTs, want 0", postsAfterCancel)
		}

		// Confirm resets and plans 2 replacements matching preview.
		h.a.downloadAgain(hit)
		h.run(func() bool {
			return h.a.asking != nil && h.a.asking.overwriteSig != nil && h.a.asking.overwriteSig.Peek().Loaded
		})
		tt.Frame()
		if err := tt.Click(locales.ActionDownloadAgain()); err != nil {
			t.Fatalf("confirm redownload: %v", err)
		}
		h.run(func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.lastJob != nil
		})
		h.mu.Lock()
		job := *h.lastJob
		h.mu.Unlock()
		plan, err := h.mgr.PlanRun(ctx, job)
		if err != nil {
			t.Fatalf("PlanRun: %v", err)
		}
		replacements := 0
		for _, sl := range plan.Slots {
			if sl.Replace {
				replacements++
			}
		}
		if replacements != 2 {
			t.Fatalf("actual backend Replace count = %d, want 2 matching preview", replacements)
		}
	})

	t.Run("partial_missing_tracks_keeps_replace_false", func(t *testing.T) {
		cfg := config.Default()
		cfg.Download.OverwriteExisting = false
		cfg.Download.QualityPriority = []string{"aac", "alac"}
		h := newHarness(t, cfg)
		seedAlbum(t, h.dbStore, "alb-partial-miss", []string{"s1", "s2"}, nil)
		k1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-partial-miss", SongID: "s1", Slot: domain.SlotMain}
		k2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-partial-miss", SongID: "s2", Slot: domain.SlotMain}
		if err := h.dbStore.MarkFileDone(ctx, k1, db.FileOutcome{Path: "/music/1.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := h.dbStore.MarkFileDone(ctx, k2, db.FileOutcome{Path: "/music/2.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
			t.Fatal(err)
		}
		if _, err := h.dbStore.MarkFileFailed(ctx, k2, db.FileFailure{Error: "timeout", RunID: "r0", Now: now.Add(time.Second), GiveUpAfter: 5}); err != nil {
			t.Fatal(err)
		}

		tt := stillTester(h.a.View, 1280, 800)
		defer tt.Close()

		hit := client.SearchHit{
			Type: "album", ID: "alb-partial-miss", Name: "Moonlight",
			URL: "https://music.apple.com/jp/album/moonlight/alb-partial-miss",
			Resource: &domain.ResourceMark{
				Kind: domain.ResourceAlbum, ID: "alb-partial-miss",
				State: domain.RecordPartial, TracksDone: 1, TracksWanted: 2, WantedAll: true,
			},
		}
		h.a.download(hit)
		h.run(func() bool {
			return h.a.asking != nil && h.a.asking.open
		})
		tt.Frame()
		// Default selection on MarkPartial is "Missing tracks" (all == 0).
		if err := tt.Click(locales.ActionDownload()); err != nil {
			t.Fatalf("click Download (Missing tracks): %v", err)
		}
		h.run(func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.lastJob != nil
		})
		h.mu.Lock()
		job := *h.lastJob
		h.mu.Unlock()
		plan, err := h.mgr.PlanRun(ctx, job)
		if err != nil {
			t.Fatalf("PlanRun(missing tracks): %v", err)
		}
		if len(plan.Slots) != 1 || plan.Slots[0].SongID != "s2" || plan.Slots[0].Replace {
			t.Fatalf("Missing tracks planned %+v, want 1 slot s2 with Replace=false", plan.Slots)
		}
	})

	t.Run("saved_atmos_overrides_and_secondary_alac", func(t *testing.T) {
		cfg := config.Default()
		cfg.Download.OverwriteExisting = false
		cfg.Download.QualityPriority = []string{"alac", "aac"}
		cfg.Download.CodecAlternative = false
		h := newHarness(t, cfg)

		atmos := []string{"ec3", "alac"}
		seedAlbum(t, h.dbStore, "alb-atmos", []string{"s1"}, &config.DownloadOverrides{QualityPriority: &atmos})
		kMain := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-atmos", SongID: "s1", Slot: domain.SlotMain}
		kSec := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-atmos", SongID: "s1", Slot: "alac"}
		if err := h.dbStore.MarkFileDone(ctx, kMain, db.FileOutcome{Path: "/music/01-ec3.m4a", Codec: "ec3", FileSize: 2000, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := h.dbStore.RequestSlot(ctx, kSec, now); err != nil {
			t.Fatal(err)
		}
		if err := h.dbStore.MarkFileDone(ctx, kSec, db.FileOutcome{Path: "/music/01-alac.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
			t.Fatal(err)
		}

		tt := stillTester(h.a.View, 1280, 800)
		defer tt.Close()

		hit := client.SearchHit{Type: "album", ID: "alb-atmos", Name: "Atmos Album", URL: "https://music.apple.com/jp/album/atmos/alb-atmos"}
		h.a.downloadAgain(hit)
		h.run(func() bool {
			return h.a.asking != nil && h.a.asking.overwriteSig != nil && h.a.asking.overwriteSig.Peek().Loaded
		})
		tt.Frame()
		texts := strings.Join(tt.Texts(), " | ")
		if !strings.Contains(texts, locales.QualityDolbyAtmos()) {
			t.Fatalf("saved Atmos override preview must mention %q, got %q", locales.QualityDolbyAtmos(), texts)
		}
		if strings.Contains(texts, locales.DownloadSheetQualityConflict("ALAC")) {
			t.Fatalf("saved Atmos override with secondary alac falsely triggered conflict: %q", texts)
		}
		if err := tt.Click(locales.ActionDownloadAgain()); err != nil {
			t.Fatalf("Confirm was falsely disabled under saved Atmos override: %v", err)
		}
		h.run(func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.lastJob != nil
		})
	})

	t.Run("redl_growth_blocks_silent_expansion", func(t *testing.T) {
		cfg := config.Default()
		cfg.Download.OverwriteExisting = false
		cfg.Download.QualityPriority = []string{"aac", "alac"}
		h := newHarness(t, cfg)

		seedAlbum(t, h.dbStore, "alb-growth", []string{"s1", "s2"}, nil)
		k1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-growth", SongID: "s1", Slot: domain.SlotMain}
		k2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-growth", SongID: "s2", Slot: domain.SlotMain}
		if err := h.dbStore.MarkFileDone(ctx, k1, db.FileOutcome{Path: "/music/1.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
			t.Fatal(err)
		}
		// s2 failed on first download with NO completed file yet.
		if _, err := h.dbStore.MarkFileFailed(ctx, k2, db.FileFailure{Error: "network", RunID: "r0", Now: now.Add(time.Second), GiveUpAfter: 5}); err != nil {
			t.Fatal(err)
		}

		tt := stillTester(h.a.View, 1280, 800)
		defer tt.Close()

		hit := client.SearchHit{Type: "album", ID: "alb-growth", Name: "Moonlight", URL: "https://music.apple.com/jp/album/moonlight/alb-growth"}
		h.a.downloadAgain(hit)
		h.run(func() bool {
			return h.a.asking != nil && h.a.asking.overwriteSig != nil && h.a.asking.overwriteSig.Peek().Loaded
		})
		tt.Frame()
		wantOne := locales.DownloadSheetOverwriteOne()
		if !tt.HasText(wantOne) {
			t.Fatalf("growth preview want %q, got %q", wantOne, tt.Texts())
		}

		// Simulate another client completing s2 right before user clicks Confirm (no SSE delivered).
		if err := h.dbStore.MarkFileDone(ctx, k2, db.FileOutcome{Path: "/music/newer.m4a", Codec: "alac", FileSize: 3200, Now: now.Add(2 * time.Second)}); err != nil {
			t.Fatal(err)
		}

		if err := tt.Click(locales.ActionDownloadAgain()); err != nil {
			t.Fatalf("click confirm: %v", err)
		}
		h.run(func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.posts == 1
		})
		// Give any response callback a beat to settle.
		h.run(func() bool {
			return h.a.Store.Notice.Text != ""
		})

		h.mu.Lock()
		queued := h.lastJob
		h.mu.Unlock()
		if queued != nil {
			plan, err := h.mgr.PlanRun(ctx, *queued)
			if err != nil {
				t.Fatalf("PlanRun: %v", err)
			}
			replacements := 0
			for _, sl := range plan.Slots {
				if sl.Replace {
					replacements++
				}
			}
			if replacements > 1 {
				t.Fatalf("silent overwrite expansion: displayed 1, accepted %d replacements", replacements)
			}
		}
		if f1, _ := h.dbStore.GetFile(ctx, k1); f1.AudioState != domain.AudioDone {
			t.Fatalf("k1 mutated on rejected growth reset: %+v", f1)
		}
		if f2, _ := h.dbStore.GetFile(ctx, k2); f2.AudioState != domain.AudioDone {
			t.Fatalf("k2 mutated on rejected growth reset: %+v", f2)
		}
	})

	t.Run("redl_growth_plain_control", func(t *testing.T) {
		cfg := config.Default()
		cfg.Download.OverwriteExisting = false
		cfg.Download.QualityPriority = []string{"aac", "alac"}
		h := newHarness(t, cfg)

		seedAlbum(t, h.dbStore, "alb-plain", []string{"s1", "s2"}, nil)
		k1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-plain", SongID: "s1", Slot: domain.SlotMain}
		k2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-plain", SongID: "s2", Slot: domain.SlotMain}
		if err := h.dbStore.MarkFileDone(ctx, k1, db.FileOutcome{Path: "/music/1.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := h.dbStore.MarkFileDone(ctx, k2, db.FileOutcome{Path: "/music/2.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
			t.Fatal(err)
		}

		tt := stillTester(h.a.View, 1280, 800)
		defer tt.Close()

		hit := client.SearchHit{Type: "album", ID: "alb-plain", Name: "Moonlight", URL: "https://music.apple.com/jp/album/moonlight/alb-plain"}
		h.a.downloadAgain(hit)
		h.run(func() bool {
			return h.a.asking != nil && h.a.asking.overwriteSig != nil && h.a.asking.overwriteSig.Peek().Loaded
		})
		tt.Frame()
		if !tt.HasText(locales.DownloadSheetOverwriteMany(2)) {
			t.Fatalf("plain preview = %q, want 2 files", tt.Texts())
		}
		if err := tt.Click(locales.ActionDownloadAgain()); err != nil {
			t.Fatalf("click confirm: %v", err)
		}
		h.run(func() bool {
			h.mu.Lock()
			defer h.mu.Unlock()
			return h.lastJob != nil
		})
		h.mu.Lock()
		job := *h.lastJob
		h.mu.Unlock()
		plan, err := h.mgr.PlanRun(ctx, job)
		if err != nil {
			t.Fatalf("PlanRun: %v", err)
		}
		replacements := 0
		for _, sl := range plan.Slots {
			if sl.Replace {
				replacements++
			}
		}
		if replacements != 2 {
			t.Fatalf("plain control replacement count = %d, want 2", replacements)
		}
	})
}

func TestOverwriteVideoUsesEffectiveRecordQuality(t *testing.T) {
	t.Parallel()
	cfg := config.Default()
	cfg.Download.MusicVideoQuality = "720p"
	cfg.Download.MusicVideoCodec = "h264"
	d := &downloadAsk{hit: client.SearchHit{Type: "music-video"}, mvQuality: cfg.Download.MusicVideoQuality, mvCodec: cfg.Download.MusicVideoCodec}
	for _, v := range []struct{ quality, codec string }{{"1080p", "hevc"}, {"best", ""}, {"4k", "h264"}} {
		overrides := &config.DownloadOverrides{MusicVideoQuality: &v.quality, MusicVideoCodec: &v.codec}
		run, err := overrides.ApplyValidated(cfg)
		if err != nil {
			t.Fatal(err)
		}
		label, codec := formatOverwriteTarget(d, store.OverwriteInfo{Overrides: overrides}, 0)
		want := run.Download.MusicVideoCodec
		if want == "h264" {
			want = "avc"
		}
		if !strings.Contains(label, run.Download.MusicVideoQuality) || codec != want {
			t.Errorf("override %q/%q previews as %q/%q, run uses %q/%q", v.quality, v.codec, label, codec, run.Download.MusicVideoQuality, run.Download.MusicVideoCodec)
		}
	}
}
