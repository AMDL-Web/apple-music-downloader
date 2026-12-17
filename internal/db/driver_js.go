//go:build js

package db

import (
	"errors"

	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"
)

// DriverName is the database/sql driver name registered for SQLite on js/wasm.
const DriverName = "sqlite3"

// Browser virtual filesystems lack cross-connection shared-memory locks, so
// js/wasm runs a single connection in DELETE journal mode.
const supportsWALReaders = false

func isUniqueConstraintErr(err error) bool {
	return errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) || errors.Is(err, sqlite3.CONSTRAINT)
}
