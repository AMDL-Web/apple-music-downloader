package db

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/domain"
)

func TestDoneFileFenceSkipsResetAndStillMarksCurrentSlots(t *testing.T) {
	t.Parallel()
	s, ctx, stamp := openStore(t), t.Context(), now()
	_, err := s.AddAlbum(ctx, AlbumAdd{ID: "a", SongIDs: []string{"1", "2"}, Source: domain.SourceManual, Now: stamp})
	must(t, err)
	for _, id := range []string{"1", "2"} {
		must(t, s.MarkFileDone(ctx, mainSlot(domain.ResourceAlbum, "a", id), FileOutcome{
			Path: "/music/" + id + ".m4a", Codec: "alac", FileSize: 42, Now: stamp,
		}))
	}
	files, err := s.DoneFiles(ctx, "", "")
	must(t, err)
	first := files[0]
	if first.StoredPath != "1.m4a" || first.CompletedAt != formatTime(stamp) {
		t.Fatalf("lost raw snapshot: %+v", first)
	}
	// A concurrent sidecar-only lyrics refresh advances updated_at without
	// replacing the audio file; UpdateFileSize on the untouched slot ("2")
	// must still land instead of leaving a stale M4A byte size behind.
	second := files[1]
	must(t, s.SetFileLyricsState(ctx, second.Key, domain.LyricsFetched, stamp.Add(10*time.Second)))
	must(t, s.UpdateFileSize(ctx, second, 1024, stamp.Add(20*time.Second)))
	if f2, err := s.GetFile(ctx, second.Key); err != nil || f2.FileSize != 1024 {
		t.Fatalf("UpdateFileSize after SetFileLyricsState: file=%+v, err=%v", f2, err)
	}
	// Same path and timestamp; only the audio state invalidates the snapshot.
	_, err = s.ResetFiles(ctx, FileReset{Kind: domain.ResourceAlbum, ID: "a", SongIDs: []string{"1"}, Now: stamp})
	must(t, err)
	later := stamp.Add(time.Minute)
	must(t, s.UpdateFileSize(ctx, first, 123, later))
	if ok, err := s.UpdateFileMigrated(ctx, first, "/music/2.m4a", "flac", 123, later); ok || err != nil {
		t.Fatalf("stale migration to occupied destination: %v, %v", ok, err)
	}
	changed, err := s.MarkFilesMissing(ctx, files, later)
	must(t, err)
	a, err := s.GetAlbum(ctx, "a")
	must(t, err)
	f, err := s.GetFile(ctx, first.Key)
	must(t, err)
	if len(changed) != 1 || a.TracksMissing != 1 || f.AudioState != domain.AudioPending || f.FileSize != 42 || f.Path != first.StoredPath {
		t.Fatalf("mixed batch: changed=%v, rollup=%+v, reset slot=%+v", changed, a.Rollup, f)
	}
	must(t, s.MarkFileDone(ctx, first.Key, FileOutcome{Path: first.Path, Now: later}))
	if ok, err := s.MarkFileMissing(ctx, first.Key, stamp); ok || err != nil {
		t.Fatalf("single mark predating replacement: %v, %v", ok, err)
	}
	assertRollupsConsistent(t, s)
}

