package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"amdl/internal/domain"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func TestWALReadsDuringWrite(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	job := domain.Job{ID: "run", Type: "album", Status: domain.JobRunning, CreatedAt: now(), UpdatedAt: now()}
	must(t, s.CreateJob(ctx, job))
	tx, err := s.db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()
	job.Status = domain.JobCompleted
	must(t, updateFinalJob(ctx, tx, job))
	event, err := addEvent(ctx, tx, domain.Event{JobID: job.ID, Type: domain.EventJobFinished})
	must(t, err)

	// These calls must finish before the only writer is released and must
	// see neither half of the pending terminal change.
	page, counts, total, err := s.ListJobsWithCounts(ctx, JobListFilter{})
	must(t, err)
	if total != 1 || counts[domain.JobRunning] != 1 || len(page) != 1 || page[0].Status != domain.JobRunning {
		t.Fatalf("uncommitted page: %+v, counts %v, total %d", page, counts, total)
	}
	cursor, err := s.LatestGlobalEventID(ctx)
	must(t, err)
	if cursor != 0 {
		t.Fatalf("uncommitted cursor = %d", cursor)
	}
	_, err = s.Stats(ctx, now(), 1)
	must(t, err)
	_, _, err = s.ListAppleLibrary(ctx, AppleLibraryQuery{Sort: "added", Limit: 10})
	must(t, err)

	must(t, tx.Commit())
	got, err := s.GetJob(ctx, job.ID)
	must(t, err)
	events, err := s.ListMilestoneEventsAfterLimit(ctx, cursor, 1)
	must(t, err)
	if got.Status != job.Status || len(events) != 1 || events[0].ID != event.ID {
		t.Fatalf("committed state = %s, events = %+v", got.Status, events)
	}
}

func TestWALPoolLimitsAndReplacement(t *testing.T) {
	t.Parallel()
	s := openStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	limit := min(runtime.GOMAXPROCS(0), 4)
	if s.db.Stats().MaxOpenConnections != 1 || s.readDB.Stats().MaxOpenConnections != limit {
		t.Fatalf("writer %+v, readers %+v", s.db.Stats(), s.readDB.Stats())
	}
	// Force every checkout to create a fresh connection after the first
	// round. The settings must apply to the whole pool, including replacements.
	s.readDB.SetMaxIdleConns(0)
	s.db.SetMaxIdleConns(0)
	for round := range 2 {
		var readers []*sql.Conn
		for range limit {
			conn, err := s.readDB.Conn(ctx)
			must(t, err)
			readers = append(readers, conn)
			var only, busy, cache int
			must(t, conn.QueryRowContext(ctx, `SELECT * FROM pragma_query_only, pragma_busy_timeout, pragma_cache_size`).Scan(&only, &busy, &cache))
			if only != 1 || busy != 5000 || cache != -2000 {
				t.Fatalf("reader pragmas = %d, %d, %d", only, busy, cache)
			}
			if _, err := conn.ExecContext(ctx, `DELETE FROM runs`); err == nil {
				t.Fatal("reader accepted a write")
			}
		}
		// All reader slots are held. A read-modify-write with a readback
		// must complete without trying to borrow another connection.
		_, err := s.AddAlbum(ctx, AlbumAdd{ID: "a", WantedAll: true, Source: domain.SourceManual, Now: now()})
		must(t, err)
		var busy, cache, level int
		must(t, s.db.QueryRowContext(ctx, `SELECT * FROM pragma_busy_timeout, pragma_cache_size, pragma_synchronous`).Scan(&busy, &cache, &level))
		if busy != 5000 || cache != -8000 || level != 1 {
			t.Fatalf("round %d writer pragmas = %d, %d, %d", round, busy, cache, level)
		}
		for _, conn := range readers {
			must(t, conn.Close())
		}
	}
}

func TestWALImmediateWriterAndFileURI(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "library #1 100%.db")
	uri := sqliteFileURI(filepath.ToSlash(path), "mode=rwc&cache=shared")
	s, err := Open(uri)
	must(t, err)
	defer s.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	tx, err := s.db.BeginTx(ctx, nil)
	must(t, err)
	defer tx.Rollback()

	// Before the first UPDATE, another connection cannot take the writer
	// reservation. WAL readers must still work.
	peer, err := sql.Open("sqlite", path+"?_txlock=immediate")
	must(t, err)
	defer peer.Close()
	other, err := peer.BeginTx(ctx, nil)
	if err == nil {
		other.Rollback()
		t.Fatal("second writer acquired an immediate transaction")
	}
	var e *sqlite.Error
	if !errors.As(err, &e) || e.Code() != sqlite3.SQLITE_BUSY {
		t.Fatalf("second writer: %v", err)
	}
	_, err = addEvent(ctx, tx, domain.Event{JobID: "run", Type: domain.EventJobStarted})
	must(t, err)
	id, err := s.LatestGlobalEventID(ctx)
	must(t, err)
	if id != 0 {
		t.Fatalf("uncommitted event %d", id)
	}
	must(t, tx.Commit())
	if runtime.GOOS != "windows" {
		for _, file := range []string{path, path + "-wal", path + "-shm"} {
			info, err := os.Stat(file)
			must(t, err)
			if got := info.Mode().Perm(); got != 0o600 {
				t.Fatalf("%s permissions = %04o", file, got)
			}
		}
	}
}

func TestPrivateStoreUsesOneConnection(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"", ":memory:", "file::memory:?cache=shared", "file:private?mode=memory&cache=private"} {
		t.Run(path, func(t *testing.T) {
			s, err := Open(path)
			must(t, err)
			defer s.Close()
			if s.db != s.readDB {
				t.Fatal("private store has a second connection pool")
			}
			must(t, s.SetConfigMeta(t.Context(), "key", "value"))
			v, ok, err := s.GetConfigMeta(t.Context(), "key")
			if err != nil || !ok || v != "value" {
				t.Fatalf("readback = %q, %v, %v", v, ok, err)
			}
		})
	}
}

func TestWALCloseAndReopen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "amdl.db")
	for i := range 3 {
		s, err := Open(path)
		must(t, err)
		ctx := t.Context()
		cursor, err := s.LatestGlobalEventID(ctx)
		must(t, err)
		if cursor != int64(i) {
			t.Fatalf("reopen cursor = %d, want %d", cursor, i)
		}
		_, err = s.AddEvent(ctx, domain.Event{JobID: "run", Type: domain.EventJobStarted})
		must(t, err)
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		if s.db.PingContext(ctx) == nil || s.readDB.PingContext(ctx) == nil {
			t.Fatal("pool remained open after Close")
		}
	}
}
