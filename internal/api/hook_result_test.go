package api

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"amdl/internal/db"
	"amdl/internal/domain"
	"amdl/internal/hooks"
)

func TestHookFileScopeAndIntegrity(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("sh fixture")
	}
	deps := fillDeps(t, Deps{})
	ctx := t.Context()
	now := time.Now().UTC()
	root := t.TempDir()
	old := filepath.Join(root, "old.m4a")
	next := filepath.Join(root, "new.m4a")
	if err := os.WriteFile(old, makeAcceptanceALACMP4(t, true), 0600); err != nil {
		t.Fatal(err)
	}
	clean := makeAcceptanceALACMP4(t, false)
	if err := os.WriteFile(next, clean, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := deps.Store.AddAlbum(ctx, db.AlbumAdd{ID: "a", SongIDs: []string{"s"}, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	job := domain.Job{ID: "j", Type: "album", Status: domain.JobCompleted, CompletedItems: 1, CreatedAt: now, UpdatedAt: now}
	other := job
	other.ID = "other"
	for _, j := range []domain.Job{job, other} {
		if err := deps.Store.CreateJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	dmg := &domain.ALACDamage{PatchedPackets: 1, DamagedEscapeFrames: 1}
	item := domain.JobItem{ID: "i", JobID: "j", AdamID: "s", Slot: domain.SlotMain, OwnerKind: domain.ResourceAlbum, OwnerID: "a", Status: domain.ItemCompleted, OutputPath: old, ALACDamage: dmg}
	foreign := item
	foreign.JobID = other.ID
	foreign.ID = "foreign"
	skipped := item
	skipped.Status = domain.ItemSkipped
	skipped.ID = "skipped"
	skipped.Index = 2
	if err := deps.Store.CreateItems(ctx, []domain.JobItem{item, foreign, skipped}); err != nil {
		t.Fatal(err)
	}
	key := domain.FileKey{OwnerKind: item.OwnerKind, OwnerID: "a", SongID: "s", Slot: item.Slot}
	if err := deps.Store.MarkFileDone(ctx, key, db.FileOutcome{RunID: job.ID, Path: old, Now: now, ALACDamage: dmg}); err != nil {
		t.Fatal(err)
	}
	updates := []map[string]any{}
	for _, id := range []string{"missing", "foreign", "skipped"} {
		updates = append(updates, map[string]any{"item_id": id, "path": next, "alac_damage": "clear"})
	}
	for _, path := range []string{old, root, old + ".gone"} {
		updates = append(updates, map[string]any{"item_id": "i", "path": path, "alac_damage": "clear"})
	}
	dispatch := func(updates []map[string]any, tail string) {
		raw, err := json.Marshal(map[string]any{"type": "result", "file_updates": updates})
		if err != nil {
			t.Fatal(err)
		}
		d := hooks.NewDispatcher(hooks.Config{Enabled: true, Entries: []hooks.Entry{{Name: "test", Type: "exec", Protocol: "jsonl_v1", Events: []string{"job_finished"}, Command: "echo '" + string(raw) + "'" + tail}}}, deps.Manager.Event, quietLogger)
		deps.Manager.SetHooks(d)
		d.Dispatch("job_finished", job, []domain.JobItem{item})
		wait, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := d.Wait(wait); err != nil {
			t.Fatal(err)
		}
	}
	dispatch(updates, "")
	good := []map[string]any{{"item_id": "i", "path": next, "codec": "fake", "bit_depth": 88, "sample_rate": 1, "file_size": 1, "alac_damage": "clear", "lyrics_status": "fetched"}}
	dispatch(good, "; exit 1")
	dispatch(good, "; echo oops")
	evs, err := deps.Store.ListEventsAfterLimit(ctx, "j", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	warns, failed := 0, 0
	for _, ev := range evs {
		switch ev.Type {
		case "hook_notice":
			var payload struct{ Hook, Level string }
			if json.Unmarshal(ev.Payload, &payload) != nil || payload.Level != "warn" || payload.Hook != "test" {
				t.Fatal(ev)
			}
			warns++
		case "hook_failed":
			failed++
		}
	}
	if warns != len(updates) || failed != 2 {
		t.Fatalf("warns=%d failures=%d events=%+v", warns, failed, evs)
	}
	if f, err := deps.Store.GetFile(ctx, key); err != nil || f.ALACDamage == nil || f.Path != old {
		t.Fatal(f, err)
	}
	dispatch(good, "")
	if f, err := deps.Store.GetFile(ctx, key); err != nil || f.ALACDamage != nil || f.Path != next || f.Codec != "alac" || f.SampleRate != 44100 || f.BitDepth != 16 || f.FileSize != int64(len(clean)) || f.LyricsState != domain.LyricsFetched {
		t.Fatal(f, err)
	}
}