func TestFLACMainSlotSatisfiesALACAndUpdateFileMigrated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC)

	musicDir := filepath.Join(t.TempDir(), "music")
	store, err := OpenWith(filepath.Join(t.TempDir(), "amdl.db"), Options{DownloadsDir: musicDir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	if _, err := store.AddAlbum(ctx, AlbumAdd{ID: "alb1", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatalf("AddAlbum: %v", err)
	}
	if err := store.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "alb1", Name: "Blonde", ArtistName: "Frank Ocean"},
		Tracks: []domain.Track{
			{SongID: "s1", Name: "Nikes", TrackNumber: 1, SongNumber: 1, Wanted: true, Availability: domain.Available},
		},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatalf("ApplyAlbumRead: %v", err)
	}

	alacPath := filepath.Join(musicDir, "library", "Frank Ocean", "Blonde", "01. Nikes.m4a")
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain}
	if err := store.ClaimPath(ctx, key, alacPath, "run1", now); err != nil {
		t.Fatalf("ClaimPath: %v", err)
	}
	if err := store.MarkFileDone(ctx, key, FileOutcome{
		Path:       alacPath,
		Codec:      "alac",
		BitDepth:   24,
		SampleRate: 96000,
		FileSize:   40000000,
		RunID:      "run1",
		Now:        now,
	}); err != nil {
		t.Fatalf("MarkFileDone: %v", err)
	}

	// Migrate slot to .flac and verify DB state + DoneFiles.
	flacPath := filepath.Join(musicDir, "library", "Frank Ocean", "Blonde", "01. Nikes.flac")
	before, err := store.DoneFiles(ctx, domain.ResourceAlbum, "alb1")
	must(t, err)
	if ok, err := store.UpdateFileMigrated(ctx, before[0], flacPath, "flac", 36000000, now.Add(time.Minute)); err != nil || !ok {
		t.Fatalf("UpdateFileMigrated: %v, %v", ok, err)
	}
	doneFiles, err := store.DoneFiles(ctx, domain.ResourceAlbum, "alb1")
	if err != nil || len(doneFiles) != 1 {
		t.Fatalf("DoneFiles = %+v, %v", doneFiles, err)
	}
	if doneFiles[0].Path != flacPath {
		t.Fatalf("DoneFiles[0].Path = %q, want %q", doneFiles[0].Path, flacPath)
	}

	// Requesting extra quality "alac" when main slot is already "flac" must
	// return ErrQualityPresent instead of duplicating lossless audio.
	alacExtra := key
	alacExtra.Slot = "alac"
	if err := store.RequestSlot(ctx, alacExtra, now.Add(2*time.Minute)); !errors.Is(err, ErrQualityPresent) {
		t.Fatalf("RequestSlot(alac) on flac main = %v, want ErrQualityPresent", err)
	}
	// Requesting a different codec ("ec3") still succeeds.
	ec3Extra := key
	ec3Extra.Slot = "ec3"
	if err := store.RequestSlot(ctx, ec3Extra, now.Add(2*time.Minute)); err != nil {
		t.Fatalf("RequestSlot(ec3) on flac main = %v, want nil", err)
	}

	// Cross-extension Reset: ClaimPath targeting .m4a on an already-completed
	// .flac slot must preserve the completed .flac path in SQLite until
	// MarkFileDone commits, so a failed/cancelled Reset never loses the old path.
	if err := store.ClaimPath(ctx, key, alacPath, "run2", now.Add(3*time.Minute)); err != nil {
		t.Fatalf("ClaimPath cross-ext reset: %v", err)
	}
	var curPath string
	if err := store.db.QueryRowContext(ctx, `SELECT path FROM files WHERE owner_id = 'alb1' AND song_id = 's1' AND slot = 'main'`).Scan(&curPath); err != nil {
		t.Fatal(err)
	}
	if want := filepath.FromSlash("library/Frank Ocean/Blonde/01. Nikes.flac"); curPath != want {
		t.Fatalf("ClaimPath overwrote completed path early: got %q, want %q preserved", curPath, want)
	}
}

