package db

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"amdl/internal/domain"
)

const insertItemSQL = `INSERT INTO run_items(id,job_id,adam_id,kind,idx,title,artist,album,duration_ms,artwork_url,has_lyrics,lyrics_status,status,download_progress,decrypt_progress,download_bytes,progress_resolved,progress_remuxed,progress_verified,progress_tagged,progress_saved,codec,quality_label,bit_depth,sample_rate,bitrate,file_size,alac_damage,codec_fallback,retry_kind,attempt,max_attempts,status_message,output_path,error,slot,owner_kind,owner_id,created_at,updated_at)
	VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`

const updateItemSQL = `UPDATE run_items SET title=?,artist=?,album=?,duration_ms=?,artwork_url=?,has_lyrics=?,lyrics_status=?,status=?,download_progress=?,decrypt_progress=?,download_bytes=?,progress_resolved=?,progress_remuxed=?,progress_verified=?,progress_tagged=?,progress_saved=?,codec=?,quality_label=CASE WHEN ? <> '' THEN ? ELSE quality_label END,bit_depth=?,sample_rate=?,bitrate=?,file_size=?,alac_damage=?,codec_fallback=?,retry_kind=?,attempt=?,max_attempts=?,status_message=?,output_path=?,error=?,updated_at=? WHERE id=?`

func itemInsertArgs(item domain.JobItem) []any {
	return []any{
		item.ID, item.JobID, item.AdamID, item.Kind, item.Index, item.Title, item.Artist, item.Album, item.DurationMS, item.ArtworkURL, item.HasLyrics, string(item.LyricsStatus),
		string(item.Status), item.Progress.Download, item.Progress.Decrypt, item.Progress.DownloadBytes, item.Progress.Resolved, item.Progress.Remuxed, item.Progress.Verified, item.Progress.Tagged, item.Progress.Saved,
		item.Codec, item.QualityLabel, item.BitDepth, item.SampleRate, item.Bitrate, item.FileSize, item.ALACDamage.MarshalColumn(), item.CodecFallback.MarshalColumn(), item.RetryKind, item.Attempt, item.MaxAttempts, item.StatusMessage, item.OutputPath, item.Error, itemSlot(item.Slot), string(item.OwnerKind), item.OwnerID, formatTime(item.CreatedAt), formatTime(item.UpdatedAt),
	}
}

func itemUpdateArgs(item domain.JobItem) []any {
	return []any{
		item.Title, item.Artist, item.Album, item.DurationMS, item.ArtworkURL, item.HasLyrics, string(item.LyricsStatus), string(item.Status),
		item.Progress.Download, item.Progress.Decrypt, item.Progress.DownloadBytes, item.Progress.Resolved, item.Progress.Remuxed, item.Progress.Verified, item.Progress.Tagged, item.Progress.Saved,
		item.Codec, item.QualityLabel, item.QualityLabel, item.BitDepth, item.SampleRate, item.Bitrate, item.FileSize, item.ALACDamage.MarshalColumn(), item.CodecFallback.MarshalColumn(), item.RetryKind, item.Attempt, item.MaxAttempts, item.StatusMessage, item.OutputPath, item.Error, formatTime(item.UpdatedAt), item.ID,
	}
}

func syncEmbeddedVideoTrackArtwork(ctx context.Context, x execer, item domain.JobItem) error {
	if item.Kind != string(domain.ResourceMusicVideo) || item.ArtworkURL == "" || item.OwnerID == "" || item.AdamID == "" {
		return nil
	}
	switch item.OwnerKind {
	case domain.ResourceAlbum:
		_, err := x.ExecContext(ctx, `UPDATE tracks SET artwork_url = ? WHERE album_id = ? AND song_id = ? AND artwork_url <> ?`,
			item.ArtworkURL, item.OwnerID, item.AdamID, item.ArtworkURL)
		return err
	case domain.ResourcePlaylist:
		_, err := x.ExecContext(ctx, `UPDATE playlist_tracks SET artwork_url = ? WHERE playlist_id = ? AND song_id = ? AND artwork_url <> ?`,
			item.ArtworkURL, item.OwnerID, item.AdamID, item.ArtworkURL)
		return err
	default:
		return nil
	}
}

func (s *Store) CreateItem(ctx context.Context, item domain.JobItem) error {
	if _, err := s.db.ExecContext(ctx, insertItemSQL, itemInsertArgs(item)...); err != nil {
		return err
	}
	return syncEmbeddedVideoTrackArtwork(ctx, s.db, item)
}

