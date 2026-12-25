package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"amdl/internal/domain"
)

// Keep control-plane state, item checkpoints and dedupe writes on the
// existing single writer. No transaction spans a network call.
func (s *Store) cloudWrite(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) CreateCloudJob(ctx context.Context, j domain.CloudJobDetail, input []byte) error {
	opts, err := json.Marshal(j.Options)
	if err != nil {
		return err
	}
	return s.cloudWrite(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO cloud_jobs(id,kind,account_id,target_storefront,source_url,source_storefront,title,artist_name,artwork_url,options_json,input_json,resolved_playlist_id,status,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, j.ID, j.Kind, j.AccountID, j.TargetStorefront, j.SourceURL, j.SourceStorefront, j.Title, j.ArtistName, j.ArtworkURL, string(opts), string(input), j.ResolvedPlaylistID, j.Status, formatTime(j.CreatedAt), formatTime(j.UpdatedAt))
		if err != nil {
			return err
		}
		for _, it := range j.Items {
			if err := writeCloudItem(ctx, tx, it); err != nil {
				return err
			}
		}
		return nil
	})
}

const cloudSummary = `SELECT j.id,j.kind,j.account_id,j.target_storefront,j.source_url,j.source_storefront,j.title,j.artist_name,j.artwork_url,j.options_json,j.resolved_playlist_id,j.status,j.error,j.created_at,j.started_at,j.finished_at,j.updated_at,
 count(i.id),count(*) FILTER(WHERE i.status='completed'),
 count(*) FILTER(WHERE i.outcome='uploaded'),count(*) FILTER(WHERE i.outcome='catalog_added'),
 count(*) FILTER(WHERE i.outcome='reused_existing'),count(*) FILTER(WHERE i.status='skipped'),
 count(*) FILTER(WHERE i.status IN ('failed','uploaded_unconfirmed','cleanup_failed'))
 FROM cloud_jobs j LEFT JOIN cloud_job_items i ON i.job_id=j.id `

func scanCloudSummary(r jobScanner) (j domain.CloudJobSummary, err error) {
	var opts, created, updated string
	var started, finished sql.NullString
	err = r.Scan(&j.ID, &j.Kind, &j.AccountID, &j.TargetStorefront, &j.SourceURL, &j.SourceStorefront, &j.Title, &j.ArtistName, &j.ArtworkURL, &opts, &j.ResolvedPlaylistID, &j.Status, &j.Error, &created, &started, &finished, &updated, &j.TotalItems, &j.CompletedItems, &j.UploadedItems, &j.CatalogAddedItems, &j.ReusedItems, &j.SkippedItems, &j.FailedItems)
	if err != nil {
		return j, err
	}
	j.CreatedAt, j.UpdatedAt = parseTime(created), parseTime(updated)
	j.StartedAt, j.FinishedAt = parseOptionalTime(started), parseOptionalTime(finished)
	err = json.Unmarshal([]byte(opts), &j.Options)
	return j, err
}

func (s *Store) ListCloudJobs(ctx context.Context, f domain.CloudJobListFilter) (domain.CloudJobListPage, error) {
	p := domain.CloudJobListPage{Limit: f.Limit, Offset: f.Offset, Jobs: []domain.CloudJobSummary{}}
	tx, err := s.readTx(ctx)
	if err != nil {
		return p, err
	}
	defer tx.Rollback()
	where := " WHERE 1=1"
	var args []any
	if f.AccountID != "" {
		where += " AND j.account_id=?"
		args = append(args, f.AccountID)
	}
	if f.Status != "" {
		where += " AND j.status=?"
		args = append(args, f.Status)
	}
	if f.Kind != "" {
		where += " AND j.kind=?"
		args = append(args, f.Kind)
	}
	if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM cloud_jobs j"+where, args...).Scan(&p.Total); err != nil {
		return p, err
	}
	rows, err := tx.QueryContext(ctx, cloudSummary+where+" GROUP BY j.id ORDER BY j.created_at DESC,j.rowid DESC LIMIT ? OFFSET ?", append(args, f.Limit, f.Offset)...)
	if err != nil {
		return p, err
	}
	defer rows.Close()
	for rows.Next() {
		j, err := scanCloudSummary(rows)
		if err != nil {
			return p, err
		}
		p.Jobs = append(p.Jobs, j)
	}
	return p, rows.Err()
}

const cloudItemColumns = `id,job_id,position,source_kind,source_ref,source_storefront,isrc,title,artist_name,album_name,duration_ms,status,outcome,reason,cloud_id,universal_id,target_catalog_id,local_path,uploaded_bytes,format,codec,playlist_appended,error,updated_at,dedupe_key`

func (s *Store) CloudJob(ctx context.Context, id string) (j domain.CloudJobDetail, err error) {
	tx, err := s.readTx(ctx)
	if err != nil {
		return j, err
	}
	defer tx.Rollback()
	j.JobSummary, err = scanCloudSummary(tx.QueryRowContext(ctx, cloudSummary+" WHERE j.id=? GROUP BY j.id", id))
	if errors.Is(err, sql.ErrNoRows) {
		return j, ErrJobNotFound
	}
	if err != nil {
		return j, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+cloudItemColumns+" FROM cloud_job_items WHERE job_id=? ORDER BY position", id)
	if err != nil {
		return j, err
	}
	defer rows.Close()
	for rows.Next() {
		var i domain.CloudJobItem
		var updated string
		if err = rows.Scan(&i.ID, &i.JobID, &i.Position, &i.SourceKind, &i.SourceRef, &i.SourceStorefront, &i.ISRC, &i.Title, &i.ArtistName, &i.AlbumName, &i.DurationMS, &i.Status, &i.Outcome, &i.Reason, &i.CloudID, &i.UniversalID, &i.TargetCatalogID, &i.LocalPath, &i.UploadedBytes, &i.Format, &i.Codec, &i.PlaylistAppended, &i.Error, &updated, &i.DedupeKey); err != nil {
			return j, err
		}
		i.UpdatedAt = parseTime(updated)
		j.Items = append(j.Items, i)
	}
	return j, rows.Err()
}

