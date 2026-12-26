package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"time"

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
	staged, err := stagedCloudFiles(j, input)
	if err != nil {
		return err
	}
	return s.cloudWrite(ctx, func(tx *sql.Tx) error {
		// Some embedded callers supply accounts externally. Once the store
		// has accounts, even deleting the last one must fence stale enqueues.
		var allowed bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE id=?)
			OR (NOT EXISTS(SELECT 1 FROM accounts) AND NOT EXISTS(SELECT 1 FROM config_meta WHERE key=?))`,
			j.AccountID, accountsTableActiveMetaKey).Scan(&allowed); err != nil {
			return err
		}
		if !allowed {
			return ErrAccountNotFound
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO cloud_jobs(id,kind,account_id,target_storefront,source_url,source_storefront,title,artist_name,artwork_url,options_json,input_json,resolved_playlist_id,status,created_at,updated_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`, j.ID, j.Kind, j.AccountID, j.TargetStorefront, j.SourceURL, j.SourceStorefront, j.Title, j.ArtistName, j.ArtworkURL, string(opts), string(input), j.ResolvedPlaylistID, j.Status, formatTime(j.CreatedAt), formatTime(j.UpdatedAt))
		if err != nil {
			return err
		}
		if len(staged) > 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO config_meta(key,value,updated_at) VALUES(?,?,?)`,
				cloudCleanupPendingMetaPrefix+j.ID, string(staged), formatTime(j.CreatedAt)); err != nil {
				return err
			}
		}
		for _, it := range j.Items {
			if it.JobID != j.ID {
				return ErrCloudJobAccountMismatch
			}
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

func loadCloudJob(ctx context.Context, tx *sql.Tx, id string) (j domain.CloudJobDetail, err error) {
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

func (s *Store) CloudJob(ctx context.Context, id string) (j domain.CloudJobDetail, err error) {
	tx, err := s.readTx(ctx)
	if err != nil {
		return j, err
	}
	defer tx.Rollback()
	return loadCloudJob(ctx, tx, id)
}

// ClaimCloudJob atomically claims the oldest queued cloud job, marking it
// running and returning its full detail and private input payload in a single
// writer transaction so concurrent DeleteAccount or CancelJob cannot race it.
func (s *Store) ClaimCloudJob(ctx context.Context, startedAt time.Time) (j domain.CloudJobDetail, input []byte, ok bool, err error) {
	stamp := formatTime(startedAt)
	err = s.cloudWrite(ctx, func(tx *sql.Tx) error {
		var id string
		err := tx.QueryRowContext(ctx, `UPDATE cloud_jobs SET status='running',started_at=?,updated_at=?
			WHERE id=(SELECT id FROM cloud_jobs WHERE status='queued' ORDER BY created_at,rowid LIMIT 1)
			RETURNING id,input_json`, stamp, stamp).Scan(&id, &input)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		j, err = loadCloudJob(ctx, tx, id)
		if err != nil {
			return err
		}
		ok = true
		return nil
	})
	return j, input, ok, err
}

func writeCloudItem(ctx context.Context, tx *sql.Tx, i domain.CloudJobItem) error {
	res, err := tx.ExecContext(ctx, `INSERT INTO cloud_job_items(`+cloudItemColumns+`) VALUES(`+placeholders(25)+`)
 ON CONFLICT(id) DO UPDATE SET title=excluded.title,artist_name=excluded.artist_name,album_name=excluded.album_name,duration_ms=excluded.duration_ms,status=excluded.status,
 outcome=excluded.outcome,reason=excluded.reason,cloud_id=excluded.cloud_id,universal_id=excluded.universal_id,local_path=excluded.local_path,uploaded_bytes=excluded.uploaded_bytes,
 format=excluded.format,codec=excluded.codec,playlist_appended=excluded.playlist_appended,error=excluded.error,updated_at=excluded.updated_at,dedupe_key=excluded.dedupe_key
 WHERE cloud_job_items.job_id=excluded.job_id`,
		i.ID, i.JobID, i.Position, i.SourceKind, i.SourceRef, i.SourceStorefront, i.ISRC, i.Title, i.ArtistName, i.AlbumName, i.DurationMS, i.Status, i.Outcome, i.Reason, i.CloudID, i.UniversalID, i.TargetCatalogID, i.LocalPath, i.UploadedBytes, i.Format, i.Codec, i.PlaylistAppended, i.Error, formatTime(i.UpdatedAt), i.DedupeKey)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err == nil && n == 0 {
		return ErrCloudJobAccountMismatch
	}
	return err
}

// ErrCloudJobAccountMismatch rejects writes outside the caller's job or account.
var ErrCloudJobAccountMismatch = errors.New("cloud job account mismatch")

func (s *Store) SaveCloudItem(ctx context.Context, account string, i domain.CloudJobItem) error {
	_, err := s.SaveCloudItemResolved(ctx, account, i)
	return err
}

// SaveCloudItemResolved verifies parent job ownership (allowing a genuine
// SyncAccounts same-name account replacement recorded for this specific job)
// and persists both the item checkpoint and any uploaded ledger entry under
// the authoritative current owner account_id, returning that owner account_id.
func (s *Store) SaveCloudItemResolved(ctx context.Context, account string, i domain.CloudJobItem) (string, error) {
	var owner string
	err := s.cloudWrite(ctx, func(tx *sql.Tx) error {
		jobAccount, err := cloudJobOwnerTx(ctx, tx, i.JobID, account)
		if err != nil {
			return err
		}
		if err := writeCloudItem(ctx, tx, i); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE cloud_jobs SET updated_at=? WHERE id=?", formatTime(i.UpdatedAt), i.JobID); err != nil {
			return err
		}
		owner = jobAccount
		if i.Outcome != domain.CloudOutcomeUploaded {
			return nil
		}
		_, err = tx.ExecContext(ctx, `INSERT OR REPLACE INTO cloud_upload_ledger(account_id,dedupe_key,source_ref,cloud_id,universal_id,title,artist_name,album_name,format,codec,uploaded_at)
 VALUES(?,?,?,?,?,?,?,?,?,?,?)`, jobAccount, i.DedupeKey, i.SourceRef, i.CloudID, i.UniversalID, i.Title, i.ArtistName, i.AlbumName, i.Format, i.Codec, formatTime(i.UpdatedAt))
		return err
	})
	return owner, err
}

func cloudJobOwnerTx(ctx context.Context, tx *sql.Tx, jobID, claimant string) (string, error) {
	var owner string
	var migrated bool
	err := tx.QueryRowContext(ctx, `SELECT account_id, status='running' AND
		EXISTS(SELECT 1 FROM config_meta WHERE key=? AND value=?) AND
		EXISTS(SELECT 1 FROM accounts WHERE id=cloud_jobs.account_id)
		FROM cloud_jobs WHERE id=?`, cloudJobMigratedMetaPrefix+jobID, claimant, jobID).Scan(&owner, &migrated)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrJobNotFound
	}
	if err != nil {
		return "", err
	}
	if owner != claimant && !migrated {
		return "", ErrCloudJobAccountMismatch
	}
	return owner, nil
}

// CloudJobUpload resolves the owner and checks its ledger in one WAL snapshot.
// A migration while the worker hashes the file must not turn a hit into a miss.
func (s *Store) CloudJobUpload(ctx context.Context, jobID, claimant, key string) (domain.CloudJobItem, bool, error) {
	var i domain.CloudJobItem
	tx, err := s.readTx(ctx)
	if err != nil {
		return i, false, err
	}
	defer tx.Rollback()
	owner, err := cloudJobOwnerTx(ctx, tx, jobID, claimant)
	if err != nil {
		return i, false, err
	}
	err = tx.QueryRowContext(ctx, `SELECT cloud_id,universal_id,title,artist_name,album_name,format,codec
		FROM cloud_upload_ledger WHERE account_id=? AND dedupe_key=?`, owner, key).
		Scan(&i.CloudID, &i.UniversalID, &i.Title, &i.ArtistName, &i.AlbumName, &i.Format, &i.Codec)
	if errors.Is(err, sql.ErrNoRows) {
		return i, false, nil
	}
	return i, err == nil, err
}

func (s *Store) SetCloudJob(ctx context.Context, j domain.CloudJobSummary) error {
	return s.cloudWrite(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE cloud_jobs SET status=?,error=?,resolved_playlist_id=?,started_at=?,finished_at=?,updated_at=? WHERE id=?`, j.Status, j.Error, j.ResolvedPlaylistID, formatOptionalTime(j.StartedAt), formatOptionalTime(j.FinishedAt), formatTime(j.UpdatedAt), j.ID)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return ErrJobNotFound
		}
		switch j.Status {
		case domain.CloudJobCancelled, domain.CloudJobFailed:
			_, err = tx.ExecContext(ctx, `UPDATE cloud_job_items SET status=?,error=?,updated_at=? WHERE job_id=? AND status IN ('queued','checking','downloading','uploading')`, j.Status, j.Error, formatTime(j.UpdatedAt), j.ID)
		case domain.CloudJobQueued:
			_, err = tx.ExecContext(ctx, `UPDATE cloud_job_items SET status='queued',error='',updated_at=? WHERE job_id=? AND status IN ('failed','cancelled')`, formatTime(j.UpdatedAt), j.ID)
		}
		if err != nil {
			return err
		}
		if j.Status != domain.CloudJobRunning {
			_, err = tx.ExecContext(ctx, `DELETE FROM config_meta WHERE key = ?`, cloudJobMigratedMetaPrefix+j.ID)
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
		if _, err := tx.ExecContext(ctx, `DELETE FROM config_meta WHERE key = ?`, cloudJobMigratedMetaPrefix+id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM cloud_job_items WHERE job_id=?", id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM cloud_jobs WHERE id=?", id)
		return err
	})
}

