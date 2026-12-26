//go:build !js

package store_test

import (
	"context"
	"encoding/json"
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
	"amdl/internal/db"
	"amdl/internal/db/dbtest"
	"amdl/internal/domain"
	"amdl/internal/events"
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
				})
			}
			tracks := make([]map[string]any, 0, len(order))
			for _, sid := range order {
				tracks = append(tracks, map[string]any{"song_id": sid, "files": bySong[sid]})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"pinned_storefront": "jp",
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
				Kind:    domain.ResourceAlbum,
				ID:      id,
				What:    jobs.ResetWhat(req.What),
				SongIDs: req.Songs,
				Slot:    req.Slot,
				Codecs:  req.Codecs,
				States:  req.States,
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
	sumAll := store.SummarizeOverwrite(ovDual.Slots, "", "", nil, []string{"alac", "aac"}, "")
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
	sumMain := store.SummarizeOverwrite(ovDual2.Slots, "", domain.SlotMain, []string{"ec3", "alac"}, []string{"alac", "aac"}, "")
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
	sumPinAAC := store.SummarizeOverwrite(ovPinAAC.Slots, "", "", nil, []string{"alac", "aac"}, "")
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
	sumPinALAC := store.SummarizeOverwrite(ovPinALAC.Slots, "", "", nil, []string{"aac", "alac"}, "")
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
	sumUnpinALAC := store.SummarizeOverwrite(ovUnpinALAC.Slots, "", "", nil, []string{"aac", "alac"}, "")
	if !slices.Equal(sumUnpinALAC.TargetCodecs, []string{"aac"}) || !sumUnpinALAC.Downgrade {
		t.Fatalf("[R1] unpinned ALAC under global [aac, alac] predicted %+v, want TargetCodecs=[aac] Downgrade=true", sumUnpinALAC)
	}
}
