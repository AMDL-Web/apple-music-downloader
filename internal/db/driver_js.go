//go:build js

package db

import (
	"errors"

	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
)

// DriverName is the database/sql driver name registered for SQLite on js/wasm.
const DriverName = "sqlite3"

// Browser virtual filesystems lack cross-connection file locking / shared-memory
// primitives, so js/wasm runs a single connection in DELETE journal mode with
// SQLite's URI nolock=1 parameter.
const supportsWALReaders = false
const extraWriterDSNParams = "&nolock=1"

func isUniqueConstraintErr(err error) bool {
	return errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) || errors.Is(err, sqlite3.CONSTRAINT)
}
