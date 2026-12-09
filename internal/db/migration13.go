package db

import (
	"context"
	"database/sql"
)

// migrateTo13 adds SQLite tables for runtime configuration (runtime_config),
// configuration/hooks metadata (config_meta), and webhook hook entries
// (webhook_hooks) so runtime settings and webhooks live in amdl.db as the
// single source of truth. Command (exec) hooks never enter the database.
// Every existing row across all tables is preserved untouched, and a second
// run is a safe no-op.
func migrateTo13(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	return execAll(ctx, tx, schemaV13)
}

var schemaV13 = []string{
	`CREATE TABLE IF NOT EXISTS runtime_config (
		key        TEXT PRIMARY KEY,
		value_json TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS config_meta (
		key        TEXT PRIMARY KEY,
		value      TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
	`CREATE TABLE IF NOT EXISTS webhook_hooks (
		name       TEXT PRIMARY KEY,
		position   INTEGER NOT NULL,
		entry_json TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
}
