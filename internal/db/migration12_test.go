package db

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"amdl/internal/domain"
)

func create11Database(t *testing.T) string {
	t.Helper()
	path := create10Database(t)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	if err := migrateWith(context.Background(), raw, 11, migrationEnv{downloadsDir: "/music", now: time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	const stamp = "2026-11-08T00:00:00.000Z"
	for _, stmt := range []string{
		`INSERT INTO albums(id, name, artist_name, catalog_state, wanted_all, paused, priority, cover_state, artist_cover_state, tracks_wanted, tracks_done, tracks_failed, tracks_given_up, tracks_missing, state, added_at, updated_at)
			VALUES('alb-12', 'Fallback Album', 'Artist', 'ok', 1, 0, 1, 'done', 'off', 4, 4, 0, 0, 0, 'complete', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO runs(id, input, type, status, plan, scope, created_at, updated_at)
			VALUES('run-fb-12', 'https://music.apple.com/us/album/alb-12', 'album', 'completed', '{"scope":"audio"}', 'audio', '` + stamp + `', '` + stamp + `')`,
		// 1: multi-hop lossy downgrade ec3 -> alac -> aac-lc (item_completed names fallback_from=ec3)
		`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, codec, bit_depth, sample_rate, file_size, slot, owner_kind, owner_id, created_at, updated_at)
			VALUES('item-downgraded', 'run-fb-12', 'song-down', 'song', 1, 'completed', 'aac-lc', 0, 44100, 8000000, 'main', 'album', 'alb-12', '` + stamp + `', '` + stamp + `')`,
		// 2: lateral non-lossy fallback ec3 -> alac
		`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, codec, bit_depth, sample_rate, file_size, slot, owner_kind, owner_id, created_at, updated_at)
			VALUES('item-lateral', 'run-fb-12', 'song-lat', 'song', 2, 'completed', 'alac', 24, 48000, 40000000, 'main', 'album', 'alb-12', '` + stamp + `', '` + stamp + `')`,
		// 3: retried cleanly on preferred codec (latest item_completed has fallback_from="")
		`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, codec, bit_depth, sample_rate, file_size, slot, owner_kind, owner_id, created_at, updated_at)
			VALUES('item-retried-clean', 'run-fb-12', 'song-clean', 'song', 3, 'completed', 'alac', 24, 48000, 41000000, 'main', 'album', 'alb-12', '` + stamp + `', '` + stamp + `')`,
		// 4: malformed event payload should be ignored safely
		`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, codec, bit_depth, sample_rate, file_size, slot, owner_kind, owner_id, created_at, updated_at)
			VALUES('item-bad-json', 'run-fb-12', 'song-bad', 'song', 4, 'completed', 'aac-lc', 0, 44100, 7000000, 'main', 'album', 'alb-12', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-fb-12', 'item-downgraded', 'codec_fallback', 'alac', '', '{"from_codec":"ec3","to_codec":"alac","reason":"codec ec3 not found"}', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-fb-12', 'item-downgraded', 'codec_fallback', 'aac-lc', '', '{"from_codec":"alac","to_codec":"aac-lc","reason":"no enhanced hls manifest"}', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-fb-12', 'item-downgraded', 'item_completed', '', '', '{"codec":"aac-lc","fallback_from":"ec3"}', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-fb-12', 'item-lateral', 'codec_fallback', 'alac', '', '{"from_codec":"ec3","to_codec":"alac","reason":"codec ec3 not found in manifest"}', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-fb-12', 'item-lateral', 'item_completed', '', '', '{"codec":"alac","fallback_from":"ec3"}', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-fb-12', 'item-retried-clean', 'codec_fallback', 'alac', '', '{"from_codec":"ec3","to_codec":"alac","reason":"old try"}', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-fb-12', 'item-retried-clean', 'item_completed', '', '', '{"codec":"alac","fallback_from":""}', '` + stamp + `')`,
		`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-fb-12', 'item-bad-json', 'codec_fallback', 'aac-lc', '', '{bad-json', '` + stamp + `')`,
		`INSERT INTO files(owner_kind, owner_id, song_id, slot, audio_state, lyrics_state, codec, quality_label, bit_depth, sample_rate, bitrate, file_size, path, failures, last_error, last_run_id, completed_at, updated_at)
			VALUES('album', 'alb-12', 'song-down', 'main', 'done', 'none', 'aac-lc', '256Kbps', 0, 44100, 256000, 8000000, 'Artist/Fallback Album/01.m4a', 0, '', 'run-fb-12', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO files(owner_kind, owner_id, song_id, slot, audio_state, lyrics_state, codec, quality_label, bit_depth, sample_rate, bitrate, file_size, path, failures, last_error, last_run_id, completed_at, updated_at)
			VALUES('album', 'alb-12', 'song-lat', 'main', 'done', 'none', 'alac', '24-bit/48 kHz', 24, 48000, 0, 40000000, 'Artist/Fallback Album/02.m4a', 0, '', 'run-fb-12', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO files(owner_kind, owner_id, song_id, slot, audio_state, lyrics_state, codec, quality_label, bit_depth, sample_rate, bitrate, file_size, path, failures, last_error, last_run_id, completed_at, updated_at)
			VALUES('album', 'alb-12', 'song-clean', 'main', 'done', 'none', 'alac', '24-bit/48 kHz', 24, 48000, 0, 41000000, 'Artist/Fallback Album/03.m4a', 0, '', 'run-fb-12', '` + stamp + `', '` + stamp + `')`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return path
}

func TestMigration12BackfillsCodecFallbackAndPersistsRoundTrip(t *testing.T) {
	t.Parallel()
	path := create11Database(t)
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
		t.Fatalf("open schema 11: %v", err)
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
	items, err := store.ListItems(ctx, "run-fb-12")
	if err != nil {
		t.Fatalf("ListItems: %v", err)
	}
	if len(items) != 4 {
		t.Fatalf("items = %d, want 4", len(items))
	}
	wantDown := &domain.CodecFallback{
		RequestedCodec: "ec3",
		ActualCodec:    "aac-lc",
		Reason:         "no enhanced hls manifest",
		IsDowngrade:    true,
	}
	if !reflect.DeepEqual(items[0].CodecFallback, wantDown) {
		t.Fatalf("backfilled item[0].CodecFallback = %+v, want %+v", items[0].CodecFallback, wantDown)
	}
	wantLat := &domain.CodecFallback{
		RequestedCodec: "ec3",
		ActualCodec:    "alac",
		Reason:         "codec ec3 not found in manifest",
		IsDowngrade:    false,
	}
	if !reflect.DeepEqual(items[1].CodecFallback, wantLat) {
		t.Fatalf("backfilled item[1].CodecFallback = %+v, want %+v", items[1].CodecFallback, wantLat)
	}
	if items[2].CodecFallback != nil {
		t.Fatalf("retried-clean item[2].CodecFallback = %+v, want nil", items[2].CodecFallback)
	}
	if items[3].CodecFallback != nil {
		t.Fatalf("bad-json item[3].CodecFallback = %+v, want nil", items[3].CodecFallback)
	}

	downFile, err := store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-12", SongID: "song-down", Slot: domain.SlotMain})
	if err != nil {
		t.Fatalf("GetFile downgraded: %v", err)
	}
	if !reflect.DeepEqual(downFile.CodecFallback, wantDown) {
		t.Fatalf("backfilled file.CodecFallback = %+v, want %+v", downFile.CodecFallback, wantDown)
	}
	latFile, err := store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-12", SongID: "song-lat", Slot: domain.SlotMain})
	if err != nil {
		t.Fatalf("GetFile lateral: %v", err)
	}
	if !reflect.DeepEqual(latFile.CodecFallback, wantLat) {
		t.Fatalf("backfilled lateral file.CodecFallback = %+v, want %+v", latFile.CodecFallback, wantLat)
	}
	cleanFile, err := store.GetFile(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-12", SongID: "song-clean", Slot: domain.SlotMain})
	if err != nil {
		t.Fatalf("GetFile clean: %v", err)
	}
	if cleanFile.CodecFallback != nil {
		t.Fatalf("clean file.CodecFallback = %+v, want nil", cleanFile.CodecFallback)
	}

	// Verify UpdateItem, ResetFiles preservation, and clean MarkFileDone clearing.
	rich := domain.NewCodecFallback("alac", "aac-lc", "codec alac not found in manifest")
	now := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	items[0].CodecFallback = rich
	items[0].UpdatedAt = now
	if err := store.UpdateItem(ctx, items[0]); err != nil {
		t.Fatalf("UpdateItem: %v", err)
	}
	reloadedItems, err := store.ListItems(ctx, "run-fb-12")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reloadedItems[0].CodecFallback, rich) {
		t.Fatalf("reloaded item CodecFallback = %+v, want %+v", reloadedItems[0].CodecFallback, rich)
	}

	key := domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-12", SongID: "song-down", Slot: domain.SlotMain}
	if err := store.MarkFileDone(ctx, key, FileOutcome{
		Codec: "aac-lc", QualityLabel: "256Kbps", SampleRate: 44100, Bitrate: 256000,
		FileSize: 8000000, CodecFallback: rich, LyricsState: domain.LyricsNone, RunID: "run-fb-12", Now: now,
	}); err != nil {
		t.Fatalf("MarkFileDone: %v", err)
	}
	reloadedFile, err := store.GetFile(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(reloadedFile.CodecFallback, rich) {
		t.Fatalf("reloaded file CodecFallback = %+v, want %+v", reloadedFile.CodecFallback, rich)
	}

	// ResetFiles preserves persisted codec_fallback while the downgraded file
	// remains on disk until a replacement commits.
	if _, err := store.ResetFiles(ctx, FileReset{Kind: domain.ResourceAlbum, ID: "alb-12", SongIDs: []string{"song-down"}, Now: now.Add(time.Minute)}); err != nil {
		t.Fatalf("ResetFiles: %v", err)
	}
	resetFile, err := store.GetFile(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(resetFile.CodecFallback, rich) {
		t.Fatalf("after ResetFiles CodecFallback = %+v, want preserved %+v", resetFile.CodecFallback, rich)
	}

	// MarkFileDone with a clean replacement at the preferred codec clears codec_fallback.
	if err := store.MarkFileDone(ctx, key, FileOutcome{
		Codec: "alac", QualityLabel: "24-bit/48 kHz", BitDepth: 24, SampleRate: 48000,
		FileSize: 42000000, CodecFallback: nil, LyricsState: domain.LyricsNone, RunID: "run-fb-12-clean", Now: now.Add(2 * time.Minute),
	}); err != nil {
		t.Fatalf("MarkFileDone clean replacement: %v", err)
	}
	replacedFile, err := store.GetFile(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	if replacedFile.CodecFallback != nil {
		t.Fatalf("after clean MarkFileDone replacement CodecFallback = %+v, want nil", replacedFile.CodecFallback)
	}
}

func TestMigration12ScalesLinearlyOnLargeCleanHistory(t *testing.T) {
	t.Parallel()
	const cleanItems = 2500
	const stamp = "2026-11-08T00:00:00.000Z"

	seedCleanHistory := func(t *testing.T, withFallback bool) string {
		t.Helper()
		path := create10Database(t)
		raw, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		raw.SetMaxOpenConns(1)
		if err := migrateWith(context.Background(), raw, 11, migrationEnv{
			downloadsDir: "/music",
			now:          time.Date(2026, 11, 7, 0, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatal(err)
		}
		tx, err := raw.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO albums(id, name, artist_name, catalog_state, wanted_all, paused, priority, cover_state, artist_cover_state, tracks_wanted, tracks_done, tracks_failed, tracks_given_up, tracks_missing, state, added_at, updated_at)
			VALUES('alb-scale', 'Scale Album', 'Artist', 'ok', 1, 0, 1, 'done', 'off', ?, ?, 0, 0, 0, 'complete', ?, ?)`,
			cleanItems+1, cleanItems+1, stamp, stamp); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(`INSERT INTO runs(id, input, type, status, plan, scope, created_at, updated_at)
			VALUES('run-scale', 'https://music.apple.com/us/album/alb-scale', 'album', 'completed', '{"scope":"audio"}', 'audio', ?, ?)`,
			stamp, stamp); err != nil {
			t.Fatal(err)
		}
		itemStmt, err := tx.Prepare(`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, codec, bit_depth, sample_rate, file_size, slot, owner_kind, owner_id, created_at, updated_at)
			VALUES(?, 'run-scale', ?, 'song', ?, 'completed', 'alac', 24, 48000, 40000000, 'main', 'album', 'alb-scale', ?, ?)`)
		if err != nil {
			t.Fatal(err)
		}
		defer itemStmt.Close()
		evStmt, err := tx.Prepare(`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
			VALUES('run-scale', ?, 'item_completed', '', '', '{"codec":"alac","fallback_from":""}', ?)`)
		if err != nil {
			t.Fatal(err)
		}
		defer evStmt.Close()
		for i := range cleanItems {
			id := fmt.Sprintf("clean-%04d", i)
			songID := fmt.Sprintf("song-%04d", i)
			if _, err := itemStmt.Exec(id, songID, i+1, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if _, err := evStmt.Exec(id, stamp); err != nil {
				t.Fatal(err)
			}
		}
		if withFallback {
			// Include an item with empty owner_kind/owner_id to exercise the unowned
			// files propagation path alongside thousands of clean completions.
			if _, err := tx.Exec(`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, codec, bit_depth, sample_rate, file_size, slot, owner_kind, owner_id, created_at, updated_at)
				VALUES('item-unowned-fb', 'run-scale', 'song-unowned', 'song', ?, 'completed', 'aac-lc', 0, 44100, 7000000, 'main', '', '', ?, ?)`,
				cleanItems+1, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
				VALUES('run-scale', 'item-unowned-fb', 'codec_fallback', 'aac-lc', '', '{"from_codec":"alac","to_codec":"aac-lc","reason":"no enhanced hls"}', ?)`, stamp); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`INSERT INTO run_events(job_id, item_id, type, phase, message, payload, created_at)
				VALUES('run-scale', 'item-unowned-fb', 'item_completed', '', '', '{"codec":"aac-lc","fallback_from":"alac"}', ?)`, stamp); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(`INSERT INTO files(owner_kind, owner_id, song_id, slot, audio_state, lyrics_state, codec, quality_label, bit_depth, sample_rate, bitrate, file_size, path, failures, last_error, last_run_id, completed_at, updated_at)
				VALUES('album', 'alb-scale', 'song-unowned', 'main', 'done', 'none', 'aac-lc', '256Kbps', 0, 44100, 256000, 7000000, 'Artist/Scale Album/unowned.m4a', 0, '', 'run-scale', ?, ?)`, stamp, stamp); err != nil {
				t.Fatal(err)
			}
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return path
	}

	assertLinearPlans := func(t *testing.T, raw *sql.DB) {
		t.Helper()
		for _, tc := range []struct {
			name  string
			query string
		}{
			{
				name:  "fallbackExists",
				query: `SELECT EXISTS(SELECT 1 FROM run_events WHERE type = 'codec_fallback' AND item_id <> '' LIMIT 1)`,
			},
			{
				name:  "scanFallbackEvents",
				query: `SELECT item_id, payload FROM run_events WHERE type = 'codec_fallback' AND item_id <> '' ORDER BY id ASC`,
			},
			{
				name:  "scanCompletedEvents",
				query: `SELECT item_id, payload FROM run_events WHERE type = 'item_completed' AND item_id <> '' ORDER BY id ASC`,
			},
		} {
			plan := explainPlan(t, raw, tc.query)
			if !strings.Contains(plan, "idx_run_events_type_id") || strings.Contains(plan, "TEMP B-TREE") {
				t.Fatalf("%s query plan is not an indexed linear scan via idx_run_events_type_id:\n%s", tc.name, plan)
			}
		}
	}

	migrateV12Only := func(t *testing.T, path string) {
		t.Helper()
		raw, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer raw.Close()
		raw.SetMaxOpenConns(1)
		assertLinearPlans(t, raw)
		if err := migrateWith(context.Background(), raw, 12, migrationEnv{
			downloadsDir: "/music",
			now:          time.Date(2026, 11, 8, 0, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatalf("migrate schema 11 -> 12: %v", err)
		}
		if got := userVersion(t, raw); got != 12 {
			t.Fatalf("user_version after v12 step = %d, want 12", got)
		}
	}

	t.Run("zero fallback events short-circuits immediately", func(t *testing.T) {
		t.Parallel()
		path := seedCleanHistory(t, false)
		migrateV12Only(t, path)
		store, err := Open(path)
		if err != nil {
			t.Fatalf("open migrated schema 12: %v", err)
		}
		defer store.Close()
		if got := userVersion(t, store.db); got != latestSchemaVersion() {
			t.Fatalf("user_version = %d, want %d", got, latestSchemaVersion())
		}
	})

	t.Run("large clean history with one fallback backfills linearly", func(t *testing.T) {
		t.Parallel()
		path := seedCleanHistory(t, true)
		migrateV12Only(t, path)
		store, err := Open(path)
		if err != nil {
			t.Fatalf("open migrated schema 12: %v", err)
		}
		defer store.Close()
		file, err := store.GetFile(context.Background(), domain.FileKey{
			OwnerKind: domain.ResourceAlbum, OwnerID: "alb-scale", SongID: "song-unowned", Slot: domain.SlotMain,
		})
		if err != nil {
			t.Fatalf("GetFile unowned fallback: %v", err)
		}
		want := &domain.CodecFallback{
			RequestedCodec: "alac",
			ActualCodec:    "aac-lc",
			Reason:         "no enhanced hls",
			IsDowngrade:    true,
		}
		if !reflect.DeepEqual(file.CodecFallback, want) {
			t.Fatalf("unowned file CodecFallback = %+v, want %+v", file.CodecFallback, want)
		}
	})
}
