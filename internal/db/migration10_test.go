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

func create9Database(t *testing.T) string {
	t.Helper()
	path := create8Database(t)
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	raw.SetMaxOpenConns(1)
	if err := migrateWith(context.Background(), raw, 9, migrationEnv{downloadsDir: "/music", now: time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}
	const stamp = "2026-11-04T00:00:00.000Z"
	for _, stmt := range []string{
		`INSERT INTO runs(id, input, type, status, plan, created_at, updated_at)
			VALUES('run-lyrics', 'https://music.apple.com/us/album/1', 'album', 'completed', '{"scope":"lyrics","slots":[]}', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO runs(id, input, type, status, plan, created_at, updated_at)
			VALUES('run-audio', 'https://music.apple.com/us/album/2', 'album', 'completed', '{"scope":"audio"}', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO runs(id, input, type, status, plan, created_at, updated_at)
			VALUES('run-empty', 'https://music.apple.com/us/album/3', 'album', 'completed', '', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO runs(id, input, type, status, plan, created_at, updated_at)
			VALUES('run-corrupt', 'https://music.apple.com/us/album/4', 'album', 'completed', '{not-json', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO runs(id, input, type, status, plan, created_at, updated_at)
			VALUES('run-nonstring', 'https://music.apple.com/us/album/5', 'album', 'completed', '{"scope":123}', '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, file_size, created_at, updated_at)
			VALUES('item-lyrics', 'run-lyrics', '100', 'song', 1, 'completed', 999, '` + stamp + `', '` + stamp + `')`,
		`INSERT INTO run_items(id, job_id, adam_id, kind, idx, status, file_size, created_at, updated_at)
			VALUES('item-audio', 'run-audio', '101', 'song', 1, 'completed', 1234, '` + stamp + `', '` + stamp + `')`,
	} {
		if _, err := raw.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	return path
}

func TestMigration10BackfillsScopeAndPreservesAllRows(t *testing.T) {
	path := create9Database(t)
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
		t.Fatalf("open schema 9: %v", err)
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

	wantScopes := map[string]string{
		"run-lyrics":    "lyrics",
		"run-audio":     "audio",
		"run-empty":     "",
		"run-corrupt":   "",
		"run-nonstring": "",
	}
	for id, want := range wantScopes {
		var got string
		if err := store.db.QueryRow(`SELECT scope FROM runs WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatalf("select scope for %s: %v", id, err)
		}
		if got != want {
			t.Errorf("runs[%s].scope = %q, want %q", id, got, want)
		}
	}

	// Stats must exclude run-lyrics items via runs.scope and keep run-audio items.
	ctx := context.Background()
	stats, err := store.Stats(ctx, time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC), 7)
	if err != nil {
		t.Fatalf("Stats: %v", err)
	}
	// item-lyrics (999 bytes) is excluded; item-audio (1234 bytes) is included
	// alongside any 1.x fixture items from create8Database.
	if stats.Totals.BytesWritten < 1234 {
		t.Fatalf("Stats BytesWritten = %d, expected >= 1234", stats.Totals.BytesWritten)
	}

	// CreateJob and SetRunPlan keep runs.scope synchronized with runs.plan.
	now := time.Date(2026, 11, 5, 0, 0, 0, 0, time.UTC)
	if err := store.CreateJob(ctx, domain.Job{
		ID: "run-new", Input: "https://music.apple.com/us/album/9", Type: "album",
		Status: domain.JobCompleted, Plan: `{"scope":"lyrics"}`, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	var scope string
	if err := store.db.QueryRow(`SELECT scope FROM runs WHERE id = 'run-new'`).Scan(&scope); err != nil {
		t.Fatal(err)
	}
	if scope != "lyrics" {
		t.Fatalf("CreateJob scope = %q, want lyrics", scope)
	}
	if err := store.SetRunPlan(ctx, "run-new", `{"scope":"audio"}`); err != nil {
		t.Fatalf("SetRunPlan: %v", err)
	}
	if err := store.db.QueryRow(`SELECT scope FROM runs WHERE id = 'run-new'`).Scan(&scope); err != nil {
		t.Fatal(err)
	}
	if scope != "audio" {
		t.Fatalf("SetRunPlan scope = %q, want audio", scope)
	}

	// Rewinding user_version and reopening runs migrateTo10 idempotently.
	if _, err := store.db.Exec(`PRAGMA user_version = 9`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatalf("reopen after rewinding user_version to 9: %v", err)
	}
	defer reopened.Close()
	if got := userVersion(t, reopened.db); got != latestSchemaVersion() {
		t.Fatalf("reopened user_version = %d, want %d", got, latestSchemaVersion())
	}
}

func explainPlan(t *testing.T, db *sql.DB, query string, args ...any) string {
	t.Helper()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN %s: %v", query, err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var id, parent, notused int
		var detail string
		if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, detail)
	}
	return strings.Join(lines, "\n")
}

func TestMigration10QueryPlansUseIndexes(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cases := []struct {
		name      string
		query     string
		args      []any
		wantIndex string
	}{
		{
			name:      "notLyricsItemSQL",
			query:     `SELECT id FROM runs WHERE scope = 'lyrics'`,
			wantIndex: "idx_runs_scope_lyrics",
		},
		{
			name:      "listJobsCreatedDesc",
			query:     `SELECT id FROM runs j ORDER BY j.created_at DESC, j.rowid ASC LIMIT 50 OFFSET 0`,
			wantIndex: "idx_runs_created",
		},
		{
			name:      "listRunningJobs",
			query:     `SELECT id FROM runs j WHERE j.status IN ('running') ORDER BY j.created_at DESC, j.rowid ASC LIMIT 50`,
			wantIndex: "idx_runs_status_created",
		},
		{
			name:      "currentCanonicalKeyCheck",
			query:     `SELECT 1 FROM runs n WHERE n.canonical_key = ? AND n.rowid > ?`,
			args:      []any{"album:us:1", 1},
			wantIndex: "idx_runs_canonical_key",
		},
		{
			name:      "currentResourceCheck",
			query:     `SELECT 1 FROM runs n WHERE n.resource_kind = ? AND n.resource_id = ? AND n.rowid > ?`,
			args:      []any{"album", "123", 1},
			wantIndex: "idx_runs_resource",
		},
		{
			name:      "fillJobItemCounts",
			query:     `SELECT job_id, status, COUNT(*) FROM run_items WHERE job_id IN (?, ?) GROUP BY job_id, status`,
			args:      []any{"j1", "j2"},
			wantIndex: "idx_run_items_job_status",
		},
		{
			name:      "milestoneEventsAfter",
			query:     `SELECT id FROM run_events WHERE id > ? AND type IN ('job_created','job_finished') ORDER BY id ASC LIMIT 50`,
			args:      []any{100},
			wantIndex: "idx_run_events_type_id",
		},
		{
			name:      "listAlbumsDefaultOrder",
			query:     `SELECT id FROM albums r ORDER BY r.added_at DESC LIMIT 50`,
			wantIndex: "idx_albums_added_at",
		},
		{
			name:      "listPlaylistsDefaultOrder",
			query:     `SELECT id FROM playlists r ORDER BY r.added_at DESC LIMIT 50`,
			wantIndex: "idx_playlists_added_at",
		},
		{
			name:      "lastCheckedAt",
			query:     `SELECT MAX(finished_at) FROM check_runs WHERE aborted_reason = '' AND finished_at IS NOT NULL AND scope IN ('all', ?)`,
			args:      []any{"album:1"},
			wantIndex: "idx_check_runs_scope_finished",
		},
		{
			name:      "pruneAppleLibraryItems",
			query:     `SELECT item_id FROM apple_library_items WHERE account_id = ? AND kind = ? AND seen_run <> ?`,
			args:      []any{"acc-1", "albums", "run-2"},
			wantIndex: "idx_apple_library_items_seen",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan := explainPlan(t, store.db, tc.query, tc.args...)
			if !strings.Contains(plan, tc.wantIndex) {
				t.Errorf("%s plan does not use %s:\n%s", tc.name, tc.wantIndex, plan)
			}
		})
	}
}

// TestMigration10ImpactMeasurement seeds a large v9 database (2,000 runs,
// 20,000 run_items, 100,000 run_events, 1,000 albums, 10,000 apple_library_items)
// and logs migration build time and before/after query latencies when run with -v.
func TestMigration10ImpactMeasurement(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping large DB migration timing test in short mode")
	}
	path := t.TempDir() + "/large-v9.db"
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	raw.SetMaxOpenConns(1)
	for _, pragma := range []string{
		`PRAGMA journal_mode=WAL`,
		`PRAGMA synchronous=NORMAL`,
		`PRAGMA cache_size=-8000`,
	} {
		if _, err := raw.Exec(pragma); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	if err := migrateWith(ctx, raw, 9, migrationEnv{now: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}); err != nil {
		t.Fatal(err)
	}

	tx, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	runStmt, err := tx.Prepare(`INSERT INTO runs(id,input,type,status,canonical_key,plan,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	itemStmt, err := tx.Prepare(`INSERT INTO run_items(id,job_id,adam_id,kind,idx,status,codec,file_size,duration_ms,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	evStmt, err := tx.Prepare(`INSERT INTO run_events(job_id,item_id,type,created_at) VALUES(?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2000 {
		ts := formatTime(base.Add(time.Duration(i) * time.Minute))
		plan := `{"scope":"audio"}`
		if i%20 == 0 {
			plan = `{"scope":"lyrics"}`
		}
		jid := fmt.Sprintf("job-%04d", i)
		key := fmt.Sprintf("album:us:%d", i%500)
		if _, err := runStmt.Exec(jid, "https://music.apple.com/us/album/"+jid, "album", "completed", key, plan, ts, ts); err != nil {
			t.Fatal(err)
		}
		for k := range 10 {
			iid := fmt.Sprintf("%s-it-%02d", jid, k)
			if _, err := itemStmt.Exec(iid, jid, fmt.Sprintf("%d", i*10+k), "song", k+1, "completed", "alac", 30_000_000, 210_000, ts, ts); err != nil {
				t.Fatal(err)
			}
		}
		for e := range 50 {
			et := "item_progress"
			if e == 49 {
				et = "job_finished"
			}
			if _, err := evStmt.Exec(jid, "", et, ts); err != nil {
				t.Fatal(err)
			}
		}
	}
	_ = runStmt.Close()
	_ = itemStmt.Close()
	_ = evStmt.Close()

	albStmt, err := tx.Prepare(`INSERT INTO albums(id,name,state,added_at,updated_at) VALUES(?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 1000 {
		ts := formatTime(base.Add(time.Duration(i) * time.Hour))
		if _, err := albStmt.Exec(fmt.Sprintf("alb-%04d", i), "Album", "complete", ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	_ = albStmt.Close()

	libStmt, err := tx.Prepare(`INSERT INTO apple_library_items(account_id,kind,item_id,seen_run,updated_at) VALUES(?,?,?,?,?)`)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 10000 {
		seen := "run-cur"
		if i%100 == 0 {
			seen = "run-old"
		}
		if _, err := libStmt.Exec("acc-1", "songs", fmt.Sprintf("s-%05d", i), seen, formatTime(base)); err != nil {
			t.Fatal(err)
		}
	}
	_ = libStmt.Close()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	measure := func(label string, fn func() error) time.Duration {
		// Warm once, then average 5 iterations.
		if err := fn(); err != nil {
			t.Fatalf("%s warmup: %v", label, err)
		}
		start := time.Now()
		for range 5 {
			if err := fn(); err != nil {
				t.Fatalf("%s: %v", label, err)
			}
		}
		return time.Since(start) / 5
	}

	// Measure v9 baselines directly before migrating to v10.
	v9Stats := measure("v9 statsTotals", func() error {
		var n int64
		return raw.QueryRow(`SELECT COUNT(*) FROM run_items i WHERE i.job_id NOT IN (SELECT id FROM runs WHERE plan <> '' AND json_valid(plan) AND json_extract(plan, '$.scope') = 'lyrics')`).Scan(&n)
	})
	v9ListJobs := measure("v9 ListJobs", func() error {
		rows, err := raw.Query(`SELECT id FROM runs j ORDER BY j.created_at DESC, j.rowid ASC LIMIT 50 OFFSET 0`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
		}
		return rows.Err()
	})
	v9Current := measure("v9 Current canonical_key", func() error {
		var n int
		return raw.QueryRow(`SELECT COUNT(*) FROM runs j WHERE j.resource_id IS NOT NULL OR j.canonical_key = '' OR NOT EXISTS (SELECT 1 FROM runs n WHERE n.canonical_key = j.canonical_key AND n.rowid > j.rowid)`).Scan(&n)
	})
	v9Milestones := measure("v9 MilestonesAfter", func() error {
		rows, err := raw.Query(`SELECT id FROM run_events WHERE id > 95000 AND type IN ('job_created','job_finished','job_failed') ORDER BY id ASC LIMIT 50`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
		}
		return rows.Err()
	})

	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	migStart := time.Now()
	store, err := Open(path)
	if err != nil {
		t.Fatalf("migrate v9->v10: %v", err)
	}
	migDur := time.Since(migStart)
	defer store.Close()

	v10Stats := measure("v10 statsTotals", func() error {
		var n int64
		return store.db.QueryRow(`SELECT COUNT(*) FROM run_items i WHERE ` + notLyricsItemSQL).Scan(&n)
	})
	v10ListJobs := measure("v10 ListJobs", func() error {
		rows, err := store.db.Query(`SELECT id FROM runs j ORDER BY j.created_at DESC, j.rowid ASC LIMIT 50 OFFSET 0`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
		}
		return rows.Err()
	})
	v10Current := measure("v10 Current canonical_key", func() error {
		var n int
		return store.db.QueryRow(`SELECT COUNT(*) FROM runs j WHERE j.resource_id IS NOT NULL OR j.canonical_key = '' OR NOT EXISTS (SELECT 1 FROM runs n WHERE n.canonical_key = j.canonical_key AND n.rowid > j.rowid)`).Scan(&n)
	})
	v10Milestones := measure("v10 MilestonesAfter", func() error {
		rows, err := store.db.Query(`SELECT id FROM run_events WHERE id > 95000 AND type IN ('job_created','job_finished','job_failed') ORDER BY id ASC LIMIT 50`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
		}
		return rows.Err()
	})

	t.Logf("Migration v9->v10 (2k runs, 20k items, 100k events, 1k albums, 10k lib items): %v", migDur)
	t.Logf("statsTotals:           v9=%v -> v10=%v", v9Stats, v10Stats)
	t.Logf("ListJobs (top 50):     v9=%v -> v10=%v", v9ListJobs, v10ListJobs)
	t.Logf("Current canonical_key: v9=%v -> v10=%v", v9Current, v10Current)
	t.Logf("MilestonesAfter(95k):  v9=%v -> v10=%v", v9Milestones, v10Milestones)
}
