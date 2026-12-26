//go:build !js

package store_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"amdl/apps/desktop/internal/store"
	"amdl/internal/client"
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
	"amdl/internal/format"
	"amdl/internal/jobs"
)

type overwriteNopProcessor struct{}

func (overwriteNopProcessor) ValidateRequest(context.Context, string) (jobs.ValidationResult, error) {
	return jobs.ValidationResult{}, nil
}

func (overwriteNopProcessor) ProcessJob(context.Context, domain.Job, jobs.Reporter) error {
	return nil
}

// TestOverwritePreviewMatchesRealSQLiteResetAndSlotCodecs verifies [B1] and [R1]
// end-to-end against real SQLite + jobs.Manager + client.RecordFiles + store:
//  1. Track with main (ALAC) + secondary (aac) slot: unscoped Reset (no slot)
//     previews 2 files and resets exactly 2 slots; main-only override Reset
//     (slot=main, codecs=[ec3, alac]) previews 1 file and resets exactly 1 slot.
//  2. Track with pinned main quality_priority=[aac] under global [alac, aac]:
//     unscoped Reset preserves [aac] in SQLite PlanRun and predicts target [aac]
//     (not global ALAC) with Downgrade=false.
//  3. Track with pinned main quality_priority=[alac] under global [aac, alac]:
//     unscoped Reset predicts [alac] with Downgrade=false (no false downgrade);
//     unpinned main (ALAC) under global [aac, alac] predicts [aac] with Downgrade=true.
func TestOverwritePreviewMatchesRealSQLiteResetAndSlotCodecs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	dbStore := dbtest.Open(t)
	mgr := jobs.NewManager(dbStore, events.NewHub(), overwriteNopProcessor{}, 1, slog.New(slog.DiscardHandler))

	seedAlbum := func(id string, songs []string) {
		t.Helper()
		if _, err := dbStore.AddAlbum(ctx, db.AlbumAdd{
			ID: id, SongIDs: songs, Source: domain.SourceManual, Now: now,
		}); err != nil {
			t.Fatal(err)
		}
		tracks := make([]domain.Track, len(songs))
		for i, sid := range songs {
			tracks[i] = domain.Track{SongID: sid, DiscNumber: 1, TrackNumber: i + 1, Name: "Track " + sid}
		}
		if err := dbStore.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: id, Name: "Album " + id, ArtistName: "Band"},
			Tracks:     tracks,
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Serve real SQLite ListFiles + Manager.Reset over HTTP in the exact wire
	// format used by GET /api/v1/library/albums/{id} and POST .../reset.
	var (
		resetMu      sync.Mutex
		lastResetRes jobs.ResetResult
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/events") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/downloads" {
			_ = json.NewEncoder(w).Encode(client.DownloadList{})
			return
		}
		rest := strings.TrimPrefix(r.URL.Path, "/api/v1/library/albums/")
		if rest == r.URL.Path {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodGet && !strings.Contains(rest, "/") {
			id := rest
			alb, err := dbStore.GetAlbum(ctx, id)
			if err != nil {
				http.Error(w, err.Error(), http.StatusNotFound)
				return
			}
			files, err := dbStore.ListFiles(ctx, domain.ResourceAlbum, id)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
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
				"pinned_storefront": "jp",
				"overrides":         alb.Overrides,
				"tracks":            tracks,
			})
			return
		}
		if r.Method == http.MethodPost && strings.HasSuffix(rest, "/reset") {
			id := strings.TrimSuffix(rest, "/reset")
			var req client.RecordReset
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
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
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			resetMu.Lock()
			lastResetRes = res
			resetMu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"slots": res.Slots, "job": res.Run})
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)

	c, err := client.New(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	var postMu sync.Mutex
	s := store.New(func(fn func()) {
		postMu.Lock()
		defer postMu.Unlock()
		fn()
	}, nil)
	postMu.Lock()
	s.Connect(c)
	postMu.Unlock()
	t.Cleanup(func() {
		postMu.Lock()
		defer postMu.Unlock()
		s.Connect(nil)
	})

	inspect := func(ref domain.ResourceRef, songID string) store.OverwriteInfo {
		t.Helper()
		done := make(chan store.OverwriteInfo, 1)
		postMu.Lock()
		s.InspectOverwriteFresh(ref, songID, true, func(info store.OverwriteInfo) {
			done <- info
		})
		postMu.Unlock()
		select {
		case info := <-done:
			if !info.Loaded || info.Err != "" {
				t.Fatalf("InspectOverwriteFresh(%v) = %+v, want Loaded=true Err=''", ref, info)
			}
			return info
		case <-time.After(5 * time.Second):
			t.Fatalf("InspectOverwriteFresh(%v) timed out", ref)
			return store.OverwriteInfo{}
		}
	}

	// --- Case 1 [B1]: Track with main (ALAC) + secondary (aac) ---
	seedAlbum("alb-dual", []string{"s1"})
	mainKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-dual", SongID: "s1", Slot: domain.SlotMain}
	secKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-dual", SongID: "s1", Slot: "aac"}
	if err := dbStore.MarkFileDone(ctx, mainKey, db.FileOutcome{
		Path: "/music/Band/Dual/01 Track (ALAC).m4a", Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 3000, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := dbStore.RequestSlot(ctx, secKey, now); err != nil {
		t.Fatal(err)
	}
	if err := dbStore.MarkFileDone(ctx, secKey, db.FileOutcome{
		Path: "/music/Band/Dual/01 Track (AAC).m4a", Codec: "aac", Bitrate: 256, FileSize: 900, Now: now,
	}); err != nil {
		t.Fatal(err)
	}

	dualRef := domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-dual"}
	ovDual := inspect(dualRef, "")

	// 1a. Unscoped reset (empty slot, nil codecs) resets BOTH slots -> preview must report 2 files!
	sumAll := store.SummarizeOverwrite(ovDual.Slots, "", "", nil, []string{"alac", "aac"}, true, "")
	if sumAll.Files != 2 {
		t.Fatalf("[B1] unscoped preview Files = %d, want 2 (main + secondary aac)", sumAll.Files)
	}
	if len(sumAll.Samples) != 2 {
		t.Fatalf("[B1] unscoped preview Samples = %v, want both main & secondary paths", sumAll.Samples)
	}
	if !slices.Equal(sumAll.SavedCodecs, []string{"alac", "aac"}) || !slices.Equal(sumAll.TargetCodecs, []string{"alac", "aac"}) || sumAll.Downgrade {
		t.Fatalf("[B1] unscoped summary codecs/downgrade = %+v", sumAll)
	}
	// Execute real Reset through client -> Manager.Reset -> SQLite.
	jobAll, err := c.ResetRecord(ctx, dualRef.Kind, dualRef.ID, client.RecordReset{What: "audio"})
	if err != nil {
		t.Fatalf("ResetRecord unscoped: %v", err)
	}
	resetMu.Lock()
	actualAllSlots := lastResetRes.Slots
	resetMu.Unlock()
	if int64(sumAll.Files) != actualAllSlots {
		t.Fatalf("[B1] preview Files (%d) != actual SQLite reset slots (%d)", sumAll.Files, actualAllSlots)
	}
	// Cancel queued run and re-mark both done for Case 1b.
	if jobAll != nil {
		if err := mgr.Cancel(ctx, jobAll.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := dbStore.MarkFileDone(ctx, mainKey, db.FileOutcome{
		Path: "/music/Band/Dual/01 Track (ALAC).m4a", Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 3000, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := dbStore.MarkFileDone(ctx, secKey, db.FileOutcome{
		Path: "/music/Band/Dual/01 Track (AAC).m4a", Codec: "aac", Bitrate: 256, FileSize: 900, Now: now,
	}); err != nil {
		t.Fatal(err)
	}

	// 1b. Main-only override reset (slot=main, codecs=[ec3, alac]) resets ONLY main (1 slot)!
	ovDual2 := inspect(dualRef, "")
	sumMain := store.SummarizeOverwrite(ovDual2.Slots, "", domain.SlotMain, []string{"ec3", "alac"}, []string{"alac", "aac"}, true, "")
	if sumMain.Files != 1 || !slices.Equal(sumMain.TargetCodecs, []string{"ec3"}) || !sumMain.Downgrade {
		t.Fatalf("[B1] main-only preview = %+v, want Files=1 TargetCodecs=[ec3] Downgrade=true", sumMain)
	}
	if _, err := c.ResetRecord(ctx, dualRef.Kind, dualRef.ID, client.RecordReset{
		What: "audio", Slot: domain.SlotMain, Codecs: []string{"ec3", "alac"},
	}); err != nil {
		t.Fatalf("ResetRecord main-only: %v", err)
	}
	resetMu.Lock()
	actualMainSlots := lastResetRes.Slots
	resetMu.Unlock()
	if int64(sumMain.Files) != actualMainSlots {
		t.Fatalf("[B1] main-only preview Files (%d) != actual SQLite reset slots (%d)", sumMain.Files, actualMainSlots)
	}

	// --- Case 2 [R1]: Pinned slot quality_priority=[aac] under global [alac, aac] ---
	seedAlbum("alb-pinned-aac", []string{"s2"})
	pinAACKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-pinned-aac", SongID: "s2", Slot: domain.SlotMain}
	if _, err := dbStore.ResetFiles(ctx, db.FileReset{
		Kind: domain.ResourceAlbum, ID: "alb-pinned-aac", Slot: domain.SlotMain,
		QualityPriority: []string{"aac"}, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := dbStore.MarkFileDone(ctx, pinAACKey, db.FileOutcome{
		Path: "/music/Band/PinnedAAC/01.m4a", Codec: "aac", Bitrate: 256, FileSize: 800, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	ovPinAAC := inspect(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-pinned-aac"}, "")
	sumPinAAC := store.SummarizeOverwrite(ovPinAAC.Slots, "", "", nil, []string{"alac", "aac"}, true, "")
	if !slices.Equal(sumPinAAC.TargetCodecs, []string{"aac"}) || sumPinAAC.Downgrade {
		t.Fatalf("[R1] pinned [aac] under global [alac, aac] predicted %+v, want TargetCodecs=[aac] Downgrade=false", sumPinAAC)
	}
	// Verify real SQLite Reset with empty codecs keeps QualityPriority=["aac"] in PlanRun!
	pinJob, err := c.ResetRecord(ctx, domain.ResourceAlbum, "alb-pinned-aac", client.RecordReset{What: "audio"})
	if err != nil || pinJob == nil {
		t.Fatalf("ResetRecord pinned-aac = (%+v, %v)", pinJob, err)
	}
	plan, err := mgr.PlanRun(ctx, *pinJob)
	if err != nil {
		t.Fatalf("PlanRun pinned-aac: %v", err)
	}
	if len(plan.Slots) != 1 || !slices.Equal(plan.Slots[0].QualityPriority, []string{"aac"}) {
		t.Fatalf("[R1] SQLite PlanRun slot QualityPriority = %+v, want [aac]", plan.Slots)
	}

	// --- Case 3 [R1]: Pinned [alac] vs Unpinned ALAC under global [aac, alac] ---
	seedAlbum("alb-pinned-alac", []string{"s3"})
	if _, err := dbStore.ResetFiles(ctx, db.FileReset{
		Kind: domain.ResourceAlbum, ID: "alb-pinned-alac", Slot: domain.SlotMain,
		QualityPriority: []string{"alac"}, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := dbStore.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-pinned-alac", SongID: "s3", Slot: domain.SlotMain}, db.FileOutcome{
		Path: "/music/Band/PinnedALAC/01.m4a", Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 3000, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	ovPinALAC := inspect(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-pinned-alac"}, "")
	sumPinALAC := store.SummarizeOverwrite(ovPinALAC.Slots, "", "", nil, []string{"aac", "alac"}, true, "")
	if !slices.Equal(sumPinALAC.TargetCodecs, []string{"alac"}) || sumPinALAC.Downgrade {
		t.Fatalf("[R1] pinned [alac] under global [aac, alac] predicted %+v, want TargetCodecs=[alac] Downgrade=false", sumPinALAC)
	}

	seedAlbum("alb-unpinned-alac", []string{"s4"})
	if err := dbStore.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-unpinned-alac", SongID: "s4", Slot: domain.SlotMain}, db.FileOutcome{
		Path: "/music/Band/UnpinnedALAC/01.m4a", Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 3000, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	ovUnpinALAC := inspect(domain.ResourceRef{Kind: domain.ResourceAlbum, ID: "alb-unpinned-alac"}, "")
	sumUnpinALAC := store.SummarizeOverwrite(ovUnpinALAC.Slots, "", "", nil, []string{"aac", "alac"}, true, "")
	if !slices.Equal(sumUnpinALAC.TargetCodecs, []string{"aac"}) || !sumUnpinALAC.Downgrade {
		t.Fatalf("[R1] unpinned ALAC under global [aac, alac] predicted %+v, want TargetCodecs=[aac] Downgrade=true", sumUnpinALAC)
	}
}

// TestOverwriteSummaryParityWithRealSQLiteResetAndSlotCodecs runs a table-driven
// head-to-head parity matrix comparing store.SummarizeOverwrite against real
// SQLite db.ResetFiles + jobs.Manager.PlanRun + format.PlanSlotCodecs across
// all GPT-Astra R2 counterexamples (aac-classic vs aac, ErrQualityPresent
// override conflict, multi-track atomic abort, and codec_alternative=false).
func TestOverwriteSummaryParityWithRealSQLiteResetAndSlotCodecs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	type slotSeed struct {
		songID string
		slot   string
		codec  string
		prio   []string
		failed bool
	}
	atmosPrio := []string{"ec3", "alac"}
	cases := []struct {
		name              string
		songs             []string
		slots             []slotSeed
		overrides         *config.DownloadOverrides
		songID            string
		resetSlot         string
		overrideCodecs    []string
		globalPrio        []string
		codecAlt          bool
		wantFiles         int
		wantResetConflict bool
		wantSlotConflict  bool
		wantBlocksConfirm bool
		wantMainCodecs    []string
		wantTargets       []string
		wantDowngrade     bool
	}{
		{
			name:  "R2-B1 main=aac-classic + secondary=aac unscoped resets both (2 files)",
			songs: []string{"s1"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "aac-classic"},
				{songID: "s1", slot: "aac", codec: "aac"},
			},
			globalPrio:     []string{"alac", "aac", "aac-classic"},
			codecAlt:       true,
			wantFiles:      2,
			wantMainCodecs: []string{"alac", "aac-classic"},
			wantTargets:    []string{"alac", "aac"},
			wantDowngrade:  false,
		},
		{
			name:  "R2-B1-derived main=alac + secondary=ec3 explicit [ec3,alac,aac] aborts with ErrQualityPresent (0 files)",
			songs: []string{"s1"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "alac"},
				{songID: "s1", slot: "ec3", codec: "ec3"},
			},
			resetSlot:         domain.SlotMain,
			overrideCodecs:    []string{"ec3", "alac", "aac"},
			globalPrio:        []string{"alac", "ec3", "aac"},
			codecAlt:          true,
			wantFiles:         0,
			wantResetConflict: true,
			wantBlocksConfirm: true,
		},
		{
			name:  "R2-B1-derived multi-track album aborts atomically when track 2 conflicts (0 files)",
			songs: []string{"s1", "s2"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "alac"},
				{songID: "s2", slot: domain.SlotMain, codec: "alac"},
				{songID: "s2", slot: "ec3", codec: "ec3"},
			},
			resetSlot:         domain.SlotMain,
			overrideCodecs:    []string{"ec3", "alac"},
			globalPrio:        []string{"alac", "ec3"},
			codecAlt:          true,
			wantFiles:         0,
			wantResetConflict: true,
			wantBlocksConfirm: true,
		},
		{
			name:  "R2-R1 main=alac + secondary=aac global=[aac-classic,alac,aac] fallback=true targets aac-classic with Downgrade=true",
			songs: []string{"s1"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "alac"},
				{songID: "s1", slot: "aac", codec: "aac"},
			},
			globalPrio:     []string{"aac-classic", "alac", "aac"},
			codecAlt:       true,
			wantFiles:      2,
			wantMainCodecs: []string{"aac-classic", "alac"},
			wantTargets:    []string{"aac-classic", "aac"},
			wantDowngrade:  true,
		},
		{
			name:  "R2-R1 main=alac + secondary=aac global=[aac-classic,alac,aac] fallback=false trims fallback list",
			songs: []string{"s1"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "alac"},
				{songID: "s1", slot: "aac", codec: "aac"},
			},
			globalPrio:     []string{"aac-classic", "alac", "aac"},
			codecAlt:       false,
			wantFiles:      2,
			wantMainCodecs: []string{"aac-classic"},
			wantTargets:    []string{"aac-classic", "aac"},
			wantDowngrade:  true,
		},
		{
			name:  "R2-R1 main=alac + secondary=aac global=[aac,alac] fallback=false aborts before DB write with ErrQualityPresent",
			songs: []string{"s1"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "alac"},
				{songID: "s1", slot: "aac", codec: "aac"},
			},
			globalPrio:        []string{"aac", "alac"},
			codecAlt:          false,
			wantFiles:         0,
			wantResetConflict: true,
			wantBlocksConfirm: true,
		},
		{
			name:  "R3 multi-track album aborts atomically before DB write when track 1 hits implicit codec conflict",
			songs: []string{"s1", "s2"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "alac"},
				{songID: "s1", slot: "aac", codec: "aac"},
				{songID: "s2", slot: domain.SlotMain, codec: "alac"},
			},
			globalPrio:        []string{"aac", "alac"},
			codecAlt:          false,
			wantFiles:         0,
			wantResetConflict: true,
			wantBlocksConfirm: true,
		},
		{
			name:  "R3 single-track reset of non-conflicting track 2 succeeds while track 1 has implicit conflict",
			songs: []string{"s1", "s2"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "alac"},
				{songID: "s1", slot: "aac", codec: "aac"},
				{songID: "s2", slot: domain.SlotMain, codec: "alac"},
			},
			songID:         "s2",
			globalPrio:     []string{"aac", "alac"},
			codecAlt:       false,
			wantFiles:      1,
			wantMainCodecs: []string{"aac"},
			wantTargets:    []string{"aac"},
			wantDowngrade:  true,
		},
		{
			name:  "failed redownload with old ALAC file still on disk counts both files and matches Replace=2",
			songs: []string{"s1", "s2"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "alac"},
				{songID: "s2", slot: domain.SlotMain, codec: "alac", failed: true},
			},
			globalPrio:     []string{"aac", "alac"},
			codecAlt:       true,
			wantFiles:      2,
			wantMainCodecs: []string{"aac", "alac"},
			wantTargets:    []string{"aac"},
			wantDowngrade:  true,
		},
		{
			name:  "saved Atmos record override with secondary alac under global ALAC fallback=false predicts ec3 without false conflict",
			songs: []string{"s1"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "ec3"},
				{songID: "s1", slot: "alac", codec: "alac"},
			},
			overrides:      &config.DownloadOverrides{QualityPriority: &atmosPrio},
			globalPrio:     []string{"alac", "aac"},
			codecAlt:       false,
			wantFiles:      2,
			wantMainCodecs: []string{"ec3"},
			wantTargets:    []string{"ec3", "alac"},
			wantDowngrade:  false,
		},
		{
			name:  "R2-R1 main=alac + secondary=aac global=[aac,alac] fallback=true falls through to alac with Downgrade=false",
			songs: []string{"s1"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "alac"},
				{songID: "s1", slot: "aac", codec: "aac"},
			},
			globalPrio:     []string{"aac", "alac"},
			codecAlt:       true,
			wantFiles:      2,
			wantMainCodecs: []string{"alac"},
			wantTargets:    []string{"alac", "aac"},
			wantDowngrade:  false,
		},
		{
			name:  "R2-B1 overlapping main=alac + secondary=alac unscoped skips conflicting secondary (1 file)",
			songs: []string{"s1"},
			slots: []slotSeed{
				{songID: "s1", slot: domain.SlotMain, codec: "alac"},
				{songID: "s1", slot: "alac", codec: "alac"},
			},
			globalPrio:     []string{"alac", "aac"},
			codecAlt:       true,
			wantFiles:      1,
			wantMainCodecs: []string{"aac"},
			wantTargets:    []string{"aac"},
			wantDowngrade:  true,
		},
	}

	for idx, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dbStore := dbtest.Open(t)
			mgr := jobs.NewManager(dbStore, events.NewHub(), overwriteNopProcessor{}, 1, slog.New(slog.DiscardHandler))
			mgrCfg := config.Default()
			mgrCfg.Download.QualityPriority = slices.Clone(tc.globalPrio)
			mgrCfg.Download.CodecAlternative = tc.codecAlt
			mgr.SetConfig(func() config.Config { return mgrCfg })
			albID := fmt.Sprintf("parity-%d", idx)

			if _, err := dbStore.AddAlbum(ctx, db.AlbumAdd{
				ID: albID, SongIDs: tc.songs, Source: domain.SourceManual, Overrides: tc.overrides, Now: now,
			}); err != nil {
				t.Fatal(err)
			}
			tracks := make([]domain.Track, len(tc.songs))
			for i, sid := range tc.songs {
				tracks[i] = domain.Track{SongID: sid, DiscNumber: 1, TrackNumber: i + 1, Name: "Track " + sid}
			}
			if err := dbStore.ApplyAlbumRead(ctx, db.AlbumRead{
				Album: domain.Album{ID: albID, Name: tc.name, ArtistName: "Band"}, Tracks: tracks, Storefront: "jp", Now: now,
			}); err != nil {
				t.Fatal(err)
			}

			for i, sl := range tc.slots {
				key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: albID, SongID: sl.songID, Slot: sl.slot}
				if sl.slot != domain.SlotMain {
					// RequestSlot refuses conflicting secondary when main already holds the same codec,
					// so seed secondary rows via Reset/Request or direct SQL when testing overlap cases.
					if err := dbStore.RequestSlot(ctx, key, now); err != nil {
						if errors.Is(err, db.ErrQualityPresent) {
							// Mark main temporarily with another codec, request secondary, then restore main.
							mainKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: albID, SongID: sl.songID, Slot: domain.SlotMain}
							if err2 := dbStore.MarkFileDone(ctx, mainKey, db.FileOutcome{Path: "/tmp/tmp.m4a", Codec: "ec3", FileSize: 100, Now: now}); err2 != nil {
								t.Fatal(err2)
							}
							if err2 := dbStore.RequestSlot(ctx, key, now); err2 != nil {
								t.Fatal(err2)
							}
							if err2 := dbStore.MarkFileDone(ctx, mainKey, db.FileOutcome{Path: fmt.Sprintf("/music/%s/0-main.m4a", albID), Codec: tc.slots[0].codec, FileSize: 1000, Now: now}); err2 != nil {
								t.Fatal(err2)
							}
						} else {
							t.Fatal(err)
						}
					}
				} else if len(sl.prio) > 0 {
					if _, err := dbStore.ResetFiles(ctx, db.FileReset{
						Kind: domain.ResourceAlbum, ID: albID, SongIDs: []string{sl.songID},
						Slot: domain.SlotMain, QualityPriority: sl.prio, Now: now,
					}); err != nil {
						t.Fatal(err)
					}
				}
				if err := dbStore.MarkFileDone(ctx, key, db.FileOutcome{
					Path: fmt.Sprintf("/music/%s/%d-%s-%s.m4a", albID, i, sl.songID, sl.slot), Codec: sl.codec, FileSize: 1000, Now: now,
				}); err != nil {
					t.Fatal(err)
				}
				if sl.failed {
					if _, err := dbStore.MarkFileFailed(ctx, key, db.FileFailure{
						Error: "transient", RunID: "prev", Now: now.Add(time.Second), GiveUpAfter: 5,
					}); err != nil {
						t.Fatal(err)
					}
				}
			}

			// Build client.RecordFileSlot slice directly from SQLite dbStore.ListFiles.
			dbFiles, err := dbStore.ListFiles(ctx, domain.ResourceAlbum, albID)
			if err != nil {
				t.Fatal(err)
			}
			apiSlots := make([]client.RecordFileSlot, len(dbFiles))
			for i, f := range dbFiles {
				apiSlots[i] = client.RecordFileSlot{
					SongID:          f.SongID,
					Slot:            f.Slot,
					AudioState:      f.AudioState,
					QualityPriority: f.QualityPriority,
					Path:            f.Path,
					Codec:           f.Codec,
					BitDepth:        f.BitDepth,
					SampleRate:      f.SampleRate,
					Bitrate:         f.Bitrate,
					FileSize:        f.FileSize,
					CompletedAt:     f.CompletedAt,
				}
			}

			// Side A: desktop store.SummarizeOverwriteWithOverrides prediction.
			sum := store.SummarizeOverwriteWithOverrides(apiSlots, tc.songID, tc.resetSlot, tc.overrideCodecs, config.DownloadConfig{
				QualityPriority:  tc.globalPrio,
				CodecAlternative: tc.codecAlt,
			}, tc.overrides)

			// Side B: real SQLite jobs.Manager.Reset + PlanRun + format.PlanSlotCodecs.
			var songIDs []string
			if tc.songID != "" {
				songIDs = []string{tc.songID}
			}
			res, resetErr := mgr.Reset(ctx, jobs.ResetRequest{
				Kind:    domain.ResourceAlbum,
				ID:      albID,
				What:    jobs.ResetAudio,
				SongIDs: songIDs,
				Slot:    tc.resetSlot,
				Codecs:  tc.overrideCodecs,
			})

			// 1. Conflict parity: ErrQualityPresent === ResetConflict.
			gotConflict := errors.Is(resetErr, db.ErrQualityPresent)
			if gotConflict != tc.wantResetConflict || sum.ResetConflict != gotConflict {
				t.Fatalf("ResetConflict mismatch: sum.ResetConflict=%v realErr=%v wantConflict=%v", sum.ResetConflict, resetErr, tc.wantResetConflict)
			}
			if sum.BlocksConfirm() != tc.wantBlocksConfirm {
				t.Fatalf("BlocksConfirm() = %v, want %v (sum=%+v)", sum.BlocksConfirm(), tc.wantBlocksConfirm, sum)
			}
			if gotConflict {
				if sum.Files != 0 || res.Slots != 0 {
					t.Fatalf("conflict case must reset 0 files: sum.Files=%d res.Slots=%d", sum.Files, res.Slots)
				}
				return
			}
			if resetErr != nil {
				t.Fatalf("unexpected real Reset error: %v", resetErr)
			}

			// 2. File count parity: sum.Files === res.Slots === tc.wantFiles.
			if sum.Files != tc.wantFiles || int64(sum.Files) != res.Slots {
				t.Fatalf("file count mismatch: sum.Files=%d realResetSlots=%d want=%d", sum.Files, res.Slots, tc.wantFiles)
			}

			// 3. Per-slot codec plan parity against real SQLite PlanRun + PlanSlotCodecs.
			if res.Run == nil {
				t.Fatalf("expected queued run after reset")
			}
			plan, err := mgr.PlanRun(ctx, *res.Run)
			if err != nil {
				t.Fatalf("PlanRun: %v", err)
			}
			if len(plan.Slots) != sum.Files {
				t.Fatalf("PlanRun len(Slots)=%d != sum.Files=%d", len(plan.Slots), sum.Files)
			}
			effCfg := tc.overrides.Apply(mgrCfg)
			realSlotConflict := false
			for _, ps := range plan.Slots {
				if !ps.Replace {
					t.Fatalf("explicit reset slot %s/%s has Replace=false, want true", ps.SongID, ps.Slot)
				}
				realCodecs, perr := format.PlanSlotCodecs(ps.Slot, ps.QualityPriority, effCfg.Download.QualityPriority, effCfg.Download.CodecAlternative, ps.ExcludedCodecs)
				key := ps.SongID + "\x00" + ps.Slot
				if errors.Is(perr, format.ErrSlotQualityConflict) {
					realSlotConflict = true
					if got := sum.PlannedSlotCodecs[key]; got != nil {
						t.Fatalf("slot %s predicted %v when real slotCodecs conflicts", key, got)
					}
					continue
				}
				if perr != nil {
					t.Fatalf("real PlanSlotCodecs(%s): %v", key, perr)
				}
				if !slices.Equal(sum.PlannedSlotCodecs[key], realCodecs) {
					t.Fatalf("slot %s codec plan mismatch: preview=%v real=%v", key, sum.PlannedSlotCodecs[key], realCodecs)
				}
				if ps.Slot == domain.SlotMain && tc.wantMainCodecs != nil && !slices.Equal(realCodecs, tc.wantMainCodecs) {
					t.Fatalf("main slot codecs = %v, want %v", realCodecs, tc.wantMainCodecs)
				}
			}
			if sum.SlotConflict != realSlotConflict || sum.SlotConflict != tc.wantSlotConflict {
				t.Fatalf("SlotConflict mismatch: preview=%v real=%v want=%v", sum.SlotConflict, realSlotConflict, tc.wantSlotConflict)
			}
			if !slices.Equal(sum.TargetCodecs, tc.wantTargets) {
				t.Fatalf("TargetCodecs = %v, want %v", sum.TargetCodecs, tc.wantTargets)
			}
			if sum.Downgrade != tc.wantDowngrade {
				t.Fatalf("Downgrade = %v, want %v", sum.Downgrade, tc.wantDowngrade)
			}
		})
	}
}
