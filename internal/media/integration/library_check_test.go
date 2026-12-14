package integration_test

import (
	"amdl/internal/config"
	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/jobs"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A disk check marks nothing while most files are gone (an unmounted share
// looks like that), marks the one file that is gone once the rest are back,
// and a reset of the missing slots downloads that file again. Simulate mode
// writes no file, so the test puts the files in place itself.
func TestDiskCheckMarksMissingAndResetDownloadsThem(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T) {
		cfg := testConfig(t)
		catalog := newCatalog()
		catalog.addAlbum("100", "Back in Black", "AC/DC", 3, 3, 1000, "")
		h := newHarness(t, cfg, nil, catalog, nil)
		h.start()
		ctx := context.Background()

		h.submit("https://music.apple.com/cn/album/back-in-black/100")
		h.waitFor("the album downloaded", h.albumComplete("100"))
		h.waitFor("the run ended", h.idle())

		check := func(force bool) domain.CheckRun {
			t.Helper()
			run, err := h.m.StartCheck(ctx, jobs.CheckRequest{Force: force})
			if err != nil {
				t.Fatal(err)
			}
			var last domain.CheckRun
			h.waitFor("the check ended", func() bool {
				c, _, ok := h.m.CheckStatus()
				last = c
				return ok && c.ID == run.ID && c.FinishedAt != nil
			})
			return last
		}

		if c := check(false); c.AbortedReason != domain.CheckAbortedTooManyMissing || c.Checked != 3 || c.Missing != 3 {
			t.Fatalf("every file gone: check %+v, want aborted with 3 of 3 missing", c)
		}
		if a := h.album("100"); a.TracksMissing != 0 || a.State != domain.RecordComplete {
			t.Fatalf("an aborted check marked the album: %+v", a.Rollup)
		}

		files := h.files(domain.ResourceAlbum, "100")
		for _, f := range files[:2] {
			path := domain.ResolveStoredPath(cfg.Download.DownloadsDir, f.Path)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("m4a"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if c := check(false); c.AbortedReason != "" || c.Missing != 1 {
			t.Fatalf("one file gone: check %+v", c)
		}
		if a := h.album("100"); a.TracksMissing != 1 || a.State != domain.RecordPartial {
			t.Fatalf("after the check: %+v", a.Rollup)
		}

		res, err := h.m.ResetMany(ctx, jobs.ResetSelection{
			Kinds:  []domain.ResourceKind{domain.ResourceAlbum},
			Filter: db.RecordFilter{Flags: []db.RecordFlag{db.FlagMissing}},
			What:   jobs.ResetAudio,
			States: jobs.AudioStatesForFlags([]db.RecordFlag{db.FlagMissing}),
		})
		if err != nil || res.Reset != 1 || res.SkippedActive != 0 {
			t.Fatalf("download missing = %+v, %v", res, err)
		}
		h.waitFor("the missing track downloaded again", h.albumComplete("100"))
		h.waitFor("the run ended", h.idle())
		runs := h.runsOf(domain.ResourceAlbum, "100")
		if len(runs) != 2 || runs[0].Trigger != domain.TriggerReset {
			t.Fatalf("runs = %d, the newest %q", len(runs), runs[0].Trigger)
		}
		items, err := h.store.ListItems(ctx, runs[0].ID)
		if err != nil || len(items) != 1 {
			t.Fatalf("the reset run planned %d items, want the missing one: %v", len(items), err)
		}
	})
}

// Removing a record from amdl drops its runs, leaves a tombstone, and drops
// its resume checkpoints; one with an active run is refused.
func TestDeleteRecordDropsRunsAndCheckpoints(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T) {
		cfg := testConfig(t)
		catalog := newCatalog()
		catalog.addAlbum("100", "Back in Black", "AC/DC", 1, 1, 1000, "")
		h := newHarness(t, cfg, nil, catalog, nil)
		h.start()
		ctx := context.Background()

		h.submit("https://music.apple.com/cn/album/back-in-black/100")
		h.waitFor("the album downloaded", h.albumComplete("100"))
		h.waitFor("the run ended", h.idle())

		owner := recordCheckpointDir(cfg, domain.ResourceAlbum, "100")
		if err := os.MkdirAll(owner, 0o755); err != nil {
			t.Fatal(err)
		}
		// The run's teardown and hooks outlast its terminal status, and the
		// delete waits for them as Delete does.
		var err error
		h.waitFor("the record deleted", func() bool {
			err = h.m.DeleteRecord(ctx, domain.ResourceAlbum, "100")
			return !errors.Is(err, db.ErrRunActive)
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(owner); !os.IsNotExist(err) {
			t.Errorf("the record's checkpoints stay: %v", err)
		}
		if _, err := h.store.GetAlbum(ctx, "100"); err != db.ErrRecordNotFound {
			t.Errorf("the record stays: %v", err)
		}
		if runs := h.runsOf(domain.ResourceAlbum, "100"); len(runs) != 0 {
			t.Errorf("runs after the delete = %d, want none", len(runs))
		}
		if gone, err := h.store.Tombstoned(ctx, domain.ResourceAlbum, []string{"100"}); err != nil || !gone["100"] {
			t.Errorf("tombstone = %v, %v", gone, err)
		}
	})
}

// Completing a record run removes its resume-job-* checkpoint folder under
// TempDir (including any leftover checkpoint files from an earlier attempt).
func TestCompletedRecordRunCleansResumeDir(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T) {
		cfg := testConfig(t)
		catalog := newCatalog()
		catalog.addAlbum("200", "Clean Finish", "Artist", 2, 2, 1000, "")
		h := newHarness(t, cfg, nil, catalog, nil)
		h.start()

		// Seed a leftover checkpoint inside the record's resume-job-* folder
		// before the run completes (standing in for an empty folder left by
		// cleanupResumableDownload or an earlier fallback attempt).
		owner := recordCheckpointDir(cfg, domain.ResourceAlbum, "200")
		if err := os.MkdirAll(owner, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(owner, "resume-leftover.mp4"), []byte("partial"), 0o600); err != nil {
			t.Fatal(err)
		}

		h.submit("https://music.apple.com/cn/album/clean-finish/200")
		h.waitFor("the album downloaded", h.albumComplete("200"))
		h.waitFor("the run ended", h.idle())

		if _, err := os.Stat(owner); !os.IsNotExist(err) {
			t.Fatalf("completed record kept its resume-job-* folder: %v", err)
		}
	})
}

// recordCheckpointDir is where media keeps a record's resume checkpoints: a
// folder in the temp dir named for the record's owner key, which a restart
// finds them by (media.CleanupStaleResume keeps the live owners').
func recordCheckpointDir(cfg config.Config, kind domain.ResourceKind, id string) string {
	sum := sha256.Sum256([]byte(string(kind) + ":" + id))
	return filepath.Join(cfg.Download.TempDir, "resume-job-"+hex.EncodeToString(sum[:]))
}
