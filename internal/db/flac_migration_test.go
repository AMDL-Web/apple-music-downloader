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