func TestUpdateFileMigratedAndSizeSyncRunItems(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stamp := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)

	musicDir := filepath.Join(t.TempDir(), "music")
	store, err := OpenWith(filepath.Join(t.TempDir(), "amdl.db"), Options{DownloadsDir: musicDir})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	if _, err := store.AddAlbum(ctx, AlbumAdd{ID: "alb1", WantedAll: true, Source: domain.SourceManual, Now: stamp}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, AlbumRead{
		Album: domain.Album{ID: "alb1", Name: "SCIENCE FICTION", ArtistName: "Hikaru Utada"},
		Tracks: []domain.Track{
			{SongID: "s1", Name: "One Last Kiss", TrackNumber: 4, SongNumber: 4, Wanted: true, Availability: domain.Available},
		},
		Storefront: "jp",
		Now:        stamp,
	}); err != nil {
		t.Fatal(err)
	}

	alacPath := filepath.Join(musicDir, "library", "Hikaru Utada", "SCIENCE FICTION", "04. One Last Kiss.m4a")
	flacPath := filepath.Join(musicDir, "library", "Hikaru Utada", "SCIENCE FICTION", "04. One Last Kiss.flac")
	if err := store.CreateJob(ctx, domain.Job{
		ID:           "job_mig",
		Input:        "album|jp|alb1",
		Type:         "album",
		Status:       domain.JobCompleted,
		ResourceKind: domain.ResourceAlbum,
		ResourceID:   "alb1",
		CreatedAt:    stamp,
		UpdatedAt:    stamp,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateItem(ctx, domain.JobItem{
		ID:         "item_s1",
		JobID:      "job_mig",
		AdamID:     "s1",
		Kind:       "song",
		Index:      1,
		Title:      "One Last Kiss",
		Status:     domain.ItemCompleted,
		Codec:      "alac",
		BitDepth:   24,
		SampleRate: 96000,
		FileSize:   88549633,
		OutputPath: alacPath,
		Slot:       domain.SlotMain,
		OwnerKind:  domain.ResourceAlbum,
		OwnerID:    "alb1",
		CreatedAt:  stamp,
		UpdatedAt:  stamp,
	}); err != nil {
		t.Fatal(err)
	}
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain}
	if err := store.MarkFileDone(ctx, key, FileOutcome{
		Path:       alacPath,
		Codec:      "alac",
		BitDepth:   24,
		SampleRate: 96000,
		FileSize:   88549633,
		RunID:      "job_mig",
		Now:        stamp,
	}); err != nil {
		t.Fatal(err)
	}

	// UpdateFileSize syncs run_items.file_size as well.
	doneBefore, err := store.DoneFiles(ctx, domain.ResourceAlbum, "alb1")
	must(t, err)
	must(t, store.UpdateFileSize(ctx, doneBefore[0], 88000000, stamp.Add(30*time.Second)))
	items, err := store.ListItems(ctx, "job_mig")
	must(t, err)
	if len(items) != 1 || items[0].FileSize != 88000000 {
		t.Fatalf("after UpdateFileSize run_items = %+v, want file_size=88000000", items)
	}

	// UpdateFileMigrated syncs run_items codec, file_size, and output_path atomically.
	doneBefore, err = store.DoneFiles(ctx, domain.ResourceAlbum, "alb1")
	must(t, err)
	ok, err := store.UpdateFileMigrated(ctx, doneBefore[0], flacPath, "flac", 77892189, stamp.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("UpdateFileMigrated = (%v, %v)", ok, err)
	}
	items, err = store.ListItems(ctx, "job_mig")
	must(t, err)
	if len(items) != 1 {
		t.Fatalf("run_items len = %d", len(items))
	}
	if items[0].Codec != "flac" || items[0].FileSize != 77892189 || items[0].OutputPath != flacPath {
		t.Fatalf("run_items not synced after UpdateFileMigrated: got codec=%q size=%d path=%q, want flac / 77892189 / %q",
			items[0].Codec, items[0].FileSize, items[0].OutputPath, flacPath)
	}
}

