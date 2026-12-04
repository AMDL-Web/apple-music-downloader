package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
)

// migrateTo10 adds a materialized runs.scope column (backfilled from runs.plan
// JSON) and covering/ordering indexes for hot listing, stats, SSE milestone
// polling, disk-check lookup, and Apple library pruning queries. Every existing
// row across all tables is preserved untouched; only the new runs.scope column
// is populated from existing runs.plan values, and a second run is a safe no-op.
// Frozen like every shipped migration.
func migrateTo10(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	if err := ensureColumn(ctx, tx, "runs", "scope", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	return execAll(ctx, tx, schemaV10)
}

var schemaV10 = []string{
	`UPDATE runs
		SET scope = COALESCE(json_extract(plan, '$.scope'), '')
		WHERE plan <> '' AND json_valid(plan) AND json_type(plan, '$.scope') = 'text'`,
	`CREATE INDEX IF NOT EXISTS idx_runs_scope_lyrics ON runs(id) WHERE scope = 'lyrics'`,
	`CREATE INDEX IF NOT EXISTS idx_runs_status_created ON runs(status, created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_runs_created ON runs(created_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_runs_canonical_key ON runs(canonical_key)`,
	`CREATE INDEX IF NOT EXISTS idx_run_items_job_status ON run_items(job_id, status)`,
	`CREATE INDEX IF NOT EXISTS idx_run_events_type_id ON run_events(type, id)`,
	`CREATE INDEX IF NOT EXISTS idx_albums_added_at ON albums(added_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_playlists_added_at ON playlists(added_at DESC)`,
	`CREATE INDEX IF NOT EXISTS idx_apple_library_items_seen ON apple_library_items(account_id, kind, seen_run)`,
	`CREATE INDEX IF NOT EXISTS idx_check_runs_scope_finished ON check_runs(scope, finished_at) WHERE aborted_reason = '' AND finished_at IS NOT NULL`,
}

// planScope extracts the top-level string "scope" field from a serialized run
// plan JSON blob, returning "" when plan is empty, malformed, or lacks a
// string scope.
func planScope(plan string) string {
	plan = strings.TrimSpace(plan)
	if plan == "" || plan[0] != '{' {
		return ""
	}
	var parsed struct {
		Scope string `json:"scope"`
	}
	if err := json.Unmarshal([]byte(plan), &parsed); err != nil {
		return ""
	}
	return parsed.Scope
}