const (
	accountsTableActiveMetaKey    = "accounts_table_active"
	cloudJobMigratedMetaPrefix    = "cloud_job_migrated:"
	cloudCleanupPendingMetaPrefix = "cloud_cleanup_pending:"
)

type cloudFileStamp struct {
	Device, Index  uint64
	Size, Modified int64
}

type cloudCleanup struct {
	JobID, AccountID string
	Files            map[string]cloudFileStamp
}

// Capture the original staged files at handoff, before any worker can run.
// Never adopt a pathname found for the first time during account deletion.
func stagedCloudFiles(j domain.CloudJobDetail, input []byte) ([]byte, error) {
	if j.Kind != domain.CloudJobKindUploadFiles {
		return nil, nil
	}
	var in struct {
		Cleanup     bool
		ArtworkPath string
	}
	if err := json.Unmarshal(input, &in); err != nil || !in.Cleanup {
		return nil, err
	}
	entry := cloudCleanup{JobID: j.ID, AccountID: j.AccountID, Files: make(map[string]cloudFileStamp)}
	add := func(path string) error {
		if path == "" {
			return nil
		}
		fi, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if fi.Mode().IsRegular() {
			stamp, err := cloudStamp(path, fi)
			if err != nil {
				return err
			}
			entry.Files[path] = stamp
		}
		return nil
	}
	for _, it := range j.Items {
		if it.SourceKind == "local_file" {
			if err := add(it.LocalPath); err != nil {
				return nil, err
			}
		}
	}
	if err := add(in.ArtworkPath); err != nil {
		return nil, err
	}
	return json.Marshal(entry)
}

