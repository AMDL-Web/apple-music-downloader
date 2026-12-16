package db

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"amdl/internal/pathformat"
)

// migrateTo15 adds the output_rules table storing ordered, panel-configurable
// built-in processing rules in amdl.db and an indexed Unicode-folded path
// column (files.path_fold) for fast, Unicode-safe album-folder collision
// detection. Existing rows across all tables are preserved untouched, and a
// second run is a safe no-op.
//
// Runs ALTER TABLE as the first statement in the migration transaction so
// SQLite acquires the RESERVED write lock immediately under busy_timeout.
func migrateTo15(ctx context.Context, tx *sql.Tx, _ migrationEnv) error {
	if _, err := tx.ExecContext(ctx, `ALTER TABLE files ADD COLUMN path_fold TEXT NOT NULL DEFAULT ''`); err != nil {
		if !strings.Contains(strings.ToLower(err.Error()), "duplicate column name") {
			return fmt.Errorf("add files.path_fold: %w", err)
		}
	}
	if err := execAll(ctx, tx, schemaV15); err != nil {
		return err
	}
	type pendingFold struct {
		ownerKind, ownerID, songID, slot, fold string
	}
	rows, err := tx.QueryContext(ctx, `SELECT owner_kind, owner_id, song_id, slot, path FROM files WHERE path <> '' AND path_fold = ''`)
	if err != nil {
		return fmt.Errorf("select files for path_fold backfill: %w", err)
	}
	var todo []pendingFold
	for rows.Next() {
		var r pendingFold
		var p string
		if err := rows.Scan(&r.ownerKind, &r.ownerID, &r.songID, &r.slot, &p); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan files for path_fold backfill: %w", err)
		}
		if fold := pathformat.FoldPath(p); fold != "" {
			r.fold = fold
			todo = append(todo, r)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(todo) > 0 {
		stmt, err := tx.PrepareContext(ctx, `UPDATE files SET path_fold = ? WHERE owner_kind = ? AND owner_id = ? AND song_id = ? AND slot = ?`)
		if err != nil {
			return fmt.Errorf("prepare path_fold backfill: %w", err)
		}
		defer stmt.Close()
		for _, r := range todo {
			if _, err := stmt.ExecContext(ctx, r.fold, r.ownerKind, r.ownerID, r.songID, r.slot); err != nil {
				return fmt.Errorf("backfill path_fold: %w", err)
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_files_album_path_fold ON files(owner_kind, path_fold) WHERE path_fold <> ''`); err != nil {
		return fmt.Errorf("create idx_files_album_path_fold: %w", err)
	}
	return nil
}

var schemaV15 = []string{
	`CREATE TABLE IF NOT EXISTS output_rules (
		id         TEXT PRIMARY KEY,
		position   INTEGER NOT NULL,
		rule_json  TEXT NOT NULL,
		updated_at TEXT NOT NULL
	)`,
}
