package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"amdl/internal/domain"
)

func TestMigrateTo17BackfillsQualityLabelAndEmbeddedVideoArtwork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "v16.db")

	// Build a schema v16 database using migrations up to 16.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	raw.SetMaxOpenConns(1)
	if err := migrateWith(ctx, raw, 16, migrationEnv{now: now}); err != nil {
		raw.Close()
		t.Fatalf("migrate to 16: %v", err)
	}
	ts := formatTime(now)
	stmts := []struct {
		q    string
		args []any
	}{
		{`INSERT INTO albums(id, name, artist_name, added_at, updated_at) VALUES('alb-1', 'Mixed', 'Artist', ?, ?)`, []any{ts, ts}},
		{`INSERT INTO tracks(album_id, song_id, kind, name, list_position, wanted) VALUES('alb-1', 'mv-1', 'music-video', 'Clip', 1, 1)`, nil},
		{`INSERT INTO playlists(id, name, added_at, updated_at) VALUES('pl.1', 'Mix', ?, ?)`, []any{ts, ts}},
		{`INSERT INTO playlist_tracks(playlist_id, song_id, kind, position, name) VALUES('pl.1', 'mv-2', 'music-video', 1, 'PClip')`, nil},
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, resource_kind, resource_id) VALUES('run-1', 'u', 'album', 'us', 'completed', 1, ?, ?, 'album', 'alb-1')`, []any{ts, ts}},
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, resource_kind, resource_id) VALUES('run-2', 'u', 'playlist', 'us', 'completed', 1, ?, ?, 'playlist', 'pl.1')`, []any{ts, ts}},
		{`INSERT INTO run_items(id, job_id, adam_id, kind, idx, title, artwork_url, status, codec, slot, owner_kind, owner_id, created_at, updated_at) VALUES('i1', 'run-1', 'mv-1', 'music-video', 1, 'Clip', 'https://example.test/{w}x{h}mv1.jpg', 'completed', 'hevc', 'main', 'album', 'alb-1', ?, ?)`, []any{ts, ts}},
		{`INSERT INTO run_items(id, job_id, adam_id, kind, idx, title, artwork_url, status, codec, slot, owner_kind, owner_id, created_at, updated_at) VALUES('i2', 'run-2', 'mv-2', 'music-video', 1, 'PClip', 'https://example.test/{w}x{h}mv2.jpg', 'completed', 'h264', 'main', 'playlist', 'pl.1', ?, ?)`, []any{ts, ts}},
		{`INSERT INTO files(owner_kind, owner_id, song_id, slot, audio_state, codec, quality_label, last_run_id, updated_at) VALUES('album', 'alb-1', 'mv-1', 'main', 'done', 'hevc', '2160p', 'run-1', ?)`, []any{ts}},
		{`INSERT INTO files(owner_kind, owner_id, song_id, slot, audio_state, codec, quality_label, last_run_id, updated_at) VALUES('playlist', 'pl.1', 'mv-2', 'main', 'done', 'h264', '1080p', 'run-2', ?)`, []any{ts}},
	}
	for _, st := range stmts {
		if _, err := raw.ExecContext(ctx, st.q, st.args...); err != nil {
			raw.Close()
			t.Fatalf("seed %s: %v", st.q, err)
		}
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	// Open migrates to latest (v17) and backfills quality_label + artwork_url.
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	if ver := userVersion(t, store.db); ver != latestSchemaVersion() {
		t.Fatalf("user_version = %d, want %d", ver, latestSchemaVersion())
	}

	items1, err := store.ListItems(ctx, "run-1")
	if err != nil || len(items1) != 1 || items1[0].QualityLabel != "2160p" {
		t.Fatalf("run-1 items = %+v (err=%v), want QualityLabel=2160p", items1, err)
	}
	tracks, err := store.ListAlbumTracks(ctx, "alb-1")
	if err != nil || len(tracks) != 1 || tracks[0].ArtworkURL != "https://example.test/{w}x{h}mv1.jpg" {
		t.Fatalf("album tracks = %+v (err=%v), want backfilled artwork_url", tracks, err)
	}
	pt, err := store.ListPlaylistTracks(ctx, "pl.1")
	if err != nil || len(pt) != 1 || pt[0].ArtworkURL != "https://example.test/{w}x{h}mv2.jpg" {
		t.Fatalf("playlist tracks = %+v (err=%v), want backfilled artwork_url", pt, err)
	}

	// Subsequent ApplyAlbumRead without artwork_url preserves persisted artwork_url.
	if err := store.ApplyAlbumRead(ctx, AlbumRead{
		Album:      domain.Album{ID: "alb-1", Name: "Mixed", ArtistName: "Artist"},
		Tracks:     []domain.Track{{SongID: "mv-1", Kind: "music-video", Name: "Clip"}},
		Storefront: "us",
		Now:        now.Add(time.Second),
	}); err != nil {
		t.Fatalf("ApplyAlbumRead: %v", err)
	}
	tracks, err = store.ListAlbumTracks(ctx, "alb-1")
	if err != nil || len(tracks) != 1 || tracks[0].ArtworkURL != "https://example.test/{w}x{h}mv1.jpg" {
		t.Fatalf("ApplyAlbumRead clobbered artwork_url: %+v (err=%v)", tracks, err)
	}

	// MarkFileDone stamps run_items.quality_label and UpdateItem with empty QualityLabel preserves it.
	if err := store.CreateJob(ctx, domain.Job{ID: "run-3", Input: "u", Type: "album", Status: domain.JobRunning, ResourceKind: domain.ResourceAlbum, ResourceID: "alb-1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := store.CreateItem(ctx, domain.JobItem{
		ID: "i3", JobID: "run-3", AdamID: "mv-1", Kind: "music-video", Index: 1,
		Title: "Clip", ArtworkURL: "https://example.test/{w}x{h}mv1-new.jpg", Status: domain.ItemCompleted,
		Codec: "hevc", Slot: domain.SlotMain, OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1",
		CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkFileDone(ctx, domain.FileKey{OwnerKind: domain.ResourceAlbum, OwnerID: "alb-1", SongID: "mv-1", Slot: domain.SlotMain}, FileOutcome{
		Path: "Artist/Mixed/01 Clip.m4v", Codec: "hevc", QualityLabel: "1080p HDR", FileSize: 99, RunID: "run-3", Now: now.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("MarkFileDone: %v", err)
	}
	// UpdateItem with empty QualityLabel must not wipe the stamped label.
	if err := store.UpdateItem(ctx, domain.JobItem{
		ID: "i3", JobID: "run-3", AdamID: "mv-1", Kind: "music-video", Index: 1,
		Title: "Clip", Status: domain.ItemCompleted, Codec: "hevc", UpdatedAt: now.Add(3 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	items3, err := store.ListItems(ctx, "run-3")
	if err != nil || len(items3) != 1 || items3[0].QualityLabel != "1080p HDR" {
		t.Fatalf("run-3 items = %+v (err=%v), want QualityLabel=1080p HDR", items3, err)
	}
	// CreateItem synced the new MV artwork onto tracks.
	tracks, err = store.ListAlbumTracks(ctx, "alb-1")
	if err != nil || len(tracks) != 1 || tracks[0].ArtworkURL != "https://example.test/{w}x{h}mv1-new.jpg" {
		t.Fatalf("CreateItem did not sync embedded MV artwork: %+v", tracks)
	}
}

func TestMigrateTo17QueryPlansIdempotencyAndLatestArtwork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	path := filepath.Join(t.TempDir(), "v16-perf.db")

	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	raw.SetMaxOpenConns(1)
	if err := migrateWith(ctx, raw, 16, migrationEnv{now: now}); err != nil {
		raw.Close()
		t.Fatalf("migrate to 16: %v", err)
	}

	// Seed an album + playlist with multiple historical MV run_items (older
	// inserted both before and after newer) plus 2,000 audio rows to verify
	// O(N log N) scaling and deterministic latest-updated_at selection.
	tx, err := raw.BeginTx(ctx, nil)
	if err != nil {
		raw.Close()
		t.Fatal(err)
	}
	t0 := formatTime(now)
	t1 := formatTime(now.Add(10 * time.Second))
	t2 := formatTime(now.Add(20 * time.Second))
	for _, st := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO albums(id, name, artist_name, added_at, updated_at) VALUES('alb-big', 'Big', 'Artist', ?, ?)`, []any{t0, t0}},
		{`INSERT INTO tracks(album_id, song_id, kind, name, list_position, wanted) VALUES('alb-big', 'mv-latest', 'music-video', 'Clip', 1, 1)`, nil},
		{`INSERT INTO playlists(id, name, added_at, updated_at) VALUES('pl.big', 'Mix', ?, ?)`, []any{t0, t0}},
		{`INSERT INTO playlist_tracks(playlist_id, song_id, kind, position, name) VALUES('pl.big', 'mv-pl-latest', 'music-video', 1, 'PClip')`, nil},
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, resource_kind, resource_id) VALUES('run-old', 'u', 'album', 'us', 'completed', 1, ?, ?, 'album', 'alb-big')`, []any{t0, t0}},
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, resource_kind, resource_id) VALUES('run-new', 'u', 'album', 'us', 'completed', 1, ?, ?, 'album', 'alb-big')`, []any{t2, t2}},
		// Insert newer MV item first, then older MV item after it, to confirm ORDER BY updated_at DESC picks newest regardless of insert order.
		{`INSERT INTO run_items(id, job_id, adam_id, kind, idx, title, artwork_url, status, codec, slot, owner_kind, owner_id, created_at, updated_at) VALUES('mv-i-new', 'run-new', 'mv-latest', 'music-video', 1, 'Clip', 'https://example.test/newest.jpg', 'completed', 'hevc', 'main', 'album', 'alb-big', ?, ?)`, []any{t2, t2}},
		{`INSERT INTO run_items(id, job_id, adam_id, kind, idx, title, artwork_url, status, codec, slot, owner_kind, owner_id, created_at, updated_at) VALUES('mv-i-old', 'run-old', 'mv-latest', 'music-video', 1, 'Clip', 'https://example.test/older.jpg', 'completed', 'h264', 'main', 'album', 'alb-big', ?, ?)`, []any{t0, t1}},
		{`INSERT INTO run_items(id, job_id, adam_id, kind, idx, title, artwork_url, status, codec, slot, owner_kind, owner_id, created_at, updated_at) VALUES('pl-i-old', 'run-old', 'mv-pl-latest', 'music-video', 1, 'PClip', 'https://example.test/pl-old.jpg', 'completed', 'h264', 'main', 'playlist', 'pl.big', ?, ?)`, []any{t0, t1}},
		{`INSERT INTO run_items(id, job_id, adam_id, kind, idx, title, artwork_url, status, codec, slot, owner_kind, owner_id, created_at, updated_at) VALUES('pl-i-new', 'run-new', 'mv-pl-latest', 'music-video', 1, 'PClip', 'https://example.test/pl-new.jpg', 'completed', 'hevc', 'main', 'playlist', 'pl.big', ?, ?)`, []any{t2, t2}},
	} {
		if _, err := tx.ExecContext(ctx, st.q, st.args...); err != nil {
			_ = tx.Rollback()
			raw.Close()
			t.Fatalf("seed %s: %v", st.q, err)
		}
	}
	insRun, err := tx.PrepareContext(ctx, `INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, resource_kind, resource_id) VALUES(?, 'u', 'album', 'us', 'completed', 1, ?, ?, 'album', 'alb-big')`)
	if err != nil {
		_ = tx.Rollback()
		raw.Close()
		t.Fatal(err)
	}
	insItem, err := tx.PrepareContext(ctx, `INSERT INTO run_items(id, job_id, adam_id, kind, idx, title, status, codec, slot, owner_kind, owner_id, created_at, updated_at) VALUES(?, ?, ?, 'song', 1, 'S', 'completed', 'alac', 'main', 'album', 'alb-big', ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		raw.Close()
		t.Fatal(err)
	}
	insFile, err := tx.PrepareContext(ctx, `INSERT INTO files(owner_kind, owner_id, song_id, slot, audio_state, codec, quality_label, last_run_id, updated_at) VALUES('album', 'alb-big', ?, 'main', 'done', 'alac', '24-bit/96 kHz', ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		raw.Close()
		t.Fatal(err)
	}
	const bulkRows = 2000
	for i := range bulkRows {
		runID := fmt.Sprintf("bulk-run-%d", i)
		songID := fmt.Sprintf("bulk-song-%d", i)
		itemID := fmt.Sprintf("bulk-item-%d", i)
		if _, err := insRun.ExecContext(ctx, runID, t0, t0); err != nil {
			t.Fatal(err)
		}
		if _, err := insItem.ExecContext(ctx, itemID, runID, songID, t0, t0); err != nil {
			t.Fatal(err)
		}
		if _, err := insFile.ExecContext(ctx, songID, runID, t0); err != nil {
			t.Fatal(err)
		}
	}
	_ = insRun.Close()
	_ = insItem.Close()
	_ = insFile.Close()
	if err := tx.Commit(); err != nil {
		raw.Close()
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	// Open migrates to v17.
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	// Verify EXPLAIN QUERY PLAN for all three backfill UPDATE statements:
	// none may perform a nested full-table SCAN (each must use indexed SEARCH).
	explainTx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer explainTx.Rollback()
	for _, ddl := range []string{backfillV17[0], backfillV17[1], backfillV17[5], backfillV17[6]} {
		if _, err := explainTx.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("setup temp table for EXPLAIN: %v", err)
		}
	}
	for name, q := range map[string]string{
		"run_items.quality_label":     backfillV17RunItemQualitySQL,
		"tracks.artwork_url":          backfillV17AlbumTrackArtworkSQL,
		"playlist_tracks.artwork_url": backfillV17PlaylistTrackArtworkSQL,
	} {
		rows, err := explainTx.QueryContext(ctx, "EXPLAIN QUERY PLAN "+q)
		if err != nil {
			t.Fatalf("EXPLAIN %s: %v", name, err)
		}
		var details []string
		scans := 0
		searches := 0
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			details = append(details, detail)
			upper := strings.ToUpper(detail)
			if strings.HasPrefix(upper, "SCAN ") {
				scans++
			}
			if strings.HasPrefix(upper, "SEARCH ") {
				searches++
			}
		}
		rows.Close()
		if scans > 1 || searches == 0 {
			t.Fatalf("EXPLAIN %s has quadratic or unindexed plan (scans=%d, searches=%d): %v", name, scans, searches, details)
		}
	}
	_ = explainTx.Rollback()

	// Verify latest updated_at won for both album and playlist MVs, and all
	// 2,000 bulk run_items received their quality_label.
	tracks, err := store.ListAlbumTracks(ctx, "alb-big")
	if err != nil || len(tracks) != 1 || tracks[0].ArtworkURL != "https://example.test/newest.jpg" {
		t.Fatalf("album MV artwork = %+v (err=%v), want newest.jpg", tracks, err)
	}
	pt, err := store.ListPlaylistTracks(ctx, "pl.big")
	if err != nil || len(pt) != 1 || pt[0].ArtworkURL != "https://example.test/pl-new.jpg" {
		t.Fatalf("playlist MV artwork = %+v (err=%v), want pl-new.jpg", pt, err)
	}
	var filled int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM run_items WHERE id LIKE 'bulk-item-%' AND quality_label = '24-bit/96 kHz'`).Scan(&filled); err != nil {
		t.Fatal(err)
	}
	if filled != bulkRows {
		t.Fatalf("backfilled bulk run_items = %d, want %d", filled, bulkRows)
	}

	// Verify idempotency: running migrateTo17 again inside a transaction
	// succeeds cleanly and leaves no temp tables behind.
	idempTx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateTo17(ctx, idempTx, migrationEnv{now: now}); err != nil {
		_ = idempTx.Rollback()
		t.Fatalf("second migrateTo17 failed: %v", err)
	}
	if err := idempTx.Commit(); err != nil {
		t.Fatal(err)
	}
	var leftover int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_temp_master WHERE name LIKE '_tmp_v17_%'`).Scan(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != 0 {
		t.Fatalf("leftover temp tables after migrateTo17 = %d, want 0", leftover)
	}
}
