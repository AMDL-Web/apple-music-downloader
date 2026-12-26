package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"amdl/internal/domain"
)

// ListActiveJobs returns every queued run (and every running run when
// includeRunning is set), queued runs first in claim order. Unlike ListJobs it
// has no page cap, so bulk queue clearing sees the entire backlog. Runs with
// corrupt overrides are still returned so they can be stopped.
func (s *Store) ListActiveJobs(ctx context.Context, includeRunning bool) ([]domain.Job, error) {
	tx, err := s.readTx(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	where := `j.status = '` + string(domain.JobQueued) + `'`
	if includeRunning {
		where = `j.status IN ('` + string(domain.JobQueued) + `','` + string(domain.JobRunning) + `')`
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+jobBaseColumns+` FROM runs j
		WHERE `+where+`
		ORDER BY CASE WHEN j.status = '`+string(domain.JobQueued)+`' THEN 0 ELSE 1 END,
			j.priority ASC, j.queue_order ASC, j.rowid ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Job, 0)
	for rows.Next() {
		job, err := scanJobBase(rows)
		if err != nil && !errors.Is(err, ErrCorruptOverrides) {
			return nil, err
		}
		out = append(out, job)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := fillJobItemCounts(ctx, tx, out); err != nil {
		return nil, err
	}
	return out, nil
}

// ListNoRecordTerminalJobIDs returns the ids of runs that belong to no record
// (stations, 1.x history) whose status is in statuses.
func (s *Store) ListNoRecordTerminalJobIDs(ctx context.Context, statuses []domain.JobStatus) ([]string, error) {
	if len(statuses) == 0 {
		return []string{}, nil
	}
	args := make([]any, 0, len(statuses))
	for _, st := range statuses {
		if !st.IsTerminal() {
			return nil, fmt.Errorf("status %q is not terminal", st)
		}
		args = append(args, string(st))
	}
	rows, err := s.readDB.QueryContext(ctx, `SELECT id FROM runs WHERE resource_id IS NULL AND status IN (`+placeholders(len(args))+`) ORDER BY rowid ASC`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]string, 0)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// RecordHasDoneFiles includes an existing file awaiting a confirmed
// replacement. Clearing that run must keep the record and its original path.
func (s *Store) RecordHasDoneFiles(ctx context.Context, kind domain.ResourceKind, id string) (bool, error) {
	var has bool
	err := s.readDB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM files WHERE owner_kind=? AND owner_id=?
		AND (audio_state='done' OR replace_pending=1))`, string(kind), id).Scan(&has)
	return has, err
}

// ListOverflowQueuedRecords includes first adds waiting for their first run
// and confirmed replacements waiting for space, even after a restart.
// Running records are handled separately according to IncludeRunning.
func (s *Store) ListOverflowQueuedRecords(ctx context.Context) ([]RecordRef, error) {
	rows, err := s.readDB.QueryContext(ctx, `
		WITH ready(kind,id,priority,added_at,resolved_at) AS (
			SELECT 'album',id,priority,added_at,resolved_at FROM albums WHERE paused=0 AND catalog_state='ok'
			UNION ALL
			SELECT 'playlist',id,priority,added_at,resolved_at FROM playlists WHERE paused=0 AND catalog_state='ok'
			UNION ALL
			SELECT 'music-video',id,priority,added_at,resolved_at FROM music_videos WHERE paused=0 AND catalog_state='ok'
		)
		SELECT kind,id,priority,added_at FROM ready q WHERE
			(q.resolved_at IS NULL AND NOT EXISTS (
				SELECT 1 FROM runs r WHERE r.resource_kind=q.kind AND r.resource_id=q.id))
			OR ((q.kind,q.id) IN (
				SELECT owner_kind,owner_id FROM files WHERE audio_state='pending' AND replace_pending=1)
				AND NOT EXISTS (SELECT 1 FROM runs r WHERE r.resource_kind=q.kind AND r.resource_id=q.id
								AND r.status IN ('queued','running')))
		ORDER BY 3,4,2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]RecordRef, 0)
	for rows.Next() {
		var ref RecordRef
		var kind, added string
		if err := rows.Scan(&kind, &ref.ID, &ref.Priority, &added); err != nil {
			return nil, err
		}
		ref.Kind = domain.ResourceKind(kind)
		out = append(out, ref)
	}
	return out, rows.Err()
}

// ClearPending removes every pending add in state (or every row when state is
// empty) in one transaction and detaches any orphan runs of missing records,
// returning how many rows were removed.
func (s *Store) ClearPending(ctx context.Context, state domain.PendingAddState) (int, error) {
	return withTx(ctx, s.db, func(tx *sql.Tx) (int, error) {
		query, args := `SELECT id, kind, catalog_id, album_hint FROM pending_adds`, []any{}
		if state != "" {
			query += ` WHERE state = ?`
			args = append(args, string(state))
		}
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return 0, err
		}
		type pendingRow struct {
			id        int64
			kind      domain.PendingAddKind
			catalogID string
			albumHint string
		}
		var list []pendingRow
		for rows.Next() {
			var p pendingRow
			var kind string
			if err := rows.Scan(&p.id, &kind, &p.catalogID, &p.albumHint); err != nil {
				rows.Close()
				return 0, err
			}
			p.kind = domain.PendingAddKind(kind)
			list = append(list, p)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return 0, err
		}
		rows.Close()
		if len(list) == 0 {
			return 0, nil
		}
		if state != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM pending_adds WHERE state = ?`, string(state)); err != nil {
				return 0, err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `DELETE FROM pending_adds`); err != nil {
				return 0, err
			}
		}
		for _, p := range list {
			switch p.kind {
			case domain.PendingAlbum:
				if err := detachRunsOfMissingRecord(ctx, tx, domain.ResourceAlbum, p.catalogID); err != nil {
					return 0, err
				}
			case domain.PendingPlaylist:
				if err := detachRunsOfMissingRecord(ctx, tx, domain.ResourcePlaylist, p.catalogID); err != nil {
					return 0, err
				}
			case domain.PendingSong:
				if p.albumHint != "" {
					if err := detachRunsOfMissingRecord(ctx, tx, domain.ResourceAlbum, p.albumHint); err != nil {
						return 0, err
					}
				}
			}
		}
		return len(list), nil
	})
}
