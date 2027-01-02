// Package dbtest provides fast pre-migrated SQLite stores for tests.
//
// Opening a brand-new SQLite database runs every schema migration through
// pure-Go modernc.org/sqlite, which dominates runtime under -race. dbtest runs
// the migrations once per test binary, snapshots the resulting file into memory,
// and clones those bytes into each test's t.TempDir() so db.OpenWith skips all
// migration transactions while keeping full file-backed SQLite semantics.
package dbtest

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"amdl/internal/db"
)

var (
	templateOnce  sync.Once
	templateBytes []byte
	templateErr   error
)

func loadTemplate() ([]byte, error) {
	templateOnce.Do(func() {
		dir, err := os.MkdirTemp("", "amdl-dbtest-*")
		if err != nil {
			templateErr = fmt.Errorf("dbtest: mkdtemp: %w", err)
			return
		}
		defer os.RemoveAll(dir)

		path := filepath.Join(dir, "template.db")
		store, err := db.Open(path)
		if err != nil {
			templateErr = fmt.Errorf("dbtest: open template: %w", err)
			return
		}
		if err := store.Close(); err != nil {
			templateErr = fmt.Errorf("dbtest: close template: %w", err)
			return
		}

		// Flush WAL into the single main file and switch to DELETE mode so
		// cloning just the .db bytes produces a clean self-contained database.
		raw, err := sql.Open("sqlite", path)
		if err != nil {
			templateErr = fmt.Errorf("dbtest: reopen template: %w", err)
			return
		}
		raw.SetMaxOpenConns(1)
		for _, pragma := range []string{
			`PRAGMA wal_checkpoint(TRUNCATE)`,
			`PRAGMA journal_mode=DELETE`,
		} {
			if _, err := raw.Exec(pragma); err != nil {
				_ = raw.Close()
				templateErr = fmt.Errorf("dbtest: %s: %w", pragma, err)
				return
			}
		}
		if err := raw.Close(); err != nil {
			templateErr = fmt.Errorf("dbtest: close checkpointed template: %w", err)
			return
		}

		data, err := os.ReadFile(path)
		if err != nil {
			templateErr = fmt.Errorf("dbtest: read template: %w", err)
			return
		}
		templateBytes = data
	})
	return templateBytes, templateErr
}

// Open opens a pre-migrated SQLite Store in t.TempDir() and registers t.Cleanup
// to close it.
func Open(t testing.TB) *db.Store {
	t.Helper()
	store, _ := OpenPath(t, db.Options{})
	return store
}

// OpenWith opens a pre-migrated SQLite Store with opts in t.TempDir() and
// registers t.Cleanup to close it.
func OpenWith(t testing.TB, opts db.Options) *db.Store {
	t.Helper()
	store, _ := OpenPath(t, opts)
	return store
}

// OpenPath writes the pre-migrated template database into t.TempDir(), opens it
// with opts, registers t.Cleanup to close it, and returns both the store and
// its file path.
func OpenPath(t testing.TB, opts db.Options) (*db.Store, string) {
	t.Helper()
	data, err := loadTemplate()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "amdl.db")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("dbtest: write template copy: %v", err)
	}
	store, err := db.OpenWith(path, opts)
	if err != nil {
		t.Fatalf("dbtest: open copy: %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("dbtest: close store: %v", err)
		}
	})
	return store, path
}
