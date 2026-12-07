package db

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	"time"

	"amdl/internal/domain"
)

func create10Database(t *testing.T) string {
	t.Helper()
	path := create9Database(t)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	if err := migrateWith(context.Background(), raw, 10, migrationEnv{downloadsDir: "/music", now: time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	const stamp = "2026-11-06T00:00:00.000Z"
	for _, stmt := range []string{
		`INSERT INTO albums(id, name, artist_name, catalog_state, wanted_all, paused, priority, cover_state, artist_cover_state, tracks_wanted, tracks_done, tracks_failed, tracks_given_up, tracks_missing, state, added_at, updated_at)
			VALUES('alb-11', 'Damaged Album', 'Artist', 'ok', 1, 0, 1, 'done', 'off', 2, 2, 0, 0, 0, 'complete', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO runs(id, input, type, status, plan, scope, created_at, updated_at)
			VALUES('run-alac-11', 'https://music.apple.com/us/album/alb-11', 'album', 'completed', '{"scope":"audio"}', 'audio', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, codec, bit_depth, sample_rate, file_size, slot, owner_kind, owner_id, created_at, updated_at)
			VALUES('item-damaged', 'run-alac-11', 'song-dmg', 'song', 1, 'completed', 'alac', 24, 48000, 46000000, 'main', 'album', 'alb-11', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, codec, bit_depth, sample_rate, file_size, slot, owner_kind, owner_id, created_at, updated_at)
			VALUES('item-clean', 'run-alac-11', 'song-ok', 'song', 2, 'completed', 'alac', 24, 48000, 42000000, 'main', 'album', 'alb-11', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, codec, bit_depth, sample_rate, file_size, slot, owner_kind, owner_id, created_at, updated_at)
			VALUES('item-aac-fallback', 'run-alac-11', 'song-aac', 'song', 3, 'completed', 'aac', 0, 44100, 9000000, 'main', 'album', 'alb-11', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-alac-11', 'item-damaged', 'alac_repaired', 'alac', '', '{"patched_packets":3}', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-alac-11', 'item-aac-fallback', 'alac_repaired', 'alac', '', '{"patched_packets":3}', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-alac-11', 'item-clean', 'alac_repaired', 'alac', '', '{invalid-json', '` + stamp + `')`,
		`INSERT INTO files(owner_kind, owner_id, song_id, slot, audio_state, lyrics_state, codec, quality_label, bit_depth, sample_rate, bitrate, file_size, path, failures, last_error, last_run_id, completed_at, updated_at)
			VALUES('album', 'alb-11', 'song-dmg', 'main', 'done', 'none', 'alac', '24-bit/48 kHz', 24, 48000, 0, 46000000, 'Artist/Damaged Album/01.m4a', 0, '', 'run-alac-11', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO files(owner_kind, owner_id, song_id, slot, audio_state, lyrics_state, codec, quality_label, bit_depth, sample_rate, bitrate, file_size, path, failures, last_error, last_run_id, completed_at, updated_at)
			VALUES('album', 'alb-11', 'song-ok', 'main', 'done', 'none', 'alac', '24-bit/48 kHz', 24, 48000, 0, 42000000, 'Artist/Damaged Album/02.m4a', 0, '', 'run-alac-11', '` + stamp + `', '` + stamp + `')`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return path
}

func TestMigration11BackfillsALACDamageAndPersistsRoundTrip(t *testing.T) {
	t.Parallel()
	path := create10Database(t)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	before := dumpAll(t, raw)
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("open schema 10: %v", err)
	}
	defer store.Close()
	if got := userVersion(t, store.db); got != latestSchemaVersion() {
		t.Fatalf("user_version = %d, want %d", got, latestSchemaVersion())
	}

	after := dumpAll(t, store.db)
	for table, rows := range before {
		if len(after[table]) != len(rows) {
			t.Errorf("%s has %d rows, want %d", table, len(after[table]), len(rows))
		}
		for id, old := range rows {
			for col, value := range old {
				if !reflect.DeepEqual(after[table][id][col], value) {
					t.Errorf("%s %s.%s = %#v, want %#v", table, id, col, after[table][id][col], value)
				}
			}
		}
	}

	ctx := context.Background()
	items, err := store.ListItems(ctx, "run-alac-11")
	if err != nil {
		t.Fatalf("ListItems: %v", err)
	}
	if len(items) != 3 {
		t.Fatalf("items = %d, want 3", len(items))
	}
	if items[0].ALACDamage == nil || items[0].ALACDamage.PatchedPackets != 3 || items[0].ALACDamage.DamagedEscapeFrames != 0 {
		t.Fatalf("backfilled item[0].ALACDamage = %+v, want patched=3 damaged=0 (legacy)", items[0].ALACDamage)
	}
	if items[1].ALACDamage != nil {
		t.Fatalf("clean item[1].ALACDamage = %+v, want nil", items[1].ALACDamage)
	}
	if items[2].ALACDamage != nil {
		t.Fatalf("aac fallback item[2].ALACDamage = %+v, want nil", items[2].ALACDamage)
	}

	dmgFile, err := store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-11", SongID: "song-dmg", Slot: domain.SlotMain})
	if err != nil {
		t.Fatalf("GetFile damaged: %v", err)
	}
	if dmgFile.ALACDamage == nil || dmgFile.ALACDamage.PatchedPackets != 3 || dmgFile.ALACDamage.DamagedEscapeFrames != 0 {
		t.Fatalf("backfilled file.ALACDamage = %+v, want patched=3 damaged=0 (legacy)", dmgFile.ALACDamage)
	}
	cleanFile, err := store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-11", SongID: "song-ok", Slot: domain.SlotMain})
	if err != nil {
		t.Fatalf("GetFile clean: %v", err)
	}
	if cleanFile.ALACDamage != nil {
		t.Fatalf("clean file.ALACDamage = %+v, want nil", cleanFile.ALACDamage)
	}

	// Verify rich ALACDamage round-trip on UpdateItem, MarkFileDone, and ResetFiles.
	rich := &domain.ALACDamage{
		PatchedPackets:         4,
		DamagedEscapeFrames:    4,
		InvisibleDamagedFrames: 1,
		FrameIndices:           []int{1831, 1858, 1977, 2287},
		SamplesPerFrame:        4096,
	}
	now := time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)
	items[0].ALACDamage = rich
	items[0].UpdatedAt = now
	if err := store.UpdateItem(ctx, items[0]); err != nil {
		t.Fatalf("UpdateItem: %v", err)
	}
	reloadedItems, err := store.ListItems(ctx, "run-alac-11")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reloadedItems[0].ALACDamage, rich) {
		t.Fatalf("reloaded item ALACDamage = %+v, want %+v", reloadedItems[0].ALACDamage, rich)
	}

	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-11", SongID: "song-dmg", Slot: domain.SlotMain}
	if err := store.MarkFileDone(ctx, key, FileOutcome{
		Codec: "alac", QualityLabel: "24-bit/48 kHz", BitDepth: 24, SampleRate: 48000,
		FileSize: 46000000, ALACDamage: rich, LyricsState: domain.LyricsNone, RunID: "run-alac-11", Now: now,
	}); err != nil {
		t.Fatalf("MarkFileDone: %v", err)
	}
	reloadedFile, err := store.GetFile(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reloadedFile.ALACDamage, rich) {
		t.Fatalf("reloaded file ALACDamage = %+v, want %+v", reloadedFile.ALACDamage, rich)
	}

	// ResetFiles must preserve persisted alac_damage while the old damaged file
	// remains on disk (e.g. paused record or before a replacement commits).
	if _, err := store.ResetFiles(ctx, FileReset{Kind: domain.ResourceAlbum, ID: "alb-11", SongIDs: []string{"song-dmg"}, Now: now.Add(time.Minute)}); err != nil {
		t.Fatalf("ResetFiles: %v", err)
	}
	resetFile, err := store.GetFile(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(resetFile.ALACDamage, rich) {
		t.Fatalf("after ResetFiles ALACDamage = %+v, want preserved %+v", resetFile.ALACDamage, rich)
	}

	// MarkFileDone with a clean replacement clears the persisted warning.
	if err := store.MarkFileDone(ctx, key, FileOutcome{
		Codec: "alac", QualityLabel: "24-bit/48 kHz", BitDepth: 24, SampleRate: 48000,
		FileSize: 46000000, ALACDamage: nil, LyricsState: domain.LyricsNone, RunID: "run-alac-11-clean", Now: now.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("MarkFileDone clean replacement: %v", err)
	}
	replacedFile, err := store.GetFile(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if replacedFile.ALACDamage != nil {
		t.Fatalf("after clean MarkFileDone replacement ALACDamage = %+v, want nil", replacedFile.ALACDamage)
	}
}