func TestResetFilesRejectsMainSlotCollidingWithSecondarySlot(t *testing.T) {
	t.Parallel()
	s, ctx, stamp := openStore(t), t.Context(), now()
	_, err := s.AddAlbum(ctx, AlbumAdd{ID: "alb1", SongIDs: []string{"s1", "s2"}, Source: domain.SourceManual, Now: stamp})
	must(t, err)
	for _, song := range []string{"s1", "s2"} {
		must(t, s.MarkFileDone(ctx, mainSlot(domain.ResourceAlbum, "alb1", song), FileOutcome{
			Path: "/music/" + song + ".m4a", Codec: "alac", FileSize: 1000, Now: stamp,
		}))
	}
	// s1 has an extra "aac" slot (done) and an unavailable "ec3" slot.
	aacSlot := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: "aac"}
	must(t, s.RequestSlot(ctx, aacSlot, stamp))
	must(t, s.MarkFileDone(ctx, aacSlot, FileOutcome{Path: "/music/s1 [AAC].m4a", Codec: "aac", FileSize: 500, Now: stamp}))
	ec3Slot := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: "ec3"}
	must(t, s.RequestSlot(ctx, ec3Slot, stamp))
	must(t, s.MarkFileUnavailable(ctx, ec3Slot, "run1", stamp))

	// Resetting main slot to ["aac"] must fail with ErrQualityPresent and keep main done.
	n, err := s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb1", SongIDs: []string{"s1"},
		Slot: domain.SlotMain, QualityPriority: []string{"aac"}, Now: stamp.Add(time.Minute),
	})
	if !errors.Is(err, ErrQualityPresent) || n != 0 {
		t.Fatalf("ResetFiles(main -> aac) = (%d, %v), want (0, ErrQualityPresent)", n, err)
	}
	mainAfter, err := s.GetFile(ctx, mainSlot(domain.ResourceAlbum, "alb1", "s1"))
	must(t, err)
	if mainAfter.AudioState != domain.AudioDone || mainAfter.Codec != "alac" {
		t.Fatalf("main slot mutated after rejected reset: %+v", mainAfter)
	}

	// Resetting main slot to ["ec3"] is allowed because the ec3 slot is unavailable.
	n, err = s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb1", SongIDs: []string{"s1"},
		Slot: domain.SlotMain, QualityPriority: []string{"ec3"}, Now: stamp.Add(2 * time.Minute),
	})
	if err != nil || n != 1 {
		t.Fatalf("ResetFiles(main -> unavailable ec3) = (%d, %v), want (1, nil)", n, err)
	}

	// Resetting main slot to ["alac", "aac"] is allowed because primary codec ("alac") does not collide with "aac".
	n, err = s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb1", SongIDs: []string{"s1"},
		Slot: domain.SlotMain, QualityPriority: []string{"alac", "aac"}, Now: stamp.Add(3 * time.Minute),
	})
	if err != nil || n != 1 {
		t.Fatalf("ResetFiles(main -> [alac, aac]) = (%d, %v), want (1, nil)", n, err)
	}

	// Resetting s2 (which has no secondary slot) to ["aac"] succeeds.
	n, err = s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb1", SongIDs: []string{"s2"},
		Slot: domain.SlotMain, QualityPriority: []string{"aac"}, Now: stamp.Add(4 * time.Minute),
	})
	if err != nil || n != 1 {
		t.Fatalf("ResetFiles(s2 main -> aac) = (%d, %v), want (1, nil)", n, err)
	}

	// Item 5 (R4 residual): Once secondary slot "ec3" is unavailable and main
	// is changed to "ec3", reactivating secondary slot "ec3" (either explicitly
	// via Slot:"ec3" or implicitly via Slot:"") must be refused with ErrQualityPresent,
	// both while main is pending targeting "ec3" and after main finishes as "ec3".
	if _, err := s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb1", SongIDs: []string{"s1"},
		Slot: domain.SlotMain, QualityPriority: []string{"ec3"}, Now: stamp.Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("reset s1 main -> ec3: %v", err)
	}
	if _, err := s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb1", SongIDs: []string{"s1"},
		Slot: "ec3", Now: stamp.Add(6 * time.Minute),
	}); !errors.Is(err, ErrQualityPresent) {
		t.Fatalf("ResetFiles(reactivate ec3 while main targets ec3) = %v, want ErrQualityPresent", err)
	}
	// Mark s1 main done as "ec3", then try reactivating secondary "ec3" directly AND via Slot:"".
	if err := s.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain},
		FileOutcome{Path: "/music/01-ec3.m4a", Codec: "ec3", FileSize: 500, Now: stamp.Add(7 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb1", SongIDs: []string{"s1"},
		Slot: "ec3", Now: stamp.Add(8 * time.Minute),
	}); !errors.Is(err, ErrQualityPresent) {
		t.Fatalf("ResetFiles(reactivate ec3 while main holds done ec3) = %v, want ErrQualityPresent", err)
	}
	if _, err := s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb1", SongIDs: []string{"s1"},
		States: []domain.AudioState{domain.AudioUnavailable}, Now: stamp.Add(9 * time.Minute),
	}); !errors.Is(err, ErrQualityPresent) {
		t.Fatalf("ResetFiles(all-slots unavailable reactivation conflicting with main ec3) = %v, want ErrQualityPresent", err)
	}
}

