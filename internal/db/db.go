package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
)

// ErrDuplicateActive is returned by CreateJob when the job's canonical_key
// collides with another queued/running job (partial unique index backstop).
var ErrDuplicateActive = errors.New("duplicate active job")

// ErrJobNotFound is returned by DeleteJob when no job has the given id.
var ErrJobNotFound = errors.New("job not found")

// ErrJobNotTerminal is returned by DeleteJob when the job is still queued or
// running; active jobs must be cancelled before they can be deleted.
var ErrJobNotTerminal = errors.New("job is not in a terminal status")

// Store is the SQLite-backed persistence for records, their files, runs,
// items, events, pending adds and the library-sync anchor. It is safe for
// concurrent use.
type Store struct {
	db           *sql.DB // sole writer, including all read-modify-write transactions
	readDB       *sql.DB // query-only WAL connections, or db for private databases
	itemProgress itemProgressGroup

	// Reusable prepared statements for SSE/progress hot paths, prepared once
	// during OpenWith (after migrations and WAL reader setup) and closed in
	// Close(). database/sql manages per-connection caching safely across
	// concurrent callers and pooled connections.
	stmtListEventsAfterLimit *sql.Stmt
	stmtGetJobStatus         *sql.Stmt
	stmtUpdateItem           *sql.Stmt
	stmtInsertEvent          *sql.Stmt

	downloadsDir atomic.Pointer[string]
	// downloadsDirFn, when set, is the live downloads dir (FollowDownloadsDir).
	downloadsDirFn func() string
	// filesExtRev and filesUpgRev are monotonic revision counters persisted in
	// config_meta and mirrored atomically in memory so upgrade probe cache
	// invalidation is O(1) without full-table scans and distinguishes external
	// file mutations (downloads/resets/deletes/disk-checks) from upgrade runs.
	filesExtRev atomic.Uint64
	filesUpgRev atomic.Uint64
}

// Options configure OpenWith.
type Options struct {
	// DownloadsDir is download.downloads_dir. File paths under it are stored
	// relative to it (domain.File.Path); empty stores paths as given.
	DownloadsDir string
}

// Open is OpenWith without options.
func Open(path string) (*Store, error) { return OpenWith(path, Options{}) }

func writerDSN(path string) (dsn, backupPath string, err error) {
	const baseParams = "_txlock=immediate&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)&_pragma=cache_size(-8000)" + extraWriterDSNParams
	if path == "" {
		return "file:?" + baseParams, "", nil
	}
	if strings.HasPrefix(path, "?") {
		abs, err := filepath.Abs(path)
		if err != nil {
			return "", "", err
		}
		return sqliteFileURI(filepath.ToSlash(abs), baseParams), path, nil
	}
	file, params, hasQuery := strings.Cut(path, "?")
	backupPath = file
	if !supportsWALReaders && !strings.HasPrefix(file, "file:") && file != ":memory:" {
		file = "file:" + filepath.ToSlash(file)
	}
	dsn = file + "?" + baseParams
	if hasQuery && params != "" {
		dsn += "&" + params
	}
	return dsn, backupPath, nil
}

// OpenWith opens (creating if needed) the database at path and applies every
// pending schema migration (see migrations) before returning. Nothing
// schema-shaped runs after that. A database a 2.0 release candidate wrote is
// refused before anything is written to it.
func OpenWith(path string, opts Options) (*Store, error) {
	// Keep connection-local settings in the DSN so they survive connection
	// replacement (including after cancellation). Only journal_mode persists
	// and must wait until after the release-candidate check.
	dsn, backupPath, err := writerDSN(path)
	if err != nil {
		return nil, err
	}
	writer, err := sql.Open(DriverName, dsn)
	if err != nil {
		return nil, err
	}
	writer.SetMaxOpenConns(1)
	store := &Store{db: writer, readDB: writer}
	if err := store.initialize(path, backupPath, opts); err != nil {
		_ = store.Close()
		return nil, err
	}
	if err := store.prepareHotStatements(context.Background()); err != nil {
		_ = store.Close()
		return nil, err
	}
	store.SetDownloadsDir(opts.DownloadsDir)
	return store, nil
}

func (s *Store) prepareHotStatements(ctx context.Context) error {
	var err error
	if s.stmtListEventsAfterLimit, err = s.readDB.PrepareContext(ctx, listEventsAfterLimitSQL); err != nil {
		return fmt.Errorf("prepare list events: %w", err)
	}
	if s.stmtGetJobStatus, err = s.readDB.PrepareContext(ctx, getJobStatusSQL); err != nil {
		return fmt.Errorf("prepare get job status: %w", err)
	}
	if s.stmtUpdateItem, err = s.db.PrepareContext(ctx, updateItemSQL); err != nil {
		return fmt.Errorf("prepare update item: %w", err)
	}
	if s.stmtInsertEvent, err = s.db.PrepareContext(ctx, insertEventSQL); err != nil {
		return fmt.Errorf("prepare insert event: %w", err)
	}
	return nil
}

