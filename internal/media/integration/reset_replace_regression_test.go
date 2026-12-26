package integration_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/jobs"
)

// TestFillMissingAdoptsOldALACOnFailedRedownloadWithoutOverwrite verifies end
// to end with real files on disk and overwrite_existing=false:
//  1. Two completed ALAC tracks exist on disk; track 2 later failed a
//     redownload while its old ALAC file stayed on disk; global config is
//     switched to AAC.
//  2. Filling missing tracks (SubmitBatch) adopts track 2's existing file
//     (ItemSkipped) and preserves its exact bytes on disk.
//  3. Deleting track 2 from disk and marking it missing downloads it normally.
//  4. Explicit Reset(what=audio) replaces both files (ItemCompleted).
func TestFillMissingAdoptsOldALACOnFailedRedownloadWithoutOverwrite(t *testing.T) {
	t.Parallel()
	bubble(t, func(t *testing.T) {
		cfg := testConfig(t)
		cfg.Download.OverwriteExisting = false
		cfg.Download.QualityPriority = []string{"aac"}

		cat := newCatalog()
		album := cat.addAlbum("100", "Moonlight", "Band", 2, 2, 1000, "")
		h := newHarness(t, cfg, nil, cat, nil)
		ctx := context.Background()
		now := time.Now().UTC()

		if _, err := h.store.AddAlbum(ctx, db.AlbumAdd{
			ID: "100", WantedAll: true, Source: domain.SourceManual, Now: now,
		}); err != nil {
			t.Fatal(err)
		}
		if err := h.store.ApplyAlbumRead(ctx, albumRead(album, "cn")); err != nil {
			t.Fatal(err)
		}

		dir := filepath.Join(cfg.Download.DownloadsDir, "library", "Band", "Moonlight")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		p1 := filepath.Join(dir, "01. Song 1.m4a")
		p2 := filepath.Join(dir, "02. Song 2.m4a")
		if err := os.WriteFile(p1, []byte("old-alac-1"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p2, []byte("old-alac-2"), 0o644); err != nil {
			t.Fatal(err)
		}
		k1 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "100", SongID: "1001", Slot: domain.SlotMain}
		k2 := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "100", SongID: "1002", Slot: domain.SlotMain}
		if err := h.store.MarkFileDone(ctx, k1, db.FileOutcome{Path: p1, Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 10, Now: now}); err != nil {
			t.Fatal(err)
		}
		if err := h.store.MarkFileDone(ctx, k2, db.FileOutcome{Path: p2, Codec: "alac", BitDepth: 24, SampleRate: 96000, FileSize: 10, Now: now}); err != nil {
			t.Fatal(err)
		}
		// Track 2 failed a previous redownload while its old ALAC file stays on disk.
		if _, err := h.store.MarkFileFailed(ctx, k2, db.FileFailure{
			Error: "network timeout", RunID: "run-prev", Now: now.Add(time.Second), GiveUpAfter: 5,
		}); err != nil {
			t.Fatal(err)
		}

		h.start()

		// 1. Fill-missing (SubmitBatch) must adopt track 2 without overwriting p2.
		resp := h.submit("https://music.apple.com/cn/album/moonlight/100")
		if resp.Accepted != 1 || resp.Results[0].Job == nil {
			t.Fatalf("fill-missing submit = %+v", resp)
		}
		fillJobID := resp.Results[0].Job.ID
		h.waitFor("fill-missing run ends", func() bool {
			j, err := h.store.GetJob(ctx, fillJobID)
			return err == nil && j.Status.IsTerminal()
		})
		h.waitFor("idle after fill-missing", h.idle())

		items, err := h.store.ListItems(ctx, fillJobID)
		if err != nil || len(items) != 1 || items[0].AdamID != "1002" {
			t.Fatalf("fill-missing items = %+v (err=%v), want 1 item for 1002", items, err)
		}
		if items[0].Status != domain.ItemSkipped {
			t.Fatalf("fill-missing item 1002 status = %s, want skipped (adopted without overwriting old file)", items[0].Status)
		}
		if raw, err := os.ReadFile(p2); err != nil || string(raw) != "old-alac-2" {
			t.Fatalf("p2 after fill-missing = %q (%v), want untouched old-alac-2", string(raw), err)
		}

		// 2. Truly missing file on disk downloads normally via Reset(states=[missing]).
		if err := os.Remove(p2); err != nil {
			t.Fatal(err)
		}
		if ok, err := h.store.MarkFileMissing(ctx, k2, now.Add(2*time.Second)); err != nil || !ok {
			t.Fatalf("MarkFileMissing = (%v, %v)", ok, err)
		}
		missRes, err := h.m.Reset(ctx, jobs.ResetRequest{
			Kind:   domain.ResourceAlbum,
			ID:     "100",
			What:   jobs.ResetAudio,
			States: []domain.AudioState{domain.AudioMissing},
		})
		if err != nil || missRes.Run == nil {
			t.Fatalf("Reset(missing) = (%+v, %v)", missRes, err)
		}
		h.waitFor("missing run ends", func() bool {
			j, err := h.store.GetJob(ctx, missRes.Run.ID)
			return err == nil && j.Status.IsTerminal()
		})
		h.waitFor("idle after missing", h.idle())
		missItems, err := h.store.ListItems(ctx, missRes.Run.ID)
		if err != nil || len(missItems) != 1 || missItems[0].Status != domain.ItemCompleted {
			t.Fatalf("missing run items = %+v (err=%v), want 1 completed", missItems, err)
		}

		// 3. Put both files on disk and run explicit Reset(what=audio): must replace both (not adopt).
		if err := os.WriteFile(p2, []byte("old-alac-2"), 0o644); err != nil {
			t.Fatal(err)
		}
		redlRes, err := h.m.Reset(ctx, jobs.ResetRequest{
			Kind: domain.ResourceAlbum,
			ID:   "100",
			What: jobs.ResetAudio,
		})
		if err != nil || redlRes.Run == nil {
			t.Fatalf("Reset(explicit) = (%+v, %v)", redlRes, err)
		}
		h.waitFor("explicit reset run ends", func() bool {
			j, err := h.store.GetJob(ctx, redlRes.Run.ID)
			return err == nil && j.Status.IsTerminal()
		})
		h.waitFor("idle after explicit reset", h.idle())
		redlItems, err := h.store.ListItems(ctx, redlRes.Run.ID)
		if err != nil || len(redlItems) != 2 {
			t.Fatalf("explicit reset items = %+v (err=%v), want 2", redlItems, err)
		}
		for _, it := range redlItems {
			if it.Status != domain.ItemCompleted {
				t.Fatalf("explicit reset item %s status = %s, want completed (replaced)", it.AdamID, it.Status)
			}
		}
	})
}