func (s *Store) CloudJobInput(ctx context.Context, id string, v any) error {
	var data []byte
	if err := s.readDB.QueryRowContext(ctx, "SELECT input_json FROM cloud_jobs WHERE id=?", id).Scan(&data); err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func writeCloudItem(ctx context.Context, tx *sql.Tx, i domain.CloudJobItem) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO cloud_job_items(`+cloudItemColumns+`) VALUES(`+placeholders(25)+`)
 ON CONFLICT(id) DO UPDATE SET title=excluded.title,artist_name=excluded.artist_name,album_name=excluded.album_name,duration_ms=excluded.duration_ms,status=excluded.status,
 outcome=excluded.outcome,reason=excluded.reason,cloud_id=excluded.cloud_id,universal_id=excluded.universal_id,local_path=excluded.local_path,uploaded_bytes=excluded.uploaded_bytes,
 format=excluded.format,codec=excluded.codec,playlist_appended=excluded.playlist_appended,error=excluded.error,updated_at=excluded.updated_at,dedupe_key=excluded.dedupe_key`,
		i.ID, i.JobID, i.Position, i.SourceKind, i.SourceRef, i.SourceStorefront, i.ISRC, i.Title, i.ArtistName, i.AlbumName, i.DurationMS, i.Status, i.Outcome, i.Reason, i.CloudID, i.UniversalID, i.TargetCatalogID, i.LocalPath, i.UploadedBytes, i.Format, i.Codec, i.PlaylistAppended, i.Error, formatTime(i.UpdatedAt), i.DedupeKey)
	return err
}

// ErrCloudJobAccountMismatch is returned when an in-flight cloud job item write
// targets a cloud_jobs row whose account_id no longer matches the caller's
// expected account (for example after SyncAccounts replacement or migration).
var ErrCloudJobAccountMismatch = errors.New("cloud job account mismatch")

func (s *Store) SaveCloudItem(ctx context.Context, account string, i domain.CloudJobItem) error {
	return s.cloudWrite(ctx, func(tx *sql.Tx) error {
		var jobAccount string
		err := tx.QueryRowContext(ctx, "SELECT account_id FROM cloud_jobs WHERE id=?", i.JobID).Scan(&jobAccount)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrJobNotFound
		}
		if err != nil {
			return err
		}
		if jobAccount != account {
			return ErrCloudJobAccountMismatch
		}
		if err := writeCloudItem(ctx, tx, i); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE cloud_jobs SET updated_at=? WHERE id=?", formatTime(i.UpdatedAt), i.JobID); err != nil {
			return err
		}
		if i.Outcome != domain.CloudOutcomeUploaded {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO cloud_upload_ledger(account_id,dedupe_key,source_ref,cloud_id,universal_id,title,artist_name,album_name,format,codec,uploaded_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)`, jobAccount, i.DedupeKey, i.SourceRef, i.CloudID, i.UniversalID, i.Title, i.ArtistName, i.AlbumName, i.Format, i.Codec, formatTime(i.UpdatedAt))
		return err
	})
}

func (s *Store) NextCloudJob(ctx context.Context) (string, error) {
	var id string
	err := s.readDB.QueryRowContext(ctx, "SELECT id FROM cloud_jobs WHERE status='queued' ORDER BY created_at,rowid LIMIT 1").Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (s *Store) SetCloudJob(ctx context.Context, j domain.CloudJobSummary) error {
	return s.cloudWrite(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE cloud_jobs SET status=?,error=?,resolved_playlist_id=?,started_at=?,finished_at=?,updated_at=? WHERE id=?`, j.Status, j.Error, j.ResolvedPlaylistID, formatOptionalTime(j.StartedAt), formatOptionalTime(j.FinishedAt), formatTime(j.UpdatedAt), j.ID)
		if err != nil {
			return err
		}
		switch j.Status {
		case domain.CloudJobCancelled, domain.CloudJobFailed:
			_, err = tx.ExecContext(ctx, `UPDATE cloud_job_items SET status=?,error=?,updated_at=? WHERE job_id=? AND status IN ('queued','checking','downloading','uploading')`, j.Status, j.Error, formatTime(j.UpdatedAt), j.ID)
		case domain.CloudJobQueued:
			_, err = tx.ExecContext(ctx, `UPDATE cloud_job_items SET status='queued',error='',updated_at=? WHERE job_id=? AND status IN ('failed','cancelled')`, formatTime(j.UpdatedAt), j.ID)
		}
		return err
	})
}

func (s *Store) MarkCloudPlaylistAppended(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE cloud_job_items SET playlist_appended=1,updated_at=? WHERE job_id=? AND status='completed'`, formatTime(now()), id)
	return err
}

func (s *Store) DeleteCloudJob(ctx context.Context, id string) error {
	return s.cloudWrite(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM cloud_job_items WHERE job_id=?", id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM cloud_jobs WHERE id=?", id)
		return err
	})
}