func TestResetFilesJointUnavailableRefusesActivatingConflictingMainAndSecondary(t *testing.T) {
	t.Parallel()
	s, ctx, stamp := openStore(t), t.Context(), now()
	_, err := s.AddAlbum(ctx, AlbumAdd{ID: "alb_joint_ec3", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: stamp})
	must(t, err)
	// Seed main as done first (so RequestSlots can create secondary ec3), mark
	// secondary ec3 unavailable, retarget main to ec3, then mark main unavailable too.
	must(t, s.MarkFileDone(ctx, mainSlot(domain.ResourceAlbum, "alb_joint_ec3", "s1"), FileOutcome{
		Path: "/music/s1.m4a", Codec: "alac", FileSize: 1000, Now: stamp,
	}))
	must(t, s.RequestSlots(ctx, domain.ResourceAlbum, "alb_joint_ec3", []string{"s1"}, "ec3", stamp))
	must(t, s.MarkFileUnavailable(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb_joint_ec3", SongID: "s1", Slot: "ec3",
	}, "run1", stamp.Add(time.Minute)))
	if _, err := s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb_joint_ec3", SongIDs: []string{"s1"},
		Slot: domain.SlotMain, QualityPriority: []string{"ec3"}, Now: stamp.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("set main priority to ec3: %v", err)
	}
	must(t, s.MarkFileUnavailable(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb_joint_ec3", SongID: "s1", Slot: domain.SlotMain,
	}, "run2", stamp.Add(3*time.Minute)))

	// Joint reset of all unavailable slots must NOT activate both main(ec3) and secondary(ec3).
	n, err := s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb_joint_ec3", SongIDs: []string{"s1"},
		States: []domain.AudioState{domain.AudioUnavailable}, Now: stamp.Add(4 * time.Minute),
	})
	if !errors.Is(err, ErrQualityPresent) || n != 0 {
		t.Fatalf("joint ResetFiles(both unavailable, main->ec3 + sec ec3) = (%d, %v), want (0, ErrQualityPresent)", n, err)
	}

	// With SkipConflictingSecondary=true, only main is activated while the
	// conflicting secondary ec3 slot stays unavailable (never both active).
	n, err = s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb_joint_ec3", SongIDs: []string{"s1"},
		States:                   []domain.AudioState{domain.AudioUnavailable},
		SkipConflictingSecondary: true,
		Now:                      stamp.Add(5 * time.Minute),
	})
	if err != nil || n != 1 {
		t.Fatalf("joint ResetFiles(SkipConflictingSecondary=true) = (%d, %v), want (1, nil)", n, err)
	}
	files, err := s.ListFiles(ctx, domain.ResourceAlbum, "alb_joint_ec3")
	must(t, err)
	gotStates := map[string]domain.AudioState{}
	for _, f := range files {
		gotStates[f.Slot] = f.AudioState
	}
	if gotStates[domain.SlotMain] != domain.AudioPending || gotStates["ec3"] != domain.AudioUnavailable {
		t.Fatalf("slot states after deduplicated joint reset = %+v, want main=pending ec3=unavailable", gotStates)
	}
}