// CreateItems inserts items in one transaction using a prepared statement.
func (s *Store) CreateItems(ctx context.Context, items []domain.JobItem) error {
	if len(items) == 0 {
		return nil
	}
	_, err := withTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		stmt, err := tx.PrepareContext(ctx, insertItemSQL)
		if err != nil {
			return struct{}{}, err
		}
		defer stmt.Close()
		for _, item := range items {
			if _, err := stmt.ExecContext(ctx, itemInsertArgs(item)...); err != nil {
				return struct{}{}, err
			}
			if err := syncEmbeddedVideoTrackArtwork(ctx, tx, item); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

func itemSlot(slot string) string {
	if slot == "" {
		return domain.SlotMain
	}
	return slot
}

func (s *Store) UpdateItem(ctx context.Context, item domain.JobItem) error {
	if _, err := s.db.ExecContext(ctx, updateItemSQL, itemUpdateArgs(item)...); err != nil {
		return err
	}
	return syncEmbeddedVideoTrackArtwork(ctx, s.db, item)
}

// UpdateItemAndAddEvent persists an item update and its corresponding event in
// one SQLite transaction, opportunistically coalescing concurrent callers into
// a shared transaction while the writer is busy with zero idle batching delay.
func (s *Store) UpdateItemAndAddEvent(ctx context.Context, item domain.JobItem, event domain.Event) (domain.Event, error) {
	return s.updateItemAndAddEventGrouped(ctx, item, event)
}

// CancelUnfinishedItemsWithEvents cancels every unfinished item of jobID in a
// single bulk UPDATE and persists all accompanying events in the same
// transaction, returning the stored events with their assigned ids.
func (s *Store) CancelUnfinishedItemsWithEvents(ctx context.Context, jobID, statusMessage string, updatedAt time.Time, events []domain.Event) ([]domain.Event, error) {
	return withTx(ctx, s.db, func(tx *sql.Tx) ([]domain.Event, error) {
		if err := cancelUnfinishedItems(ctx, tx, jobID, statusMessage, updatedAt); err != nil {
			return nil, err
		}
		if len(events) == 0 {
			return nil, nil
		}
		stmt, err := tx.PrepareContext(ctx, `INSERT INTO run_events(job_id,item_id,type,phase,message,payload,created_at) VALUES(?,?,?,?,?,?,?)`)
		if err != nil {
			return nil, err
		}
		defer stmt.Close()
		stored := make([]domain.Event, len(events))
		for i, ev := range events {
			if ev.CreatedAt.IsZero() {
				ev.CreatedAt = updatedAt
			}
			res, err := stmt.ExecContext(ctx, ev.JobID, ev.ItemID, string(ev.Type), ev.Phase, ev.Message, string(ev.Payload), formatTime(ev.CreatedAt))
			if err != nil {
				return nil, err
			}
			ev.ID, _ = res.LastInsertId()
			stored[i] = ev
		}
		return stored, nil
	})
}

// Shared by ordinary retries and lost-output recovery, which have opposite
// terminal-state predicates. Keep in sync with domain.JobItem.ResetForRetry.
const resetItemsSQL = `UPDATE run_items
	SET status=?, download_progress=0, decrypt_progress=0, download_bytes=0,
		progress_resolved=0, progress_remuxed=0, progress_verified=0, progress_tagged=0, progress_saved=0,
		codec='', quality_label='', bit_depth=0, sample_rate=0, bitrate=0, file_size=0, alac_damage='', codec_fallback='',
		lyrics_status='', retry_kind='', attempt=0, max_attempts=0, status_message='', error='', updated_at=?`

// ResetItems returns the items itemIDs of jobID that have not finished (i.e.
// are neither completed nor skipped_existing) to their pre-download queued
// state, in one statement per few hundred ids, so callers holding scheduling
// locks don't pay one round-trip per item on large collections. Other items of
// the job keep their state.
func (s *Store) ResetItems(ctx context.Context, jobID string, itemIDs []string, updatedAt time.Time) error {
	const chunk = 500
	for len(itemIDs) > 0 {
		ids := itemIDs[:min(chunk, len(itemIDs))]
		itemIDs = itemIDs[len(ids):]
		args := []any{string(domain.ItemQueued), formatTime(updatedAt), jobID, string(domain.ItemCompleted), string(domain.ItemSkipped)}
		for _, id := range ids {
			args = append(args, id)
		}
		if _, err := s.db.ExecContext(ctx, resetItemsSQL+`
			WHERE job_id=? AND status NOT IN (?,?) AND id IN (`+strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")+`)`, args...); err != nil {
			return err
		}
	}
	return nil
}

// CancelUnfinishedItems ends every item of jobID that has not reached a
// terminal state (completed, skipped_existing, failed or cancelled) as
// cancelled with statusMessage, in one statement. It is the queued-job form of
// the per-item cancel internal/media writes while a job runs; other columns
// keep the item's last state.
func (s *Store) CancelUnfinishedItems(ctx context.Context, jobID, statusMessage string, updatedAt time.Time) error {
	return cancelUnfinishedItems(ctx, s.db, jobID, statusMessage, updatedAt)
}

func cancelUnfinishedItems(ctx context.Context, x execer, jobID, statusMessage string, updatedAt time.Time) error {
	_, err := x.ExecContext(ctx, `UPDATE run_items SET status=?, status_message=?, updated_at=?
		WHERE job_id=? AND status NOT IN (?,?,?,?,?)`,
		string(domain.ItemCancelled), statusMessage, formatTime(updatedAt), jobID,
		string(domain.ItemCompleted), string(domain.ItemSkipped), string(domain.ItemUnavailable), string(domain.ItemFailed), string(domain.ItemCancelled))
	return err
}

// DeleteItem removes a single item row. Used when a re-run of a job (retry or
// post-restart requeue) resolves a collection that no longer contains a track
// a previous run created an item for, so stale rows don't distort the job's
// progress counters.
func (s *Store) DeleteItem(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM run_items WHERE id=?`, id)
	return err
}

// DeleteItems removes all item rows in ids in chunked statements.
func (s *Store) DeleteItems(ctx context.Context, ids []string) error {
	const chunk = 500
	for len(ids) > 0 {
		batch := ids[:min(chunk, len(ids))]
		ids = ids[len(batch):]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		if _, err := s.db.ExecContext(ctx, `DELETE FROM run_items WHERE id IN (`+placeholders(len(batch))+`)`, args...); err != nil {
			return err
		}
	}
	return nil
}

// ItemProgress returns the items of each of jobIDs with only what a job's
// progress is computed from: status and the progress columns. Queries are
// chunked at 500 IDs so large pages stay within SQLite bind limits.
func (s *Store) ItemProgress(ctx context.Context, jobIDs []string) (map[string][]domain.JobItem, error) {
	jobIDs = uniqueStrings(jobIDs)
	out := make(map[string][]domain.JobItem, len(jobIDs))
	if len(jobIDs) == 0 {
		return out, nil
	}
	const chunk = 500
	for start := 0; start < len(jobIDs); start += chunk {
		batch := jobIDs[start:min(start+chunk, len(jobIDs))]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		rows, err := s.readDB.QueryContext(ctx, `SELECT job_id,status,download_progress,decrypt_progress,progress_resolved,progress_remuxed,progress_verified,progress_tagged,progress_saved FROM run_items WHERE job_id IN (`+placeholders(len(batch))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var it domain.JobItem
			var status string
			if err := rows.Scan(&it.JobID, &status, &it.Progress.Download, &it.Progress.Decrypt, &it.Progress.Resolved, &it.Progress.Remuxed, &it.Progress.Verified, &it.Progress.Tagged, &it.Progress.Saved); err != nil {
				rows.Close()
				return nil, err
			}
			it.Status = domain.ItemStatus(status)
			out[it.JobID] = append(out[it.JobID], it)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

func (s *Store) ListItems(ctx context.Context, jobID string) ([]domain.JobItem, error) {
	rows, err := s.readDB.QueryContext(ctx, `SELECT id,job_id,adam_id,kind,idx,title,artist,album,duration_ms,artwork_url,has_lyrics,lyrics_status,status,download_progress,decrypt_progress,download_bytes,progress_resolved,progress_remuxed,progress_verified,progress_tagged,progress_saved,codec,quality_label,bit_depth,sample_rate,bitrate,file_size,alac_damage,codec_fallback,retry_kind,attempt,max_attempts,status_message,output_path,error,slot,owner_kind,owner_id,created_at,updated_at FROM run_items WHERE job_id=? ORDER BY idx`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.JobItem, 0)
	for rows.Next() {
		item, err := scanItem(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func scanItem(row jobScanner) (domain.JobItem, error) {
	var item domain.JobItem
	var lyricsStatus, status, alacDamage, codecFallback, ownerKind, created, updated string
	err := row.Scan(&item.ID, &item.JobID, &item.AdamID, &item.Kind, &item.Index, &item.Title, &item.Artist, &item.Album, &item.DurationMS, &item.ArtworkURL, &item.HasLyrics, &lyricsStatus, &status,
		&item.Progress.Download, &item.Progress.Decrypt, &item.Progress.DownloadBytes, &item.Progress.Resolved, &item.Progress.Remuxed, &item.Progress.Verified, &item.Progress.Tagged, &item.Progress.Saved,
		&item.Codec, &item.QualityLabel, &item.BitDepth, &item.SampleRate, &item.Bitrate, &item.FileSize, &alacDamage, &codecFallback, &item.RetryKind, &item.Attempt, &item.MaxAttempts, &item.StatusMessage, &item.OutputPath, &item.Error, &item.Slot, &ownerKind, &item.OwnerID, &created, &updated)
	item.ALACDamage = domain.ParseALACDamage(alacDamage)
	item.CodecFallback = domain.ParseCodecFallback(codecFallback)
	item.OwnerKind = domain.ResourceKind(ownerKind)
	item.LyricsStatus = domain.LyricsStatus(lyricsStatus)
	item.Status = domain.ItemStatus(status)
	item.CreatedAt = parseTime(created)
	item.UpdatedAt = parseTime(updated)
	return item, err
}
