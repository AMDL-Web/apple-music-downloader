package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// migrateTo14 adds accounts.enabled (default 1 / enabled) as the per-account
// master switch controlling playback/download scheduling, library sync, Apple
// library sync/browsing, and token routing. Every existing account stays
// enabled, and a second run is a safe no-op.
//
// Runs ALTER TABLE as the first statement in the migration transaction so
// SQLite acquires the RESERVED write lock immediately under busy_timeout
// instead of upgrading from a SHARED pragma_table_info read lock (which would
// fail with SQLITE_BUSY under concurrent OpenWith).
func migrateTo14(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	if _, err := tx.ExecContext(ctx, `ALTER TABLE accounts ADD COLUMN enabled INTEGER NOT NULL DEFAULT 1`); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return nil
		}
		return fmt.Errorf("add accounts.enabled: %w", err)
	}
	return nil
}