// R4 R4 counterexample: When main has QualityPriority ["ec3", "alac"] but fell
// back and finished on disk as "alac", a secondary "ec3" slot in given_up does
// NOT conflict with main's actual done codec ("alac"). ResetAll must reset both
// main and secondary "ec3" so "ec3" is retried instead of being skipped forever.
func TestResetAllWithFallbackMainDoneALACStillResetsGivenUpSecondaryEC3(t *testing.T) {
	t.Parallel()
	s, ctx, stamp := openStore(t), t.Context(), now()
	_, err := s.AddAlbum(ctx, AlbumAdd{ID: "alb_fb_ec3", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: stamp})
	must(t, err)
	// Configure main quality_priority = ["ec3", "alac"], then complete main with fallback codec "alac".
	if _, err := s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb_fb_ec3", SongIDs: []string{"s1"},
		Slot: domain.SlotMain, QualityPriority: []string{"ec3", "alac"}, Now: stamp,
	}); err != nil {
		t.Fatalf("set main priority [ec3 alac]: %v", err)
	}
	must(t, s.MarkFileDone(ctx, mainSlot(domain.ResourceAlbum, "alb_fb_ec3", "s1"), FileOutcome{
		Path: "/music/s1-alac.m4a", Codec: "alac", FileSize: 1000, Now: stamp.Add(time.Minute),
	}))
	// Add secondary ec3 slot and exhaust it to given_up.
	must(t, s.RequestSlots(ctx, domain.ResourceAlbum, "alb_fb_ec3", []string{"s1"}, "ec3", stamp.Add(2*time.Minute)))
	if _, err := s.MarkFileFailed(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb_fb_ec3", SongID: "s1", Slot: "ec3",
	}, FileFailure{Error: "transient ec3 error", RunID: "run1", GiveUpAfter: 1, Now: stamp.Add(3 * time.Minute)}); err != nil {
		t.Fatalf("MarkFileFailed(ec3 given_up): %v", err)
	}

	// ResetAll (Slot:"", States:nil, QualityPriority:nil, SkipConflictingSecondary:true)
	// must NOT skip secondary ec3 because main actually holds "alac".
	n, err := s.ResetFiles(ctx, FileReset{
		Kind:                     domain.ResourceAlbum,
		ID:                       "alb_fb_ec3",
		SkipConflictingSecondary: true,
		Now:                      stamp.Add(4 * time.Minute),
	})
	if err != nil || n != 2 {
		t.Fatalf("ResetAll on fallback main(done alac) + secondary ec3(given_up) = (%d, %v), want (2, nil)", n, err)
	}
	files, err := s.ListFiles(ctx, domain.ResourceAlbum, "alb_fb_ec3")
	must(t, err)
	gotStates := map[string]domain.AudioState{}
	for _, f := range files {
		gotStates[f.Slot] = f.AudioState
	}
	if gotStates[domain.SlotMain] != domain.AudioPending || gotStates["ec3"] != domain.AudioPending {
		t.Fatalf("slot states after ResetAll = %+v, want main=pending ec3=pending", gotStates)
	}
}

