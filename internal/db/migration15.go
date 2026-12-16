package db

import (
	"context"
	"database/sql"
)

// migrateTo15 adds the output_rules table storing ordered, panel-configurable
// built-in processing rules in amdl.db. Existing rows across all tables are
// preserved untouched, and a second run is a safe no-op.
func migrateTo15(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	return execAll(ctx, tx, schemaV15)
}

var schemaV15 = []string{
	`CREATE TABLE IF NOT EXISTS output_rules (
		id         TEXT PRIMARY KEY,
		position   INTEGER NOT NULL,
		rule_json  TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
}
