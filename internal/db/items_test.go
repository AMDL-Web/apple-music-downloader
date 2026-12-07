package db

import (
	"context"
	"testing"
	"time"

	"amdl/internal/domain"
)

func TestJobItemRoundTripAndReset(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// A half-decrypted item with retry state, quality, lyrics metadata, and
	// partial progress breakdown so a round-trip cannot silently collapse fields.
	initProgress := domain.ItemProgress{Download: 1, Decrypt: 0.42, DownloadBytes: 31_457_280, Resolved: true}
	want := domain.JobItem{
		ID: "item-1", JobID: "job-1", AdamID: "123", Kind: "song", Index: 1, DurationMS: 245000,
		Status: domain.ItemDecrypting, Codec: "alac", BitDepth: 24, SampleRate: 96000, Bitrate: 2500000, FileSize: 34567890,
		HasLyrics: true, RetryKind: "codec", Attempt: 2, MaxAttempts: 4,
		StatusMessage: "ALAC 第 2/4 次尝试", Progress: initProgress, CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateItem(ctx, want); err != nil {
		t.Fatal(err)
	}
	items, err := store.ListItems(ctx, want.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	got := items[0]
	if got.RetryKind != want.RetryKind || got.Attempt != want.Attempt || got.MaxAttempts != want.MaxAttempts || got.StatusMessage != want.StatusMessage {
		t.Fatalf("retry state = %+v, want %+v", got, want)
	}
	if got.Codec != want.Codec || got.BitDepth != want.BitDepth || got.SampleRate != want.SampleRate || got.Bitrate != want.Bitrate {
		t.Fatalf("quality = %+v, want %+v", got, want)
	}
	if got.FileSize != want.FileSize || got.DurationMS != want.DurationMS {
		t.Fatalf("file_size/duration_ms = %d/%d, want %d/%d", got.FileSize, got.DurationMS, want.FileSize, want.DurationMS)
	}
	if !got.HasLyrics {
		t.Fatalf("has_lyrics = false, want true")
	}
	if got.Progress != initProgress {
		t.Fatalf("progress after CreateItem = %+v, want %+v", got.Progress, initProgress)
	}

	// UpdateItem must persist codec fallback (clearing previous codec quality),
	// corrected has_lyrics, lyrics fetch outcome, and full progress breakdown.
	updated := got
	updated.Codec, updated.BitDepth, updated.SampleRate, updated.Bitrate = "aac-lc", 0, 0, 0
	updated.HasLyrics = false
	updated.LyricsStatus = domain.LyricsFailed
	updated.Status = domain.ItemCompleted
	updated.Progress = domain.ItemProgress{Download: 1, Decrypt: 1, DownloadBytes: 31_457_280, Resolved: true, Remuxed: true, Verified: true, Tagged: true, Saved: true}
	if err := store.UpdateItem(ctx, updated); err != nil {
		t.Fatal(err)
	}
	items, err = store.ListItems(ctx, want.JobID)
	if err != nil {
		t.Fatal(err)
	}
	got = items[0]
	if got.Codec != "aac-lc" || got.BitDepth != 0 || got.SampleRate != 0 || got.Bitrate != 0 {
		t.Fatalf("quality after UpdateItem = %+v, want codec=aac-lc bit_depth=0 sample_rate=0 bitrate=0", got)
	}
	if got.HasLyrics || got.LyricsStatus != domain.LyricsFailed {
		t.Fatalf("lyrics after UpdateItem = has_lyrics=%v status=%s, want false/failed", got.HasLyrics, got.LyricsStatus)
	}
	if got.Progress != updated.Progress {
		t.Fatalf("progress after UpdateItem = %+v, want %+v", got.Progress, updated.Progress)
	}

	// ResetItems clears per-attempt lyrics outcome and every progress column
	// while keeping resolved has_lyrics; items not passed in stay untouched.
	updated = got
	updated.HasLyrics = true
	updated.Status = domain.ItemFailed
	if err := store.UpdateItem(ctx, updated); err != nil {
		t.Fatal(err)
	}
	other := domain.JobItem{ID: "item-2", JobID: want.JobID, AdamID: "456", Kind: "song", Index: 2, Status: domain.ItemFailed, CreatedAt: now, UpdatedAt: now}
	if err := store.CreateItem(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := store.ResetItems(ctx, want.JobID, []string{want.ID}, now); err != nil {
		t.Fatal(err)
	}
	items, err = store.ListItems(ctx, want.JobID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("got %d items after ResetItems, want 2", len(items))
	}
	for _, item := range items {
		switch item.ID {
		case want.ID:
			if item.Status != domain.ItemQueued || item.LyricsStatus != domain.LyricsPending || !item.HasLyrics || item.Progress != (domain.ItemProgress{}) {
				t.Fatalf("item after ResetItems = %+v, want queued with cleared lyrics_status/progress and has_lyrics kept", item)
			}
		case other.ID:
			if item.Status != domain.ItemFailed {
				t.Fatalf("item not reset = %s, want failed", item.Status)
			}
		}
	}
}