// R5 counterexample: When main has QualityPriority ["ec3", "alac"], fell back
// to ALAC, secondary EC3 is done, and main's file goes missing on disk,
// ResetFiles(AudioMissing) and a subsequent retry after transient failure must
// NOT falsely return ErrQualityPresent.
func TestResetMissingFallbackMainWithDoneSecondaryEC3(t *testing.T) {
	t.Parallel()
	s, ctx, stamp := openStore(t), t.Context(), now()
	_, err := s.AddAlbum(ctx, AlbumAdd{ID: "alb_fb_miss", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: stamp})
	must(t, err)
	if _, err := s.ResetFiles(ctx, FileReset{
		Kind: domain.ResourceAlbum, ID: "alb_fb_miss", SongIDs: []string{"s1"},
		Slot: domain.SlotMain, QualityPriority: []string{"ec3", "alac"}, Now: stamp,
	}); err != nil {
		t.Fatalf("set main priority [ec3 alac]: %v", err)
	}
	must(t, s.MarkFileDone(ctx, mainSlot(domain.ResourceAlbum, "alb_fb_miss", "s1"), FileOutcome{
		Path: "/music/s1-alac.m4a", Codec: "alac", FileSize: 1000, Now: stamp.Add(time.Minute),
	}))
	must(t, s.RequestSlots(ctx, domain.ResourceAlbum, "alb_fb_miss", []string{"s1"}, "ec3", stamp.Add(2*time.Minute)))
	must(t, s.MarkFileDone(ctx, domain.FileKey{
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb_fb_miss", SongID: "s1", Slot: "ec3",
	}, FileOutcome{
		Path: "/music/s1-ec3.m4a", Codec: "ec3", FileSize: 900, Now: stamp.Add(3 * time.Minute),
	}))

	// Main file disappears on disk -> AudioMissing.
	if ok, err := s.MarkFileMissing(ctx, mainSlot(domain.ResourceAlbum, "alb_fb_miss", "s1"), stamp.Add(4*time.Minute)); !ok || err != nil {
		t.Fatalf("MarkFileMissing(main) = (%v, %v), want (true, nil)", ok, err)
	}

	// Resetting AudioMissing (both main-only and joint) must succeed with n=1, err=nil.
	n, err := s.ResetFiles(ctx, FileReset{
		Kind:   domain.ResourceAlbum,
		ID:     "alb_fb_miss",
		States: []domain.AudioState{domain.AudioMissing},
		Now:    stamp.Add(5 * time.Minute),
	})
	if err != nil || n != 1 {
		t.Fatalf("ResetFiles(AudioMissing) on fallback main(alac) + done sec(ec3) = (%d, %v), want (1, nil)", n, err)
	}

	// If the redownload transiently fails (AudioFailed), retrying must also succeed.
	if _, err := s.MarkFileFailed(ctx, mainSlot(domain.ResourceAlbum, "alb_fb_miss", "s1"), FileFailure{
		Error: "transient network error", RunID: "run-retry", GiveUpAfter: 3, Now: stamp.Add(6 * time.Minute),
	}); err != nil {
		t.Fatalf("MarkFileFailed(main): %v", err)
	}
	n, err = s.ResetFiles(ctx, FileReset{
		Kind:   domain.ResourceAlbum,
		ID:     "alb_fb_miss",
		States: []domain.AudioState{domain.AudioFailed, domain.AudioGivenUp},
		Now:    stamp.Add(7 * time.Minute),
	})
	if err != nil || n != 1 {
		t.Fatalf("ResetFiles(AudioFailed) on fallback main(alac) + done sec(ec3) = (%d, %v), want (1, nil)", n, err)
	}
}

// N1 regression: FilesVersion tracks external mutations separately from upgrade
// writes in O(1) memory and persists monotonically across Store reopens.
func TestStoreFilesVersionDistinguishesExternalAndUpgradeWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	stamp := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	dbPath := filepath.Join(t.TempDir(), "amdl.db")
	musicDir := filepath.Join(t.TempDir(), "music")

	store, err := OpenWith(dbPath, Options{DownloadsDir: musicDir})
	if err != nil {
		t.Fatal(err)
	}
	ext0, upg0 := store.FilesVersion()
	if ext0 != 0 || upg0 != 0 {
		t.Fatalf("initial FilesVersion = (%d, %d), want (0, 0)", ext0, upg0)
	}

	if _, err := store.AddAlbum(ctx, AlbumAdd{ID: "alb1", SongIDs: []string{"s1"}, Source: domain.SourceManual, Now: stamp}); err != nil {
		t.Fatal(err)
	}
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain}
	alacPath := filepath.Join(musicDir, "01.m4a")
	if err := store.MarkFileDone(ctx, key, FileOutcome{Path: alacPath, Codec: "alac", FileSize: 1000, Now: stamp}); err != nil {
		t.Fatal(err)
	}
	ext1, upg1 := store.FilesVersion()
	if ext1 != 1 || upg1 != 0 {
		t.Fatalf("after MarkFileDone FilesVersion = (%d, %d), want (1, 0)", ext1, upg1)
	}

	done, ok, err := store.GetDoneFile(ctx, key)
	if err != nil || !ok {
		t.Fatalf("GetDoneFile = (%+v, %v, %v)", done, ok, err)
	}
	if err := store.UpdateFileSize(ctx, done, 1024, stamp.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	ext2, upg2 := store.FilesVersion()
	if ext2 != 1 || upg2 != 1 {
		t.Fatalf("after UpdateFileSize FilesVersion = (%d, %d), want (1, 1)", ext2, upg2)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenWith(dbPath, Options{DownloadsDir: musicDir})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reExt, reUpg := reopened.FilesVersion()
	if reExt != ext2 || reUpg != upg2 {
		t.Fatalf("reopened FilesVersion = (%d, %d), want (%d, %d)", reExt, reUpg, ext2, upg2)
	}
}
