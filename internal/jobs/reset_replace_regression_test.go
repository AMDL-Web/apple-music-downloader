package jobs

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
)

func TestResetReplaceFollowsPendingSlot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, store := newRecordManager(t, keyedProcessor{}, config.Default())
	m.capacity = 1
	blocker := submitOne(t, m, "station|us|block")
	seedPendingAlbum(t, store, "album", domain.AudioDone, domain.AudioDone)
	first := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "album", SongID: "101", Slot: domain.SlotMain}
	second := first
	second.SongID = "102"
	// The second song is independently due and still has its previous file.
	failure := db.FileFailure{Error: "timeout", Now: time.Now().Add(-time.Hour)}
	if _, err := store.MarkFileFailed(ctx, second, failure); err != nil {
		t.Fatal(err)
	}
	confirmed := []string{"101:main"}
	res, err := m.Reset(ctx, ResetRequest{
		Kind: first.OwnerKind, ID: first.OwnerID, What: ResetAudio, SongIDs: []string{first.SongID}, ReplaceSlots: &confirmed,
	})
	if err != nil || res.Run != nil || res.Slots != 1 {
		t.Fatalf("reset at capacity = %+v, %v", res, err)
	}
	if err := m.Cancel(ctx, blocker); err != nil {
		t.Fatal(err)
	}
	m.pickOnce(ctx)
	check := func(wantReplace bool) {
		t.Helper()
		runs, err := store.ListActiveJobs(ctx, false)
		if err != nil || len(runs) != 1 {
			t.Fatalf("queued runs = %+v, %v", runs, err)
		}
		plan, err := m.PlanRun(ctx, runs[0])
		if err != nil || len(plan.Slots) != 2 {
			t.Fatalf("plan = %+v, %v", plan, err)
		}
		a, b := plan.Slots[0], plan.Slots[1]
		if a.FileKey != first || b.FileKey != second || a.FixedPath == "" || b.FixedPath == "" || a.Replace != wantReplace || b.Replace {
			t.Errorf("%s plan = %+v, want replace %v/false", runs[0].Trigger, plan.Slots, wantReplace)
		}
	}
	check(true)
	if err := m.Pause(ctx, first.OwnerKind, first.OwnerID); err != nil {
		t.Fatal(err)
	}
	if err := m.Resume(ctx, first.OwnerKind, first.OwnerID); err != nil {
		t.Fatal(err)
	}
	check(true)
	// A recovered run can replan after the failed slot's backoff expires.
	if _, err := store.MarkFileFailed(ctx, first, failure); err != nil {
		t.Fatal(err)
	}
	check(false)
}

