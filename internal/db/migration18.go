package db

import (
	"context"
	"database/sql"
)

// migrateTo18 replaces idx_apple_library_items_order with a composite index
// matching the (add_order DESC, name COLLATE NOCASE ASC, item_id ASC) ordering
// used by Apple library listing and bulk download scans, eliminating temporary
// B-tree sorts.
func migrateTo18(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	return execAll(ctx, tx, schemaV18)
}

var schemaV18 = []string{
	`DROP INDEX IF EXISTS idx_apple_library_items_order`,
	`CREATE INDEX IF NOT EXISTS idx_apple_library_items_order ON apple_library_items(account_id, kind, add_order DESC, name COLLATE NOCASE ASC, item_id ASC)`,
	// Recreate idx_apple_library_items_seen after idx_apple_library_items_order
	// so SQLite keeps preferring it for (account_id, kind, seen_run <> ?) pruning
	// queries instead of breaking ties in favor of the newer ordering index.
	`DROP INDEX IF EXISTS idx_apple_library_items_seen`,
	`CREATE INDEX IF NOT EXISTS idx_apple_library_items_seen ON apple_library_items(account_id, kind, seen_run)`,
}