// TakeCloudCleanupPendingForAccount lists pending paths without acknowledging
// them. Only successful cleanup can consume a job's manifest.
func (s *Store) TakeCloudCleanupPendingForAccount(ctx context.Context, accountID string) ([]string, error) {
	pending, err := pendingCloudCleanup(ctx, s.readDB, accountID, "")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, entry := range pending {
		for path := range entry.Files {
			paths = append(paths, path)
		}
	}
	return paths, nil
}

func pendingCloudCleanup(ctx context.Context, q rowsQueryer, accountID, finishingID string) ([]cloudCleanup, error) {
	rows, err := q.QueryContext(ctx, `SELECT m.value FROM config_meta m
		LEFT JOIN cloud_jobs j ON j.id=substr(m.key,?)
		WHERE m.key GLOB ? AND (?='' OR json_extract(m.value,'$.AccountID')=?)
		AND (j.id IS NULL OR j.status='completed' OR j.id=?)
		AND (?='' OR m.key=?)`, len(cloudCleanupPendingMetaPrefix)+1, cloudCleanupPendingMetaPrefix+"*",
		accountID, accountID, finishingID, finishingID, cloudCleanupPendingMetaPrefix+finishingID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []cloudCleanup
	for rows.Next() {
		var data []byte
		if err := rows.Scan(&data); err != nil {
			return nil, err
		}
		var entry cloudCleanup
		if err := json.Unmarshal(data, &entry); err != nil {
			return nil, err
		}
		pending = append(pending, entry)
	}
	return pending, rows.Err()
}

func cloudFileReferences(ctx context.Context, tx *sql.Tx, excludeJob string) (map[cloudFileStamp]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT i.local_path FROM cloud_job_items i JOIN cloud_jobs j ON j.id=i.job_id
			WHERE j.id<>? AND j.status<>'completed' AND i.local_path<>''
		UNION ALL SELECT json_extract(input_json,'$.ArtworkPath') FROM cloud_jobs
			WHERE id<>? AND status<>'completed' AND json_valid(input_json) AND json_extract(input_json,'$.ArtworkPath')<>''`, excludeJob, excludeJob)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	refs := make(map[cloudFileStamp]bool)
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		info, err := os.Stat(path) // follow surviving aliases
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		stamp, err := cloudStamp(path, info)
		if err != nil {
			return nil, err
		}
		refs[stamp] = true
	}
	return refs, rows.Err()
}

// CleanupCloudFiles runs after deletion commits or when a worker is done
// reading its own files. Serialize reference checks and acknowledgement with
// enqueue. A failed transaction leaves the manifest for another attempt.
func (s *Store) CleanupCloudFiles(ctx context.Context, accountID, finishingID string) {
	err := s.cloudWrite(ctx, func(tx *sql.Tx) error {
		pending, err := pendingCloudCleanup(ctx, tx, accountID, finishingID)
		if err != nil || len(pending) == 0 {
			return err
		}
		refs, err := cloudFileReferences(ctx, tx, finishingID)
		if err != nil {
			return err
		}
		for _, entry := range pending {
			retry := false
			for path, expected := range entry.Files {
				info, err := os.Lstat(path)
				if errors.Is(err, os.ErrNotExist) {
					continue
				}
				if err != nil {
					return err
				}
				if !info.Mode().IsRegular() {
					continue
				}
				actual, err := cloudStamp(path, info)
				if err != nil {
					return err
				}
				if actual != expected {
					continue // The original is gone. Never delete its replacement.
				}
				if refs[expected] {
					retry = true
					continue
				}
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					slog.Warn("remove staged cloud upload", "job_id", entry.JobID, "err", err)
					retry = true
				}
			}
			if !retry {
				if _, err := tx.ExecContext(ctx, "DELETE FROM config_meta WHERE key=?", cloudCleanupPendingMetaPrefix+entry.JobID); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		slog.Warn("clean up staged cloud uploads", "err", err)
	}
}
