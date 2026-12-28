package db

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"amdl/internal/domain"
)

const checkColumns = `id, trigger, scope, started_at, finished_at, checked, missing, aborted_reason`

func scanCheckRun(row jobScanner) (domain.CheckRun, error) {
	var (
		c                       domain.CheckRun
		trigger, scope, started string
		finished                sql.NullString
	)
	if err := row.Scan(&c.ID, &trigger, &scope, &started, &finished, &c.Checked, &c.Missing, &c.AbortedReason); err != nil {
		return domain.CheckRun{}, err
	}
	c.Trigger = domain.CheckTrigger(trigger)
	c.Scope = domain.CheckScope(scope)
	c.StartedAt, c.FinishedAt = parseTime(started), parseOptionalTime(finished)
	return c, nil
}

// StartCheckRun records a disk check that starts now. A check row left
// unfinished by a stopped server is closed as interrupted first; the caller
// runs one check at a time.
func (s *Store) StartCheckRun(ctx context.Context, trigger domain.CheckTrigger, scope domain.CheckScope, now time.Time) (domain.CheckRun, error) {
	return withTx(ctx, s.db, func(tx *sql.Tx) (domain.CheckRun, error) {
		stamp := formatTime(now)
		if _, err := tx.ExecContext(ctx, `UPDATE check_runs SET finished_at = ?, aborted_reason = ? WHERE finished_at IS NULL`,
			stamp, domain.CheckAbortedInterrupted); err != nil {
			return domain.CheckRun{}, err
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO check_runs(trigger, scope, started_at) VALUES(?, ?, ?)`, string(trigger), string(scope), stamp)
		if err != nil {
			return domain.CheckRun{}, err
		}
		id, err := res.LastInsertId()
		if err != nil {
			return domain.CheckRun{}, err
		}
		return scanCheckRun(tx.QueryRowContext(ctx, `SELECT `+checkColumns+` FROM check_runs WHERE id = ?`, id))
	})
}

// FinishCheckRun records a check's counts and end; aborted is empty for a
// check that marked what it found.
func (s *Store) FinishCheckRun(ctx context.Context, id int64, checked, missing int, aborted string, now time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE check_runs SET finished_at = ?, checked = ?, missing = ?, aborted_reason = ? WHERE id = ?`,
		formatTime(now), checked, missing, aborted, id)
	return err
}

// LastCheckRun returns the newest visible disk check and whether there is one.
func (s *Store) LastCheckRun(ctx context.Context) (domain.CheckRun, bool, error) {
	return s.CheckRun(ctx, 0)
}

// CheckRun reads one disk check, or the latest when id is zero. A finished
// check of a record that has since been removed is hidden in both cases.
func (s *Store) CheckRun(ctx context.Context, id int64) (domain.CheckRun, bool, error) {
	const visible = `SELECT ` + checkColumns + ` FROM check_runs
		WHERE (finished_at IS NULL OR scope = 'all'
			OR (scope LIKE 'album:%' AND EXISTS (SELECT 1 FROM albums a WHERE a.id = substr(check_runs.scope, 7)))
			OR (scope LIKE 'playlist:%' AND EXISTS (SELECT 1 FROM playlists p WHERE p.id = substr(check_runs.scope, 10)))
			OR (scope LIKE 'music-video:%' AND EXISTS (SELECT 1 FROM music_videos m WHERE m.id = substr(check_runs.scope, 13))))`
	var row *sql.Row
	if id == 0 {
		row = s.readDB.QueryRowContext(ctx, visible+` ORDER BY id DESC LIMIT 1`)
	} else {
		row = s.readDB.QueryRowContext(ctx, visible+` AND id = ?`, id)
	}
	c, err := scanCheckRun(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.CheckRun{}, false, nil
	}
	return c, err == nil, err
}

// LastCheckedAt returns when a finished, not aborted check last covered the
// record: a whole-library check or one of the record. Nil when none did.
func (s *Store) LastCheckedAt(ctx context.Context, kind domain.ResourceKind, id string) (*time.Time, error) {
	var finished sql.NullString
	scope := domain.NewCheckScope(&domain.ResourceRef{Kind: kind, ID: id})
	err := s.readDB.QueryRowContext(ctx, `SELECT MAX(finished_at) FROM check_runs
		WHERE aborted_reason = '' AND finished_at IS NOT NULL AND scope IN (?, ?)`, string(domain.CheckScopeAll), string(scope)).Scan(&finished)
	if err != nil {
		return nil, err
	}
	return parseOptionalTime(finished), nil
}

// DoneFile is a snapshot. Path is resolved for disk I/O; StoredPath and
// CompletedAt are the exact SQLite audio-completion values compared when
// writing back so sidecar-only lyrics refreshes (SetFileLyricsState) do not
// invalidate a concurrent scan or in-place faststart migration.
type DoneFile struct {
	Key         domain.FileKey
	Path        string
	StoredPath  string
	CompletedAt string
	ALACDamage  *domain.ALACDamage
	SampleRate  int
}

// DoneFiles returns every done slot with a path, of one record when kind is
// set, else of the whole library.
func (s *Store) DoneFiles(ctx context.Context, kind domain.ResourceKind, id string) ([]DoneFile, error) {
	query := `SELECT owner_kind, owner_id, song_id, slot, path, COALESCE(completed_at, ''), alac_damage, sample_rate FROM files WHERE audio_state = 'done' AND path <> ''`
	var args []any
	if kind != "" {
		query += ` AND owner_kind = ? AND owner_id = ?`
		args = append(args, string(kind), id)
	}
	rows, err := s.readDB.QueryContext(ctx, query+` ORDER BY owner_kind, owner_id, song_id, slot`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	dir := s.DownloadsDir()
	var out []DoneFile
	for rows.Next() {
		var (
			f          DoneFile
			ownerKind  string
			alacDamage string
		)
		if err := rows.Scan(&ownerKind, &f.Key.OwnerID, &f.Key.SongID, &f.Key.Slot, &f.StoredPath, &f.CompletedAt, &alacDamage, &f.SampleRate); err != nil {
			return nil, err
		}
		f.Key.OwnerKind = domain.ResourceKind(ownerKind)
		f.Path = domain.ResolveStoredPath(dir, f.StoredPath)
		f.ALACDamage = domain.ParseALACDamage(alacDamage)
		out = append(out, f)
	}
	return out, rows.Err()
}

// HasResumableSlots reports whether the record still has at least one
// wanted (album) or listed (playlist), available audio slot in pending,
// running, or failed state — matching the predicate used by ResumeOwners and
// DueSlots (without the backoff timestamp filter).
func (s *Store) HasResumableSlots(ctx context.Context, kind domain.ResourceKind, id string) (bool, error) {
	join, err := slotJoin(kind)
	if err != nil {
		return false, err
	}
	var exists int
	err = s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+join+` AND f.audio_state IN ('pending', 'running', 'failed'))`, id).Scan(&exists)
	return exists == 1, err
}

// ResumeOwners lists who may still own resume checkpoints: records with at
// least one wanted/listed available audio slot in pending, running or failed
// state (as "<kind>:<id>"), and each queued or running run without a record
// by its id. Completed records are excluded so startup cleanup reclaims any
// leftover resume-job-* folders.
func (s *Store) ResumeOwners(ctx context.Context) ([]string, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT DISTINCT 'album:' || f.owner_id
		FROM files f
		JOIN tracks t ON t.album_id = f.owner_id AND t.song_id = f.song_id
		WHERE f.owner_kind = 'album' AND f.audio_state IN ('pending', 'running', 'failed')
			AND t.wanted = 1 AND t.availability = 'available'
		UNION ALL
		SELECT DISTINCT 'playlist:' || f.owner_id
		FROM files f
		JOIN playlist_tracks t ON t.playlist_id = f.owner_id AND t.song_id = f.song_id
		WHERE f.owner_kind = 'playlist' AND f.audio_state IN ('pending', 'running', 'failed')
			AND t.removed_at IS NULL AND t.availability = 'available'
		UNION ALL
		SELECT DISTINCT 'music-video:' || f.owner_id
		FROM files f
		JOIN music_videos m ON m.id = f.owner_id AND m.id = f.song_id
		WHERE f.owner_kind = 'music-video' AND f.audio_state IN ('pending', 'running', 'failed')
		UNION ALL
		SELECT id FROM runs WHERE status IN ('queued','running') AND resource_id IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var owner string
		if err := rows.Scan(&owner); err != nil {
			return nil, err
		}
		out = append(out, owner)
	}
	return out, rows.Err()
}
