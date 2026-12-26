package db

import (
	"context"
	"database/sql"
)

// Older runs could mark every previously completed slot for replacement.
// Never infer an outstanding confirmation from a stored path or item.
func migrateTo22(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	return ensureColumn(ctx, tx, "files", "replace_pending", "INTEGER NOT NULL DEFAULT 0")
}
