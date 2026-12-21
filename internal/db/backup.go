package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func isDiskPath(path string) bool {
	return path != "" && path != ":memory:" && !strings.HasPrefix(path, "file:")
}

func preMigrationBackupPath(path string, version int) string {
	return fmt.Sprintf("%s.v%d.bak", path, version)
}

// vacuumIntoTarget formats the VACUUM INTO destination path. Platforms without
// OS file locking (js/wasm) must open every SQLite file with URI nolock=1, or
// SQLite fails with SQLITE_IOERR_LOCK ("disk I/O error").
func vacuumIntoTarget(path string, useNoLockURI bool) (string, error) {
	if !useNoLockURI {
		return path, nil
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return sqliteFileURI(filepath.ToSlash(absPath), "nolock=1"), nil
}

// backupBeforeMigration writes a standalone, WAL-consistent SQLite snapshot to
// <path>.v<version>.bak before schema migrations run on an existing on-disk
// database. Existing backups are never overwritten so the original pre-upgrade
// snapshot survives retries. Any failure aborts OpenWith before migrations run.
func backupBeforeMigration(ctx context.Context, database *sql.DB, path string, version int) error {
	if !isDiskPath(path) {
		return nil
	}
	if version <= 0 || version >= latestSchemaVersion() {
		return nil
	}

	backupPath := preMigrationBackupPath(path, version)
	if _, err := os.Stat(backupPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check pre-migration backup %s: %w", backupPath, err)
	}

	dir := filepath.Dir(path)
	tmpFile, err := os.CreateTemp(dir, filepath.Base(path)+".bak-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp file for pre-migration backup %s: %w", backupPath, err)
	}
	tmpPath := tmpFile.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp file for pre-migration backup %s: %w", backupPath, err)
	}
	// SQLite VACUUM INTO requires the destination file not to exist.
	if err := os.Remove(tmpPath); err != nil {
		return fmt.Errorf("prepare temp path for pre-migration backup %s: %w", backupPath, err)
	}

	target, err := vacuumIntoTarget(tmpPath, !supportsWALReaders)
	if err != nil {
		return fmt.Errorf("format pre-migration backup target %s: %w", backupPath, err)
	}
	escaped := strings.ReplaceAll(target, "'", "''")
	if _, err := database.ExecContext(ctx, fmt.Sprintf("VACUUM INTO '%s'", escaped)); err != nil {
		return fmt.Errorf("create pre-migration backup %s: %w", backupPath, err)
	}
	if err := os.Chmod(tmpPath, 0o600); err != nil {
		return fmt.Errorf("restrict pre-migration backup permissions %s: %w", backupPath, err)
	}

	// Preserve an existing snapshot if one appeared concurrently.
	if _, err := os.Stat(backupPath); err == nil {
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check pre-migration backup %s: %w", backupPath, err)
	}
	if err := os.Rename(tmpPath, backupPath); err != nil {
		return fmt.Errorf("finalize pre-migration backup %s: %w", backupPath, err)
	}
	renamed = true
	return nil
}
