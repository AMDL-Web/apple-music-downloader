package db

import (
	"context"
	"database/sql"
	"strings"
)

// Older runs could mark every previously completed slot for replacement.
// Never infer an outstanding confirmation from a stored path or item.
func migrateTo22(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	_, err := tx.ExecContext(ctx, `ALTER TABLE files ADD COLUMN replace_pending INTEGER NOT NULL DEFAULT 0`)
	if err != nil && strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
		return nil
	}
	return err
}
