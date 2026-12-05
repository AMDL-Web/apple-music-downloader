package db

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

var (
	templateOnce  sync.Once
	templateBytes []byte
	templateErr   error
)

func loadTemplateDB() ([]byte, error) {
	templateOnce.Do(func() {
		dir, err := os.MkdirTemp("", "amdl-db-template-*")
		if err != nil {
			templateErr = fmt.Errorf("db template: mkdtemp: %w", err)
			return
		}
		defer os.RemoveAll(dir)

		path := filepath.Join(dir, "template.db")
		store, err := Open(path)
		if err != nil {
			templateErr = fmt.Errorf("db template: open: %w", err)
			return
		}
		if err := store.Close(); err != nil {
			templateErr = fmt.Errorf("db template: close: %w", err)
			return
		}

		// Flush WAL into the single main file and switch to DELETE mode so
		// cloning just the .db bytes produces a clean self-contained database.
		raw, err := sql.Open("sqlite", path)
		if err != nil {
			templateErr = fmt.Errorf("db template: reopen: %w", err)
			return
		}
		raw.SetMaxOpenConns(1)
		for _, pragma := range []string{
			`PRAGMA wal_checkpoint(TRUNCATE)`,
			`PRAGMA journal_mode=DELETE`,
		} {
			if _, err := raw.Exec(pragma); err != nil {
				_ = raw.Close()
				templateErr = fmt.Errorf("db template: %s: %w", pragma, err)
				return
			}
		}
		if err := raw.Close(); err != nil {
			templateErr = fmt.Errorf("db template: close checkpointed: %w", err)
			return
		}

		data, err := os.ReadFile(path)
		if err != nil {
			templateErr = fmt.Errorf("db template: read: %w", err)
			return
		}
		templateBytes = data
	})
	return templateBytes, templateErr
}

// openTemplateStoreWith writes the pre-migrated template database into
// t.TempDir(), opens it with opts, and registers t.Cleanup to close it.
func openTemplateStoreWith(t testing.TB, opts Options) *Store {
	t.Helper()
	data, err := loadTemplateDB()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "amdl.db")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("db template: write copy: %v", err)
	}
	store, err := OpenWith(path, opts)
	if err != nil {
		t.Fatalf("db template: open copy: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}
