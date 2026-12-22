package db

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"amdl/internal/domain"
)

func legacyActivitySQL(kind domain.ResourceKind) string {
	return `COALESCE((SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = '` + string(kind) +
		`' AND a.resource_id = r.id), r.added_at)`
}

func assertActivityMatchesLegacy(t *testing.T, store *Store, kind domain.ResourceKind) {
	t.Helper()
	ctx := context.Background()
	table, err := recordTable(kind)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := store.readDB.QueryContext(ctx, `SELECT r.id, r.activity_at, `+legacyActivitySQL(kind)+` FROM `+table+` r ORDER BY r.id`)
	if err != nil {
		t.Fatalf("compare %s activity_at: %v", kind, err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, got, want string
		if err := rows.Scan(&id, &got, &want); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s %s: stored activity_at = %q, want legacy %q", kind, id, got, want)
		}
		apiAt, err := store.RecordActivity(ctx, kind, id)
		if err != nil {
			t.Fatalf("RecordActivity(%s, %s): %v", kind, id, err)
		}
		if !apiAt.Equal(parseTime(want)) {
			t.Errorf("RecordActivity(%s, %s) = %v, want %v", kind, id, apiAt, parseTime(want))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateTo19BackfillsActivityAtAndIdempotency(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	base := mustTime(t, "2026-11-01T10:00:00Z")
	path := filepath.Join(t.TempDir(), "v18.db")

	// Build a schema v18 database.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	raw.SetMaxOpenConns(1)
	if err := migrateWith(ctx, raw, 18, migrationEnv{now: base}); err != nil {
		raw.Close()
		t.Fatalf("migrate to 18: %v", err)
	}

	ts := func(d time.Duration) string { return formatTime(base.Add(d)) }
	stmts := []struct {
		q    string
		args []any
	}{
		// Albums: no runs, queued run (NULL finished_at), multiple runs with finished_at < updated_at, run earlier than added_at.
		{`INSERT INTO albums(id, name, artist_name, added_at, updated_at) VALUES('alb-norun', 'NoRun', 'A', ?, ?)`, []any{ts(5 * time.Minute), ts(5 * time.Minute)}},
		{`INSERT INTO albums(id, name, artist_name, added_at, updated_at) VALUES('alb-queued', 'Queued', 'A', ?, ?)`, []any{ts(1 * time.Minute), ts(1 * time.Minute)}},
		{`INSERT INTO albums(id, name, artist_name, added_at, updated_at) VALUES('alb-multi', 'Multi', 'A', ?, ?)`, []any{ts(2 * time.Minute), ts(2 * time.Minute)}},
		{`INSERT INTO albums(id, name, artist_name, added_at, updated_at) VALUES('alb-older-run', 'OlderRun', 'A', ?, ?)`, []any{ts(10 * time.Minute), ts(10 * time.Minute)}},
		// Playlists: no runs + finished run.
		{`INSERT INTO playlists(id, name, added_at, updated_at) VALUES('pl.norun', 'PNoRun', ?, ?)`, []any{ts(3 * time.Minute), ts(3 * time.Minute)}},
		{`INSERT INTO playlists(id, name, added_at, updated_at) VALUES('pl.done', 'PDone', ?, ?)`, []any{ts(1 * time.Minute), ts(1 * time.Minute)}},
		// Music videos: no runs + active run.
		{`INSERT INTO music_videos(id, name, artist_name, added_at, updated_at) VALUES('mv-norun', 'MVNoRun', 'A', ?, ?)`, []any{ts(4 * time.Minute), ts(4 * time.Minute)}},
		{`INSERT INTO music_videos(id, name, artist_name, added_at, updated_at) VALUES('mv-active', 'MVActive', 'A', ?, ?)`, []any{ts(1 * time.Minute), ts(1 * time.Minute)}},

		// Runs.
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, finished_at, resource_kind, resource_id)
			VALUES('r-alb-q', 'u', 'album', 'us', 'queued', 1, ?, ?, NULL, 'album', 'alb-queued')`, []any{ts(20 * time.Minute), ts(25 * time.Minute)}},
		// alb-multi has an older finished run and a newer run whose finished_at (30m) < updated_at (35m): finished_at must win.
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, finished_at, resource_kind, resource_id)
			VALUES('r-alb-m1', 'u', 'album', 'us', 'completed', 1, ?, ?, ?, 'album', 'alb-multi')`, []any{ts(10 * time.Minute), ts(12 * time.Minute), ts(12 * time.Minute)}},
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, finished_at, resource_kind, resource_id)
			VALUES('r-alb-m2', 'u', 'album', 'us', 'failed', 1, ?, ?, ?, 'album', 'alb-multi')`, []any{ts(20 * time.Minute), ts(35 * time.Minute), ts(30 * time.Minute)}},
		// alb-older-run has a run earlier than added_at: COALESCE(MAX(...), added_at) picks the run's timestamp.
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, finished_at, resource_kind, resource_id)
			VALUES('r-alb-old', 'u', 'album', 'us', 'completed', 1, ?, ?, ?, 'album', 'alb-older-run')`, []any{ts(1 * time.Minute), ts(2 * time.Minute), ts(2 * time.Minute)}},
		// Playlist run.
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, finished_at, resource_kind, resource_id)
			VALUES('r-pl-1', 'u', 'playlist', 'us', 'completed', 1, ?, ?, ?, 'playlist', 'pl.done')`, []any{ts(15 * time.Minute), ts(19 * time.Minute), ts(18 * time.Minute)}},
		// Music video run.
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, finished_at, resource_kind, resource_id)
			VALUES('r-mv-1', 'u', 'music-video', 'us', 'running', 1, ?, ?, NULL, 'music-video', 'mv-active')`, []any{ts(15 * time.Minute), ts(22 * time.Minute)}},
		// Detached run (resource_id IS NULL) must be ignored cleanly.
		{`INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, finished_at, resource_kind, resource_id)
			VALUES('r-detached', 'u', 'album', 'us', 'completed', 1, ?, ?, ?, NULL, NULL)`, []any{ts(90 * time.Minute), ts(90 * time.Minute), ts(90 * time.Minute)}},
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

	// Open migrates from v18 to v19.
	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	if ver := userVersion(t, store.db); ver != latestSchemaVersion() {
		t.Fatalf("user_version = %d, want %d", ver, latestSchemaVersion())
	}

	for _, kind := range []domain.ResourceKind{domain.ResourceAlbum, domain.ResourcePlaylist, domain.ResourceMusicVideo} {
		assertActivityMatchesLegacy(t, store, kind)
	}

	// Verify exact ordering via ListAlbums with SortActivity.
	albums, total, err := store.ListAlbums(ctx, RecordFilter{Sort: SortActivity, Now: base})
	must(t, err)
	if total != 4 {
		t.Fatalf("total albums = %d, want 4", total)
	}
	gotAlbumIDs := []string{albums[0].Record.ID, albums[1].Record.ID, albums[2].Record.ID, albums[3].Record.ID}
	wantAlbumIDs := []string{"alb-multi", "alb-queued", "alb-norun", "alb-older-run"}
	if !slices.Equal(gotAlbumIDs, wantAlbumIDs) {
		t.Fatalf("SortActivity album order = %v, want %v", gotAlbumIDs, wantAlbumIDs)
	}
	if !albums[0].ActivityAt.Equal(base.Add(30 * time.Minute)) {
		t.Errorf("alb-multi ActivityAt = %v, want %v (finished_at, not updated_at)", albums[0].ActivityAt, base.Add(30*time.Minute))
	}

	// Verify EXPLAIN QUERY PLAN for backfill UPDATE statements: no nested full-table scans.
	explainTx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer explainTx.Rollback()
	for _, ddl := range []string{schemaV19[1], schemaV19[2]} {
		if _, err := explainTx.ExecContext(ctx, ddl); err != nil {
			t.Fatalf("setup temp table for EXPLAIN: %v", err)
		}
	}
	for name, q := range map[string]string{
		"albums.activity_at":       backfillV19AlbumActivitySQL,
		"playlists.activity_at":    backfillV19PlaylistActivitySQL,
		"music_videos.activity_at": backfillV19MusicVideoActivitySQL,
	} {
		rows, err := explainTx.QueryContext(ctx, "EXPLAIN QUERY PLAN "+q)
		if err != nil {
			t.Fatalf("EXPLAIN %s: %v", name, err)
		}
		var details []string
		scans, searches := 0, 0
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

	// Verify idempotency: running migrateTo19 a second time succeeds and leaves no temp tables.
	idempTx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateTo19(ctx, idempTx, migrationEnv{now: base}); err != nil {
		_ = idempTx.Rollback()
		t.Fatalf("second migrateTo19 failed: %v", err)
	}
	if err := idempTx.Commit(); err != nil {
		t.Fatal(err)
	}
	var leftover int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_temp_master WHERE name LIKE '_tmp_v19_%'`).Scan(&leftover); err != nil {
		t.Fatal(err)
	}
	if leftover != 0 {
		t.Fatalf("leftover temp tables after migrateTo19 = %d, want 0", leftover)
	}
	for _, kind := range []domain.ResourceKind{domain.ResourceAlbum, domain.ResourcePlaylist, domain.ResourceMusicVideo} {
		assertActivityMatchesLegacy(t, store, kind)
	}
}

func TestActivityAtTriggersStayInSync(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	t0 := mustTime(t, "2026-11-01T10:00:00Z")

	// Add two records of each kind so we can test insert, conflict update, run lifecycle, delete, detach, and retarget.
	for _, id := range []string{"alb-a", "alb-b"} {
		_, err := store.AddAlbum(ctx, AlbumAdd{ID: id, WantedAll: true, Source: domain.SourceManual, Now: t0})
		must(t, err)
	}
	for _, id := range []string{"pl-a", "pl-b"} {
		_, err := store.AddPlaylist(ctx, PlaylistAdd{ID: id, Source: domain.SourceManual, Now: t0})
		must(t, err)
	}
	for _, id := range []string{"mv-a", "mv-b"} {
		_, err := store.AddMusicVideo(ctx, MusicVideoAdd{ID: id, Source: domain.SourceManual, Now: t0})
		must(t, err)
	}

	// Re-adding (conflict update) with a later timestamp must leave activity_at unchanged.
	_, err := store.AddAlbum(ctx, AlbumAdd{ID: "alb-a", WantedAll: true, Source: domain.SourceManual, Now: t0.Add(5 * time.Minute)})
	must(t, err)
	_, err = store.AddPlaylist(ctx, PlaylistAdd{ID: "pl-a", Source: domain.SourceManual, Now: t0.Add(5 * time.Minute)})
	must(t, err)
	_, err = store.AddMusicVideo(ctx, MusicVideoAdd{ID: "mv-a", Source: domain.SourceManual, Now: t0.Add(5 * time.Minute)})
	must(t, err)

	for _, kind := range []domain.ResourceKind{domain.ResourceAlbum, domain.ResourcePlaylist, domain.ResourceMusicVideo} {
		assertActivityMatchesLegacy(t, store, kind)
	}

	// Exercise CreateJob -> UpdateJob -> FinalizeJob -> second CreateJob -> DeleteJob -> DeleteJob for every kind.
	cases := []struct {
		kind domain.ResourceKind
		typ  string
		a, b string
	}{
		{domain.ResourceAlbum, "album", "alb-a", "alb-b"},
		{domain.ResourcePlaylist, "playlist", "pl-a", "pl-b"},
		{domain.ResourceMusicVideo, "music-video", "mv-a", "mv-b"},
	}

	for _, tc := range cases {
		run1ID := "run-" + tc.a + "-1"
		run2ID := "run-" + tc.a + "-2"

		// 1. CreateJob (queued, finished_at NULL).
		j1 := domain.Job{
			ID: run1ID, Input: "x", Type: tc.typ, Status: domain.JobQueued,
			ResourceKind: tc.kind, ResourceID: tc.a,
			CreatedAt: t0.Add(10 * time.Minute), UpdatedAt: t0.Add(10 * time.Minute),
		}
		must(t, store.CreateJob(ctx, j1))
		assertActivityMatchesLegacy(t, store, tc.kind)

		// 2. UpdateJob (running, bumped UpdatedAt).
		j1.Status = domain.JobRunning
		j1.UpdatedAt = t0.Add(15 * time.Minute)
		must(t, store.UpdateJob(ctx, j1))
		assertActivityMatchesLegacy(t, store, tc.kind)

		// 3. FinalizeJob with FinishedAt earlier than UpdatedAt.
		finished1 := t0.Add(12 * time.Minute)
		j1.Status = domain.JobFailed
		j1.FinishedAt = &finished1
		j1.UpdatedAt = t0.Add(20 * time.Minute)
		_, err := store.FinalizeJob(ctx, j1, domain.Event{JobID: j1.ID, Type: domain.EventJobFailed, CreatedAt: j1.UpdatedAt})
		must(t, err)
		assertActivityMatchesLegacy(t, store, tc.kind)
		at, err := store.RecordActivity(ctx, tc.kind, tc.a)
		must(t, err)
		if !at.Equal(finished1) {
			t.Fatalf("%s %s activity after FinalizeJob = %v, want %v", tc.kind, tc.a, at, finished1)
		}

		// 4. Create a second newer run on record A.
		j2 := domain.Job{
			ID: run2ID, Input: "x", Type: tc.typ, Status: domain.JobCompleted,
			ResourceKind: tc.kind, ResourceID: tc.a,
			CreatedAt: t0.Add(25 * time.Minute), UpdatedAt: t0.Add(25 * time.Minute),
		}
		finished2 := t0.Add(25 * time.Minute)
		j2.FinishedAt = &finished2
		must(t, store.CreateJob(ctx, j2))
		assertActivityMatchesLegacy(t, store, tc.kind)

		// 5. Retarget run2 from record A to record B via UPDATE runs: both OLD (A) and NEW (B) must recompute.
		_, err = store.db.ExecContext(ctx, `UPDATE runs SET resource_id = ? WHERE id = ?`, tc.b, run2ID)
		must(t, err)
		assertActivityMatchesLegacy(t, store, tc.kind)
		atA, err := store.RecordActivity(ctx, tc.kind, tc.a)
		must(t, err)
		atB, err := store.RecordActivity(ctx, tc.kind, tc.b)
		must(t, err)
		if !atA.Equal(finished1) || !atB.Equal(finished2) {
			t.Fatalf("%s after retarget: A=%v (want %v), B=%v (want %v)", tc.kind, atA, finished1, atB, finished2)
		}

		// 6. Detach run2 from record B (resource_kind/resource_id -> NULL): B restores added_at.
		_, err = store.db.ExecContext(ctx, `UPDATE runs SET resource_kind = NULL, resource_id = NULL WHERE id = ?`, run2ID)
		must(t, err)
		assertActivityMatchesLegacy(t, store, tc.kind)
		atB, err = store.RecordActivity(ctx, tc.kind, tc.b)
		must(t, err)
		if !atB.Equal(t0) {
			t.Fatalf("%s %s after detach = %v, want added_at %v", tc.kind, tc.b, atB, t0)
		}

		// 7. Delete run1 via DeleteJob (exercises deleteRun): A restores added_at.
		_, err = store.DeleteJob(ctx, run1ID)
		must(t, err)
		assertActivityMatchesLegacy(t, store, tc.kind)
		atA, err = store.RecordActivity(ctx, tc.kind, tc.a)
		must(t, err)
		if !atA.Equal(t0) {
			t.Fatalf("%s %s after DeleteJob = %v, want added_at %v", tc.kind, tc.a, atA, t0)
		}
	}

	// 8. Exercise detachRunsOfMissingRecord (via tx) with triggers installed.
	must(t, store.CreateJob(ctx, domain.Job{
		ID: "run-orphan", Input: "x", Type: "album", Status: domain.JobFailed,
		ResourceKind: domain.ResourceAlbum, ResourceID: "alb-missing",
		CreatedAt: t0.Add(time.Hour), UpdatedAt: t0.Add(time.Hour),
	}))
	tx, err := store.db.BeginTx(ctx, nil)
	must(t, err)
	must(t, detachRunsOfMissingRecord(ctx, tx, domain.ResourceAlbum, "alb-missing"))
	must(t, tx.Commit())
	var orphanKind, orphanID sql.NullString
	must(t, store.db.QueryRowContext(ctx, `SELECT resource_kind, resource_id FROM runs WHERE id = 'run-orphan'`).Scan(&orphanKind, &orphanID))
	if orphanKind.Valid || orphanID.Valid {
		t.Fatalf("orphan run not detached: kind=%v id=%v", orphanKind, orphanID)
	}
}

func TestSortActivityQueryPlanUsesIndex(t *testing.T) {
	t.Parallel()
	store := openStore(t)
	ctx := context.Background()
	now := mustTime(t, "2026-11-01T10:00:00Z")

	// Seed a few rows so SQLite has representative tables.
	for i := range 5 {
		id := fmt.Sprintf("rec-%d", i)
		ts := now.Add(time.Duration(i) * time.Minute)
		_, err := store.AddAlbum(ctx, AlbumAdd{ID: id, WantedAll: true, Source: domain.SourceManual, Now: ts})
		must(t, err)
		_, err = store.AddPlaylist(ctx, PlaylistAdd{ID: id, Source: domain.SourceManual, Now: ts})
		must(t, err)
		_, err = store.AddMusicVideo(ctx, MusicVideoAdd{ID: id, Source: domain.SourceManual, Now: ts})
		must(t, err)
	}

	cases := []struct {
		kind      domain.ResourceKind
		table     string
		columns   string
		wantIndex string
	}{
		{domain.ResourceAlbum, "albums", albumColumns, "idx_albums_activity_at"},
		{domain.ResourcePlaylist, "playlists", playlistColumns, "idx_playlists_activity_at"},
		{domain.ResourceMusicVideo, "music_videos", musicVideoColumns, "idx_music_videos_activity_at"},
	}

	for _, tc := range cases {
		t.Run(string(tc.kind), func(t *testing.T) {
			f := RecordFilter{Sort: SortActivity, Limit: 100, Now: now}
			where, args, err := recordWhere(tc.kind, f)
			must(t, err)
			q, qArgs, err := listRecordsQuery(tc.kind, tc.table, tc.columns, f, where, args)
			must(t, err)

			rows, err := store.readDB.QueryContext(ctx, "EXPLAIN QUERY PLAN "+q, qArgs...)
			must(t, err)
			defer rows.Close()

			var details []string
			usedActivityIdx := false
			correlatedSubqueries := 0
			for rows.Next() {
				var id, parent, notused int
				var detail string
				must(t, rows.Scan(&id, &parent, &notused, &detail))
				details = append(details, detail)
				upper := strings.ToUpper(detail)
				if strings.Contains(detail, tc.wantIndex) {
					usedActivityIdx = true
				}
				if strings.Contains(upper, "USE TEMP B-TREE FOR ORDER BY") {
					t.Errorf("%s SortActivity plan uses temp B-tree sort: %v", tc.kind, details)
				}
				if upper == "SCAN R" || strings.HasPrefix(upper, "SCAN R ") && !strings.Contains(upper, "USING INDEX") && !strings.Contains(upper, "USING COVERING INDEX") {
					t.Errorf("%s SortActivity plan does unindexed SCAN r: %v", tc.kind, details)
				}
				if strings.Contains(upper, "CORRELATED SCALAR SUBQUERY") {
					correlatedSubqueries++
				}
			}
			must(t, rows.Err())
			if !usedActivityIdx {
				t.Errorf("%s SortActivity plan did not use %s: %v", tc.kind, tc.wantIndex, details)
			}
			if correlatedSubqueries > 1 {
				t.Errorf("%s SortActivity plan has %d correlated scalar subqueries (want <= 1 for active job only): %v", tc.kind, correlatedSubqueries, details)
			}
		})
	}

	// Verify the trigger subquery uses the covering partial index idx_runs_resource_activity.
	rows, err := store.readDB.QueryContext(ctx, `EXPLAIN QUERY PLAN SELECT MAX(COALESCE(a.finished_at, a.updated_at)) FROM runs a WHERE a.resource_kind = 'album' AND a.resource_id = 'rec-1'`)
	must(t, err)
	defer rows.Close()
	var subDetails []string
	usedCovering := false
	for rows.Next() {
		var id, parent, notused int
		var detail string
		must(t, rows.Scan(&id, &parent, &notused, &detail))
		subDetails = append(subDetails, detail)
		if strings.Contains(detail, "idx_runs_resource_activity") && strings.Contains(strings.ToUpper(detail), "COVERING INDEX") {
			usedCovering = true
		}
	}
	must(t, rows.Err())
	if !usedCovering {
		t.Errorf("trigger MAX(COALESCE(finished_at, updated_at)) subquery did not use COVERING INDEX idx_runs_resource_activity: %v", subDetails)
	}
}

func BenchmarkListAlbumsSortActivityVsAdded(b *testing.B) {
	ctx := context.Background()
	base := time.Date(2026, 11, 1, 10, 0, 0, 0, time.UTC)

	for _, nAlbums := range []int{500, 2000, 5000} {
		b.Run(fmt.Sprintf("albums=%d_runs=%d", nAlbums, nAlbums*4), func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "bench.db")
			store, err := Open(path)
			if err != nil {
				b.Fatal(err)
			}
			defer store.Close()

			tx, err := store.db.BeginTx(ctx, nil)
			if err != nil {
				b.Fatal(err)
			}
			insAlbum, err := tx.PrepareContext(ctx, `INSERT INTO albums(id, name, artist_name, added_at, updated_at, activity_at) VALUES(?, ?, 'Artist', ?, ?, ?)`)
			if err != nil {
				b.Fatal(err)
			}
			insRun, err := tx.PrepareContext(ctx, `INSERT INTO runs(id, input, type, storefront, status, total_items, created_at, updated_at, finished_at, resource_kind, resource_id)
				VALUES(?, 'u', 'album', 'us', 'completed', 1, ?, ?, ?, 'album', ?)`)
			if err != nil {
				b.Fatal(err)
			}
			for i := range nAlbums {
				albID := fmt.Sprintf("alb-%05d", i)
				added := formatTime(base.Add(time.Duration(i) * time.Second))
				if _, err := insAlbum.ExecContext(ctx, albID, "Album "+albID, added, added, added); err != nil {
					b.Fatal(err)
				}
				for r := range 4 {
					runID := fmt.Sprintf("run-%05d-%d", i, r)
					at := formatTime(base.Add(time.Duration(i*4+r) * time.Second))
					if _, err := insRun.ExecContext(ctx, runID, at, at, at, albID); err != nil {
						b.Fatal(err)
					}
				}
			}
			_ = insAlbum.Close()
			_ = insRun.Close()
			if err := tx.Commit(); err != nil {
				b.Fatal(err)
			}

			for _, sort := range []RecordSort{SortAdded, SortActivity} {
				b.Run("sort="+string(sort), func(b *testing.B) {
					f := RecordFilter{Sort: sort, Limit: 100, Now: base}
					b.ResetTimer()
					for range b.N {
						items, total, err := store.ListAlbums(ctx, f)
						if err != nil {
							b.Fatal(err)
						}
						if total != nAlbums || len(items) != 100 {
							b.Fatalf("got %d of %d, want 100 of %d", len(items), total, nAlbums)
						}
					}
				})
			}
		})
	}
}