func TestResetIgnoresInferredReplacementFromLegacyPlan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, store := newRecordManager(t, keyedProcessor{}, config.Default())
	seedPendingAlbum(t, store, "album", domain.AudioDone)
	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "album", SongID: "101", Slot: domain.SlotMain}
	if _, err := store.MarkFileFailed(ctx, key, db.FileFailure{Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	res, err := m.Reset(ctx, ResetRequest{Kind: key.OwnerKind, ID: key.OwnerID, What: ResetAudio, States: []domain.AudioState{domain.AudioFailed}})
	if err != nil || res.Run == nil {
		t.Fatalf("reset = %+v, %v", res, err)
	}
	// Older per-slot flags were true for any previously completed file.
	legacy := Plan{Planned: true, Slots: []PlannedSlot{{FileKey: key, Replace: true}}}
	raw, err := encodePlan(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetRunPlan(ctx, res.Run.ID, raw); err != nil {
		t.Fatal(err)
	}
	plan, err := m.PlanRun(ctx, *res.Run)
	if err != nil || len(plan.Slots) != 1 || plan.Slots[0].Replace {
		t.Fatalf("legacy plan authorized replacement: %+v, %v", plan, err)
	}
}

// TestFillMissingDoesNotSetReplaceOnFailedSlotWithOldFile verifies that when
// two tracks completed ALAC and track 2 later failed a redownload while its
// old ALAC file remains on disk (completed_at != nil && path != ""), filling
// missing/failed tracks without confirmation MUST NOT set Replace=true on
// track 2, while an explicit overwriting Reset sets Replace=true on every
// existing file (both done and failed-with-old-file) and NOT on missing slots.
func TestFillMissingDoesNotSetReplaceOnFailedSlotWithOldFile(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	cfg := config.Default()
	cfg.Download.OverwriteExisting = false
	cfg.Download.QualityPriority = []string{"aac"}
	cfg.Download.DownloadsDir = t.TempDir()

	p := &recordProcessor{dir: cfg.Download.DownloadsDir, tracks: []string{"s1", "s2"}}
	m, store := newRecordManager(t, p, cfg)

	seedAlbum := func(id string) (domain.FileKey, domain.FileKey) {
		t.Helper()
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{
			ID: id, WantedAll: true, Source: domain.SourceManual, Now: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album: domain.Album{ID: id, Name: "Album " + id, ArtistName: "Band", ReleaseTrackCount: 2},
			Tracks: []domain.Track{
				{SongID: "s1", DiscNumber: 1, TrackNumber: 1, SongNumber: 1, Name: "Track 1"},
				{SongID: "s2", DiscNumber: 1, TrackNumber: 2, SongNumber: 2, Name: "Track 2"},
			},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		k1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: id, SongID: "s1", Slot: domain.SlotMain}
		k2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: id, SongID: "s2", Slot: domain.SlotMain}
		if err := store.MarkFileDone(ctx, k1, db.FileOutcome{
			Path: filepath.Join(cfg.Download.DownloadsDir, id, "01.m4a"), Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 3000, Now: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileDone(ctx, k2, db.FileOutcome{
			Path: filepath.Join(cfg.Download.DownloadsDir, id, "02.m4a"), Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 3000, Now: now,
		}); err != nil {
			t.Fatal(err)
		}
		// Simulate track 2 failing a prior redownload while keeping its completed_at & old ALAC path.
		if _, err := store.MarkFileFailed(ctx, k2, db.FileFailure{
			Error: "transient upstream error", RunID: "run-prev", Now: now.Add(time.Second), GiveUpAfter: 5,
		}); err != nil {
			t.Fatal(err)
		}
		return k1, k2
	}

	// 1. Fill-missing via SubmitBatch ("Only missing tracks") must NOT set Replace=true.
	seedAlbum("alb-submit")
	resp := m.SubmitBatch(ctx, []string{"album|jp|alb-submit"}, nil)
	if resp.Accepted != 1 || resp.Results[0].Job == nil {
		t.Fatalf("SubmitBatch fill-missing = %+v", resp)
	}
	plan, err := m.PlanRun(ctx, *resp.Results[0].Job)
	if err != nil {
		t.Fatalf("PlanRun(fill-missing): %v", err)
	}
	if len(plan.Slots) != 1 || plan.Slots[0].SongID != "s2" {
		t.Fatalf("fill-missing planned slots = %+v, want only s2", plan.Slots)
	}
	if plan.Slots[0].Replace {
		t.Fatalf("fill-missing planned Replace=true for s2 with old ALAC file; must be false to avoid unconfirmed overwrite")
	}
	if plan.Slots[0].FixedPath == "" {
		t.Fatalf("fill-missing must keep FixedPath so media can adopt existing old ALAC file")
	}

	// 2. Non-done scoped Reset (states=[failed]) must ALSO keep Replace=false.
	seedAlbum("alb-failed-state")
	resFailed, err := m.Reset(ctx, ResetRequest{
		Kind:   domain.ResourceAlbum,
		ID:     "alb-failed-state",
		What:   ResetAudio,
		States: []domain.AudioState{domain.AudioFailed},
	})
	if err != nil || resFailed.Run == nil {
		t.Fatalf("Reset(states=[failed]) = (%+v, %v)", resFailed, err)
	}
	planFailed, err := m.PlanRun(ctx, *resFailed.Run)
	if err != nil {
		t.Fatalf("PlanRun(states=[failed]): %v", err)
	}
	if len(planFailed.Slots) != 1 || planFailed.Slots[0].Replace {
		t.Fatalf("Reset(states=[failed]) plan = %+v, want 1 slot with Replace=false", planFailed.Slots)
	}

	// 3. Explicit overwriting Reset (what=audio, unscoped) replaces BOTH s1 (done) and s2 (failed with old file).
	seedAlbum("alb-explicit")
	resExplicit, err := m.Reset(ctx, ResetRequest{
		Kind: domain.ResourceAlbum,
		ID:   "alb-explicit",
		What: ResetAudio,
	})
	if err != nil || resExplicit.Slots != 2 || resExplicit.Run == nil {
		t.Fatalf("Reset(explicit) = (%+v, %v), want Slots=2 and queued run", resExplicit, err)
	}
	planExplicit, err := m.PlanRun(ctx, *resExplicit.Run)
	if err != nil {
		t.Fatalf("PlanRun(explicit): %v", err)
	}
	if len(planExplicit.Slots) != 2 {
		t.Fatalf("explicit Reset planned %d slots, want 2", len(planExplicit.Slots))
	}
	for _, sl := range planExplicit.Slots {
		if !sl.Replace {
			t.Fatalf("explicit Reset slot %s has Replace=false, want true", sl.SongID)
		}
	}

	// 4. Explicit overwriting Reset when s2 is missing (confirmed absent on disk) sets Replace=true ONLY on s1.
	_, k2Missing := seedAlbum("alb-missing-explicit")
	if err := store.MarkFileDone(ctx, k2Missing, db.FileOutcome{
		Path: filepath.Join(cfg.Download.DownloadsDir, "alb-missing-explicit", "02.m4a"), Codec: "alac", FileSize: 3000, Now: now.Add(2 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if ok, err := store.MarkFileMissing(ctx, k2Missing, now.Add(3*time.Second)); err != nil || !ok {
		t.Fatalf("MarkFileMissing = (%v, %v)", ok, err)
	}
	resMiss, err := m.Reset(ctx, ResetRequest{
		Kind: domain.ResourceAlbum,
		ID:   "alb-missing-explicit",
		What: ResetAudio,
	})
	if err != nil || resMiss.Run == nil {
		t.Fatalf("Reset(missing-explicit) = (%+v, %v)", resMiss, err)
	}
	planMiss, err := m.PlanRun(ctx, *resMiss.Run)
	if err != nil {
		t.Fatalf("PlanRun(missing-explicit): %v", err)
	}
	if len(planMiss.Slots) != 2 {
		t.Fatalf("missing-explicit planned %d slots, want 2", len(planMiss.Slots))
	}
	for _, sl := range planMiss.Slots {
		wantReplace := sl.SongID == "s1"
		if sl.Replace != wantReplace {
			t.Fatalf("missing-explicit slot %s Replace=%v, want %v", sl.SongID, sl.Replace, wantReplace)
		}
	}
}

// TestImplicitResetRejectsCodecConflictBeforeDBWrite verifies that when the
// effective config only allows AAC (fallback off or single-entry ["aac"]) and
// a secondary "aac" slot already occupies AAC, an implicit Reset (no explicit
// codecs) fails BEFORE mutating SQLite instead of resetting to pending and
// immediately marking main given_up during execution.
func TestImplicitResetRejectsCodecConflictBeforeDBWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	for _, tc := range []struct {
		name     string
		priority []string
		fallback bool
	}{
		{name: "fallback_off_aac_alac", priority: []string{"aac", "alac"}, fallback: false},
		{name: "single_aac_fallback_on", priority: []string{"aac"}, fallback: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := config.Default()
			cfg.Download.QualityPriority = tc.priority
			cfg.Download.CodecAlternative = tc.fallback
			p := &recordProcessor{dir: t.TempDir(), tracks: []string{"s1"}}
			m, store := newRecordManager(t, p, cfg)

			if _, err := store.AddAlbum(ctx, db.AlbumAdd{
				ID: "alb1", WantedAll: true, Source: domain.SourceManual, Now: now,
			}); err != nil {
				t.Fatal(err)
			}
			if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
				Album:      domain.Album{ID: "alb1", Name: "Album 1", ReleaseTrackCount: 1},
				Tracks:     []domain.Track{{SongID: "s1", TrackNumber: 1, SongNumber: 1, Name: "Track 1"}},
				Storefront: "jp",
				Now:        now,
			}); err != nil {
				t.Fatal(err)
			}
			mainKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: domain.SlotMain}
			secKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb1", SongID: "s1", Slot: "aac"}
			if err := store.MarkFileDone(ctx, mainKey, db.FileOutcome{Path: "/music/01-alac.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
				t.Fatal(err)
			}
			if err := store.RequestSlot(ctx, secKey, now); err != nil {
				t.Fatal(err)
			}
			if err := store.MarkFileDone(ctx, secKey, db.FileOutcome{Path: "/music/01-aac.m4a", Codec: "aac", FileSize: 900, Now: now}); err != nil {
				t.Fatal(err)
			}

			res, err := m.Reset(ctx, ResetRequest{
				Kind: domain.ResourceAlbum,
				ID:   "alb1",
				What: ResetAudio,
			})
			if !errors.Is(err, db.ErrQualityPresent) {
				t.Fatalf("implicit Reset err = %v (res=%+v), want db.ErrQualityPresent before DB write", err, res)
			}
			if res.Slots != 0 || res.Run != nil {
				t.Fatalf("conflicting implicit Reset returned Slots=%d Run=%v, want 0/nil", res.Slots, res.Run)
			}
			if got := fileState(t, store, "alb1", "s1", domain.SlotMain); got.AudioState != domain.AudioDone {
				t.Fatalf("main slot mutated to %s on rejected Reset, want done", got.AudioState)
			}
			if got := fileState(t, store, "alb1", "s1", "aac"); got.AudioState != domain.AudioDone {
				t.Fatalf("secondary slot mutated to %s on rejected Reset, want done", got.AudioState)
			}
			if runs := runsOf(t, store, domain.ResourceAlbum, "alb1"); len(runs) != 0 {
				t.Fatalf("conflicting implicit Reset queued %d runs, want 0", len(runs))
			}
		})
	}
}

// TestResetRespectsRecordSavedOverrides verifies that Manager.Reset evaluates
// implicit codec conflicts against the record's persisted overrides layered
// over global config — matching what media.ProcessJob executes via job.Overrides.
func TestResetRespectsRecordSavedOverrides(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	t.Run("saved Atmos override with secondary alac succeeds under global ALAC fallback=false", func(t *testing.T) {
		t.Parallel()
		cfg := config.Default()
		cfg.Download.QualityPriority = []string{"alac", "aac"}
		cfg.Download.CodecAlternative = false
		p := &recordProcessor{dir: t.TempDir(), tracks: []string{"s1"}}
		m, store := newRecordManager(t, p, cfg)

		atmos := []string{"ec3", "alac"}
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{
			ID: "alb-atmos", WantedAll: true, Source: domain.SourceManual,
			Overrides: &config.DownloadOverrides{QualityPriority: &atmos}, Now: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-atmos", Name: "Atmos Album", ReleaseTrackCount: 1},
			Tracks:     []domain.Track{{SongID: "s1", TrackNumber: 1, SongNumber: 1, Name: "Track 1"}},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		mainKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-atmos", SongID: "s1", Slot: domain.SlotMain}
		secKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-atmos", SongID: "s1", Slot: "alac"}
		if err := store.MarkFileDone(ctx, mainKey, db.FileOutcome{Path: "/music/01-ec3.m4a", Codec: "ec3", FileSize: 2000, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.RequestSlot(ctx, secKey, now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileDone(ctx, secKey, db.FileOutcome{Path: "/music/01-alac.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
			t.Fatal(err)
		}

		res, err := m.Reset(ctx, ResetRequest{Kind: domain.ResourceAlbum, ID: "alb-atmos", What: ResetAudio})
		if err != nil {
			t.Fatalf("Reset with saved Atmos override + secondary alac failed: %v", err)
		}
		if res.Slots != 2 || res.Run == nil {
			t.Fatalf("Reset = (%+v), want Slots=2 and queued run", res)
		}
	})

	t.Run("saved AAC+fallback=false override with secondary aac rejects before DB write under global ALAC", func(t *testing.T) {
		t.Parallel()
		cfg := config.Default()
		cfg.Download.QualityPriority = []string{"alac", "aac"}
		cfg.Download.CodecAlternative = true
		p := &recordProcessor{dir: t.TempDir(), tracks: []string{"s1"}}
		m, store := newRecordManager(t, p, cfg)

		aacOnly := []string{"aac", "alac"}
		noFallback := false
		if _, err := store.AddAlbum(ctx, db.AlbumAdd{
			ID: "alb-ov-conflict", WantedAll: true, Source: domain.SourceManual,
			Overrides: &config.DownloadOverrides{QualityPriority: &aacOnly, CodecAlternative: &noFallback}, Now: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
			Album:      domain.Album{ID: "alb-ov-conflict", Name: "Conflict Album", ReleaseTrackCount: 1},
			Tracks:     []domain.Track{{SongID: "s1", TrackNumber: 1, SongNumber: 1, Name: "Track 1"}},
			Storefront: "jp",
			Now:        now,
		}); err != nil {
			t.Fatal(err)
		}
		mainKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-ov-conflict", SongID: "s1", Slot: domain.SlotMain}
		secKey := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-ov-conflict", SongID: "s1", Slot: "aac"}
		if err := store.MarkFileDone(ctx, mainKey, db.FileOutcome{Path: "/music/01-alac.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := store.RequestSlot(ctx, secKey, now); err != nil {
			t.Fatal(err)
		}
		if err := store.MarkFileDone(ctx, secKey, db.FileOutcome{Path: "/music/01-aac.m4a", Codec: "aac", FileSize: 900, Now: now}); err != nil {
			t.Fatal(err)
		}

		res, err := m.Reset(ctx, ResetRequest{Kind: domain.ResourceAlbum, ID: "alb-ov-conflict", What: ResetAudio})
		if !errors.Is(err, db.ErrQualityPresent) {
			t.Fatalf("Reset with conflicting saved overrides err = %v (res=%+v), want db.ErrQualityPresent", err, res)
		}
		if got := fileState(t, store, "alb-ov-conflict", "s1", domain.SlotMain); got.AudioState != domain.AudioDone {
			t.Fatalf("main slot mutated to %s, want done", got.AudioState)
		}
	})
}

// TestResetReplaceSlotsGuardAndLegacyContract verifies that an explicit
// ReplaceSlots confirmation set rejects silent overwrite scope expansion with
// db.ErrOverwriteChanged before any DB write while nil ReplaceSlots preserves
// legacy reset behavior.
func TestResetReplaceSlotsGuardAndLegacyContract(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()

	cfg := config.Default()
	cfg.Download.QualityPriority = []string{"aac", "alac"}
	cfg.Download.OverwriteExisting = false
	p := &recordProcessor{dir: t.TempDir(), tracks: []string{"s1", "s2"}}
	m, store := newRecordManager(t, p, cfg)

	if _, err := store.AddAlbum(ctx, db.AlbumAdd{
		ID: "alb-guard", WantedAll: true, Source: domain.SourceManual, Now: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, db.AlbumRead{
		Album: domain.Album{ID: "alb-guard", Name: "Guard Album", ReleaseTrackCount: 2},
		Tracks: []domain.Track{
			{SongID: "s1", TrackNumber: 1, SongNumber: 1, Name: "Track 1"},
			{SongID: "s2", TrackNumber: 2, SongNumber: 2, Name: "Track 2"},
		},
		Storefront: "jp",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	k1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-guard", SongID: "s1", Slot: domain.SlotMain}
	k2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-guard", SongID: "s2", Slot: domain.SlotMain}
	if err := store.MarkFileDone(ctx, k1, db.FileOutcome{Path: "/music/1.m4a", Codec: "alac", FileSize: 3000, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, k2, db.FileOutcome{Path: "/music/newer.m4a", Codec: "alac", FileSize: 3100, Now: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}

	// Stale confirmation naming only s1:main must abort before DB write.
	confirmedOne := []string{"s1:main"}
	res, err := m.Reset(ctx, ResetRequest{
		Kind:         domain.ResourceAlbum,
		ID:           "alb-guard",
		What:         ResetAudio,
		ReplaceSlots: &confirmedOne,
	})
	if !errors.Is(err, db.ErrOverwriteChanged) || res.Slots != 0 || res.Run != nil {
		t.Fatalf("stale ReplaceSlots = (%+v, %v), want db.ErrOverwriteChanged with 0 writes", res, err)
	}
	if got := fileState(t, store, "alb-guard", "s1", domain.SlotMain); got.AudioState != domain.AudioDone {
		t.Fatalf("s1 mutated to %s on rejected reset", got.AudioState)
	}
	if got := fileState(t, store, "alb-guard", "s2", domain.SlotMain); got.AudioState != domain.AudioDone {
		t.Fatalf("s2 mutated to %s on rejected reset", got.AudioState)
	}

	// Legacy caller with nil ReplaceSlots succeeds and plans Replace=true on both.
	legacyRes, err := m.Reset(ctx, ResetRequest{
		Kind: domain.ResourceAlbum,
		ID:   "alb-guard",
		What: ResetAudio,
	})
	if err != nil || legacyRes.Slots != 2 || legacyRes.Run == nil {
		t.Fatalf("legacy Reset = (%+v, %v), want Slots=2 and run", legacyRes, err)
	}
	plan, err := m.PlanRun(ctx, *legacyRes.Run)
	if err != nil {
		t.Fatalf("PlanRun: %v", err)
	}
	if len(plan.Slots) != 2 || !plan.Slots[0].Replace || !plan.Slots[1].Replace {
		t.Fatalf("legacy Reset plan = %+v, want 2 Replace=true slots", plan.Slots)
	}
}

func TestClearQueuePausesDeferredReplacement(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"one track", "all tracks"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			m, store := newRecordManager(t, keyedProcessor{}, config.Default())
			m.capacity = 1
			submitOne(t, m, "station|us|block")
			seedPendingAlbum(t, store, "album", domain.AudioDone, domain.AudioDone)
			songs := []string{"101"}
			keys := []string{"101:main"}
			if name == "all tracks" {
				songs = nil
				keys = append(keys, "102:main")
			}
			res, err := m.Reset(ctx, ResetRequest{Kind: domain.ResourceAlbum, ID: "album", What: ResetAudio, SongIDs: songs, ReplaceSlots: &keys})
			if err != nil || res.Run != nil || res.Slots != int64(len(keys)) {
				t.Fatalf("deferred reset = %+v, %v", res, err)
			}
			cleared, err := m.ClearQueue(ctx, ClearQueueRequest{IncludeRunning: true})
			if err != nil {
				t.Fatal(err)
			}
			m.pickOnce(ctx)
			record, err := store.GetAlbum(ctx, "album")
			if err != nil || !record.Paused || cleared.PausedRecords != 1 {
				t.Errorf("clear = %+v, paused = %v, %v", cleared, record.Paused, err)
			}
			if runs, err := store.ListActiveJobs(ctx, true); err != nil || len(runs) > 0 {
				t.Fatalf("active after clear = %d, %v", len(runs), err)
			}
		})
	}
}

func TestAddPreservesConfirmedReplacementQuality(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"direct", "pending at capacity"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			ctx, now := t.Context(), time.Now().UTC()
			pending := mode == "pending at capacity"
			cfg := config.Default()
			cfg.Download.QualityPriority = []string{"aac"}
			cfg.Download.CodecAlternative = false
			cfg.Download.OverwriteExisting = false
			cfg.Download.MaxAttempts = 1
			m, store := newRecordManager(t, keyedProcessor{}, cfg)
			alac := []string{"alac"}
			if _, err := store.AddAlbum(ctx, db.AlbumAdd{ID: "album", Source: domain.SourceManual,
				Overrides: &config.DownloadOverrides{QualityPriority: &alac}, Now: now}); err != nil {
				t.Fatal(err)
			}
			seedPendingAlbum(t, store, "album", domain.AudioDone, domain.AudioDone)
			second := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "album", SongID: "102", Slot: domain.SlotMain}
			if !pending {
				// An old path on 102 must not inherit 101's overwrite permission.
				if _, err := store.MarkFileFailed(ctx, second, db.FileFailure{Error: "timeout", Now: now}); err != nil {
					t.Fatal(err)
				}
			} else {
				// Only the saved ALAC policy can rearm 102 alongside its AAC slot.
				seedRearmConflict(t, store, second)
				m.capacity = 1
				submitOne(t, m, "station|us|block")
			}
			confirmed := []string{"101:main"}
			res, err := m.Reset(ctx, ResetRequest{Kind: domain.ResourceAlbum, ID: "album", What: ResetAudio,
				SongIDs: []string{"101"}, ReplaceSlots: &confirmed})
			if err != nil || res.Slots != 1 || (res.Run == nil) != pending {
				t.Fatalf("reset = %+v, %v", res, err)
			}
			if cleared, err := m.ClearQueue(ctx, ClearQueueRequest{}); err != nil || cleared.PausedRecords != 1 {
				t.Fatalf("clear = %+v, %v", cleared, err)
			}
			if !pending {
				if resp := m.SubmitBatch(ctx, []string{"song|us|102|album"}, nil); resp.Accepted != 1 {
					t.Fatalf("submit 102 = %+v", resp)
				}
			} else {
				pendingSong(t, m)
				m.resolvePending(ctx)
			}
			runs, err := store.ListActiveJobs(ctx, true)
			if err != nil || len(runs) != 1 {
				t.Fatalf("runs = %+v, %v", runs, err)
			}
			if got := runs[0].Overrides.Apply(cfg).Download.QualityPriority; !slices.Equal(got, alac) {
				t.Fatalf("adding 102 changed the confirmed quality to %v", got)
			}
			plan, err := m.PlanRun(ctx, runs[0])
			if err != nil || len(plan.Slots) != 2 {
				t.Fatalf("plan = %+v, %v", plan, err)
			}
			a, b := plan.Slots[0], plan.Slots[1]
			if a.SongID != "101" || !a.Replace || a.FixedPath == "" || b.FileKey != second || b.Replace {
				t.Fatalf("unexpected replacement scope: %+v", plan.Slots)
			}
		})
	}
}