func (s *Store) initialize(path, backupPath string, opts Options) error {
	ctx := context.Background()
	version, err := schemaVersion(ctx, s.db)
	if err != nil {
		return err
	}
	if isReleaseCandidateSchema(version) {
		return refuseReleaseCandidate(path, version)
	}

	var journal, lockingMode string
	if supportsWALReaders {
		if err := s.db.QueryRow(`PRAGMA journal_mode=WAL`).Scan(&journal); err != nil {
			return fmt.Errorf("enable WAL: %w", err)
		}
	} else {
		if err := s.db.QueryRow(`PRAGMA journal_mode=DELETE`).Scan(&journal); err != nil {
			return fmt.Errorf("set journal_mode: %w", err)
		}
	}
	if err := s.db.QueryRow(`PRAGMA locking_mode`).Scan(&lockingMode); err != nil {
		return fmt.Errorf("read locking_mode: %w", err)
	}
	// Ask SQLite for the actual filename, including for escaped file: URIs.
	// Keep the existing backup policy beside the configured plain path (even if
	// symlinked) so documented rollback finds <path>.v<N>.bak where expected.
	var seq int
	var name, filename string
	if err := s.db.QueryRow(`PRAGMA database_list`).Scan(&seq, &name, &filename); err != nil {
		return fmt.Errorf("locate database: %w", err)
	}
	if isDiskPath(backupPath) {
		if err := backupBeforeMigration(ctx, s.db, backupPath, version); err != nil {
			return err
		}
	}
	if err := migrateWith(ctx, s.db, latestSchemaVersion(), migrationEnv{downloadsDir: opts.DownloadsDir, now: now()}); err != nil {
		return err
	}
	if err := s.loadFilesVersions(ctx); err != nil {
		return err
	}
	// Job rows written before overrides lost media_user_token may still hold
	// one. SQLite derives future sidecar modes from the main file.
	if filename == "" || !supportsWALReaders {
		return nil
	}
	for _, databaseFile := range []string{filename, filename + "-wal", filename + "-shm"} {
		if err := os.Chmod(databaseFile, 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("restrict database permissions for %s: %w", databaseFile, err)
		}
	}
	if journal != "wal" || strings.EqualFold(lockingMode, "exclusive") {
		return nil
	}

	// Open only after migration. Private caches avoid shared-cache table
	// locks, even for a file: URI that requested cache=shared on the writer.
	// The readers together get at most the writer's ~8 MiB page budget.
	dsn := sqliteFileURI(filepath.ToSlash(filename), "mode=ro&cache=private&_pragma=query_only(1)&_pragma=busy_timeout(5000)&_pragma=cache_size(-2000)")
	readers, err := sql.Open(DriverName, dsn)
	if err != nil {
		return err
	}
	s.readDB = readers
	limit := min(runtime.GOMAXPROCS(0), 4)
	readers.SetMaxOpenConns(limit)
	readers.SetMaxIdleConns(limit)
	if err := readers.Ping(); err != nil {
		return fmt.Errorf("open WAL reader: %w", err)
	}
	return nil
}

// SetDownloadsDir changes the directory file paths are stored relative to,
// for writes from now on. Stored paths are not rewritten.
func (s *Store) SetDownloadsDir(dir string) { s.downloadsDir.Store(&dir) }

// FollowDownloadsDir makes the store read the downloads dir from get on every
// use, so a runtime change of download.downloads_dir applies to the next
// write and read. Call it before the store is shared.
func (s *Store) FollowDownloadsDir(get func() string) { s.downloadsDirFn = get }

// storedPath is p as files.path stores it under the current downloads dir.
func (s *Store) storedPath(p string) string { return storedPath(s.DownloadsDir(), p) }

// DownloadsDir returns the directory file paths are stored relative to.
func (s *Store) DownloadsDir() string {
	if s.downloadsDirFn != nil {
		return s.downloadsDirFn()
	}
	return *s.downloadsDir.Load()
}

func (s *Store) Close() error {
	var errs []error
	for _, st := range []*sql.Stmt{
		s.stmtListEventsAfterLimit,
		s.stmtGetJobStatus,
		s.stmtUpdateItem,
		s.stmtInsertEvent,
	} {
		if st != nil {
			errs = append(errs, st.Close())
		}
	}
	if s.readDB == s.db {
		errs = append(errs, s.db.Close())
		return errors.Join(errs...)
	}
	errs = append(errs, s.readDB.Close(), s.db.Close())
	return errors.Join(errs...)
}

func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil || s.db == s.readDB {
		return err
	}
	return s.readDB.PingContext(ctx)
}

// execer is satisfied by both *sql.DB and *sql.Tx, letting the same query
// helper run standalone or as part of a larger transaction.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// readTx pins related SELECTs to one committed snapshot. Pass the transaction
// through to helpers, never borrow a second connection while holding it.
func (s *Store) readTx(ctx context.Context) (*sql.Tx, error) {
	return s.readDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
}

type rowsQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}
