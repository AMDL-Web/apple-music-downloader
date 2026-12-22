package db

import (
	"context"
	"fmt"
	"reflect"
	"sync"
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

func TestUpdateItemAndGroupedEventSyncEmbeddedVideoArtwork(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := time.Now().UTC()

	// Seed an album and a playlist, each with an embedded music-video track whose
	// initial artwork_url is empty (simulating a collection read without MV artwork).
	if _, err := store.AddAlbum(ctx, AlbumAdd{ID: "alb-mv", WantedAll: true, Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyAlbumRead(ctx, AlbumRead{
		Album:      domain.Album{ID: "alb-mv", Name: "Mixed Album", ArtistName: "Artist"},
		Tracks:     []domain.Track{{SongID: "mv-alb-1", Kind: "music-video", Name: "Clip 1"}, {SongID: "mv-alb-2", Kind: "music-video", Name: "Clip 2"}},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddPlaylist(ctx, PlaylistAdd{ID: "pl.mv", Source: domain.SourceManual, Now: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyPlaylistRead(ctx, PlaylistRead{
		Playlist:   domain.Playlist{ID: "pl.mv", Name: "Mixed Playlist"},
		Tracks:     []domain.PlaylistTrack{{SongID: "mv-pl-1", Kind: "music-video", Position: 1, Name: "PClip 1"}},
		Storefront: "us",
		Now:        now,
	}); err != nil {
		t.Fatal(err)
	}

	// Create items with empty ArtworkURL (as PlanRun does before metadata resolution).
	itemAlb1 := domain.JobItem{
		ID: "it-alb-1", JobID: "run-alb", AdamID: "mv-alb-1", Kind: "music-video", Index: 1,
		Title: "Clip 1", Status: domain.ItemQueued, Slot: domain.SlotMain,
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb-mv", CreatedAt: now, UpdatedAt: now,
	}
	itemAlb2 := domain.JobItem{
		ID: "it-alb-2", JobID: "run-alb", AdamID: "mv-alb-2", Kind: "music-video", Index: 2,
		Title: "Clip 2", Status: domain.ItemQueued, Slot: domain.SlotMain,
		OwnerKind: domain.ResourceAlbum, OwnerID: "alb-mv", CreatedAt: now, UpdatedAt: now,
	}
	itemPL1 := domain.JobItem{
		ID: "it-pl-1", JobID: "run-pl", AdamID: "mv-pl-1", Kind: "music-video", Index: 1,
		Title: "PClip 1", Status: domain.ItemQueued, Slot: domain.SlotMain,
		OwnerKind: domain.ResourcePlaylist, OwnerID: "pl.mv", CreatedAt: now, UpdatedAt: now,
	}
	if err := store.CreateItems(ctx, []domain.JobItem{itemAlb1, itemAlb2, itemPL1}); err != nil {
		t.Fatal(err)
	}

	// 1. Direct UpdateItem syncs album track artwork_url.
	itemAlb1.ArtworkURL = "https://example.test/{w}x{h}alb-mv-1.jpg"
	itemAlb1.UpdatedAt = now.Add(time.Second)
	if err := store.UpdateItem(ctx, itemAlb1); err != nil {
		t.Fatalf("UpdateItem: %v", err)
	}

	// 2. Concurrent UpdateItemAndAddEvent exercises both single/grouped tx paths
	// and must sync both album and playlist embedded MV artwork_url.
	itemAlb2.ArtworkURL = "https://example.test/{w}x{h}alb-mv-2.jpg"
	itemAlb2.UpdatedAt = now.Add(2 * time.Second)
	itemPL1.ArtworkURL = "https://example.test/{w}x{h}pl-mv-1.jpg"
	itemPL1.UpdatedAt = now.Add(2 * time.Second)

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, tc := range []domain.JobItem{itemAlb2, itemPL1} {
		wg.Add(1)
		go func(it domain.JobItem) {
			defer wg.Done()
			_, err := store.UpdateItemAndAddEvent(ctx, it, domain.Event{
				JobID: it.JobID, ItemID: it.ID, Type: domain.EventItemProgress, Message: "resolved",
			})
			errs <- err
		}(tc)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("UpdateItemAndAddEvent: %v", err)
		}
	}

	albTracks, err := store.ListAlbumTracks(ctx, "alb-mv")
	if err != nil || len(albTracks) != 2 {
		t.Fatalf("ListAlbumTracks = %+v (err=%v)", albTracks, err)
	}
	if albTracks[0].ArtworkURL != itemAlb1.ArtworkURL || albTracks[1].ArtworkURL != itemAlb2.ArtworkURL {
		t.Fatalf("album tracks artwork not synced: got [%q, %q], want [%q, %q]",
			albTracks[0].ArtworkURL, albTracks[1].ArtworkURL, itemAlb1.ArtworkURL, itemAlb2.ArtworkURL)
	}
	plTracks, err := store.ListPlaylistTracks(ctx, "pl.mv")
	if err != nil || len(plTracks) != 1 || plTracks[0].ArtworkURL != itemPL1.ArtworkURL {
		t.Fatalf("playlist tracks artwork not synced: %+v (err=%v), want %q", plTracks, err, itemPL1.ArtworkURL)
	}
}

func TestItemProgressChunked(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

	// Empty slice returns empty map without error.
	empty, err := store.ItemProgress(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("ItemProgress(nil) = %+v, %v; want empty map", empty, err)
	}

	// Create 520 jobs with one item each to cross the 500-ID chunk boundary.
	const totalJobs = 520
	ids := make([]string, 0, totalJobs+2)
	for i := 0; i < totalJobs; i++ {
		jobID := fmt.Sprintf("prog-job-%03d", i)
		ids = append(ids, jobID)
		if err := store.CreateItem(ctx, domain.JobItem{
			ID:        fmt.Sprintf("prog-item-%03d", i),
			JobID:     jobID,
			Index:     1,
			Status:    domain.ItemDownloading,
			Progress:  domain.ItemProgress{Download: float64(i%10) / 10, Decrypt: 0.25, Resolved: true},
			CreatedAt: now,
			UpdatedAt: now,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Verify exact 500/501/512 chunk boundaries.
	for _, n := range []int{500, 501, 512} {
		bounded, err := store.ItemProgress(ctx, ids[:n])
		if err != nil {
			t.Fatalf("ItemProgress[:%d]: %v", n, err)
		}
		if len(bounded) != n {
			t.Fatalf("len(ItemProgress[:%d]) = %d, want %d", n, len(bounded), n)
		}
		if len(bounded[ids[n-1]]) != 1 {
			t.Fatalf("ItemProgress[:%d] missing boundary id %s", n, ids[n-1])
		}
	}

	// Include duplicate IDs across chunk boundaries and missing IDs.
	queryIDs := append([]string{"missing-1"}, ids...)
	queryIDs = append(queryIDs, "prog-job-000", "prog-job-519", "missing-2")

	got, err := store.ItemProgress(ctx, queryIDs)
	if err != nil {
		t.Fatalf("ItemProgress: %v", err)
	}
	if len(got) != totalJobs {
		t.Fatalf("len(ItemProgress) = %d, want %d", len(got), totalJobs)
	}
	for _, id := range []string{"prog-job-000", "prog-job-499", "prog-job-500", "prog-job-519"} {
		single, err := store.ItemProgress(ctx, []string{id})
		if err != nil {
			t.Fatalf("ItemProgress(%s): %v", id, err)
		}
		if len(got[id]) != 1 {
			t.Fatalf("ItemProgress[%s] len = %d, want 1 (duplicate chunk append?)", id, len(got[id]))
		}
		if !reflect.DeepEqual(got[id], single[id]) {
			t.Fatalf("ItemProgress[%s] = %+v, want %+v", id, got[id], single[id])
		}
	}
}
