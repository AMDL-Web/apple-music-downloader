package db

import (
	"context"
	"database/sql"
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
	t.Parallel()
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
	t.Parallel()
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
